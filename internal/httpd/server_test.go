package httpd_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/httpd"
)

func TestServerServesAndShutsDown(t *testing.T) {
	ctx := context.Background()
	ln, err := httpd.Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	srv, err := httpd.NewServer(ln, httpd.Config{Token: testToken, Version: testVersion, Logger: zerolog.Nop()})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve() }()

	// The Host guard uses the listener's real port, not Config.Port.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr().String()+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != `{"version":"v1.2.3"}`+"\n" {
		t.Fatalf("GET /healthz = %d %q", resp.StatusCode, body)
	}

	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := <-served; err != nil {
		t.Fatalf("Serve after Shutdown = %v, want nil", err)
	}
}

// TestCheckLoopback: config validation accepts the name localhost, and a hosts
// file can map it anywhere, so Listen checks the address it actually bound.
func TestCheckLoopback(t *testing.T) {
	tests := []struct {
		name string
		addr net.Addr
		ok   bool
	}{
		{"ipv4 loopback", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 7777}, true},
		{"other 127/8", &net.TCPAddr{IP: net.ParseIP("127.0.1.1"), Port: 7777}, true},
		{"ipv6 loopback", &net.TCPAddr{IP: net.IPv6loopback, Port: 7777}, true},
		{"lan address", &net.TCPAddr{IP: net.ParseIP("192.168.1.10"), Port: 7777}, false},
		{"public address", &net.TCPAddr{IP: net.ParseIP("203.0.113.7"), Port: 7777}, false},
		{"all interfaces v4", &net.TCPAddr{IP: net.IPv4zero, Port: 7777}, false},
		{"all interfaces v6", &net.TCPAddr{IP: net.IPv6unspecified, Port: 7777}, false},
		{"not tcp", &net.UnixAddr{Name: "/tmp/sock", Net: "unix"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := httpd.CheckLoopback(tt.addr)
			if tt.ok && err != nil {
				t.Errorf("CheckLoopback = %v, want nil", err)
			}
			if !tt.ok && !errors.Is(err, httpd.ErrNotLoopback) {
				t.Errorf("CheckLoopback = %v, want ErrNotLoopback", err)
			}
		})
	}
}

func TestListenLocalhostIsLoopback(t *testing.T) {
	ln, err := httpd.Listen(context.Background(), "localhost:0")
	if err != nil {
		t.Fatalf("Listen localhost: %v", err)
	}
	_ = ln.Close()
}

func TestListenAddrInUse(t *testing.T) {
	ctx := context.Background()
	ln, err := httpd.Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	_, err = httpd.Listen(ctx, ln.Addr().String())
	if !errors.Is(err, httpd.ErrAddrInUse) {
		t.Fatalf("second Listen error = %v, want ErrAddrInUse", err)
	}
}
