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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	tagAbridged = 0xefefefef
	tagIntermed = 0xeeeeeeee
	tagPadded   = 0xdddddddd

	tlsHandshake = 0x16
	tlsCCS       = 0x14
	tlsAppData   = 0x17
)

type secretEntry struct {
	raw    string
	key    [16]byte
	isDD   bool
	isEE   bool
	domain string
}

type statsSnapshot struct {
	Up       int64 `json:"up"`
	Down     int64 `json:"down"`
	Active   int64 `json:"active"`
	LastSeen int64 `json:"last_seen"`
}

type replayCache struct {
	mu      sync.Mutex
	entries map[[32]byte]time.Time
	maxSize int
}

func newReplayCache(maxSize int) *replayCache {
	if maxSize < 1 {
		maxSize = 1
	}
	return &replayCache{
		entries: make(map[[32]byte]time.Time),
		maxSize: maxSize,
	}
}

// checkAndAdd returns true if key was already seen and has not expired (replay).
// expiresAt is derived from the verified ClientHello timestamp (ts + 121s).
func (rc *replayCache) checkAndAdd(key [32]byte, now, expiresAt time.Time) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()

	if exp, ok := rc.entries[key]; ok && now.Before(exp) {
		return true
	}

	if len(rc.entries) >= rc.maxSize {
		for k, exp := range rc.entries {
			if !now.Before(exp) {
				delete(rc.entries, k)
			}
		}
		if len(rc.entries) >= rc.maxSize {
			// Hard cap reached: reject to prevent unbounded memory growth
			return true
		}
	}
	rc.entries[key] = expiresAt
	return false
}

type server struct {
	dcs       map[int]string
	secrets   []secretEntry
	replay    *replayCache
	statsFile string
	up        atomic.Int64
	down      atomic.Int64
	active    atomic.Int64
	lastSeen  atomic.Int64
}

func main() {
	var (
		listen      = flag.String("listen", ":8050", "listen address")
		secret      = flag.String("secret", "", "single secret (backward compatible)")
		secrets     = flag.String("secrets", "", "comma-separated secrets (hex, dd..., ee<32-hex><hex-domain>)")
		maxConns    = flag.Int("max-conns", 2048, "maximum concurrent connections")
		secretsFile = flag.String("secrets-file", "", "path to 0600 file containing secrets (comma or newline separated)")
		statsPath   = flag.String("stats", "", "optional path to write live stats JSON (0600)")
		_           = flag.String("sni", "", "optional comma-separated SNI hints")
		dc1         = flag.String("dc1", "149.154.175.50:443", "Telegram DC1 address")
		dc2         = flag.String("dc2", "149.154.167.51:443", "Telegram DC2 address")
		dc3         = flag.String("dc3", "149.154.175.100:443", "Telegram DC3 address")
		dc4         = flag.String("dc4", "149.154.167.91:443", "Telegram DC4 address")
		dc5         = flag.String("dc5", "91.108.56.130:443", "Telegram DC5 address")
	)
	flag.Parse()

	combined := make([]string, 0, 8)
	sources := []string{*secret, *secrets}
	if sf := strings.TrimSpace(*secretsFile); sf != "" {
		if info, err := os.Stat(sf); err == nil && info.Mode().Perm()&0o077 != 0 {
			log.Fatalf("secrets-file %s has insecure permissions (%o); must be 0600 or stricter", sf, info.Mode().Perm())
		}
		data, err := os.ReadFile(sf)
		if err != nil {
			log.Fatalf("read secrets-file %s: %v", sf, err)
		}
		sources = append(sources, strings.ReplaceAll(string(data), "\n", ","))
	}
	for _, src := range sources {
		for _, part := range strings.Split(src, ",") {
			if p := strings.TrimSpace(part); p != "" {
				combined = append(combined, p)
			}
		}
	}

	parsed, err := parseSecrets(combined)
	if err != nil || len(parsed) == 0 {
		log.Fatalf("no valid secrets configured: %v", err)
	}

	s := &server{
		dcs: map[int]string{
			1: *dc1,
			2: *dc2,
			3: *dc3,
			4: *dc4,
			5: *dc5,
		},
		secrets:   parsed,
		replay:    newReplayCache(10000),
		statsFile: strings.TrimSpace(*statsPath),
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen %s: %v", *listen, err)
	}
	defer ln.Close()

	stopStats := make(chan struct{})
	if s.statsFile != "" {
		go s.statsLoop(stopStats)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		close(stopStats)
		_ = ln.Close()
	}()

	if *maxConns < 1 {
		log.Fatal("max-conns must be greater than zero")
	}
	sem := make(chan struct{}, *maxConns)
	log.Printf("fastamt listening on %s (secrets=%d max_conns=%d)", *listen, len(s.secrets), *maxConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		select {
		case sem <- struct{}{}:
			go func(c net.Conn) {
				defer func() { <-sem }()
				s.handle(c)
			}(conn)
		default:
			_ = conn.Close()
		}
	}
}

