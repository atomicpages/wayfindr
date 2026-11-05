package config_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/config"
)

// mapResolver resolves from a fixed map keyed by the reference as written,
// and counts lookups.
type mapResolver struct {
	vals  map[string]string
	calls int
}

func (m *mapResolver) Resolve(_ context.Context, ref config.Ref) (string, error) {
	m.calls++
	v, ok := m.vals[ref.String()]
	if !ok {
		return "", fmt.Errorf("lookup %s: %w", ref.Name, config.ErrNotFound)
	}
	return v, nil
}

func TestTemplateRefs(t *testing.T) {
	tests := []struct {
		in   config.Template
		want []config.Ref
	}{
		{"plain text", nil},
		{"", nil},
		{"costs $5", nil},
		{"${env:EXA_API_KEY}", []config.Ref{{Kind: config.RefEnv, Name: "EXA_API_KEY"}}},
		{"Bearer ${secret:slack_client_secret}", []config.Ref{{Kind: config.RefSecret, Name: "slack_client_secret"}}},
		{"https://${env:HOST}:${env:PORT}/mcp", []config.Ref{
			{Kind: config.RefEnv, Name: "HOST"},
			{Kind: config.RefEnv, Name: "PORT"},
		}},
	}
	for _, tt := range tests {
		t.Run(string(tt.in), func(t *testing.T) {
			got, err := tt.in.Refs()
			if err != nil {
				t.Fatalf("Refs: %v", err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Refs (-want +got):\n%s", diff)
			}
		})
	}
}

func TestTemplateRefsMalformed(t *testing.T) {
	for _, in := range []config.Template{
		"${env:HOME",
		"${HOME}",
		"${env:}",
		"${vault:x}",
		"${env:1X}",
		"${secret:-x}",
		"ok ${env:A} then ${",
	} {
		t.Run(string(in), func(t *testing.T) {
			_, err := in.Refs()
			var terr *config.TemplateError
			if !errors.As(err, &terr) {
				t.Fatalf("Refs error = %v, want *config.TemplateError", err)
			}
		})
	}
}

func TestTemplateResolve(t *testing.T) {
	r := &mapResolver{vals: map[string]string{
		"${env:HOST}":         "mcp.example.com",
		"${secret:token}":     "s3cr3t",
		"${env:LOOKS_NESTED}": "${env:HOST}",
	}}
	tests := []struct {
		in, want string
	}{
		{"no refs, $ kept", "no refs, $ kept"},
		{"https://${env:HOST}/mcp", "https://mcp.example.com/mcp"},
		{"Bearer ${secret:token}", "Bearer s3cr3t"},
		// Values are inserted verbatim, never expanded again.
		{"${env:LOOKS_NESTED}", "${env:HOST}"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := config.Template(tt.in).Resolve(context.Background(), r)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got != tt.want {
				t.Errorf("Resolve = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestTemplateResolveMissing checks that a missing reference is named, so
// the connector's auth_error reason can show it (design §4).
func TestTemplateResolveMissing(t *testing.T) {
	r := &mapResolver{}
	_, err := config.Template("x-${secret:slack_client_secret}").Resolve(context.Background(), r)
	var rerr *config.ResolveError
	if !errors.As(err, &rerr) {
		t.Fatalf("Resolve error = %v, want *config.ResolveError", err)
	}
	if want := (config.Ref{Kind: config.RefSecret, Name: "slack_client_secret"}); rerr.Ref != want {
		t.Errorf("ResolveError.Ref = %v, want %v", rerr.Ref, want)
	}
	if !errors.Is(err, config.ErrNotFound) {
		t.Errorf("Resolve error %v does not wrap ErrNotFound", err)
	}
}

func TestTemplateResolveMalformedSkipsResolver(t *testing.T) {
	r := &mapResolver{vals: map[string]string{"${env:A}": "a"}}
	_, err := config.Template("${env:A}${bad}").Resolve(context.Background(), r)
	var terr *config.TemplateError
	if !errors.As(err, &terr) {
		t.Fatalf("Resolve error = %v, want *config.TemplateError", err)
	}
	if r.calls != 0 {
		t.Errorf("resolver called %d times for a malformed template, want 0", r.calls)
	}
}

// TestTemplatesRoundTripUnresolved loads the prd.md example, encodes it back
// to TOML, and parses it again: the ${…} references must survive unresolved
// and the config must be unchanged.
func TestTemplatesRoundTripUnresolved(t *testing.T) {
	first, err := config.Load(context.Background(), filepath.Join("testdata", "prd_configuration.toml"), options())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(first); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	for _, ref := range []string{"${secret:slack_client_secret}", "${env:EXA_API_KEY}"} {
		if !bytes.Contains(buf.Bytes(), []byte(ref)) {
			t.Errorf("encoded config lacks %s:\n%s", ref, buf.String())
		}
	}
	second, err := config.Parse(buf.Bytes(), options())
	if err != nil {
		t.Fatalf("Parse re-encoded config: %v\n%s", err, buf.String())
	}
	if diff := cmp.Diff(first, second); diff != "" {
		t.Errorf("round trip changed the config (-first +second):\n%s", diff)
	}
}
