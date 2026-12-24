package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	tlsRecordHandshake       byte = 0x16
	tlsRecordAlert           byte = 0x15
	tlsRecordApplicationData byte = 0x17
	maxTLSRecordPayload           = 16384
)

type SecretEntry struct {
	Raw    string
	Key    []byte
	Domain string
}

type Server struct {
	secrets []SecretEntry
	domains []string
	dcMap   map[int]string
	dcOrder []int
}

type tlsRecordConn struct {
	raw     net.Conn
	readBuf []byte
	mu      sync.Mutex
}

func (t *tlsRecordConn) Read(p []byte) (int, error) {
	if len(t.readBuf) > 0 {
		n := copy(p, t.readBuf)
		t.readBuf = t.readBuf[n:]
		return n, nil
	}

	for {
		var hdr [5]byte
		if _, err := io.ReadFull(t.raw, hdr[:]); err != nil {
			return 0, err
		}
		recType := hdr[0]
		recLen := int(binary.BigEndian.Uint16(hdr[3:5]))
		if recLen < 0 || recLen > maxTLSRecordPayload+2048 {
			return 0, fmt.Errorf("invalid TLS record length: %d", recLen)
		}

		payload := make([]byte, recLen)
		if recLen > 0 {
			if _, err := io.ReadFull(t.raw, payload); err != nil {
				return 0, err
			}
		}

		switch recType {
		case tlsRecordApplicationData:
			if recLen == 0 {
				continue
			}
			n := copy(p, payload)
			if n < recLen {
				t.readBuf = append(t.readBuf, payload[n:]...)
			}
			return n, nil
		case tlsRecordAlert:
			return 0, io.EOF
		}
	}
}

func (t *tlsRecordConn) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	total := 0
	for len(p) > 0 {
		chunkLen := len(p)
		if chunkLen > maxTLSRecordPayload {
			chunkLen = maxTLSRecordPayload
		}
		var frame [5]byte
		frame[0] = tlsRecordApplicationData
		frame[1] = 0x03
		frame[2] = 0x03
		binary.BigEndian.PutUint16(frame[3:5], uint16(chunkLen))

		if _, err := t.raw.Write(frame[:]); err != nil {
			return total, err
		}
		if _, err := t.raw.Write(p[:chunkLen]); err != nil {
			return total, err
		}
		total += chunkLen
		p = p[chunkLen:]
	}
	return total, nil
}

func (t *tlsRecordConn) CloseWrite() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	alert := []byte{tlsRecordAlert, 0x03, 0x03, 0x00, 0x02, 0x01, 0x00}
	_, _ = t.raw.Write(alert)
	if tc, ok := t.raw.(*net.TCPConn); ok {
		return tc.CloseWrite()
	}
	return nil
}

func parseSecretEntry(raw string) (SecretEntry, error) {
	clean := strings.TrimSpace(strings.ToLower(raw))
	if clean == "" {
		return SecretEntry{}, errors.New("empty secret")
	}
	if len(clean) >= 34 && strings.HasPrefix(clean, "ee") {
		sec, err := hex.DecodeString(clean[2:34])
		if err != nil || len(sec) != 16 {
			return SecretEntry{}, fmt.Errorf("invalid ee secret: %s", raw)
		}
		var domain string
		if len(clean) > 34 {
			db, err := hex.DecodeString(clean[34:])
			if err != nil {
				return SecretEntry{}, fmt.Errorf("invalid hex domain in secret: %s", raw)
			}
			domain = strings.ToLower(string(db))
		}
		return SecretEntry{Raw: clean, Key: sec, Domain: domain}, nil
	}
	if len(clean) >= 34 && strings.HasPrefix(clean, "dd") {
		sec, err := hex.DecodeString(clean[2:34])
		if err != nil || len(sec) != 16 {
			return SecretEntry{}, fmt.Errorf("invalid dd secret: %s", raw)
		}
		return SecretEntry{Raw: clean, Key: sec}, nil
	}
	sec, err := hex.DecodeString(clean)
	if err != nil || len(sec) != 16 {
		return SecretEntry{}, fmt.Errorf("secret must be 16-byte hex or dd/ee prefixed: %s", raw)
	}
	return SecretEntry{Raw: clean, Key: sec}, nil
}

func parseSecretsList(csv string) ([]SecretEntry, error) {
	parts := strings.Split(csv, ",")
	var out []SecretEntry
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		entry, err := parseSecretEntry(p)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, errors.New("at least one valid secret is required")
	}
	return out, nil
}

