package tunnel

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type staticResolver map[string][]string

func (s staticResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	var out []net.IPAddr
	for _, ip := range s[host] {
		out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
	}
	return out, nil
}

func TestFileStoreClientRefusesAddressesOutsidePublicSpace(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	x := NewHTTPExecutor()
	x.Resolver = staticResolver{
		"private.test": {"10.1.2.3"},
		"meta.test":    {"169.254.169.254"},
		"cgnat.test":   {"100.64.1.1"},
		"rebind.test":  {"203.0.113.9", "192.168.0.10"},
		"local.test":   {"127.0.0.1"},
	}
	for _, host := range []string{"private.test", "meta.test", "cgnat.test", "rebind.test", "local.test", "127.0.0.1", "[::1]", "10.0.0.1"} {
		c := x.fileStoreClient(false, 2*time.Second)
		_, err := c.Get("http://" + net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port)) + "/")
		if err == nil || !strings.Contains(err.Error(), "address_not_allowed") {
			t.Errorf("%s: err = %v", host, err)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("the store was reached %d times", hits.Load())
	}
}

func TestFileStoreClientDialsTheCheckedAddressAndNeverFollowsRedirects(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, target.URL, http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	x := NewHTTPExecutor()
	x.Resolver = staticResolver{"files.test": {"127.0.0.1"}}
	c := x.fileStoreClient(true, 2*time.Second)
	port := strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
	resp, err := c.Get("http://files.test:" + port + "/ok")
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("a name that resolves to an allowed address: %v", err)
	}
	resp.Body.Close()
	resp, err = c.Get("http://files.test:" + port + "/hop")
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("redirect: %v", err)
	}
	resp.Body.Close()
	if hits.Load() != 0 {
		t.Error("a redirect was followed")
	}
}

func TestAgentDoesNotFetchOrSpillToAddressesTheTargetsWouldRefuse(t *testing.T) {
	var hits atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); _, _ = w.Write([]byte("x")) }))
	defer store.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(strings.Repeat("y", 9000))) }))
	defer up.Close()
	r := newRig(t, erpTarget(up.URL, ""), func(o *AgentOptions) { o.AllowLoopbackFileStore = false })

	ref := FileRef{Param: "body", URL: store.URL + "/f", SHA256: strings.Repeat("0", 64), Size: 1}
	req := r.seal(RequestHeader{Target: "erp", Method: "POST", Path: "/i", FileRefs: []FileRef{ref}})
	if res := r.conn.run(req, exchangeOpts{}); res.Err == nil || res.Err.Code != "file_fetch_failed" {
		t.Errorf("file ref to loopback: %+v", res.Err)
	}
	req = r.seal(RequestHeader{Target: "erp", Path: "/big", Spill: &Spill{UploadURL: store.URL + "/up", FileID: "f", MaxBytes: 1 << 20}})
	if res := r.open(req, r.conn.run(req, exchangeOpts{})); res.Header.Spilled != nil {
		t.Error("spilled to loopback")
	}
	if hits.Load() != 0 {
		t.Errorf("the store was reached %d times", hits.Load())
	}
}

func TestFileRefLargerThanTheCapIsRefusedBeforeFetching(t *testing.T) {
	var hits atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer store.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer up.Close()
	r := newRig(t, erpTarget(up.URL, ""), nil)
	ref := FileRef{Param: "body", URL: store.URL + "/f", SHA256: strings.Repeat("0", 64), Size: maxFileRefBytes + 1}
	req := r.seal(RequestHeader{Target: "erp", Method: "POST", Path: "/i", FileRefs: []FileRef{ref}})
	if res := r.conn.run(req, exchangeOpts{}); res.Err == nil || res.Err.Code != "file_fetch_failed" || hits.Load() != 0 {
		t.Errorf("%+v, %d hits", res.Err, hits.Load())
	}
}

func TestBrokerConnectURLRefusesPlainTransportToARemoteBroker(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://broker.example.com", true},
		{"wss://broker.example.com", true},
		{"http://127.0.0.1:8787", true},
		{"ws://localhost:8787", true},
		{"http://broker.example.com", false},
		{"ws://10.0.0.5", false},
		{"ftp://broker.example.com", false},
	} {
		a := &Agent{}
		cfg := &Config{}
		cfg.Broker.URL = tc.url
		a.cfgPtr.Store(cfg)
		_, err := brokerConnectURL(a)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", tc.url, err, tc.ok)
		}
	}
}
