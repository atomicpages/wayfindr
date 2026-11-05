package shim

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/paths"
)

const (
	// startTimeout is how long the shim waits for a daemon it started to
	// answer /healthz (design §7.9).
	startTimeout = 5 * time.Second
	// pollInterval is the pause between /healthz probes while it waits.
	pollInterval = 50 * time.Millisecond
	// probeTimeout bounds one /healthz probe.
	probeTimeout = time.Second
	// logFileName, in the data directory, takes the output of a daemon
	// the shim starts: the shim's own stdout belongs to MCP.
	logFileName = "wayfindr.log"
)

// daemon is the daemon as the shim sees it: an address to probe and a
// command to start.
type daemon struct {
	// base is the daemon's URL without a path.
	base    string
	logFile string
	http    *http.Client
	log     zerolog.Logger
}

// ensure returns once /healthz answers, starting the daemon first if it
// does not. Two shims may both find no daemon and both start one: the
// first to bind the port wins, the other exits with "daemon already
// running?" (design §7.8), and both shims see the winner answer. So a
// started daemon that exits is not an error here; only the timeout is.
func (d daemon) ensure(ctx context.Context) error {
	if d.healthy(ctx) {
		return nil
	}
	d.log.Info().Str("listen", d.base).Msg("daemon not running; starting it")
	if err := d.start(ctx); err != nil {
		return err
	}
	deadline := time.NewTimer(startTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("the daemon did not answer %s/healthz within %s; see %s", d.base, startTimeout, d.logFile)
		case <-tick.C:
			if d.healthy(ctx) {
				d.log.Info().Msg("daemon started")
				return nil
			}
		}
	}
}

// healthy reports whether the daemon answers /healthz.
func (d daemon) healthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/healthz", http.NoBody)
	if err != nil {
		return false
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// start spawns `wayfindr serve` from this executable, detached from the
// shim (its own session or process group, no console) so it outlives the
// shim and the client's signals. It inherits the environment, so WAYFINDR_*
// overrides reach it; its output goes to the log file, or nowhere if that
// can't be opened.
func (d daemon) start(ctx context.Context) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	out, err := os.OpenFile(d.logFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, paths.SecretFileMode) //nolint:gosec // path is under the data directory from paths.Resolve
	if err != nil {
		d.log.Warn().Err(err).Msg("daemon log file; discarding the daemon's output")
		if out, err = os.OpenFile(os.DevNull, os.O_WRONLY, 0); err != nil {
			return fmt.Errorf("start daemon: %w", err)
		}
	}
	// The child holds its own copy of the descriptor.
	defer func() { _ = out.Close() }()

	// The daemon outlives the request that started it, and the shim.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), exe, "serve") //nolint:gosec // G204: this executable, a fixed argument
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = detached()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	// Reap it if it exits while the shim runs, as the loser of a start
	// race does; otherwise it outlives the shim and is reparented.
	go func() { _ = cmd.Wait() }()
	return nil
}
