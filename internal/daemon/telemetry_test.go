package daemon_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/telemetry"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
)

// reports is a fake collector that keeps the usage reports it receives,
// as decoded and as sent.
type reports struct {
	mu  sync.Mutex
	got []telemetry.Report
	// sent holds each report's request body, to check what went over the
	// wire, fields the decoder drops included.
	sent []string
	errs []error
}

func collect(t *testing.T) (*reports, *httptest.Server) {
	t.Helper()
	rs := &reports{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep telemetry.Report
		body, err := io.ReadAll(r.Body)

		if err == nil {
			err = json.Unmarshal(body, &rep)
		}

		rs.mu.Lock()
		defer rs.mu.Unlock()

		if err != nil {
			rs.errs = append(rs.errs, err)
		}

		rs.got = append(rs.got, rep)
		rs.sent = append(rs.sent, string(body))
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	return rs, srv
}

func (rs *reports) list() []telemetry.Report {
	rs.mu.Lock()
	defer rs.mu.Unlock()

	return append([]telemetry.Report(nil), rs.got...)
}

// bodies are the request bodies the collector received, as sent.
func (rs *reports) bodies() []string {
	rs.mu.Lock()
	defer rs.mu.Unlock()

	return append([]string(nil), rs.sent...)
}

// wait waits until the collector has n reports.
func (rs *reports) wait(t *testing.T, n int) []telemetry.Report {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for len(rs.list()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("collector received %d reports, want %d", len(rs.list()), n)
		}

		time.Sleep(10 * time.Millisecond)
	}

	return rs.list()
}

// telemetrySwitch is a hook on the daemon's logger that closes Enabled or
// Disabled once the usage Reporter logs that it applied telemetry.enabled.
// It logs that under its lock, after the switch (Reporter.SetEnabled), so
// once the wait ends a call is counted by the new setting. It is the only
// mark of the switch a test has: a reload publishes the status and the
// retentions before it, and one of [telemetry] alone changes nothing after
// it that a test can see.
type telemetrySwitch struct {
	// Enabled and Disabled are closed once the daemon switched telemetry
	// on or off.
	Enabled, Disabled chan struct{}
	onOnce, offOnce   sync.Once
}

func newTelemetrySwitch() *telemetrySwitch {
	return &telemetrySwitch{Enabled: make(chan struct{}), Disabled: make(chan struct{})}
}

// Run implements zerolog.Hook.
func (s *telemetrySwitch) Run(_ *zerolog.Event, _ zerolog.Level, msg string) {
	switch msg {
	case "usage telemetry enabled; the daemon sends a daily usage report":
		s.onOnce.Do(func() { close(s.Enabled) })
	case "usage telemetry disabled":
		s.offOnce.Do(func() { close(s.Disabled) })
	}
}

