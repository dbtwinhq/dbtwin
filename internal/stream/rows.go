package stream

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/dbtwinhq/dbtwin/internal/config"
	"github.com/dbtwinhq/dbtwin/internal/mask"
)

// copyRows copies the rows of every table of s into main, masked.
func copyRows(ctx context.Context, cfg config.Config, r *sourceReader, w *mainWriter, s *dbSchema) error {
	for _, table := range s.tables {
		n, err := copyTable(ctx, cfg, r, w, s.name, table, s.columns[table])
		if err != nil {
			return err
		}
		fmt.Printf("copied %s.%s: %d rows\n", s.name, table, n)
	}
	return nil
}

// copyTable reads one table from the source row by row, masks each row
// and sends the rows to main in batches. Only one batch is in memory at
// a time, so a table of any size uses about the same memory.
// It returns how many rows it copied. Row values are never printed.
func copyTable(ctx context.Context, cfg config.Config, r *sourceReader, w *mainWriter,
	db, table string, all []column) (int64, error) {

	// generated columns are left out: MySQL computes them again in main
	var cols []column
	for _, c := range all {
		if !c.generated {
			cols = append(cols, c)
		}
	}
	if len(cols) == 0 {
		return 0, nil
	}

	// the rule for each column, or "" for none.
	// MySQL column names ignore case, so the rules do too
	rules := map[string]string{}
	for col, rule := range cfg.Mask[db+"."+table] {
		rules[strings.ToLower(col)] = rule
	}
	colRules := make([]string, len(cols))
	names := make([]string, len(cols))
	for i, c := range cols {
		// "keep" is like no rule: the value is copied as it is
		if r := rules[strings.ToLower(c.name)]; r != "keep" {
			colRules[i] = r
		}
		names[i] = ident(c.name)
	}

	// the columns are named, not "*": SELECT * would skip invisible columns
	list := strings.Join(names, ", ")
	full := ident(db) + "." + ident(table)
	rows, err := r.conn.QueryContext(ctx, "SELECT "+list+" FROM "+full)
	if err != nil {
		return 0, fmt.Errorf("reading %s.%s from the source failed: %v", db, table, err)
	}
	defer rows.Close()

	// one []byte per column; nil means NULL. Scanning into *[]byte keeps
	// '' (empty) and NULL apart, and gives the raw bytes MySQL sent
	values := make([][]byte, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	masked := make([]bool, len(cols))

	b := newBatch("INSERT INTO "+full+" ("+list+") VALUES ", cfg.BatchSize, batchBytes)
	var n int64
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return n, fmt.Errorf("reading %s.%s from the source failed: %v", db, table, err)
		}
		// mask in memory: the real value is replaced before it is sent
		for i, rule := range colRules {
			masked[i] = rule != ""
			if masked[i] {
				values[i] = mask.Apply(rule, cfg.MaskSecret, values[i])
			}
		}
		b.addRow(cols, values, masked)
		n++

		if b.full() {
			if err := w.exec(b.take()); err != nil {
				return n, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		if ctx.Err() != nil {
			return n, errStopped
		}
		return n, fmt.Errorf("reading %s.%s from the source failed: %v", db, table, err)
	}
	if b.rows > 0 {
		if err := w.exec(b.take()); err != nil {
			return n, err
		}
	}
	return n, nil
}

// checkRules makes sure every mask rule names a table and column that
// exist in the source. A typo like "emial" must stop the refresh: else the
// real column would be copied unmasked, and nobody would notice.
func checkRules(cfg config.Config, schemas []*dbSchema) error {
	byName := map[string]*dbSchema{}
	for _, s := range schemas {
		byName[s.name] = s
	}

	// same order every run, so the same typo gives the same message
	tables := make([]string, 0, len(cfg.Mask))
	for t := range cfg.Mask {
		tables = append(tables, t)
	}
	sort.Strings(tables)

	for _, t := range tables {
		db, table, _ := strings.Cut(t, ".") // mask.Check already made sure of the "."
		s := byName[db]
		if s == nil {
			return fmt.Errorf("mask rule %q: database %s is not in source_databases", t, db)
		}
		cols, ok := s.columns[table]
		if !ok || !containsString(s.tables, table) {
			return fmt.Errorf("mask rule %q: there is no table %s in %s on the source", t, table, db)
		}
		for col := range cfg.Mask[t] {
			c, ok := findColumn(cols, col)
			if !ok {
				return fmt.Errorf("mask rule %s.%s: table %s has no column %s", t, col, t, col)
			}
			if c.generated {
				return fmt.Errorf("mask rule %s.%s: it is a generated column, MySQL computes it from "+
					"other columns; mask those columns instead", t, col)
			}
		}
	}
	return nil
}

// findColumn finds a column by name, ignoring case like MySQL does.
func findColumn(cols []column, name string) (column, bool) {
	for _, c := range cols {
		if strings.EqualFold(c.name, name) {
			return c, true
		}
	}
	return column{}, false
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
