// Package setup implements `wayfindr init`: it prepares a host for its first
// daemon run (design §3, §7.9). internal/cli parses flags and calls Init;
// the work lives here so the CLI stays free of domain logic.
//
// Init is idempotent and never overwrites: every file it would create is
// left alone when it already exists, the master key is reused when any
// source holds one, and the local user is reused when the store has one.
package setup

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/paths"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
)

// EnvClientToken holds the client token value. When set it takes precedence
// over <data>/client-token (design §3); Init still writes the file only when
// it is absent.
const EnvClientToken = clienttoken.EnvVar

// clientTokenPrefix marks a Wayfindr client token, so a leaked one is easy
// to recognize.
const clientTokenPrefix = "wf_"

// probeTimeout bounds the check for a running daemon. A daemon on loopback
// accepts well within it; a closed port is refused at once.
const probeTimeout = 500 * time.Millisecond

// ErrDaemonRunning means something accepts connections on the configured
// listen address. Init refuses to run then, because the daemon is the
// store's only writer (design §9).
var ErrDaemonRunning = errors.New("a daemon is listening")

// ErrUnsupportedStore means the config selects a store Init cannot prepare.
var ErrUnsupportedStore = errors.New("unsupported store driver")

// Dialer connects to addr on network, as net.Dialer.DialContext does. Init
// uses one to detect a running daemon; tests substitute a fake.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// Options is what Init reads from the host. Tests substitute fakes.
type Options struct {
	// Env is the process environment and home directory.
	Env paths.Env
	// Keychain is the OS keychain. Nil means none is available, so a new
	// master key goes to the key file.
	Keychain secrets.Keychain
	// Dial connects to the listen address to detect a running daemon. Nil
	// means a plain TCP dial.
	Dial   Dialer
	Logger zerolog.Logger
}

// Result says what Init found or created. It holds no secret values.
type Result struct {
	Paths paths.Paths
	// Listen is the daemon's configured host:port.
	Listen string
	// ConfigCreated is true when Init wrote the default config.
	ConfigCreated bool
	// KeySource is where the master key lives.
	KeySource secrets.Source
	// UserID is the local user's id.
	UserID string
	// TokenCreated is true when Init wrote <data>/client-token.
	TokenCreated bool
	// TokenFromEnv is true when WAYFINDR_CLIENT_TOKEN is set, so it, not
	// the token file, is the client token.
	TokenFromEnv bool
}

// Init writes the default config if there is none, refuses to continue if a
// daemon is listening, runs the store migrations, creates the local user and
// the master key, and writes the client token file. Running it again changes
// nothing.
func Init(ctx context.Context, opts Options) (Result, error) {
	p, err := paths.Resolve(opts.Env)
	if err != nil {
		return Result{}, err
	}
	res := Result{Paths: p}

	cfgData, err := os.ReadFile(p.ConfigFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		cfgData, res.ConfigCreated = []byte(DefaultConfig), true
	case err != nil:
		return Result{}, fmt.Errorf("read config: %w", err)
	}
	cfg, err := config.Parse(cfgData, p.DataDir)
	if err != nil {
		return Result{}, fmt.Errorf("config %s: %w", p.ConfigFile, err)
	}
	res.Listen = cfg.Server.Listen
	if cfg.Storage.Driver != config.DriverSQLite {
		return Result{}, fmt.Errorf("%w %q: init supports only %q", ErrUnsupportedStore, cfg.Storage.Driver, config.DriverSQLite)
	}

	// Check before writing anything, so a refused run leaves no trace.
	if err := probeDaemon(ctx, opts.Dial, cfg.Server.Listen); err != nil {
		return Result{}, err
	}

	if res.ConfigCreated {
		if err := createFile(p.ConfigFile, cfgData, 0o600); err != nil {
			return Result{}, fmt.Errorf("write default config: %w", err)
		}
		opts.Logger.Info().Str("path", p.ConfigFile).Msg("default config written")
	}

	res.UserID, res.KeySource, err = initStore(ctx, opts, p, cfg.Storage.DSN)
	if err != nil {
		return Result{}, err
	}

	res.TokenFromEnv = opts.Env.Getenv(EnvClientToken) != ""
	res.TokenCreated, err = ensureClientToken(p.ClientTokenFile())
	if err != nil {
		return Result{}, err
	}
	if res.TokenCreated {
		opts.Logger.Info().Str("path", p.ClientTokenFile()).Msg("client token written")
	}
	return res, nil
}

// probeDaemon returns ErrDaemonRunning when listen accepts a TCP connection.
func probeDaemon(ctx context.Context, dial Dialer, listen string) error {
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := dial(ctx, "tcp", listen)
	if err != nil {
		return nil // a failed connect means no daemon is listening
	}
	_ = conn.Close()
	return fmt.Errorf("%w on %s: stop it before running init", ErrDaemonRunning, listen)
}

// initStore opens the store (running migrations), ensures the local user,
// and loads or creates the master key.
func initStore(ctx context.Context, opts Options, p paths.Paths, dsn string) (userID string, source secrets.Source, err error) {
	if err := os.MkdirAll(p.DataDir, 0o700); err != nil {
		return "", "", fmt.Errorf("create data directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dsn), 0o700); err != nil { //nolint:gosec // dsn is from the user's own config file
		return "", "", fmt.Errorf("create store directory: %w", err)
	}
	s, err := sqlite.Open(ctx, dsn)
	if err != nil {
		return "", "", err
	}
	defer func() {
		if cerr := s.Close(); err == nil && cerr != nil {
			err = cerr
		}
	}()

	userID, err = s.EnsureUser(ctx)
	if err != nil {
		return "", "", err
	}
	sealed, err := s.HasSealedData(ctx)
	if err != nil {
		return "", "", err
	}
	_, source, err = secrets.LoadOrCreate(ctx, secrets.KeySources{
		Getenv:   opts.Env.Getenv,
		Keychain: opts.Keychain,
		KeyFile:  p.KeyFile(),
		Logger:   opts.Logger,
	}, sealed)
	if err != nil {
		return "", "", fmt.Errorf("master key: %w", err)
	}
	return userID, source, nil
}

// ensureClientToken writes a new client token to path unless the file
// exists. It reports whether it wrote one.
func ensureClientToken(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("check client token: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return false, fmt.Errorf("generate client token: %w", err)
	}
	token := clientTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	if err := createFile(path, []byte(token), paths.SecretFileMode); err != nil {
		return false, fmt.Errorf("write client token: %w", err)
	}
	return true, nil
}

// createFile writes data to a new file at path with perm, creating parent
// directories. It fails if path exists, so it never overwrites.
func createFile(path string, data []byte, perm os.FileMode) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create directory for %s: %w", path, err)
	}
	f, err := os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("close %s: %w", path, cerr)
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	// Chmod pins the mode even under an unusual umask.
	if err := f.Chmod(perm); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
