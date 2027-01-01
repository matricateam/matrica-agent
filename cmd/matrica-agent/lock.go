package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/matricateam/matrica-agent/internal/agent"
	"github.com/matricateam/matrica-agent/internal/atomicfile"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

const (
	tunnelLockName    = ".tunnel.lock"
	guiLockName       = ".gui.lock"
	guiIPCName        = ".gui.ipc"
	runtimeStatusFile = "runtime-status.json"
	activateHeader    = "X-Matrica-Activate"
)

var errIdentityBusy = errors.New("تونل برای همین پروفایل یا هویت دستگاه در حال اجراست.")

func profileTunnelLockPath(profileDir string) string {
	return filepath.Join(profileDir, tunnelLockName)
}

func nodeIdentityLockPath(catalogDir, nodeID string) string {
	if catalogDir == "" || nodeID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(nodeID))
	return filepath.Join(catalogDir, ".locks", "node-"+hex.EncodeToString(sum[:12])+".lock")
}

// acquireIdentityLock prevents concurrent tunnel execution for the same
// profile directory or the same enrolled node_id across CLI and GUI processes.
// Both locks are OS-owned file locks and are automatically released on crash.
func acquireIdentityLock(catalogDir, profileDir, nodeID string) (func(), error) {
	unlockProfile, err := credstore.LockPath(profileTunnelLockPath(profileDir))
	if err != nil {
		if errors.Is(err, credstore.ErrBusy) {
			return nil, errIdentityBusy
		}
		return nil, err
	}
	var unlockNode func()
	if nodeLock := nodeIdentityLockPath(catalogDir, nodeID); nodeLock != "" {
		unlockNode, err = credstore.LockPath(nodeLock)
		if err != nil {
			unlockProfile()
			if errors.Is(err, credstore.ErrBusy) {
				return nil, errIdentityBusy
			}
			return nil, err
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if unlockNode != nil {
				unlockNode()
			}
			unlockProfile()
		})
	}, nil
}

func isProfileLocked(profileDir string) bool {
	if profileDir == "" {
		return false
	}
	locked, err := credstore.IsPathLocked(profileTunnelLockPath(profileDir))
	return err == nil && locked
}

func isIdentityRunning(catalogDir, profileDir, nodeID string) bool {
	if isProfileLocked(profileDir) {
		return true
	}
	if nodeLock := nodeIdentityLockPath(catalogDir, nodeID); nodeLock != "" {
		if locked, err := credstore.IsPathLocked(nodeLock); err == nil && locked {
			return true
		}
	}
	return false
}

func writeRuntimeStatus(profileDir string, st agent.TunnelStatus) {
	if profileDir == "" {
		return
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = atomicfile.Write(filepath.Join(profileDir, runtimeStatusFile), append(data, '\n'), nil)
}

func clearRuntimeStatus(profileDir string) {
	if profileDir == "" {
		return
	}
	_ = os.Remove(filepath.Join(profileDir, runtimeStatusFile))
}

func readRuntimeStatus(catalogDir, profileDir, nodeID string) (agent.TunnelStatus, bool) {
	running := isProfileLocked(profileDir)
	data, err := atomicfile.Read(filepath.Join(profileDir, runtimeStatusFile))
	if err != nil {
		if running {
			return agent.TunnelStatus{Phase: agent.PhaseConnecting}, true
		}
		return agent.TunnelStatus{Phase: agent.PhaseStopped}, false
	}
	var st agent.TunnelStatus
	if json.Unmarshal(data, &st) != nil {
		if running {
			return agent.TunnelStatus{Phase: agent.PhaseConnecting}, true
		}
		return agent.TunnelStatus{Phase: agent.PhaseStopped}, false
	}
	if st.Phase == "" {
		st.Phase = agent.PhaseStopped
	}
	// If no live process holds the OS identity lock, active phases indicate a
	// crashed or exited process; never report a stale connected/retrying state.
	if !running {
		switch st.Phase {
		case agent.PhaseConnecting, agent.PhaseConnected, agent.PhaseRetrying:
			st.Phase = agent.PhaseStopped
			st.TunnelID = ""
			st.ConnectedAt = nil
			st.RetryAttempt = 0
			st.RetryDelayMs = 0
			st.NextRetryAt = nil
		}
	}
	return st, true
}

type guiIPCDescriptor struct {
	Addr  string `json:"addr"`
	Token string `json:"token"`
}

// acquireGUIInstance ensures at most one GUI instance runs per config-dir.
// If another GUI instance already holds the OS lock, it signals that instance
// to bring its active window to the front and returns activated=true.
// If the prior GUI crashed, the OS has already released .gui.lock and this
// instance cleanly takes ownership.
func acquireGUIInstance(catalogDir string, onActivate func()) (release func(), activated bool, err error) {
	if catalogDir == "" {
		return func() {}, false, nil
	}
	lockPath := filepath.Join(catalogDir, guiLockName)
	ipcPath := filepath.Join(catalogDir, guiIPCName)
	unlock, err := credstore.LockPath(lockPath)
	if err != nil {
		if errors.Is(err, credstore.ErrBusy) {
			if signalExistingGUI(ipcPath) {
				return nil, true, nil
			}
			// Brief retry in case the first instance just took the lock and is
			// writing .gui.ipc.
			for range 5 {
				time.Sleep(60 * time.Millisecond)
				if signalExistingGUI(ipcPath) {
					return nil, true, nil
				}
			}
			return nil, true, nil
		}
		return nil, false, err
	}

	var tokenBytes [24]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		unlock()
		return nil, false, err
	}
	token := hex.EncodeToString(tokenBytes[:])
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		unlock()
		return nil, false, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/activate", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		got := r.Header.Get(activateHeader)
		if len(got) != len(token) || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if onActivate != nil {
			go onActivate()
		}
		w.WriteHeader(http.StatusNoContent)
	})
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       2 * time.Second,
		WriteTimeout:      2 * time.Second,
	}
	go func() { _ = srv.Serve(listener) }()

	desc, err := json.Marshal(guiIPCDescriptor{
		Addr:  listener.Addr().String(),
		Token: token,
	})
	if err != nil {
		_ = srv.Close()
		_ = listener.Close()
		unlock()
		return nil, false, err
	}
	if err := atomicfile.Write(ipcPath, append(desc, '\n'), nil); err != nil {
		_ = srv.Close()
		_ = listener.Close()
		unlock()
		return nil, false, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = os.Remove(ipcPath)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
			_ = listener.Close()
			unlock()
		})
	}, false, nil
}

func signalExistingGUI(ipcPath string) bool {
	data, err := os.ReadFile(ipcPath)
	if err != nil {
		return false
	}
	var desc guiIPCDescriptor
	if json.Unmarshal(data, &desc) != nil || desc.Addr == "" || desc.Token == "" {
		return false
	}
	host, _, err := net.SplitHostPort(desc.Addr)
	if err != nil || host != "127.0.0.1" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+desc.Addr+"/activate", nil)
	if err != nil {
		return false
	}
	req.Header.Set(activateHeader, desc.Token)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}
