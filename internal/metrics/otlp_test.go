package metrics_test

import (
	"bytes"
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"
	colmetricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/atomicpages/wayfindr/internal/metrics"
	"github.com/atomicpages/wayfindr/internal/redact"
)

// The tests in this file export over OTLP/HTTP to an httptest collector
// that decodes each request, so they see what leaves the process.

// received is one export request, as the collector decoded it.
type received struct {
	Path   string
	Header http.Header
	Body   *colmetricpb.ExportMetricsServiceRequest
}

// collector is an OTLP/HTTP collector that keeps every request. It answers
// with status and the body respond returns, or 200 and no body.
type collector struct {
	*httptest.Server

	mu   sync.Mutex
	reqs []received
}

func newCollector(t *testing.T, respond func(*http.Request) (int, string)) *collector {
	t.Helper()

	c := &collector{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)

		if err != nil {
			t.Errorf("read export body: %v", err)
		}

		body := &colmetricpb.ExportMetricsServiceRequest{}

		if err := proto.Unmarshal(raw, body); err != nil {
			t.Errorf("decode export body: %v", err)
		}

		c.mu.Lock()
		c.reqs = append(c.reqs, received{Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
		c.mu.Unlock()

		if respond != nil {
			status, text := respond(r)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, text)
		}
	}))
	t.Cleanup(c.Close)

	return c
}

func (c *collector) requests() []received {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]received(nil), c.reqs...)
}

