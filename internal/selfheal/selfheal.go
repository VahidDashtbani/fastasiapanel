package selfheal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Config struct {
	Enabled         bool     `json:"enabled"`
	InboundTag      string   `json:"inbound_tag"`
	PortPool        []int    `json:"port_pool"`
	SNIPool         []string `json:"sni_pool"`
	CooldownMinutes int      `json:"cooldown_minutes"`
	CheckIntervalS  int      `json:"check_interval_s"`
	ErrorThreshold  int      `json:"error_threshold"`
	NotifyTelegram  bool     `json:"notify_telegram"`
}

type Manager struct {
	mu          sync.RWMutex
	cfgPath     string
	cfg         Config
	portIndex   int
	sniIndex    int
	lastHealAt  time.Time
	botToken    string
	adminChatID string
}

func NewManager(cfgPath string) *Manager {
	m := &Manager{
		cfgPath: cfgPath,
		cfg: Config{
			Enabled:         false,
			CooldownMinutes: 15,
			CheckIntervalS:  60,
			ErrorThreshold:  10,
			NotifyTelegram:  true,
		},
	}
	_ = m.Load()
	return m
}

func (m *Manager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := os.ReadFile(m.cfgPath)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &m.cfg)
}

func (m *Manager) Save(cfg Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cfg.CooldownMinutes <= 0 {
		cfg.CooldownMinutes = 15
	}
	if cfg.CheckIntervalS < 15 {
		cfg.CheckIntervalS = 60
	}
	if cfg.ErrorThreshold <= 0 {
		cfg.ErrorThreshold = 10
	}
	m.cfg = cfg
	_ = os.MkdirAll(filepath.Dir(m.cfgPath), 0700)
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.cfgPath, b, 0600)
}

func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

func (m *Manager) SetTelegram(token, chatID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.botToken = token
	m.adminChatID = chatID
}

func (m *Manager) NextTarget() (int, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.cfg.Enabled {
		return 0, "", false
	}
	if time.Since(m.lastHealAt) < time.Duration(m.cfg.CooldownMinutes)*time.Minute {
		return 0, "", false
	}
	var nextPort int
	if len(m.cfg.PortPool) > 0 {
		nextPort = m.cfg.PortPool[m.portIndex%len(m.cfg.PortPool)]
		m.portIndex++
	}
	var nextSNI string
	if len(m.cfg.SNIPool) > 0 {
		nextSNI = m.cfg.SNIPool[m.sniIndex%len(m.cfg.SNIPool)]
		m.sniIndex++
	}
	m.lastHealAt = time.Now()
	return nextPort, nextSNI, (nextPort > 0 || nextSNI != "")
}

func (m *Manager) Notify(tag, reason string, port int, sni string) {
	m.mu.RLock()
	enabled := m.cfg.NotifyTelegram
	token := m.botToken
	chatID := m.adminChatID
	m.mu.RUnlock()
	if !enabled || token == "" || chatID == "" {
		return
	}
	msg := fmt.Sprintf(
		"⚠️ *Self-Healing Triggered*\nInbound: `%s`\nReason: %s\nNew Port: `%d`\nNew SNI/Host: `%s`\nStatus: Healthy ✅",
		tag, reason, port, sni,
	)
	payload, _ := json.Marshal(map[string]string{
		"chat_id":    chatID,
		"text":       msg,
		"parse_mode": "Markdown",
	})
	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", token)
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Post(url, "application/json", bytes.NewReader(payload))
	if err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}
