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
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func buildFakeTLSClientHello(t *testing.T, key [16]byte, sni string, ts uint32) []byte {
	t.Helper()
	var ext bytes.Buffer
	if sni != "" {
		// server_name extension (0x0000)
		name := []byte(sni)
		var list bytes.Buffer
		list.WriteByte(0x00) // host_name
		_ = binary.Write(&list, binary.BigEndian, uint16(len(name)))
		list.Write(name)

		_ = binary.Write(&ext, binary.BigEndian, uint16(0x0000))
		_ = binary.Write(&ext, binary.BigEndian, uint16(2+list.Len()))
		_ = binary.Write(&ext, binary.BigEndian, uint16(list.Len()))
		ext.Write(list.Bytes())
	}

	var body bytes.Buffer
	body.Write([]byte{0x03, 0x03})             // legacy_version TLS 1.2
	body.Write(make([]byte, 32))               // client_random placeholder (zeroed for HMAC)
	body.WriteByte(0x00)                       // session_id length = 0
	body.Write([]byte{0x00, 0x02, 0x13, 0x01}) // cipher_suites: TLS_AES_128_GCM_SHA256
	body.Write([]byte{0x01, 0x00})             // compression_methods: null
	_ = binary.Write(&body, binary.BigEndian, uint16(ext.Len()))
	body.Write(ext.Bytes())

	hs := make([]byte, 4+body.Len())
	hs[0] = 0x01 // ClientHello
	hs[1] = byte(body.Len() >> 16)
	hs[2] = byte(body.Len() >> 8)
	hs[3] = byte(body.Len())
	copy(hs[4:], body.Bytes())

	rec := make([]byte, 5+len(hs))
	rec[0] = tlsHandshake
	rec[1] = 0x03
	rec[2] = 0x01
	binary.BigEndian.PutUint16(rec[3:5], uint16(len(hs)))
	copy(rec[5:], hs)

	mac := hmac.New(sha256.New, key[:])
	mac.Write(rec)
	digest := mac.Sum(nil)

	var tsBytes [4]byte
	binary.LittleEndian.PutUint32(tsBytes[:], ts)
	copy(rec[11:39], digest[:28])
	for i := 0; i < 4; i++ {
		rec[39+i] = digest[28+i] ^ tsBytes[i]
	}
	return rec
}

func testServerWithEESecret(t *testing.T, rawKeyHex, domain string) (*server, [16]byte) {
	t.Helper()
	raw := "ee" + rawKeyHex
	if domain != "" {
		raw += hex.EncodeToString([]byte(domain))
	}
	parsed, err := parseSecrets([]string{raw})
	if err != nil || len(parsed) != 1 {
		t.Fatalf("parseSecrets failed: %v (len=%d)", err, len(parsed))
	}
	return &server{secrets: parsed}, parsed[0].key
}

func runHandshake(t *testing.T, s *server, ch []byte) error {
	t.Helper()
	cConn, sConn := net.Pipe()
	defer cConn.Close()
	defer sConn.Close()

	errCh := make(chan error, 1)
	go func() {
		_, tc, err := s.handshakeFakeTLS(sConn, ch[0])
		if tc != nil {
			_ = tc.Close()
		}
		errCh <- err
	}()

	// Write ClientHello in background and drain ServerHello
	go func() {
		_, _ = cConn.Write(ch[1:])
		_, _ = io.Copy(io.Discard, cConn)
	}()

	return <-errCh
}

func TestFakeTLS_SNIMatchAndMismatch(t *testing.T) {
	s, key := testServerWithEESecret(t, "00112233445566778899aabbccddeeff", "example.com")
	now := uint32(time.Now().Unix())

	// 1. Matching SNI -> pass
	if err := runHandshake(t, s, buildFakeTLSClientHello(t, key, "example.com", now)); err != nil {
		t.Fatalf("expected matching SNI to pass, got: %v", err)
	}
	// 2. Wrong SNI -> reject
	if err := runHandshake(t, s, buildFakeTLSClientHello(t, key, "evil.com", now)); err == nil {
		t.Fatalf("expected mismatched SNI to be rejected")
	}
	// 3. Missing SNI when domain is configured -> reject
	if err := runHandshake(t, s, buildFakeTLSClientHello(t, key, "", now)); err == nil {
		t.Fatalf("expected missing SNI to be rejected when cand.domain is set")
	}
}

func TestFakeTLS_TimestampValidation(t *testing.T) {
	s, key := testServerWithEESecret(t, "00112233445566778899aabbccddeeff", "example.com")
	now := time.Now().Unix()

	// Valid timestamp
	if err := runHandshake(t, s, buildFakeTLSClientHello(t, key, "example.com", uint32(now))); err != nil {
		t.Fatalf("expected current timestamp to pass, got: %v", err)
	}
	// Expired timestamp (-300s)
	if err := runHandshake(t, s, buildFakeTLSClientHello(t, key, "example.com", uint32(now-300))); err == nil {
		t.Fatalf("expected expired timestamp to be rejected")
	}
	// Future timestamp (+300s)
	if err := runHandshake(t, s, buildFakeTLSClientHello(t, key, "example.com", uint32(now+300))); err == nil {
		t.Fatalf("expected future timestamp to be rejected")
	}
}

