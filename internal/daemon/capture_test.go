package daemon_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/gateway"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/drivers"
	"github.com/atomicpages/wayfindr/internal/telemetry"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// Capture as the daemon wires it (ADR 0026): the gateway reads the running
// config's [calls] once per call, so a reload applies from the next call;
// the call log expires payloads on its own clock, whatever the settings;
// the admin API opens them through the gateway; and nothing sealed reaches
// the daemon log, the operator metrics, or the usage report.
//
// The fake's echo, fail, and barrier tools carry no annotations, so their
// class is destructive: capture = ["@destructive"] captures them.

// captureCalls is an echo call's arguments: echoArgs(text) is sent, and
// the fake answers with it, as the call log sees both.
func echoArgs(text string) map[string]any { return map[string]any{"text": text} }

// callDetail reads GET /admin/calls/{id} through the daemon's admin API.
func (r running) callDetail(t *testing.T, id string) admin.CallDetail {
	t.Helper()

	d, err := admin.NewClient("http://"+r.addr, "", r.client).CallDetail(t.Context(), id)

	if err != nil {
		t.Fatalf("CallDetail(%s): %v", id, err)
	}

	return d
}

// resultText is the text of a captured result's one content block: the
// payload is the result's JSON as the agent got it.
func resultText(t *testing.T, payload string) string {
	t.Helper()

	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}

	if err := json.Unmarshal([]byte(payload), &res); err != nil || len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("the captured result %q is not one text block: %v", payload, err)
	}

	return res.Content[0].Text
}

// wantCapture checks a detail's capture state, that it carries a payload
// only when on, and that its cut flags are the row's.
func wantCapture(t *testing.T, got admin.CallDetail, want string, argsCut, resultCut bool) {
	t.Helper()

	if got.Capture != want || (got.Payload != nil) != (want == admin.CaptureOn) || got.ArgsCut != argsCut || got.ResultCut != resultCut {
		t.Fatalf("capture = %q, payload %+v, args_cut %v, result_cut %v; want %s, a payload only when on, and cut flags %v and %v",
			got.Capture, got.Payload, got.ArgsCut, got.ResultCut, want, argsCut, resultCut)
	}
}

// wantCaptured checks the detail of a captured call whose arguments were
// args and whose result was the fake's echo of them: capture is on, no
// payload was cut, and the payload opens to exactly that.
func wantCaptured(t *testing.T, got admin.CallDetail, args string) {
	t.Helper()
	wantCapture(t, got, admin.CaptureOn, false, false)

	if got.Payload.Arguments != args {
		t.Errorf("the arguments open to %q, want them as sent: %q", got.Payload.Arguments, args)
	}

	if text := resultText(t, got.Payload.Result); text != args {
		t.Errorf("the result opens to %q, want the upstream's echo of the arguments: %q", text, args)
	}
}

// wantNowhere fails, naming where, if text holds any of needles.
func wantNowhere(t *testing.T, where, text string, needles ...string) {
	t.Helper()

	for _, n := range needles {
		if strings.Contains(text, n) {
			t.Errorf("%s holds %q", where, n)
		}
	}
}

// leakForms is a fingerprint, as the admin API gives it in lowercase hex,
// in every form it could show in a log line, a JSON report, or a metric
// label: hex, raw, base64, and raw as a JSON string, the forms a logger or
// an encoder gives bytes.
func leakForms(hexFP string) []string {
	b, err := hex.DecodeString(hexFP)

	if err != nil {
		return []string{hexFP}
	}

	raw := string(b)
	escaped, _ := json.Marshal(raw)

	return []string{hexFP, raw, base64.StdEncoding.EncodeToString(b), strings.Trim(string(escaped), `"`)}
}

// wantNotOnDisk fails if one of the store's SQLite files holds needle in
// the clear: the database, and the write-ahead log or rollback journal, if
// either is left after the store closed.
func wantNotOnDisk(t *testing.T, h host, needle string) {
	t.Helper()

	for _, f := range []string{h.paths.DBFile(), h.paths.DBFile() + "-wal", h.paths.DBFile() + "-journal"} {
		b, err := os.ReadFile(f) //nolint:gosec // G304: the test's own store files

		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			t.Fatal(err)
		}

		if bytes.Contains(b, []byte(needle)) {
			t.Errorf("%s holds %q in the clear", filepath.Base(f), needle)
		}
	}
}

// seeder records calls in h's store before the daemon starts, as a daemon
// with capture on leaves them: each payload sealed under h's master key,
// bound to its own row and field by the AAD ADR 0026 lays out (the user,
// the row's id, and the field). That layout is built here from the record,
// not through the gateway, so the daemon's opener is checked against
// something independent of it.
type seeder struct {
	st     store.Store
	user   string
	sealer *secrets.Sealer
}

func newSeeder(t *testing.T, h host) *seeder {
	t.Helper()

	st, err := drivers.Open(t.Context(), "sqlite", h.paths.DBFile())

	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	user, err := st.EnsureUser(t.Context())

	if err != nil {
		t.Fatal(err)
	}

	sealer, _, err := secrets.Load(t.Context(), secrets.KeySources{
		Getenv:   h.env.Getenv,
		Keychain: h.keychain,
		KeyFile:  h.paths.KeyFile(),
		Logger:   zerolog.Nop(),
	})

	if err != nil {
		t.Fatalf("load the master key: %v", err)
	}

	return &seeder{st: st, user: user, sealer: sealer}
}

