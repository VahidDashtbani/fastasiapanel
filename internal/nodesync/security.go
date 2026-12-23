package nodesync

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	HeaderTimestamp = "X-Node-Timestamp"
	HeaderSignature = "X-Node-Signature"
	MaxSkewSeconds  = 300 // ±5 minutes replay protection
)

// SignPayload creates an HMAC-SHA256 hex signature over "<timestamp>.<body>".
func SignPayload(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyRequest validates X-Node-Timestamp freshness and X-Node-Signature HMAC-SHA256.
func VerifyRequest(secret, tsHeader, sigHeader string, body []byte) error {
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("missing node sync secret")
	}
	tsHeader = strings.TrimSpace(tsHeader)
	sigHeader = strings.TrimSpace(sigHeader)
	if tsHeader == "" || sigHeader == "" {
		return fmt.Errorf("missing signature headers")
	}

	ts, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid timestamp")
	}
	now := time.Now().Unix()
	if math.Abs(float64(now-ts)) > MaxSkewSeconds {
		return fmt.Errorf("timestamp expired")
	}

	expectedHex := SignPayload(secret, ts, body)
	expectedBytes, err := hex.DecodeString(expectedHex)
	if err != nil {
		return fmt.Errorf("internal signature error")
	}
	gotBytes, err := hex.DecodeString(sigHeader)
	if err != nil || !hmac.Equal(expectedBytes, gotBytes) {
		return fmt.Errorf("invalid signature")
	}
	return nil
}

const HeaderNonce = "X-Node-Nonce"

var (
	replayMu    sync.Mutex
	replayCache = map[string]int64{}
)

// CheckAndMarkNonce rejects replayed nonces within MaxSkewSeconds*2 window.
func CheckAndMarkNonce(nonce string, now int64) bool {
	if strings.TrimSpace(nonce) == "" {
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
	replayCache[nonce] = now
	return true
}
