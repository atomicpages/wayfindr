package upstream_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

func TestRefusedCallIsUnreachableAndNextCallReconnects(t *testing.T) {
	for _, version := range fakeupstream.Versions() {
		t.Run(version, func(t *testing.T) {
			p := startProxy(t, fakeupstream.StartStreamable(t, version).URL, "")
			m, rec := newManager(t, nil)
			m.Apply(context.Background(), config.Connectors{"c": {URL: config.Template(p.URL())}})
			rec.reset()

			p.stop()
			_, err := m.Call(context.Background(), "c", fakeupstream.ToolEcho, nil)
			if !errors.Is(err, upstream.ErrUnreachable) {
				t.Errorf("Call while refused: err = %v, want ErrUnreachable", err)
			}
			if got := statusOf(t, m, "c").State; got != upstream.StateUnreachable {
				t.Errorf("state while refused = %q, want unreachable", got)
			}

			p.restart()
			if _, err := m.Call(context.Background(), "c", fakeupstream.ToolEcho, nil); err != nil {
				t.Errorf("Call after the upstream is back: %v", err)
			}
			wantStates := []upstream.State{upstream.StateUnreachable, upstream.StateReady}
			if diff := cmp.Diff(wantStates, rec.of("c")); diff != "" {
				t.Errorf("OnStateChanged (-want +got):\n%s", diff)
			}
		})
	}
}

// needsAuthErr is what the auth RoundTripper returns when the user must
// authorize: it carries the link that starts the flow.
type needsAuthErr struct {
	link   string
	stepUp bool
}

func (e *needsAuthErr) Error() string                         { return "no token" }
func (e *needsAuthErr) NeedsAuth() (link string, stepUp bool) { return e.link, e.stepUp }

// authConfigErr is what the auth RoundTripper returns for a config that
// can't work.
type authConfigErr struct{}

func (authConfigErr) Error() string    { return "authorization server does not support PKCE" }
func (authConfigErr) AuthConfig() bool { return true }

// authStub is an AuthTransport that fails every request with err once err
// is set, as the auth broker does without a usable credential.
type authStub struct {
	mu  sync.Mutex
	err error
}

func (a *authStub) fail(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.err = err
}

func (a *authStub) transport(_ string, next http.RoundTripper) http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		a.mu.Lock()
		err := a.err
		a.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return next.RoundTrip(r)
	})
}

func TestAuthFailuresAreTypedAndMoveState(t *testing.T) {
	const link = "http://127.0.0.1:7777/auth/c"
	tests := []struct {
		name      string
		err       error
		wantIs    error
		wantState upstream.State
	}{
		{"needs auth", &needsAuthErr{link: link}, upstream.ErrNeedsAuth, upstream.StateNeedsAuth},
		{"step-up", &needsAuthErr{link: link, stepUp: true}, upstream.ErrNeedsAuth, upstream.StateNeedsAuth},
		{"auth config", authConfigErr{}, upstream.ErrAuthConfig, upstream.StateAuthError},
	}
	for _, version := range []string{fakeupstream.V20251125, fakeupstream.V20260728} {
		for _, tt := range tests {
			for _, when := range []string{"at connect", "mid-session"} {
				t.Run(version+"/"+tt.name+"/"+when, func(t *testing.T) {
					srv := fakeupstream.StartStreamable(t, version)
					stub := &authStub{}
					m, rec := newManager(t, nil, func(o *upstream.Options) { o.AuthTransport = stub.transport })
					if when == "at connect" {
						stub.fail(tt.err)
					}
					m.Apply(context.Background(), config.Connectors{"c": {URL: config.Template(srv.URL)}})
					stub.fail(tt.err)

					_, err := m.Call(context.Background(), "c", fakeupstream.ToolEcho, nil)

					if !errors.Is(err, tt.wantIs) {
						t.Fatalf("err = %v, want %v", err, tt.wantIs)
					}
					// The stub sits inside a real http.Client, which wraps its
					// error in a *url.Error, as it will the auth broker's.
					var uerr *url.Error
					if !errors.As(err, &uerr) {
						t.Errorf("err = %v, want the http.Client's *url.Error in its chain", err)
					}
					if errors.Is(err, upstream.ErrUnreachable) {
						t.Errorf("err = %v, want it not to read as unreachable", err)
					}
					if got := statusOf(t, m, "c").State; got != tt.wantState {
						t.Errorf("state = %q, want %q", got, tt.wantState)
					}
					if !slices.Contains(rec.of("c"), tt.wantState) {
						t.Errorf("OnStateChanged = %v, want %q among them", rec.of("c"), tt.wantState)
					}
					if !errors.Is(tt.wantIs, upstream.ErrNeedsAuth) {
						return
					}
					var nerr *upstream.NeedsAuthError
					if !errors.As(err, &nerr) {
						t.Fatalf("err = %T, want a *upstream.NeedsAuthError", err)
					}
					want := &needsAuthErr{}
					errors.As(tt.err, &want)
					if nerr.Link != link || nerr.StepUp != want.stepUp {
						t.Errorf("NeedsAuthError = {Link: %q, StepUp: %v}, want {%q, %v}", nerr.Link, nerr.StepUp, link, want.stepUp)
					}
				})
			}
		}
	}
}

