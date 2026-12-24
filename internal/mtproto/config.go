package mtproto

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

func renderTOMLWithAPI(bindAddr, apiAddr, apiToken string, secrets map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "bind-to = %q\n", bindAddr)
	b.WriteString("prefer-ip = \"prefer-ipv4\"\n")
	if apiAddr != "" {
		fmt.Fprintf(&b, "api-bind-to = %q\n", apiAddr)
	}
	if apiToken != "" {
		fmt.Fprintf(&b, "api-token = %q\n", apiToken)
	}
	b.WriteString("\n[secrets]\n")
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

func frontsIntoOwnNetwork(host string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()
}
