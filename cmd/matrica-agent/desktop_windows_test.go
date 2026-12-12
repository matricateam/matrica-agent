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
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lxn/walk"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

func TestDesktopExitDisconnectsTunnel(t *testing.T) {
	if os.Getenv("MATRICA_TEST_DESKTOP_WINDOW") != "1" {
		t.Skip("requires a Windows desktop and the embedded application manifest")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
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
	code := runDesktopWindow([]string{"--config-dir", store.Dir}, func(window *walk.MainWindow, start, _, exit func()) {
		window.Synchronize(start)
		go func() {
			select {
			case <-connected:
			case <-ctx.Done():
				t.Error("desktop Start did not connect")
			}
			window.Synchronize(exit)
		}()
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