func parseSecrets(list []string) ([]secretEntry, error) {
	seen := make(map[string]struct{}, len(list))
	out := make([]secretEntry, 0, len(list))
	for _, raw := range list {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if raw == "" {
			continue
		}
		if _, ok := seen[raw]; ok {
			continue
		}
		seen[raw] = struct{}{}

		var e secretEntry
		e.raw = raw
		hexKey := raw
		switch {
		case strings.HasPrefix(raw, "ee") && len(raw) >= 34:
			e.isEE = true
			hexKey = raw[2:34]
			if len(raw) > 34 {
				db, err := hex.DecodeString(raw[34:])
				if err != nil || len(db) == 0 {
					log.Printf("skipping invalid ee secret domain hex: %v", err)
					continue
				}
				e.domain = string(db)
			}
		case strings.HasPrefix(raw, "dd") && len(raw) == 34:
			e.isDD = true
			hexKey = raw[2:34]
		case len(raw) == 32:
			hexKey = raw
		default:
			continue
		}
		b, err := hex.DecodeString(hexKey)
		if err != nil || len(b) != 16 {
			continue
		}
		copy(e.key[:], b)
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil, errors.New("empty secret list")
	}
	return out, nil
}

func (s *server) statsLoop(stop <-chan struct{}) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			s.writeStats()
			return
		case <-t.C:
			s.writeStats()
		}
	}
}

func (s *server) writeStats() {
	snap := statsSnapshot{
		Up:       s.up.Load(),
		Down:     s.down.Load(),
		Active:   s.active.Load(),
		LastSeen: s.lastSeen.Load(),
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return
	}
	tmp := s.statsFile + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, s.statsFile)
	}
}

func (s *server) handle(client net.Conn) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(15 * time.Second))

	var first [1]byte
	if _, err := io.ReadFull(client, first[:]); err != nil {
		return
	}

	var (
		cConn net.Conn = client
		sec   secretEntry
		hdr   [64]byte
	)

	if first[0] == tlsHandshake {
		matched, tlsConn, err := s.handshakeFakeTLS(client, first[0])
		if err != nil {
			return
		}
		sec = matched
		cConn = tlsConn
		if _, err := io.ReadFull(cConn, hdr[:]); err != nil {
			return
		}
	} else {
		hdr[0] = first[0]
		if _, err := io.ReadFull(client, hdr[1:]); err != nil {
			return
		}
	}

	// Strict secret verification (closes open raw proxy vulnerability)
	var (
		decClient cipher.Stream
		encClient cipher.Stream
		tag       uint32
		dc        int
		ok        bool
	)
	if sec.isEE {
		decClient, encClient, tag, dc, ok = tryDecryptHeader(hdr, sec.key)
	} else {
		for _, cand := range s.secrets {
			if d, e, tg, dNum, matched := tryDecryptHeader(hdr, cand.key); matched {
				decClient, encClient, tag, dc, ok = d, e, tg, dNum, true
				sec = cand
				break
			}
		}
	}
	if !ok {
		return
	}

	// Strict DC validation (preserve sign for media DCs, reject unknown)
	absDC := dc
	if absDC < 0 {
		absDC = -absDC
	}
	upAddr, exists := s.dcs[absDC]
	if !exists || upAddr == "" {
		return
	}

	upstream, err := net.DialTimeout("tcp", upAddr, 10*time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()

	// Build upstream obfuscated2 header preserving exact tag and signed DC
	upHdr, encUp, decUp, err := buildUpstreamHeader(tag, int16(dc))
	if err != nil {
		return
	}
	if _, err := upstream.Write(upHdr[:]); err != nil {
		return
	}

	if err := client.SetDeadline(time.Time{}); err != nil {
		log.Printf("clear client deadline: %v", err)
		return
	}
	if err := upstream.SetDeadline(time.Time{}); err != nil {
		log.Printf("clear upstream deadline: %v", err)
		return
	}

	s.active.Add(1)
	defer s.active.Add(-1)
	s.lastSeen.Store(time.Now().Unix())

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := s.pipe(upstream, cConn, decClient, encUp, true); errors.Is(err, io.EOF) {
			if cwErr := closeWrite(upstream); cwErr != nil {
				log.Printf("mtproto uplink CloseWrite error: %v", cwErr)
				_ = upstream.Close()
				_ = cConn.Close()
			}
		} else if err != nil {
			log.Printf("mtproto uplink error: %v", err)
			_ = upstream.Close()
			_ = cConn.Close()
		}
	}()
	go func() {
		defer wg.Done()
		if err := s.pipe(cConn, upstream, decUp, encClient, false); errors.Is(err, io.EOF) {
			if cwErr := closeWrite(cConn); cwErr != nil {
				log.Printf("mtproto downlink CloseWrite error: %v", cwErr)
				_ = upstream.Close()
				_ = cConn.Close()
			}
		} else if err != nil {
			log.Printf("mtproto downlink error: %v", err)
			_ = upstream.Close()
			_ = cConn.Close()
		}
	}()
	wg.Wait()
}

