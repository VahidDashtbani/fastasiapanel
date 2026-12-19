package nodesync

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
)

// BuildUnifiedSub takes the base config URI(s) generated on Master
// and duplicates them for every enabled & online node using each node's host.
func (m *Manager) BuildUnifiedSub(baseURIs []string, masterLabel string) string {
	nodes := m.List()
	var lines []string

	// 1) Add Master configs first
	for _, raw := range baseURIs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if masterLabel != "" {
			lines = append(lines, appendFragment(raw, masterLabel))
		} else {
			lines = append(lines, raw)
		}
	}

	// 2) Duplicate for each enabled & online Node
	for _, n := range nodes {
		if !n.Enabled || !n.Online || strings.TrimSpace(n.Address) == "" {
			continue
		}
		nodeHost := extractHost(n.Address)
		if nodeHost == "" {
			continue
		}
		label := n.Name
		if label == "" {
			label = nodeHost
		}
		for _, raw := range baseURIs {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			replaced := replaceURIHost(raw, nodeHost)
			lines = append(lines, appendFragment(replaced, label))
		}
	}

	joined := strings.Join(lines, "\n")
	return base64.StdEncoding.EncodeToString([]byte(joined))
}

func extractHost(addr string) string {
	if !strings.Contains(addr, "://") {
		addr = "https://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func replaceURIHost(rawURI, newHost string) string {
	u, err := url.Parse(rawURI)
	if err != nil {
		return rawURI
	}
	port := u.Port()
	if port != "" {
		u.Host = newHost + ":" + port
	} else {
		u.Host = newHost
	}
	return u.String()
}

func appendFragment(rawURI, tag string) string {
	u, err := url.Parse(rawURI)
	if err != nil {
		return rawURI
	}
	if u.Fragment != "" {
		u.Fragment = fmt.Sprintf("%s | %s", u.Fragment, tag)
	} else {
		u.Fragment = tag
	}
	return u.String()
}
