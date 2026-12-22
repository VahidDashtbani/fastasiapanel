package xray

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// HotUser describes a single client to add or remove via Xray HandlerService API.
type HotUser struct {
	InboundTag string // tag of the inbound in Xray config
	Protocol   string // vless, vmess, trojan, shadowsocks
	Email      string // unique user email/identifier in Xray
	ID         string // UUID (for vless/vmess) or Password (for trojan/shadowsocks)
	Flow       string // optional, e.g. xtls-rprx-vision (vless)
	Level      int
}

// apiAddress resolves the local Xray API listen address (e.g. 127.0.0.1:10085).
func (m *Manager) apiAddress() string {
	return fmt.Sprintf("127.0.0.1:%d", apiPort)
}

// RemoveUser removes a client from a running inbound via HandlerService without restarting Xray.
func (m *Manager) RemoveUser(apiAddr, inboundTag, email string) error {
	if strings.TrimSpace(apiAddr) == "" {
		apiAddr = m.apiAddress()
	}
	inboundTag = strings.TrimSpace(inboundTag)
	email = strings.TrimSpace(email)
	if inboundTag == "" || email == "" {
		return fmt.Errorf("inboundTag and email are required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, m.cfg.XrayBinary, "api", "rmu", "-s", apiAddr, "-tag", inboundTag, email)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("xray api rmu failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// AddUser adds a client to a running inbound via HandlerService without restarting Xray.
// It writes a minimal temporary JSON fragment compatible with `xray api adu`.
func (m *Manager) AddUser(apiAddr string, u HotUser) error {
	if strings.TrimSpace(apiAddr) == "" {
		apiAddr = m.apiAddress()
	}
	if strings.TrimSpace(u.InboundTag) == "" || strings.TrimSpace(u.Email) == "" || strings.TrimSpace(u.ID) == "" {
		return fmt.Errorf("inboundTag, email and id/password are required")
	}

	clientObj := map[string]any{
		"email": u.Email,
		"level": u.Level,
	}
	switch strings.ToLower(strings.TrimSpace(u.Protocol)) {
	case "vless":
		clientObj["id"] = u.ID
		if u.Flow != "" {
			clientObj["flow"] = u.Flow
		}
	case "vmess":
		clientObj["id"] = u.ID
		clientObj["alterId"] = 0
	case "trojan", "shadowsocks":
		clientObj["password"] = u.ID
	default:
		return fmt.Errorf("unsupported protocol for hot-add: %s", u.Protocol)
	}

	payload := map[string]any{
		"inbounds": []map[string]any{
			{
				"tag":      u.InboundTag,
				"protocol": strings.ToLower(strings.TrimSpace(u.Protocol)),
				"settings": map[string]any{
					"clients": []map[string]any{clientObj},
				},
			},
		},
	}

	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp("", "xray-adu-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	_ = tmp.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, m.cfg.XrayBinary, "api", "adu", "-s", apiAddr, tmpPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("xray api adu failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