func extractSNI(payload []byte) string {
	if len(payload) < 43 || payload[0] != 0x01 {
		return ""
	}
	pos := 38
	if pos >= len(payload) {
		return ""
	}
	sidLen := int(payload[pos])
	pos += 1 + sidLen
	if pos+2 > len(payload) {
		return ""
	}
	csLen := int(binary.BigEndian.Uint16(payload[pos : pos+2]))
	pos += 2 + csLen
	if pos+1 > len(payload) {
		return ""
	}
	compLen := int(payload[pos])
	pos += 1 + compLen
	if pos+2 > len(payload) {
		return ""
	}
	extLen := int(binary.BigEndian.Uint16(payload[pos : pos+2]))
	pos += 2
	end := pos + extLen
	if end > len(payload) {
		end = len(payload)
	}
	for pos+4 <= end {
		extType := binary.BigEndian.Uint16(payload[pos : pos+2])
		l := int(binary.BigEndian.Uint16(payload[pos+2 : pos+4]))
		pos += 4
		if pos+l > end {
			break
		}
		if extType == 0x0000 && l >= 5 {
			listLen := int(binary.BigEndian.Uint16(payload[pos : pos+2]))
			if listLen+2 <= l && payload[pos+2] == 0x00 {
				nameLen := int(binary.BigEndian.Uint16(payload[pos+3 : pos+5]))
				if 5+nameLen <= l {
					return strings.ToLower(string(payload[pos+5 : pos+5+nameLen]))
				}
			}
		}
		pos += l
	}
	return ""
}

func (s *Server) matchesAllowedSNI(sni string) bool {
	if sni == "" {
		return false
	}
	for _, d := range s.domains {
		if strings.EqualFold(sni, d) {
			return true
		}
	}
	return false
}

func (s *Server) defaultProbeDomain() string {
	if len(s.domains) > 0 {
		return s.domains[0]
	}
	return "www.cloudflare.com"
}

func proxyProbe(client net.Conn, firstRecord []byte, domain string) {
	if domain == "" {
		domain = "www.cloudflare.com"
	}
	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(domain, "443"), 6*time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()
	_, _ = upstream.Write(firstRecord)
	bridgeRaw(client, upstream)
}

func buildFakeServerHello(clientHelloPayload []byte, secret []byte) []byte {
	var rand32 [32]byte
	_, _ = rand.Read(rand32[:])

	mac := hmac.New(sha256.New, secret)
	mac.Write(clientHelloPayload)
	sum := mac.Sum(nil)
	copy(rand32[:], sum[:32])

	var body bytes.Buffer
	body.WriteByte(0x02)
	var sh bytes.Buffer
	sh.Write([]byte{0x03, 0x03})
	sh.Write(rand32[:])
	sh.WriteByte(32)
	sh.Write(sum[:32])
	sh.Write([]byte{0xC0, 0x2F})
	sh.WriteByte(0x00)
	sh.Write([]byte{0x00, 0x00})

	shBytes := sh.Bytes()
	l := len(shBytes)
	body.WriteByte(byte(l >> 16))
	body.WriteByte(byte(l >> 8))
	body.WriteByte(byte(l))
	body.Write(shBytes)

	var rec bytes.Buffer
	rec.WriteByte(tlsRecordHandshake)
	rec.Write([]byte{0x03, 0x03})
	binary.Write(&rec, binary.BigEndian, uint16(body.Len()))
	rec.Write(body.Bytes())

	rec.Write([]byte{0x14, 0x03, 0x03, 0x00, 0x01, 0x01})
	return rec.Bytes()
}

func (s *Server) matchSecretAndDC(hdr [64]byte) (SecretEntry, int, error) {
	forbidden := []uint32{0xEFEFEFEF, 0x44414548, 0x54534F50, 0x20202020, 0x49545345, 0x00000000}
	firstWord := binary.LittleEndian.Uint32(hdr[0:4])
	for _, f := range forbidden {
		if firstWord == f {
			return SecretEntry{}, 0, errors.New("forbidden obfuscated2 header prefix")
		}
	}

	for _, entry := range s.secrets {
		keyMaterial := append(append([]byte{}, hdr[8:24]...), entry.Key...)
		sum := sha256.Sum256(keyMaterial)
		block, err := aes.NewCipher(sum[:])
		if err != nil {
			continue
		}
		stream := cipher.NewCTR(block, hdr[24:40])
		plain := make([]byte, 64)
		stream.XORKeyStream(plain, hdr[:])

		protoTag := binary.LittleEndian.Uint32(plain[56:60])
		if protoTag == 0xEFEFEFEF || protoTag == 0xEEEEEEEE || protoTag == 0xDDDDDDDD {
			dcID := int(int16(binary.LittleEndian.Uint16(plain[60:62])))
			if dcID < 0 {
				dcID = -dcID
			}
			return entry, dcID, nil
		}
	}
	return SecretEntry{}, 0, errors.New("no configured secret matched obfuscated2 header")
}