// aad is what a call's field payload is bound to, as the gateway binds it.
func (s *seeder) aad(id, field string) []byte {
	return secrets.AAD("calls", s.user, id, field)
}

// seal seals plain as the field payload (gateway.PayloadArgs or
// gateway.PayloadResult) of the user's call id.
func (s *seeder) seal(id, field, plain string) []byte {
	return s.sealer.Seal([]byte(plain), s.aad(id, field))
}

// opens reports whether sealed, the field payload of the user's call id,
// opens to plain.
func (s *seeder) opens(id, field string, sealed []byte, plain string) bool {
	got, err := s.sealer.Open(sealed, s.aad(id, field))

	return err == nil && string(got) == plain
}

// echo is the fake's answer to a call with args, as capture keeps the
// result: a text block holding them.
func (s *seeder) echo(args string) string {
	b, _ := json.Marshal(map[string]any{"content": []any{map[string]any{"type": "text", "text": args}}})

	return string(b)
}

// captured is a captured, ok call of files.echo that started ago before
// the fake clock's epoch, whose arguments were args and whose result was
// the fake's echo of them, both sealed, with no cut flag. The test may
// change the flags and the payloads before record.
func (s *seeder) captured(ago time.Duration, args string) store.Call {
	id := uuid.NewString()

	return store.Call{
		ID: id, Connector: "files", Tool: "echo",
		StartedAt: epoch.Add(-ago), Result: store.CallOK, Captured: true,
		ArgsSealed:   s.seal(id, gateway.PayloadArgs, args),
		ResultSealed: s.seal(id, gateway.PayloadResult, s.echo(args)),
	}
}

// record stores row for the local user.
func (s *seeder) record(t *testing.T, row store.Call) {
	t.Helper()
	row.UserID = s.user

	if err := s.st.RecordCall(t.Context(), row); err != nil {
		t.Fatalf("record the call %s: %v", row.ID, err)
	}
}

// close closes the store, so the daemon can start on it.
func (s *seeder) close(t *testing.T) {
	t.Helper()

	if err := s.st.Close(); err != nil {
		t.Fatal(err)
	}
}

// storedCall reads the call id from h's store, once the daemon has
// stopped, with every column: GetCall is the one read that returns
// payloads.
func storedCall(t *testing.T, h host, id string) store.Call {
	t.Helper()
	st, user := openStored(t, h)

	c, err := st.GetCall(t.Context(), user, id)

	if err != nil {
		t.Fatalf("GetCall(%s): %v", id, err)
	}

	return c
}

// storedState is what the store holds of a seeded call once the daemon
// has stopped: whether its payloads were cleared, and the cut flags it
// keeps either way.
type storedState struct {
	expired bool
	cut     bool
}

// wantStored checks each call's row as stored: there, still captured, its
// cut flags kept, its payloads cleared or not, and a kept one still opening
// to the arguments args and the echo of them.
func (s *seeder) wantStored(t *testing.T, st store.Store, args string, want map[string]storedState) {
	t.Helper()

	for id, w := range want {
		c, err := st.GetCall(t.Context(), s.user, id)

		if err != nil {
			t.Errorf("GetCall(%s): %v", id, err)

			continue
		}

		if !c.Captured || c.ArgsCut != w.cut || c.ResultCut != w.cut {
			t.Errorf("call %s: Captured %v, ArgsCut %v, ResultCut %v; want captured, with cut flags %v", id, c.Captured, c.ArgsCut, c.ResultCut, w.cut)
		}

		if got := c.ArgsSealed == nil && c.ResultSealed == nil; got != w.expired {
			t.Errorf("call %s: payloads cleared %v, want %v", id, got, w.expired)

			continue
		}

		if w.expired {
			continue
		}

		// The payload binds to its field: each opens only under its own.
		if !s.opens(id, gateway.PayloadArgs, c.ArgsSealed, args) || !s.opens(id, gateway.PayloadResult, c.ResultSealed, s.echo(args)) {
			t.Errorf("call %s: a kept payload no longer opens to the call's arguments and their echo", id)
		}
	}
}

// toolCalls is a proxy in front of an upstream that counts the tools/call
// requests it forwards: once one has arrived, the gateway has read that
// call's settings and dispatched it.
type toolCalls struct {
	*httptest.Server
	arrived atomic.Int64
}

func countToolCalls(t *testing.T, target string) *toolCalls {
	t.Helper()
	proxy := reverseProxy(t, target)
	c := &toolCalls{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Body != nil {
			body, err := io.ReadAll(r.Body)

			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)

				return
			}

			var req struct {
				Method string `json:"method"`
			}

			if json.Unmarshal(body, &req) == nil && req.Method == "tools/call" {
				c.arrived.Add(1)
			}

			r.Body = io.NopCloser(bytes.NewReader(body))
		}

		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		c.CloseClientConnections()
		c.Close()
	})

	return c
}

