package nodesync

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	HeaderTimestamp = "X-Node-Timestamp"
	HeaderNonce     = "X-Node-Nonce"
	HeaderSignature = "X-Node-Signature"
	MaxSkewSeconds  = 300
	maxReplayItems  = 10000
)

var (
	replayMu    sync.Mutex
	replayCache = map[string]int64{}
)

// NewNonce returns a cryptographically random 16-byte hex string.
func NewNonce() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

// SignPayload computes HMAC-SHA256 over "<timestamp>.<nonce>.<body>".
func SignPayload(secret string, ts int64, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write([]byte(nonce))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// CheckAndMarkNonce rejects empty or already-seen nonces within the replay window.
func CheckAndMarkNonce(nonce string, now int64) bool {
	nonce = strings.TrimSpace(nonce)
	if nonce == "" {
		return false
	}
	replayMu.Lock()
	defer replayMu.Unlock()
	cutoff := now - MaxSkewSeconds*2
	for k, ts := range replayCache {
		if ts < cutoff {
			delete(replayCache, k)
		}
	}
	if _, exists := replayCache[nonce]; exists {
		return false
	}
	if len(replayCache) >= maxReplayItems {
		// Evict oldest entries if cache hits cap
		var oldestK string
		var oldestTS int64
		for k, ts := range replayCache {
			if oldestK == "" || ts < oldestTS {
				oldestK = k
				oldestTS = ts
			}
		}
		if oldestK != "" {
			delete(replayCache, oldestK)
		}
	}
	replayCache[nonce] = now
	return true
}

// VerifyRequest validates timestamp skew, required nonce, and HMAC-SHA256 signature.
// It does NOT consume the nonce so callers can check multiple candidate secrets safely;
// call CheckAndMarkNonce after VerifyRequest succeeds.
func VerifyRequest(secret, tsHeader, nonceHeader, sigHeader string, body []byte) error {
	if strings.TrimSpace(secret) == "" {
		return errors.New("empty secret")
	}
	nonce := strings.TrimSpace(nonceHeader)
	if nonce == "" {
		return errors.New("missing nonce")
	}
	tsStr := strings.TrimSpace(tsHeader)
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return errors.New("invalid timestamp")
	}
	now := time.Now().Unix()
	if now-ts > MaxSkewSeconds || ts-now > MaxSkewSeconds {
		return errors.New("timestamp out of allowed window")
	}
	expected := SignPayload(secret, ts, nonce, body)
	if !hmac.Equal([]byte(expected), []byte(strings.TrimSpace(sigHeader))) {
		return errors.New("invalid signature")
	}
	return nil
}
