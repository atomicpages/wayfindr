package metrics

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/redact"
)

const (
	// metricsPath is appended to Options.Endpoint, the OTLP/HTTP signal
	// path.
	metricsPath = "/v1/metrics"
	// maxResponse caps the response body the exporter reads. A failed
	// export's error quotes the body, which then reaches the log, masked by
	// Options.Redact; past this size the error says only that the body was
	// too large.
	maxResponse = 4 << 10
)

// newPeriodicReader builds the reader that exports every Interval to
// <Endpoint>/v1/metrics, sending res as the resource.
//
// One export is bounded by Timeout twice: the reader's export deadline and
// the HTTP client's (which replaces the exporter's own). The exporter's retry
// is off: a failed export is logged and the next interval sends the
// cumulative values again, so nothing is lost by not retrying sooner, and an
// export never outlives its Timeout waiting on a backoff.
//
// The exporter reads the OTEL_EXPORTER_OTLP_* variables first and the
// options here then override them, so none changes what is sent or where:
// the endpoint, the headers, the temporality, the aggregation, the
// compression, and the TLS settings (the client's transport is ours) are
// all set here. New sets the provider's side (resource, exemplars).
func newPeriodicReader(opts Options, res *resource.Resource) (sdkmetric.Reader, error) {
	endpoint, err := exportURL(opts.Endpoint)

	if err != nil {
		return nil, err
	}

	interval := opts.Interval

	if interval <= 0 {
		interval = config.DefaultMetricsInterval
	}

	timeout := opts.Timeout

	if timeout <= 0 {
		timeout = config.DefaultMetricsTimeout
	}

	// A non-nil map, even empty, so OTEL_EXPORTER_OTLP_HEADERS never adds
	// headers the config did not name.
	headers := maps.Clone(opts.Headers)

	if headers == nil {
		headers = map[string]string{}
	}

	// otlpmetrichttp.New does no I/O; the context is unused past it.
	exporter, err := otlpmetrichttp.New(context.Background(),
		// The scheme decides TLS: an http:// endpoint is plain HTTP, an
		// https:// one verifies the server against the system roots.
		otlpmetrichttp.WithEndpointURL(endpoint),
		otlpmetrichttp.WithHeaders(headers),
		otlpmetrichttp.WithHTTPClient(httpClient(timeout)),
		// The client above has its own transport, so a TLS config would be
		// unused, but OTEL_EXPORTER_OTLP_CERTIFICATE or CLIENT_CERTIFICATE
		// sets one, and New refuses one with an http:// endpoint. Clearing
		// it keeps those variables from turning metrics off.
		otlpmetrichttp.WithTLSClientConfig(nil),
		// Counters stay cumulative, and histograms explicit-bucket, whatever
		// OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE and
		// OTEL_EXPORTER_OTLP_METRICS_DEFAULT_HISTOGRAM_AGGREGATION say.
		otlpmetrichttp.WithTemporalitySelector(sdkmetric.DefaultTemporalitySelector),
		otlpmetrichttp.WithAggregationSelector(sdkmetric.DefaultAggregationSelector),
		// Uncompressed, whatever OTEL_EXPORTER_OTLP_COMPRESSION says.
		otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression),
		otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig{Enabled: false}),
		otlpmetrichttp.WithMaxResponseSize(maxResponse),
	)

	if err != nil {
		return nil, fmt.Errorf("metrics exporter: %w", err)
	}

	return sdkmetric.NewPeriodicReader(
		loggingExporter{Exporter: exporter, log: opts.Logger, res: res, redact: opts.Redact},
		sdkmetric.WithInterval(interval),
		sdkmetric.WithTimeout(timeout),
	), nil
}

// exportURL checks endpoint with config.MetricsEndpointURL and returns
// <endpoint>/v1/metrics. Errors never echo the endpoint.
func exportURL(endpoint string) (string, error) {
	u, err := config.MetricsEndpointURL(endpoint)

	if err != nil {
		return "", fmt.Errorf("metrics endpoint %w", err)
	}

	u.Path = strings.TrimSuffix(u.Path, "/") + metricsPath
	u.RawPath = ""

	return u.String(), nil
}

// loggingExporter sends the Sink's own resource, and logs a failed export at
// warn and reports success to the reader, so the failure goes through the
// daemon's logger rather than the OTel global error handler, and never
// fails the Sink. The next interval exports the cumulative values again.
type loggingExporter struct {
	sdkmetric.Exporter

	log zerolog.Logger
	// res replaces the provider's resource, into which the SDK merged
	// OTEL_RESOURCE_ATTRIBUTES and OTEL_SERVICE_NAME.
	res *resource.Resource
	// redact masks the error before it is logged.
	redact redact.Values
}

// Export sends rm with e.res as its resource, logging a failure.
func (e loggingExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	rm.Resource = e.res

	if err := e.Exporter.Export(ctx, rm); err != nil {
		e.log.Warn().Err(e.redact.Err(err)).Msg("metrics export failed")
	}

	return nil
}
