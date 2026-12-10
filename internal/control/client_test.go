package control

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const secret = "dc_test_active"

func credentialJSON(node string) string {
	return fmt.Sprintf(`{"node_id":%q,"credential_id":"cred_demo_09","credential_secret":%q,"issued_at":"2026-12-09T10:00:00Z","expires_at":"2026-12-12T10:00:00Z"}`, node, secret)
}

func newClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewRequiresHTTPSOutsideLoopback(t *testing.T) {
	for _, u := range []string{"http://control.example.test", "ftp://127.0.0.1", "https://user:pw@control.example.test", "https://control.example.test/?t=1", "/relative"} {
		if _, err := New(u, nil); err == nil {
			t.Errorf("%s was accepted", u)
		}
	}
	for _, u := range []string{"https://control.example.test", "http://127.0.0.1:8088", "http://localhost:8088", "http://[::1]:8088"} {
		if _, err := New(u, nil); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestJoinSendsTokenOnlyInBody(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/agent/v1/enrollments/join" || strings.Contains(r.URL.String(), "enr_") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		want := `{"device":{"hostname":"qa-api-linux","os":"linux"},"enrollment_token":"enr_test_valid"}`
		if string(body) != want {
			t.Errorf("body %s", body)
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, credentialJSON("node_demo_07"))
	})
	cred, err := c.Join(context.Background(), "enr_test_valid", Device{Hostname: "qa-api-linux", OS: "linux"})
	if err != nil {
		t.Fatal(err)
	}
	if cred.NodeID != "node_demo_07" || cred.Secret != secret || cred.ExpiresAt.Sub(cred.IssuedAt) != 72*time.Hour {
		t.Fatalf("unexpected credential %v", cred)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if strings.Contains(fmt.Sprintf(verb, cred), secret) {
			t.Fatalf("%s printed the secret", verb)
		}
	}
}

func TestErrorsCarryOnlyStatusAndCode(t *testing.T) {
	cases := []struct {
		status     int
		body       string
		code       string
		definitive bool
	}{
		{409, `{"code":"enrollment_consumed"}`, "enrollment_consumed", true},
		{410, `{"code":"enrollment_expired"}`, "enrollment_expired", true},
		{401, `{"code":"unauthorized"}`, "unauthorized", true},
		{503, `{"code":"unavailable"}`, "unavailable", false},
		{400, `{"code":"Bad code enr_secret_echo"}`, "", true},
		{502, `<html>enr_secret_echo</html>`, "", false},
	}
	for _, tc := range cases {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		})
		_, err := c.Join(context.Background(), "enr_secret_echo", Device{Hostname: "h", OS: "linux"})
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("%d: got %v", tc.status, err)
		}
		if apiErr.Status != tc.status || apiErr.Code != tc.code || (apiErr.Definitive() != tc.definitive && tc.status != 502) {
			t.Errorf("%d: got %+v", tc.status, apiErr)
		}
		if strings.Contains(err.Error(), "enr_secret_echo") {
			t.Errorf("%d: error echoed the token: %v", tc.status, err)
		}
	}
}

func TestClaimSendsProofInHeader(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer claim_test_manual" || strings.Contains(r.URL.String(), "claim_test") {
			t.Errorf("proof not in header: %s", r.URL)
		}
		if r.URL.Path != "/agent/v1/enrollments/enrollment_demo_manual/claim" || string(body) != `{"completion_token":"cmp_test_manual"}` {
			t.Errorf("unexpected request %s %s", r.URL.Path, body)
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, credentialJSON("node_demo_07"))
	})
	if _, err := c.Claim(context.Background(), "enrollment_demo_manual", "claim_test_manual", "cmp_test_manual"); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverRejectsIncompleteCredential(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"node_id":"node_demo_11"}`)
	})
	if _, err := c.Recover(context.Background(), "rec_test_recover"); err == nil {
		t.Fatal("incomplete credential accepted")
	}
}

func TestRetryAfterIsParsed(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"code":"rate_limited"}`)
	})
	_, err := c.Status(context.Background(), "enrollment_demo_headless", "claim_test_headless")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.RetryAfter != 7*time.Second || apiErr.Definitive() {
		t.Fatalf("got %v", err)
	}
}

func TestWatchReadsFramesAndResumes(t *testing.T) {
	var mu sync.Mutex
	var lastIDs []string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastIDs = append(lastIDs, r.Header.Get("Last-Event-ID"))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer claim_test_headless" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"code":"invalid_claim_proof"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		io.WriteString(w, "retry: 1000\n\n: keep-alive\n\nid: enroll_status_1\nevent: enrollment.status\ndata: {\"enrollment_id\":\"enrollment_demo_headless\",\"status\":\"pending\"}\n\n")
		io.WriteString(w, "id: other\nevent: enrollment.status\ndata: {\"enrollment_id\":\"someone_else\",\"status\":\"approved\"}\n\n")
	})
	var seen []StatusEvent
	err := c.Watch(context.Background(), "enrollment_demo_headless", "claim_test_headless", "enroll_status_0", func(ev StatusEvent) bool {
		seen = append(seen, ev)
		return true
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v", err)
	}
	if len(seen) != 1 || seen[0] != (StatusEvent{ID: "enroll_status_1", Status: "pending"}) {
		t.Fatalf("frames %v", seen)
	}
	if lastIDs[0] != "enroll_status_0" {
		t.Fatalf("Last-Event-ID %q", lastIDs[0])
	}
	err = c.Watch(context.Background(), "enrollment_demo_headless", "claim_test_wrong", "", func(StatusEvent) bool { return true })
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 401 || !apiErr.Definitive() {
		t.Fatalf("wrong proof: %v", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var hits int32
	var mu sync.Mutex
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, credentialJSON("node_demo_07"))
	}))
	defer other.Close()
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+r.URL.Path, status)
		})
		calls := []func() error{
			func() error {
				_, err := c.Join(context.Background(), "enr_test_valid", Device{Hostname: "h", OS: "linux"})
				return err
			},
			func() error {
				_, err := c.Claim(context.Background(), "e", "claim_test_manual", "cmp_test_manual")
				return err
			},
			func() error { _, err := c.Recover(context.Background(), "rec_test_recover"); return err },
			func() error { _, err := c.Status(context.Background(), "e", "claim_test_manual"); return err },
			func() error {
				return c.Watch(context.Background(), "e", "claim_test_manual", "", func(StatusEvent) bool { return false })
			},
		}
		for i, call := range calls {
			var apiErr *APIError
			if err := call(); !errors.As(err, &apiErr) || apiErr.Status != status {
				t.Fatalf("%d/%d: got %v", status, i, err)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("redirect target received %d requests", hits)
	}
}
