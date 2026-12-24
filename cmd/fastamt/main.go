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
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"
)

type Server struct {
	secret []byte
	domain string
	dcAddr string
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

// extractSNI parses a TLS ClientHello record (starting after the 5-byte TLS record header).
func extractSNI(payload []byte) string {
	if len(payload) < 43 || payload[0] != 0x01 {
		return ""
	}
	// Handshake body: version(2) + random(32) + sessionIDLen(1)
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
	bridge(client, upstream)
}

func buildFakeServerHello(clientHelloPayload []byte, secret []byte) []byte {
	var rand32 [32]byte
	_, _ = rand.Read(rand32[:])

	mac := hmac.New(sha256.New, secret)
	mac.Write(clientHelloPayload)
	sum := mac.Sum(nil)
	copy(rand32[:], sum[:32])

	// Minimal TLS 1.2 ServerHello (cipher suite TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 = 0xC02F)
	var body bytes.Buffer
	body.WriteByte(0x02) // ServerHello
	var sh bytes.Buffer
	sh.Write([]byte{0x03, 0x03})
	sh.Write(rand32[:])
	sh.WriteByte(32)
	sh.Write(sum[:32])
	sh.Write([]byte{0xC0, 0x2F})
	sh.WriteByte(0x00) // null compression
	sh.Write([]byte{0x00, 0x00}) // no extensions

	shBytes := sh.Bytes()
	l := len(shBytes)
	body.WriteByte(byte(l >> 16))
	body.WriteByte(byte(l >> 8))
	body.WriteByte(byte(l))
	body.Write(shBytes)

	var rec bytes.Buffer
	rec.WriteByte(0x16) // Handshake
	rec.Write([]byte{0x03, 0x03})
	binary.Write(&rec, binary.BigEndian, uint16(body.Len()))
	rec.Write(body.Bytes())

	// ChangeCipherSpec record
	rec.Write([]byte{0x14, 0x03, 0x03, 0x00, 0x01, 0x01})
	return rec.Bytes()
}

func bridge(a, b net.Conn) {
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

func (s *Server) handleObfuscated(client net.Conn, hdr [64]byte) {
	keyMaterial := append(append([]byte{}, hdr[8:24]...), s.secret...)
	sum := sha256.Sum256(keyMaterial)
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return
	}
	stream := cipher.NewCTR(block, hdr[24:40])
	plain := make([]byte, 64)
	stream.XORKeyStream(plain, hdr[:])

	protoTag := binary.LittleEndian.Uint32(plain[56:60])
	if protoTag != 0xEFEFEFEF && protoTag != 0xEEEEEEEE && protoTag != 0xDDDDDDDD {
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
	bridge(client, upstream)
}

func (s *Server) handleConn(client net.Conn) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(20 * time.Second))

	var recHdr [5]byte
	if _, err := io.ReadFull(client, recHdr[:]); err != nil {
		return
	}

	// Fake-TLS path (TLS Handshake record = 0x16)
	if recHdr[0] == 0x16 {
		recLen := int(binary.BigEndian.Uint16(recHdr[3:5]))
		if recLen <= 0 || recLen > 16384 {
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

		// Reply with Fake-TLS ServerHello + ChangeCipherSpec, then relay to DC
		_, _ = client.Write(buildFakeServerHello(payload, s.secret))
		upstream, err := net.DialTimeout("tcp", s.dcAddr, 8*time.Second)
		if err != nil {
			return
		}
		defer upstream.Close()
		bridge(client, upstream)
		return
	}

	// Fallback: direct 64-byte obfuscated2 header (dd / raw 16-byte secret)
	var hdr [64]byte
	copy(hdr[:5], recHdr[:])
	if _, err := io.ReadFull(client, hdr[5:]); err != nil {
		return
	}
	s.handleObfuscated(client, hdr)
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
