package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEnrollmentSendsDeviceArchAndAgentVersion(t *testing.T) {
	want := Device{
		Hostname:     "dev-box",
		OS:           "linux",
		Arch:         "amd64",
		AgentVersion: "v1.2.3",
	}

	var gotJoin, gotStart Device
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent/v1/enrollments/join":
			var body struct {
				Device Device `json:"device"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode join: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotJoin = body.Device
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(Credential{
				NodeID:       "node_1",
				CredentialID: "cred_1",
				Secret:       "dc_secret_value",
				IssuedAt:     time.Now().UTC(),
				ExpiresAt:    time.Now().UTC().Add(time.Hour),
			})
		case "/agent/v1/enrollments":
			var body struct {
				Device Device `json:"device"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode start: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotStart = body.Device
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(Pending{
				EnrollmentID: "enr_1",
				PairingCode:  "ABCD-1234",
				ClaimProof:   "proof_1",
				ExpiresAt:    time.Now().UTC().Add(5 * time.Minute),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := client.Join(context.Background(), "tok_123", want); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if gotJoin != want {
		t.Fatalf("Join device = %+v, want %+v", gotJoin, want)
	}

	if _, err := client.Start(context.Background(), "headless", want); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if gotStart != want {
		t.Fatalf("Start device = %+v, want %+v", gotStart, want)
	}
}
