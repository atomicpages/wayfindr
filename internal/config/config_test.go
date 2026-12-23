package config_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/config"
)

const (
	dataDir = "/data/wayfindr"
	homeDir = "/home/tester"
)

// options is what most tests load with: a fixed data and home directory.
func options() config.Options {
	return config.Options{
		DataDir: dataDir,
		HomeDir: func() (string, error) { return homeDir, nil },
	}
}

func dur(d time.Duration) config.Duration { return config.Duration{Duration: d} }

// TestLoadPRDExample loads the configuration example from prd.md
// ("Configuration (ADR 0006)") and checks every value plus the defaults that
// design §4 and prd.md fill in for keys the example leaves out. Its ~ paths
// come back expanded against the home directory (design §4).
func TestLoadPRDExample(t *testing.T) {
	got, err := config.Load(context.Background(), filepath.Join("testdata", "prd_configuration.toml"), options())

	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	want := &config.Config{
		Server:  config.Server{Listen: "127.0.0.1:7777", OAuth: config.OAuth{Clients: []string{config.DefaultOAuthClient}}},
		Storage: config.Storage{Driver: "sqlite", DSN: "/home/tester/.local/share/wayfindr/wayfindr.db"},
		Embedding: &config.Embedding{
			BaseURL:    "http://localhost:11434/v1",
			Model:      "qwen3-embedding",
			Dimensions: 1024,
			Timeout:    dur(2 * time.Second),
		},
		Index: config.Index{RefreshInterval: dur(time.Hour)},
		Calls: config.Calls{
			Retention: dur(720 * time.Hour), CaptureRetention: dur(168 * time.Hour), CaptureMaxBytes: 65536,
		},
		Events: config.Events{Retention: dur(2160 * time.Hour)},
		Metrics: config.Metrics{
			Interval: dur(time.Minute), Timeout: dur(10 * time.Second), Detail: config.MetricsCore,
		},
		Connectors: config.Connectors{
			"linear": {
				Name:    "linear",
				URL:     "https://mcp.linear.app/mcp",
				Timeout: dur(120 * time.Second),
				Auth: &config.Auth{
					Type: "oauth", PKCE: true, ValidateIssuer: true, ResourceIndicator: true,
					Grant: config.GrantAuthorizationCode, DPoP: config.DPoPAuto,
				},
			},
			"slack": {
				Name:    "slack",
				URL:     "https://mcp.slack.com/mcp",
				Timeout: dur(120 * time.Second),
				Auth: &config.Auth{
					Type:              "oauth",
					ClientID:          "1234.5678",
					ClientSecret:      "${secret:slack_client_secret}",
					Scopes:            []string{"channels:read", "chat:write"},
					PKCE:              true,
					ValidateIssuer:    true,
					ResourceIndicator: true,
					Grant:             config.GrantAuthorizationCode,
					DPoP:              config.DPoPAuto,
				},
			},
			"exa": {
				Name:    "exa",
				URL:     "https://mcp.exa.ai/mcp",
				Headers: map[string]config.Template{"x-api-key": "${env:EXA_API_KEY}"},
				Timeout: dur(120 * time.Second),
			},
			"deepwiki": {
				Name:    "deepwiki",
				URL:     "https://mcp.deepwiki.com/mcp",
				Timeout: dur(120 * time.Second),
			},
			"fs": {
				Name:    "fs",
				Command: "npx",
				Args:    []config.Template{"-y", "@modelcontextprotocol/server-filesystem", "/home/tester/code"},
				Env:     map[string]config.Template{"LOG_LEVEL": "warn"},
				Timeout: dur(120 * time.Second),
			},
		},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Load mismatch (-want +got):\n%s", diff)
	}
}

// TestParseDefaults checks the defaults for an empty file: design §3/§4
// (listen, sqlite at <data>/wayfindr.db, no embedding) and prd.md
// (refresh_interval 1h), the call log's 30-day retention, and the event
// log's 90-day one.
func TestParseDefaults(t *testing.T) {
	got, err := config.Parse(nil, options())

	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	want := &config.Config{
		Server:  config.Server{Listen: "127.0.0.1:7777", OAuth: config.OAuth{Clients: []string{config.DefaultOAuthClient}}},
		Storage: config.Storage{Driver: "sqlite", DSN: filepath.Join(dataDir, "wayfindr.db")},
		Index:   config.Index{RefreshInterval: dur(time.Hour)},
		Calls: config.Calls{
			Retention: dur(720 * time.Hour), CaptureRetention: dur(168 * time.Hour), CaptureMaxBytes: 65536,
		},
		Events: config.Events{Retention: dur(2160 * time.Hour)},
		Metrics: config.Metrics{
			Interval: dur(time.Minute), Timeout: dur(10 * time.Second), Detail: config.MetricsCore,
		},
		Connectors: config.Connectors{},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Parse mismatch (-want +got):\n%s", diff)
	}
}

