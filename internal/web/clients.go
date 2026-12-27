package web

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"fastasiapanel/internal/store"
	"fastasiapanel/internal/xray"
)

func normalizeMTProtoSecret(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(s, "ee") && len(s) >= 34 {
		return s
	}
	return strings.ReplaceAll(s, "-", "")
}

func validateClient(req *clientReq) error {
	req.Email = strings.TrimSpace(req.Email)
	if req.Email == "" || len(req.Email) > 64 {
		return errors.New("email must be 1 to 64 characters")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._@+-]{1,64}$`).MatchString(req.Email) {
		return errors.New("email must not contain spaces or the characters > # / ?")
	}
	if req.TotalBytes < 0 {
		return errors.New("total bytes must not be negative")
	}
	if req.LimitIP < 0 || req.Reset < 0 {
		return errors.New("limit_ip and reset must not be negative")
	}
	return nil
}

func emailTaken(s *store.State, email, except string) bool {
	for _, c := range s.Clients {
		if c.Email == email && c.ID != except {
			return true
		}
	}
	return false
}

func (a *App) createClient(w http.ResponseWriter, r *http.Request) {
	var req clientReq
	if !decode(w, r, &req) {
		return
	}
	if err := validateClient(&req); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	count := req.BulkCount
	if count <= 0 {
		count = 1
	}
	if count > 200 {
		fail(w, http.StatusBadRequest, "bulk_count cannot exceed 200")
		return
	}

	var firstID string
	err := a.st.Update(func(s *store.State) error {
		_, in := store.FindInbound(s, req.InboundID)
		if in == nil {
			return errBadInbound
		}
		o, _ := xray.ParseOptions(in.Raw)
		if err := xray.ValidateFlow(*in, o, req.Flow); err != nil {
			return err
		}
		enable := true
		if req.Enable != nil {
			enable = *req.Enable
		}
		now := time.Now().UTC()
		for n := 0; n < count; n++ {
			email := req.Email
			if count > 1 {
				email = req.Email + "-" + strconv.Itoa(n+1)
			}
			if emailTaken(s, email, "") {
				return errEmailUsed
			}
			id, err := store.NewID()
			if err != nil {
				return err
			}
			if firstID == "" {
				firstID = id
			}
			subID := strings.TrimSpace(req.SubID)
			if subID == "" || count > 1 {
				subID, _ = store.NewSubID()
			}
			uuid := strings.TrimSpace(req.UUID)
			pass := ""
			if strings.EqualFold(strings.TrimSpace(in.Protocol), "wireguard") {
				if pub, err := xray.DeriveWGPublicKey(uuid); err == nil && count == 1 {
					pass = pub
				} else {
					var kerr error
					uuid, pass, kerr = xray.NewWGKeypair()
					if kerr != nil {
						return kerr
					}
				}
			} else if uuid == "" || count > 1 {
				uuid = xray.NewCredential(in.Protocol)
			}
			s.Clients = append(s.Clients, store.Client{
				ID: id, InboundID: in.ID, Email: email,
				Config: xray.EncodeClientConfig(req.Flow), Flow: req.Flow,
				UUID: uuid, Password: pass, SubID: subID, TgID: strings.TrimSpace(req.TgID),
				QuotaGroup: strings.TrimSpace(req.QuotaGroup), HWID: strings.TrimSpace(req.HWID),
				Comment: strings.TrimSpace(req.Comment), Enable: enable,
				TotalBytes: req.TotalBytes, ExpiryAt: req.ExpiryAt,
				LimitIP: req.LimitIP, Reset: req.Reset, CreatedAt: now,
			})
		}
		store.EnforceQuotaGroups(s)
		return nil
	})
	if err != nil {
		a.finish(w, err, nil)
		return
	}
	a.xr.Schedule()
	reply(w, http.StatusCreated, map[string]string{"id": firstID})
}

func (a *App) updateClient(w http.ResponseWriter, r *http.Request) {
	var req clientReq
	if !decode(w, r, &req) {
		return
	}
	if err := validateClient(&req); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		_, c := store.FindClient(s, id)
		if c == nil {
			return errNotFound
		}
		_, in := store.FindInbound(s, c.InboundID)
		if in == nil {
			return errBadInbound
		}
		o, _ := xray.ParseOptions(in.Raw)
		if err := xray.ValidateFlow(*in, o, req.Flow); err != nil {
			return err
		}
		if emailTaken(s, req.Email, id) {
			return errEmailUsed
		}
		c.Email = req.Email
		c.TotalBytes = req.TotalBytes
		c.ExpiryAt = req.ExpiryAt
		c.LimitIP = req.LimitIP
		c.Reset = req.Reset
		c.TgID = strings.TrimSpace(req.TgID)
		c.QuotaGroup = strings.TrimSpace(req.QuotaGroup)
		c.HWID = strings.TrimSpace(req.HWID)
		c.Comment = strings.TrimSpace(req.Comment)
		c.Flow = req.Flow
		c.Config = xray.EncodeClientConfig(req.Flow)
		if u := strings.TrimSpace(req.UUID); u != "" {
			c.UUID = u
			if in.Protocol == "wireguard" {
				if pub, err := xray.DeriveWGPublicKey(u); err == nil {
					c.Password = pub
				}
			}
		}
		if sub := strings.TrimSpace(req.SubID); sub != "" {
			c.SubID = sub
		} else if c.SubID == "" {
			c.SubID, _ = store.NewSubID()
		}
		if req.Enable != nil {
			c.Enable = *req.Enable
		}
		store.EnforceQuotaGroups(s)
		return nil
	})
	a.finish(w, err, map[string]bool{"ok": true})
}

func (a *App) toggleClient(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var state bool
	err := a.st.Update(func(s *store.State) error {
		_, c := store.FindClient(s, id)
		if c == nil {
			return errNotFound
		}
		c.Enable = !c.Enable
		state = c.Enable
		return nil
	})
	a.finish(w, err, map[string]bool{"enable": state})
}

func (a *App) deleteClient(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		i, c := store.FindClient(s, id)
		if c == nil {
			return errNotFound
		}
		s.Clients = append(s.Clients[:i], s.Clients[i+1:]...)
		return nil
	})
	a.finish(w, err, map[string]bool{"ok": true})
}

func (a *App) resetClient(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		_, c := store.FindClient(s, id)
		if c == nil {
			return errNotFound
		}
		c.Up, c.Down, c.Enable = 0, 0, true
		c.LastResetAt = time.Now().UnixMilli()
		return nil
	})
	a.finish(w, err, map[string]bool{"ok": true})
}
