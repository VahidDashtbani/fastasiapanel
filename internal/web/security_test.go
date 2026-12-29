package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"fastasiapanel/internal/store"
)

func TestRedactInboundViewsRemovesAllSecrets(t *testing.T) {
	views := []inboundView{
		{
			Clients: []clientView{
				{
					ID:     "c1",
					Email:  "user@example.com",
					UUID:   "secret-uuid-1234",
					SubID:  "secret-subid-5678",
					Link:   "vless://secret-uuid-1234@example.com",
					SubURL: "https://example.com/sub/secret-subid-5678",
				},
			},
		},
	}
	views[0].Options.Reality.PrivateKey = "reality-priv-key"
	views[0].Options.WGPrivateKey = "wg-priv-key"
	views[0].Options.SSPassword = "ss-pass-value"
	views[0].Options.HysteriaAuth = "hysteria-auth-value"
	views[0].Options.MTProtoSecret = "mtproto-secret-value"

	got := redactInboundViews(views)
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	out := string(raw)

	forbidden := []string{
		"secret-uuid-1234",
		"secret-subid-5678",
		"reality-priv-key",
		"wg-priv-key",
		"ss-pass-value",
		"hysteria-auth-value",
		"mtproto-secret-value",
	}
	for _, s := range forbidden {
		if strings.Contains(out, s) {
			t.Errorf("redactInboundViews leaked %q", s)
		}
	}
}

func TestScrubbedSnapshotRemovesAllSecrets(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	defer st.Close()

	if err := st.Update(func(s *store.State) error {
		s.Settings = map[string]string{
			"admin_hash":     "$2a$10$secret-hash",
			"tg_bot_token":   "123456:secret-tg-token",
			"node_secret":    "secret-node-hmac",
			"public_setting": "keep-me",
		}
		s.Inbounds = []store.Inbound{
			{
				ID:  "in-1",
				Tag: "vless-reality",
				Raw: json.RawMessage(`{"private_key":"raw-reality-priv","wg_private_key":"raw-wg-priv","ss_password":"raw-ss-pass","hysteria_auth":"raw-hy-auth","mtproto_secret":"raw-mt-secret","nested":{"privateKey":"nested-priv"}}`),
			},
		}
		s.Outbounds = []store.Outbound{
			{
				Tag:      "out-1",
				Password: "outbound-pass-secret",
				Settings: json.RawMessage(`{"password":"outbound-raw-pass","secret":"outbound-raw-secret"}`),
			},
		}
		s.Clients = []store.Client{
			{
				ID:       "c-1",
				UUID:     "client-uuid-secret",
				SubID:    "client-subid-secret",
				Password: "client-pass-secret",
				HWID:     "client-hwid-secret",
				TgID:     "987654321",
			},
		}
		return nil
	}); err != nil {
		t.Fatalf("st.Update failed: %v", err)
	}

	app := &App{st: st}
	snap, ok := app.scrubbedSnapshot().(store.State)
	if !ok {
		t.Fatalf("scrubbedSnapshot returned unexpected type")
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	out := string(raw)

	forbidden := []string{
		"$2a$10$secret-hash",
		"123456:secret-tg-token",
		"secret-node-hmac",
		"raw-reality-priv",
		"raw-wg-priv",
		"raw-ss-pass",
		"raw-hy-auth",
		"raw-mt-secret",
		"nested-priv",
		"outbound-pass-secret",
		"outbound-raw-pass",
		"outbound-raw-secret",
		"client-uuid-secret",
		"client-subid-secret",
		"client-pass-secret",
		"client-hwid-secret",
		"987654321",
	}
	for _, s := range forbidden {
		if strings.Contains(out, s) {
			t.Errorf("scrubbedSnapshot leaked %q", s)
		}
	}
	if !strings.Contains(out, "keep-me") {
		t.Errorf("scrubbedSnapshot unexpectedly removed non-sensitive setting")
	}
}

func TestRestorePreservesSecretsFromExistingState(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "restore.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	defer st.Close()

	// Seed existing state with full secrets
	if err := st.Update(func(s *store.State) error {
		s.Settings = map[string]string{
			"admin_user":     "admin",
			"admin_hash":     "$2a$10$existing-hash",
			"tg_bot_token":   "existing-tg-token",
			"public_setting": "old-public",
		}
		s.Inbounds = []store.Inbound{
			{
				ID:   "in-1",
				Tag:  "vless-reality",
				Port: 443,
				Raw:  json.RawMessage(`{"tag":"vless-reality","private_key":"orig-priv","nested":{"secret":"orig-nested"}}`),
			},
		}
		s.Outbounds = []store.Outbound{
			{
				ID:       "out-1",
				Tag:      "proxy-1",
				Password: "orig-out-pass",
				Settings: json.RawMessage(`{"secret":"orig-out-secret","host":"example.com"}`),
			},
		}
		s.Nodes = []store.Node{
			{ID: "n-1", Name: "eu1", Address: "https://eu1.example.com", Token: "orig-node-token"},
		}
		s.Clients = []store.Client{
			{
				ID:        "c-1",
				InboundID: "in-1",
				Email:     "user@example.com",
				UUID:      "orig-uuid",
				SubID:     "orig-subid",
				Password:  "orig-pass",
				HWID:      "orig-hwid",
				TgID:      "111222333",
			},
		}
		return nil
	}); err != nil {
		t.Fatalf("seed failed: %v", err)
	}

	app := &App{st: st}
	// Export a redacted backup and modify a non-sensitive setting
	snap, ok := app.scrubbedSnapshot().(store.State)
	if !ok {
		t.Fatalf("scrubbedSnapshot returned unexpected type")
	}
	snap.Settings["public_setting"] = "new-public"
	body, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal backup failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/restore", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	app.restore(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore returned %d: %s", rec.Code, rec.Body.String())
	}

	after := st.Snapshot()
	if after.Settings["public_setting"] != "new-public" {
		t.Errorf("expected public_setting updated, got %q", after.Settings["public_setting"])
	}
	if after.Settings["admin_hash"] != "$2a$10$existing-hash" || after.Settings["tg_bot_token"] != "existing-tg-token" {
		t.Errorf("settings secrets were not preserved")
	}
	if len(after.Clients) != 1 {
		t.Fatalf("expected 1 client, got %d", len(after.Clients))
	}
	c := after.Clients[0]
	if c.UUID != "orig-uuid" || c.SubID != "orig-subid" || c.Password != "orig-pass" || c.HWID != "orig-hwid" || c.TgID != "111222333" {
		t.Errorf("client secrets were not preserved: %+v", c)
	}
	if len(after.Nodes) != 1 || after.Nodes[0].Token != "orig-node-token" {
		t.Errorf("node token was not preserved: %+v", after.Nodes)
	}
	var gotOut *store.Outbound
	for i := range after.Outbounds {
		if after.Outbounds[i].ID == "out-1" {
			gotOut = &after.Outbounds[i]
			break
		}
	}
	if gotOut == nil {
		t.Fatalf("outbound out-1 not found after restore: %+v", after.Outbounds)
	}
	if gotOut.Password != "orig-out-pass" {
		t.Errorf("outbound password was not preserved: %+v", *gotOut)
	}
	if !strings.Contains(string(gotOut.Settings), "orig-out-secret") {
		t.Errorf("outbound settings secret was not preserved: %s", string(gotOut.Settings))
	}
	if !strings.Contains(string(after.Inbounds[0].Raw), "orig-priv") || !strings.Contains(string(after.Inbounds[0].Raw), "orig-nested") {
		t.Errorf("inbound raw secrets were not preserved: %s", string(after.Inbounds[0].Raw))
	}
}