// TestParseZeroRetentionTurnsTheCallLogOff checks that "0s" is kept, not
// replaced by the default.
func TestParseZeroRetentionTurnsTheCallLogOff(t *testing.T) {
	got, err := config.Parse([]byte("[calls]\nretention = \"0s\"\n"), options())

	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if got.Calls.Retention.Duration != 0 {
		t.Errorf("calls.retention = %v, want 0", got.Calls.Retention.Duration)
	}
}

// TestParseZeroEventRetentionTurnsTheEventLogOff checks that "0s" is kept,
// not replaced by the default.
func TestParseZeroEventRetentionTurnsTheEventLogOff(t *testing.T) {
	got, err := config.Parse([]byte("[events]\nretention = \"0s\"\n"), options())

	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if got.Events.Retention.Duration != 0 {
		t.Errorf("events.retention = %v, want 0", got.Events.Retention.Duration)
	}
}

// TestParseCallsCaptureKept checks that an explicit capture list, retention,
// and size are kept, not replaced by their defaults.
func TestParseCallsCaptureKept(t *testing.T) {
	got, err := config.Parse([]byte(`
[calls]
retention = "720h"
capture = ["@read", "@write"]
capture_retention = "1h"
capture_max_bytes = 2048
`), options())

	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	want := config.Calls{
		Retention:        dur(720 * time.Hour),
		Capture:          []string{"@read", "@write"},
		CaptureRetention: dur(time.Hour),
		CaptureMaxBytes:  2048,
	}

	if diff := cmp.Diff(want, got.Calls); diff != "" {
		t.Errorf("Calls mismatch (-want +got):\n%s", diff)
	}
}

// TestParseCallsCaptureRetentionZeroRefused checks that an explicit
// capture_retention = "0s" is kept, not replaced by the default, and so
// refused: payloads already stored must be able to expire.
func TestParseCallsCaptureRetentionZeroRefused(t *testing.T) {
	_, err := config.Parse([]byte("[calls]\ncapture_retention = \"0s\"\n"), options())

	var verr *config.ValidationError

	if !errors.As(err, &verr) {
		t.Fatalf("Parse error = %v, want *config.ValidationError", err)
	}

	if len(verr.Issues) != 1 || verr.Issues[0].Path != "calls.capture_retention" {
		t.Errorf("issues = %v, want one on calls.capture_retention", verr.Issues)
	}
}

// TestCallsCaptures checks which classes a capture list turns capture on
// for: each entry covers only its own class, a repeated class changes
// nothing, and an empty list covers none.
func TestCallsCaptures(t *testing.T) {
	tests := []struct {
		name    string
		capture []string
		want    map[config.ToolClass]bool
	}{
		{"absent", nil, map[config.ToolClass]bool{
			config.ClassRead: false, config.ClassWrite: false, config.ClassDestructive: false,
		}},
		{"reads only", []string{"@read"}, map[config.ToolClass]bool{
			config.ClassRead: true, config.ClassWrite: false, config.ClassDestructive: false,
		}},
		{"every class", []string{"@read", "@write", "@destructive"}, map[config.ToolClass]bool{
			config.ClassRead: true, config.ClassWrite: true, config.ClassDestructive: true,
		}},
		{"repeated class", []string{"@write", "@write"}, map[config.ToolClass]bool{
			config.ClassRead: false, config.ClassWrite: true, config.ClassDestructive: false,
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := config.Calls{Capture: tt.capture}

			for class, want := range tt.want {
				if got := calls.Captures(class); got != want {
					t.Errorf("Captures(%v) = %t, want %t", class, got, want)
				}
			}
		})
	}
}