func writeFull(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if n > 0 {
			b = b[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func closeWrite(c net.Conn) error {
	if tc, ok := c.(*net.TCPConn); ok {
		return tc.CloseWrite()
	}
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.New("connection does not support CloseWrite")
}

func (s *server) pipe(dst, src net.Conn, dec, enc cipher.Stream, isUp bool) error {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			dec.XORKeyStream(chunk, chunk)
			enc.XORKeyStream(chunk, chunk)
			if werr := writeFull(dst, chunk); werr != nil {
				return werr
			}
			if isUp {
				s.up.Add(int64(n))
			} else {
				s.down.Add(int64(n))
			}
			s.lastSeen.Store(time.Now().Unix())
		}
		if err != nil {
			return err
		}
	}
}

func tryDecryptHeader(hdr [64]byte, secret [16]byte) (dec, enc cipher.Stream, tag uint32, dc int, ok bool) {
	var decKeySeed [48]byte
	copy(decKeySeed[:32], hdr[8:40])
	copy(decKeySeed[32:], secret[:])
	decKey := sha256.Sum256(decKeySeed[:])
	decIV := hdr[40:56]

	blkDec, err := aes.NewCipher(decKey[:])
	if err != nil {
		return nil, nil, 0, 0, false
	}
	dec = cipher.NewCTR(blkDec, decIV)

	var plain [64]byte
	dec.XORKeyStream(plain[:], hdr[:])

	tg := binary.LittleEndian.Uint32(plain[56:60])
	if tg != tagAbridged && tg != tagIntermed && tg != tagPadded {
		return nil, nil, 0, 0, false
	}
	// Preserve signed int16 DC (e.g. -2 for media)
	signedDC := int16(binary.LittleEndian.Uint16(plain[60:62]))

	var rev [48]byte
	for i := 0; i < 48; i++ {
		rev[i] = hdr[55-i]
	}
	var encKeySeed [48]byte
	copy(encKeySeed[:32], rev[:32])
	copy(encKeySeed[32:], secret[:])
	encKey := sha256.Sum256(encKeySeed[:])
	encIV := rev[32:48]

	blkEnc, err := aes.NewCipher(encKey[:])
	if err != nil {
		return nil, nil, 0, 0, false
	}
	enc = cipher.NewCTR(blkEnc, encIV)

	return dec, enc, tg, int(signedDC), true
}

func buildUpstreamHeader(tag uint32, dc int16) (hdr [64]byte, enc, dec cipher.Stream, err error) {
	for {
		if _, err = rand.Read(hdr[:]); err != nil {
			return hdr, nil, nil, err
		}
		if hdr[0] == 0xef {
			continue
		}
		break
	}
	var rev [48]byte
	for i := 0; i < 48; i++ {
		rev[i] = hdr[55-i]
	}
	blkEnc, err := aes.NewCipher(hdr[8:40])
	if err != nil {
		return hdr, nil, nil, err
	}
	enc = cipher.NewCTR(blkEnc, hdr[40:56])

	blkDec, err := aes.NewCipher(rev[:32])
	if err != nil {
		return hdr, nil, nil, err
	}
	dec = cipher.NewCTR(blkDec, rev[32:48])

	var plain [64]byte
	copy(plain[:], hdr[:])
	binary.LittleEndian.PutUint32(plain[56:60], tag)
	binary.LittleEndian.PutUint16(plain[60:62], uint16(dc))

	var encPlain [64]byte
	enc.XORKeyStream(encPlain[:], plain[:])
	copy(hdr[56:64], encPlain[56:64])
	return hdr, enc, dec, nil
}

// --- Fake-TLS (ee) ---

type tlsRecordConn struct {
	net.Conn
	rbuf []byte
}

func (c *tlsRecordConn) CloseWrite() error {
	if tc, ok := c.Conn.(*net.TCPConn); ok {
		return tc.CloseWrite()
	}
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.New("underlying connection does not support CloseWrite")
}

func (c *tlsRecordConn) Read(p []byte) (int, error) {
	for len(c.rbuf) == 0 {
		var hdr [5]byte
		if _, err := io.ReadFull(c.Conn, hdr[:]); err != nil {
			return 0, err
		}
		recLen := int(binary.BigEndian.Uint16(hdr[3:5]))
		if recLen > 16*1024+2048 {
			return 0, errors.New("tls record too large")
		}
		payload := make([]byte, recLen)
		if _, err := io.ReadFull(c.Conn, payload); err != nil {
			return 0, err
		}
		switch hdr[0] {
		case tlsCCS:
			continue
		case tlsAppData:
			c.rbuf = payload
		default:
			return 0, fmt.Errorf("unexpected tls record type: %d", hdr[0])
		}
	}
	n := copy(p, c.rbuf)
	c.rbuf = c.rbuf[n:]
	return n, nil
}

func (c *tlsRecordConn) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > 16384 {
			chunk = chunk[:16384]
		}
		rec := make([]byte, 5+len(chunk))
		rec[0] = tlsAppData
		rec[1] = 0x03
		rec[2] = 0x03
		binary.BigEndian.PutUint16(rec[3:5], uint16(len(chunk)))
		copy(rec[5:], chunk)
		if err := writeFull(c.Conn, rec); err != nil {
			return total, err
		}
		total += len(chunk)
		p = p[len(chunk):]
	}
	return total, nil
}

