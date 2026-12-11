package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/matricateam/matrica-agent/internal/control"
)

func TestCLIEnrollSingleRequestOnCurrentControlPlane(t *testing.T) {
	type legacyDevice struct {
		Hostname string `json:"hostname"`
		OS       string `json:"os"`
	}

	var joinCalls, startCalls int
	var gotJoin, gotStart legacyDevice
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		switch r.URL.Path {
		case "/agent/v1/enrollments/join":
			joinCalls++
			var body struct {
				EnrollmentToken string       `json:"enrollment_token"`
				Device          legacyDevice `json:"device"`
			}
			if err := dec.Decode(&body); err != nil {
				t.Errorf("strict legacy decode join failed: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotJoin = body.Device
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(control.Credential{
				NodeID:       "node_cli_1",
				CredentialID: "cred_cli_1",
				Secret:       "dc_cli_secret",
				IssuedAt:     time.Now().UTC(),
				ExpiresAt:    time.Now().UTC().Add(time.Hour),
			})
		case "/agent/v1/enrollments":
			startCalls++
			var body struct {
				Mode   string       `json:"mode"`
				Device legacyDevice `json:"device"`
			}
			if err := dec.Decode(&body); err != nil {
				t.Errorf("strict legacy decode start failed: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotStart = body.Device
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(control.Pending{
				EnrollmentID: "enr_cli_1",
				PairingCode:  "ABCD-1234",
				ClaimProof:   "proof_cli_1",
				ExpiresAt:    time.Now().UTC().Add(5 * time.Minute),
			})
		case "/agent/v1/enrollments/enr_cli_1/claim":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(control.Credential{
				NodeID:       "node_cli_2",
				CredentialID: "cred_cli_2",
				Secret:       "dc_cli_secret_2",
				IssuedAt:     time.Now().UTC(),
				ExpiresAt:    time.Now().UTC().Add(time.Hour),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	// Join flow
	var outJoin, errJoin bytes.Buffer
	code := run(context.Background(), []string{
		"enroll", "--control", server.URL, "--config-dir", t.TempDir(), "--hostname", "cli-host",
	}, strings.NewReader("tok_join\n"), &outJoin, &errJoin, time.Now)
	if code != 0 {
		t.Fatalf("CLI join failed (code=%d): %s", code, errJoin.String())
	}

	// Manual approval (Start + Claim) flow
	var outStart, errStart bytes.Buffer
	code = run(context.Background(), []string{
		"enroll", "--approval", "manual", "--control", server.URL, "--config-dir", t.TempDir(), "--hostname", "cli-host",
	}, strings.NewReader("comp_tok\n"), &outStart, &errStart, time.Now)
	if code != 0 {
		t.Fatalf("CLI manual approval failed (code=%d): %s", code, errStart.String())
	}

	if joinCalls != 1 {
		t.Fatalf("joinCalls = %d, want 1", joinCalls)
	}
	if startCalls != 1 {
		t.Fatalf("startCalls = %d, want 1", startCalls)
	}
	if gotJoin.Hostname != "cli-host" || gotJoin.OS != runtime.GOOS {
		t.Fatalf("unexpected join device: %+v", gotJoin)
	}
	if gotStart.Hostname != "cli-host" || gotStart.OS != runtime.GOOS {
		t.Fatalf("unexpected start device: %+v", gotStart)
	}
}
