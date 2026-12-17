package config_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/atomicpages/wayfindr/internal/config"
)

// metricsOn is a minimal enabled [metrics] table; cases edit one line of it.
const metricsOn = `
[metrics]
enabled  = true
endpoint = "https://otel.example.com:4318"
`

// TestParseMetricsDefaults: interval, timeout, and detail are defaulted
// whether or not the table is present or enabled, and a key the file sets is
// kept.
func TestParseMetricsDefaults(t *testing.T) {
	core := config.Metrics{
		Interval: dur(config.DefaultMetricsInterval),
		Timeout:  dur(config.DefaultMetricsTimeout),
		Detail:   config.DefaultMetricsDetail,
	}

	tests := []struct {
		name string
		toml string
		want config.Metrics
	}{
		{"absent", "", core},
		{"disabled", "[metrics]\nendpoint = \"http://x.test\"\n", func() config.Metrics {
			m := core
			m.Endpoint = "http://x.test"

			return m
		}()},
		{"enabled with endpoint only", metricsOn, func() config.Metrics {
			m := core
			m.Enabled, m.Endpoint = true, "https://otel.example.com:4318"

			return m
		}()},
		{"keys set", metricsOn + "interval = \"30s\"\ntimeout = \"5s\"\ndetail = \"detailed\"\n" +
			"headers = { Authorization = \"Bearer ${secret:otel_token}\" }\n", config.Metrics{
			Enabled: true, Endpoint: "https://otel.example.com:4318",
			Headers:  map[string]config.Template{"Authorization": "Bearer ${secret:otel_token}"},
			Interval: dur(30 * time.Second), Timeout: dur(5 * time.Second), Detail: config.MetricsDetailed,
		}},
	}

	if config.DefaultMetricsInterval != time.Minute || config.DefaultMetricsTimeout != 10*time.Second ||
		config.DefaultMetricsDetail != config.MetricsCore {
		t.Errorf("defaults = %v, %v, %q; want 60s, 10s, core",
			config.DefaultMetricsInterval, config.DefaultMetricsTimeout, config.DefaultMetricsDetail)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := config.Parse([]byte(tt.toml), options())

			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			if diff := cmp.Diff(tt.want, got.Metrics, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("Metrics (-want +got):\n%s", diff)
			}
		})
	}
}

