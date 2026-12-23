package nodesync

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func resetReplayCacheForTest() {
	replayMu.Lock()
	defer replayMu.Unlock()
	replayCache = map[string]int64{}
}

func TestVerifyRequestRequiresNonceAndValidSig(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"id":"ev-1","action":"reset_traffic"}`)
	ts := time.Now().Unix()
	nonce, err := NewNonce()
	if err != nil {
		t.Fatalf("NewNonce failed: %v", err)
	}
	sig := SignPayload(secret, ts, nonce, body)

	if err := VerifyRequest(secret, strconv.FormatInt(ts, 10), nonce, sig, body); err != nil {
		t.Fatalf("expected valid signature, got: %v", err)
	}
	if err := VerifyRequest(secret, strconv.FormatInt(ts, 10), "", sig, body); err == nil {
		t.Fatalf("expected error for missing nonce")
	}
	if err := VerifyRequest(secret, strconv.FormatInt(ts, 10), nonce+"x", sig, body); err == nil {
		t.Fatalf("expected error for tampered nonce")
	}
}

func TestReplayCacheRejectsDuplicateNonce(t *testing.T) {
	resetReplayCacheForTest()
	t.Cleanup(resetReplayCacheForTest)
	now := time.Now().Unix()

	if !CheckAndMarkNonce("nonce-dup-1", now) {
		t.Fatalf("expected first nonce to be accepted")
	}
	if CheckAndMarkNonce("nonce-dup-1", now) {
		t.Fatalf("expected duplicate nonce to be rejected")
	}
}

func TestReplayCacheFailsClosedAtCapacity(t *testing.T) {
	resetReplayCacheForTest()
	t.Cleanup(resetReplayCacheForTest)
	now := time.Now().Unix()

	for i := 0; i < maxReplayItems; i++ {
		if !CheckAndMarkNonce(fmt.Sprintf("n-%d", i), now) {
			t.Fatalf("expected nonce %d to be accepted before capacity", i)
		}
	}
	if CheckAndMarkNonce("n-overflow", now) {
		t.Fatalf("expected overflow nonce to be rejected (fail-closed)")
	}
	replayMu.Lock()
	_, exists := replayCache["n-0"]
	replayMu.Unlock()
	if !exists {
		t.Fatal("expected n-0 to remain in replay cache")
	}
}

func TestOutboxRecoveryAfterRestart(t *testing.T) {
	dir := t.TempDir()
	qp := filepath.Join(dir, "outbox.json")

	m1 := newManagerWithoutWorker(qp)
	m1.SyncNodes([]Node{{ID: "n1", Name: "node1", Address: "http://127.0.0.1:1", APIKey: "k1", Enabled: true}})
	m1.Broadcast("reset_traffic", map[string]any{"id": "c1"})
	if m1.QueueSize() != 1 {
		t.Fatalf("expected queue size 1, got %d", m1.QueueSize())
	}

	m2 := newManagerWithoutWorker(qp)
	if m2.QueueSize() != 1 {
		t.Fatalf("expected recovered queue size 1, got %d", m2.QueueSize())
	}
	m2.mu.RLock()
	item := m2.outbox[0]
	m2.mu.RUnlock()
	if item.Event.Action != "reset_traffic" {
		t.Fatalf("expected recovered action reset_traffic, got %s", item.Event.Action)
	}
	if gotID, _ := item.Event.Payload["id"].(string); gotID != "c1" {
		t.Fatalf("expected recovered payload id c1, got %v", item.Event.Payload["id"])
	}
	if len(item.Pending) != 1 || item.Pending[0] != "n1" {
		t.Fatalf("expected recovered pending [n1], got %v", item.Pending)
	}
}

func TestOutboxRollbackAtCapacity(t *testing.T) {
	dir := t.TempDir()
	qp := filepath.Join(dir, "outbox.json")

	m := newManagerWithoutWorker(qp)
	m.SyncNodes([]Node{{ID: "n1", Name: "node1", Address: "http://127.0.0.1:1", APIKey: "k1", Enabled: true}})

	m.mu.Lock()
	for i := 0; i < maxOutboxItems; i++ {
		m.outbox = append(m.outbox, outboxItem{
			Event:   Event{ID: fmt.Sprintf("ev-%d", i), Action: "reset_traffic", Time: time.Now().Unix()},
			Pending: []string{"n1"},
		})
	}
	firstID := m.outbox[0].Event.ID
	m.mu.Unlock()

	badDir := filepath.Join(dir, "bad-dir")
	if err := os.Mkdir(badDir, 0o700); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	m.mu.Lock()
	m.queuePath = badDir
	m.mu.Unlock()

	m.Broadcast("ban_client", map[string]any{"id": "overflow"})

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.outbox) != maxOutboxItems {
		t.Fatalf("expected rollback to keep %d items, got %d", maxOutboxItems, len(m.outbox))
	}
	if m.outbox[0].Event.ID != firstID {
		t.Fatalf("expected oldest item %s to remain intact after rollback, got %s", firstID, m.outbox[0].Event.ID)
	}
}

func TestOutboxProcessRollback(t *testing.T) {
	dir := t.TempDir()
	qp := filepath.Join(dir, "outbox.json")

	m := newManagerWithoutWorker(qp)
	m.mu.Lock()
	m.outbox = []outboxItem{
		{
			Event:   Event{ID: "ev-proc-1", Action: "reset_traffic", Time: time.Now().Unix()},
			Pending: []string{"missing-node"},
		},
	}
	badDir := filepath.Join(dir, "bad-proc-dir")
	if err := os.Mkdir(badDir, 0o700); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	m.queuePath = badDir
	m.mu.Unlock()

	m.processOutbox()

	if m.QueueSize() != 1 {
		t.Fatalf("expected processOutbox rollback to keep 1 item, got %d", m.QueueSize())
	}
}
