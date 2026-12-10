package stream

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/dbtwinhq/dbtwin/internal/config"
)

// errStopped is returned when the user stops the refresh (Ctrl+C).
var errStopped = errors.New("refresh was stopped (Ctrl+C)")

// valueInError matches the parts of a mysql error that quote row data:
//
//	Duplicate entry '<value>' for key ...
//	... near '<sql with values>' at line 3
//	Incorrect integer value: '<value>' for column ...
var valueInError = regexp.MustCompile(`(?s)(entry |near |value: )'.*?'( for | at line|$)`)

// hideValues removes row data from a mysql error, so a failed refresh
// never prints private values on screen or into a log.
// Table, column and key names stay: they are needed to fix the problem.
func hideValues(msg string) string {
	return valueInError.ReplaceAllString(msg, "$1(hidden)$2")
}

// duplicateKey finds the key in "Duplicate entry ... for key 'users.email'".
var duplicateKey = regexp.MustCompile(`ERROR 1062 .*for key '([^']+)'`)

// explainDuplicate turns a duplicate-key error (1062) into a clear message.
// The source had no duplicates (its unique keys don't allow them), so two
// rows that collide in main got the same value from a mask rule, e.g.
// "fixed:x" on a unique column. Other errors are returned unchanged.
func explainDuplicate(cfg config.Config, err error) error {
	m := duplicateKey.FindStringSubmatch(err.Error())
	if m == nil {
		return err
	}
	// MySQL 8 names the key as table.key
	key := m[1]
	table, keyName, ok := strings.Cut(key, ".")
	if !ok {
		table, keyName = "", key
	}

	// the mask rules of every table with that name, e.g. shop.users
	var rules []string
	for t, cols := range cfg.Mask {
		_, name, _ := strings.Cut(t, ".")
		if table != "" && name != table {
			continue
		}
		for col, rule := range cols {
			rules = append(rules, fmt.Sprintf("%s.%s = %s", t, col, rule))
		}
	}
	sort.Strings(rules)
	found := "none"
	if len(rules) > 0 {
		found = strings.Join(rules, ", ")
	}

	return fmt.Errorf("masking made two rows of table %s the same in unique key %s.\n"+
		"Mask rules on that table: %s.\n"+
		"A unique column needs a rule that keeps values different: use \"hash\" or \"email\", "+
		"not \"fixed:...\".\n%v", table, keyName, found, err)
}
