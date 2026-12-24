package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

type secretEntry struct {
	raw    string
	key16  []byte
	mode   string
	sni    string
	padded bool
}

type statsSnapshot struct {
	Up       int64 `json:"up"`
	Down     int64 `json:"down"`
	Active   int64 `json:"active"`
	LastSeen int64 `json:"last_seen"`
}

type relayConfig struct {
	statsFile string
	upBytes   atomic.Int64
	downBytes atomic.Int64
	active    atomic.Int64
	lastSeen  atomic.Int64
	listen    string
	dcs       map[int]string
	dcList    []string
	sni       []string
	allow     map[string]struct{}
	secrets   []secretEntry
	rr        atomic.Uint64
}

func main() {
	var (
		listen  = flag.String("listen", ":8050", "listen address")
		secret  = flag.String("secret", "", "single secret (backward compatible)")
		secrets = flag.String("secrets", "", "comma-separated secrets (hex, dd..., ee<32-hex><hex-domain>)")
		sniFlag = flag.String("sni", "", "optional comma-separated SNI hints (no hard blocking)")
		dc1     = flag.String("dc1", "149.154.175.50:443", "Telegram DC1 address")
		dc2     = flag.String("dc2", "149.154.167.51:443", "Telegram DC2 address")
		dc3     = flag.String("dc3", "149.154.175.100:443", "Telegram DC3 address")
		dc4     = flag.String("dc4", "149.154.167.91:443", "Telegram DC4 address")
		dc5     = flag.String("dc5", "91.108.56.130:443", "Telegram DC5 address")
	)
	secretsFile := flag.String("secrets-file", "", "path to 0600 file containing secrets (comma or newline separated)")
	statsPath := flag.String("stats", "", "optional path to write live stats JSON")
	flag.Parse()

	combined := make([]string, 0, 8)
	sources := []string{*secret, *secrets}
	if strings.TrimSpace(*secretsFile) != "" {
		data, err := os.ReadFile(strings.TrimSpace(*secretsFile))
		if err != nil {
			log.Fatalf("read secrets-file %s: %v", *secretsFile, err)
		}
		// Support both comma-separated and newline-separated entries
		norm := strings.ReplaceAll(string(data), "\n", ",")
		sources = append(sources, norm)
	}
	for _, src := range sources {
		for _, part := range strings.Split(src, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				combined = append(combined, p)
			}
		}
	}
	if len(combined) == 0 {
		log.Fatal("at least one secret is required via -secrets or -secret")
	}

	parsed, err := parseSecrets(combined)
	if err != nil {
		log.Fatalf("parse secrets: %v", err)
	}

	sniList := make([]string, 0, 4)
	allowSet := make(map[string]struct{})
	for _, item := range strings.Split(*sniFlag, ",") {
		d := strings.ToLower(strings.TrimSpace(item))
		if d != "" {
			sniList = append(sniList, d)
			allowSet[d] = struct{}{}
		}
	}
	if len(sniList) == 0 {
		sniList = []string{"any"}
	}

	cfg := &relayConfig{
		statsFile: *statsPath,
		listen:    *listen,
		dcs: map[int]string{
			1: *dc1,
			2: *dc2,
			3: *dc3,
			4: *dc4,
			5: *dc5,
		},
		dcList:  []string{*dc1, *dc2, *dc3, *dc4, *dc5},
		sni:     sniList,
		allow:   allowSet,
		secrets: parsed,
	}

	if cfg.statsFile != "" {
		go cfg.startStatsWriter()
	}
	if cfg.statsFile != "" {
		go cfg.startStatsWriter()
	}
	ln, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.listen, err)
	}
	defer ln.Close()

	log.Printf("fastamt listening on %s (secrets=%d, sni=%v, dcs=[1,2,3,4,5])", cfg.listen, len(cfg.secrets), cfg.sni)

	for {
		conn, err := ln.Accept()
		if err != nil {
			log.Printf("accept error: %v", err)
			continue
		}
		go cfg.handleConn(conn)
	}
}

