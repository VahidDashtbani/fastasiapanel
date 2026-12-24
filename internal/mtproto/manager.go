package mtproto

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"fastasiapanel/internal/store"
)

type runningProc struct {
	cmd         *exec.Cmd
	configPath  string
	fingerprint string
}

type Manager struct {
	mu      sync.Mutex
	binPath string
	dir     string
	procs   map[string]*runningProc
}

func NewManager(binPath, configDir string) *Manager {
	if binPath == "" {
		binPath = "/usr/local/bin/fastamt"
	}
	if configDir == "" {
		configDir = filepath.Join("data", "mtproto")
	}
	return &Manager{
		binPath: binPath,
		dir:     configDir,
		procs:   make(map[string]*runningProc),
	}
}

func normalizeSecret(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(s, "ee") && len(s) >= 34 {
		return s
	}
	s = strings.ReplaceAll(s, "-", "")
	if len(s) == 32 {
		return s
	}
	return ""
}

func renderTOML(bindAddr string, secrets map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "bind-to = %q\n", bindAddr)
	b.WriteString("prefer-ip = \"prefer-ipv4\"\n\n")
	b.WriteString("[secrets]\n")
	keys := make([]string, 0, len(secrets))
	for k := range secrets {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%q = %q\n", k, secrets[k])
	}
	return b.String()
}

func (m *Manager) Reconcile(st store.State) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.MkdirAll(m.dir, 0o750); err != nil {
		log.Printf("mtproto: mkdir %s failed: %v", m.dir, err)
		return
	}

	want := make(map[string]struct{})
	for _, ib := range st.Inbounds {
		if !strings.EqualFold(strings.TrimSpace(ib.Protocol), "mtproto") || !ib.Enable || ib.Port <= 0 {
			continue
		}
		var ibOpts struct {
			MTProtoSecret string `json:"mtproto_secret"`
		}
		_ = json.Unmarshal(ib.Settings, &ibOpts)
		if ibOpts.MTProtoSecret == "" {
			_ = json.Unmarshal(ib.Raw, &ibOpts)
		}
		overrideSec := normalizeSecret(ibOpts.MTProtoSecret)

		secrets := make(map[string]string)
		for _, c := range st.Clients {
			if c.InboundID != ib.ID || !c.Enable {
				continue
			}
			sec := overrideSec
			if sec == "" {
				sec = normalizeSecret(c.UUID)
			}
			if sec != "" && c.Email != "" {
				secrets[c.Email] = sec
			}
		}
		if len(secrets) == 0 {
			continue
		}

		listen := strings.TrimSpace(ib.Listen)
		if listen == "" {
			listen = "0.0.0.0"
		}
		bindAddr := fmt.Sprintf("%s:%d", listen, ib.Port)
		tomlBody := renderTOML(bindAddr, secrets)
		fp := tomlBody
		want[ib.ID] = struct{}{}

		if cur, ok := m.procs[ib.ID]; ok && cur.fingerprint == fp && cur.cmd.ProcessState == nil {
			continue
		}
		m.stopLocked(ib.ID)

		secretList := make([]string, 0, len(secrets)*2)
		for _, sec := range secrets {
			if strings.HasPrefix(sec, "ee") || strings.HasPrefix(sec, "dd") {
				secretList = append(secretList, sec)
			} else if len(sec) == 32 {
				secretList = append(secretList, "dd"+sec, sec)
			}
		}
		slices.Sort(secretList)
		secretsCSV := strings.Join(secretList, ",")
		cfgPath := filepath.Join(m.dir, ib.ID+".secrets")
		_ = os.WriteFile(cfgPath, []byte(secretsCSV+"\n"), 0o600)

		cmd := exec.Command(
			m.binPath,
			"-listen", bindAddr,
			"-secrets-file", cfgPath,
			"-stats", filepath.Join(m.dir, ib.ID+".stats.json"),
			"-dc1", "149.154.175.50:443",
			"-dc2", "149.154.167.51:443",
			"-dc3", "149.154.175.100:443",
			"-dc4", "149.154.167.91:443",
			"-dc5", "91.108.56.130:443",
		)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			log.Printf("mtproto: start %s on %s failed: %v", ib.ID, bindAddr, err)
			continue
		}
		m.procs[ib.ID] = &runningProc{
			cmd:         cmd,
			configPath:  cfgPath,
			fingerprint: fp,
		}
		go func(id string, c *exec.Cmd) {
			_ = c.Wait()
		}(ib.ID, cmd)
		log.Printf("mtproto: started %s on %s (%d client(s))", ib.ID, bindAddr, len(secrets))
	}

	for id := range m.procs {
		if _, ok := want[id]; !ok {
			m.stopLocked(id)
		}
	}
}

func (m *Manager) stopLocked(id string) {
	cur, ok := m.procs[id]
	if !ok {
		return
	}
	if cur.cmd != nil && cur.cmd.Process != nil {
		_ = cur.cmd.Process.Kill()
	}
	_ = os.Remove(cur.configPath)
	delete(m.procs, id)
}

func (m *Manager) StopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.procs {
		m.stopLocked(id)
	}
}

type InboundStats struct {
	Up       int64 `json:"up"`
	Down     int64 `json:"down"`
	Active   int64 `json:"active"`
	LastSeen int64 `json:"last_seen"`
}

func (m *Manager) ReadStats(inboundID string) (InboundStats, bool) {
	var s InboundStats
	b, err := os.ReadFile(filepath.Join(m.dir, inboundID+".stats.json"))
	if err != nil {
		return s, false
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, false
	}
	return s, true
}
