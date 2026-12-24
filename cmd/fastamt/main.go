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

type Server struct {
	secret []byte
	domain string
	dcAddr string
}

// tlsRecordConn unwraps incoming 0x17 Application Data frames and wraps outgoing writes into 0x17 frames.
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
		default:
			// Ignore non-application records after handshake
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

func parseSecretAndDomain(raw string) ([]byte, string, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if len(raw) >= 34 && strings.HasPrefix(raw, "ee") {
		sec, err := hex.DecodeString(raw[2:34])
		if err != nil || len(sec) != 16 {
			return nil, "", fmt.Errorf("invalid ee secret")
		}
		var domain string
		if len(raw) > 34 {
			db, err := hex.DecodeString(raw[34:])
			if err != nil {
				return nil, "", fmt.Errorf("invalid hex domain in secret")
			}
			domain = string(db)
		}
		return sec, domain, nil
	}
	if len(raw) >= 34 && strings.HasPrefix(raw, "dd") {
		sec, err := hex.DecodeString(raw[2:34])
		if err != nil || len(sec) != 16 {
			return nil, "", fmt.Errorf("invalid dd secret")
		}
		return sec, "", nil
	}
	sec, err := hex.DecodeString(raw)
	if err != nil || len(sec) != 16 {
		return nil, "", fmt.Errorf("secret must be 16-byte hex or ee/dd prefixed")
	}
	return sec, "", nil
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
					return string(payload[pos+5 : pos+5+nameLen])
				}
			}
		}
		pos += l
	}
	return ""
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

func validateObfuscatedHeader(hdr [64]byte, secret []byte) error {
	forbidden := []uint32{0xEFEFEFEF, 0x44414548, 0x54534F50, 0x20202020, 0x49545345, 0x00000000}
	firstWord := binary.LittleEndian.Uint32(hdr[0:4])
	for _, f := range forbidden {
		if firstWord == f {
			return errors.New("forbidden obfuscated2 header prefix")
		}
	}

	keyMaterial := append(append([]byte{}, hdr[8:24]...), secret...)
	sum := sha256.Sum256(keyMaterial)
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return err
	}
	stream := cipher.NewCTR(block, hdr[24:40])
	plain := make([]byte, 64)
	stream.XORKeyStream(plain, hdr[:])

	protoTag := binary.LittleEndian.Uint32(plain[56:60])
	switch protoTag {
	case 0xEFEFEFEF, 0xEEEEEEEE, 0xDDDDDDDD:
		return nil
	default:
		return fmt.Errorf("unexpected protocol tag: 0x%08x", protoTag)
	}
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
	if err := validateObfuscatedHeader(hdr, s.secret); err != nil {
		return
	}
	upstream, err := net.DialTimeout("tcp", s.dcAddr, 8*time.Second)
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
		expected := s.domain
		if expected == "" {
			expected = "www.cloudflare.com"
		}
		if sni == "" || !strings.EqualFold(sni, expected) {
			proxyProbe(client, fullRecord, expected)
			return
		}

		if _, err := client.Write(buildFakeServerHello(payload, s.secret)); err != nil {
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
	secretRaw := flag.String("secret", "", "16-byte hex secret, dd..., or ee<32-hex><hex-domain>")
	dc := flag.String("dc", "149.154.167.51:443", "Telegram DC address")
	sniOverride := flag.String("sni", "", "expected SNI domain (overrides domain encoded in ee secret)")
	flag.Parse()

	sec, dom, err := parseSecretAndDomain(*secretRaw)
	if err != nil {
		log.Fatal(err)
	}
	if *sniOverride != "" {
		dom = strings.ToLower(strings.TrimSpace(*sniOverride))
	}

	srv := &Server{secret: sec, domain: dom, dcAddr: *dc}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("fastamt listening on %s (sni=%q -> %s)", *listen, dom, *dc)

	for {
		c, err := ln.Accept()
		if err != nil {
			continue
		}
		go srv.handleConn(c)
	}
}
