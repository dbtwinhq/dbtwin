// Package mask hides private data in main after a refresh,
// using the rules in the "mask" setting.
package mask

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/dbtwinhq/dbtwin/internal/config"
	"github.com/dbtwinhq/dbtwin/internal/docker"
)

// Run masks every table in the rules, with one UPDATE per table.
// With no rules it does nothing, so refresh works as before.
func Run(cfg config.Config) error {
	if len(cfg.Mask) == 0 {
		return nil
	}
	// same order every run, so the output is easy to compare
	tables := make([]string, 0, len(cfg.Mask))

	for table := range cfg.Mask {
		tables = append(tables, table)

	}
	sort.Strings(tables)

	for _, table := range tables {
		// e.g. UPDATE `shop`.`customers` SET `email` = ..., `phone` = NULL
		sql, err := tableSQL(table, cfg.Mask[table])
		if err != nil {
			return err
		}
		if sql == "" {
			continue // only "keep" rules
		}

		if err := docker.RootSQLStdin(cfg.MainContainer, "SET @k = "+quote(cfg.MaskSecret)+"; "+sql); err != nil {
			return fmt.Errorf("masking %s failed: %v", table, err)
		}
		fmt.Println("masking", table)
	}

	return nil

}

// Check makes sure every mask rule can be turned into SQL:
// tables written as database.table, and only known rules.
// It runs nothing, so it's safe to call before the refresh starts.
func Check(cfg config.Config) error {
	for table, columns := range cfg.Mask {
		if _, err := tableSQL(table, columns); err != nil {
			return err
		}
	}
	return nil
}

// tableSQL builds the UPDATE for one table, e.g. for "shop.customers"
// with {"email": "email", "phone": "null"}:
// UPDATE `shop`.`customers` SET `email` = CONCAT(...), `phone` = NULL
func tableSQL(table string, columns map[string]string) (string, error) {
	db, name, ok := strings.Cut(table, ".")
	if !ok || db == "" || name == "" {
		return "", fmt.Errorf("mask rule %q: the table must be written as database.table", table)
	}

	// same order every run, like the tables
	cols := make([]string, 0, len(columns))
	for col := range columns {
		cols = append(cols, col)
	}
	sort.Strings(cols)
	var sets []string

	for _, col := range cols {
		// "keep": checked by someone, not private, copied as it is
		if columns[col] == "keep" {
			continue
		}
		value, err := ruleSQL(col, columns[col])
		if err != nil {
			return "", fmt.Errorf("mask rule %s.%s: %v", table, col, err)
		}
		sets = append(sets, ident(col)+" = "+value)
	}
	if len(sets) == 0 {
		return "", nil // only "keep" rules: nothing to change
	}
	return "UPDATE " + ident(db) + "." + ident(name) + " SET " + strings.Join(sets, ", "), nil
}

func ruleSQL(col, rule string) (string, error) {
	c := ident(col)
	switch {
	case rule == "hash":
		// 16 characters: fits most text columns and is still unique in practice
		return "LEFT(SHA2(CONCAT(@k, " + c + "), 256), 16)", nil
	case rule == "email":
		return "CONCAT(LEFT(SHA2(CONCAT(@k, " + c + "), 256), 16), '@example.com')", nil
	case rule == "null":
		return "NULL", nil
	case strings.HasPrefix(rule, "fixed:"):
		return quote(strings.TrimPrefix(rule, "fixed:")), nil
	}
	return "", fmt.Errorf("unknown rule %q (use hash, email, null, fixed:<text> or keep)", rule)
}

// Apply masks one value in Go, for source_mode "stream". It gives exactly
// what ruleSQL gives in MySQL, so a value is masked the same in both modes:
//
//	hash:    the first 16 hex characters of SHA-256(secret + value)
//	email:   the same, plus "@example.com"
//	null:    NULL
//	fixed:x: x
//	keep:    the value as it is
//
// nil means NULL, in and out. Like MySQL's CONCAT, hash and email keep a
// NULL as NULL. The rule must have passed Check.
func Apply(rule, secret string, value []byte) []byte {
	switch {
	case rule == "keep":
		return value
	case rule == "null":
		return nil
	case strings.HasPrefix(rule, "fixed:"):
		return []byte(strings.TrimPrefix(rule, "fixed:"))
	case value == nil:
		return nil
	}

	h := sha256.New()
	h.Write([]byte(secret))
	h.Write(value)
	out := hex.EncodeToString(h.Sum(nil))[:16]
	if rule == "email" {
		out += "@example.com"
	}
	return []byte(out)
}

func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `''`)
	return "'" + s + "'"
}

func ident(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}
