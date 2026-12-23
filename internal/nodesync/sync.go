package nodesync

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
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
	Address  string `json:"address"` // e.g. https://node2.example.com:2053
	APIKey   string `json:"api_key"`
	Enabled  bool   `json:"enabled"`
	Online   bool   `json:"online"`
	LastSync int64  `json:"last_sync"`
	LastErr  string `json:"last_err,omitempty"`
}

type Event struct {
	ID      string `json:"id,omitempty"`
	Action  string `json:"action"` // upsert_client, delete_client, ban_client, reset_traffic, sync_inbound
	Payload any    `json:"payload"`
	TS      int64  `json:"ts"`
}

type Manager struct {
	mu      sync.RWMutex
	cfgPath string
	nodes   []Node
	queue   chan Event
	client  *http.Client
}

func NewManager(cfgPath string) *Manager {
	m := &Manager{
		cfgPath: cfgPath,
		queue:   make(chan Event, 256),
		client:  &http.Client{Timeout: 8 * time.Second},
	}
	_ = m.Load()
	go m.worker()
	return m
}

func (m *Manager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := os.ReadFile(m.cfgPath)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &m.nodes)
}

func (m *Manager) Save(nodes []Node) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodes = nodes
	_ = os.MkdirAll(filepath.Dir(m.cfgPath), 0700)
	b, err := json.MarshalIndent(nodes, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.cfgPath, b, 0600)
}

func (m *Manager) List() []Node {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Node, len(m.nodes))
	copy(out, m.nodes)
	return out
}

// Broadcast queues an event to be pushed asynchronously to all enabled nodes.
func (m *Manager) Broadcast(action string, payload any) {
	evID, err := NewNonce()
	if err != nil {
		return
	}
	ev := Event{
		ID:      evID,
		Action:  action,
		Payload: payload,
		TS:      time.Now().Unix(),
	}
	select {
	case m.queue <- ev:
	default:
		// Queue full; drop to avoid blocking the main panel handler.
	}
}

func (m *Manager) worker() {
	for ev := range m.queue {
		nodes := m.List()
		if len(nodes) == 0 {
			continue
		}
		var wg sync.WaitGroup
		for i := range nodes {
			n := nodes[i]
			if !n.Enabled || strings.TrimSpace(n.Address) == "" {
				continue
			}
			wg.Add(1)
			go func(idx int, node Node) {
				defer wg.Done()
				err := m.pushToNode(node, ev)
				m.updateNodeStatus(idx, err)
			}(i, n)
		}
		wg.Wait()
	}
}

func (m *Manager) pushToNode(node Node, ev Event) error {
	addr := strings.TrimRight(node.Address, "/")
	url := addr + "/api/nodes/sync/receive"
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if node.APIKey != "" {
		ts := time.Now().Unix()
		nonce, err := NewNonce()
		if err != nil {
			return err
		}
		sig := SignPayload(node.APIKey, ts, nonce, body)
		req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
		req.Header.Set(HeaderNonce, nonce)
		req.Header.Set(HeaderSignature, sig)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func (m *Manager) updateNodeStatus(idx int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if idx < 0 || idx >= len(m.nodes) {
		return
	}
	m.nodes[idx].LastSync = time.Now().Unix()
	if err != nil {
		m.nodes[idx].Online = false
		m.nodes[idx].LastErr = err.Error()
	} else {
		m.nodes[idx].Online = true
		m.nodes[idx].LastErr = ""
	}
}

// SyncNodes replaces the in-memory node list from the single source of truth (store.State.Nodes).
func (m *Manager) SyncNodes(nodes []Node) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodes = append([]Node(nil), nodes...)
}
