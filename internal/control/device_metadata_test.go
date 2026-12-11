package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEnrollmentDeviceMetadataCompatibility(t *testing.T) {
	input := Device{
		Hostname:     "dev-box",
		OS:           "linux",
		Arch:         "amd64",
		AgentVersion: "v1.2.3",
	}

	type legacyDevice struct {
		Hostname string `json:"hostname"`
		OS       string `json:"os"`
	}

	t.Run("legacy control plane rejects unknown fields", func(t *testing.T) {
		var gotJoin, gotStart legacyDevice
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			switch r.URL.Path {
			case "/agent/v1/enrollments/join":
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
				_ = json.NewEncoder(w).Encode(Credential{
					NodeID:       "node_1",
					CredentialID: "cred_1",
					Secret:       "dc_secret_value",
					IssuedAt:     time.Now().UTC(),
					ExpiresAt:    time.Now().UTC().Add(time.Hour),
				})
			case "/agent/v1/enrollments":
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

		if _, err := client.Join(context.Background(), "tok_123", input); err != nil {
			t.Fatalf("Join: %v", err)
		}
		if gotJoin != (legacyDevice{Hostname: input.Hostname, OS: input.OS}) {
			t.Fatalf("Join legacy device = %+v", gotJoin)
		}

		if _, err := client.Start(context.Background(), "headless", input); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if gotStart != (legacyDevice{Hostname: input.Hostname, OS: input.OS}) {
			t.Fatalf("Start legacy device = %+v", gotStart)
		}
	})

	t.Run("extended control plane receives arch and agent_version", func(t *testing.T) {
		var gotJoin, gotStart Device
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			switch r.URL.Path {
			case "/agent/v1/enrollments/join":
				var body struct {
					EnrollmentToken string `json:"enrollment_token"`
					Device          Device `json:"device"`
				}
				if err := dec.Decode(&body); err != nil {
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
					Mode   string `json:"mode"`
					Device Device `json:"device"`
				}
				if err := dec.Decode(&body); err != nil {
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
		client.SupportsDeviceMetadata = true

		if _, err := client.Join(context.Background(), "tok_123", input); err != nil {
			t.Fatalf("Join: %v", err)
		}
		if gotJoin != input {
			t.Fatalf("Join device = %+v, want %+v", gotJoin, input)
		}

		if _, err := client.Start(context.Background(), "headless", input); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if gotStart != input {
			t.Fatalf("Start device = %+v, want %+v", gotStart, input)
		}
	})
}