type mockCloseWriteConn struct {
	net.Conn
	called bool
}

func (m *mockCloseWriteConn) CloseWrite() error {
	m.called = true
	return nil
}

func TestTLSRecordConn_CloseWrite(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	mc := &mockCloseWriteConn{Conn: c1}
	trc := &tlsRecordConn{Conn: mc}
	if err := trc.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite returned error: %v", err)
	}
	if !mc.called {
		t.Fatalf("expected tlsRecordConn.CloseWrite to delegate to underlying conn")
	}
}

func TestParseSecrets_RejectsInvalidEEDomainHex(t *testing.T) {
	_, err := parseSecrets([]string{"ee00112233445566778899aabbccddeeffzzzz"})
	if err == nil {
		t.Fatalf("expected invalid ee domain hex to be rejected")
	}
	// Valid ee without domain must still be accepted
	got, err := parseSecrets([]string{"ee00112233445566778899aabbccddeeff"})
	if err != nil || len(got) != 1 {
		t.Fatalf("expected ee without domain to be accepted, got err=%v len=%d", err, len(got))
	}
}

func buildClientObfuscatedHeader(t *testing.T, secret [16]byte, tag uint32, dc int16) (hdr [64]byte, enc, dec cipher.Stream) {
	t.Helper()
	if _, err := rand.Read(hdr[:]); err != nil {
		t.Fatalf("rand.Read hdr: %v", err)
	}
	if hdr[0] == 0xef {
		hdr[0] = 0xee
	}

	var encSeed [48]byte
	copy(encSeed[:32], hdr[8:40])
	copy(encSeed[32:], secret[:])
	encKey := sha256.Sum256(encSeed[:])
	blkEnc, err := aes.NewCipher(encKey[:])
	if err != nil {
		t.Fatalf("aes enc: %v", err)
	}
	enc = cipher.NewCTR(blkEnc, hdr[40:56])

	var rev [48]byte
	for i := 0; i < 48; i++ {
		rev[i] = hdr[55-i]
	}
	var decSeed [48]byte
	copy(decSeed[:32], rev[:32])
	copy(decSeed[32:], secret[:])
	decKey := sha256.Sum256(decSeed[:])
	blkDec, err := aes.NewCipher(decKey[:])
	if err != nil {
		t.Fatalf("aes dec: %v", err)
	}
	dec = cipher.NewCTR(blkDec, rev[32:48])

	var plain [64]byte
	copy(plain[:], hdr[:])
	binary.LittleEndian.PutUint32(plain[56:60], tag)
	binary.LittleEndian.PutUint16(plain[60:62], uint16(dc))

	var encPlain [64]byte
	enc.XORKeyStream(encPlain[:], plain[:])
	copy(hdr[56:64], encPlain[56:64])
	return hdr, enc, dec
}

