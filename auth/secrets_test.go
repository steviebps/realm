package auth

import (
	"strings"
	"testing"
)

func TestParseKeyToken(t *testing.T) {
	const id = "0123456789abcdef"
	const digits = "4282397939429749" // an id that is the same in capitals
	secret := strings.Repeat(id, 4)
	tests := []struct {
		name   string
		token  string
		wantID string // empty when the token is refused
	}{
		{"a key", KeyPrefix + id + "_" + secret, id},
		{"an id of digits only", KeyPrefix + digits + "_" + secret, digits},
		{"an id in capitals", KeyPrefix + strings.ToUpper(id) + "_" + secret, ""},
		{"a secret in capitals", KeyPrefix + id + "_" + strings.ToUpper(secret), ""},
		{"a prefix in capitals", strings.ToUpper(KeyPrefix) + id + "_" + secret, ""},
		{"an id that is not hex", KeyPrefix + "g" + id[1:] + "_" + secret, ""},
		{"a short id", KeyPrefix + id[1:] + "_" + secret, ""},
		{"a long id", KeyPrefix + id + "0_" + secret, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotID, gotSecret, ok := parseKeyToken(tt.token)
			wantOK := tt.wantID != ""
			if ok != wantOK || gotID != tt.wantID || ok && gotSecret != secret {
				t.Errorf("parseKeyToken(%q) = %q, %q, %t, want id %q", tt.token, gotID, gotSecret, ok, tt.wantID)
			}
		})
	}
}
