package enroll

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/matricateam/matrica-agent/internal/control"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

var issued = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func cred(node, id, secret string) control.Credential {
	return control.Credential{NodeID: node, CredentialID: id, Secret: secret, IssuedAt: issued, ExpiresAt: issued.Add(72 * time.Hour)}
}

type fakeAPI struct {
	joinErr     error
	recoverCred control.Credential
	recoverErr  error
	calls       int
	streams     [][]control.StatusEvent // one entry per Watch call
	streamErr   error
	lastIDs     []string
	completion  string
	claimCalls  int
}

func (f *fakeAPI) Join(context.Context, string, control.Device) (control.Credential, error) {
	f.calls++
	if f.joinErr != nil {
		return control.Credential{}, f.joinErr
	}
	return cred("node_demo_07", "cred_demo_09", "dc_test_active"), nil
}

func (f *fakeAPI) Start(_ context.Context, mode string, _ control.Device) (control.Pending, error) {
	f.calls++
	return control.Pending{EnrollmentID: "enrollment_demo_" + mode, PairingCode: "ECRZ-VFDV", ClaimProof: "claim_test_" + mode, ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func (f *fakeAPI) Watch(_ context.Context, _, _, lastID string, on func(control.StatusEvent) bool) error {
	f.lastIDs = append(f.lastIDs, lastID)
	if len(f.streams) == 0 {
		return f.streamErr
	}
	frames := f.streams[0]
	f.streams = f.streams[1:]
	for _, ev := range frames {
		if !on(ev) {
			return nil
		}
	}
	return io.ErrUnexpectedEOF
}

func (f *fakeAPI) Claim(_ context.Context, _, _, completion string) (control.Credential, error) {
	f.claimCalls++
	f.completion = completion
	return cred("node_demo_07", "cred_demo_09", "dc_test_active"), nil
}

func (f *fakeAPI) Recover(context.Context, string) (control.Credential, error) {
	f.calls++
	return f.recoverCred, f.recoverErr
}

func newService(t *testing.T, api API) *Service {
	return &Service{API: api, Store: &credstore.Store{Dir: t.TempDir()}, Device: control.Device{Hostname: "qa-api-linux", OS: "linux"}, ReconnectDelay: time.Millisecond, MaxReconnectDelay: time.Millisecond}
}

func TestRejectedJoinStoresNothing(t *testing.T) {
	for _, code := range []string{"enrollment_consumed", "enrollment_expired", "unauthorized"} {
		svc := newService(t, &fakeAPI{joinErr: &control.APIError{Status: 409, Code: code}})
		if _, err := svc.Join(context.Background(), "enr_x"); err == nil {
			t.Fatalf("%s: join succeeded", code)
		}
		if _, err := svc.Store.Load(); !errors.Is(err, credstore.ErrNotFound) {
			t.Fatalf("%s: store changed: %v", code, err)
		}
	}
}

func TestSecondEnrollmentIsRefused(t *testing.T) {
	api := &fakeAPI{}
	svc := newService(t, api)
	if _, err := svc.Join(context.Background(), "enr_test_valid"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Join(context.Background(), "enr_test_valid"); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Fatalf("got %v", err)
	}
	if _, err := svc.Approval(context.Background(), ModeHeadless, nil, nil); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Fatalf("got %v", err)
	}
	if api.calls != 1 {
		t.Fatalf("made %d Control Plane requests, want one", api.calls)
	}
}

func TestHeadlessReconnectsAfterDrop(t *testing.T) {
	api := &fakeAPI{streams: [][]control.StatusEvent{
		{{ID: "enroll_status_1", Status: "pending"}},
		{{ID: "enroll_status_2", Status: "approved"}},
	}}
	svc := newService(t, api)
	var shown control.Pending
	rec, err := svc.Approval(context.Background(), ModeHeadless, func(p control.Pending) { shown = p }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if shown.PairingCode != "ECRZ-VFDV" || rec.NodeID != "node_demo_07" || api.completion != "" {
		t.Fatalf("unexpected result %v %v", shown, rec)
	}
	if len(api.lastIDs) != 2 || api.lastIDs[1] != "enroll_status_1" {
		t.Fatalf("reconnect did not resume: %v", api.lastIDs)
	}
}

func TestHeadlessStopsOnDefinitiveDenialOrEnd(t *testing.T) {
	denied := &fakeAPI{streamErr: &control.APIError{Status: 401, Code: "invalid_claim_proof"}}
	if _, err := newService(t, denied).Approval(context.Background(), ModeHeadless, nil, nil); err == nil || denied.claimCalls != 0 {
		t.Fatalf("denial: %v", err)
	}
	expired := &fakeAPI{streams: [][]control.StatusEvent{{{ID: "e", Status: "expired"}}}}
	if _, err := newService(t, expired).Approval(context.Background(), ModeHeadless, nil, nil); !errors.Is(err, ErrEnrollmentEnded) || expired.claimCalls != 0 {
		t.Fatalf("expired: %v", err)
	}
}

func TestManualClaimUsesCompletionToken(t *testing.T) {
	api := &fakeAPI{}
	svc := newService(t, api)
	_, err := svc.Approval(context.Background(), ModeManual, nil, func(context.Context) (string, error) { return "cmp_test_manual", nil })
	if err != nil || api.completion != "cmp_test_manual" {
		t.Fatalf("got %v %q", err, api.completion)
	}
}

func TestRecoveryKeepsNode(t *testing.T) {
	old := credstore.Record{NodeID: "node_demo_11", CredentialID: "cred_demo_22", Secret: "dc_test_expired", IssuedAt: issued, ExpiresAt: issued}
	api := &fakeAPI{recoverCred: cred("node_demo_07", "cred_demo_09", "dc_test_active")}
	svc := newService(t, api)
	if err := svc.Store.Save(old); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Recover(context.Background(), "rec_x", ""); !errors.Is(err, credstore.ErrNodeMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	for _, code := range []string{"recovery_consumed", "recovery_expired", "unauthorized"} {
		api.recoverErr = &control.APIError{Status: 410, Code: code}
		if _, err := svc.Recover(context.Background(), "rec_x", ""); err == nil {
			t.Fatalf("%s accepted", code)
		}
	}
	if got, _ := svc.Store.Load(); got != old {
		t.Fatal("rejected recovery changed the credential")
	}
	api.recoverErr = nil
	api.recoverCred = cred("node_demo_11", "cred_demo_23", "dc_test_recovered")
	rec, err := svc.Recover(context.Background(), "rec_test_recover", "")
	if err != nil || rec.NodeID != "node_demo_11" || rec.CredentialID != "cred_demo_23" {
		t.Fatalf("got %v %v", rec, err)
	}
	if !rec.Session().CanAttempt(issued) || (credstore.Record{ExpiresAt: issued}).Session().CanAttempt(issued) {
		t.Fatal("recovered credential must start a new session")
	}
}

func TestRecoveryNeedsKnownNode(t *testing.T) {
	svc := newService(t, &fakeAPI{})
	if _, err := svc.Recover(context.Background(), "rec_x", ""); !errors.Is(err, credstore.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestRecoveryFlagCannotOverrideStoredNode(t *testing.T) {
	old := credstore.Record{NodeID: "node_demo_11", CredentialID: "cred_demo_22", Secret: "dc_test_expired", IssuedAt: issued, ExpiresAt: issued}
	api := &fakeAPI{recoverCred: cred("node_demo_07", "cred_demo_09", "dc_test_active")}
	svc := newService(t, api)
	if err := svc.Store.Save(old); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Recover(context.Background(), "rec_x", "node_demo_07"); !errors.Is(err, credstore.ErrNodeMismatch) {
		t.Fatalf("got %v", err)
	}
	if api.calls != 0 {
		t.Fatal("the recovery token was spent before the node check")
	}
	if got, _ := svc.Store.Load(); got != old {
		t.Fatal("stored credential changed")
	}
}

func TestRecoveryWithoutStoredCredentialUsesFlag(t *testing.T) {
	api := &fakeAPI{recoverCred: cred("node_demo_11", "cred_demo_23", "dc_test_recovered")}
	svc := newService(t, api)
	if _, err := svc.Recover(context.Background(), "rec_x", "node_demo_07"); !errors.Is(err, credstore.ErrNodeMismatch) {
		t.Fatalf("got %v", err)
	}
	if _, err := svc.Store.Load(); !errors.Is(err, credstore.ErrNotFound) {
		t.Fatal("mismatched recovery stored a credential")
	}
	if rec, err := svc.Recover(context.Background(), "rec_x", "node_demo_11"); err != nil || rec.NodeID != "node_demo_11" {
		t.Fatalf("got %v %v", rec, err)
	}
}

func TestConcurrentOperationsAreSerialized(t *testing.T) {
	api := &fakeAPI{}
	svc := newService(t, api)
	unlock, err := (&credstore.Store{Dir: svc.Store.Dir}).Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Join(context.Background(), "enr_test_valid"); !errors.Is(err, credstore.ErrBusy) {
		t.Fatalf("join: %v", err)
	}
	if _, err := svc.Approval(context.Background(), ModeHeadless, nil, nil); !errors.Is(err, credstore.ErrBusy) {
		t.Fatalf("approval: %v", err)
	}
	if _, err := svc.Recover(context.Background(), "rec_x", "node_demo_11"); !errors.Is(err, credstore.ErrBusy) {
		t.Fatalf("recover: %v", err)
	}
	if api.calls != 0 {
		t.Fatal("a busy store still reached the Control Plane")
	}
	unlock()
	if _, err := svc.Join(context.Background(), "enr_test_valid"); err != nil {
		t.Fatalf("after unlock: %v", err)
	}
}

func TestParallelJoinsCreateOneNode(t *testing.T) {
	dir := t.TempDir()
	const n = 8
	results := make(chan error, n)
	apis := make([]*fakeAPI, n)
	for i := range apis {
		apis[i] = &fakeAPI{}
		svc := &Service{API: apis[i], Store: &credstore.Store{Dir: dir}, Device: control.Device{Hostname: "h", OS: "linux"}}
		go func() {
			_, err := svc.Join(context.Background(), "enr_test_valid")
			results <- err
		}()
	}
	ok, calls := 0, 0
	for i := 0; i < n; i++ {
		err := <-results
		switch {
		case err == nil:
			ok++
		case errors.Is(err, credstore.ErrBusy), errors.Is(err, ErrAlreadyEnrolled):
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	for _, a := range apis {
		calls += a.calls
	}
	if ok != 1 || calls != 1 {
		t.Fatalf("%d joins succeeded and %d reached the Control Plane, want 1 and 1", ok, calls)
	}
}
