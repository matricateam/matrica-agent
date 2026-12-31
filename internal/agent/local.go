package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/matricateam/matrica-agent/internal/atomicfile"
)

type syncTunnelKey struct{}

type localScope struct {
	Tenant    string `json:"tenant_id"`
	Workspace string `json:"workspace_id"`
	Node      string `json:"node_id"`
}
type desired struct {
	Revision uint64
	State    string
	Service  struct{ Name, Kind string }
}
type syncFields struct {
	Scope       localScope
	Sequence    uint64
	Resources   map[string]desired
	ResourceID  string `json:"resource_id"`
	Revision    uint64
	State, Code string
}
type confirmation struct {
	Type     string     `json:"type"`
	Scope    localScope `json:"scope"`
	Tunnel   string     `json:"tunnel_id"`
	Event    string     `json:"event_id"`
	ID       string     `json:"resource_id"`
	Revision uint64     `json:"revision"`
	Approved bool       `json:"approved"`
}
type binding struct {
	Scope      localScope
	Revision   uint64
	Name, Kind string
	Target     Resource
}
type LocalRequest struct {
	Key, ID, Name, Kind, Message string
	Target                       Resource
	Tested                       bool
	Testing                      bool
	Pending                      bool
	Active                       bool
	pending                      confirmation
}

func (r LocalRequest) Host() string {
	u, err := url.Parse(r.Target.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (r LocalRequest) Port() string {
	u, err := url.Parse(r.Target.URL)
	if err != nil {
		return ""
	}
	return u.Port()
}

// LocalServices binds a profile-local destination to a single live control stream.
// Saved approval allows a fresh confirmation request, never direct activation.
type LocalServices struct {
	mu         sync.Mutex
	node, path string
	base       []Resource
	rt         *Runtime
	out        chan confirmation
	last       readinessInbound
	items      map[string]*LocalRequest
	saved      map[string]binding
}

func (l *LocalServices) Configure(node, path string, base []Resource) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.node, l.path, l.base = node, path, base
	l.saved = nil
	if b, e := os.ReadFile(path); e == nil {
		if json.Unmarshal(b, &l.saved) != nil {
			l.saved = nil
		}
	}
	if l.saved == nil {
		l.saved = map[string]binding{}
	}
}
func (l *LocalServices) begin(rt *Runtime) chan confirmation {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rt = rt
	l.out = make(chan confirmation, 256)
	l.reset()
	return l.out
}
func (l *LocalServices) reset() {
	l.items = map[string]*LocalRequest{}
	l.last = readinessInbound{}
	_ = l.rt.UpdateResources(l.base)
}
func (l *LocalServices) end(ch <-chan confirmation) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.out == ch {
		l.reset()
		l.out = nil
	}
}
func (l *LocalServices) allowed(id string, h http.Header, t *routeTable, rt *Runtime) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if t != rt.routes.Load() {
		return false
	}
	v := h.Values("X-Matrica-Resource-Revision")
	d, ok := l.last.Resources[id]
	if !ok {
		return len(v) == 0
	}
	r := l.items[id]
	return r != nil && r.Active && len(v) == 1 && v[0] == strconv.FormatUint(d.Revision, 10)
}
func (l *LocalServices) publish() bool {
	var routes []Resource
	for _, b := range l.base {
		if _, exists := l.last.Resources[b.ID]; !exists {
			routes = append(routes, b)
		}
	}
	for _, r := range l.items {
		if r.Active {
			target := r.Target
			target.private = true
			routes = append(routes, target)
		}
	}
	return l.rt.UpdateResources(routes) == nil
}
func (l *LocalServices) save(next map[string]binding) bool {
	b, e := json.Marshal(next)
	if e != nil || atomicfile.Write(l.path, b, nil) != nil {
		return false
	}
	l.saved = next
	return true
}
func (l *LocalServices) send(r *LocalRequest, approve bool) bool {
	d := confirmation{"resource.confirm", l.last.Scope, l.last.TunnelID, newEventID(), r.ID, l.last.Resources[r.ID].Revision, approve}
	select {
	case l.out <- d:
		r.pending = d
		r.Message = "در انتظار پاسخ پنل"
		return true
	default:
		return false
	}
}
func (l *LocalServices) receive(ch <-chan confirmation, m readinessInbound) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ch != l.out {
		return false
	}
	if m.Type != "resource.snapshot" {
		if m.EventID == "" || m.TunnelID == "" {
			return true
		}
		for _, r := range l.items {
			d := r.pending
			if d.Event == "" || m.EventID != d.Event || m.TunnelID != d.Tunnel {
				continue
			}
			if m.Code != "" {
				r.pending = confirmation{}
				r.Message = "پاسخ ناموفق، دوباره تلاش کنید"
				return true
			}
			if m.Scope != d.Scope || m.ResourceID != d.ID || m.Revision != d.Revision || (m.Outcome != "accepted" && m.Outcome != "duplicate") {
				continue
			}
			if d.Approved && m.State == "active" {
				r.Active = true
				r.Message = "تأیید شد"
				r.pending = confirmation{}
				return l.publish()
			}
			if !d.Approved && m.State == "rejected" {
				delete(l.items, d.ID)
			}
		}
		return true
	}
	prev := l.last
	if m.Scope.Node != l.node || m.Scope.Tenant == "" || m.Scope.Workspace == "" || m.TunnelID == "" || m.Sequence > 1<<53-1 || m.Sequence == 0 || m.Resources == nil {
		return false
	}
	if prev.Sequence != 0 {
		if m.Scope != prev.Scope || m.TunnelID != prev.TunnelID {
			return false
		}
		if m.Sequence < prev.Sequence {
			return true
		}
		if m.Sequence == prev.Sequence {
			return maps.Equal(m.Resources, prev.Resources)
		}
	}
	l.last = m
	next := maps.Clone(l.saved)
	for id, r := range l.items {
		d := m.Resources[id]
		old := prev.Resources[id]
		if d.Revision != old.Revision || d.Service != old.Service || !eligible(d) {
			delete(l.items, r.ID)
		}
	}
	for id, b := range next {
		d := m.Resources[id]
		if !eligible(d) || b.Scope != m.Scope || b.Revision != d.Revision || b.Kind != d.Service.Kind || b.Name != d.Service.Name || b.Target.ID != id {
			delete(next, id)
		}
	}
	if len(next) != len(l.saved) && !l.save(next) {
		return false
	}
	for id, d := range m.Resources {
		if !v1IDPattern.MatchString(id) || d.Revision > 1<<53-1 || d.Revision == 0 || d.Revision < prev.Resources[id].Revision || d.Service.Name == "" || (d.Service.Kind != "http" && d.Service.Kind != "https") {
			return false
		}
		if !eligible(d) || l.items[id] != nil {
			continue
		}
		r := &LocalRequest{Key: newEventID(), ID: id, Name: d.Service.Name, Kind: d.Service.Kind}
		l.items[id] = r
		if b, ok := l.saved[id]; ok {
			r.Target = b.Target
			r.Tested = true
			if !l.send(r, true) {
				return false
			}
		}
	}
	return l.publish()
}
func eligible(d desired) bool { return d.State == "pending_local" || d.State == "active" }