func (s *Server) dialDC(dcID int) (net.Conn, error) {
	tried := make(map[string]bool)
	candidates := make([]string, 0, len(s.dcOrder)+1)
	if addr, ok := s.dcMap[dcID]; ok && addr != "" {
		candidates = append(candidates, addr)
	}
	for _, id := range s.dcOrder {
		if addr, ok := s.dcMap[id]; ok && addr != "" {
			candidates = append(candidates, addr)
		}
	}
	for _, addr := range candidates {
		if tried[addr] {
			continue
		}
		tried[addr] = true
		conn, err := net.DialTimeout("tcp", addr, 6*time.Second)
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("all candidate Telegram DCs failed")
}

func bridgeRaw(a, b net.Conn) {
	_ = a.SetDeadline(time.Time{})
	_ = b.SetDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(b, a)
		if tc, ok := b.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(a, b)
		if tc, ok := a.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

func (s *Server) relayObfuscatedStream(clientReader io.Reader, clientWriter io.Writer, closeClientWrite func(), hdr [64]byte) {
	_, dcID, err := s.matchSecretAndDC(hdr)
	if err != nil {
		return
	}
	upstream, err := s.dialDC(dcID)
	if err != nil {
		return
	}
	defer upstream.Close()

	if _, err := upstream.Write(hdr[:]); err != nil {
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, clientReader)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientWriter, upstream)
		if closeClientWrite != nil {
			closeClientWrite()
		}
	}()
	wg.Wait()
}

func (s *Server) handleConn(client net.Conn) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(20 * time.Second))

	var recHdr [5]byte
	if _, err := io.ReadFull(client, recHdr[:]); err != nil {
		return
	}

	if recHdr[0] == tlsRecordHandshake {
		recLen := int(binary.BigEndian.Uint16(recHdr[3:5]))
		if recLen <= 0 || recLen > maxTLSRecordPayload {
			return
		}
		payload := make([]byte, recLen)
		if _, err := io.ReadFull(client, payload); err != nil {
			return
		}
		fullRecord := append(append([]byte{}, recHdr[:]...), payload...)

		sni := extractSNI(payload)
		if !s.matchesAllowedSNI(sni) {
			proxyProbe(client, fullRecord, s.defaultProbeDomain())
			return
		}

		if _, err := client.Write(buildFakeServerHello(payload, s.secrets[0].Key)); err != nil {
			return
		}

		_ = client.SetDeadline(time.Time{})
		tlsConn := &tlsRecordConn{raw: client}
		var hdr [64]byte
		if _, err := io.ReadFull(tlsConn, hdr[:]); err != nil {
			return
		}
		s.relayObfuscatedStream(tlsConn, tlsConn, func() { _ = tlsConn.CloseWrite() }, hdr)
		return
	}

	var hdr [64]byte
	copy(hdr[:5], recHdr[:])
	if _, err := io.ReadFull(client, hdr[5:]); err != nil {
		return
	}
	_ = client.SetDeadline(time.Time{})
	s.relayObfuscatedStream(client, client, func() {
		if tc, ok := client.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}, hdr)
}

func main() {
	listen := flag.String("listen", ":8050", "listen address")
	secretSingle := flag.String("secret", "", "single secret (backward compatible)")
	secretsCSV := flag.String("secrets", "", "comma-separated secrets (hex, dd..., ee<32-hex><hex-domain>)")
	sniOverride := flag.String("sni", "", "comma-separated allowed SNI domains")
	dc1 := flag.String("dc1", "149.154.175.50:443", "Telegram DC1 address")
	dc2 := flag.String("dc2", "149.154.167.51:443", "Telegram DC2 address")
	dc4 := flag.String("dc4", "149.154.167.91:443", "Telegram DC4 address")
	dc5 := flag.String("dc5", "91.108.56.130:443", "Telegram DC5 address")
	flag.Parse()

	rawSecrets := *secretsCSV
	if rawSecrets == "" {
		rawSecrets = *secretSingle
	}
	entries, err := parseSecretsList(rawSecrets)
	if err != nil {
		log.Fatal(err)
	}

	var domains []string
	seenDom := make(map[string]bool)
	addDom := func(d string) {
		d = strings.ToLower(strings.TrimSpace(d))
		if d != "" && !seenDom[d] {
			seenDom[d] = true
			domains = append(domains, d)
		}
	}
	if *sniOverride != "" {
		for _, d := range strings.Split(*sniOverride, ",") {
			addDom(d)
		}
	}
	for _, e := range entries {
		addDom(e.Domain)
	}
	if len(domains) == 0 {
		addDom("www.cloudflare.com")
	}

	dcMap := map[int]string{
		1: *dc1,
		2: *dc2,
		4: *dc4,
		5: *dc5,
	}

	srv := &Server{
		secrets: entries,
		domains: domains,
		dcMap:   dcMap,
		dcOrder: []int{1, 2, 4, 5},
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("fastamt listening on %s (secrets=%d, sni=%v, dcs=[1,2,4,5])", *listen, len(entries), domains)

	for {
		c, err := ln.Accept()
		if err != nil {
			continue
		}
		go srv.handleConn(c)
	}
}