func (s *server) handshakeFakeTLS(conn net.Conn, firstByte byte) (secretEntry, net.Conn, error) {
	if firstByte != 0x16 {
		return secretEntry{}, nil, errors.New("expected tls handshake record")
	}
	var rest [4]byte
	if _, err := io.ReadFull(conn, rest[:]); err != nil {
		return secretEntry{}, nil, err
	}
	if rest[0] != 0x03 || rest[1] < 0x01 || rest[1] > 0x04 {
		return secretEntry{}, nil, errors.New("unsupported tls record version")
	}
	recLen := int(binary.BigEndian.Uint16(rest[2:4]))
	if recLen < 42 || recLen > 16384 {
		return secretEntry{}, nil, errors.New("invalid clienthello length")
	}
	payload := make([]byte, recLen)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return secretEntry{}, nil, err
	}
	fullRec := make([]byte, 5+recLen)
	fullRec[0] = firstByte
	copy(fullRec[1:5], rest[:])
	copy(fullRec[5:], payload)

	if len(fullRec) < 44 || fullRec[5] != 0x01 {
		return secretEntry{}, nil, errors.New("expected tls ClientHello handshake")
	}
	hsLen := int(fullRec[6])<<16 | int(fullRec[7])<<8 | int(fullRec[8])
	// Fake-TLS expects the entire ClientHello in a single TLS record.
	if hsLen+4 != recLen {
		return secretEntry{}, nil, errors.New("fragmented or mismatched ClientHello record length")
	}
	// Extract client random (offset 11..43) and session id
	clientRandom := fullRec[11:43]
	sessLen := int(fullRec[43])
	if 44+sessLen > len(fullRec) {
		return secretEntry{}, nil, errors.New("invalid session id")
	}
	sessID := fullRec[44 : 44+sessLen]

	// Verify HMAC-SHA256 digest against every ee secret
	zeroed := make([]byte, len(fullRec))
	copy(zeroed, fullRec)
	for i := 11; i < 43; i++ {
		zeroed[i] = 0
	}

	sni, valid := extractClientHelloSNI(fullRec)
	if !valid {
		return secretEntry{}, nil, errors.New("invalid ClientHello")
	}
	now := time.Now().Unix()

	var matched secretEntry
	var matchedTS int64
	found := false
	for _, cand := range s.secrets {
		if !cand.isEE {
			continue
		}
		mac := hmac.New(sha256.New, cand.key[:])
		mac.Write(zeroed)
		digest := mac.Sum(nil)
		// First 28 bytes must match; last 4 bytes are XOR'd little-endian Unix timestamp
		if !hmac.Equal(digest[:28], clientRandom[:28]) {
			continue
		}
		var tsBytes [4]byte
		for i := 0; i < 4; i++ {
			tsBytes[i] = clientRandom[28+i] ^ digest[28+i]
		}
		ts := int64(binary.LittleEndian.Uint32(tsBytes[:]))
		diff := now - ts
		if diff < 0 {
			diff = -diff
		}
		if diff > 120 {
			continue
		}
		if cand.domain != "" && !strings.EqualFold(cand.domain, sni) {
			continue
		}
		matched = cand
		matchedTS = ts
		found = true
		break
	}
	if !found {
		return secretEntry{}, nil, errors.New("no matching ee secret")
	}
	if s.replay != nil {
		var rk [32]byte
		copy(rk[:], clientRandom[:32])
		if s.replay.checkAndAdd(rk, time.Now(), time.Unix(matchedTS+121, 0)) {
			return secretEntry{}, nil, errors.New("replayed Fake-TLS ClientHello")
		}
	}

	// Build TLS 1.3 ServerHello with supported_versions extension + key_share placeholder
	var serverRand [32]byte
	// Supported versions extension (TLS 1.3 = 0x0304)
	ext := []byte{
		0x00, 0x2b, 0x00, 0x02, 0x03, 0x04, // supported_versions: TLS 1.3
	}
	var shBody bytes.Buffer
	shBody.Write([]byte{0x03, 0x03}) // legacy_version TLS 1.2
	shBody.Write(serverRand[:])      // random (filled with digest below)
	shBody.WriteByte(byte(len(sessID)))
	shBody.Write(sessID)
	shBody.Write([]byte{0x13, 0x01}) // TLS_AES_128_GCM_SHA256
	shBody.WriteByte(0x00)           // compression null
	_ = binary.Write(&shBody, binary.BigEndian, uint16(len(ext)))
	shBody.Write(ext)

	hs := make([]byte, 4+shBody.Len())
	hs[0] = 0x02 // ServerHello
	hs[1] = byte(shBody.Len() >> 16)
	hs[2] = byte(shBody.Len() >> 8)
	hs[3] = byte(shBody.Len())
	copy(hs[4:], shBody.Bytes())

	shRec := make([]byte, 5+len(hs))
	shRec[0] = tlsHandshake
	shRec[1] = 0x03
	shRec[2] = 0x03
	binary.BigEndian.PutUint16(shRec[3:5], uint16(len(hs)))
	copy(shRec[5:], hs)

	// Fake-TLS ServerHello digest = HMAC-SHA256(secret, clientRandom || serverHelloWithZeroRandom)
	ccsRec := []byte{tlsCCS, 0x03, 0x03, 0x00, 0x01, 0x01}
	appLen := 128
	appPayload := make([]byte, appLen)
	if _, err := rand.Read(appPayload); err != nil {
		return secretEntry{}, nil, fmt.Errorf("rand.Read app payload: %w", err)
	}
	appRec := make([]byte, 5+appLen)
	appRec[0] = tlsAppData
	appRec[1] = 0x03
	appRec[2] = 0x03
	binary.BigEndian.PutUint16(appRec[3:5], uint16(appLen))
	copy(appRec[5:], appPayload)

	mac := hmac.New(sha256.New, matched.key[:])
	mac.Write(clientRandom)
	mac.Write(shRec)
	mac.Write(ccsRec)
	mac.Write(appRec)
	digest := mac.Sum(nil)
	copy(shRec[11:43], digest)

	var out bytes.Buffer
	out.Write(shRec)
	out.Write(ccsRec)
	out.Write(appRec)
	if err := writeFull(conn, out.Bytes()); err != nil {
		return secretEntry{}, nil, err
	}

	return matched, &tlsRecordConn{Conn: conn}, nil
}