// Snapshot returns all current services from the same point in the tunnel lifecycle.
func (l *LocalServices) Snapshot() []LocalRequest {
	return l.snapshot(true, true)
}

func (l *LocalServices) Requests() []LocalRequest {
	return l.snapshot(true, false)
}

func (l *LocalServices) Active() []LocalRequest {
	return l.snapshot(false, true)
}

func (l *LocalServices) names() map[string]string {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.items) == 0 {
		return nil
	}
	out := make(map[string]string, len(l.items))
	for id, r := range l.items {
		if r != nil && r.Name != "" {
			out[id] = r.Name
		}
	}
	return out
}

func (l *LocalServices) snapshot(includeRequests, includeActive bool) []LocalRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	var result []LocalRequest
	for _, r := range l.items {
		if (r.Active && includeActive) || (!r.Active && includeRequests) {
			copy := *r
			copy.Pending = r.pending.Event != ""
			result = append(result, copy)
		}
	}
	slices.SortFunc(result, func(a, b LocalRequest) int { return strings.Compare(a.ID, b.ID) })
	return result
}
func (l *LocalServices) Decide(key string, approve bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, r := range l.items {
		if key != r.Key || r.Active || r.pending.Event != "" || approve && !r.Tested {
			continue
		}
		next := maps.Clone(l.saved)
		delete(next, id)
		if approve {
			next[id] = binding{l.last.Scope, l.last.Resources[id].Revision, r.Name, r.Kind, r.Target}
		}
		if len(l.out) == cap(l.out) || !l.save(next) || !l.send(r, approve) {
			return errors.New("ثبت تصمیم ممکن نشد")
		}
		return nil
	}
	return errors.New("درخواست تغییر کرده یا آزمون موفق نیست")
}
func normalizeLocalTarget(address, path string) (string, string) {
	address = strings.TrimSpace(address)
	path = strings.TrimSpace(path)
	if u, err := url.Parse(address); err == nil && u.Path == "/" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" {
		address = strings.TrimSuffix(address, "/")
	}
	return address, path
}
func (l *LocalServices) Test(ctx context.Context, key, address, path string) error {
	address, path = normalizeLocalTarget(address, path)
	l.mu.Lock()
	var item *LocalRequest
	for _, r := range l.items {
		if r.Key == key && !r.Active && r.pending.Event == "" {
			item = r
			break
		}
	}
	if item == nil {
		l.mu.Unlock()
		return errors.New("درخواست معتبر نیست")
	}
	item.Tested = false
	item.Testing = true
	item.Key = newEventID()
	ticket := item.Key
	item.Target = Resource{ID: item.ID, URL: address, HealthPath: path}
	item.Message = "در حال آزمون"
	l.mu.Unlock()
	e := testTarget(ctx, item.Kind, address, path)
	l.mu.Lock()
	defer l.mu.Unlock()
	if item.Key != ticket || l.items[item.ID] != item {
		return errors.New("درخواست تغییر کرد")
	}
	item.Testing = false
	item.Tested = e == nil
	item.Message = "آزمون موفق بود"
	if e != nil {
		item.Message = e.Error()
	}
	return e
}
func testTarget(ctx context.Context, kind, address, path string) error {
	u, e := url.Parse(address)
	if e != nil || u.Scheme != kind || u.Hostname() == "" || u.User != nil || u.Port() == "" || address != kind+"://"+u.Host {
		return errors.New("نشانی شامل پروتکل، میزبان و پورت را وارد کنید")
	}
	if _, e = parseValidPort(u); e != nil {
		return errors.New("پورت نامعتبر است")
	}
	// Test the root once without opting the resource into periodic probes.
	if path == "" {
		path = "/"
	}
	target, e := resolveHealthProbeURL(u, path)
	if e != nil {
		return errors.New("مسیر سلامت معتبر نیست")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "GET", target, nil)
	if e != nil {
		return errors.New("نشانی نامعتبر است")
	}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: refuseRedirect}
	res, e := client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return errors.New("مهلت اتصال تمام شد")
		}
		return errors.New("اتصال برقرار نشد، میزبان، پورت و گواهی را بررسی کنید")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("پاسخ سلامت HTTP %d", res.StatusCode)
	}
	return nil
}
