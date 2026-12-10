package stream

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/dbtwinhq/dbtwin/internal/config"
)

func TestWriteValue(t *testing.T) {
	tests := []struct {
		name   string
		typ    string
		in     []byte
		masked bool
		want   string
	}{
		{"NULL", "varchar", nil, false, "NULL"},
		{"empty is not NULL", "varchar", []byte{}, false, "_utf8mb4 X''"},
		{"int", "int", []byte("-42"), false, "-42"},
		{"decimal", "decimal", []byte("12.50"), false, "12.50"},
		{"float", "double", []byte("1.5e-7"), false, "1.5e-7"},
		{"text in hex", "varchar", []byte("it's"), false, "_utf8mb4 X'69742773'"},
		{"json", "json", []byte(`{"a":1}`), false, `_utf8mb4 X'7b2261223a317d'`},
		{"zero date", "date", []byte("0000-00-00"), false, "_utf8mb4 X'303030302d30302d3030'"},
		{"blob bytes", "blob", []byte{0, 0xff, '\''}, false, "X'00ff27'"},
		{"bit", "bit", []byte{1}, false, "X'01'"},
		// a masked value is text, even in a number or blob column
		{"masked in int", "int", []byte("ab"), true, "_utf8mb4 X'6162'"},
		{"masked in blob", "blob", []byte("ab"), true, "_utf8mb4 X'6162'"},
		// not a number after all: never written as it is
		{"odd number", "int", []byte("1; DROP"), false, "_utf8mb4 X'313b2044524f50'"},
	}
	for _, tt := range tests {
		var buf bytes.Buffer
		writeValue(&buf, column{name: "c", dataType: tt.typ}, tt.in, tt.masked)
		if buf.String() != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, buf.String(), tt.want)
		}
	}
}

func TestBatch(t *testing.T) {
	cols := []column{{name: "id", dataType: "int"}, {name: "e", dataType: "varchar"}}
	b := newBatch("INSERT INTO t (id, e) VALUES ", 2, 1<<20)

	b.addRow(cols, [][]byte{[]byte("1"), []byte("a")}, []bool{false, false})
	if b.full() {
		t.Fatal("full after 1 of 2 rows")
	}
	b.addRow(cols, [][]byte{[]byte("2"), nil}, []bool{false, false})
	if !b.full() {
		t.Fatal("not full after 2 of 2 rows")
	}
	want := "INSERT INTO t (id, e) VALUES (1,_utf8mb4 X'61'),(2,NULL)"
	if got := b.take(); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if b.rows != 0 || b.buf.Len() != 0 {
		t.Error("take did not empty the batch")
	}

	// the byte limit also makes it full, even with room for more rows
	small := newBatch("INSERT INTO t VALUES ", 1000, 30)
	small.addRow(cols, [][]byte{[]byte("1"), []byte("a long enough value")}, []bool{false, false})
	if !small.full() {
		t.Error("not full after going over the byte limit")
	}
}

func TestCheckRules(t *testing.T) {
	schemas := []*dbSchema{{
		name:   "shop",
		tables: []string{"users"},
		columns: map[string][]column{
			"users":  {{name: "email"}, {name: "Phone"}, {name: "upper_email", generated: true}},
			"v_user": {{name: "email"}}, // a view: has columns, but is not a table
		},
	}}
	tests := []struct {
		rules map[string]map[string]string
		want  string // "" = no error, else part of the error
	}{
		{map[string]map[string]string{"shop.users": {"email": "email", "phone": "hash"}}, ""},
		{map[string]map[string]string{"shop.users": {"emial": "email"}}, "has no column emial"},
		{map[string]map[string]string{"shop.userz": {"email": "email"}}, "no table userz"},
		{map[string]map[string]string{"shop.v_user": {"email": "email"}}, "no table v_user"},
		{map[string]map[string]string{"blog.users": {"email": "email"}}, "not in source_databases"},
		{map[string]map[string]string{"shop.users": {"upper_email": "hash"}}, "generated column"},
	}
	for _, tt := range tests {
		err := checkRules(config.Config{Mask: tt.rules}, schemas)
		switch {
		case tt.want == "" && err != nil:
			t.Errorf("%v: unexpected error %v", tt.rules, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%v: got %v, want an error with %q", tt.rules, err, tt.want)
		}
	}
}

func TestHideValues(t *testing.T) {
	tests := []struct{ in, want string }{
		{"ERROR 1062 (23000) at line 9: Duplicate entry 'real@gmail.com' for key 'users.email'",
			"ERROR 1062 (23000) at line 9: Duplicate entry (hidden) for key 'users.email'"},
		{"ERROR 1064 (42000) at line 3: You have an error in your SQL syntax; check the manual near 'X'616263' at line 1",
			"ERROR 1064 (42000) at line 3: You have an error in your SQL syntax; check the manual near (hidden) at line 1"},
		{"ERROR 1366 (HY000): Incorrect integer value: 'secret' for column 'age' at row 1",
			"ERROR 1366 (HY000): Incorrect integer value: (hidden) for column 'age' at row 1"},
		{"ERROR 1146 (42S02): Table 'shop.x' doesn't exist", "ERROR 1146 (42S02): Table 'shop.x' doesn't exist"},
	}
	for _, tt := range tests {
		if got := hideValues(tt.in); got != tt.want {
			t.Errorf("hideValues(%q)\n got %q\nwant %q", tt.in, got, tt.want)
		}
	}
}

func TestExplainDuplicate(t *testing.T) {
	cfg := config.Config{Mask: map[string]map[string]string{
		"shop.users":  {"email": "fixed:x"},
		"shop.orders": {"note": "null"},
	}}
	err := explainDuplicate(cfg, errors.New("loading into main failed: exit status 1\n"+
		"ERROR 1062 (23000) at line 9: Duplicate entry (hidden) for key 'users.email'"))
	msg := err.Error()
	for _, want := range []string{"table users", "unique key email", "shop.users.email = fixed:x"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message has no %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "orders") {
		t.Errorf("message lists rules of another table:\n%s", msg)
	}

	// any other error is left alone
	other := errors.New("ERROR 1146: Table 'shop.x' doesn't exist")
	if explainDuplicate(cfg, other) != other {
		t.Error("changed an error that is not a duplicate key")
	}
}