// waitArrived waits until the upstream has received n tools/call requests.
func (c *toolCalls) waitArrived(t *testing.T, n int64) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for c.arrived.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("the upstream received %d tools/call requests, want %d", c.arrived.Load(), n)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// inFlight is a call_tool call made in the background, so the test can act
// while it runs.
type inFlight struct{ err chan error }

// callToolInBackground calls tool with args on cs from a goroutine. The
// call outlives the test's context: one still held when the test fails
// ends with the fake.
func callToolInBackground(cs *mcp.ClientSession, tool string, args map[string]any) *inFlight {
	done := make(chan error, 1)

	go func() {
		_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "call_tool", Arguments: map[string]any{"name": tool, "arguments": args},
		})
		done <- err
	}()

	return &inFlight{err: done}
}

// wait fails the test unless the call returned without an error.
func (c *inFlight) wait(t *testing.T) {
	t.Helper()

	select {
	case err := <-c.err:
		if err != nil {
			t.Fatalf("the call made in the background: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the call made in the background never returned")
	}
}

// captureList is the [calls] capture list for a capture state: on is the
// class of the fake's tools, off is empty.
func captureList(state string) []string {
	if state == admin.CaptureOn {
		return []string{"@destructive"}
	}

	return []string{}
}

// TestCaptureAppliesFromTheNextCallAndACallKeepsTheSettingItBeganUnder
// (ADR 0026, A reload): the gateway reads the running config's capture
// settings once per call. A call that begins under one setting and ends
// after a reload to the other is captured by the setting it began under,
// and the next call, which begins after the reload, by the new one. The
// fake's barrier holds the first call until a second arrives, so the
// reload lands while the first is in flight.
func TestCaptureAppliesFromTheNextCallAndACallKeepsTheSettingItBeganUnder(t *testing.T) {
	tests := []struct {
		name     string
		start    string
		reloaded string
	}{
		{"on, then off", admin.CaptureOn, admin.CaptureOff},
		{"off, then on", admin.CaptureOff, admin.CaptureOn},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHost(t)
			up := fakeupstream.StartStreamable(t, fakeupstream.V20251125, fakeupstream.WithBarrier(2))
			calls := countToolCalls(t, up.URL)
			listen := freeAddr(t)
			cfg := func(retention string, capture []string) map[string]any {
				return map[string]any{
					"server":     map[string]any{"listen": listen},
					"calls":      map[string]any{"retention": retention, "capture": capture},
					"connectors": map[string]any{"files": map[string]any{"url": calls.URL}},
				}
			}
			r := serve(t, h, h.options(t), cfg("1h", captureList(tt.start)))
			r.waitStatus(t, "files synced", synced("files"))

			// The call that straddles the reload: the barrier holds it
			// once it reaches the upstream, which is after the gateway
			// read its settings.
			const before, after = `{"text":"before the reload"}`, `{"text":"after the reload"}`
			straddling := callToolInBackground(r.mcp, "files.barrier", echoArgs("before the reload"))
			calls.waitArrived(t, 1)

			// The retention change marks when the reload has made the new
			// config the running one, which the gateway reads per call.
			h.writeConfig(t, cfg("2h", captureList(tt.reloaded)))
			r.waitRetention(t, "2h0m0s")

			// The next call begins under the reloaded config, and is the
			// second at the barrier, which releases both.
			if got := call(t, r.mcp, "call_tool", map[string]any{"name": "files.barrier", "arguments": echoArgs("after the reload")}); got != after {
				t.Fatalf("the barrier answered %q, want the echo %q", got, after)
			}

			straddling.wait(t)

			rows := r.waitCalls(t, 2).Calls

			if len(rows) != 2 || !rows[1].StartedAt.Before(rows[0].StartedAt) {
				t.Fatalf("calls = %+v, want the one from before the reload listed under the one after", rows)
			}

			for _, c := range []struct {
				id, args, capture string
			}{{rows[1].ID, before, tt.start}, {rows[0].ID, after, tt.reloaded}} {
				d := r.callDetail(t, c.id)
				wantCapture(t, d, c.capture, false, false)

				if c.capture == admin.CaptureOn {
					wantCaptured(t, d, c.args)
				}
			}
		})
	}
}

