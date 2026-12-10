// Package stream copies the source databases into main for "dbtwin refresh"
// (source_mode "stream"): it reads rows from the source, masks them in
// memory and inserts only the masked rows, so real private data never
// reaches main's disk (data files, redo/undo logs, binlog).
package stream

import (
	"context"

	"github.com/dbtwinhq/dbtwin/internal/config"
	"github.com/dbtwinhq/dbtwin/internal/source"
)

// Run copies every source database into main.
// main.go holds the lock and refresh.Run has taken the safety snapshot
// and dropped the old databases; if Run returns an error, refresh rolls
// main back. When ctx is cancelled (Ctrl+C), Run stops and returns an error.
func Run(ctx context.Context, cfg config.Config) error {
	// 1. the source: one connection, one consistent read-only snapshot,
	// so every table is read as it was at the same moment
	reader, err := openSourceReader(ctx, cfg)
	if err != nil {
		return err
	}
	defer reader.close()

	// 2. main: one mysql session in main's container that writes our SQL into main
	writer, err := openMainWriter(ctx, cfg)
	if err != nil {
		return err
	}
	// on an early return, kill the session; refresh then rolls main back
	defer writer.kill()

	if err := copyAll(ctx, cfg, reader, writer); err != nil {
		// a duplicate key while loading usually means a mask rule made two
		// values the same: say which table and rules, not just "ERROR 1062"
		return explainDuplicate(cfg, err)
	}
	return nil
}

// copyAll does the copy itself, in an order that keeps the data exactly
// as it is on the source.
func copyAll(ctx context.Context, cfg config.Config, reader *sourceReader, writer *mainWriter) error {
	// 3. read every database's structure
	var schemas []*dbSchema
	for _, db := range source.Databases(cfg) {
		s, err := readSchema(ctx, reader, db)
		if err != nil {
			return err
		}
		schemas = append(schemas, s)
	}

	// every mask rule must name a real column, or a typo would leave
	// that column with its real values; stop before writing anything
	if err := checkRules(cfg, schemas); err != nil {
		return err
	}

	// 4. create the empty tables
	for _, s := range schemas {
		if err := createTables(writer, s); err != nil {
			return err
		}
	}

	// 5. copy the rows, masked on the way
	for _, s := range schemas {
		if err := copyRows(ctx, cfg, reader, writer, s); err != nil {
			return err
		}
	}

	// 6. only now the rest: a trigger made before the rows went in
	// would fire on every inserted row and change the copied data
	for _, s := range schemas {
		if err := createLater(writer, s); err != nil {
			return err
		}
	}

	// wait until main has run everything we sent
	return writer.finish()
}