func TestListToolsMapsErrorsLikeCall(t *testing.T) {
	srv := fakeupstream.StartStreamable(t, fakeupstream.V20260728)
	stub := &authStub{}
	m, _ := newManager(t, nil, func(o *upstream.Options) { o.AuthTransport = stub.transport })
	m.Apply(context.Background(), config.Connectors{"c": {URL: config.Template(srv.URL)}})
	stub.fail(&needsAuthErr{link: "http://127.0.0.1:7777/auth/c"})

	if _, err := m.ListTools(context.Background(), "c"); !errors.Is(err, upstream.ErrNeedsAuth) {
		t.Errorf("err = %v, want ErrNeedsAuth", err)
	}
}

func TestConnectTimesOutAndLeavesConnectorUnreachable(t *testing.T) {
	// The server accepts connections but never answers. A handler that
	// hasn't read its request body doesn't see the client go away, so the
	// handlers are released explicitly at cleanup.
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.CloseClientConnections()
		srv.Close()
	})
	m, _ := newManager(t, nil, func(o *upstream.Options) { o.ConnectTimeout = 100 * time.Millisecond })

	start := time.Now()
	m.Apply(context.Background(), config.Connectors{"c": {URL: config.Template(srv.URL)}})

	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("Apply took %v, want about the 100ms connect timeout", elapsed)
	}
	got := statusOf(t, m, "c")
	if got.State != upstream.StateUnreachable || !strings.Contains(got.Reason, "timed out") {
		t.Errorf("status = %+v, want unreachable with a reason saying the connect timed out", got)
	}
	if _, err := m.Call(context.Background(), "c", fakeupstream.ToolEcho, nil); !errors.Is(err, upstream.ErrUnreachable) {
		t.Errorf("Call: err = %v, want ErrUnreachable", err)
	}
}

func TestCallDeclinesInteractiveInput(t *testing.T) {
	tools := []struct {
		tool string
		opt  fakeupstream.Option
	}{
		{fakeupstream.ToolElicit, fakeupstream.WithElicitation()},
		{fakeupstream.ToolSample, fakeupstream.WithSampling()},
	}
	for _, version := range fakeupstream.Versions() {
		for _, tc := range tools {
			// Under 2026-07-28 the upstream answers input_required; before
			// it, the upstream asks the client (or refuses the call because
			// the client can't answer).
			t.Run(version+"/"+tc.tool, func(t *testing.T) {
				srv := fakeupstream.StartStreamable(t, version, tc.opt)
				m, rec := newManager(t, nil)
				m.Apply(context.Background(), config.Connectors{"c": {URL: config.Template(srv.URL)}})
				rec.reset()

				res, err := m.Call(context.Background(), "c", tc.tool, nil)

				if !errors.Is(err, upstream.ErrInteractiveInput) {
					t.Fatalf("Call = (%+v, %v), want ErrInteractiveInput", res, err)
				}
				if !strings.Contains(err.Error(), "requires interactive input") {
					t.Errorf("err = %q, want it to say the tool requires interactive input", err)
				}
				if got := rec.of("c"); len(got) != 0 {
					t.Errorf("OnStateChanged = %v, want none: the upstream answered", got)
				}
			})
		}
	}
}

func TestListChangedFiresToolsChanged(t *testing.T) {
	for _, version := range fakeupstream.Versions() {
		t.Run(version, func(t *testing.T) {
			srv := fakeupstream.StartStreamable(t, version, fakeupstream.WithListChanged())
			m, rec := newManager(t, nil)
			m.Apply(context.Background(), config.Connectors{"c": {URL: config.Template(srv.URL)}})
			before := rec.toolsChangedOf("c")

			if _, err := m.Call(context.Background(), "c", fakeupstream.ToolChangeTools, nil); err != nil {
				t.Fatalf("Call: %v", err)
			}

			deadline := time.Now().Add(5 * time.Second)
			for rec.toolsChangedOf("c") == before {
				if time.Now().After(deadline) {
					t.Fatal("OnToolsChanged not called within 5s of the upstream's list_changed")
				}
				time.Sleep(10 * time.Millisecond)
			}
			tools, err := m.ListTools(context.Background(), "c")
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			if !slices.ContainsFunc(tools, func(tool *mcp.Tool) bool { return tool.Name == "added_1" }) {
				t.Errorf("ListTools after list_changed lacks added_1")
			}
		})
	}
}