func parseSecrets(items []string) ([]secretEntry, error) {
	seen := make(map[string]struct{}, len(items))
	out := make([]secretEntry, 0, len(items))

	for _, raw := range items {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}

		switch {
		case strings.HasPrefix(s, "dd"):
			if len(s) != 34 {
				return nil, fmt.Errorf("invalid dd secret length: %s", s)
			}
			b, err := hex.DecodeString(s[2:])
			if err != nil {
				return nil, fmt.Errorf("invalid dd hex: %w", err)
			}
			out = append(out, secretEntry{raw: s, key16: b, mode: "dd", padded: true})

		case strings.HasPrefix(s, "ee"):
			rest := s[2:]
			if len(rest) < 32 {
				return nil, fmt.Errorf("invalid ee secret length: %s", s)
			}
			b, err := hex.DecodeString(rest[:32])
			if err != nil {
				return nil, fmt.Errorf("invalid ee hex: %w", err)
			}
			var sni string
			if len(rest) > 32 {
				if domBytes, err := hex.DecodeString(rest[32:]); err == nil {
					sni = string(domBytes)
				}
			}
			out = append(out, secretEntry{raw: s, key16: b, mode: "ee", sni: sni, padded: true})

		default:
			if len(s) != 32 {
				return nil, fmt.Errorf("invalid hex secret length: %s", s)
			}
			b, err := hex.DecodeString(s)
			if err != nil {
				return nil, fmt.Errorf("invalid hex secret: %w", err)
			}
			out = append(out, secretEntry{raw: s, key16: b, mode: "hex", padded: false})
		}
	}

	if len(out) == 0 {
		return nil, errors.New("no valid secrets")
	}
	return out, nil
}

func (c *relayConfig) handleConn(client net.Conn) {
	defer client.Close()
	if tcpConn, ok := client.(*net.TCPConn); ok {
		_ = tcpConn.SetNoDelay(true)
	}
	_ = client.SetDeadline(time.Now().Add(30 * time.Second))

	var peek [3]byte
	if _, err := io.ReadFull(client, peek[:]); err != nil {
		return
	}

	if peek[0] == 0x16 && peek[1] == 0x03 {
		clientHello, err := readTLSRecord(client, peek[:])
		if err != nil {
			log.Printf("tls read from %s: %v", client.RemoteAddr(), err)
			return
		}
		sni := extractSNI(clientHello)
		if err := sendFakeTLSServerHello(client, clientHello); err != nil {
			log.Printf("tls hello to %s: %v", client.RemoteAddr(), err)
			return
		}
		appData, err := readTLSAppRecord(client)
		if err != nil {
			log.Printf("tls appdata from %s (sni=%s): %v", client.RemoteAddr(), sni, err)
			return
		}
		if len(appData) < 64 {
			log.Printf("tls appdata too short (%d) from %s", len(appData), client.RemoteAddr())
			return
		}
		matched, recvStream, sendStream, dc, protoTag, ok := c.matchHeader(appData[:64], true)
		if !ok {
			log.Printf("no matching secret for Fake-TLS client %s (sni=%s)", client.RemoteAddr(), sni)
			return
		}
		_ = client.SetDeadline(time.Time{})
		c.relayTLS(client, matched, recvStream, sendStream, dc, protoTag, appData[64:])
		return
	}

	var header [64]byte
	copy(header[:3], peek[:])
	if _, err := io.ReadFull(client, header[3:]); err != nil {
		log.Printf("header read from %s: %v", client.RemoteAddr(), err)
		return
	}
	matched, recvStream, sendStream, dc, protoTag, ok := c.matchHeader(header[:], false)
	if !ok {
		log.Printf("no matching secret for raw client %s", client.RemoteAddr())
		return
	}
	_ = client.SetDeadline(time.Time{})
	c.relayRaw(client, matched, recvStream, sendStream, dc, protoTag)
}

func reverseBytes(src []byte) []byte {
	dst := make([]byte, len(src))
	for i := range src {
		dst[i] = src[len(src)-1-i]
	}
	return dst
}

