package nodesync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Node struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"`
	APIKey   string `json:"api_key"`
	Enabled  bool   `json:"enabled"`
	Online   bool   `json:"online"`
	LastSync int64  `json:"last_sync"`
	LastErr  string `json:"last_err,omitempty"`
}

type NodePublic struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"`
	Enabled  bool   `json:"enabled"`
	Online   bool   `json:"online"`
	LastSync int64  `json:"last_sync"`
	LastErr  string `json:"last_err,omitempty"`
}

type Event struct {
	ID      string         `json:"id,omitempty"`
	Action  string         `json:"action"`
	Payload map[string]any `json:"payload,omitempty"`
	Time    int64          `json:"time"`
}

type outboxItem struct {
	Event     Event    `json:"event"`
	Pending   []string `json:"pending"` // node IDs that haven't ACKed yet
	Attempts  int      `json:"attempts"`
	NextRetry int64    `json:"next_retry"`
}

var errDirSyncAfterRename = errors.New("outbox committed by rename, but directory sync failed")

const (
	defaultQueuePath = "data/nodesync-outbox.json"
	maxOutboxRetries = 700
	maxOutboxAgeSec  = 7 * 24 * 3600
	maxOutboxItems   = 5000
)

type Manager struct {
	mu        sync.RWMutex
	nodes     map[string]*Node
	outbox    []outboxItem
	queuePath string
	wake      chan struct{}
	client    *http.Client
	stop      chan struct{}
	syncDirFn func(*os.File) error
	once      sync.Once
}

func newManagerWithoutWorker(queuePath ...string) *Manager {
	qp := defaultQueuePath
	if len(queuePath) > 0 && strings.TrimSpace(queuePath[0]) != "" {
		qp = strings.TrimSpace(queuePath[0])
	}
	m := &Manager{
		nodes:     make(map[string]*Node),
		queuePath: qp,
		wake:      make(chan struct{}, 1),
		client: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		stop:      make(chan struct{}),
		syncDirFn: func(d *os.File) error { return d.Sync() },
	}
	m.loadOutbox()
	return m
}

func NewManager(queuePath ...string) *Manager {
	m := newManagerWithoutWorker(queuePath...)
	go m.worker()
	return m
}

func (m *Manager) Stop() {
	m.once.Do(func() {
		close(m.stop)
	})
}

func (m *Manager) SyncNodes(list []Node) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := make(map[string]*Node, len(list))
	for _, n := range list {
		if n.ID == "" {
			continue
		}
		cp := n
		if prev, ok := m.nodes[n.ID]; ok {
			cp.LastSync = prev.LastSync
			cp.LastErr = prev.LastErr
			if !cp.Online && prev.Online {
				cp.Online = prev.Online
			}
		}
		next[n.ID] = &cp
	}
	m.nodes = next
}

func (m *Manager) List() []Node {
	return m.ListNodes()
}

func (m *Manager) ListNodes() []Node {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Node, 0, len(m.nodes))
	for _, n := range m.nodes {
		out = append(out, *n)
	}
	return out
}

func (m *Manager) QueueSize() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.outbox)
}

// Broadcast persists the event to the durable outbox and wakes the delivery worker.
func (m *Manager) Broadcast(action string, payload map[string]any) {
	evID, err := NewNonce()
	if err != nil {
		log.Printf("nodesync: failed to generate event ID: %v", err)
		return
	}
	ev := Event{
		ID:      evID,
		Action:  action,
		Payload: payload,
		Time:    time.Now().Unix(),
	}

	m.mu.Lock()
	pending := make([]string, 0, len(m.nodes))
	for id, n := range m.nodes {
		if n.Enabled && strings.TrimSpace(n.Address) != "" && strings.TrimSpace(n.APIKey) != "" {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		m.mu.Unlock()
		return
	}
	prev := make([]outboxItem, len(m.outbox))
	copy(prev, m.outbox)
	if len(m.outbox) >= maxOutboxItems {
		log.Printf("nodesync: outbox at capacity (%d), dropping oldest item", maxOutboxItems)
		m.outbox = m.outbox[1:]
	}
	m.outbox = append(m.outbox, outboxItem{
		Event:     ev,
		Pending:   pending,
		Attempts:  0,
		NextRetry: 0,
	})
	if err := m.saveOutboxLocked(); err != nil {
		if errors.Is(err, errDirSyncAfterRename) {
			log.Printf("nodesync: outbox durability warning for event %s: %v", ev.ID, err)
		} else {
			log.Printf("nodesync: failed to persist outbox (rolling back event %s): %v", ev.ID, err)
			m.outbox = prev
			m.mu.Unlock()
			return
		}
	}
	m.mu.Unlock()

	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) loadOutbox() {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := os.ReadFile(m.queuePath)
	if err != nil {
		return
	}
	var items []outboxItem
	if err := json.Unmarshal(data, &items); err != nil {
		log.Printf("nodesync: corrupt outbox file ignored: %v", err)
		return
	}
	m.outbox = items
}

func (m *Manager) saveOutboxLocked() error {
	dir := filepath.Dir(m.queuePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(m.outbox)
	if err != nil {
		return err
	}
	tmp := m.queuePath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if n, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	} else if n != len(data) {
		_ = f.Close()
		_ = os.Remove(tmp)
		return io.ErrShortWrite
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, m.queuePath); err != nil {
		_ = d.Close()
		_ = os.Remove(tmp)
		return err
	}
	syncDir := m.syncDirFn
	if syncDir == nil {
		syncDir = func(f *os.File) error { return f.Sync() }
	}
	if err := syncDir(d); err != nil {
		_ = d.Close()
		return fmt.Errorf("%w: %v", errDirSyncAfterRename, err)
	}
	if err := d.Close(); err != nil {
		return fmt.Errorf("%w: %v", errDirSyncAfterRename, err)
	}
	return nil
}

func backoffSeconds(attempt int) int64 {
	delays := []int64{5, 15, 45, 120, 300, 900}
	if attempt <= 0 {
		return delays[0]
	}
	idx := attempt - 1
	if idx >= len(delays) {
		idx = len(delays) - 1
	}
	return delays[idx]
}

func (m *Manager) worker() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-m.wake:
			m.processOutbox()
		case <-ticker.C:
			m.processOutbox()
		}
	}
}

