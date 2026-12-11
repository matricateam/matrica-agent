// Package control is the Agent's HTTP client for the Control Plane
// enrollment and recovery operations of contracts/v1.
//
// Raw tokens, claim proofs and device secrets travel only in request
// bodies or the Authorization header. They never appear in URLs, errors
// or the String form of the returned values.
package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Timeouts follow x-timeout-ms in contracts/v1/openapi.json.
const (
	requestTimeout     = time.Second
	streamOpenTimeout  = 2 * time.Second
	maxErrorBodyBytes  = 4 << 10
	maxResultBodyBytes = 16 << 10
)

// Device is display information only. The Control Plane never derives node
// identity from it.
type Device struct {
	Hostname     string `json:"hostname"`
	OS           string `json:"os"`
	Arch         string `json:"arch,omitempty"`
	AgentVersion string `json:"agent_version,omitempty"`
}

// Credential is the device credential issued by Join, Claim or Recover.
type Credential struct {
	NodeID       string    `json:"node_id"`
	CredentialID string    `json:"credential_id"`
	Secret       string    `json:"credential_secret"`
	IssuedAt     time.Time `json:"issued_at"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// String omits the secret so that the value is safe to log.
func (c Credential) String() string {
	return fmt.Sprintf("node=%s credential=%s expires_at=%s", c.NodeID, c.CredentialID, c.ExpiresAt.UTC().Format(time.RFC3339))
}

// GoString keeps %#v from printing the secret.
func (c Credential) GoString() string { return "control.Credential{" + c.String() + "}" }

func (c Credential) validate() error {
	if c.NodeID == "" || c.CredentialID == "" || !strings.HasPrefix(c.Secret, "dc_") || c.ExpiresAt.IsZero() {
		return errors.New("control plane returned an incomplete credential")
	}
	return nil
}

// Pending is the result of StartEnrollment.
type Pending struct {
	EnrollmentID string    `json:"enrollment_id"`
	PairingCode  string    `json:"pairing_code"`
	ClaimProof   string    `json:"claim_proof"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// String omits the claim proof so that the value is safe to log.
func (p Pending) String() string {
	return fmt.Sprintf("enrollment=%s pairing_code=%s expires_at=%s", p.EnrollmentID, p.PairingCode, p.ExpiresAt.UTC().Format(time.RFC3339))
}

// GoString keeps %#v from printing the claim proof.
func (p Pending) GoString() string { return "control.Pending{" + p.String() + "}" }

// Enrollment statuses from the EnrollmentStatus schema.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusExpired  = "expired"
	StatusConsumed = "consumed"
)

// APIError is a non-success answer from the Control Plane. It carries only
// the HTTP status and the contract error code.
type APIError struct {
	Operation  string
	Status     int
	Code       string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	code := e.Code
	if code == "" {
		code = "unknown"
	}
	return fmt.Sprintf("%s: control plane answered %d %s", e.Operation, e.Status, code)
}

// Definitive reports whether repeating the same request cannot succeed.
func (e *APIError) Definitive() bool {
	// 3xx is included: redirects are never followed, so repeating the
	// request reaches the same answer.
	return e.Status < 500 && e.Status != http.StatusTooManyRequests
}

// Client calls the Agent-facing operations of the Control Plane.
type Client struct {
	base                   *url.URL
	http                   *http.Client
	SupportsDeviceMetadata bool
}

// New returns a client for baseURL. HTTPS is required except for a loopback
// host, which is used with the local contract mock.
func New(baseURL string, httpClient *http.Client) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || u.Host == "" {
		return nil, errors.New("control plane URL must be absolute")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("control plane URL must not carry credentials, a query or a fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return nil, errors.New("control plane URL must use https outside loopback")
		}
	default:
		return nil, errors.New("control plane URL must use https")
	}
	// Requests carry tokens, proofs and secrets. A redirect would resend
	// them to a target that was never checked, possibly over plain HTTP,
	// so redirects are returned as errors instead of followed.
	c := http.Client{}
	if httpClient != nil {
		c = *httpClient
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: u, http: &c}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c *Client) endpoint(segments ...string) string {
	u := *c.base
	escaped := make([]string, len(segments))
	for i, s := range segments {
		escaped[i] = url.PathEscape(s)
	}
	u.Path = c.base.Path + "/" + strings.Join(escaped, "/")
	u.RawPath = ""
	return u.String()
}

func (c *Client) legacyDevice(device Device) Device {
	return Device{
		Hostname: device.Hostname,
		OS:       device.OS,
	}
}

func isStrictReject(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest
}

