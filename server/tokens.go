package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/racso/poof/store"
)

// Access levels, ordered: each includes the ones below it.
type level int

const (
	levelObserve level = iota + 1 // read-only status, logs, routing info
	levelChange                   // anything whose effect stays inside one project
	levelAdmin                    // the global API token
)

func (l level) String() string {
	switch l {
	case levelObserve:
		return "observe"
	case levelChange:
		return "change"
	}
	return "admin"
}

// tokenPrefix marks per-project tokens so they are recognisable in a leak and
// distinguishable from GitHub OIDC JWTs in authFlex.
const tokenPrefix = "poofp_"

// principal is who a request's bearer resolved to. project is empty for Admin,
// which may act on every project.
type principal struct {
	level   level
	project string
}

// covers reports whether the principal may act on the named project.
func (p *principal) covers(project string) bool {
	return p.level == levelAdmin || p.project == project
}

type principalKey struct{}

func principalOf(r *http.Request) *principal {
	p, _ := r.Context().Value(principalKey{}).(*principal)
	return p
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// resolve maps the request's bearer to a principal: the global token is Admin,
// a live per-project token is its project and level, anything else is nil.
func (s *Server) resolve(r *http.Request) *principal {
	token := bearerToken(r)
	if token == "" {
		return nil
	}
	if s.cfg.Token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.Token)) == 1 {
		return &principal{level: levelAdmin}
	}
	if !strings.HasPrefix(token, tokenPrefix) {
		return nil
	}
	t, err := s.store.TokenByHash(hashToken(token))
	if err != nil || t == nil {
		return nil
	}
	// A project token is never Admin, whatever a row might say.
	lv := levelObserve
	if t.Level == store.LevelChange {
		lv = levelChange
	}
	_ = s.store.TouchToken(t.ID)
	return &principal{level: lv, project: t.Project}
}

// authz is the route-level middleware: it resolves the bearer and requires at
// least min on the project named in the path ({name}, and {target} for env
// copy). Admin-level routes have no project and refuse every project token.
func (s *Server) authz(min level, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := s.resolve(r)
		if p == nil {
			jsonError(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if p.level < min {
			jsonError(w, fmt.Sprintf("forbidden: this endpoint requires %s level, the token has %s level", min, p.level), http.StatusForbidden)
			return
		}
		for _, key := range []string{"name", "target"} {
			if v := r.PathValue(key); v != "" && !p.covers(v) {
				jsonError(w, fmt.Sprintf("forbidden: this token is only valid for project %q", p.project), http.StatusForbidden)
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	}
}

// adminOnlyPatchFields are the PATCH /projects/{name} fields that reach
// outside the project, so a Change token may not set them. Extend this list
// when a new field has effects beyond the project (e.g. a future approval
// flag).
var adminOnlyPatchFields = []string{"domain", "external", "requires_approval"}

// forbiddenPatchFields returns the admin-only fields present in a patch.
func forbiddenPatchFields(patch map[string]interface{}) []string {
	var out []string
	for _, f := range adminOnlyPatchFields {
		if _, ok := patch[f]; ok {
			out = append(out, f)
		}
	}
	return out
}

// pathInside reports whether p, once cleaned, is strictly inside base.
func pathInside(base, p string) bool {
	base = filepath.Clean(base)
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return false
	}
	rel, err := filepath.Rel(base, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// --- Token management (Admin) ---

type createTokenRequest struct {
	Project string `json:"project"`
	Level   string `json:"level"`
	Name    string `json:"name"`
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var req createTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Level != store.LevelObserve && req.Level != store.LevelChange {
		jsonError(w, `level must be "observe" or "change"`, http.StatusBadRequest)
		return
	}
	p, err := s.store.GetProject(req.Project)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if p == nil {
		jsonError(w, "project not found", http.StatusNotFound)
		return
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	token := tokenPrefix + hex.EncodeToString(buf)
	t, err := s.store.CreateToken(req.Project, req.Level, req.Name, hashToken(token))
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("token created: id=%d project=%s level=%s name=%q", t.ID, t.Project, t.Level, t.Name)
	w.WriteHeader(http.StatusCreated)
	jsonOK(w, map[string]interface{}{
		"id": t.ID, "project": t.Project, "level": t.Level, "name": t.Name,
		"created_at": t.CreatedAt, "token": token,
	})
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.store.ListTokens(r.URL.Query().Get("project"))
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	jsonOK(w, tokens)
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		jsonError(w, "invalid id", http.StatusBadRequest)
		return
	}
	found, err := s.store.DeleteToken(id)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !found {
		jsonError(w, "token not found", http.StatusNotFound)
		return
	}
	log.Printf("token revoked: id=%d", id)
	jsonOK(w, map[string]string{"status": "revoked"})
}