// TestCapturedPayloadsExpireAtStartupAndEveryHourWhateverTheSettings (ADR
// 0026, Retention): at startup and on the hourly pass, the payloads of
// calls older than capture_retention are cleared, and their rows stay,
// keeping captured and their cut flags. The prune runs with capture off,
// and with the call log off (calls.retention = "0s"), when no row is
// deleted and nothing new is recorded. A reload's capture_retention is
// read by the next prune, and only then: a call it straddles, younger than
// the old retention and older than the new one, is kept until that prune
// and cleared by it.
func TestCapturedPayloadsExpireAtStartupAndEveryHourWhateverTheSettings(t *testing.T) {
	tests := []struct {
		name string
		// calls is [calls] at startup; reloaded is [calls] after the
		// first hourly prune, nil for no reload.
		calls, reloaded map[string]any
		// logOff is whether the call log is off: a call made then is
		// recorded nowhere.
		logOff bool
		// oldest, middle, and newest are how long before the clock's
		// epoch each of the three rows started. The oldest is past
		// capture_retention at startup, the middle at the first hourly
		// prune, and the newest only at the prune after that.
		oldest, middle, newest time.Duration
	}{
		{
			name:     "capture off",
			calls:    map[string]any{"retention": "720h", "capture": []string{}, "capture_retention": "4h"},
			reloaded: map[string]any{"retention": "719h", "capture": []string{}, "capture_retention": "2h"},
			// The newest call straddles the reload: 3h old at the prune
			// after it, under the 4h it was kept by so far and over the
			// 2h just reloaded.
			oldest: 5 * time.Hour,
			middle: 3*time.Hour + 30*time.Minute,
			newest: time.Hour,
		},
		{
			name:   "log off",
			calls:  map[string]any{"retention": "0s", "capture": []string{"@destructive"}, "capture_retention": "2h"},
			logOff: true,
			oldest: 3 * time.Hour,
			middle: 90 * time.Minute,
			newest: 30 * time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHost(t)
			listen := freeAddr(t)
			files := stdioConnector(t, fakeupstream.V20251125)
			cfg := func(calls map[string]any) map[string]any {
				return map[string]any{
					"server":     map[string]any{"listen": listen},
					"calls":      calls,
					"connectors": map[string]any{"files": files},
				}
			}
			initHost(t, h, cfg(tt.calls))

			// Three captured calls, in age order: the first older than
			// the capture retention at startup, the second at the first
			// hourly prune, and the third at neither. The oldest was cut
			// at capture_max_bytes.
			sd := newSeeder(t, h)
			const args = `{"text":"the payload"}`
			old := sd.captured(tt.oldest, args)
			old.ArgsCut, old.ResultCut = true, true
			sd.record(t, old)
			sd.record(t, sd.captured(tt.middle, args))
			sd.record(t, sd.captured(tt.newest, args))
			sd.close(t)

			clock := newFakeClock()
			logs := &syncBuffer{}
			opts := h.options(t)
			opts.Clock = clock

			// Debug, so a prune that changed something is in the log to
			// be counted, and one that changed nothing is seen not to be.
			opts.Logger = zerolog.New(zerolog.MultiLevelWriter(logs, zerolog.NewTestWriter(t))).Level(zerolog.DebugLevel)
			r := start(t, h, opts)

			// Each hourly writer arms its timer once its startup prune is
			// done.
			clock.waitPruned(t, epoch.Add(time.Hour))

			// The three rows, oldest first, as the daemon lists them.
			byAge := func(t *testing.T) []admin.Call {
				t.Helper()
				rows := r.waitCalls(t, 3).Calls

				if len(rows) != 3 {
					t.Fatalf("the call log lists %d calls, want the three rows kept", len(rows))
				}

				return []admin.Call{rows[2], rows[1], rows[0]}
			}

			// pruned is how many prunes changed a payload so far: the
			// startup one, which cleared the oldest call's.
			pruned := 1

			// nextHour moves the clock over the next hourly prune, and
			// waits until every hourly writer has armed the one after it.
			hour := 0
			nextHour := func(t *testing.T) {
				t.Helper()
				hour++
				clock.advance(time.Hour)
				clock.waitPruned(t, epoch.Add(time.Duration(hour+1)*time.Hour))
			}

			rows := byAge(t)
			oldest, middle, newest := rows[0], rows[1], rows[2]
			wantCapture(t, r.callDetail(t, oldest.ID), admin.CaptureExpired, true, true)
			wantCaptured(t, r.callDetail(t, middle.ID), args)
			wantCaptured(t, r.callDetail(t, newest.ID), args)

			if tt.logOff {
				// With the log off nothing is recorded, a captured call
				// included: the three rows stay the only ones.
				r.waitStatus(t, "files synced", synced("files"))
				call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo", "arguments": echoArgs("not recorded")})

				if rows := r.calls(t); rows.Retention != "0s" || len(rows.Calls) != 3 {
					t.Fatalf("with the log off: retention %s and %d calls, want 0s and the three rows", rows.Retention, len(rows.Calls))
				}
			}

			// An hour on, the middle call is older than the capture
			// retention; the newest is not.
			nextHour(t)
			pruned++

			rows = byAge(t)
			oldest, middle, newest = rows[0], rows[1], rows[2]
			wantCapture(t, r.callDetail(t, oldest.ID), admin.CaptureExpired, true, true)
			wantCapture(t, r.callDetail(t, middle.ID), admin.CaptureExpired, false, false)
			wantCaptured(t, r.callDetail(t, newest.ID), args)

			if tt.reloaded != nil {
				// A shorter capture_retention applies at the next prune,
				// and not before it: the reload leaves the newest call,
				// still under the 4h so far, as it is.
				h.writeConfig(t, cfg(tt.reloaded))
				r.waitRetention(t, "719h0m0s")
				wantCaptured(t, r.callDetail(t, newest.ID), args)

				// At that prune the call is 3h old: past the 2h just
				// reloaded, and still under the 4h, so a reload that
				// left capture_retention alone would keep it.
				nextHour(t)
				pruned++
			} else {
				// Under the same capture_retention, the newest call is
				// older than it an hour later too.
				nextHour(t)
				pruned++
			}

			if got := r.callDetail(t, newest.ID); got.Capture != admin.CaptureExpired {
				t.Fatalf("at the second hourly prune: the newest call's capture = %q, payload %+v, want expired", got.Capture, got.Payload)
			}

			// A prune that changes nothing is not logged: with every
			// payload gone, the next hourly prune says nothing, and no
			// prune failed.
			nextHour(t)

			logged := logs.String()

			if got := strings.Count(logged, `"message":"pruned call payloads"`); got != pruned {
				t.Errorf("the log has %d lines for a payload prune that changed something, want %d:\n%s", got, pruned, logged)
			}

			if strings.Contains(logged, `"message":"prune call payloads"`) {
				t.Errorf("a payload prune was logged as failed:\n%s", logged)
			}

			// What the store holds, once the daemon has stopped: the rows
			// are all there, each still saying it was captured, with its
			// cut flags, and no payload left.
			r.stop()
			st, _ := openStored(t, h)
			sd.wantStored(t, st, args, map[string]storedState{
				oldest.ID: {expired: true, cut: true},
				middle.ID: {expired: true},
				newest.ID: {expired: true},
			})
		})
	}
}

