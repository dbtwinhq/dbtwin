package stream

import (
	"bytes"
	"encoding/hex"
)

// batchBytes is the most SQL one INSERT collects before it is sent.
// It keeps memory small, and stays far below MySQL's max_allowed_packet
// (64 MB by default). A single row bigger than this is still sent alone.
const batchBytes = 4 << 20 // 4 MB

// batch collects rows into one multi-row INSERT:
// INSERT INTO `db`.`t` (`a`, `b`) VALUES (...),(...),(...)
// mysql runs each INSERT in its own transaction (autocommit), so a batch
// is all in or all out.
type batch struct {
	head     string // "INSERT INTO ... VALUES "
	maxRows  int    // batch_size
	maxBytes int    // batchBytes
	buf      bytes.Buffer
	rows     int // rows in buf now
}

func newBatch(head string, maxRows, maxBytes int) *batch {
	return &batch{head: head, maxRows: maxRows, maxBytes: maxBytes}
}

// addRow adds one row. values[i] nil means NULL; masked[i] says that
// value came from a mask rule (so it is text, whatever the column type).
func (b *batch) addRow(cols []column, values [][]byte, masked []bool) {
	if b.rows == 0 {
		b.buf.WriteString(b.head)
	} else {
		b.buf.WriteByte(',')
	}
	b.buf.WriteByte('(')
	for i, c := range cols {
		if i > 0 {
			b.buf.WriteByte(',')
		}
		writeValue(&b.buf, c, values[i], masked[i])
	}
	b.buf.WriteByte(')')
	b.rows++
}

// full says the batch should be sent now.
func (b *batch) full() bool {
	return b.rows >= b.maxRows || b.buf.Len() >= b.maxBytes
}

// take returns the INSERT and empties the batch for the next rows.
func (b *batch) take() string {
	s := b.buf.String()
	b.buf.Reset()
	b.rows = 0
	return s
}

// numericTypes are written as they are: MySQL sends them as plain
// numbers like 42, -3.50 or 1.5e-7.
var numericTypes = map[string]bool{
	"tinyint": true, "smallint": true, "mediumint": true, "int": true, "bigint": true,
	"decimal": true, "float": true, "double": true, "year": true,
}

// binaryTypes hold bytes, not text: they go in as X'...' with no charset.
var binaryTypes = map[string]bool{
	"binary": true, "varbinary": true, "tinyblob": true, "blob": true,
	"mediumblob": true, "longblob": true, "bit": true,
	"geometry": true, "point": true, "linestring": true, "polygon": true, "multipoint": true,
	"multilinestring": true, "multipolygon": true, "geometrycollection": true, "geomcollection": true,
}

// writeValue writes one value as SQL.
//
//	NULL                      -> NULL
//	number                    -> 42 (as MySQL sent it)
//	binary, blob, bit, geo    -> X'00ff...'
//	anything else (text, JSON,
//	dates, enum, masked)      -> _utf8mb4 X'616263...'
//
// Hex means no quote, backslash or odd byte in a value can ever break the
// SQL or be read as SQL. _utf8mb4 tells MySQL the bytes are UTF-8 text
// (what the source sent), so main converts them to each column's charset,
// and JSON columns accept them.
func writeValue(buf *bytes.Buffer, c column, v []byte, masked bool) {
	switch {
	case v == nil:
		buf.WriteString("NULL")
	case !masked && numericTypes[c.dataType] && isNumber(v):
		buf.Write(v)
	case !masked && binaryTypes[c.dataType]:
		buf.WriteString("X'")
		buf.Write(hex.AppendEncode(buf.AvailableBuffer(), v))
		buf.WriteByte('\'')
	default:
		buf.WriteString("_utf8mb4 X'")
		buf.Write(hex.AppendEncode(buf.AvailableBuffer(), v))
		buf.WriteByte('\'')
	}
}

// isNumber is true for text like 42, -3.50 or 1.5e-7. A number column
// always gives that; checking anyway means nothing else is ever written
// into the SQL without hex.
func isNumber(v []byte) bool {
	if len(v) == 0 {
		return false
	}
	for _, ch := range v {
		if !(ch >= '0' && ch <= '9' || ch == '.' || ch == '-' || ch == '+' || ch == 'e' || ch == 'E') {
			return false
		}
	}
	return true
}
