package xray

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"fastasiapanel/internal/store"
)

func BuildLink(in store.Inbound, c store.Client, defaultHost string) string {
	o, err := ParseOptions(in.Raw)
	if err != nil {
		return ""
	}
	targetHost := defaultHost
	if o.ExternalProxy != "" {
		targetHost = o.ExternalProxy
	}
	targetPort := in.Port
	if o.ExternalPort > 0 {
		targetPort = o.ExternalPort
	}

	bare := strings.Trim(targetHost, "[]")
	host := bare
	if strings.Contains(bare, ":") {
		host = "[" + bare + "]"
	}

	q := url.Values{}
	q.Set("type", o.Network)
	q.Set("security", o.Security)
	switch o.Network {
	case "ws", "httpupgrade":
		q.Set("path", o.Path)
		if o.Host != "" {
			q.Set("host", o.Host)
		}
	case "xhttp":
		q.Set("path", o.Path)
		if o.Host != "" {
			q.Set("host", o.Host)
		}
		if o.XhttpMode != "" {
			q.Set("mode", o.XhttpMode)
		}
	case "grpc":
		q.Set("serviceName", o.Path)
	}
	switch o.Security {
	case "tls":
		sni := bare
		if o.SNI != "" {
			sni = o.SNI
		} else if o.Host != "" {
			sni = o.Host
		}
		q.Set("sni", sni)
		if o.ALPN != "" {
			q.Set("alpn", o.ALPN)
		}
		if o.Fingerprint != "" {
			q.Set("fp", o.Fingerprint)
		}
		if o.AllowInsecure {
			q.Set("allowInsecure", "1")
		}
	case "reality":
		q.Set("pbk", o.Reality.PublicKey)
		sni := firstCSV(o.Reality.ServerName)
		if sni == "" {
			sni = bare
		}
		q.Set("sni", sni)
		sid := firstCSV(o.Reality.ShortID)
		if sid != "" {
			q.Set("sid", sid)
		}
		fp := o.Reality.Fingerprint
		if fp == "" {
			fp = "chrome"
		}
		spx := o.Reality.SpiderX
		if spx == "" {
			spx = "/"
		}
		q.Set("fp", fp)
		q.Set("spx", spx)
	}

	remarkLabel := c.Email
	name := url.PathEscape(remarkLabel)
	secret := clientSecret(c)

	switch in.Protocol {
	case "vmess":
		tls := ""
		sni := ""
		if o.Security == "tls" {
			tls = "tls"
			sni = bare
			if o.SNI != "" {
				sni = o.SNI
			} else if o.Host != "" {
				sni = o.Host
			}
		}
		b, _ := json.Marshal(map[string]any{
			"v":    "2",
			"ps":   remarkLabel,
			"add":  bare,
			"port": targetPort,
			"id":   c.UUID,
			"aid":  0,
			"scy":  "auto",
			"net":  o.Network,
			"type": "none",
			"host": o.Host,
			"path": o.Path,
			"tls":  tls,
			"sni":  sni,
			"alpn": o.ALPN,
			"fp":   o.Fingerprint,
		})
		return "vmess://" + base64.StdEncoding.EncodeToString(b)
	case "trojan":
		return fmt.Sprintf("trojan://%s@%s:%d?%s#%s", secret, host, targetPort, q.Encode(), name)
	case "shadowsocks":
		cred := base64.RawURLEncoding.EncodeToString([]byte(o.SSMethod + ":" + secret))
		return fmt.Sprintf("ss://%s@%s:%d#%s", cred, host, targetPort, name)
	case "wireguard":
		_ = EnsureWGKeys(&o)
		serverPub := strings.TrimSpace(o.WGPublicKey)
		clientPriv := strings.TrimSpace(c.UUID)
		if _, err := DeriveWGPublicKey(clientPriv); err != nil {
			clientPriv, _, _ = NewWGKeypair()
		}
		peerComment := strings.TrimSpace(c.Email)
		if peerComment == "" {
			peerComment = "client"
		}
		clientAddr := "10.0.0.2/32"
		return fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s\nDNS = 1.1.1.1, 1.0.0.1\nMTU = 1280\n\n# %s\n[Peer]\nPublicKey = %s\nAllowedIPs = 0.0.0.0/0, ::/0\nEndpoint = %s:%d\nPersistentKeepalive = 26",
			clientPriv, clientAddr, peerComment, serverPub, host, targetPort)
	case "hysteria2", "hy2":
		hq := url.Values{}
		if sni := o.SNI; sni != "" {
			hq.Set("sni", sni)
		}
		if o.AllowInsecure {
			hq.Set("insecure", "1")
		}
		if rawObfs, rawPass := parseHy2Obfs(in.Raw); rawObfs != "" && rawObfs != "none" {
			hq.Set("obfs", rawObfs)
			if rawPass != "" {
				hq.Set("obfs-password", rawPass)
			}
		}
		pass := c.UUID
		if pass == "" {
			pass = c.Password
		}
		return fmt.Sprintf("hysteria2://%s@%s:%d?%s#%s", url.PathEscape(pass), host, targetPort, hq.Encode(), name)
	case "mtproto", "tg", "telegram":
		secret := mtprotoSecret(o.MTProtoSecret, c.UUID)
		return fmt.Sprintf("tg://proxy?server=%s&port=%d&secret=%s", url.QueryEscape(host), targetPort, url.QueryEscape(secret))
	case "socks", "socks5":
		user := c.Email
		pass := c.UUID
		if user != "" && pass != "" {
			return fmt.Sprintf("socks5://%s:%s@%s:%d#%s", url.PathEscape(user), url.PathEscape(pass), host, targetPort, name)
		}
		return fmt.Sprintf("socks5://%s:%d#%s", host, targetPort, name)
	case "http", "https":
		user := c.Email
		pass := c.UUID
		if user != "" && pass != "" {
			return fmt.Sprintf("http://%s:%s@%s:%d#%s", url.PathEscape(user), url.PathEscape(pass), host, targetPort, name)
		}
		return fmt.Sprintf("http://%s:%d#%s", host, targetPort, name)
	default:
		q.Set("encryption", "none")
		if f := ClientFlow(c); f != "" {
			q.Set("flow", f)
		}
		return fmt.Sprintf("vless://%s@%s:%d?%s#%s", c.UUID, host, targetPort, q.Encode(), name)
	}
}