// exportOnce builds a Sink from opts, records one call, and shuts it down,
// which exports once.
func exportOnce(t *testing.T, opts metrics.Options) {
	t.Helper()

	opts.Interval = time.Hour
	opts.Timeout = 5 * time.Second
	s, err := metrics.New(opts)

	if err != nil {
		t.Fatalf("New: %v", err)
	}

	s.Call(metrics.Call{Connector: "github", Tool: "create_issue", Token: "laptop", Result: "ok", Duration: dur(time.Second)})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// exported is what a test checks of one export request.
type exported struct {
	Path string
	// Headers are the request's headers but the transport's own.
	Headers map[string]string
	// Resource is the resource's attributes, service.instance.id left out.
	Resource map[string]string
	// Calls is wayfindr.calls's temporality.
	Calls string
	// Duration is wayfindr.call.duration's kind and bounds.
	Duration string
	Bounds   []float64
	// Exemplars counts the exemplars on the wayfindr.* points.
	Exemplars int
}

func summarize(t *testing.T, r received) exported {
	t.Helper()

	out := exported{Path: r.Path, Headers: map[string]string{}, Resource: map[string]string{}}

	for k := range r.Header {
		switch k {
		case "User-Agent", "Content-Type", "Content-Length", "Accept-Encoding":
		default:
			out.Headers[k] = r.Header.Get(k)
		}
	}

	rms := r.Body.GetResourceMetrics()

	if len(rms) != 1 {
		t.Fatalf("export has %d resources, want 1", len(rms))
	}

	for _, kv := range rms[0].GetResource().GetAttributes() {
		out.Resource[kv.GetKey()] = kv.GetValue().GetStringValue()
	}

	if out.Resource["service.instance.id"] == "" {
		t.Error("the resource has no service.instance.id")
	}

	delete(out.Resource, "service.instance.id")

	for _, sm := range rms[0].GetScopeMetrics() {
		for _, m := range sm.GetMetrics() {
			for _, dp := range m.GetSum().GetDataPoints() {
				out.Exemplars += len(dp.GetExemplars())
			}

			for _, dp := range m.GetHistogram().GetDataPoints() {
				out.Exemplars += len(dp.GetExemplars())
			}

			switch m.GetName() {
			case "wayfindr.calls":
				out.Calls = m.GetSum().GetAggregationTemporality().String()
			case "wayfindr.call.duration":
				switch d := m.GetData().(type) {
				case *metricpb.Metric_Histogram:
					out.Duration = "histogram " + d.Histogram.GetAggregationTemporality().String()
					out.Bounds = d.Histogram.GetDataPoints()[0].GetExplicitBounds()
				default:
					out.Duration = "other"
				}
			}
		}
	}

	return out
}

// TestOTELEnvironmentDoesNotChangeTheExport: the OTLP exporter and the
// SDK read OTEL_* variables, but the export carries only what the options
// say: the endpoint, the headers, Wayfindr's resource, cumulative counters,
// the explicit-bucket duration histogram, an uncompressed body, and no
// exemplars.
func TestOTELEnvironmentDoesNotChangeTheExport(t *testing.T) {
	tls := httptest.NewTLSServer(http.NotFoundHandler())
	defer tls.Close()

	ca := filepath.Join(t.TempDir(), "ca.pem")

	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tls.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	elsewhere := newCollector(t, nil)

	tests := []struct {
		name string
		env  map[string]string
	}{
		{name: "none"},
		{name: "resource attributes", env: map[string]string{
			"OTEL_RESOURCE_ATTRIBUTES": "host.name=leaky-host,deployment.environment=prod,service.name=other",
			"OTEL_SERVICE_NAME":        "other",
		}},
		{name: "delta temporality", env: map[string]string{
			"OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE": "delta",
		}},
		{name: "exponential histograms", env: map[string]string{
			"OTEL_EXPORTER_OTLP_METRICS_DEFAULT_HISTOGRAM_AGGREGATION": "base2_exponential_bucket_histogram",
		}},
		{name: "endpoint", env: map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT":         elsewhere.URL,
			"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": elsewhere.URL + "/v1/metrics",
		}},
		{name: "headers", env: map[string]string{
			"OTEL_EXPORTER_OTLP_HEADERS":         "x-env-header=leaked",
			"OTEL_EXPORTER_OTLP_METRICS_HEADERS": "x-env-metrics-header=leaked",
		}},
		// A gzipped body would show as a Content-Encoding header, and the
		// collector would fail to decode it.
		{name: "compression", env: map[string]string{
			"OTEL_EXPORTER_OTLP_COMPRESSION":         "gzip",
			"OTEL_EXPORTER_OTLP_METRICS_COMPRESSION": "gzip",
		}},
		{name: "exemplars", env: map[string]string{
			"OTEL_METRICS_EXEMPLAR_FILTER": "always_on",
		}},
		// An exporter TLS config with an http:// endpoint makes
		// otlpmetrichttp.New fail.
		{name: "certificate with an http endpoint", env: map[string]string{
			"OTEL_EXPORTER_OTLP_CERTIFICATE":         ca,
			"OTEL_EXPORTER_OTLP_METRICS_CERTIFICATE": ca,
		}},
	}

	want := exported{
		Path:     "/base/v1/metrics",
		Headers:  map[string]string{"Authorization": "Bearer key-3f9a"},
		Resource: map[string]string{"service.name": "wayfindr", "service.version": "v1.2.3"},
		Calls:    "AGGREGATION_TEMPORALITY_CUMULATIVE",
		Duration: "histogram AGGREGATION_TEMPORALITY_CUMULATIVE",
		Bounds:   []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			c := newCollector(t, nil)

			exportOnce(t, metrics.Options{
				Endpoint: c.URL + "/base/",
				Headers:  map[string]string{"Authorization": "Bearer key-3f9a"},
				Detail:   "detailed",
				Build:    metrics.Build{Version: "v1.2.3"},
			})

			reqs := c.requests()

			if len(reqs) != 1 {
				t.Fatalf("collector got %d exports, want 1", len(reqs))
			}

			if diff := cmp.Diff(want, summarize(t, reqs[0])); diff != "" {
				t.Errorf("export (-want +got):\n%s", diff)
			}

			if n := len(elsewhere.requests()); n != 0 {
				t.Errorf("the OTEL_* endpoint got %d exports, want none", n)
			}
		})
	}
}

