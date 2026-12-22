package web

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
)

type clientIPLogEntry struct {
	IP       string `json:"ip"`
	Count    int    `json:"count"`
	LastSeen string `json:"last_seen"`
}

var (
	fapLogTimeRe = regexp.MustCompile(`(\d{4}[/-]\d{2}[/-]\d{2}\s+\d{2}:\d{2}:\d{2})`)
	fapLogFromRe = regexp.MustCompile(`from\s+(?:tcp:|udp:)?(\[?[0-9a-fA-F:\.]+\]?)(?::\d+)?`)
	fapLogIPv4Re = regexp.MustCompile(`\b(\d{1,3}(?:\.\d{1,3}){3})\b`)
)

func normalizeClientIP(raw string) string {
	ip := strings.TrimSpace(raw)
	if strings.HasPrefix(ip, "[") {
		if idx := strings.Index(ip, "]"); idx != -1 {
			ip = ip[1:idx]
		}
	} else if strings.Count(ip, ":") == 1 {
		// Strip IPv4 :port
		ip = strings.SplitN(ip, ":", 2)[0]
	}
	ip = strings.TrimPrefix(ip, "::ffff:")
	ip = strings.TrimPrefix(ip, "::FFFF:")
	return ip
}

func openXrayAccessLog() (*os.File, string, error) {
	candidates := []string{
		"data/xray-access.log",
		"/usr/local/fastasiapanel/data/xray-access.log",
	}
	var lastErr error
	for _, p := range candidates {
		f, err := os.Open(p)
		if err == nil {
			return f, p, nil
		}
		lastErr = err
	}
	return nil, candidates[0], lastErr
}

func (a *App) handleClientIPLog(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "missing email parameter"})
		return
	}

	f, logPath, err := openXrayAccessLog()
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"email": email,
			"file":  logPath,
			"ips":   []clientIPLogEntry{},
			"note":  err.Error(),
		})
		return
	}
	defer f.Close()

	// Read only the last 5MB for fast response
	const maxTailBytes int64 = 5 * 1024 * 1024
	if st, err := f.Stat(); err == nil && st.Size() > maxTailBytes {
		_, _ = f.Seek(-maxTailBytes, io.SeekEnd)
	}

	seen := make(map[string]*clientIPLogEntry)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	emailNeedle := "email: " + email
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "[api -> api]") {
			continue
		}
		if !strings.Contains(line, emailNeedle) && !strings.Contains(line, email) {
			continue
		}

		ip := ""
		if m := fapLogFromRe.FindStringSubmatch(line); len(m) > 1 {
			ip = normalizeClientIP(m[1])
		} else if m := fapLogIPv4Re.FindStringSubmatch(line); len(m) > 1 {
			ip = normalizeClientIP(m[1])
		}
		if ip == "" || ip == "127.0.0.1" || ip == "::1" {
			continue
		}

		ts := ""
		if tm := fapLogTimeRe.FindStringSubmatch(line); len(tm) > 1 {
			ts = tm[1]
		}

		// Deduplicate strictly by normalized IP: update last_seen and count in-place
		if e, ok := seen[ip]; ok {
			e.Count++
			if ts != "" && ts >= e.LastSeen {
				e.LastSeen = ts
			}
		} else {
			seen[ip] = &clientIPLogEntry{
				IP:       ip,
				Count:    1,
				LastSeen: ts,
			}
		}
	}

	ips := make([]clientIPLogEntry, 0, len(seen))
	for _, e := range seen {
		ips = append(ips, *e)
	}
	// Sort so the most recently reconnected IP is always on top
	sort.Slice(ips, func(i, j int) bool {
		if ips[i].LastSeen != ips[j].LastSeen {
			return ips[i].LastSeen > ips[j].LastSeen
		}
		return ips[i].Count > ips[j].Count
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"email": email,
		"file":  logPath,
		"total": len(ips),
		"ips":   ips,
	})
}
