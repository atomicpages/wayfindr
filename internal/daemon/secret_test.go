package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"go.uber.org/goleak"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/daemon"
	"github.com/atomicpages/wayfindr/internal/setup"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

func TestSecretSetRecoversAConnectorWaitingOnItAndItsCallsSendTheValue(t *testing.T) {
	const value = "tok-3f9a7c1e-never-logged"
	fake := fakeupstream.StartStreamable(t, fakeupstream.V20251125)
	seen := &headerLog{}
	front := recordingProxy(t, fake.URL, seen)

	h := newHost(t)
	h.writeConfig(t, map[string]any{
		"server": map[string]any{"listen": freeAddr(t)},
		"connectors": map[string]any{
			"linear": map[string]any{
				"url":     front.URL,
				"headers": map[string]string{"Authorization": "Bearer ${secret:tok}"},
			},
		},
	})
	refuse := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no daemon") }
	if _, err := setup.Init(t.Context(), setup.Options{Env: h.env, Keychain: h.keychain, Dial: refuse, Logger: zerolog.Nop()}); err != nil {
		t.Fatalf("setup.Init: %v", err)
	}
	token, err := clienttoken.Read(t.Context(), h.env, h.paths)
	if err != nil {
		t.Fatalf("clienttoken.Read: %v", err)
	}

	logs := &syncBuffer{}
	opts := h.options(t)
	// Debug, so the resolver's per-reference lines are captured too.
	opts.Logger = zerolog.New(zerolog.MultiLevelWriter(logs, zerolog.NewTestWriter(t))).Level(zerolog.DebugLevel)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, err := daemon.New(ctx, opts)
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx) }()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: bearer{token: token, next: transport}}
	base := "http://" + d.Addr().String()

	// Without the secret, linear waits on it.
	deadline := time.Now().Add(15 * time.Second)
	for {
		s := getStatus(t, client, base+"/admin/status")
		if len(s.Connectors) == 1 && s.Connectors[0].Kind == upstream.KindMissingValue {
			if c := s.Connectors[0]; c.State != upstream.StateAuthError || c.Ref != "secret:tok" {
				t.Fatalf("linear = %+v, want auth_error waiting on secret:tok", c)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("linear never reported the missing secret; last status: %+v", s)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := seen.len(); n != 0 {
		t.Errorf("upstream saw %d requests before the secret was set, want none", n)
	}

	got := putSecret(t, client, base+"/admin/secrets/tok", value)

	want := admin.SecretSet{Name: "tok", Retried: []admin.Retried{{Name: "linear", State: upstream.StateReady}}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("PUT /admin/secrets/tok (-want +got):\n%s", diff)
	}

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:   base + "/mcp",
		HTTPClient: client,
		MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect to the daemon: %v", err)
	}
	searchUntilFound(t, cs, "echo", "linear.echo")
	before := seen.len()
	call(t, cs, "call_tool", map[string]any{"name": "linear.echo", "arguments": map[string]any{"text": "hi"}})
	calls := seen.since(before)
	if len(calls) == 0 {
		t.Fatal("upstream saw no request for the call")
	}
	for _, auth := range calls {
		if auth != "Bearer "+value {
			t.Errorf("upstream saw Authorization %q, want the secret's value", auth)
		}
	}

	if err := cs.Close(); err != nil {
		t.Errorf("close client session: %v", err)
	}
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Serve did not return after its context was cancelled")
	}
	log := logs.String()
	// The capture works: it holds the set and the reference's resolution.
	for _, want := range []string{`"message":"secret set"`, `"ref":"${secret:tok}"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the daemon log lacks %s; is the capture wired?", want)
		}
	}
	if strings.Contains(log, value) {
		t.Errorf("the daemon log contains the secret's value")
	}
}

func TestShutdownCancelsASecretSetWhoseRetryHangs(t *testing.T) {
	// The drain timeout and the grace after it (design §7.8), plus a margin.
	const budget = 10*time.Second + time.Second + 3*time.Second
	// Registered first, so it runs last: after the upstream is released and
	// closed.
	t.Cleanup(func() { goleak.VerifyNone(t) })

	// An upstream that accepts the connect and never answers it.
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case arrived <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(hang.Close)
	t.Cleanup(func() { close(release) })

	h := newHost(t)
	h.writeConfig(t, map[string]any{
		"server": map[string]any{"listen": freeAddr(t)},
		"connectors": map[string]any{
			"slow": map[string]any{
				"url":     hang.URL,
				"headers": map[string]string{"Authorization": "Bearer ${secret:tok}"},
			},
		},
	})
	refuse := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no daemon") }
	if _, err := setup.Init(t.Context(), setup.Options{Env: h.env, Keychain: h.keychain, Dial: refuse, Logger: zerolog.Nop()}); err != nil {
		t.Fatalf("setup.Init: %v", err)
	}
	token, err := clienttoken.Read(t.Context(), h.env, h.paths)
	if err != nil {
		t.Fatalf("clienttoken.Read: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, err := daemon.New(ctx, h.options(t))
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx) }()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: bearer{token: token, next: transport}}
	base := "http://" + d.Addr().String()

	deadline := time.Now().Add(15 * time.Second)
	for {
		s := getStatus(t, client, base+"/admin/status")
		if len(s.Connectors) == 1 && s.Connectors[0].Kind == upstream.KindMissingValue {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slow never reported the missing secret; last status: %+v", s)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// The set's retry connects to the upstream, which never answers.
	put := make(chan struct{})
	go func() {
		defer close(put)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, base+"/admin/secrets/tok", strings.NewReader(`{"value":"v"}`))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-arrived:
	case <-time.After(15 * time.Second):
		t.Fatal("the secret set never connected to the upstream")
	}

	start := time.Now()
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
		t.Logf("Serve returned %v after shutdown began", time.Since(start).Round(time.Millisecond))
	case <-time.After(budget):
		t.Fatalf("Serve did not return within %v of shutdown while a secret set was retrying", budget)
	}
	select {
	case <-put:
	case <-time.After(5 * time.Second):
		t.Error("the secret set's request never returned")
	}
}

// putSecret sets the secret at url to value and returns the response.
func putSecret(t *testing.T, client *http.Client, url, value string) admin.SecretSet {
	t.Helper()
	body, err := json.Marshal(admin.SecretValue{Value: value})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT %s: %s", url, resp.Status)
	}
	var s admin.SecretSet
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return s
}

// recordingProxy forwards to target and records each request's
// Authorization header in seen.
func recordingProxy(t *testing.T, target string, seen *headerLog) *httptest.Server {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.FlushInterval = -1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.add(r.Header.Get("Authorization"))
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// headerLog is the Authorization headers an upstream saw, in order.
type headerLog struct {
	mu   sync.Mutex
	seen []string
}

func (l *headerLog) add(v string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = append(l.seen, v)
}

func (l *headerLog) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.seen)
}

func (l *headerLog) since(i int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.seen[i:]...)
}

// syncBuffer is a bytes.Buffer safe for the daemon's concurrent log writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
