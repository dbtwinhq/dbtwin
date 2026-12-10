package stream

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/go-sql-driver/mysql"
)

// dbSchema is the structure of one source database, as SQL to run in main.
type dbSchema struct {
	name         string
	createDB     string              // CREATE DATABASE, with its charset
	tables       []string            // base tables, by name; their rows are copied later
	createTables []string            // CREATE TABLE for each of tables, same order
	columns      map[string][]column // table -> its columns, in table order
	later        []laterSQL
}

// column is one column of a table, as copyRows needs it.
type column struct {
	name      string
	dataType  string // e.g. "varchar", "int", "blob", "json"
	generated bool   // MySQL computes it from other columns: never inserted
}

// laterSQL is one view, trigger, routine or event, created after the rows.
// Triggers, routines and events behave by the sql_mode (and events by the
// time_zone) they were created with, so those are kept and used again.
type laterSQL struct {
	kind, name string // e.g. "trigger", "users_bi", for error messages
	create     string // its CREATE statement, DEFINER removed
	sqlMode    sql.NullString
	timeZone   sql.NullString
}

// readSchema reads every table, view, routine, trigger and event of db.
// The later ones are ordered so each is created after what it needs:
// routines (a view may call a function), views (a view may use another
// view), triggers, events.
func readSchema(ctx context.Context, r *sourceReader, db string) (*dbSchema, error) {
	s := &dbSchema{name: db}

	row, err := r.one(ctx, "SHOW CREATE DATABASE "+ident(db))
	if err != nil {
		return nil, err
	}
	s.createDB = row["Create Database"].String

	// tables and views
	rows, err := r.all(ctx, "SELECT TABLE_NAME AS name, TABLE_TYPE AS type FROM information_schema.TABLES "+
		"WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME", db)
	if err != nil {
		return nil, err
	}
	var views []string
	for _, t := range rows {
		name := t["name"].String
		if t["type"].String == "VIEW" {
			views = append(views, name)
			continue
		}
		row, err := r.one(ctx, "SHOW CREATE TABLE "+ident(db)+"."+ident(name))
		if err != nil {
			return nil, err
		}
		s.tables = append(s.tables, name)
		s.createTables = append(s.createTables, row["Create Table"].String)
	}

	// every table's columns, in table order. Generated columns are
	// marked: MySQL computes them and refuses a value for them.
	// ("DEFAULT_GENERATED" in EXTRA is only a default like NOW(): a normal column.)
	rows, err = r.all(ctx, "SELECT TABLE_NAME AS t, COLUMN_NAME AS c, DATA_TYPE AS type, EXTRA AS extra "+
		"FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? ORDER BY TABLE_NAME, ORDINAL_POSITION", db)
	if err != nil {
		return nil, err
	}
	s.columns = map[string][]column{}
	for _, c := range rows {
		extra := c["extra"].String
		s.columns[c["t"].String] = append(s.columns[c["t"].String], column{
			name:      c["c"].String,
			dataType:  strings.ToLower(c["type"].String),
			generated: strings.Contains(extra, "VIRTUAL GENERATED") || strings.Contains(extra, "STORED GENERATED"),
		})
	}

	// routines first: a view may call a function
	rows, err = r.all(ctx, "SELECT ROUTINE_NAME AS name, ROUTINE_TYPE AS type FROM information_schema.ROUTINES "+
		"WHERE ROUTINE_SCHEMA = ? ORDER BY ROUTINE_TYPE, ROUTINE_NAME", db)
	if err != nil {
		return nil, err
	}
	for _, rt := range rows {
		kind := strings.ToLower(rt["type"].String) // "function" or "procedure"
		if err := s.addLater(ctx, r, kind, rt["name"].String); err != nil {
			return nil, err
		}
	}

	// views, each after the views it uses
	order, err := viewOrder(ctx, r, db, views)
	if err != nil {
		return nil, err
	}
	for _, v := range order {
		if err := s.addLater(ctx, r, "view", v); err != nil {
			return nil, err
		}
	}

	// triggers, in the order they fire on each table
	rows, err = r.all(ctx, "SELECT TRIGGER_NAME AS name FROM information_schema.TRIGGERS "+
		"WHERE TRIGGER_SCHEMA = ? ORDER BY EVENT_OBJECT_TABLE, ACTION_TIMING, EVENT_MANIPULATION, ACTION_ORDER", db)
	if err != nil {
		return nil, err
	}
	for _, t := range rows {
		if err := s.addLater(ctx, r, "trigger", t["name"].String); err != nil {
			return nil, err
		}
	}

	// events
	rows, err = r.all(ctx, "SELECT EVENT_NAME AS name FROM information_schema.EVENTS "+
		"WHERE EVENT_SCHEMA = ? ORDER BY EVENT_NAME", db)
	if err != nil {
		return nil, err
	}
	for _, e := range rows {
		if err := s.addLater(ctx, r, "event", e["name"].String); err != nil {
			return nil, err
		}
	}

	fmt.Printf("%s: %d tables, %d views/triggers/routines/events\n", db, len(s.tables), len(s.later))
	return s, nil
}

// createColumn is the column of each SHOW CREATE <kind> that holds the SQL.
var createColumn = map[string]string{
	"view":      "Create View",
	"trigger":   "SQL Original Statement",
	"function":  "Create Function",
	"procedure": "Create Procedure",
	"event":     "Create Event",
}