// TestParseMetricsInvalid: each rule reports its key path, and every rule is
// checked only when enabled except detail.
func TestParseMetricsInvalid(t *testing.T) {
	tests := []struct {
		name string
		toml string
		want []config.Issue
	}{
		{"enabled without endpoint", "[metrics]\nenabled = true\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "is required when metrics.enabled is true"}}},
		{"endpoint not a URL", "[metrics]\nenabled = true\nendpoint = \"otel:4318\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "must be an absolute http or https URL such as http://127.0.0.1:4318"}}},
		{"endpoint scheme", "[metrics]\nenabled = true\nendpoint = \"grpc://otel.test\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "must be an absolute http or https URL such as http://127.0.0.1:4318"}}},
		{"endpoint without host", "[metrics]\nenabled = true\nendpoint = \"https:///v1\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "must be an absolute http or https URL such as http://127.0.0.1:4318"}}},
		{"endpoint with a port and no host", "[metrics]\nenabled = true\nendpoint = \"https://:4318\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "must be an absolute http or https URL such as http://127.0.0.1:4318"}}},
		{"endpoint unparsable", "[metrics]\nenabled = true\nendpoint = \"https://otel.test:43s3cret\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "is not a URL"}}},
		{"endpoint with userinfo", "[metrics]\nenabled = true\nendpoint = \"https://u:p@otel.test\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "must not contain a username or password: use headers for credentials"}}},
		{"endpoint with query", "[metrics]\nenabled = true\nendpoint = \"https://otel.test/?k=v\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "must not have a query string"}}},
		{"endpoint with empty query", "[metrics]\nenabled = true\nendpoint = \"https://otel.test/?\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "must not have a query string"}}},
		{"endpoint with fragment", "[metrics]\nenabled = true\nendpoint = \"https://otel.test/#f\"\n",
			[]config.Issue{{Path: "metrics.endpoint", Message: "must not have a fragment"}}},
		{"interval below 1s", metricsOn + "interval = \"999ms\"\ntimeout = \"500ms\"\n",
			[]config.Issue{{Path: "metrics.interval", Message: "must be at least 1s"}}},
		{"interval zero", metricsOn + "interval = \"0s\"\n",
			[]config.Issue{{Path: "metrics.interval", Message: "must be at least 1s"}}},
		{"timeout zero", metricsOn + "timeout = \"0s\"\n",
			[]config.Issue{{Path: "metrics.timeout", Message: "must be positive"}}},
		{"timeout negative", metricsOn + "timeout = \"-1s\"\n",
			[]config.Issue{{Path: "metrics.timeout", Message: "must be positive"}}},
		{"timeout above interval", metricsOn + "interval = \"5s\"\ntimeout = \"6s\"\n",
			[]config.Issue{{Path: "metrics.timeout", Message: "must not exceed metrics.interval"}}},
		{"default timeout above a short interval", metricsOn + "interval = \"5s\"\n",
			[]config.Issue{{Path: "metrics.timeout", Message: "must not exceed metrics.interval"}}},
		{"detail unknown", metricsOn + "detail = \"verbose\"\n",
			[]config.Issue{{Path: "metrics.detail", Message: `must be "core" or "detailed", not "verbose"`}}},
		{"detail empty", metricsOn + "detail = \"\"\n",
			[]config.Issue{{Path: "metrics.detail", Message: `must be "core" or "detailed", not ""`}}},
		{"detail unknown while disabled", "[metrics]\ndetail = \"verbose\"\n",
			[]config.Issue{{Path: "metrics.detail", Message: `must be "core" or "detailed", not "verbose"`}}},
		{"header name with a space", metricsOn + "headers = { \"X Key\" = \"v\" }\n",
			[]config.Issue{{Path: `metrics.headers."X Key"`, Message: "is not a valid HTTP header name"}}},
		{"header name with a colon", metricsOn + "headers = { \"X:Key\" = \"v\" }\n",
			[]config.Issue{{Path: `metrics.headers."X:Key"`, Message: "is not a valid HTTP header name"}}},
		{"empty header name", metricsOn + "headers = { \"\" = \"v\" }\n",
			[]config.Issue{{Path: `metrics.headers.""`, Message: "is not a valid HTTP header name"}}},
		{"header template with a bad reference", metricsOn + "headers = { Authorization = \"${vault:x}\" }\n",
			[]config.Issue{{Path: "metrics.headers.Authorization", Message: `bad reference at offset 0: unknown reference kind "vault" (want env or secret)`}}},
		{"unknown key", "[metrics]\nenable = true\n",
			[]config.Issue{{Path: "metrics.enable", Message: "unknown key"}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Parse([]byte(tt.toml), options())
			var verr *config.ValidationError

			if !errors.As(err, &verr) {
				t.Fatalf("Parse error = %v, want *config.ValidationError", err)
			}

			if diff := cmp.Diff(tt.want, verr.Issues); diff != "" {
				t.Errorf("issues (-want +got):\n%s", diff)
			}
		})
	}
}

// TestParseMetricsValid: a disabled table is not checked beyond detail, so a
// half-written one can wait to be switched on; an enabled one takes each
// accepted endpoint form.
func TestParseMetricsValid(t *testing.T) {
	tests := []struct{ name, toml string }{
		{"disabled with a bad endpoint", "[metrics]\nendpoint = \"not a url\"\n"},
		{"disabled with enabled = false", "[metrics]\nenabled = false\nendpoint = \"ftp://x\"\ninterval = \"1ms\"\ntimeout = \"1h\"\n"},
		{"disabled without an endpoint", "[metrics]\ndetail = \"detailed\"\n"},
		{"http endpoint", "[metrics]\nenabled = true\nendpoint = \"http://127.0.0.1:4318\"\n"},
		{"endpoint with a path", "[metrics]\nenabled = true\nendpoint = \"https://otel.example.com/otlp/\"\n"},
		{"timeout equal to interval", metricsOn + "interval = \"1s\"\ntimeout = \"1s\"\n"},
		{"token header names", metricsOn + "headers = { Authorization = \"Bearer ${secret:t}\", \"X-Scope_OrgID\" = \"${env:ORG}\", \"x.y~z\" = \"v\" }\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := config.Parse([]byte(tt.toml), options()); err != nil {
				t.Errorf("Parse: %v", err)
			}
		})
	}
}

// TestMetricsSecrets: metrics.headers' secrets are listed once each, in
// SecretRefs and under the "metrics.headers" label in SecretUsers, beside a
// connector's and [embedding]'s, and a disabled table's still count.
func TestMetricsSecrets(t *testing.T) {
	const doc = `
[embedding]
base_url = "http://localhost:11434/v1"
model = "m"
dimensions = 8
api_key = "${secret:shared}"

[metrics]
endpoint = "https://otel.example.com"
headers = { Authorization = "Bearer ${secret:shared}", X-Scope = "${secret:otel_org}${env:HOME}", X-Plain = "v" }

[connectors.linear]
url = "https://mcp.linear.app/mcp"
headers = { X-Key = "${secret:shared}" }
`

	c := mustParse(t, doc)

	wantUsers := map[string][]string{
		"otel_org": {"metrics.headers"},
		"shared":   {"connectors.linear", "embedding.api_key", "metrics.headers"},
	}

	if diff := cmp.Diff(wantUsers, c.SecretUsers()); diff != "" {
		t.Errorf("SecretUsers (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]string{"otel_org", "shared"}, c.SecretRefs()); diff != "" {
		t.Errorf("SecretRefs (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]string{"otel_org", "shared"}, c.Metrics.Secrets()); diff != "" {
		t.Errorf("Metrics.Secrets (-want +got):\n%s", diff)
	}

	// Removing the table frees both secrets but the one a connector still uses.
	without := mustParse(t, "[connectors.linear]\nurl = \"https://mcp.linear.app/mcp\"\nheaders = { X-Key = \"${secret:shared}\" }\n")

	if diff := cmp.Diff([]string{"otel_org"}, config.OrphanedSecrets(c, without)); diff != "" {
		t.Errorf("OrphanedSecrets (-want +got):\n%s", diff)
	}
}

// TestDiffMetrics: every [metrics] key is live, so editing, enabling, or
// removing the table asks for no restart and moves no connector.
func TestDiffMetrics(t *testing.T) {
	base := diffBase + metricsOn

	tests := []struct{ name, old, new string }{
		{"enabled", diffBase, base},
		{"disabled", base, diffBase},
		{"endpoint", base, replace(base, "otel.example.com", "otel.other.test")},
		{"interval", base, base + "interval = \"30s\"\n"},
		{"timeout", base, base + "timeout = \"3s\"\n"},
		{"detail", base, base + "detail = \"detailed\"\n"},
		{"headers", base, base + "headers = { Authorization = \"Bearer ${secret:t}\" }\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := config.Diff(mustParse(t, tt.old), mustParse(t, tt.new))
			want := config.Changes{Unchanged: []string{"exa", "fs", "linear"}}

			if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("Diff (-want +got):\n%s", diff)
			}
		})
	}
}

// TestMetricsEndpointURL: the check Validate and the metrics exporter share
// returns the parsed URL, and its errors never quote the endpoint, nor any
// part of it.
func TestMetricsEndpointURL(t *testing.T) {
	u, err := config.MetricsEndpointURL("https://otel.example.com:4318/base")

	if err != nil {
		t.Fatalf("MetricsEndpointURL: %v", err)
	}

	if got := u.String(); got != "https://otel.example.com:4318/base" {
		t.Errorf("URL = %q, want the endpoint", got)
	}

	for _, endpoint := range []string{
		"https://otel.test:43s3cret",
		"https://u:s3cret@otel.test",
		"https://otel.test/?k=s3cret",
		"https://otel.test/s3cret?",
		"https://otel.test/#s3cret",
		"grpc://s3cret.test",
		"https://s3cret%zz.test",
	} {
		_, err := config.MetricsEndpointURL(endpoint)

		if err == nil {
			t.Errorf("MetricsEndpointURL(%q) succeeded, want an error", endpoint)

			continue
		}

		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("MetricsEndpointURL(%q) = %q, which quotes the endpoint", endpoint, err)
		}
	}
}
