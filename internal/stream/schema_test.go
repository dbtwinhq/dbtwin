package stream

import (
	"reflect"
	"testing"
)

func TestStripDefiner(t *testing.T) {
	tests := []struct{ in, want string }{
		{"CREATE DEFINER=`app`@`%` TRIGGER t BEFORE INSERT ON u FOR EACH ROW SET NEW.a = 1",
			"CREATE TRIGGER t BEFORE INSERT ON u FOR EACH ROW SET NEW.a = 1"},
		{"CREATE ALGORITHM=UNDEFINED DEFINER=`root`@`10.0.%` SQL SECURITY DEFINER VIEW `v` AS select 1",
			"CREATE ALGORITHM=UNDEFINED SQL SECURITY DEFINER VIEW `v` AS select 1"},
		// a backtick in the user name is written as two
		{"CREATE DEFINER=`we``ird`@`localhost` PROCEDURE p() BEGIN END",
			"CREATE PROCEDURE p() BEGIN END"},
		// only the header one goes; the body stays exactly as it is
		{"CREATE DEFINER=`a`@`b` PROCEDURE p() SELECT 'DEFINER=`x`@`y` '",
			"CREATE PROCEDURE p() SELECT 'DEFINER=`x`@`y` '"},
		{"CREATE TABLE t (id int)", "CREATE TABLE t (id int)"},
	}
	for _, tt := range tests {
		if got := stripDefiner(tt.in); got != tt.want {
			t.Errorf("stripDefiner(%q)\n got %q\nwant %q", tt.in, got, tt.want)
		}
	}
}

func TestSortViews(t *testing.T) {
	// a uses c, c uses b, and b and c also use the table "orders"
	views := []string{"a", "b", "c", "d"}
	uses := map[string][]string{
		"a": {"c"},
		"c": {"b", "orders"},
		"b": {"orders"},
	}
	got := sortViews(views, uses)
	want := []string{"b", "c", "a", "d"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sortViews = %v, want %v", got, want)
	}
}