func (m *Manager) processOutbox() {
	now := time.Now().Unix()
	m.mu.Lock()
	if len(m.outbox) == 0 {
		m.mu.Unlock()
		return
	}
	snapshot := make([]outboxItem, len(m.outbox))
	copy(snapshot, m.outbox)
	nodesSnap := make(map[string]Node, len(m.nodes))
	for k, v := range m.nodes {
		nodesSnap[k] = *v
	}
	m.mu.Unlock()

	changed := false
	nextOutbox := make([]outboxItem, 0, len(snapshot))

	for _, item := range snapshot {
		if item.Event.Time > 0 && now-item.Event.Time > maxOutboxAgeSec {
			log.Printf("nodesync: expired event %s (%s) dropped after age limit", item.Event.ID, item.Event.Action)
			changed = true
			continue
		}
		if item.NextRetry > now {
			nextOutbox = append(nextOutbox, item)
			continue
		}

		body, err := json.Marshal(item.Event)
		if err != nil {
			changed = true
			continue
		}

		stillPending := make([]string, 0, len(item.Pending))
		for _, nodeID := range item.Pending {
			n, ok := nodesSnap[nodeID]
			if !ok || !n.Enabled {
				changed = true
				continue
			}
			err := m.pushToNode(n, body)
			m.mu.Lock()
			if cur, exists := m.nodes[nodeID]; exists {
				if err == nil {
					cur.Online = true
					cur.LastSync = now
					cur.LastErr = ""
				} else {
					cur.Online = false
					cur.LastErr = err.Error()
				}
			}
			m.mu.Unlock()

			if err != nil {
				stillPending = append(stillPending, nodeID)
			} else {
				changed = true
			}
		}

		if len(stillPending) > 0 {
			item.Pending = stillPending
			item.Attempts++
			changed = true
			if item.Attempts >= maxOutboxRetries {
				log.Printf("nodesync: event %s (%s) dropped after %d failed attempts", item.Event.ID, item.Event.Action, item.Attempts)
				continue
			}
			item.NextRetry = now + backoffSeconds(item.Attempts)
			nextOutbox = append(nextOutbox, item)
		} else {
			changed = true
		}
	}

	if changed {
		m.mu.Lock()
		// Preserve any new items appended while we were sending HTTP requests.
		seen := make(map[string]bool, len(snapshot))
		for _, it := range snapshot {
			seen[it.Event.ID] = true
		}
		for _, it := range m.outbox {
			if !seen[it.Event.ID] {
				nextOutbox = append(nextOutbox, it)
			}
		}
		prev := m.outbox
		m.outbox = nextOutbox
		if err := m.saveOutboxLocked(); err != nil {
			if errors.Is(err, errDirSyncAfterRename) {
				log.Printf("nodesync: outbox durability warning after processOutbox rename: %v", err)
			} else {
				log.Printf("nodesync: failed to save outbox (rolling back): %v", err)
				m.outbox = prev
			}
		}
		m.mu.Unlock()
	}
}

func ValidateNodeURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, errors.New("node address must be a valid https:// URL")
	}
	if u.User != nil {
		return nil, errors.New("node address must not contain credentials")
	}
	ips, err := net.DefaultResolver.LookupIPAddr(context.Background(), u.Hostname())
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("failed to resolve node host %q", u.Hostname())
	}
	for _, ip := range ips {
		if ip.IP.IsLoopback() || ip.IP.IsPrivate() || ip.IP.IsLinkLocalUnicast() || ip.IP.IsLinkLocalMulticast() || ip.IP.IsUnspecified() {
			return nil, fmt.Errorf("node host %q resolves to disallowed IP %s", u.Hostname(), ip.IP.String())
		}
	}
	return u, nil
}

func (m *Manager) pushToNode(node Node, body []byte) error {
	base := strings.TrimRight(strings.TrimSpace(node.Address), "/")
	if base == "" {
		return errors.New("empty node address")
	}
	if _, err := ValidateNodeURL(base); err != nil {
		return err
	}
	endpoint := base + "/api/nodes/sync/receive"

	ts := time.Now().Unix()
	nonce, err := NewNonce()
	if err != nil {
		return err
	}
	sig := SignPayload(node.APIKey, ts, nonce, body)

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, sig)

	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// 2xx = delivered, 409 = already processed (idempotent duplicate ACK).
	if (resp.StatusCode >= 200 && resp.StatusCode < 300) || resp.StatusCode == http.StatusConflict {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
}
