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
