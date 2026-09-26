package server

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// guardFixture is the bind target the matrix tests run against: a spare
// loopback port, never the shared 55492.
const (
	guardHost = "127.0.0.1"
	guardPort = "59987"
)

func guardedHandler() http.Handler {
	return withRequestGuards(guardHost, guardPort, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
}

// request builds a raw request with an explicit Host header value ("-" is
// the empty Host of an HTTP/1.0 request) so the matrix can pin exactly what
// lands in r.Host.
func request(method, host, origin, referer string) *http.Request {
	req := httptest.NewRequest(method, "/api/health", nil)
	if host == "-" {
		req.Host = ""
	} else {
		req.Host = host
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	return req
}

// TestRequestGuardMatrix walks the host x origin x method matrix: allowed
// variants reach the handler, a foreign Host (the DNS-rebinding signature)
// and a cross-origin state-changing request are 403'd before routing.
func TestRequestGuardMatrix(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		host    string
		origin  string
		referer string
		want    int
	}{
		// Host axis (all methods; shown on GET and POST).
		{"bound host GET passes", http.MethodGet, "127.0.0.1:59987", "", "", http.StatusOK},
		{"localhost alias GET passes", http.MethodGet, "localhost:59987", "", "", http.StatusOK},
		{"host case-insensitive passes", http.MethodGet, "LOCALHOST:59987", "", "", http.StatusOK},
		{"evil host GET is rejected", http.MethodGet, "evil.com:59987", "", "", http.StatusForbidden},
		{"wrong port GET is rejected", http.MethodGet, "127.0.0.1:59988", "", "", http.StatusForbidden},
		{"portless host GET is rejected", http.MethodGet, "127.0.0.1", "", "", http.StatusForbidden},
		{"missing host GET is rejected", http.MethodGet, "-", "", "", http.StatusForbidden},
		{"ipv6 literal on ipv4 bind is rejected", http.MethodGet, "[::1]:59987", "", "", http.StatusForbidden},
		{"evil host POST is rejected", http.MethodPost, "evil.com:59987", "", "", http.StatusForbidden},

		// Origin axis on state-changing methods.
		{"headerless POST passes", http.MethodPost, "127.0.0.1:59987", "", "", http.StatusOK},
		{"same-origin POST passes", http.MethodPost, "127.0.0.1:59987", "http://127.0.0.1:59987", "", http.StatusOK},
		{"localhost origin POST passes", http.MethodPost, "localhost:59987", "http://localhost:59987", "", http.StatusOK},
		{"cross-origin POST is rejected", http.MethodPost, "127.0.0.1:59987", "http://evil.com", "", http.StatusForbidden},
		{"cross-origin with matching host is rejected", http.MethodPost, "127.0.0.1:59987", "http://127.0.0.1:59988", "", http.StatusForbidden},
		{"https origin is rejected", http.MethodPost, "127.0.0.1:59987", "https://127.0.0.1:59987", "", http.StatusForbidden},
		{"null origin is rejected", http.MethodPost, "127.0.0.1:59987", "null", "", http.StatusForbidden},
		{"same-origin referer POST passes", http.MethodPost, "127.0.0.1:59987", "", "http://127.0.0.1:59987/some/page", http.StatusOK},
		{"evil referer POST is rejected", http.MethodPost, "127.0.0.1:59987", "", "http://evil.com/page", http.StatusForbidden},
		{"evil referer beside same-origin origin is rejected", http.MethodPost, "127.0.0.1:59987", "http://127.0.0.1:59987", "http://evil.com/page", http.StatusForbidden},

		// Origin axis on the other state-changing methods.
		{"cross-origin PUT is rejected", http.MethodPut, "127.0.0.1:59987", "http://evil.com", "", http.StatusForbidden},
		{"cross-origin PATCH is rejected", http.MethodPatch, "127.0.0.1:59987", "http://evil.com", "", http.StatusForbidden},
		{"cross-origin DELETE is rejected", http.MethodDelete, "127.0.0.1:59987", "http://evil.com", "", http.StatusForbidden},
		{"headerless DELETE passes", http.MethodDelete, "127.0.0.1:59987", "", "", http.StatusOK},

		// Read-only methods owe no origin proof.
		{"cross-origin GET passes", http.MethodGet, "127.0.0.1:59987", "http://evil.com", "", http.StatusOK},
		{"cross-origin HEAD passes", http.MethodHead, "127.0.0.1:59987", "http://evil.com", "", http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			guardedHandler().ServeHTTP(rec, request(tc.method, tc.host, tc.origin, tc.referer))
			if rec.Code != tc.want {
				t.Fatalf("%s host=%q origin=%q referer=%q: got %d, want %d (body %s)",
					tc.method, tc.host, tc.origin, tc.referer, rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

// TestRequestGuardIPv6Bind pins the IPv6 spellings: the bound form is
// bracketed in a Host header, the localhost alias keeps working, and a
// foreign host (even loopback 127.0.0.1 on the same port) is rejected.
func TestRequestGuardIPv6Bind(t *testing.T) {
	handler := withRequestGuards("::1", guardPort, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	cases := []struct {
		name   string
		method string
		host   string
		origin string
		want   int
	}{
		{"bracketed ipv6 host passes", http.MethodGet, "[::1]:59987", "", http.StatusOK},
		{"localhost alias passes", http.MethodGet, "localhost:59987", "", http.StatusOK},
		{"ipv4 loopback is rejected on ipv6 bind", http.MethodGet, "127.0.0.1:59987", "", http.StatusForbidden},
		{"bracketed ipv6 origin POST passes", http.MethodPost, "[::1]:59987", "http://[::1]:59987", http.StatusOK},
		{"cross-origin POST is rejected", http.MethodPost, "[::1]:59987", "http://evil.com", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, request(tc.method, tc.host, tc.origin, ""))
			if rec.Code != tc.want {
				t.Fatalf("%s host=%q origin=%q: got %d, want %d", tc.method, tc.host, tc.origin, rec.Code, tc.want)
			}
		})
	}
}

// TestRequestGuardDefaultPortStripping pins the port-80 decision: when the
// server is bound to the http default port, browsers strip it from Host and
// Origin, so the portless spellings are accepted there — and only there.
func TestRequestGuardDefaultPortStripping(t *testing.T) {
	handler := withRequestGuards("127.0.0.1", "80", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, request(http.MethodGet, "127.0.0.1", "", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("portless Host on :80 got %d, want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, request(http.MethodPost, "127.0.0.1:80", "http://127.0.0.1", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("portless Origin on :80 got %d, want 200", rec.Code)
	}
}

// TestServePinsHostHeader exercises the real serving path: a Server served
// through Serve must 403 a foreign Host while the bound-address and
// localhost spellings still pass — proving guardedHandler is wired into
// Serve, not only the unit-level middleware.
func TestServePinsHostHeader(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("spare listen: %v", err)
	}
	addr := listener.Addr().String()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = app.Serve(listener)
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("Serve did not return after listener close")
		}
	})

	cases := []struct {
		name   string
		method string
		path   string
		body   string
		host   string
		origin string
		want   int
	}{
		{"bound addr passes", http.MethodGet, "/api/health", "", addr, "", http.StatusOK},
		{"localhost alias passes", http.MethodGet, "/api/health", "", "localhost:" + fmt.Sprint(listener.Addr().(*net.TCPAddr).Port), "", http.StatusOK},
		{"evil host is rejected", http.MethodGet, "/api/health", "", "evil.com", "", http.StatusForbidden},
		{"headerless POST passes", http.MethodPost, "/api/projects", fmt.Sprintf(`{"repoPath":%q}`, repo), addr, "", http.StatusOK},
		{"cross-origin POST is rejected", http.MethodPost, "/api/projects", fmt.Sprintf(`{"repoPath":%q}`, repo), addr, "http://evil.com", http.StatusForbidden},
	}
	client := &http.Client{Timeout: 5 * time.Second}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			req, err := http.NewRequest(tc.method, "http://"+addr+tc.path, body)
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.method, tc.path, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("%s %s Host %q origin %q: got %d, want %d", tc.method, tc.path, tc.host, tc.origin, resp.StatusCode, tc.want)
			}
		})
	}
}
