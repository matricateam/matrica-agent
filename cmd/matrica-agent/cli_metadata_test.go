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

func TestCLIEnrollSendsDeviceMetadataWithLegacyFallback(t *testing.T) {
	type legacyDevice struct {
		Hostname string `json:"hostname"`
		OS       string `json:"os"`
	}

	for _, strictLegacy := range []bool{true, false} {
		name := "extended"
		if strictLegacy {
			name = "legacy_fallback"
		}
		t.Run(name, func(t *testing.T) {
			var gotJoin, gotStart control.Device
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dec := json.NewDecoder(r.Body)
				dec.DisallowUnknownFields()
				switch r.URL.Path {
				case "/agent/v1/enrollments/join":
					if strictLegacy {
						var body struct {
							EnrollmentToken string       `json:"enrollment_token"`
							Device          legacyDevice `json:"device"`
						}
						if err := dec.Decode(&body); err != nil {
							w.WriteHeader(http.StatusBadRequest)
							_ = json.NewEncoder(w).Encode(map[string]string{"code": "invalid_request"})
							return
						}
						gotJoin = control.Device{Hostname: body.Device.Hostname, OS: body.Device.OS}
					} else {
						var body struct {
							EnrollmentToken string         `json:"enrollment_token"`
							Device          control.Device `json:"device"`
						}
						if err := dec.Decode(&body); err != nil {
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						gotJoin = body.Device
					}
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(control.Credential{
						NodeID:       "node_cli_1",
						CredentialID: "cred_cli_1",
						Secret:       "dc_cli_secret",
						IssuedAt:     time.Now().UTC(),
						ExpiresAt:    time.Now().UTC().Add(time.Hour),
					})
				case "/agent/v1/enrollments":
					if strictLegacy {
						var body struct {
							Mode   string       `json:"mode"`
							Device legacyDevice `json:"device"`
						}
						if err := dec.Decode(&body); err != nil {
							w.WriteHeader(http.StatusBadRequest)
							_ = json.NewEncoder(w).Encode(map[string]string{"code": "invalid_request"})
							return
						}
						gotStart = control.Device{Hostname: body.Device.Hostname, OS: body.Device.OS}
					} else {
						var body struct {
							Mode   string         `json:"mode"`
							Device control.Device `json:"device"`
						}
						if err := dec.Decode(&body); err != nil {
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						gotStart = body.Device
					}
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

			if strictLegacy {
				if gotJoin.Hostname != "cli-host" || gotJoin.OS != runtime.GOOS || gotJoin.Arch != "" {
					t.Fatalf("unexpected legacy join device: %+v", gotJoin)
				}
				if gotStart.Hostname != "cli-host" || gotStart.OS != runtime.GOOS || gotStart.Arch != "" {
					t.Fatalf("unexpected legacy start device: %+v", gotStart)
				}
			} else {
				if gotJoin.Arch != runtime.GOARCH || gotJoin.AgentVersion == "" {
					t.Fatalf("expected extended join metadata, got %+v", gotJoin)
				}
				if gotStart.Arch != runtime.GOARCH || gotStart.AgentVersion == "" {
					t.Fatalf("expected extended start metadata, got %+v", gotStart)
				}
			}
		})
	}
}