// TestAReloadAppliesTheRetentionsBeforeItWaitsOnAConnect (ADR 0026, A
// reload): Reload makes the new config the running one before Manager.Apply
// waits on connects, so a call made in that window, which can last the
// connect timeout, is captured by the new [calls]; the call log must keep
// and prune by that table meanwhile, not by the old retentions. A connect
// that never answers holds the reload there: the call log already reports
// the new calls.retention, and the hourly prune, moved into the window,
// clears a payload by the new capture_retention that the old one kept.
func TestAReloadAppliesTheRetentionsBeforeItWaitsOnAConnect(t *testing.T) {
	// An upstream that accepts the connect and never answers it.
	arrived := make(chan struct{}, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case arrived <- struct{}{}:
		default:
		}

		select {
		case <-r.Context().Done():
		case <-released:
		}
	}))
	t.Cleanup(hang.Close)
	t.Cleanup(release)

	h := newHost(t)
	listen := freeAddr(t)
	cfg := func(calls map[string]any, slow bool) map[string]any {
		connectors := map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)}

		if slow {
			connectors["slow"] = map[string]any{"url": hang.URL}
		}

		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"calls":      calls,
			"connectors": connectors,
		}
	}
	initHost(t, h, cfg(map[string]any{"retention": "720h", "capture": []string{"@destructive"}, "capture_retention": "4h"}, false))

	// A captured call 90m before the clock's epoch: kept at startup, and
	// 2h30m old at the first hourly prune, under the capture retention at
	// startup and past the one the reload brings.
	sd := newSeeder(t, h)
	const args = `{"text":"the payload"}`
	straddling := sd.captured(90*time.Minute, args)
	sd.record(t, straddling)
	sd.close(t)

	clock := newFakeClock()
	opts := h.options(t)
	opts.Clock = clock
	r := start(t, h, opts)
	r.waitStatus(t, "files synced", synced("files"))

	// Each hourly writer arms its timer once its startup prune is done.
	clock.waitPruned(t, epoch.Add(time.Hour))

	if got := r.calls(t).Retention; got != "720h0m0s" {
		t.Fatalf("before the reload the call log's retention = %s, want 720h0m0s", got)
	}

	wantCaptured(t, r.callDetail(t, straddling.ID), args)

	// The reload adds slow, whose connect hangs, and shortens both
	// retentions. Once slow's connect has reached the upstream, the
	// reload is in Apply, waiting on it.
	h.writeConfig(t, cfg(map[string]any{"retention": "719h", "capture": []string{"@destructive"}, "capture_retention": "2h"}, true))

	select {
	case <-arrived:
	case <-time.After(15 * time.Second):
		t.Fatal("the reload never connected to slow")
	}

	if got := r.calls(t).Retention; got != "719h0m0s" {
		t.Errorf("with the reload waiting on slow's connect, the call log's retention = %s, want the reloaded 719h0m0s", got)
	}

	// The hourly prune, moved into the window, goes by the reloaded
	// capture_retention: the call is then 2h30m old, past the 2h and
	// still under the 4h.
	clock.advance(time.Hour)
	clock.waitPruned(t, epoch.Add(2*time.Hour))
	wantCapture(t, r.callDetail(t, straddling.ID), admin.CaptureExpired, false, false)

	// The connect fails once it is answered with nothing, and the reload,
	// which only waited on it, ends.
	release()
	r.waitStatus(t, "slow settled", func(s admin.Status) bool {
		c, ok := connector(s, "slow")

		return ok && c.State != upstream.StateStarting
	})
}

