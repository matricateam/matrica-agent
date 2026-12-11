package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

func TestDisplayURLSanitizationAndRoutingIsolation(t *testing.T) {
	var routedPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("local-ok"))
	}))
	defer upstream.Close()

	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	wantDerived := u.Scheme + "://" + u.Host

	// Resource URL contains a sensitive path; display_url must strip it, while local routing keeps it.
	rt, err := NewWithConfig(Config{
		Resources: []Resource{
			{
				ID:  "res_api",
				URL: upstream.URL + "/internal/secret-prefix",
			},
			{
				ID:         "res_explicit",
				URL:        upstream.URL + "/real-backend",
				DisplayURL: "http://localhost:3000",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewWithConfig: %v", err)
	}

	table := rt.routes.Load()
	if got := table.resources[0].displayURL; got != wantDerived {
		t.Fatalf("derived displayURL = %q, want %q", got, wantDerived)
	}
	if got := table.resources[1].displayURL; got != "http://localhost:3000" {
		t.Fatalf("explicit displayURL = %q, want %q", got, "http://localhost:3000")
	}

	// Verify local routing still uses Resource.URL (including its path) and ignores DisplayURL.
	for _, tc := range []struct {
		id       string
		wantPath string
	}{
		{"res_api", "/internal/secret-prefix/ping"},
		{"res_explicit", "/real-backend/ping"},
	} {
		routedPath = ""
		req := httptest.NewRequest(http.MethodGet, "http://agent.local/ping", nil)
		req.Header.Set("X-Matrica-Resource-Id", tc.id)
		rec := httptest.NewRecorder()
		rt.serveHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "local-ok" {
			t.Fatalf("%s: status=%d body=%q", tc.id, rec.Code, rec.Body.String())
		}
		if routedPath != tc.wantPath {
			t.Fatalf("%s: routedPath=%q, want %q", tc.id, routedPath, tc.wantPath)
		}
	}
}

func TestInvalidDisplayURLRejected(t *testing.T) {
	badValues := []string{
		"ftp://127.0.0.1:3000",
		"http://user:secret@127.0.0.1:3000",
		"http://127.0.0.1:3000/secret",
		"http://127.0.0.1:3000?token=abc",
		"http://127.0.0.1:3000#frag",
		"http://a b",
		"http://" + strings.Repeat("a", 300),
	}
	for _, bad := range badValues {
		_, err := NewWithConfig(Config{
			Resources: []Resource{{
				ID:         "res_bad",
				URL:        "http://127.0.0.1:3000",
				DisplayURL: bad,
			}},
		})
		if err == nil {
			t.Fatalf("expected invalid display_url %q to be rejected", bad)
		}
	}
}

func TestHandshakeAndPeriodicReportIncludeDeviceMetadataAndDisplayURL(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	wantDisplayURL := u.Scheme + "://" + u.Host

	wantDevice := DeviceMetadata{
		Hostname:     "edge-node-1",
		OS:           "linux",
		Arch:         "arm64",
		AgentVersion: "v0.9.1",
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gotHeadersCh := make(chan http.Header, 1)
	gotReportCh := make(chan healthReport, 1)

	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusOK)
			return
		}
		select {
		case gotHeadersCh <- r.Header.Clone():
		default:
		}
		w.Header().Set("X-Matrica-Session-Expires-At", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{tunnelSubprotocol}})
		if err != nil {
			return
		}
		defer conn.CloseNow()

		netConn := websocket.NetConn(r.Context(), conn, websocket.MessageBinary)
		conf := yamux.DefaultConfig()
		conf.LogOutput = io.Discard
		sess, err := yamux.Client(netConn, conf)
		if err != nil {
			return
		}
		defer sess.Close()

		stream, err := sess.OpenStream()
		if err != nil {
			return
		}
		defer stream.Close()
		if _, err := stream.Write([]byte{'M', 'T', 0x01, 0x02}); err != nil {
			return
		}

		line, err := bufio.NewReader(stream).ReadBytes('\n')
		if err != nil {
			return
		}
		var rep healthReport
		if err := json.Unmarshal(line, &rep); err == nil {
			select {
			case gotReportCh <- rep:
			default:
			}
		}
		cancel()
	}))
	defer gateway.Close()

	transport := gateway.Client().Transport.(*http.Transport).Clone()
	done := make(chan error, 1)
	go func() {
		done <- runWithGatewayConfig(ctx, gateway.URL, DeviceCredential{
			ID:        "cred_1",
			Secret:    "dc_secret_1",
			ExpiresAt: time.Now().Add(time.Hour),
		}, Config{
			Device: wantDevice,
			Resources: []Resource{{
				ID:         "res_1",
				URL:        upstream.URL + "/private/api",
				HealthPath: "/healthz",
			}},
			ProbeInterval:    50 * time.Millisecond,
			SnapshotInterval: 100 * time.Millisecond,
		}, transport)
	}()

	select {
	case hdrs := <-gotHeadersCh:
		if got := hdrs.Get(deviceHostnameHeader); got != wantDevice.Hostname {
			t.Fatalf("hostname header = %q, want %q", got, wantDevice.Hostname)
		}
		if got := hdrs.Get(deviceOSHeader); got != wantDevice.OS {
			t.Fatalf("os header = %q, want %q", got, wantDevice.OS)
		}
		if got := hdrs.Get(deviceArchHeader); got != wantDevice.Arch {
			t.Fatalf("arch header = %q, want %q", got, wantDevice.Arch)
		}
		if got := hdrs.Get(agentVersionHeader); got != wantDevice.AgentVersion {
			t.Fatalf("agent_version header = %q, want %q", got, wantDevice.AgentVersion)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for handshake headers")
	}

	select {
	case rep := <-gotReportCh:
		if rep.Device == nil || *rep.Device != wantDevice {
			t.Fatalf("report.Device = %+v, want %+v", rep.Device, wantDevice)
		}
		if len(rep.Resources) != 1 || rep.Resources[0].DisplayURL != wantDisplayURL {
			t.Fatalf("report.Resources = %+v, want display_url %q", rep.Resources, wantDisplayURL)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for periodic health report")
	}

	cancel()
	<-done
}

func TestDisplayURLNegotiated(t *testing.T) {
	hLegacy := http.Header{}
	hLegacy.Set(capabilitiesHeader, readinessCapability+";max_assignment_frame_bytes=65536")
	if displayURLNegotiated(hLegacy) {
		t.Fatal("expected displayURLNegotiated=false for readiness-only capability header")
	}

	hExtended := http.Header{}
	hExtended.Set(capabilitiesHeader, readinessCapability+";max_assignment_frame_bytes=65536, "+displayURLCapability)
	if !displayURLNegotiated(hExtended) {
		t.Fatal("expected displayURLNegotiated=true when resource.display_url.v1 is advertised")
	}
}

func TestReadinessV2DeviceMetadataAndDisplayURLManagementAPI(t *testing.T) {
	var routedPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	wantDisplayURL := u.Scheme + "://" + u.Host

	wantDevice := DeviceMetadata{
		Hostname:     "edge-v2",
		OS:           "linux",
		Arch:         "amd64",
		AgentVersion: "v1.2.0",
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Simulated Control Plane management store updated from Gateway readiness reports.
	storedDisplayURL := make(chan string, 1)
	gotReportCh := make(chan readinessReport, 1)

	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/workspaces/ws_1/resources" {
			select {
			case val := <-storedDisplayURL:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"id": "res_1", "display_url": val},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("X-Matrica-Session-Expires-At", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		w.Header().Set(capabilitiesHeader, readinessCapability+";max_assignment_frame_bytes=65536, "+displayURLCapability)
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{tunnelSubprotocol}})
		if err != nil {
			return
		}
		defer conn.CloseNow()

		netConn := websocket.NetConn(r.Context(), conn, websocket.MessageBinary)
		conf := yamux.DefaultConfig()
		conf.LogOutput = io.Discard
		sess, err := yamux.Client(netConn, conf)
		if err != nil {
			return
		}
		defer sess.Close()

		stream, err := sess.OpenStream()
		if err != nil {
			return
		}
		defer stream.Close()
		if _, err := stream.Write([]byte{'M', 'T', 0x01, 0x02}); err != nil {
			return
		}
		assignFrame, _ := json.Marshal(map[string]any{
			"kind": kindReadinessAssignments,
			"assignments": []map[string]string{
				{"resource_id": "res_1", "assignment_revision": "rev_1"},
			},
		})
		if _, err := stream.Write(append(assignFrame, '\n')); err != nil {
			return
		}

		line, err := bufio.NewReader(stream).ReadBytes('\n')
		if err != nil {
			return
		}
		var rep readinessReport
		if err := json.Unmarshal(line, &rep); err == nil {
			select {
			case storedDisplayURL <- rep.DisplayURL:
			default:
			}
			select {
			case gotReportCh <- rep:
			default:
			}
		}
		cancel()
	}))
	defer gateway.Close()

	cfg := Config{
		Device: wantDevice,
		Resources: []Resource{{
			ID:         "res_1",
			URL:        upstream.URL + "/internal/secret-path",
			HealthPath: "/healthz",
		}},
		ProbeInterval:    50 * time.Millisecond,
		SnapshotInterval: 100 * time.Millisecond,
	}
	transport := gateway.Client().Transport.(*http.Transport).Clone()
	done := make(chan error, 1)
	go func() {
		done <- runWithGatewayConfig(ctx, gateway.URL, DeviceCredential{
			ID:        "cred_1",
			Secret:    "dc_secret_1",
			ExpiresAt: time.Now().Add(time.Hour),
		}, cfg, transport)
	}()

	select {
	case rep := <-gotReportCh:
		if rep.Device == nil || *rep.Device != wantDevice {
			t.Fatalf("readinessReport.Device = %+v, want %+v", rep.Device, wantDevice)
		}
		if rep.DisplayURL != wantDisplayURL {
			t.Fatalf("readinessReport.DisplayURL = %q, want %q", rep.DisplayURL, wantDisplayURL)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for readiness v2 report")
	}

	// Verify GET .../resources returns the sanitized display_url.
	resp, err := gateway.Client().Get(gateway.URL + "/api/v1/workspaces/ws_1/resources")
	if err != nil {
		t.Fatalf("GET resources: %v", err)
	}
	defer resp.Body.Close()
	var body struct {
		Items []struct {
			ID         string `json:"id"`
			DisplayURL string `json:"display_url"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode resources: %v", err)
	}
	if len(body.Items) != 1 || body.Items[0].DisplayURL != wantDisplayURL {
		t.Fatalf("GET resources = %+v, want display_url %q", body.Items, wantDisplayURL)
	}

	// Verify local routing still uses Resource.URL with its local path.
	rt, err := NewWithConfig(cfg)
	if err != nil {
		t.Fatalf("NewWithConfig: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://agent.local/ping", nil)
	req.Header.Set("X-Matrica-Resource-Id", "res_1")
	rec := httptest.NewRecorder()
	rt.serveHTTP(rec, req)
	if rec.Code != http.StatusOK || routedPath != "/internal/secret-path/ping" {
		t.Fatalf("local routing failed: status=%d path=%q", rec.Code, routedPath)
	}

	cancel()
	<-done
}