// TestParseTelemetry: the usage report is off unless the file turns it on
// (ADR 0020), and a misspelt key under [telemetry] is an error, not a
// silent off.
func TestParseTelemetry(t *testing.T) {
	for _, tt := range []struct {
		name string
		toml string
		want bool
	}{
		{"absent", "", false},
		{"on", "[telemetry]\nenabled = true\n", true},
		{"off", "[telemetry]\nenabled = false\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := config.Parse([]byte(tt.toml), options())

			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			if got.Telemetry.Enabled != tt.want {
				t.Errorf("telemetry.enabled = %t, want %t", got.Telemetry.Enabled, tt.want)
			}
		})
	}

	_, err := config.Parse([]byte("[telemetry]\nenable = true\n"), options())
	var verr *config.ValidationError

	if !errors.As(err, &verr) {
		t.Fatalf("Parse error = %v, want *config.ValidationError", err)
	}

	want := []config.Issue{{Path: "telemetry.enable", Message: "unknown key"}}

	if diff := cmp.Diff(want, verr.Issues); diff != "" {
		t.Errorf("issues (-want +got):\n%s", diff)
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := config.Load(context.Background(), filepath.Join(t.TempDir(), "nope.toml"), options())

	if err == nil {
		t.Fatal("Load of a missing file succeeded")
	}

	var verr *config.ValidationError

	if errors.As(err, &verr) {
		t.Errorf("missing file reported as a validation error: %v", err)
	}
}

func TestConnectorUsesOAuth(t *testing.T) {
	tests := []struct {
		name string
		conn config.Connector
		want bool
	}{
		{"oauth auth table", config.Connector{URL: "https://mcp.example.com", Auth: &config.Auth{Type: "oauth"}}, true},
		{"no auth table", config.Connector{URL: "https://mcp.example.com"}, false},
		{"api key in headers", config.Connector{
			URL:     "https://mcp.example.com",
			Headers: map[string]config.Template{"Authorization": "Bearer ${secret:k}"},
		}, false},
		// Validation rejects any other type; a connector that skipped it is
		// still not an OAuth connector.
		{"auth table of another type", config.Connector{URL: "https://mcp.example.com", Auth: &config.Auth{Type: "basic"}}, false},
		{"stdio", config.Connector{Command: "npx"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.conn.UsesOAuth(); got != tt.want {
				t.Errorf("UsesOAuth() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestConnectorSecrets: a connector's secrets are the ${secret:…}
// references in any of its templates, sorted, each once.
func TestConnectorSecrets(t *testing.T) {
	c := config.Connector{
		URL:     "https://x.test/${secret:x_path}/mcp",
		Headers: map[string]config.Template{"Authorization": "Bearer ${secret:x_token}", "X-Env": "${env:HOME}"},
		Args:    []config.Template{"--key=${secret:x_token}"},
		Env:     map[string]config.Template{"A": "${secret:x_a}"},
		Auth: &config.Auth{ //nolint:gosec // G101: references, not credentials
			Type: config.AuthTypeOAuth, ClientSecret: "${secret:x_client}",
			SigningKey: &config.SigningKey{Key: "${secret:x_signing_key}"},
			Assertion:  &config.Assertion{Value: "${secret:x_assertion}${env:T}"},
		},
		TLS: &config.TLS{CertFile: "/c.pem", Key: "${secret:x_tls_key}"},
	}
	want := []string{"x_a", "x_assertion", "x_client", "x_path", "x_signing_key", "x_tls_key", "x_token"}

	if diff := cmp.Diff(want, c.Secrets()); diff != "" {
		t.Errorf("Secrets (-want +got):\n%s", diff)
	}

	if got := (config.Connector{Command: "ls"}).Secrets(); len(got) != 0 {
		t.Errorf("Secrets of a connector without references = %v, want none", got)
	}
}

// TestEmbeddingSecrets: [embedding]'s secrets are the ${secret:…}
// references in its api_key, sorted, each once.
func TestEmbeddingSecrets(t *testing.T) {
	e := config.Embedding{APIKey: "${secret:k_b}${env:HOME}${secret:k_a}${secret:k_b}"} //nolint:gosec // G101: references, not a credential
	want := []string{"k_a", "k_b"}

	if diff := cmp.Diff(want, e.Secrets()); diff != "" {
		t.Errorf("Secrets (-want +got):\n%s", diff)
	}

	if got := (config.Embedding{APIKey: "sk-literal"}).Secrets(); len(got) != 0 {
		t.Errorf("Secrets of a literal api_key = %v, want none", got)
	}
}