// Join consumes a one-time enrollment token (JoinWithToken).
func (c *Client) Join(ctx context.Context, enrollmentToken string, device Device) (Credential, error) {
	payload := c.legacyDevice(device)
	if c.SupportsDeviceMetadata {
		payload = device
	}
	var cred Credential
	err := c.do(ctx, "JoinWithToken", http.MethodPost, c.endpoint("agent", "v1", "enrollments", "join"), "", map[string]interface{}{"enrollment_token": enrollmentToken, "device": payload}, http.StatusCreated, &cred)
	if err != nil && c.SupportsDeviceMetadata && isStrictReject(err) {
		err = c.do(ctx, "JoinWithToken", http.MethodPost, c.endpoint("agent", "v1", "enrollments", "join"), "", map[string]interface{}{"enrollment_token": enrollmentToken, "device": c.legacyDevice(device)}, http.StatusCreated, &cred)
	}
	if err == nil {
		err = cred.validate()
	}
	return cred, err
}

// Start begins a platform-approval enrollment (StartEnrollment).
// mode is "headless" or "manual".
func (c *Client) Start(ctx context.Context, mode string, device Device) (Pending, error) {
	payload := c.legacyDevice(device)
	if c.SupportsDeviceMetadata {
		payload = device
	}
	var p Pending
	err := c.do(ctx, "StartEnrollment", http.MethodPost, c.endpoint("agent", "v1", "enrollments"), "", map[string]interface{}{"mode": mode, "device": payload}, http.StatusCreated, &p)
	if err != nil && c.SupportsDeviceMetadata && isStrictReject(err) {
		err = c.do(ctx, "StartEnrollment", http.MethodPost, c.endpoint("agent", "v1", "enrollments"), "", map[string]interface{}{"mode": mode, "device": c.legacyDevice(device)}, http.StatusCreated, &p)
	}
	if err == nil && (p.EnrollmentID == "" || p.ClaimProof == "" || p.PairingCode == "") {
		err = errors.New("control plane returned an incomplete enrollment")
	}
	return p, err
}

// Status reads the current status of an enrollment (GetEnrollmentStatus).
func (c *Client) Status(ctx context.Context, enrollmentID, claimProof string) (string, error) {
	var out struct {
		Status string `json:"status"`
	}
	err := c.do(ctx, "GetEnrollmentStatus", http.MethodGet, c.endpoint("agent", "v1", "enrollments", enrollmentID, "status"), claimProof, nil, http.StatusOK, &out)
	return out.Status, err
}

// Claim exchanges an approved enrollment for a credential (ClaimEnrollment).
// completionToken is required in manual mode and empty otherwise.
func (c *Client) Claim(ctx context.Context, enrollmentID, claimProof, completionToken string) (Credential, error) {
	body := map[string]string{}
	if completionToken != "" {
		body["completion_token"] = completionToken
	}
	var cred Credential
	err := c.do(ctx, "ClaimEnrollment", http.MethodPost, c.endpoint("agent", "v1", "enrollments", enrollmentID, "claim"), claimProof, body, http.StatusCreated, &cred)
	if err == nil {
		err = cred.validate()
	}
	return cred, err
}

// Recover exchanges a recovery token for a fresh credential of the same node
// (RecoverNode).
func (c *Client) Recover(ctx context.Context, recoveryToken string) (Credential, error) {
	body := map[string]string{"recovery_token": recoveryToken}
	var cred Credential
	err := c.do(ctx, "RecoverNode", http.MethodPost, c.endpoint("agent", "v1", "recovery"), "", body, http.StatusCreated, &cred)
	if err == nil {
		err = cred.validate()
	}
	return cred, err
}

func (c *Client) do(ctx context.Context, op, method, target, bearer string, body interface{}, want int, out interface{}) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("%s: encode request: %w", op, err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &TransportError{Operation: op, Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		return readAPIError(op, resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResultBodyBytes)).Decode(out); err != nil {
		return fmt.Errorf("%s: decode response: %w", op, err)
	}
	return nil
}

// TransportError is a network failure before any answer arrived. It is
// transient: the request may be repeated.
type TransportError struct {
	Operation string
	Err       error
}

func (e *TransportError) Error() string {
	// url.Error repeats the target URL. URLs never carry secrets, but the
	// message is kept short and stable for operators.
	var ue *url.Error
	if errors.As(e.Err, &ue) {
		return fmt.Sprintf("%s: control plane unreachable: %v", e.Operation, ue.Err)
	}
	return fmt.Sprintf("%s: control plane unreachable: %v", e.Operation, e.Err)
}

func (e *TransportError) Unwrap() error { return e.Err }

func readAPIError(op string, resp *http.Response) error {
	apiErr := &APIError{Operation: op, Status: resp.StatusCode}
	var payload struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxErrorBodyBytes)).Decode(&payload) == nil && validCode(payload.Code) {
		apiErr.Code = payload.Code
	}
	if s := resp.Header.Get("Retry-After"); s != "" {
		if secs, err := strconv.Atoi(s); err == nil && secs >= 0 {
			apiErr.RetryAfter = time.Duration(secs) * time.Second
		}
	}
	return apiErr
}

// validCode matches the Error schema pattern ^[a-z][a-z0-9_]*$ so that an
// unexpected body cannot inject arbitrary text into operator messages.
func validCode(code string) bool {
	if code == "" || len(code) > 64 || code[0] < 'a' || code[0] > 'z' {
		return false
	}
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}
