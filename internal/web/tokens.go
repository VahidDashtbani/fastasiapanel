package web

import (
	"net/http"
	"strings"

	"fastasiapanel/internal/store"
)

func (a *App) listTokens(w http.ResponseWriter, r *http.Request) {
	tokens := a.st.Snapshot().APITokens
	for i := range tokens {
		tokens[i].Token = ""
	}
	reply(w, http.StatusOK, tokens)
}

func (a *App) createToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string `json:"name"`
		Scope     string `json:"scope"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if !decode(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Scope = strings.TrimSpace(req.Scope)
	if req.Name == "" {
		fail(w, http.StatusBadRequest, "name is required")
		return
	}
	if req.Scope == "" {
		req.Scope = "*"
	}
	id, err := store.NewID()
	if err != nil {
		fail(w, http.StatusInternalServerError, "id generation failed")
		return
	}
	tok, err := store.NewToken()
	if err != nil {
		fail(w, http.StatusInternalServerError, "token generation failed")
		return
	}
	item := store.APIToken{
		ID: id, Name: req.Name, Token: store.HashAPIToken(tok), Scope: req.Scope, ExpiresAt: req.ExpiresAt,
	}
	err = a.st.Update(func(s *store.State) error {
		s.APITokens = append(s.APITokens, item)
		return nil
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not save")
		return
	}
	resp := item
	resp.Token = tok
	reply(w, http.StatusCreated, resp)
}

func (a *App) deleteToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		found := false
		kept := s.APITokens[:0]
		for _, t := range s.APITokens {
			if t.ID == id {
				found = true
				continue
			}
			kept = append(kept, t)
		}
		if !found {
			return errNotFound
		}
		s.APITokens = kept
		return nil
	})
	a.finish(w, err, map[string]bool{"ok": true})
}