func isValidSNIHostname(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			valid := (c >= 'a' && c <= 'z') ||
				(c >= 'A' && c <= 'Z') ||
				(c >= '0' && c <= '9') ||
				c == '-'
			if !valid {
				return false
			}
		}
	}
	return true
}

// extractClientHelloSNI parses a single complete TLS ClientHello record.
// Contract: rec must contain exactly one full TLS Handshake record (no trailing/coalesced records).
func extractClientHelloSNI(rec []byte) (string, bool) {
	// TLS record header (5) + Handshake header (4) + version (2) + random (32) + sidLen (1)
	if len(rec) < 44 {
		return "", false
	}
	// 1. Validate TLS Record header length strictly
	if rec[0] != 0x16 {
		return "", false
	}
	recLen := int(binary.BigEndian.Uint16(rec[3:5]))
	if recLen != len(rec)-5 {
		return "", false
	}

	// 2. Validate Handshake header type (ClientHello=0x01) and 24-bit length strictly
	if rec[5] != 0x01 {
		return "", false
	}
	hsLen := int(rec[6])<<16 | int(rec[7])<<8 | int(rec[8])
	if hsLen != recLen-4 {
		return "", false
	}

	pos := 43
	sidLen := int(rec[pos])
	pos++
	if sidLen > 32 || pos+sidLen > len(rec) {
		return "", false
	}
	pos += sidLen

	if pos+2 > len(rec) {
		return "", false
	}
	csLen := int(binary.BigEndian.Uint16(rec[pos : pos+2]))
	pos += 2
	if csLen <= 0 || csLen%2 != 0 || pos+csLen > len(rec) {
		return "", false
	}
	pos += csLen

	if pos+1 > len(rec) {
		return "", false
	}
	compLen := int(rec[pos])
	pos++
	if compLen <= 0 || pos+compLen > len(rec) {
		return "", false
	}
	pos += compLen

	if pos+2 > len(rec) {
		return "", false
	}
	extLen := int(binary.BigEndian.Uint16(rec[pos : pos+2]))
	pos += 2
	// Strict: extensions block must end exactly at the end of the single ClientHello record
	if pos+extLen != len(rec) {
		return "", false
	}
	extEnd := pos + extLen

	var foundSNI string
	seenExts := make(map[uint16]struct{})
	seenHostName := false
	for pos < extEnd {
		if pos+4 > extEnd {
			return "", false
		}
		eType := binary.BigEndian.Uint16(rec[pos : pos+2])
		eLen := int(binary.BigEndian.Uint16(rec[pos+2 : pos+4]))
		pos += 4
		if pos+eLen > extEnd {
			return "", false
		}
		if _, dup := seenExts[eType]; dup {
			return "", false
		}
		seenExts[eType] = struct{}{}
		if eType == 0x0000 { // server_name
			if eLen < 2 {
				return "", false
			}
			listLen := int(binary.BigEndian.Uint16(rec[pos : pos+2]))
			if listLen == 0 || listLen+2 != eLen {
				return "", false
			}
			sniPos := pos + 2
			sniEnd := sniPos + listLen
			for sniPos < sniEnd {
				if sniPos+3 > sniEnd {
					return "", false
				}
				nameType := rec[sniPos]
				nameLen := int(binary.BigEndian.Uint16(rec[sniPos+1 : sniPos+3]))
				sniPos += 3
				if sniPos+nameLen > sniEnd {
					return "", false
				}
				if nameType == 0x00 {
					// RFC 6066: server_name_list must not contain duplicate host_name entries
					if seenHostName {
						return "", false
					}
					host := string(rec[sniPos : sniPos+nameLen])
					if !isValidSNIHostname(host) {
						return "", false
					}
					foundSNI = host
					seenHostName = true
				}
				sniPos += nameLen
			}
			if sniPos != sniEnd {
				return "", false
			}
		}
		pos += eLen
	}
	if pos != extEnd {
		return "", false
	}
	return foundSNI, true
}
