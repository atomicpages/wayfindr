// The connection test's handling of an answer that arrives after its own
// budget has ended has no public seam: every probe and both discovery
// documents are read through exchange, and no test through the daemon's
// public interface can hand the tester an answer timed after its own budget,
// which is what a tunnel's closing TLS alert makes happen. These are
// internal tests for that handling, as CODING_STANDARDS allows.
package daemon

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
)

// lateTransport answers only once its request's context is done, with a
// plain 200 and an empty body: the answer of a tunnel whose handler took the
// client's closing TLS alert for the client leaving, and gave up without
// writing, in the gap before the tester's own socket is shut.
type lateTransport struct{}

func (lateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()

	return &http.Response{
		Status:     "200 OK",
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    req,
	}, nil
}

// TestExchangeCountsAnAnswerAfterTheBudgetAsATimeout: an answer read after
// the test's context has ended is a timeout, whatever its status, so a
// tunnel that answers in the gap of its own TLS close is never reported as
// having answered. The context ends by its deadline, as the test's budget
// does, and the deadline is what makes the outcome a timeout: a context
// cancelled by hand would read as unreachable.
func TestExchangeCountsAnAnswerAfterTheBudgetAsATimeout(t *testing.T) {
	tester := newRemoteTester(&http.Client{Transport: lateTransport{}}, time.Second, nil, zerolog.Nop())
	p := probe{endpoint: "https://tunnel.example/mcp", host: "tunnel.example"}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, strings.NewReader(initializeBody))

	if err != nil {
		t.Fatal(err)
	}

	reply, fail := tester.exchange(ctx, p, req)

	if fail == nil {
		t.Fatalf("exchange = the reply %+v and no result, want a timeout", reply)
	}

	if fail.Outcome != admin.RemoteTimeout {
		t.Errorf("outcome = %s, want timeout", fail.Outcome)
	}
}