func (c *relayConfig) matchHeader(header []byte, isTLS bool) (*secretEntry, cipher.Stream, cipher.Stream, int, [4]byte, bool) {
	if len(header) < 64 {
		return nil, nil, nil, 0, [4]byte{}, false
	}

	clientKey := header[8:40]
	clientIV := header[40:56]
	rev := reverseBytes(header[8:56])
	serverKey := rev[0:32]
	serverIV := rev[32:48]

	checkTag := func(decrypted []byte) (int, bool) {
		tagBE := binary.BigEndian.Uint32(decrypted[56:60])
		tagLE := binary.LittleEndian.Uint32(decrypted[56:60])
		valid := func(t uint32) bool {
			return t == 0xEFEFEFEF || t == 0xEEEEEEEE || t == 0xDDDDDDDD || t == 0xCCCCCCCC
		}
		dc := int(int16(binary.LittleEndian.Uint16(decrypted[60:62])))
		if dc < 0 {
			dc = -dc
		}
		if dc == 0 || dc > 10 {
			dc = 2
		}
		if valid(tagBE) || valid(tagLE) {
			return dc, true
		}
		return dc, false
	}

	tryMode := func(sec *secretEntry, mode string) (*secretEntry, cipher.Stream, cipher.Stream, int, [4]byte, bool) {
		var encKey, decKey []byte
		switch mode {
		case "raw":
			encKey, decKey = clientKey, serverKey
		case "sha256_40":
			h1 := sha256.New()
			h1.Write(clientKey)
			h1.Write(sec.key16)
			encKey = h1.Sum(nil)
			h2 := sha256.New()
			h2.Write(serverKey)
			h2.Write(sec.key16)
			decKey = h2.Sum(nil)
		case "sha256_16":
			h1 := sha256.New()
			h1.Write(header[8:24])
			h1.Write(sec.key16)
			encKey = h1.Sum(nil)
			h2 := sha256.New()
			h2.Write(serverKey[:16])
			h2.Write(sec.key16)
			decKey = h2.Sum(nil)
		default:
			return nil, nil, nil, 0, [4]byte{}, false
		}

		r, err := newCTRStream(encKey, clientIV)
		if err != nil {
			return nil, nil, nil, 0, [4]byte{}, false
		}
		var dec [64]byte
		r.XORKeyStream(dec[:], header[:64])

		dc, okTag := checkTag(dec[:])
		if !okTag {
			return nil, nil, nil, 0, [4]byte{}, false
		}

		s, err := newCTRStream(decKey, serverIV)
		if err != nil {
			return nil, nil, nil, 0, [4]byte{}, false
		}
		var tag [4]byte
		copy(tag[:], dec[56:60])
		return sec, r, s, dc, tag, true
	}

	for i := range c.secrets {
		sec := &c.secrets[i]
		if isTLS && sec.mode == "hex" {
			continue
		}
		modes := []string{"raw", "sha256_40", "sha256_16"}
		if isTLS {
			modes = []string{"sha256_40", "sha256_16"}
		}
		for _, m := range modes {
			if s, r, snd, dc, tag, ok := tryMode(sec, m); ok {
				return s, r, snd, dc, tag, true
			}
		}
	}

	return nil, nil, nil, 0, [4]byte{}, false
}

func newCTRStream(key32, iv16 []byte) (cipher.Stream, error) {
	block, err := aes.NewCipher(key32)
	if err != nil {
		return nil, err
	}
	return cipher.NewCTR(block, iv16), nil
}

func (c *relayConfig) pickDC(dc int) string {
	if addr, ok := c.dcs[dc]; ok && addr != "" {
		return addr
	}
	idx := c.rr.Add(1) % uint64(len(c.dcList))
	return c.dcList[idx]
}

