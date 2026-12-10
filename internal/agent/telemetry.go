package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	otelresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Telemetry owns the background exporters for one device credential.
type Telemetry struct {
	Traces        *sdktrace.TracerProvider
	Metrics       *sdkmetric.MeterProvider
	httpTransport *http.Transport
}

// NewTelemetry sends OTLP only to the configured HTTPS Gateway origin.
// The Gateway derives the device scope from the credential on each export.
func NewTelemetry(ctx context.Context, gateway, credentialID, secret string) (*Telemetry, error) {
	tr := &http.Transport{IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 3 * time.Second}
	return newTelemetry(ctx, gateway, credentialID, secret, tr)
}

func newTelemetry(ctx context.Context, gateway, credentialID, secret string, tr *http.Transport) (*Telemetry, error) {
	origin, err := url.Parse(gateway)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		(origin.Path != "" && origin.Path != "/") || origin.RawQuery != "" ||
		origin.ForceQuery || origin.Fragment != "" {
		return nil, errors.New("telemetry Gateway must be an HTTPS origin")
	}
	if strings.TrimSpace(credentialID) == "" || strings.TrimSpace(secret) == "" ||
		strings.ContainsAny(credentialID+secret, "\r\n") {
		return nil, errors.New("telemetry requires a valid device credential")
	}

	client := &http.Client{
		Transport:     telemetryTransport{tr},
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	headers := map[string]string{
		"X-Matrica-Credential-Id": credentialID,
		"Authorization":           "Bearer " + secret,
	}
	base := "https://" + origin.Host
	traceExporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(base+"/otlp/v1/traces"),
		otlptracehttp.WithHeaders(headers), otlptracehttp.WithHTTPClient(client),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
	)
	if err != nil {
		return nil, errors.New("could not initialize trace export")
	}
	metricExporter, err := otlpmetrichttp.New(ctx,
		otlpmetrichttp.WithEndpointURL(base+"/otlp/v1/metrics"),
		otlpmetrichttp.WithHeaders(headers), otlpmetrichttp.WithHTTPClient(client),
		otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig{Enabled: false}),
	)
	if err != nil {
		_ = traceExporter.Shutdown(ctx)
		return nil, errors.New("could not initialize metric export")
	}

	service := otelresource.NewSchemaless(attribute.String("service.name", "matrica-agent"))
	return &Telemetry{
		Traces: sdktrace.NewTracerProvider(sdktrace.WithResource(service),
			sdktrace.WithBatcher(traceExporter, sdktrace.WithMaxQueueSize(1024),
				sdktrace.WithMaxExportBatchSize(128), sdktrace.WithExportTimeout(3*time.Second))),
		Metrics: sdkmetric.NewMeterProvider(sdkmetric.WithResource(service),
			sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter,
				sdkmetric.WithInterval(10*time.Second), sdkmetric.WithTimeout(3*time.Second)))),
		httpTransport: tr,
	}, nil
}

func (t *Telemetry) Shutdown(ctx context.Context) error {
	defer t.httpTransport.CloseIdleConnections()
	return errors.Join(t.Traces.Shutdown(ctx), t.Metrics.Shutdown(ctx))
}

type telemetryTransport struct {
	base http.RoundTripper
}

func (t telemetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, errors.New("OTLP Gateway transport failed")
	}
	// The SDK can log response bodies, including OTLP partial-success messages.
	// Keep the response status while discarding untrusted diagnostic content.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	resp.Body = http.NoBody
	resp.Status = http.StatusText(resp.StatusCode)
	return resp, nil
}
