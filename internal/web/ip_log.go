package web

import (
	"bufio"
	"encoding/json"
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

func (a *App) handleClientIPLog(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "missing email parameter"})
		return
	}

	const logPath = "data/xray-access.log"
	f, err := os.Open(logPath)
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

	seen := make(map[string]*clientIPLogEntry)
	scanner := bufio.NewScanner(f)
	// Increase buffer in case of very long lines
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(line, email) {
			continue
		}

		ip := ""
		if m := fapLogFromRe.FindStringSubmatch(line); len(m) > 1 {
			ip = strings.Trim(m[1], "[]")
		} else if m := fapLogIPv4Re.FindStringSubmatch(line); len(m) > 1 {
			ip = m[1]
		}
		if ip == "" {
			continue
		}

		ts := ""
		if tm := fapLogTimeRe.FindStringSubmatch(line); len(tm) > 1 {
			ts = tm[1]
		}

		if e, ok := seen[ip]; ok {
			e.Count++
			if ts != "" && ts > e.LastSeen {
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