func (c *relayConfig) dialUpstreamWithInit(dc int, tag [4]byte, initPlain []byte) (net.Conn, error) {
	upstream, err := net.DialTimeout("tcp", c.pickDC(dc), 8*time.Second)
	if err != nil {
		return nil, err
	}
	if tcpConn, ok := upstream.(*net.TCPConn); ok {
		_ = tcpConn.SetNoDelay(true)
	}

	var upHdr [64]byte
	for {
		if _, err := io.ReadFull(rand.Reader, upHdr[:]); err != nil {
			upstream.Close()
			return nil, err
		}
		if upHdr[0] == 0xEF {
			continue
		}
		val := binary.LittleEndian.Uint32(upHdr[0:4])
		if val == 0x44414548 || val == 0x54534f50 || val == 0x20544547 || val == 0x4954504f || val == 0xeeeeeeee {
			continue
		}
		break
	}
	if tag == [4]byte{} {
		tag = [4]byte{0xEF, 0xEF, 0xEF, 0xEF}
	}
	copy(upHdr[56:60], tag[:])
	binary.LittleEndian.PutUint16(upHdr[60:62], uint16(int16(dc)))

	upEnc, err := newCTRStream(upHdr[8:40], upHdr[40:56])
	if err != nil {
		upstream.Close()
		return nil, err
	}
	var encHdr [64]byte
	upEnc.XORKeyStream(encHdr[:], upHdr[:])
	copy(encHdr[:56], upHdr[:56])

	var encInit []byte
	if len(initPlain) > 0 {
		encInit = make([]byte, len(initPlain))
		upEnc.XORKeyStream(encInit, initPlain)
	}

	upEncStream, err := newCTRStream(upHdr[8:40], upHdr[40:56])
	if err != nil {
		upstream.Close()
		return nil, err
	}
	dummy := make([]byte, 64+len(initPlain))
	upEncStream.XORKeyStream(dummy, dummy)

	rev := reverseBytes(upHdr[8:56])
	revKey := rev[0:32]
	revIV := rev[32:48]
	upDecStream, err := newCTRStream(revKey[:], revIV[:])
	if err != nil {
		upstream.Close()
		return nil, err
	}

	if _, err := upstream.Write(encHdr[:]); err != nil {
		upstream.Close()
		return nil, err
	}
	if len(encInit) > 0 {
		if _, err := upstream.Write(encInit); err != nil {
			upstream.Close()
			return nil, err
		}
	}

	return &mtUpstreamConn{
		Conn: upstream,
		enc:  upEncStream,
		dec:  upDecStream,
	}, nil
}

type mtUpstreamConn struct {
	net.Conn
	enc cipher.Stream
	dec cipher.Stream
}

func (u *mtUpstreamConn) ReadPlain(b []byte) (int, error) {
	n, err := u.Conn.Read(b)
	if n > 0 {
		u.dec.XORKeyStream(b[:n], b[:n])
	}
	return n, err
}

func (u *mtUpstreamConn) WritePlain(b []byte) (int, error) {
	buf := make([]byte, len(b))
	u.enc.XORKeyStream(buf, b)
	return u.Conn.Write(buf)
}

func (c *relayConfig) relayRaw(client net.Conn, sec *secretEntry, recvStream, sendStream cipher.Stream, dc int, protoTag [4]byte) {
	log.Printf("mt: mode=%s dc=%d tag=%x", sec.mode, dc, protoTag)
	c.active.Add(1)
	defer c.active.Add(-1)
	c.lastSeen.Store(time.Now().Unix())
	upRaw, err := c.dialUpstreamWithInit(dc, protoTag, nil)
	if err != nil {
		log.Printf("dial dc%d failed: %v", dc, err)
		return
	}
	up := upRaw.(*mtUpstreamConn)
	defer up.Close()

	done := make(chan struct{}, 2)
	go func() {
		buf := make([]byte, 32*1024)
		for {
			nr, err := client.Read(buf)
			if nr > 0 {
				plain := make([]byte, nr)
				recvStream.XORKeyStream(plain, buf[:nr])
				if _, werr := up.WritePlain(plain); werr != nil {
					break
				}
				c.upBytes.Add(int64(len(plain)))
				c.lastSeen.Store(time.Now().Unix())
			}
			if err != nil {
				break
			}
		}
		done <- struct{}{}
	}()

	go func() {
		buf := make([]byte, 32*1024)
		for {
			nr, err := up.ReadPlain(buf)
			if nr > 0 {
				cipherBuf := make([]byte, nr)
				sendStream.XORKeyStream(cipherBuf, buf[:nr])
				if _, werr := client.Write(cipherBuf); werr != nil {
					break
				}
				c.downBytes.Add(int64(nr))
				c.lastSeen.Store(time.Now().Unix())
			}
			if err != nil {
				break
			}
		}
		done <- struct{}{}
	}()

	<-done
	_ = sec
}

