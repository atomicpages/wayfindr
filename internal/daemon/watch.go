package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/atomicpages/wayfindr/internal/config"
)

// reloadDebounce is how long the config file must be quiet before a reload
// (design §7.8): an editor's save is a burst of events, and one reload
// should follow it.
const reloadDebounce = 250 * time.Millisecond

// configWatcher watches the directory of the config file, not the file:
// editors save by writing a temp file and renaming it over the config, which
// replaces the file's inode, and a watch on the directory survives that.
type configWatcher struct {
	w *fsnotify.Watcher
	// name is the config file's base name; events on other files in the
	// directory are ignored.
	name string
}

// newConfigWatcher starts watching file's directory. Events queue until
// run reads them, so an edit made between this call and run is not lost.
func newConfigWatcher(file string) (*configWatcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("new watcher: %w", err)
	}
	dir := filepath.Dir(file)
	if err := w.Add(dir); err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("watch %s: %w", dir, err)
	}
	return &configWatcher{w: w, name: filepath.Base(file)}, nil
}

// run calls reload once the config file has been quiet for reloadDebounce
// after any change to it, until ctx ends. It then closes the watcher.
func (cw *configWatcher) run(ctx context.Context, reload func(context.Context), log func(error)) {
	defer func() {
		if err := cw.w.Close(); err != nil {
			log(err)
		}
	}()
	timer := time.NewTimer(reloadDebounce)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-cw.w.Events:
			if !ok {
				return
			}
			if cw.relevant(ev) {
				timer.Reset(reloadDebounce)
			}
		case err, ok := <-cw.w.Errors:
			if !ok {
				return
			}
			log(err)
		case <-timer.C:
			reload(ctx)
		}
	}
}

// relevant reports whether ev may have changed the config file's content.
// A rename of the config away or its removal counts: the reload then fails
// and the status shows why. A change of mode alone does not count.
func (cw *configWatcher) relevant(ev fsnotify.Event) bool {
	return filepath.Base(ev.Name) == cw.name && ev.Op != fsnotify.Chmod
}

// watchConfig starts watching the config file (design §7.8 step 2). It
// returns nil, having logged why, if the directory can't be watched: the
// daemon then runs without hot reload.
func (d *Daemon) watchConfig() *configWatcher {
	cw, err := newConfigWatcher(d.paths.ConfigFile)
	if err != nil {
		d.log.Error().Err(err).Msg("watch config; edits take effect on restart")
		return nil
	}
	return cw
}

// reloadOnChange runs cw, reloading the config file after each change,
// until the returned stop is called. stop waits for it, including a reload
// it is running. A nil cw does nothing.
func (d *Daemon) reloadOnChange(ctx context.Context, cw *configWatcher) (stop func()) {
	if cw == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cw.run(ctx, d.reloadFile, func(err error) { d.log.Warn().Err(err).Msg("config watch") })
	}()
	return func() {
		cancel()
		<-done
	}
}

// reloadFile loads the config file with startup's options and reloads it.
// An invalid config is logged and recorded for the status, and the running
// config stays.
func (d *Daemon) reloadFile(ctx context.Context) {
	next, err := config.Load(ctx, d.paths.ConfigFile, d.loadOpts)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// config errors name keys and positions, never resolved values.
		d.log.Error().Err(err).Msg("config reload failed; the last good config keeps running")
		d.cfgState.failed(err)
		return
	}
	d.log.Info().Msg("config reloaded")
	d.Reload(ctx, next)
}
