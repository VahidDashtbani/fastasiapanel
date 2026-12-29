package web

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"fastasiapanel/internal/nodesync"
	"fastasiapanel/internal/store"
)

func (a *App) listNodes(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, a.st.Snapshot().Nodes)
}

func (a *App) createNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name"`
		Address string `json:"address"`
		Token   string `json:"token"`
	}
	if !decode(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Address = strings.TrimRight(strings.TrimSpace(req.Address), "/")
	req.Token = strings.TrimSpace(req.Token)
	if req.Name == "" || req.Address == "" || req.Token == "" {
		fail(w, http.StatusBadRequest, "name, address and token are required")
		return
	}
	id, err := store.NewID()
	if err != nil {
		fail(w, http.StatusInternalServerError, "id generation failed")
		return
	}
	err = a.st.Update(func(s *store.State) error {
		s.Nodes = append(s.Nodes, store.Node{
			ID: id, Name: req.Name, Address: req.Address, Token: req.Token, Status: "pending",
		})
		return nil
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not save")
		return
	}
	if err == nil {
		a.syncNodesFromState()
	}
	reply(w, http.StatusCreated, map[string]string{"id": id})
}

func (a *App) pingNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	st := a.st.Snapshot()
	var target *store.Node
	for i := range st.Nodes {
		if st.Nodes[i].ID == id {
			target = &st.Nodes[i]
			break
		}
	}
	if target == nil {
		fail(w, http.StatusNotFound, errNotFound.Error())
		return
	}
	if _, err := nodesync.ValidateNodeURL(target.Address); err != nil {
		fail(w, http.StatusBadRequest, "disallowed node address: "+err.Error())
		return
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequest("GET", strings.TrimRight(target.Address, "/")+"/api/status", nil)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid node url")
		return
	}
	req.Header.Set("Authorization", "Bearer "+target.Token)
	resp, err := client.Do(req)
	status := "offline"
	var remote map[string]any
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			status = "online"
			_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&remote)
		}
	}
	if err := a.st.Update(func(s *store.State) error {
		for i := range s.Nodes {
			if s.Nodes[i].ID == id {
				s.Nodes[i].Status = status
				break
			}
		}
		return nil
	}); err != nil {
		log.Printf("store update failed in app.go:2281: %v", err)
	}
	a.syncNodesFromState()
	reply(w, http.StatusOK, map[string]any{"status": status, "remote": remote})
}

func (a *App) deleteNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		found := false
		kept := s.Nodes[:0]
		for _, n := range s.Nodes {
			if n.ID == id {
				found = true
				continue
			}
			kept = append(kept, n)
		}
		if !found {
			return errNotFound
		}
		s.Nodes = kept
		return nil
	})
	if err == nil {
		a.syncNodesFromState()
	}
	a.finish(w, err, map[string]bool{"ok": true})
}