// addLater reads one view, trigger, routine or event with SHOW CREATE
// and adds it to s.later.
func (s *dbSchema) addLater(ctx context.Context, r *sourceReader, kind, name string) error {
	row, err := r.one(ctx, "SHOW CREATE "+strings.ToUpper(kind)+" "+ident(s.name)+"."+ident(name))
	if err != nil {
		return err
	}
	create := row[createColumn[kind]]
	if !create.Valid {
		// MySQL hides the body from users without the right to see it
		return fmt.Errorf("can't read %s %s.%s: source_user may not see its definition "+
			"(grant it SHOW_ROUTINE, or SELECT on %s)", kind, s.name, name, s.name)
	}
	s.later = append(s.later, laterSQL{
		kind:     kind,
		name:     name,
		create:   stripDefiner(create.String),
		sqlMode:  row["sql_mode"],  // not there for views: stays not Valid
		timeZone: row["time_zone"], // only events have it
	})
	return nil
}

// viewOrder sorts views so each comes after the views it uses;
// MySQL refuses to create a view on a view that doesn't exist yet.
func viewOrder(ctx context.Context, r *sourceReader, db string, views []string) ([]string, error) {
	if len(views) == 0 {
		return nil, nil
	}
	rows, err := r.all(ctx, "SELECT VIEW_NAME AS v, TABLE_NAME AS uses FROM information_schema.VIEW_TABLE_USAGE "+
		"WHERE VIEW_SCHEMA = ? AND TABLE_SCHEMA = ?", db, db)
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) && myErr.Number == 1109 {
		// MySQL before 8.0.13 has no VIEW_TABLE_USAGE: keep A-Z order
		return views, nil
	}
	if err != nil {
		return nil, err
	}
	uses := map[string][]string{}
	for _, row := range rows {
		uses[row["v"].String] = append(uses[row["v"].String], row["uses"].String)
	}
	return sortViews(views, uses), nil
}

// sortViews puts every view after the views it uses (uses lists tables
// too; they are skipped). Views are visited A-Z, so the order is stable.
func sortViews(views []string, uses map[string][]string) []string {
	isView := map[string]bool{}
	for _, v := range views {
		isView[v] = true
	}
	sorted := append([]string(nil), views...)
	sort.Strings(sorted)

	done := map[string]bool{}
	var order []string
	var visit func(v string)
	visit = func(v string) {
		if done[v] {
			return
		}
		done[v] = true // views can't use each other in a circle, but be safe
		for _, u := range uses[v] {
			if isView[u] {
				visit(u)
			}
		}
		order = append(order, v)
	}
	for _, v := range sorted {
		visit(v)
	}
	return order
}

// definer matches the DEFINER=`user`@`host` part of SHOW CREATE output
// (a backtick inside a name is written as two backticks).
var definer = regexp.MustCompile("DEFINER=`(?:[^`]|``)*`@`(?:[^`]|``)*` ?")

// stripDefiner removes the first DEFINER=... clause. The production user
// usually doesn't exist in main, and creating an object for a missing user
// fails or leaves it unusable; without DEFINER, main's root owns it.
// Only the first one is removed: it is always in the header, and the body
// (e.g. a string in a trigger) is left exactly as it is.
func stripDefiner(create string) string {
	loc := definer.FindStringIndex(create)
	if loc == nil {
		return create
	}
	return create[:loc[0]] + create[loc[1]:]
}

// createTables creates the database and its empty tables in main.
func createTables(w *mainWriter, s *dbSchema) error {
	if err := w.exec(s.createDB); err != nil {
		return err
	}
	if err := w.exec("USE " + ident(s.name)); err != nil {
		return err
	}
	for _, create := range s.createTables {
		if err := w.exec(create); err != nil {
			return err
		}
	}
	return nil
}

// createLater creates the views, routines, triggers and events in main,
// each with the sql_mode and time_zone it had on the source.
// Routine and trigger bodies contain ";", so each goes in as one block.
func createLater(w *mainWriter, s *dbSchema) error {
	if len(s.later) == 0 {
		return nil
	}
	if err := w.exec("USE " + ident(s.name)); err != nil {
		return err
	}
	for _, l := range s.later {
		if l.sqlMode.Valid {
			if err := w.exec("SET SESSION sql_mode = " + quote(l.sqlMode.String)); err != nil {
				return err
			}
		}
		if l.timeZone.Valid {
			if err := w.exec("SET SESSION time_zone = " + quote(l.timeZone.String)); err != nil {
				return err
			}
		}
		if err := w.execBlock(l.create); err != nil {
			return err
		}
		// events are copied but switched off: a production job (cleanup,
		// emails, reports) must not run on main or on its branches.
		// Turn one on again with: ALTER EVENT name ENABLE
		if l.kind == "event" {
			if err := w.exec("ALTER EVENT " + ident(l.name) + " DISABLE"); err != nil {
				return err
			}
		}
	}
	// back to the load settings, for anything sent after this
	for _, q := range mainSetup {
		if err := w.exec(q); err != nil {
			return err
		}
	}
	return nil
}

// ident quotes a name for SQL: shop -> `shop`.
func ident(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// quote makes a SQL string: it's -> 'it”s'.
func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `''`)
	return "'" + s + "'"
}
