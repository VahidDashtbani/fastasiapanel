package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsBlockedNodeAddr(t *testing.T) {
	blocked := []string{
		"",
		"ftp://example.com",
		"http://localhost:8080",
		"http://127.0.0.1:8080",
		"http://[::1]:8080",
		"http://10.0.0.1:8080",
		"http://172.16.0.1:8080",
		"http://192.168.1.1:8080",
		"http://169.254.169.254/latest/meta-data",
		"http://0.0.0.0:8080",
		"javascript:alert(1)",
	}
	for _, addr := range blocked {
		if !isBlockedNodeAddr(addr) {
			t.Errorf("expected %q to be blocked", addr)
		}
	}

	allowed := []string{
		"https://node.example.com",
		"http://8.8.8.8:8080",
		"https://1.1.1.1",
	}
	for _, addr := range allowed {
		if isBlockedNodeAddr(addr) {
			t.Errorf("expected %q to be allowed", addr)
		}
	}
}

func TestSecureMiddlewareCSPNonce(t *testing.T) {
	var app App
	var gotCtxNonce string

	h := app.secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCtxNonce = cspNonceFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/sub/test-token", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	csp := rec.Header().Get("Content-Security-Policy")
	if gotCtxNonce == "" {
		t.Fatal("expected non-empty CSP nonce in request context")
	}
	if strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("unexpected unsafe-inline in script-src: %s", csp)
	}
	want := "'nonce-" + gotCtxNonce + "'"
	if !strings.Contains(csp, want) {
		t.Fatalf("expected CSP header to contain %s, got %s", want, csp)
	}
}

func TestSubPageIncludesCSPNonce(t *testing.T) {
	var app App
	h := app.secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		renderSubStatusPage(w, r, subStatusPageData{
			RawPayload: "{}",
		})
	}))

	req := httptest.NewRequest(http.MethodGet, "/sub/sample", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	csp := rec.Header().Get("Content-Security-Policy")
	body := rec.Body.String()
	const prefix = "'nonce-"
	idx := strings.Index(csp, prefix)
	if idx == -1 {
		t.Fatalf("missing nonce in CSP: %s", csp)
	}
	rest := csp[idx+len(prefix):]
	end := strings.IndexByte(rest, '\'')
	if end <= 0 {
		t.Fatalf("malformed nonce in CSP: %s", csp)
	}
	nonce := rest[:end]

	wantAttr := `<script nonce="` + nonce + `">`
	if !strings.Contains(body, wantAttr) {
		t.Fatalf("expected rendered sub page to contain %s", wantAttr)
	}
}