// TestCapturedCallsAreDeletedWithTheirPayloadsOnceTheirRowIsOlderThanTheRetention:
// with a capture_retention longer than the retention, the payload prune
// spares a call older than the retention, so the row prune takes the row,
// and with it its payloads; a younger call keeps both.
func TestCapturedCallsAreDeletedWithTheirPayloadsOnceTheirRowIsOlderThanTheRetention(t *testing.T) {
	h := newHost(t)
	initHost(t, h, map[string]any{
		"server": map[string]any{"listen": freeAddr(t)},
		"calls":  map[string]any{"retention": "2h", "capture_retention": "168h"},
	})

	sd := newSeeder(t, h)
	const args = `{"text":"kept"}`
	old := sd.captured(3*time.Hour, args)
	sd.record(t, old)
	kept := sd.captured(30*time.Minute, args)
	sd.record(t, kept)
	sd.close(t)

	clock := newFakeClock()
	opts := h.options(t)
	opts.Clock = clock
	r := start(t, h, opts)
	// Each hourly writer arms its timer once its startup prune is done.
	clock.waitPruned(t, epoch.Add(time.Hour))

	rows := r.waitCalls(t, 1).Calls

	if len(rows) != 1 || rows[0].ID != kept.ID {
		t.Fatalf("after the startup prune the call log lists %+v, want only the call from 30m ago", rows)
	}

	wantCaptured(t, r.callDetail(t, kept.ID), args)

	// The older row is gone from the store, and with it its payloads;
	// the kept row still holds both of its own.
	r.stop()
	st, user := openStored(t, h)

	if _, err := st.GetCall(t.Context(), user, old.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetCall of the deleted call = %v, want ErrNotFound", err)
	}

	sd.wantStored(t, st, args, map[string]storedState{kept.ID: {}})
}

// TestAdminCallDetailOpensPayloadsThroughTheDaemonAndSaysWhyABlobDoesNotOpen
// (ADR 0026, Who opens a payload): the daemon hands the admin API the
// gateway's opener. A captured call's detail returns its arguments and
// result, opened; a row capture never selected reads off; and a blob that
// is not this row's in this field, and one of a format this build can't
// open, are the fixed 500 with nothing of the payload, on the wire or in
// the daemon log. The log names the call once, with the reason the daemon's
// opener gave, tampered or unknown_format, and never the error's text.
func TestAdminCallDetailOpensPayloadsThroughTheDaemonAndSaysWhyABlobDoesNotOpen(t *testing.T) {
	const secret = "s3cret-5d2a"

	h := newHost(t)
	initHost(t, h, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"calls":      map[string]any{"capture": []string{"@destructive"}},
		"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)},
	})

	// Each unopened row holds, or seems to hold, a payload with the secret
	// in it.
	const plain = `{"text":"` + secret + `"}`
	sd := newSeeder(t, h)

	flipped := sd.captured(time.Hour, plain)
	flipped.ArgsSealed[len(flipped.ArgsSealed)-1] ^= 0x01

	// Another row's blob, sealed for that row: it is not this row's.
	other := sd.captured(time.Hour, plain)
	swapped := sd.captured(time.Hour, plain)
	swapped.ArgsSealed = other.ArgsSealed

	// The other field's blob: the row's own arguments, where its result goes.
	crossed := sd.captured(time.Hour, plain)
	crossed.ResultSealed = crossed.ArgsSealed

	// A blob of a format this build can't open: 0x01 is the only version
	// byte the sealer opens.
	unknownFormat := sd.captured(time.Hour, plain)
	unknownFormat.ArgsSealed[0] = 0x02

	// Each with the reason the daemon log names for it: the words of ADR
	// 0026, written out rather than taken from admin's constants, so that
	// renaming those fails here instead of following the code along.
	unopened := []struct {
		name   string
		id     string
		reason string
	}{
		{"a flipped byte", flipped.ID, "tampered"},
		{"another row's blob", swapped.ID, "tampered"},
		{"the other field's blob", crossed.ID, "tampered"},
		{"a version byte of 0x02", unknownFormat.ID, "unknown_format"},
	}

	never := store.Call{ID: uuid.NewString(), Connector: "files", Tool: "echo", StartedAt: epoch.Add(-time.Hour), Result: store.CallOK}

	for _, row := range []store.Call{flipped, swapped, crossed, unknownFormat, other, never} {
		sd.record(t, row)
	}

	sd.close(t)

	logs := &syncBuffer{}
	opts := h.options(t)

	// On the fake clock, so the seeded rows, an hour old at its epoch,
	// are younger than the capture retention and keep their payloads.
	opts.Clock = newFakeClock()

	// Debug, so what a prune or a report says at that level is read too.
	opts.Logger = zerolog.New(zerolog.MultiLevelWriter(logs, zerolog.NewTestWriter(t))).Level(zerolog.DebugLevel)
	r := start(t, h, opts)
	r.waitStatus(t, "files synced", synced("files"))

	// A call the gateway captures for real.
	const args = `{"text":"hello ` + secret + `"}`
	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo", "arguments": echoArgs("hello " + secret)})

	rows := r.waitCalls(t, 7).Calls
	i := slices.IndexFunc(rows, func(c admin.Call) bool { return c.DurationMS != nil })

	if i < 0 {
		t.Fatalf("the call log lists %+v, want the call the gateway made", rows)
	}

	made := rows[i]
	wantCaptured(t, r.callDetail(t, made.ID), args)
	wantCapture(t, r.callDetail(t, never.ID), admin.CaptureOff, false, false)

	// The blob swapped holds was sealed for this row, and opens here:
	// the 500s come from the row binding, not from the key.
	wantCaptured(t, r.callDetail(t, other.ID), plain)

	// Each blob that does not open is the fixed 500, which says nothing
	// of the payload.
	c := admin.NewClient("http://"+r.addr, "", r.client)

	for _, tt := range unopened {
		_, err := c.CallDetail(t.Context(), tt.id)

		ae := (*admin.APIError)(nil)

		if statusOf(err) != http.StatusInternalServerError || !errors.As(err, &ae) || ae.Message != "call payloads unavailable; see the daemon log" {
			t.Errorf("%s: CallDetail = %v, want the fixed 500", tt.name, err)

			continue
		}

		wantNowhere(t, "the 500 for "+tt.name, err.Error(), secret)
	}

	// The daemon log names each call once, on the admin API's fixed line,
	// with the reason the opener gave; the line carries nothing else, so
	// no error text, and the log holds nothing of the payload.
	logged := logs.String()

	for _, tt := range unopened {
		lines := slices.DeleteFunc(strings.Split(logged, "\n"), func(l string) bool { return !strings.Contains(l, tt.id) })

		var line map[string]any

		if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &line) != nil {
			t.Errorf("%s: the log lines naming the call are %q, want the admin API's one fixed line", tt.name, lines)

			continue
		}

		want := map[string]any{
			"level": "error", "call_id": tt.id, "reason": tt.reason, "message": "open call payloads failed",
		}

		if diff := cmp.Diff(want, line); diff != "" {
			t.Errorf("%s: the log line for the call (-want +got):\n%s", tt.name, diff)
		}
	}

	// Nor the error's text, in the sealer's words or the opener's: the
	// lines above have no error field, and none of these is anywhere.
	wantNowhere(t, "the daemon log", logged, secret, `"error":`, "open sealed value", "unknown sealed format version", "message authentication failed", "payload of call")

	// Once the daemon has stopped, the gateway's row holds the arguments
	// sealed, nowhere in the clear, in the row or in the store's files.
	r.stop()

	stored := storedCall(t, h, made.ID)
	b, _ := json.Marshal(stored)

	wantNowhere(t, "the stored row", string(b), secret)
	wantNotOnDisk(t, h, secret)

	if !stored.Captured || stored.ArgsSealed == nil || stored.ResultSealed == nil {
		t.Errorf("the stored call: Captured %v, args %x, result %x, want both sealed", stored.Captured, stored.ArgsSealed, stored.ResultSealed)
	}
}

