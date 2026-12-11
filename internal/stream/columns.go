package stream

import (
	"context"
	"database/sql"
	"strings"

	"github.com/dbtwinhq/dbtwin/internal/config"
	"github.com/dbtwinhq/dbtwin/internal/mask"
	"github.com/dbtwinhq/dbtwin/internal/source"
)

// SourceColumns lists every column of every table in source_databases, for
// the forgotten-column check. It runs in both source modes, before refresh
// changes anything. Views are left out (they hold no data of their own), and
// so are generated columns: MySQL computes them from other columns, so they
// can't have a mask rule.
func SourceColumns(ctx context.Context, cfg config.Config) ([]mask.Column, error) {
	db, err := sql.Open("mysql", sourceDSN(cfg))
	if err != nil {
		return nil, explainSource(cfg, err)
	}
	defer db.Close()

	// one ? per database: WHERE TABLE_SCHEMA IN (?, ?)
	dbs := source.Databases(cfg)
	args := make([]any, len(dbs))
	for i, name := range dbs {
		args[i] = name
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(dbs)), ", ")

	rows, err := db.QueryContext(ctx, "SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME "+
		"FROM information_schema.COLUMNS c JOIN information_schema.TABLES t "+
		"ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME "+
		"WHERE t.TABLE_TYPE = 'BASE TABLE' AND c.TABLE_SCHEMA IN ("+marks+") "+
		"AND c.EXTRA NOT LIKE '%VIRTUAL GENERATED%' AND c.EXTRA NOT LIKE '%STORED GENERATED%' "+
		"ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION", args...)
	if err != nil {
		return nil, explainSource(cfg, err)
	}
	defer rows.Close()

	var cols []mask.Column
	for rows.Next() {
		var schema, table, name string
		if err := rows.Scan(&schema, &table, &name); err != nil {
			return nil, explainSource(cfg, err)
		}
		cols = append(cols, mask.Column{Table: schema + "." + table, Name: name})
	}
	if err := rows.Err(); err != nil {
		return nil, explainSource(cfg, err)
	}
	return cols, nil
}