type SubResult struct {
	Content      string
	RawWireGuard string
	HasWireGuard bool
	Upload       int64
	Download     int64
	Total        int64
	ExpireSec    int64
	Title        string
}

func clientWireGuardIP(st *store.State, inID, clientID string) string {
	idx := 0
	for _, cl := range st.Clients {
		if cl.InboundID != inID || !cl.Enable {
			continue
		}
		if cl.ID == clientID {
			n := idx + 2
			third := n / 254
			fourth := (n % 254)
			if fourth == 0 {
				fourth = 254
			}
			return fmt.Sprintf("10.0.%d.%d/32", third, fourth)
		}
		idx++
	}
	return "10.0.0.2/32"
}

func BuildSubscription(st store.State, subID string, defaultHost string) (SubResult, bool) {
	clients := store.FindClientsBySubID(&st, subID)
	if len(clients) == 0 {
		return SubResult{}, false
	}
	inMap := make(map[string]store.Inbound, len(st.Inbounds))
	for _, in := range st.Inbounds {
		inMap[in.ID] = in
	}

	var res SubResult
	var links []string
	var wgConfigs []string
	for _, c := range clients {
		if res.Title == "" {
			res.Title = c.Email
		}
		res.Upload += c.Up
		res.Download += c.Down
		if c.TotalBytes > 0 {
			res.Total += c.TotalBytes
		}
		if expMs := c.EffectiveExpiryAt(); expMs > 0 {
			expSec := expMs / 1000
			if res.ExpireSec == 0 || expSec > res.ExpireSec {
				res.ExpireSec = expSec
			}
		}
		in, ok := inMap[c.InboundID]
		if !ok || !in.Enable || !c.Enable {
			continue
		}
		link := BuildLink(in, c, defaultHost)
		if link == "" {
			continue
		}
		if in.Protocol == "wireguard" {
			ip := clientWireGuardIP(&st, in.ID, c.ID)
			link = strings.Replace(link, "Address = 10.0.0.2/32", "Address = "+ip, 1)
			wgConfigs = append(wgConfigs, link)
			res.HasWireGuard = true
		} else {
			links = append(links, link)
		}
	}
	if len(wgConfigs) > 0 {
		res.RawWireGuard = wgConfigs[0]
	}
	if len(links) == 0 && len(wgConfigs) > 0 {
		res.Content = res.RawWireGuard
	} else {
		joined := strings.Join(links, "\n")
		res.Content = base64.StdEncoding.EncodeToString([]byte(joined))
	}
	return res, true
}
func firstCSV(v string) string {
	for _, part := range strings.Split(v, ",") {
		if s := strings.TrimSpace(part); s != "" {
			return s
		}
	}
	return ""
}

func parseHy2Obfs(raw json.RawMessage) (string, string) {
	var m struct {
		Obfs     string `json:"obfs"`
		ObfsPass string `json:"obfsPassword"`
		ObfsP2   string `json:"obfs-password"`
	}
	_ = json.Unmarshal(raw, &m)
	pass := m.ObfsPass
	if pass == "" {
		pass = m.ObfsP2
	}
	return strings.TrimSpace(m.Obfs), strings.TrimSpace(pass)
}

func mtprotoSecret(override, uuid string) string {
	s := strings.ToLower(strings.TrimSpace(override))
	if s == "" {
		s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(uuid), "-", ""))
	}
	if strings.HasPrefix(s, "ee") && len(s) >= 34 {
		return s
	}
	if len(s) == 32 {
		return s
	}
	// fallback: deterministic 32-char hex
	var b [16]byte
	for i := 0; i < len(s); i++ {
		b[i%16] ^= s[i]
	}
	return fmt.Sprintf("%x", b)
}