// TestACapturedSentinelReachesNoLogMetricOrUsageReport (ADR 0026, Nothing
// sealed reaches anything else): a call whose arguments and result carry a
// sentinel, made through the gateway with the fake's echo, keeps it in the
// sealed columns alone, where the admin API opens it. The daemon log, the
// operator metrics, and the usage report hold neither it nor the call's
// fingerprints. A tool_error's text, which the call log keeps as it always
// did (ADR 0014), is in its row and in its sealed result, and nowhere else.
func TestACapturedSentinelReachesNoLogMetricOrUsageReport(t *testing.T) {
	const (
		secret = "s3cret-9c4e"
		marker = "markr-1b7f"
	)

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
	logs := &syncBuffer{}

	// Debug, so what a prune or a report says at that level is read too.
	opts.Logger = zerolog.New(zerolog.MultiLevelWriter(logs, zerolog.NewTestWriter(t))).Level(zerolog.DebugLevel)
	opts.Version, opts.Commit = "v0.4.0", "2e3a922"
	opts.Clock = clock
	opts.Jitter = func() float64 { return 0 }
	opts.ReportDifficulty = 1
	r := serve(t, h, opts, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"calls":      map[string]any{"capture": []string{"@destructive"}},
		"telemetry":  map[string]any{"enabled": true},
		"metrics":    metricsTable(nil),
		"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125, fakeupstream.WithFailingTool())},
	})
	r.waitStatus(t, "files synced", synced("files"))

	const echo = `{"text":"` + secret + `"}`
	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo", "arguments": echoArgs(secret)})

	// The fake's fail answers an isError result whose text is its
	// message argument.
	res, err := r.mcp.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "call_tool", Arguments: map[string]any{"name": "files.fail", "arguments": map[string]any{"message": marker}},
	})

	if err != nil || !res.IsError {
		t.Fatalf("call_tool files.fail: %v, isError %v, want an isError result", err, res.IsError)
	}

	rows := r.waitCalls(t, 2).Calls
	i := slices.IndexFunc(rows, func(c admin.Call) bool { return c.Tool == "echo" })
	j := slices.IndexFunc(rows, func(c admin.Call) bool { return c.Tool == "fail" })

	if i < 0 || j < 0 {
		t.Fatalf("the call log lists %+v, want the calls to files.echo and files.fail", rows)
	}

	captured, failed := rows[i], rows[j]

	// The listing is metadata: the sentinel is nowhere in it, and the
	// marker only as the error excerpt the call log has always kept.
	listed, _ := json.Marshal(rows)
	wantNowhere(t, "the call listing", string(listed), secret)

	if failed.Result != store.CallToolError || !strings.Contains(failed.Error, marker) {
		t.Errorf("the tool_error call: result %s, error %q, want tool_error with the marker as its excerpt", failed.Result, failed.Error)
	}

	// Both open through the admin API, sentinel and all.
	wantCaptured(t, r.callDetail(t, captured.ID), echo)

	detail := r.callDetail(t, failed.ID)
	wantCapture(t, detail, admin.CaptureOn, false, false)

	if detail.Payload.Arguments != `{"message":"`+marker+`"}` || resultText(t, detail.Payload.Result) != marker {
		t.Errorf("the tool_error call opens to %q and %q, want the message sent and the isError result", detail.Payload.Arguments, detail.Payload.Result)
	}

	// The usage report, as sent.
	clock.waitArmed(t, epoch.Add(5*time.Minute))
	clock.advance(5 * time.Minute)

	if got := rs.wait(t, 1)[0]; got.Calls.OK != 1 || got.Calls.ToolError != 1 {
		t.Errorf("the usage report counts ok %d and tool_error %d calls, want one of each", got.Calls.OK, got.Calls.ToolError)
	}

	// The operator metrics, as the Sink holds them.
	points := built.waitBuilt(t, 1)[0].collect(t)
	want := map[string][]point{
		"wayfindr.calls": {
			{Labels: map[string]string{"connector": "files", "result": "ok", "token": "default", "tool": "echo"}, Value: 1},
			{Labels: map[string]string{"connector": "files", "result": "tool_error", "token": "default", "tool": "fail"}, Value: 1},
		},
		"wayfindr.call.duration": {
			{Labels: map[string]string{"connector": "files", "tool": "echo"}, Value: 1},
			{Labels: map[string]string{"connector": "files", "tool": "fail"}, Value: 1},
		},
	}

	for name, w := range want {
		if diff := cmp.Diff(w, points[name]); diff != "" {
			t.Errorf("%s (-want +got):\n%s", name, diff)
		}
	}

	if ps, ok := points["wayfindr.call.errors"]; ok {
		t.Errorf("wayfindr.call.errors = %+v, want no points", ps)
	}

	// Neither the sentinel, nor the marker, nor a fingerprint of either
	// call's payloads reaches the log, the report, or the metrics.
	needles := []string{secret, marker}

	for _, row := range []admin.Call{captured, failed} {
		if row.ArgsFP == "" || row.ResultFP == "" {
			t.Fatalf("call %s: fingerprints %q and %q, want both: each call sent arguments and got a result", row.ID, row.ArgsFP, row.ResultFP)
		}

		needles = append(needles, leakForms(row.ArgsFP)...)
		needles = append(needles, leakForms(row.ResultFP)...)
	}

	wantNowhere(t, "the daemon log", logs.String(), needles...)
	wantNowhere(t, "the usage report", strings.Join(rs.bodies(), "\n"), needles...)
	wantNowhere(t, "the operator metrics", fmt.Sprint(points), needles...)

	// Once the daemon has stopped, the sentinel is in the sealed columns
	// alone: nowhere else in the row, nowhere in the store's files.
	r.stop()

	stored := storedCall(t, h, captured.ID)
	b, _ := json.Marshal(stored)

	wantNowhere(t, "the stored row", string(b), secret)
	wantNotOnDisk(t, h, secret)

	if !stored.Captured || stored.ArgsSealed == nil || stored.ResultSealed == nil {
		t.Errorf("the stored call: Captured %v, args %x, result %x, want both sealed", stored.Captured, stored.ArgsSealed, stored.ResultSealed)
	}
}

