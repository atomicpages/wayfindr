package daemon

import "github.com/atomicpages/wayfindr/internal/metrics"

// SetMetricsOptions makes the daemon run each metrics Sink's options
// through adjust before building it. Tests set Reader to a ManualReader,
// so the daemon never exports metrics in a test.
func SetMetricsOptions(o *Options, adjust func(metrics.Options) metrics.Options) {
	o.metricsOptions = adjust
}
