package metrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// The exporter's HTTP client is unexported; these tests are in-package so
// they can drive it directly with a redirecting or a stalled collector.

func TestHTTPClientNeverFollowsARedirect(t *testing.T) {
	var followed atomic.Bool

	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		followed.Store(true)
	}))
	defer elsewhere.Close()

	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/v1/metrics", http.StatusTemporaryRedirect)
	}))
	defer collector.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, collector.URL+"/v1/metrics", http.NoBody)

	if err != nil {
		t.Fatal(err)
	}

	resp, err := httpClient(5 * time.Second).Do(req)

	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Errorf("status = %d, want the redirect itself (%d)", resp.StatusCode, http.StatusTemporaryRedirect)
	}

	if followed.Load() {
		t.Error("the client followed the redirect")
	}
}

func TestHTTPClientTimesOut(t *testing.T) {
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer collector.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, collector.URL+"/v1/metrics", http.NoBody)

	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()

	resp, err := httpClient(50 * time.Millisecond).Do(req)

	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("Do succeeded, want a timeout")
	}

	var timeout interface{ Timeout() bool }

	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Errorf("Do = %v, want a timeout error", err)
	}

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Do took %v, want about the 50ms timeout", elapsed)
	}
}
