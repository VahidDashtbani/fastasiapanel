package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"time"
)

type Server struct {
	secret []byte
	dcAddr string
}

func parseSecret(raw string) ([]byte, error) {
	if len(raw) >= 34 && (raw[:2] == "ee" || raw[:2] == "dd") {
		raw = raw[2:34]
	}
	b, err := hex.DecodeString(raw)
	if err != nil || len(b) != 16 {
		return nil, fmt.Errorf("secret must be 16-byte hex or ee/dd prefixed")
	}
	return b, nil
}

func (s *Server) handleConn(client net.Conn) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(30 * time.Second))

	var hdr [64]byte
	if _, err := io.ReadFull(client, hdr[:]); err != nil {
		return
	}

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

	_ = client.SetDeadline(time.Time{})
	_ = upstream.SetDeadline(time.Time{})

	if _, err := upstream.Write(hdr[:]); err != nil {
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, client)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, upstream)
		if tc, ok := client.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

func main() {
	listen := flag.String("listen", ":8050", "listen address")
	secretHex := flag.String("secret", "", "16-byte hex secret or ee-prefixed secret")
	dc := flag.String("dc", "149.154.167.51:443", "Telegram DC address")
	flag.Parse()

	sec, err := parseSecret(*secretHex)
	if err != nil {
		log.Fatal(err)
	}

	srv := &Server{secret: sec, dcAddr: *dc}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("fastamt listening on %s -> %s", *listen, *dc)

	for {
		c, err := ln.Accept()
		if err != nil {
			continue
		}
		go srv.handleConn(c)
	}
}
