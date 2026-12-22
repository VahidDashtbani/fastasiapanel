package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"
)

const CSRFCookieName = "fap_csrf"
const CSRFHeaderName = "X-CSRF-Token"

// GenerateCSRFToken returns a cryptographically random 32-byte hex token.
func GenerateCSRFToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// SetCSRFCookie sets a JS-readable CSRF cookie (HttpOnly: false so app.js can mirror it to X-CSRF-Token).
func SetCSRFCookie(w http.ResponseWriter, path string, secure bool, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    token,
		Path:     path,
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

// VerifyCSRF checks that X-CSRF-Token matches the fap_csrf cookie using constant-time comparison.
// It skips verification for safe methods (GET, HEAD, OPTIONS) and requests authenticated via API Key/Bearer.
func VerifyCSRF(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if strings.TrimSpace(r.Header.Get("X-API-Key")) != "" ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Authorization"))), "bearer ") {
		return true
	}
	c, err := r.Cookie(CSRFCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	hdr := strings.TrimSpace(r.Header.Get(CSRFHeaderName))
	if hdr == "" || len(hdr) != len(c.Value) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(hdr)) == 1
}

// LoginLimiter protects /api/login against brute-force attacks per IP.
type LoginLimiter struct {
	mu      sync.Mutex
	entries map[string]*limitEntry
	maxFail int
	window  time.Duration
	block   time.Duration
}

type limitEntry struct {
	fails       int
	windowStart time.Time
	blockedTill time.Time
}

func NewLoginLimiter(maxFail int, window, block time.Duration) *LoginLimiter {
	return &LoginLimiter{
		entries: make(map[string]*limitEntry),
		maxFail: maxFail,
		window:  window,
		block:   block,
	}
}

func (l *LoginLimiter) Allow(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	e, ok := l.entries[ip]
	if !ok {
		return true, 0
	}
	if now.Before(e.blockedTill) {
		return false, time.Until(e.blockedTill)
	}
	if now.Sub(e.windowStart) > l.window {
		delete(l.entries, ip)
		return true, 0
	}
	return true, 0
}

func (l *LoginLimiter) RecordFail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	e, ok := l.entries[ip]
	if !ok || now.Sub(e.windowStart) > l.window {
		e = &limitEntry{windowStart: now}
		l.entries[ip] = e
	}
	e.fails++
	if e.fails >= l.maxFail {
		e.blockedTill = now.Add(l.block)
	}
}

func (l *LoginLimiter) Reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, ip)
}
