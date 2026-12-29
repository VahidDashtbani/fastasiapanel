package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"fastasiapanel/internal/auth"
	"fastasiapanel/internal/config"
	"fastasiapanel/internal/mtproto"
	"fastasiapanel/internal/store"
	"fastasiapanel/internal/web"
	"fastasiapanel/internal/xray"
	webui "fastasiapanel/web"
)

var version = "1.0.0"

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "version" {
		fmt.Println(version)
		return
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatal("config: ", err)
	}
	st, err := openStore(cfg)
	if err != nil {
		log.Fatal("database: ", err)
	}
	defer st.Close()
	au := auth.New(st, cfg.SecureCookies, cfg.BasePath)

	if len(args) > 0 && args[0] == "reset-admin" {
		var newUser, newPass string
		switch len(args) {
		case 2:
			newUser = args[1]
		case 3:
			newUser = args[1]
			newPass = args[2]
		default:
			fmt.Fprintln(os.Stderr, "usage: reset-admin <username> [password|-]")
			os.Exit(2)
		}
		if len(args) == 2 || newPass == "-" {
			line, err := bufio.NewReader(os.Stdin).ReadString('\n')
			if err != nil && len(line) == 0 {
				fmt.Fprintln(os.Stderr, "failed to read password from stdin:", err)
				os.Exit(1)
			}
			newPass = strings.TrimRight(line, "\r\n")
		}
		if err := au.SetAdmin(newUser, newPass); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("admin credentials updated")
		return
	}

	if !au.HasAdmin() {
		if cfg.AdminPassword == "" {
			buf := make([]byte, 12)
			if _, err := rand.Read(buf); err != nil {
				log.Fatal("admin password generation: ", err)
			}
			cfg.AdminPassword = hex.EncodeToString(buf)
			log.Printf("generated initial admin password for %q: %s", cfg.AdminUser, cfg.AdminPassword)
		}
		if err := cfg.ValidateBootstrap(); err != nil {
			log.Fatal(err)
		}
		if err := au.SetAdmin(cfg.AdminUser, cfg.AdminPassword); err != nil {
			log.Fatal("admin: ", err)
		}
		log.Printf("admin user %q created", cfg.AdminUser)
	}

	xr := xray.NewManager(cfg, st)
	if err := xr.Start(); err != nil {
		log.Printf("xray did not start: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go xr.Run(ctx)

	mt := mtproto.NewManager("/usr/local/bin/fastamt", "")
	mt.Reconcile(st.Snapshot())
	lastMTStats := make(map[string]mtproto.InboundStats)
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				mt.StopAll()
				return
			case <-ticker.C:
				snap := st.Snapshot()
				mt.Reconcile(snap)
				applyMTProtoStats(st, xr, mt, snap, lastMTStats)
			}
		}
	}()

	app := web.New(cfg, st, au, xr, webui.FS, version)
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sc)
	}()

	useTLS := false
	if (cfg.TLSCert != "") != (cfg.TLSKey != "") {
		log.Fatal("TLS misconfigured: both FAP_TLS_CERT and FAP_TLS_KEY must be set together")
	}
	if cfg.TLSCert != "" && cfg.TLSKey != "" {
		if _, tlsErr := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey); tlsErr != nil {
			log.Fatalf("invalid or unreadable TLS certificate/key: %v", tlsErr)
		}
		useTLS = true
	}
	log.Printf("%s v%s listening on %s (tls=%v) path=%q db=%s", "FastAsiaPanel", version, cfg.Listen, useTLS, cfg.BasePath, cfg.DBType)
	if useTLS {
		err = srv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
	} else {
		err = srv.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	xr.Stop()
}

func applyMTProtoStats(st *store.Store, xr *xray.Manager, mt *mtproto.Manager, snap store.State, last map[string]mtproto.InboundStats) {
	_ = st.Update(func(s *store.State) error {
		changed := false
		for i := range s.Inbounds {
			ib := &s.Inbounds[i]
			proto := strings.ToLower(strings.TrimSpace(ib.Protocol))
			if proto != "mtproto" && proto != "tg" && proto != "telegram" {
				continue
			}
			cur, ok := mt.ReadStats(ib.ID)
			if !ok {
				continue
			}
			prev := last[ib.ID]
			dUp := cur.Up - prev.Up
			dDown := cur.Down - prev.Down
			if dUp < 0 {
				dUp = cur.Up
			}
			if dDown < 0 {
				dDown = cur.Down
			}
			last[ib.ID] = cur
			if cur.Active > 0 || dUp > 0 || dDown > 0 {
				for j := range s.Clients {
					if s.Clients[j].InboundID == ib.ID && s.Clients[j].Enable {
						// Approximate bytes/sec over the reconcile tick
						xr.SetLive(s.Clients[j].Email, dUp/2, dDown/2)
						break
					}
				}
			}
			if dUp == 0 && dDown == 0 {
				continue
			}
			ib.Up += dUp
			ib.Down += dDown
			// Apply delta to active client(s) of this inbound
			for j := range s.Clients {
				if s.Clients[j].InboundID == ib.ID && s.Clients[j].Enable {
					s.Clients[j].Up += dUp
					s.Clients[j].Down += dDown
					break
				}
			}
			changed = true
		}
		if !changed {
			return nil
		}
		return nil
	})
}