// TestUsageReportCountsWithTheCallLogOffAndStopsWhenTurnedOff (ADR 0020): a
// release build with telemetry on sends its first report on the clock,
// with calls counted although the call log is off, and a reload that turns
// telemetry off sends nothing more.
func TestUsageReportCountsWithTheCallLogOffAndStopsWhenTurnedOff(t *testing.T) {
	rs, srv := collect(t)
	h := newHost(t)
	getenv := h.env.Getenv
	h.env.Getenv = func(k string) string {
		if k == telemetry.EndpointEnv {
			return srv.URL
		}

		return getenv(k)
	}
	clock := newFakeClock()
	opts, built := metricsOptions(t, h)
	sw := newTelemetrySwitch()
	opts.Logger = zerolog.New(zerolog.NewTestWriter(t)).Level(zerolog.InfoLevel).Hook(sw)
	opts.Version, opts.Commit = "v0.4.0", "2e3a922"
	opts.Clock = clock
	opts.Jitter = func() float64 { return 0 }
	opts.ReportDifficulty = 1
	listen := freeAddr(t)
	files := stdioConnector(t, fakeupstream.V20251125)
	cfg := func(enabled bool) map[string]any {
		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"calls":      map[string]any{"retention": "0s"},
			"telemetry":  map[string]any{"enabled": enabled},
			"metrics":    metricsTable(nil),
			"connectors": map[string]any{"files": files},
		}
	}
	r := serve(t, h, opts, cfg(true))
	r.waitStatus(t, "files synced", synced("files"))

	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})
	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})
	call(t, r.mcp, "search_tools", map[string]any{"query": "echo"})

	// With no jitter, the first report is due 5 minutes after startup.
	first := epoch.Add(5 * time.Minute)
	clock.waitArmed(t, first)
	clock.advance(5 * time.Minute)
	got := rs.wait(t, 1)[0]

	type summary struct {
		Version, Store       string
		Stdio, None          int
		Searches, OK         int64
		ClientsTotal         int64
		InstallIDFileWritten bool
	}

	var clients int64

	for _, n := range got.Clients {
		clients += n
	}

	_, statErr := os.Stat(h.paths.TelemetryIDFile())
	want := summary{Version: "v0.4.0", Store: "sqlite", Stdio: 1, None: 1, Searches: 1, OK: 2, ClientsTotal: 2, InstallIDFileWritten: true}
	gotSummary := summary{
		Version: got.Version, Store: got.Store,
		Stdio: got.Connectors.Transport.Stdio, None: got.Connectors.Auth.None,
		Searches: got.Searches, OK: got.Calls.OK, ClientsTotal: clients,
		InstallIDFileWritten: statErr == nil,
	}

	if diff := cmp.Diff(want, gotSummary); diff != "" {
		t.Errorf("first report (-want +got):\n%s", diff)
	}

	// The operator metrics see the same search: the hook feeds both.
	wantSearches := []point{{Labels: map[string]string{"kind": "search", "mode": "off", "result": "ok", "token": "default"}, Value: 1}}

	if diff := cmp.Diff(wantSearches, built.waitBuilt(t, 1)[0].collect(t)["wayfindr.searches"]); diff != "" {
		t.Errorf("wayfindr.searches beside the usage report (-want +got):\n%s", diff)
	}

	if !telemetry.Verify(got.InstallID, got.PoW.Date, got.PoW.Nonce, 1) {
		t.Errorf("first report's proof-of-work %+v does not verify", got.PoW)
	}

	// Turn telemetry off, and wait for the switch itself, which the
	// Reporter logs once telemetry.enabled is applied (telemetrySwitch).
	// The retention is no mark of it: Reload sets that before the switch.
	h.writeConfig(t, cfg(false))
	waitClosed(t, sw.Disabled, "the daemon never switched telemetry off")

	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})
	// The next report is due a day after the first; once its send has run,
	// the one after is armed.
	clock.waitArmed(t, first.Add(24*time.Hour))
	clock.advance(24 * time.Hour)
	clock.waitArmed(t, first.Add(48*time.Hour))

	if n := len(rs.list()); n != 1 {
		t.Errorf("collector received %d reports after telemetry was turned off, want 1", n)
	}

	rs.mu.Lock()
	defer rs.mu.Unlock()

	for _, err := range rs.errs {
		t.Errorf("collector could not decode a report: %v", err)
	}
}

// TestTurningTelemetryOnWhileRunningSendsTheNextReport: a daemon started
// with telemetry off counts nothing; a reload that turns it on counts from
// then, and the next scheduled report carries it (ADR 0020).
func TestTurningTelemetryOnWhileRunningSendsTheNextReport(t *testing.T) {
	rs, srv := collect(t)
	h := newHost(t)
	getenv := h.env.Getenv
	h.env.Getenv = func(k string) string {
		if k == telemetry.EndpointEnv {
			return srv.URL
		}

		return getenv(k)
	}
	clock := newFakeClock()
	opts := h.options(t)
	sw := newTelemetrySwitch()
	opts.Logger = zerolog.New(zerolog.NewTestWriter(t)).Level(zerolog.InfoLevel).Hook(sw)
	opts.Version, opts.Commit = "v0.4.0", "2e3a922"
	opts.Clock = clock
	opts.Jitter = func() float64 { return 0 }
	opts.ReportDifficulty = 1
	listen := freeAddr(t)
	files := stdioConnector(t, fakeupstream.V20251125)
	cfg := func(enabled bool) map[string]any {
		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"calls":      map[string]any{"retention": "1h"},
			"telemetry":  map[string]any{"enabled": enabled},
			"connectors": map[string]any{"files": files},
		}
	}
	r := serve(t, h, opts, cfg(false))
	r.waitStatus(t, "files synced", synced("files"))

	// Off: not counted.
	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})

	// Turn telemetry on, and wait for the switch itself, which the
	// Reporter logs once telemetry.enabled is applied (telemetrySwitch):
	// the call below must be counted by it. The retention is no mark of
	// the switch: Reload sets that before it.
	h.writeConfig(t, cfg(true))
	waitClosed(t, sw.Enabled, "the daemon never switched telemetry on")

	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})
	clock.waitArmed(t, epoch.Add(5*time.Minute))
	clock.advance(5 * time.Minute)
	got := rs.wait(t, 1)[0]

	if got.Calls.OK != 1 {
		t.Errorf("report counts %d ok calls, want 1: only the call after telemetry was turned on", got.Calls.OK)
	}

	if _, err := os.Stat(h.paths.TelemetryIDFile()); err != nil {
		t.Errorf("install ID file after the first report: %v", err)
	}
}
