package sqlite

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

// The tokenizer rules are design §7.5.
func TestTokenize(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"createIssue", []string{"create", "issue"}},
		{"create_issue", []string{"create", "issue"}},
		{"create-issue", []string{"create", "issue"}},
		{"linear.create_issue", []string{"linear", "create", "issue"}},
		{"API-post-search", []string{"api", "post", "search"}},
		{"HTTPServerError", []string{"http", "server", "error"}},
		{"getV2Users", []string{"get", "users"}},
		{"sha256 base64url", []string{"sha", "256", "base", "64", "url"}},
		{"Read a file, then a b c.", []string{"read", "file", "then"}},
		{"  ", nil},
		{"Ünïcode Straße", []string{"ünïcode", "straße"}},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, tokenize(tt.in)); diff != "" {
				t.Errorf("tokenize(%q) (-want +got):\n%s", tt.in, diff)
			}
		})
	}
}
