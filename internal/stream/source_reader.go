package stream

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/dbtwinhq/dbtwin/internal/config"
)

// sourceReader is the one connection we read the source with.
// Every query runs inside the same consistent snapshot.
type sourceReader struct {
	db   *sql.DB
	conn *sql.Conn // one fixed connection: the snapshot belongs to it
}

// openSourceReader connects to the source and starts a consistent, read-only
// snapshot, like mysqldump --single-transaction:
// production is not locked, and every table is read as it was at this moment.
func openSourceReader(ctx context.Context, cfg config.Config) (*sourceReader, error) {
	db, err := sql.Open("mysql", sourceDSN(cfg))
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, explainSource(cfg, err)
	}
	src := &sourceReader{db: db, conn: conn}

	setup := []string{
		// timestamps come out in UTC; main reads them in UTC too,
		// so they arrive unchanged whatever time zone each server uses
		"SET SESSION time_zone = '+00:00'",
		// a consistent snapshot needs REPEATABLE READ
		"SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ",
		// READ ONLY: dbtwin can never change production by mistake
		"START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY",
	}
	for _, q := range setup {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			src.close()
			return nil, explainSource(cfg, err)
		}
	}
	return src, nil
}

// close ends the snapshot and the connection. Nothing was written,
// so there is nothing to commit; closing simply ends the transaction.
func (s *sourceReader) close() {
	s.conn.Close()
	s.db.Close()
}

// sourceDSN builds the driver's connection settings from the config.
// The password is only in memory, never on a command line or in a log.
func sourceDSN(cfg config.Config) string {
	c := mysql.NewConfig()
	c.User = cfg.SourceUser
	c.Passwd = cfg.SourcePassword
	c.Net = "tcp"
	c.Addr = net.JoinHostPort(cfg.SourceHost, cfg.SourcePort)
	c.TLSConfig = cfg.SourceTLS  // preferred, true, skip-verify or false
	c.Timeout = 10 * time.Second // don't hang for minutes on a wrong host
	// raw values, exactly as MySQL sends them: dates stay text like
	// '0000-00-00', and nothing is converted on the way through
	c.ParseTime = false
	return c.FormatDSN()
}

// explainSource turns a driver error into a clear message,
// like source.explain does for the mysql program.
func explainSource(cfg config.Config, err error) error {
	addr := net.JoinHostPort(cfg.SourceHost, cfg.SourcePort)

	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) {
		switch myErr.Number {
		case 1045:
			return fmt.Errorf("source %s rejected user %q: wrong user or password (check source_user and source_password)\n%v", addr, cfg.SourceUser, err)
		case 3159: // the server only accepts TLS connections
			return fmt.Errorf("source %s requires TLS: set \"source_tls\" to \"preferred\" or \"true\"\n%v", addr, err)
		}
		return fmt.Errorf("query on source %s failed: %v", addr, err)
	}

	var netErr net.Error
	if errors.As(err, &netErr) || errors.Is(err, mysql.ErrInvalidConn) {
		return fmt.Errorf("cannot connect to source %s: is MySQL running there and reachable from this machine? (check source_host and source_port)\n%v", addr, err)
	}
	return fmt.Errorf("source %s: %v", addr, err)
}

// all runs a query inside the snapshot and returns every row,
// each as column name -> value. A NULL comes back as not Valid.
// Only for small results (names, CREATE statements): it keeps them all
// in memory. Table rows are streamed elsewhere, one by one.
func (s *sourceReader) all(ctx context.Context, q string, args ...any) ([]map[string]sql.NullString, error) {
	rows, err := s.conn.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query on source failed: %s: %v", q, err)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var result []map[string]sql.NullString
	for rows.Next() {
		values := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := map[string]sql.NullString{}
		for i, c := range cols {
			row[c] = values[i]
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query on source failed: %s: %v", q, err)
	}
	return result, nil
}

// one is all for a query that gives exactly one row, like SHOW CREATE TABLE.
func (s *sourceReader) one(ctx context.Context, q string, args ...any) (map[string]sql.NullString, error) {
	rows, err := s.all(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("query on source gave %d rows, expected 1: %s", len(rows), q)
	}
	return rows[0], nil
}
