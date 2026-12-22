package web

import (
	"os"
	"strings"
)

// BuildVersion can be injected at build time via:
// go build -ldflags "-X fastasiapanel/internal/web.BuildVersion=v1.1.27" ./cmd/panel
var BuildVersion = ""

// GetPanelVersion returns the current panel version dynamically:
// 1) ldflags BuildVersion (if set)
// 2) INSTALLED_TAG from /etc/fastasiapanel/update_state.env
// 3) "dev" fallback
func GetPanelVersion() string {
	if v := strings.TrimSpace(BuildVersion); v != "" {
		return strings.TrimPrefix(v, "v")
	}

	const statePath = "/etc/fastasiapanel/update_state.env"
	if data, err := os.ReadFile(statePath); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "INSTALLED_TAG=") {
				val := strings.TrimPrefix(line, "INSTALLED_TAG=")
				val = strings.Trim(val, `"' `)
				if val != "" && val != "source-main" {
					return strings.TrimPrefix(val, "v")
				}
			}
		}
	}

	return "dev"
}
