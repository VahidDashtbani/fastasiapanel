package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"fastasiapanel/internal/store"
	"fastasiapanel/internal/xray"
)

func (a *App) listInbounds(w http.ResponseWriter, r *http.Request) {
	vs := a.views(a.st.Snapshot(), a.host(r), a.subBaseURL(r))
	if isAPITokenRequest(r) {
		vs = redactInboundViews(vs)
	}
	reply(w, http.StatusOK, vs)
}

func inboundFromReq(req inboundReq) (store.Inbound, error) {
	o := req.Options
	if o.Network == "" {
		o.Network = "tcp"
	}
	if o.Security == "" {
		o.Security = "none"
	}
	xray.Normalize(req.Protocol, &o)
	if o.Security == "reality" {
		if o.Reality.PrivateKey == "" {
			priv, pub, err := xray.GenerateRealityKeys()
			if err != nil {
				return store.Inbound{}, err
			}
			o.Reality.PrivateKey, o.Reality.PublicKey = priv, pub
		} else if o.Reality.PublicKey == "" {
			pub, err := xray.PublicFromPrivate(o.Reality.PrivateKey)
			if err != nil {
				return store.Inbound{}, errors.New("reality private key is invalid")
			}
			o.Reality.PublicKey = pub
		}
		if o.Reality.ShortID == "" {
			o.Reality.ShortID = xray.NewShortID()
		}
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return store.Inbound{}, err
	}
	in := store.Inbound{
		Remark: strings.TrimSpace(req.Remark), Protocol: req.Protocol, Listen: strings.TrimSpace(req.Listen),
		Port: req.Port, Enable: true, TotalBytes: req.TotalBytes, ExpiryAt: req.ExpiryAt, Raw: raw,
	}
	if req.Enable != nil {
		in.Enable = *req.Enable
	}
	if err := xray.ValidateInbound(in, o); err != nil {
		return in, err
	}
	return in, nil
}

func (a *App) createInbound(w http.ResponseWriter, r *http.Request) {
	var req inboundReq
	if !decode(w, r, &req) {
		return
	}
	in, err := inboundFromReq(req)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := store.NewID()
	if err != nil {
		fail(w, http.StatusInternalServerError, "id generation failed")
		return
	}
	now := time.Now().UTC()
	in.ID, in.Tag, in.CreatedAt, in.UpdatedAt = id, "in-"+id[:8], now, now
	err = a.st.Update(func(s *store.State) error {
		for _, o := range s.Inbounds {
			if o.Port == in.Port {
				return errPortUsed
			}
		}
		s.Inbounds = append(s.Inbounds, in)
		return nil
	})
	if errors.Is(err, errPortUsed) {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not save")
		return
	}
	if a.xr != nil {
		a.xr.Schedule()
	}
	reply(w, http.StatusCreated, map[string]string{"id": id})
}

func (a *App) updateInbound(w http.ResponseWriter, r *http.Request) {
	var req inboundReq
	if !decode(w, r, &req) {
		return
	}
	next, err := inboundFromReq(req)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	id := r.PathValue("id")
	err = a.st.Update(func(s *store.State) error {
		i, cur := store.FindInbound(s, id)
		if cur == nil {
			return errNotFound
		}
		for _, o := range s.Inbounds {
			if o.ID != id && o.Port == next.Port {
				return errPortUsed
			}
		}
		next.ID, next.Tag, next.Up, next.Down, next.CreatedAt, next.UpdatedAt = cur.ID, cur.Tag, cur.Up, cur.Down, cur.CreatedAt, time.Now().UTC()
		s.Inbounds[i] = next
		return nil
	})
	a.finish(w, err, map[string]bool{"ok": true})
}

func (a *App) toggleInbound(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var state bool
	err := a.st.Update(func(s *store.State) error {
		_, in := store.FindInbound(s, id)
		if in == nil {
			return errNotFound
		}
		in.Enable = !in.Enable
		in.UpdatedAt = time.Now().UTC()
		state = in.Enable
		return nil
	})
	a.finish(w, err, map[string]bool{"enable": state})
}

func (a *App) resetInbound(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		_, in := store.FindInbound(s, id)
		if in == nil {
			return errNotFound
		}
		in.Up, in.Down = 0, 0
		for i := range s.Clients {
			if s.Clients[i].InboundID == id {
				s.Clients[i].Up = 0
				s.Clients[i].Down = 0
			}
		}
		return nil
	})
	a.finish(w, err, map[string]bool{"ok": true})
}

func (a *App) resetAllTraffic(w http.ResponseWriter, r *http.Request) {
	err := a.st.Update(func(s *store.State) error {
		for i := range s.Inbounds {
			s.Inbounds[i].Up, s.Inbounds[i].Down = 0, 0
		}
		for i := range s.Clients {
			s.Clients[i].Up, s.Clients[i].Down = 0, 0
		}
		return nil
	})
	a.finish(w, err, map[string]bool{"ok": true})
}

func (a *App) deleteInbound(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		i, in := store.FindInbound(s, id)
		if in == nil {
			return errNotFound
		}
		s.Inbounds = append(s.Inbounds[:i], s.Inbounds[i+1:]...)
		kept := s.Clients[:0]
		for _, c := range s.Clients {
			if c.InboundID != id {
				kept = append(kept, c)
			}
		}
		s.Clients = kept
		return nil
	})
	a.finish(w, err, map[string]bool{"ok": true})
}

func (a *App) finish(w http.ResponseWriter, err error, ok any) {
	switch {
	case errors.Is(err, errNotFound):
		fail(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errPortUsed), errors.Is(err, errEmailUsed):
		fail(w, http.StatusConflict, err.Error())
	case errors.Is(err, errBadInbound):
		fail(w, http.StatusBadRequest, err.Error())
	case err != nil:
		fail(w, http.StatusBadRequest, err.Error())
	default:
		if a.xr != nil {
			a.xr.Schedule()
		}
		reply(w, http.StatusOK, ok)
	}
}
