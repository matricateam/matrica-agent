package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestPrivateCollectorReceivesTunnelDownWithoutGateway(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-agent"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(cert)

	received := make(chan int64, 1)
	collector := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/metrics" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Matrica-Credential-Id") != "" {
			t.Error("unexpected Collector path or credential header")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		batch := &metricpb.ExportMetricsServiceRequest{}
		if err != nil || proto.Unmarshal(body, batch) != nil {
			t.Error("invalid OTLP request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, resource := range batch.ResourceMetrics {
			for _, scope := range resource.ScopeMetrics {
				for _, metric := range scope.Metrics {
					if metric.Name == "matrica.agent.gateway.tunnel.connected" {
						points := metric.GetGauge().GetDataPoints()
						if len(points) != 1 {
							t.Error("expected one tunnel gauge datapoint")
							continue
						}
						select {
						case received <- points[0].GetAsInt():
						default:
						}
					}
				}
			}
		}
		w.Header().Set("Content-Type", otlpContentType)
	}))
	collector.TLS = &tls.Config{ClientCAs: clientRoots, ClientAuth: tls.RequireAndVerifyClientCert}
	collector.StartTLS()
	defer collector.Close()

	gateway, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gatewayURL := "https://" + gateway.Addr().String()
	gateway.Close()

	roots := x509.NewCertPool()
	roots.AddCert(collector.Certificate())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=must-not-leak")
	done := make(chan error, 1)
	go func() {
		done <- RunWithConfig(ctx, gatewayURL, DeviceCredential{
			ID: "test-node", Secret: "test-gateway-secret", ExpiresAt: now.Add(time.Hour),
		}, Config{
			CollectorURL: collector.URL,
			CollectorTLS: &tls.Config{
				RootCAs: roots, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: private}},
			},
		})
	}()
	select {
	case value := <-received:
		if value != 0 {
			t.Errorf("tunnel gauge = %d, want 0", value)
		}
	case err := <-done:
		t.Fatalf("Agent exited before reporting the outage: %v", err)
	case <-ctx.Done():
		t.Fatal("Collector did not receive the tunnel gauge")
	}
	cancel()
	<-done
}
