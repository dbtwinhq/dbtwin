package stream

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/dbtwinhq/dbtwin/internal/config"
)

// mainWriter writes into the real main: one mysql session in main's
// container (main_container) that runs the SQL
// we write to it, in order. mysql stops at the first failing statement
// (no --force), so an error is never skipped.
type mainWriter struct {
	ctx    context.Context
	cmd    *exec.Cmd
	in     io.WriteCloser
	w      *bufio.Writer // collects small writes into big ones
	stderr bytes.Buffer  // what mysql printed, for the error message
	done   bool          // finish or kill already ran
}

// mainSetup runs first in the session. It only changes this session,
// never main's settings for anyone else.
var mainSetup = []string{
	// keep the copy out of main's binlog: no rows written there at all
	"SET SESSION sql_log_bin = 0",
	// read timestamps in UTC, the same as the source sends them
	"SET SESSION time_zone = '+00:00'",
	// like mysqldump: a 0 in an AUTO_INCREMENT column stays 0, and
	// without strict mode, old values like '0000-00-00' are accepted
	"SET SESSION sql_mode = 'NO_AUTO_VALUE_ON_ZERO'",
	// tables are filled one by one, so a row may arrive before the row
	// it points to; the source already guarantees they all match
	"SET SESSION foreign_key_checks = 0",
}

// openMainWriter starts mysql inside main's container, using the container's
// own root password, so dbtwin never sees it (main has no host port).
// When ctx is cancelled (Ctrl+C), the session is killed.
func openMainWriter(ctx context.Context, cfg config.Config) (*mainWriter, error) {
	// --max-allowed-packet: the mysql program refuses statements over 16 MB
	// by default; a row with a big blob can be bigger (main's own limit,
	// 64 MB by default, still applies)
	script := `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -uroot --default-character-set=utf8mb4 --max-allowed-packet=1G`
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", cfg.MainContainer, "sh", "-c", script)

	m := &mainWriter{ctx: ctx, cmd: cmd}
	cmd.Stderr = &m.stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	m.in = in
	m.w = bufio.NewWriterSize(in, 1<<20)

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("can't start mysql in main: %v", err)
	}
	for _, q := range mainSetup {
		if err := m.exec(q); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// exec sends one statement to main. It returns at once: mysql runs it
// in the background, and a failure shows up here (mysql stopped reading)
// or in finish.
func (m *mainWriter) exec(q string) error {
	if _, err := m.w.WriteString(q + ";\n"); err != nil {
		// mysql has exited; finish collects why
		if finishErr := m.finish(); finishErr != nil {
			return finishErr
		}
		return fmt.Errorf("loading into main failed: %v", err)
	}
	return nil
}

// blockEnd ends a statement sent by execBlock. It must never appear inside
// a CREATE statement; ";" can't be used, because bodies are full of it.
const blockEnd = "//dbtwin-end//"

// execBlock sends one statement that may contain ";" itself, like a
// trigger or procedure body. The mysql program normally ends a statement
// at every ";", so for this one it is told to wait for blockEnd instead.
func (m *mainWriter) execBlock(q string) error {
	if strings.Contains(q, blockEnd) {
		return fmt.Errorf("can't send this statement to main: it contains %q", blockEnd)
	}
	// DELIMITER must start its own line; the closing one sets ";" back
	return m.exec("DELIMITER " + blockEnd + "\n" + q + blockEnd + "\nDELIMITER ")
}

// finish sends what is left, tells mysql there is no more SQL, and waits
// until it has run everything. It returns mysql's error, if any.
func (m *mainWriter) finish() error {
	if m.done {
		return nil
	}
	m.done = true

	flushErr := m.w.Flush()
	m.in.Close() // "no more SQL coming": mysql exits after the last statement
	waitErr := m.cmd.Wait()

	switch {
	case m.ctx.Err() != nil:
		return errStopped
	case waitErr != nil:
		// mysql may quote row data in its error: hide it before printing
		return fmt.Errorf("loading into main failed: %v\n%s", waitErr, hideValues(m.stderr.String()))
	case flushErr != nil:
		return fmt.Errorf("loading into main failed: %v", flushErr)
	}
	return nil
}

// kill stops the session after an error. Killing "docker exec" may leave
// mysql running inside the container for a moment; that's fine, because
// refresh's rollback stops the container before it touches the data.
func (m *mainWriter) kill() {
	if m.done {
		return
	}
	m.done = true
	m.cmd.Process.Kill()
	m.in.Close()
	m.cmd.Wait()
}
