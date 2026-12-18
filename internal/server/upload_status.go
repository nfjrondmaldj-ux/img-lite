package server

import (
	"img-lite/internal/model"
	"net/http"
	"regexp"
)

// Keys never include names or URLs. Guest IDs are random bearer capabilities.
type uploadKey struct {
	user int64
	id   string
}

var uploadID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func statusKey(u *model.User, id string) uploadKey {
	k := uploadKey{id: id}
	if u != nil {
		k.user = u.ID
	}
	return k
}

func (g *imageAdmission) trackUpload(u *model.User, id string) func(string) {
	if !uploadID.MatchString(id) {
		return func(string) {}
	}
	k := statusKey(u, id)
	if _, loaded := g.states.LoadOrStore(k, "receiving"); loaded {
		return func(string) {}
	}
	return func(state string) {
		if state == "" {
			g.states.Delete(k)
		} else {
			g.states.Store(k, state)
		}
	}
}

func (s *Server) handleUploadStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	state := "unknown"
	if id := r.PathValue("id"); uploadID.MatchString(id) {
		if v, ok := s.imageGate().states.Load(statusKey(s.currentUser(r), id)); ok {
			state = v.(string)
		}
	}
	writeAppOK(w, map[string]string{"state": state})
}
