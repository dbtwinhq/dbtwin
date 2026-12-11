package mask

import (
	"sort"
	"strings"
	"unicode"
)

// Column is one column of a source table.
type Column struct {
	Table string // "db.table", like the keys of the mask config
	Name  string
}

// privateWords are words that, in a column name, usually mean private data.
// A column name matches when one of its words is in this list, so
// "billing_email" and "phoneNumber" match, but "zip" and "shipping" don't
// match "ip", because the whole word must be the same.
var privateWords = map[string]bool{
	"email": true, "phone": true, "mobile": true, "telephone": true, "fax": true,
	"name": true, "firstname": true, "lastname": true, "fullname": true, "surname": true, "username": true,
	"address": true, "street": true,
	"password": true, "passwd": true, "token": true, "secret": true,
	"ssn": true, "passport": true, "dob": true, "birth": true, "birthday": true, "birthdate": true,
	"card": true, "iban": true, "ip": true,
}

// LooksPrivate says whether a column name looks like it holds private data.
func LooksPrivate(column string) bool {
	for _, w := range words(column) {
		if privateWords[w] {
			return true
		}
	}
	return false
}

// words splits a column name into lower-case words, at anything that is not
// a letter (first_name, e-mail, address2) and where a capital letter starts a
// new word (firstName, IPAddress). e.g. "billingEmail_2" -> billing, email
func words(name string) []string {
	var out []string
	var w []rune
	runes := []rune(name)
	for i, r := range runes {
		newWord := !unicode.IsLetter(r) ||
			// firstName: a capital after a small letter
			(unicode.IsUpper(r) && i > 0 && unicode.IsLower(runes[i-1])) ||
			// IPAddress: the last capital of a run, before a small letter
			(unicode.IsUpper(r) && i > 0 && unicode.IsUpper(runes[i-1]) &&
				i+1 < len(runes) && unicode.IsLower(runes[i+1]))
		if newWord && len(w) > 0 {
			out = append(out, string(w))
			w = nil
		}
		if unicode.IsLetter(r) {
			w = append(w, unicode.ToLower(r))
		}
	}
	if len(w) > 0 {
		out = append(out, string(w))
	}
	return out
}

// Forgotten returns the columns that look private but have no mask rule,
// as sorted "db.table.column" names. A column with the rule "keep" has been
// checked by someone and is not private, so it is not forgotten.
func Forgotten(rules map[string]map[string]string, cols []Column) []string {
	var out []string
	for _, c := range cols {
		if !LooksPrivate(c.Name) || hasRule(rules[c.Table], c.Name) {
			continue
		}
		out = append(out, c.Table+"."+c.Name)
	}
	sort.Strings(out)
	return out
}

// hasRule says whether a table's rules include the column. MySQL column
// names ignore case, so this does too.
func hasRule(tableRules map[string]string, column string) bool {
	for col := range tableRules {
		if strings.EqualFold(col, column) {
			return true
		}
	}
	return false
}
