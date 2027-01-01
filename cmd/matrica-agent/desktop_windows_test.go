//go:build desktop

package main

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

func TestAllowedDesktopRequest(t *testing.T) {
	base := "http://127.0.0.1:43210/0123456789abcdef/"
	allowed := []string{
		base,
		base + "estedad.ttf",
		base + "font-license.txt",
		base + "gui.js",
		base + "state",
	}
	for _, u := range allowed {
		if !isAllowedDesktopRequest(base, u) {
			t.Errorf("expected allowed URL %q", u)
		}
	}
	blocked := []string{
		"",
		"https://example.com/",
		"http://127.0.0.1:43210/",
		"http://127.0.0.1:43210/favicon.ico",
		"http://127.0.0.1:43210/other/",
		"http://127.0.0.1:43211/0123456789abcdef/",
		"http://localhost:43210/0123456789abcdef/",
		base + "?extra=1",
		base + "../secret",
		base + "estedad.ttf?v=1",
		"https://127.0.0.1:43210/0123456789abcdef/",
		"javascript:alert(1)",
	}
	for _, u := range blocked {
		if isAllowedDesktopRequest(base, u) {
			t.Errorf("expected blocked URL %q", u)
		}
	}
}

func TestTrayIconAndTooltip(t *testing.T) {
	icon, owned := createMatricaHICON()
	if icon == 0 {
		t.Fatal("createMatricaHICON returned 0")
	}
	if owned {
		_, _, _ = procDestroyIcon.Call(icon)
	}

	tip := formatTrayTooltip(desktopTitle, guiView{
		Operation:   "enrolling",
		PairingCode: "ABCD-1234",
		ActiveCount: 1,
	})
	if !strings.Contains(tip, "منتظر تأیید کد تطبیق") || !strings.Contains(tip, "فعال: 1") {
		t.Fatalf("unexpected pairing tooltip: %q", tip)
	}

	var buf [128]uint16
	copyUTF16Fixed(buf[:], strings.Repeat("آ", 200))
	if buf[len(buf)-1] != 0 {
		t.Fatal("copyUTF16Fixed did not null-terminate truncated string")
	}
}

func TestDesktopFallbackExitDisconnectsTunnel(t *testing.T) {
	origDetect := detectWebView2
	origOpen := openDesktopBrowser
	var openedURL atomic.Value
	detectWebView2 = func() (string, error) { return "", nil }
	openDesktopBrowser = func(u string) { openedURL.Store(u) }
	t.Cleanup(func() {
		detectWebView2 = origDetect
		openDesktopBrowser = origOpen
	})

	runDesktopExitTunnelTest(t, false, func(h desktopTestHandle) {
		if h.WebView {
			t.Error("expected fallback mode without WebView2")
		}
		got, _ := openedURL.Load().(string)
		if got != h.URL {
			t.Errorf("fallback browser URL = %q, want %q", got, h.URL)
		}
	})
}

func TestDesktopExitDisconnectsTunnel(t *testing.T) {
	if os.Getenv("MATRICA_TEST_DESKTOP_WINDOW") != "1" {
		t.Skip("requires a Windows desktop session with Edge WebView2 Runtime")
	}
	runDesktopExitTunnelTest(t, true, func(h desktopTestHandle) {
		if !h.WebView {
			t.Error("expected embedded Edge WebView2 window")
		}
	})
}

func runDesktopExitTunnelTest(t *testing.T, expectWebView bool, check func(desktopTestHandle)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	expires := time.Now().Add(time.Hour)
	store := &credstore.Store{Dir: t.TempDir()}
	record := credstore.Record{
		NodeID: "node_desktop", CredentialID: "cred_desktop", Secret: "dc_desktop_fixture",
		IssuedAt: time.Now().UTC(), ExpiresAt: expires.UTC(),
	}
	if err := store.Save(record); err != nil {
		t.Fatal(err)
	}
	connected, disconnected := make(chan struct{}, 1), make(chan struct{}, 1)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Header.Get("Authorization") != "Bearer dc_desktop_fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Matrica-Session-Expires-At", expires.UTC().Format(time.RFC3339))
		socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer socket.CloseNow()
		connected <- struct{}{}
		_, _ = io.Copy(io.Discard, websocket.NetConn(ctx, socket, websocket.MessageBinary))
		disconnected <- struct{}{}
	}))
	defer gateway.Close()
	cert := filepath.Join(store.Dir, "gateway.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MATRICA_GATEWAY_URL", gateway.URL)
	t.Setenv("MATRICA_GATEWAY_CA_FILE", cert)
	t.Setenv("MATRICA_OTLP_URL", "")

	code := runDesktopWindow([]string{"--config-dir", store.Dir}, func(h desktopTestHandle) {
		if check != nil {
			check(h)
		}
		resp, err := http.Get(h.URL)
		if err != nil {
			t.Errorf("GET desktop local GUI failed: %v", err)
		} else {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `dir="rtl"`) || !strings.Contains(string(body), "Estedad") {
				t.Errorf("unexpected desktop GUI HTML response: status=%d", resp.StatusCode)
			}
		}
		h.Start()
		select {
		case <-connected:
		case <-ctx.Done():
			t.Error("desktop Start did not connect")
		}
		if expectWebView {
			// Give WebView2 a brief moment to complete initial render before closing.
			time.Sleep(300 * time.Millisecond)
		}
		h.Exit()
	})
	if code != 0 {
		t.Fatalf("desktop Exit returned %d", code)
	}
	select {
	case <-disconnected:
	case <-ctx.Done():
		t.Fatal("Gateway did not observe a disconnect at desktop Exit")
	}
	got, err := store.Load()
	if err != nil || got != record {
		t.Fatalf("desktop Exit changed the saved credential: %v", err)
	}
}
