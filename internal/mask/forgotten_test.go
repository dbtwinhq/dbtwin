package mask

import (
	"reflect"
	"testing"
)

func TestLooksPrivate(t *testing.T) {
	private := []string{
		"email", "EMAIL", "billing_email", "e_mail_address", "phone", "phoneNumber", "mobile_no",
		"name", "first_name", "firstName", "FirstName", "lastname", "user_name", "username",
		"address", "address2", "street_line_1", "password_hash", "api_token", "remember_token",
		"client_secret", "ssn", "dob", "date_of_birth", "birthday", "card_number", "iban",
		"ip", "last_login_ip", "IPAddress", "ip_address",
	}
	for _, c := range private {
		if !LooksPrivate(c) {
			t.Errorf("%q should look private", c)
		}
	}

	notPrivate := []string{
		"id", "zip", "shipping", "skip", "tip", "price", "city", "country", "created_at",
		"names_count_x", "nameless", "cardinality", "description", "status", "emailed",
		"recipe",
	}
	for _, c := range notPrivate {
		if LooksPrivate(c) {
			t.Errorf("%q should not look private", c)
		}
	}
}

func TestWords(t *testing.T) {
	tests := map[string][]string{
		"first_name":      {"first", "name"},
		"firstName":       {"first", "name"},
		"IPAddress":       {"ip", "address"},
		"billingEmail_2":  {"billing", "email"},
		"e-mail":          {"e", "mail"},
		"__x__":           {"x"},
		"":                nil,
		"ADDRESS":         {"address"},
		"userIDCard":      {"user", "id", "card"},
		"straße_nummer":   {"straße", "nummer"},
		"address1_street": {"address", "street"},
	}
	for in, want := range tests {
		if got := words(in); !reflect.DeepEqual(got, want) {
			t.Errorf("words(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestForgotten(t *testing.T) {
	rules := map[string]map[string]string{
		"shop.users":    {"Email": "email", "phone": "hash"}, // case of the column doesn't matter
		"shop.products": {"name": "keep"},
	}
	cols := []Column{
		{"shop.users", "id"},
		{"shop.users", "email"},
		{"shop.users", "phone"},
		{"shop.users", "first_name"}, // no rule: forgotten
		{"shop.users", "city"},       // not private
		{"shop.products", "name"},    // keep: checked, not forgotten
		{"shop.orders", "card_number"},
		{"blog.authors", "name"}, // same column name, other table: forgotten
	}
	want := []string{"blog.authors.name", "shop.orders.card_number", "shop.users.first_name"}
	if got := Forgotten(rules, cols); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := Forgotten(rules, nil); got != nil {
		t.Errorf("no columns: got %q", got)
	}
}

func TestKeep(t *testing.T) {
	if got := Apply("keep", "k", []byte("real")); string(got) != "real" {
		t.Errorf("Apply keep: got %q", got)
	}
	if got := Apply("keep", "k", nil); got != nil {
		t.Errorf("Apply keep on NULL: got %q", got)
	}

	// only keep: no UPDATE at all
	sql, err := tableSQL("shop.products", map[string]string{"name": "keep"})
	if err != nil || sql != "" {
		t.Errorf("only keep: got %q, %v", sql, err)
	}
	// keep next to a real rule: only the real rule is in the UPDATE
	sql, err = tableSQL("shop.users", map[string]string{"name": "keep", "phone": "null"})
	if err != nil || sql != "UPDATE `shop`.`users` SET `phone` = NULL" {
		t.Errorf("keep + null: got %q, %v", sql, err)
	}
}