// TestFailedExportIsMaskedInTheLog: a collector, or a proxy in front of it,
// may echo the request's headers in an error body, which the exporter's
// error quotes; Options.Redact masks it before the warning is logged.
func TestFailedExportIsMaskedInTheLog(t *testing.T) {
	const secret = "key-3f9a7c1e" //nolint:gosec // G101: a test value, not a credential

	c := newCollector(t, func(r *http.Request) (int, string) {
		return http.StatusBadRequest, "refused; you sent Authorization: " + r.Header.Get("Authorization")
	})

	var logs bytes.Buffer

	exportOnce(t, metrics.Options{
		Endpoint: c.URL,
		Headers:  map[string]string{"Authorization": "Bearer " + secret},
		Logger:   zerolog.New(&logs),
		Redact:   redact.NewValues(secret, "${secret:otlp_key}"),
	})

	if n := len(c.requests()); n != 1 {
		t.Fatalf("collector got %d exports, want 1", n)
	}

	l := logs.String()

	if !strings.Contains(l, "metrics export failed") || !strings.Contains(l, "Bearer ${secret:otlp_key}") {
		t.Errorf("log does not hold the masked failure:\n%s", l)
	}

	if strings.Contains(l, secret) {
		t.Errorf("log holds the header's value:\n%s", l)
	}
}

// childEnv marks the child process of TestOTELEnvHeadersNeverReachStderr.
const childEnv = "WAYFINDR_TEST_OTEL_STDERR_CHILD"

// TestOTELEnvHeadersNeverReachStderr: building a Sink while
// OTEL_EXPORTER_OTLP_HEADERS holds a malformed pair writes nothing of it to
// stderr. The exporter logs such a pair raw through OTel's global logger,
// which the package silences. OTel's default logger keeps the stderr the
// process started with, so swapping os.Stderr can't catch it: the test
// builds the Sink in a child process and reads the child's stderr.
func TestOTELEnvHeadersNeverReachStderr(t *testing.T) {
	if os.Getenv(childEnv) == "1" {
		s, err := metrics.New(metrics.Options{Endpoint: "http://127.0.0.1:4318"})

		if err != nil {
			t.Fatalf("metrics.New: %v", err)
		}

		s.Discard()

		return
	}

	// No "=", so the exporter's parser logs the whole pair.
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization: Bearer sk-secret")
	t.Setenv(childEnv, "1")

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(t.Context(), os.Args[0], //nolint:gosec // G204: the test binary itself
		"-test.run=^TestOTELEnvHeadersNeverReachStderr$", "-test.count=1", "-test.v")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	if err := cmd.Run(); err != nil {
		t.Fatalf("child: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}

	if !strings.Contains(stdout.String(), "--- PASS: TestOTELEnvHeadersNeverReachStderr") {
		t.Fatalf("the child did not run the test:\n%s", stdout.String())
	}

	if strings.Contains(stderr.String(), "sk-secret") {
		t.Errorf("stderr holds the header's value:\n%s", stderr.String())
	}
}

// TestShutdownCanceledMidExportAbortsTheRequest: canceling the context of
// Shutdown while its final export waits on the collector ends that export's
// request and returns, well before Timeout. The daemon cancels a replaced
// Sink's flush this way when its endpoint or headers change, and at the end
// of its shutdown budget.
func TestShutdownCanceledMidExportAbortsTheRequest(t *testing.T) {
	arrived := make(chan struct{}, 1)
	aborted := make(chan struct{}, 1)
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// Read the body, so the server notices the client go away.
		_, _ = io.Copy(io.Discard, r.Body)

		select {
		case arrived <- struct{}{}:
		default:
		}

		<-r.Context().Done()

		select {
		case aborted <- struct{}{}:
		default:
		}
	}))
	defer hang.Close()

	s, err := metrics.New(metrics.Options{Endpoint: hang.URL, Interval: time.Hour, Timeout: 10 * time.Minute})

	if err != nil {
		t.Fatalf("metrics.New: %v", err)
	}

	s.Call(metrics.Call{Connector: "github", Token: "laptop", Result: "ok"})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = s.Shutdown(ctx)
	}()

	select {
	case <-arrived:
	case <-time.After(15 * time.Second):
		t.Fatal("the final export never reached the collector")
	}

	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return once its context was canceled")
	}

	select {
	case <-aborted:
	case <-time.After(5 * time.Second):
		t.Error("the collector never saw the export's request end")
	}
}
