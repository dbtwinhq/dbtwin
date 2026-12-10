package mask

import "testing"

func TestApply(t *testing.T) {
	// sha256("k" + "real.person@gmail.com"), first 16 hex characters
	// (from sha256sum; the same as MySQL's
	// LEFT(SHA2(CONCAT('k', 'real.person@gmail.com'), 256), 16))
	const h = "09beb83fec5ed3e6"
	real := []byte("real.person@gmail.com")

	tests := []struct {
		name, rule string
		in         []byte
		want       []byte // nil = NULL
	}{
		{"hash", "hash", real, []byte(h)},
		{"email", "email", real, []byte(h + "@example.com")},
		{"null", "null", real, nil},
		{"fixed", "fixed:Jane", real, []byte("Jane")},
		{"fixed on NULL", "fixed:Jane", nil, []byte("Jane")},
		{"hash keeps NULL", "hash", nil, nil},
		{"email keeps NULL", "email", nil, nil},
	}
	for _, tt := range tests {
		got := Apply(tt.rule, "k", tt.in)
		if (got == nil) != (tt.want == nil) || string(got) != string(tt.want) {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}

	// another secret gives another fake value
	if string(Apply("hash", "other", real)) == h {
		t.Error("hash does not depend on the secret")
	}
	// an empty value is not NULL: it is hashed, like MySQL's CONCAT(@k, '')
	if Apply("hash", "k", []byte{}) == nil {
		t.Error("empty value became NULL")
	}
}