func TestIntegration_RealTCPHalfClose(t *testing.T) {
	const (
		clientMsg = "CLIENT_PAYLOAD_BEFORE_EOF"
		serverMsg = "UPSTREAM_REPLY_AFTER_EOF"
		rawKeyHex = "00112233445566778899aabbccddeeff"
	)

	// 1. Mock upstream simulating Telegram DC2
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upLn.Close()

	upDone := make(chan error, 1)
	go func() {
		conn, err := upLn.Accept()
		if err != nil {
			upDone <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		// Read 64-byte obfuscated2 header from fastamt
		var uhdr [64]byte
		if _, err := io.ReadFull(conn, uhdr[:]); err != nil {
			upDone <- err
			return
		}
		// Upstream derives dec from uhdr[8:40]/uhdr[40:56] and enc from reversed uhdr[55:7]
		blkDec, err := aes.NewCipher(uhdr[8:40])
		if err != nil {
			upDone <- err
			return
		}
		uDec := cipher.NewCTR(blkDec, uhdr[40:56])

		var rev [48]byte
		for i := 0; i < 48; i++ {
			rev[i] = uhdr[55-i]
		}
		blkEnc, err := aes.NewCipher(rev[:32])
		if err != nil {
			upDone <- err
			return
		}
		uEnc := cipher.NewCTR(blkEnc, rev[32:48])

		var plain [64]byte
		uDec.XORKeyStream(plain[:], uhdr[:])
		gotTag := binary.LittleEndian.Uint32(plain[56:60])
		gotDC := int16(binary.LittleEndian.Uint16(plain[60:62]))
		if gotTag != tagPadded || gotDC != 2 {
			t.Logf("upstream header mismatch: gotTag=0x%x gotDC=%d", gotTag, gotDC)
			upDone <- io.ErrUnexpectedEOF
			return
		}

		// Read until client half-close EOF
		encIn, err := io.ReadAll(conn)
		if err != nil {
			upDone <- err
			return
		}
		gotIn := make([]byte, len(encIn))
		uDec.XORKeyStream(gotIn, encIn)
		if string(gotIn) != clientMsg {
			t.Logf("upstream payload mismatch: got %q (len=%d)", string(gotIn), len(gotIn))
			upDone <- io.ErrUnexpectedEOF
			return
		}

		// Reply ONLY AFTER receiving EOF from client's CloseWrite()
		reply := []byte(serverMsg)
		encReply := make([]byte, len(reply))
		uEnc.XORKeyStream(encReply, reply)
		if err := writeFull(conn, encReply); err != nil {
			upDone <- err
			return
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		upDone <- nil
	}()

	// 2. Start fastamt listener pointing DC2 to mock upstream
	parsed, err := parseSecrets([]string{"dd" + rawKeyHex})
	if err != nil {
		t.Fatalf("parseSecrets: %v", err)
	}
	s := &server{
		dcs:     map[int]string{2: upLn.Addr().String()},
		secrets: parsed,
	}
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	defer proxyLn.Close()

	go func() {
		conn, err := proxyLn.Accept()
		if err == nil {
			s.handle(conn)
		}
	}()

	// 3. Real TCP client connects, sends valid obfuscated2 header + encrypted payload, then half-closes
	client, err := net.DialTimeout("tcp", proxyLn.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))

	hdr, cEnc, cDec := buildClientObfuscatedHeader(t, parsed[0].key, tagPadded, 2)
	if err := writeFull(client, hdr[:]); err != nil {
		t.Fatalf("write client hdr: %v", err)
	}
	encPayload := make([]byte, len(clientMsg))
	cEnc.XORKeyStream(encPayload, []byte(clientMsg))
	if err := writeFull(client, encPayload); err != nil {
		t.Fatalf("write client payload: %v", err)
	}
	tc, ok := client.(*net.TCPConn)
	if !ok {
		t.Fatalf("expected *net.TCPConn")
	}
	if err := tc.CloseWrite(); err != nil {
		t.Fatalf("client CloseWrite: %v", err)
	}

	// 4. Client MUST receive exact UPSTREAM_REPLY_AFTER_EOF; timeout is a FAIL
	encResp, err := io.ReadAll(client)
	if err != nil {
		select {
		case uerr := <-upDone:
			t.Fatalf("client read response failed: %v (upstream err: %v)", err, uerr)
		default:
			t.Fatalf("client read response failed: %v (upstream still running)", err)
		}
	}
	resp := make([]byte, len(encResp))
	cDec.XORKeyStream(resp, encResp)
	if string(resp) != serverMsg {
		t.Fatalf("expected %q after half-close, got %q", serverMsg, string(resp))
	}

	// 5. Upstream goroutine MUST finish cleanly without error
	select {
	case uerr := <-upDone:
		if uerr != nil {
			t.Fatalf("upstream failed: %v", uerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for upstream goroutine")
	}

	if s.up.Load() != int64(len(clientMsg)) || s.down.Load() != int64(len(serverMsg)) {
		t.Fatalf("unexpected stats: up=%d down=%d (want up=%d down=%d)",
			s.up.Load(), s.down.Load(), len(clientMsg), len(serverMsg))
	}
}

func TestTLSRecordConn_CloseWriteUnsupported(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	trc := &tlsRecordConn{Conn: c1}
	if err := trc.CloseWrite(); err == nil {
		t.Fatalf("expected error when underlying conn does not support CloseWrite")
	}
}

func TestIntegration_FakeTLS_RealTCPHalfClose(t *testing.T) {
	const (
		clientMsg = "EE_CLIENT_PAYLOAD_BEFORE_EOF"
		serverMsg = "EE_UPSTREAM_REPLY_AFTER_EOF"
		rawKeyHex = "00112233445566778899aabbccddeeff"
		domain    = "example.com"
	)

	// 1. Mock upstream DC2
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upLn.Close()

	upDone := make(chan error, 1)
	go func() {
		conn, err := upLn.Accept()
		if err != nil {
			upDone <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		var uhdr [64]byte
		if _, err := io.ReadFull(conn, uhdr[:]); err != nil {
			upDone <- err
			return
		}
		blkDec, _ := aes.NewCipher(uhdr[8:40])
		uDec := cipher.NewCTR(blkDec, uhdr[40:56])
		var rev [48]byte
		for i := 0; i < 48; i++ {
			rev[i] = uhdr[55-i]
		}
		blkEnc, _ := aes.NewCipher(rev[:32])
		uEnc := cipher.NewCTR(blkEnc, rev[32:48])

		var plain [64]byte
		uDec.XORKeyStream(plain[:], uhdr[:])
		if binary.LittleEndian.Uint32(plain[56:60]) != tagPadded || int16(binary.LittleEndian.Uint16(plain[60:62])) != 2 {
			upDone <- io.ErrUnexpectedEOF
			return
		}

		encIn, err := io.ReadAll(conn)
		if err != nil {
			upDone <- err
			return
		}
		gotIn := make([]byte, len(encIn))
		uDec.XORKeyStream(gotIn, encIn)
		if string(gotIn) != clientMsg {
			upDone <- io.ErrUnexpectedEOF
			return
		}

		encReply := make([]byte, len(serverMsg))
		uEnc.XORKeyStream(encReply, []byte(serverMsg))
		if err := writeFull(conn, encReply); err != nil {
			upDone <- err
			return
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		upDone <- nil
	}()

	// 2. Start fastamt with ee secret
	s, key := testServerWithEESecret(t, rawKeyHex, domain)
	s.dcs = map[int]string{2: upLn.Addr().String()}
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	defer proxyLn.Close()

	go func() {
		conn, err := proxyLn.Accept()
		if err == nil {
			s.handle(conn)
		}
	}()

	// 3. Real TCP Fake-TLS client
	client, err := net.DialTimeout("tcp", proxyLn.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))

	ch := buildFakeTLSClientHello(t, key, domain, uint32(time.Now().Unix()))
	if err := writeFull(client, ch); err != nil {
		t.Fatalf("write ClientHello: %v", err)
	}

	// Read ServerHello + CCS + AppData from fastamt
	for i := 0; i < 3; i++ {
		var rh [5]byte
		if _, err := io.ReadFull(client, rh[:]); err != nil {
			t.Fatalf("read TLS response record %d header: %v", i, err)
		}
		rlen := int(binary.BigEndian.Uint16(rh[3:5]))
		if _, err := io.CopyN(io.Discard, client, int64(rlen)); err != nil {
			t.Fatalf("read TLS response record %d body: %v", i, err)
		}
	}

	// Send obfuscated2 header + encrypted payload inside TLS AppData records
	trc := &tlsRecordConn{Conn: client}
	hdr, cEnc, cDec := buildClientObfuscatedHeader(t, key, tagPadded, 2)
	if err := writeFull(trc, hdr[:]); err != nil {
		t.Fatalf("write obfuscated header: %v", err)
	}
	encPayload := make([]byte, len(clientMsg))
	cEnc.XORKeyStream(encPayload, []byte(clientMsg))
	if err := writeFull(trc, encPayload); err != nil {
		t.Fatalf("write encrypted payload: %v", err)
	}
	if err := trc.CloseWrite(); err != nil {
		t.Fatalf("client TLS CloseWrite: %v", err)
	}

	// Read exact reply after half-close
	encResp, err := io.ReadAll(trc)
	if err != nil {
		t.Fatalf("client read TLS reply: %v", err)
	}
	resp := make([]byte, len(encResp))
	cDec.XORKeyStream(resp, encResp)
	if string(resp) != serverMsg {
		t.Fatalf("expected %q, got %q", serverMsg, string(resp))
	}

	select {
	case uerr := <-upDone:
		if uerr != nil {
			t.Fatalf("upstream failed: %v", uerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for upstream")
	}
}

func TestIntegration_LongLivedConnection(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping >15s deadline test in -short mode")
	}
	const (
		pingMsg   = "PING_AFTER_16S"
		rawKeyHex = "00112233445566778899aabbccddeeff"
	)

	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	defer upLn.Close()

	go func() {
		conn, err := upLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var uhdr [64]byte
		if _, err := io.ReadFull(conn, uhdr[:]); err != nil {
			return
		}
		blkDec, _ := aes.NewCipher(uhdr[8:40])
		uDec := cipher.NewCTR(blkDec, uhdr[40:56])
		var rev [48]byte
		for i := 0; i < 48; i++ {
			rev[i] = uhdr[55-i]
		}
		blkEnc, _ := aes.NewCipher(rev[:32])
		uEnc := cipher.NewCTR(blkEnc, rev[32:48])
		var plain [64]byte
		uDec.XORKeyStream(plain[:], uhdr[:])

		// Echo back whatever arrives after 16 seconds
		buf := make([]byte, len(pingMsg))
		if _, err := io.ReadFull(conn, buf); err != nil {
			return
		}
		uDec.XORKeyStream(buf, buf)
		uEnc.XORKeyStream(buf, buf)
		_ = writeFull(conn, buf)
	}()

	parsed, _ := parseSecrets([]string{"dd" + rawKeyHex})
	s := &server{dcs: map[int]string{2: upLn.Addr().String()}, secrets: parsed}
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	defer proxyLn.Close()
	go func() {
		conn, err := proxyLn.Accept()
		if err == nil {
			s.handle(conn)
		}
	}()

	client, err := net.DialTimeout("tcp", proxyLn.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer client.Close()

	hdr, cEnc, cDec := buildClientObfuscatedHeader(t, parsed[0].key, tagPadded, 2)
	if err := writeFull(client, hdr[:]); err != nil {
		t.Fatalf("write hdr: %v", err)
	}

	// Wait past the 15s handshake deadline
	time.Sleep(16 * time.Second)

	encPing := make([]byte, len(pingMsg))
	cEnc.XORKeyStream(encPing, []byte(pingMsg))
	if err := writeFull(client, encPing); err != nil {
		t.Fatalf("write after 16s failed (deadline not cleared?): %v", err)
	}
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	encEcho := make([]byte, len(pingMsg))
	if _, err := io.ReadFull(client, encEcho); err != nil {
		t.Fatalf("read echo after 16s failed: %v", err)
	}
	cDec.XORKeyStream(encEcho, encEcho)
	if string(encEcho) != pingMsg {
		t.Fatalf("expected %q, got %q", pingMsg, string(encEcho))
	}
}

func TestExtractClientHelloSNI_StrictBounds(t *testing.T) {
	// Truncated header
	if got, ok := extractClientHelloSNI([]byte{0x16, 0x03, 0x01}); ok || got != "" {
		t.Fatalf("expected empty for truncated record, got %q", got)
	}

	// Valid ClientHello must return exact domain
	key := [16]byte{1, 2, 3}
	valid := buildFakeTLSClientHello(t, key, "example.com", uint32(time.Now().Unix()))
	if got, ok := extractClientHelloSNI(valid); !ok || got != "example.com" {
		t.Fatalf("expected example.com, got %q", got)
	}

	// Corrupt/truncate the last 2 bytes of the valid ClientHello (incomplete SNI extension)
	if got, ok := extractClientHelloSNI(valid[:len(valid)-2]); ok || got != "" {
		t.Fatalf("expected empty for truncated SNI extension, got %q", got)
	}
}

func TestNewReplayCache_InvalidCapacity(t *testing.T) {
	for _, capacity := range []int{0, -1, -100} {
		rc := newReplayCache(capacity)

		if rc.maxSize != 1 {
			t.Errorf("newReplayCache(%d): expected maxSize=1, got %d", capacity, rc.maxSize)
		}
		if rc.entries == nil {
			t.Errorf("newReplayCache(%d): entries map is nil", capacity)
		}

		var key [32]byte
		key[0] = byte(capacity)

		now := time.Now()
		if rc.checkAndAdd(key, now, now.Add(time.Minute)) {
			t.Errorf("newReplayCache(%d): first insertion should succeed", capacity)
		}
	}
}

func TestHandshakeFakeTLS_RejectsInvalidFirstByte(t *testing.T) {
	client, serverConn := net.Pipe()
	defer client.Close()
	defer serverConn.Close()

	var s server

	_, returnedConn, err := s.handshakeFakeTLS(serverConn, 0x17)
	if err == nil {
		t.Fatal("expected invalid first byte to be rejected")
	}
	if !strings.Contains(err.Error(), "expected tls handshake record") {
		t.Fatalf("unexpected error: %v", err)
	}
	if returnedConn != nil {
		t.Fatal("expected returned connection to be nil")
	}
}

func TestExtractClientHelloSNI_ValidWithoutSNI(t *testing.T) {
	valid := buildRawClientHelloForTest(nil)

	got, ok := extractClientHelloSNI(valid)
	if !ok {
		t.Fatal("expected ClientHello without SNI to be valid")
	}
	if got != "" {
		t.Fatalf("expected empty SNI, got %q", got)
	}

	malformed := append([]byte(nil), valid...)
	malformed = malformed[:len(malformed)-1]

	got, ok = extractClientHelloSNI(malformed)
	if ok {
		t.Fatal("expected malformed ClientHello to be rejected")
	}
	if got != "" {
		t.Fatalf("expected empty SNI for malformed input, got %q", got)
	}
}

func TestReplayCache_ReplayTTLAndCap(t *testing.T) {
	now := time.Unix(1700000000, 0)
	rc := newReplayCache(2)

	var k1, k2, k3 [32]byte
	k1[0], k2[0], k3[0] = 1, 2, 3

	// k1 carries a past timestamp (-100s) -> expires at now + 21s
	expPast := now.Add(21 * time.Second)
	if rc.checkAndAdd(k1, now, expPast) {
		t.Fatalf("expected k1 to be allowed on first sight")
	}
	if !rc.checkAndAdd(k1, now.Add(10*time.Second), expPast) {
		t.Fatalf("expected k1 to be rejected as replay before expiry")
	}

	// k2 carries a future timestamp (+120s) -> expires at now + 241s
	expFuture := now.Add(241 * time.Second)
	if rc.checkAndAdd(k2, now, expFuture) {
		t.Fatalf("expected k2 to be allowed")
	}

	// Both active at now + 10s -> cache full, k3 rejected
	if !rc.checkAndAdd(k3, now.Add(10*time.Second), expFuture) {
		t.Fatalf("expected k3 to be rejected when cache is at hard cap")
	}

	// At now + 22s, k1 has expired (pruned automatically) while k2 is still active
	if rc.checkAndAdd(k3, now.Add(22*time.Second), expFuture) {
		t.Fatalf("expected k3 to be allowed after k1 expired")
	}
	if !rc.checkAndAdd(k2, now.Add(22*time.Second), expFuture) {
		t.Fatalf("expected k2 to still be rejected as replay")
	}
}

func TestHandshakeFakeTLS_RejectsReplay(t *testing.T) {
	s, key := testServerWithEESecret(t, "00112233445566778899aabbccddeeff", "example.com")
	s.replay = newReplayCache(100)

	ch := buildFakeTLSClientHello(t, key, "example.com", uint32(time.Now().Unix()))

	// First handshake with this ClientHello must succeed
	c1, s1 := net.Pipe()
	defer c1.Close()
	defer s1.Close()
	go func() {
		_, _ = c1.Write(ch[1:])
		// Drain ServerHello + CCS + AppData from fastamt
		_, _ = io.Copy(io.Discard, c1)
	}()
	if _, _, err := s.handshakeFakeTLS(s1, ch[0]); err != nil {
		t.Fatalf("expected first Fake-TLS handshake to succeed, got: %v", err)
	}
	_ = s1.Close()

	// Exact same ClientHello replayed immediately must be rejected
	c2, s2 := net.Pipe()
	defer c2.Close()
	defer s2.Close()
	go func() {
		_, _ = c2.Write(ch[1:])
	}()
	if _, _, err := s.handshakeFakeTLS(s2, ch[0]); err == nil || !strings.Contains(err.Error(), "replayed") {
		t.Fatalf("expected replay rejection error, got: %v", err)
	}
}

func TestExtractClientHelloSNI_EdgeCases(t *testing.T) {
	key := [16]byte{1, 2, 3}
	valid := buildFakeTLSClientHello(t, key, "example.com", uint32(time.Now().Unix()))

	// 1. Record length mismatch (declared larger than actual data)
	recMismatch := append([]byte(nil), valid...)
	binary.BigEndian.PutUint16(recMismatch[3:5], uint16(len(recMismatch)-5+4))
	if got, ok := extractClientHelloSNI(recMismatch); ok || got != "" {
		t.Fatalf("expected empty for record length mismatch, got %q", got)
	}

	// 2. Handshake length mismatch
	hsMismatch := append([]byte(nil), valid...)
	hsMismatch[8]++
	if got, ok := extractClientHelloSNI(hsMismatch); ok || got != "" {
		t.Fatalf("expected empty for handshake length mismatch, got %q", got)
	}

	// 3. Trailing 1-3 extra bytes inside extensions block
	extraExtBytes := append([]byte(nil), valid...)
	extraExtBytes = append(extraExtBytes, 0xaa, 0xbb)
	binary.BigEndian.PutUint16(extraExtBytes[3:5], uint16(len(extraExtBytes)-5))
	hsLen := len(extraExtBytes) - 9
	extraExtBytes[6], extraExtBytes[7], extraExtBytes[8] = byte(hsLen>>16), byte(hsLen>>8), byte(hsLen)
	if got, ok := extractClientHelloSNI(extraExtBytes); ok || got != "" {
		t.Fatalf("expected empty for trailing bytes after extensions, got %q", got)
	}

	// Helper to build a raw ClientHello with custom extensions
	buildRawCH := func(exts []byte) []byte {
		var body []byte
		body = append(body, 0x03, 0x03)             // TLS 1.2 legacy version
		body = append(body, make([]byte, 32)...)    // client random
		body = append(body, 0x00)                   // sidLen = 0
		body = append(body, 0x00, 0x02, 0x13, 0x01) // 1 cipher suite
		body = append(body, 0x01, 0x00)             // 1 compression method
		var extLen [2]byte
		binary.BigEndian.PutUint16(extLen[:], uint16(len(exts)))
		body = append(body, extLen[:]...)
		body = append(body, exts...)

		var hs []byte
		hs = append(hs, 0x01, byte(len(body)>>16), byte(len(body)>>8), byte(len(body)))
		hs = append(hs, body...)

		var rec []byte
		rec = append(rec, 0x16, 0x03, 0x01, byte(len(hs)>>8), byte(len(hs)))
		rec = append(rec, hs...)
		return rec
	}

	// 4. SNI listLen larger than extension length
	sniExtListTooBig := []byte{0x00, 0x00, 0x00, 0x06, 0x00, 0x08, 0x00, 0x00, 0x01, 'a'}
	if got, ok := extractClientHelloSNI(buildRawCH(sniExtListTooBig)); ok || got != "" {
		t.Fatalf("expected empty for listLen > eLen, got %q", got)
	}

	// 5. SNI listLen smaller than extension length (trailing garbage inside SNI ext)
	sniExtListTooSmall := []byte{0x00, 0x00, 0x00, 0x08, 0x00, 0x04, 0x00, 0x00, 0x01, 'a', 0xde, 0xad}
	if got, ok := extractClientHelloSNI(buildRawCH(sniExtListTooSmall)); ok || got != "" {
		t.Fatalf("expected empty for listLen+2 < eLen, got %q", got)
	}

	// 6. SNI with empty hostname
	sniEmpty := []byte{0x00, 0x00, 0x00, 0x05, 0x00, 0x03, 0x00, 0x00, 0x00}
	if got, ok := extractClientHelloSNI(buildRawCH(sniEmpty)); ok || got != "" {
		t.Fatalf("expected empty for empty SNI hostname, got %q", got)
	}

	// 7. Multiple extensions (dummy extension before + after valid SNI)
	var multiExts []byte
	multiExts = append(multiExts, 0x00, 0x17, 0x00, 0x00) // extended_master_secret
	host := "sub.example.com"
	sniPayload := append([]byte{0x00, byte(len(host) >> 8), byte(len(host))}, []byte(host)...)
	var sniHdr [6]byte
	binary.BigEndian.PutUint16(sniHdr[0:2], 0x0000)
	binary.BigEndian.PutUint16(sniHdr[2:4], uint16(len(sniPayload)+2))
	binary.BigEndian.PutUint16(sniHdr[4:6], uint16(len(sniPayload)))
	multiExts = append(multiExts, sniHdr[:]...)
	multiExts = append(multiExts, sniPayload...)
	multiExts = append(multiExts, 0x00, 0x0d, 0x00, 0x02, 0x00, 0x00) // dummy trailing ext
	if got, ok := extractClientHelloSNI(buildRawCH(multiExts)); !ok || got != host {
		t.Fatalf("expected %q from multi-extension ClientHello, got %q", host, got)
	}
}

func buildRawClientHelloForTest(exts []byte) []byte {
	var body []byte
	body = append(body, 0x03, 0x03)             // TLS 1.2 legacy version
	body = append(body, make([]byte, 32)...)    // client random
	body = append(body, 0x00)                   // sidLen = 0
	body = append(body, 0x00, 0x02, 0x13, 0x01) // 1 cipher suite
	body = append(body, 0x01, 0x00)             // 1 compression method
	var extLen [2]byte
	binary.BigEndian.PutUint16(extLen[:], uint16(len(exts)))
	body = append(body, extLen[:]...)
	body = append(body, exts...)

	var hs []byte
	hs = append(hs, 0x01, byte(len(body)>>16), byte(len(body)>>8), byte(len(body)))
	hs = append(hs, body...)

	var rec []byte
	rec = append(rec, 0x16, 0x03, 0x01, byte(len(hs)>>8), byte(len(hs)))
	rec = append(rec, hs...)
	return rec
}

func TestExtractClientHelloSNI_DuplicateAndInvalidHostname(t *testing.T) {
	makeSNIExt := func(entries ...string) []byte {
		var list []byte
		for _, host := range entries {
			list = append(list, 0x00, byte(len(host)>>8), byte(len(host)))
			list = append(list, []byte(host)...)
		}
		var ext []byte
		ext = append(ext, 0x00, 0x00)
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(list)+2))
		ext = append(ext, l[:]...)
		binary.BigEndian.PutUint16(l[:], uint16(len(list)))
		ext = append(ext, l[:]...)
		ext = append(ext, list...)
		return ext
	}

	// Duplicate host_name entries must be rejected
	if got, ok := extractClientHelloSNI(buildRawClientHelloForTest(makeSNIExt("a.example.com", "b.example.com"))); ok || got != "" {
		t.Fatalf("expected empty for duplicate host_name entries, got %q", got)
	}

	// Invalid hostnames (null byte, space, double dot, leading dot)
	for _, bad := range []string{"bad\x00.com", "bad host.com", "bad..com", ".example.com", "example.com."} {
		if got, ok := extractClientHelloSNI(buildRawClientHelloForTest(makeSNIExt(bad))); ok || got != "" {
			t.Fatalf("expected empty for invalid hostname %q, got %q", bad, got)
		}
	}
}

func FuzzExtractClientHelloSNI(f *testing.F) {
	host := "example.com"
	list := append([]byte{0x00, byte(len(host) >> 8), byte(len(host))}, []byte(host)...)
	var validExt []byte
	validExt = append(validExt, 0x00, 0x00)
	var l [2]byte
	binary.BigEndian.PutUint16(l[:], uint16(len(list)+2))
	validExt = append(validExt, l[:]...)
	binary.BigEndian.PutUint16(l[:], uint16(len(list)))
	validExt = append(validExt, l[:]...)
	validExt = append(validExt, list...)

	f.Add(buildRawClientHelloForTest(validExt))
	f.Add([]byte{})
	f.Add([]byte{0x16, 0x03, 0x01})
	f.Add(make([]byte, 128))

	f.Fuzz(func(t *testing.T, data []byte) {
		got, _ := extractClientHelloSNI(data)
		if got != "" && !isValidSNIHostname(got) {
			t.Fatalf("parser returned invalid hostname: %q", got)
		}
	})
}

func TestExtractClientHelloSNI_LabelRulesAndDuplicateExt(t *testing.T) {
	makeSNIExt := func(host string) []byte {
		list := append([]byte{0x00, byte(len(host) >> 8), byte(len(host))}, []byte(host)...)
		var ext []byte
		ext = append(ext, 0x00, 0x00)
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(list)+2))
		ext = append(ext, l[:]...)
		binary.BigEndian.PutUint16(l[:], uint16(len(list)))
		ext = append(ext, l[:]...)
		ext = append(ext, list...)
		return ext
	}

	// Leading/trailing hyphen and >63-char label must be rejected
	longLabel := strings.Repeat("a", 64) + ".com"
	for _, bad := range []string{"-bad.example.com", "bad-.example.com", longLabel} {
		if got, ok := extractClientHelloSNI(buildRawClientHelloForTest(makeSNIExt(bad))); ok || got != "" {
			t.Fatalf("expected empty for invalid label hostname %q, got %q", bad, got)
		}
	}

	// Valid 63-char label must be accepted
	valid63 := strings.Repeat("a", 63) + ".com"
	if got, ok := extractClientHelloSNI(buildRawClientHelloForTest(makeSNIExt(valid63))); !ok || got != valid63 {
		t.Fatalf("expected %q for valid 63-char label, got %q", valid63, got)
	}

	// Two server_name extensions (first empty, second valid) must be rejected
	emptySNIExt := []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00}
	dupExts := append(emptySNIExt, makeSNIExt("example.com")...)
	if got, ok := extractClientHelloSNI(buildRawClientHelloForTest(dupExts)); ok || got != "" {
		t.Fatalf("expected empty for duplicate server_name extensions, got %q", got)
	}
}

func TestExtractClientHelloSNI_TLSProtocolRules(t *testing.T) {
	buildCustom := func(sidLen int, cs []byte, comp []byte, exts []byte) []byte {
		var body []byte
		body = append(body, 0x03, 0x03)
		body = append(body, make([]byte, 32)...)
		body = append(body, byte(sidLen))
		body = append(body, make([]byte, sidLen)...)
		var csLen [2]byte
		binary.BigEndian.PutUint16(csLen[:], uint16(len(cs)))
		body = append(body, csLen[:]...)
		body = append(body, cs...)
		body = append(body, byte(len(comp)))
		body = append(body, comp...)
		var extLen [2]byte
		binary.BigEndian.PutUint16(extLen[:], uint16(len(exts)))
		body = append(body, extLen[:]...)
		body = append(body, exts...)

		var hs []byte
		hs = append(hs, 0x01, byte(len(body)>>16), byte(len(body)>>8), byte(len(body)))
		hs = append(hs, body...)

		var rec []byte
		rec = append(rec, 0x16, 0x03, 0x01, byte(len(hs)>>8), byte(len(hs)))
		rec = append(rec, hs...)
		return rec
	}

	validCS := []byte{0x13, 0x01}
	validComp := []byte{0x00}
	validSNI := []byte{0x00, 0x00, 0x00, 0x06, 0x00, 0x04, 0x00, 0x00, 0x01, 'a'}

	// 1. Session ID > 32 bytes must be rejected
	if got, ok := extractClientHelloSNI(buildCustom(33, validCS, validComp, validSNI)); ok || got != "" {
		t.Fatalf("expected empty for sidLen=33, got %q", got)
	}
	// 2. Cipher suites empty or odd length must be rejected
	if got, ok := extractClientHelloSNI(buildCustom(0, nil, validComp, validSNI)); ok || got != "" {
		t.Fatalf("expected empty for empty cipher suites, got %q", got)
	}
	if got, ok := extractClientHelloSNI(buildCustom(0, []byte{0x13, 0x01, 0x02}, validComp, validSNI)); ok || got != "" {
		t.Fatalf("expected empty for odd cipher suite length, got %q", got)
	}
	// 3. Compression methods empty must be rejected
	if got, ok := extractClientHelloSNI(buildCustom(0, validCS, nil, validSNI)); ok || got != "" {
		t.Fatalf("expected empty for empty compression methods, got %q", got)
	}
	// 4. Empty server_name_list (listLen == 0) must be rejected
	emptyList := []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00}
	if got, ok := extractClientHelloSNI(buildCustom(0, validCS, validComp, emptyList)); ok || got != "" {
		t.Fatalf("expected empty for empty server_name_list, got %q", got)
	}
	// 5. Duplicate non-SNI extension (e.g. 0x0017 extended_master_secret) must be rejected
	dupOtherExt := append([]byte{0x00, 0x17, 0x00, 0x00, 0x00, 0x17, 0x00, 0x00}, validSNI...)
	if got, ok := extractClientHelloSNI(buildCustom(0, validCS, validComp, dupOtherExt)); ok || got != "" {
		t.Fatalf("expected empty for duplicate non-SNI extension, got %q", got)
	}
}