func (c *relayConfig) relayTLS(client net.Conn, sec *secretEntry, recvStream, sendStream cipher.Stream, dc int, protoTag [4]byte, initial []byte) {
	c.active.Add(1)
	defer c.active.Add(-1)
	c.lastSeen.Store(time.Now().Unix())
	var initPlain []byte
	if len(initial) > 0 {
		initPlain = make([]byte, len(initial))
		recvStream.XORKeyStream(initPlain, initial)
	}
	upRaw, err := c.dialUpstreamWithInit(dc, protoTag, initPlain)
	if err != nil {
		log.Printf("dial dc%d failed: %v", dc, err)
		return
	}
	up := upRaw.(*mtUpstreamConn)
	defer up.Close()

	done := make(chan struct{}, 2)
	go func() {
		for {
			chunk, err := readTLSAppRecord(client)
			if len(chunk) > 0 {
				plain := make([]byte, len(chunk))
				recvStream.XORKeyStream(plain, chunk)
				if _, werr := up.WritePlain(plain); werr != nil {
					break
				}
				c.upBytes.Add(int64(len(plain)))
				c.lastSeen.Store(time.Now().Unix())
			}
			if err != nil {
				break
			}
		}
		done <- struct{}{}
	}()

	go func() {
		buf := make([]byte, 16*1024)
		for {
			nr, err := up.ReadPlain(buf)
			if nr > 0 {
				cipherBuf := make([]byte, nr)
				sendStream.XORKeyStream(cipherBuf, buf[:nr])
				if werr := writeTLSAppRecord(client, cipherBuf); werr != nil {
					break
				}
				c.downBytes.Add(int64(nr))
				c.lastSeen.Store(time.Now().Unix())
			}
			if err != nil {
				break
			}
		}
		done <- struct{}{}
	}()

	<-done
	_ = sec
}

func readTLSRecord(r io.Reader, prefix []byte) ([]byte, error) {
	var lenBuf [2]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, err
	}
	recLen := int(binary.BigEndian.Uint16(lenBuf[:]))
	if recLen <= 0 || recLen > 16384 {
		return nil, fmt.Errorf("invalid tls record len %d", recLen)
	}
	body := make([]byte, recLen)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(prefix)+2+recLen)
	out = append(out, prefix...)
	out = append(out, lenBuf[:]...)
	out = append(out, body...)
	return out, nil
}

func readTLSAppRecord(r io.Reader) ([]byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	recLen := int(binary.BigEndian.Uint16(hdr[3:5]))
	if recLen <= 0 || recLen > 32768 {
		return nil, fmt.Errorf("invalid app record len %d", recLen)
	}
	payload := make([]byte, recLen)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func writeTLSAppRecord(w io.Writer, payload []byte) error {
	for len(payload) > 0 {
		chunk := payload
		if len(chunk) > 16384 {
			chunk = payload[:16384]
		}
		var hdr [5]byte
		hdr[0] = 0x17
		hdr[1] = 0x03
		hdr[2] = 0x03
		binary.BigEndian.PutUint16(hdr[3:5], uint16(len(chunk)))
		if _, err := w.Write(hdr[:]); err != nil {
			return err
		}
		if _, err := w.Write(chunk); err != nil {
			return err
		}
		payload = payload[len(chunk):]
	}
	return nil
}

func extractSNI(hello []byte) string {
	if bytes.Contains(hello, []byte("cloudflare")) {
		return "cloudflare-hint"
	}
	return "none"
}

func sendFakeTLSServerHello(w io.Writer, clientHello []byte) error {
	var random [32]byte
	_, _ = io.ReadFull(rand.Reader, random[:])
	var sessionID [32]byte
	if len(clientHello) >= 76 {
		copy(sessionID[:], clientHello[44:76])
	}

	sh := make([]byte, 0, 128)
	sh = append(sh, 0x03, 0x03)
	sh = append(sh, random[:]...)
	sh = append(sh, 32)
	sh = append(sh, sessionID[:]...)
	sh = append(sh, 0x13, 0x01)
	sh = append(sh, 0x00)

	hs := make([]byte, 0, 4+len(sh))
	hs = append(hs, 0x02)
	hs = append(hs, byte(len(sh)>>16), byte(len(sh)>>8), byte(len(sh)))
	hs = append(hs, sh...)

	rec := make([]byte, 0, 5+len(hs)+6)
	rec = append(rec, 0x16, 0x03, 0x03)
	rec = append(rec, byte(len(hs)>>8), byte(len(hs)))
	rec = append(rec, hs...)
	rec = append(rec, 0x14, 0x03, 0x03, 0x00, 0x01, 0x01)

	_, err := w.Write(rec)
	return err
}

func (c *relayConfig) startStatsWriter() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		snap := statsSnapshot{
			Up:       c.upBytes.Load(),
			Down:     c.downBytes.Load(),
			Active:   c.active.Load(),
			LastSeen: c.lastSeen.Load(),
		}
		b, err := json.Marshal(snap)
		if err != nil {
			continue
		}
		tmp := c.statsFile + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, c.statsFile)
		}
	}
}