// TestMetricsOfACapturedCallAreWhatTheyWere (ADR 0026): a captured call
// gives the operator metrics the points every ok call gives, labeled as
// before. The metrics read six fields of a call, never its row, so a row
// that carries sealed payloads and fingerprints changes none of them.
func TestMetricsOfACapturedCallAreWhatTheyWere(t *testing.T) {
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	r := serve(t, h, opts, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"calls":      map[string]any{"capture": []string{"@destructive"}},
		"metrics":    metricsTable(nil),
		"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)},
	})
	r.waitStatus(t, "files synced", synced("files"))

	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo", "arguments": echoArgs("captured")})

	row := r.waitCalls(t, 1).Calls[0]

	if d := r.callDetail(t, row.ID); d.Capture != admin.CaptureOn {
		t.Fatalf("the call's capture = %q, want on: the metrics must see a row that carries payloads", d.Capture)
	}

	got := built.waitBuilt(t, 1)[0].collect(t)
	want := map[string][]point{
		"wayfindr.calls": {
			{Labels: map[string]string{"connector": "files", "result": "ok", "token": "default", "tool": "echo"}, Value: 1},
		},
		"wayfindr.call.duration": {
			{Labels: map[string]string{"connector": "files", "tool": "echo"}, Value: 1},
		},
	}

	for name, w := range want {
		if diff := cmp.Diff(w, got[name]); diff != "" {
			t.Errorf("%s of a captured call (-want +got):\n%s", name, diff)
		}
	}

	if ps, ok := got["wayfindr.call.errors"]; ok {
		t.Errorf("wayfindr.call.errors = %+v, want no points", ps)
	}
}
