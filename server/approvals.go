package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/racso/poof/store"
)

// Commit approvals (card #1151 item 1, decided 2026-12-27).
//
// A project with requires_approval deploys a workflow (OIDC) build only when
// its commit, read from GitHub's identity token and never from the request,
// has a live approval. An approval is single use and expires after an hour.
// Either order works:
//
//   - approval first: the build deploys the moment it reports in;
//   - build first: Poof pulls the image (with the job's own registry token,
//     while it is alive) or stores the static upload, runs nothing, and
//     records the deployment as "held". The approval then deploys that held
//     build at once.
//
// Held builds never approved are left to the normal garbage collection.
// Token deploys (Change or Admin) are not gated: the token level is the
// control there.

// ApprovalTTL is how long an approval stays usable.
const ApprovalTTL = time.Hour

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

type oidcCommitKey struct{}

// oidcCommitOf returns the commit of a request authenticated with a GitHub
// Actions OIDC token. ok is false for token-authenticated requests.
func oidcCommitOf(r *http.Request) (sha string, ok bool) {
	sha, ok = r.Context().Value(oidcCommitKey{}).(string)
	return sha, ok
}

// SetClock replaces the server's clock. Tests use it for approval expiry.
func (s *Server) SetClock(now func() time.Time) { s.clock = now }

func (s *Server) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

// consumeApproval uses a live approval for sha on p. On error it has already
// written the response.
func (s *Server) consumeApproval(w http.ResponseWriter, p *store.Project, sha string) (bool, error) {
	if sha == "" {
		err := fmt.Errorf("%s requires an approved commit, and the workflow's identity token names none", p.Name)
		jsonError(w, err.Error(), http.StatusForbidden)
		return false, err
	}
	ok, err := s.store.ConsumeCommitApproval(p.Name, sha, s.now())
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return false, err
	}
	if ok {
		log.Printf("approval used: %s commit %s", p.Name, sha)
	}
	return ok, nil
}

func heldNote(p *store.Project, sha string) string {
	return fmt.Sprintf("%s requires approval: build of commit %s is held and nothing changed. `poof approve %s %s` deploys it.", p.Name, sha, p.Name, sha)
}

// holdImage pulls image without touching the running container and records
// it as held for sha.
func (s *Server) holdImage(w http.ResponseWriter, p *store.Project, image, pullToken, sha string) {
	s.gate.enterDeploy()
	defer s.gate.leaveDeploy()

	user := ""
	if pullToken != "" {
		user = registryUser
	}
	depID, _ := s.store.RecordDeploymentCommit(p.Name, image, "running", sha)
	if err := s.container.Pull(image, user, pullToken); err != nil {
		s.store.UpdateDeploymentStatus(depID, "failed")
		jsonError(w, fmt.Sprintf("hold failed: %v", err), http.StatusInternalServerError)
		return
	}
	s.store.UpdateDeploymentStatus(depID, "held")
	log.Printf("held %s → %s (commit %s waits for approval)", p.Name, image, sha)
	jsonAccepted(w, map[string]interface{}{
		"status": "held",
		"image":  image,
		"commit": sha,
		"note":   heldNote(p, sha),
	})
}

// holdStatic stores and extracts a static upload without publishing it. The
// caller holds the deploy gate.
func (s *Server) holdStatic(w http.ResponseWriter, p *store.Project, body io.Reader, sha string) {
	depID, _ := s.store.RecordDeploymentCommit(p.Name, "static", "running", sha)
	if err := s.static.Stage(s.cfg.DataDir, p.Name, depID, body); err != nil {
		s.store.UpdateDeploymentStatus(depID, "failed")
		jsonError(w, fmt.Sprintf("hold failed: %v", err), http.StatusInternalServerError)
		return
	}
	s.store.UpdateDeploymentStatus(depID, "held")
	log.Printf("held static %s (v%d, commit %s waits for approval)", p.Name, depID, sha)
	jsonAccepted(w, map[string]interface{}{
		"status":  "held",
		"version": depID,
		"commit":  sha,
		"note":    heldNote(p, sha),
	})
}

type approveRequest struct {
	Commit string `json:"commit"`
}

// approveCommit records an approval for a commit and, when a held build of
// that commit is still on disk, deploys it at once (using the approval).
func (s *Server) approveCommit(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p, err := s.store.GetProject(name)
	if err != nil || p == nil {
		jsonError(w, "project not found", http.StatusNotFound)
		return
	}
	if !p.RequiresApproval {
		jsonError(w, fmt.Sprintf("%s does not require approval: its workflow deploys every push to %q", p.Name, p.Branch), http.StatusConflict)
		return
	}
	var req approveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	sha := strings.ToLower(strings.TrimSpace(req.Commit))
	if !commitSHA.MatchString(sha) {
		jsonError(w, "commit must be a full 40-character commit sha", http.StatusBadRequest)
		return
	}

	now := s.now()
	expires := now.Add(ApprovalTTL)
	if err := s.store.AddCommitApproval(p.Name, sha, now, expires); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("approval recorded: %s commit %s (until %s)", p.Name, sha, expires.UTC().Format(time.RFC3339))

	held, err := s.store.LatestHeldDeployment(p.Name, sha)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if held == nil {
		jsonOK(w, map[string]interface{}{
			"status":     "approved",
			"commit":     sha,
			"expires_at": expires.UTC(),
			"note":       fmt.Sprintf("no build of this commit has reported in yet: it deploys when it does, if before %s", expires.UTC().Format(time.RFC3339)),
		})
		return
	}

	onDisk := false
	if p.IsStatic() {
		onDisk = s.static.HasVersion(s.cfg.DataDir, p.Name, held.ID)
	} else {
		onDisk = s.container.ImageExists(held.Image)
	}
	if !onDisk {
		jsonError(w, fmt.Sprintf("the held build of commit %s is no longer on disk (garbage-collected): re-run the workflow for that commit; the approval stays valid until %s", sha, expires.UTC().Format(time.RFC3339)), http.StatusConflict)
		return
	}

	// The held build is released by this approval: use it now.
	if ok, err := s.store.ConsumeCommitApproval(p.Name, sha, now); err != nil || !ok {
		jsonError(w, "approval was used concurrently; check `poof status`", http.StatusConflict)
		return
	}

	if p.IsStatic() {
		s.gate.enterDeploy()
		defer s.gate.leaveDeploy()
		if err := s.static.Rollback(s.cfg.DataDir, p.Name, held.ID); err != nil {
			jsonError(w, fmt.Sprintf("publish held build failed: %v", err), http.StatusInternalServerError)
			return
		}
		s.store.UpdateDeploymentStatus(held.ID, "success")
		log.Printf("static deployed: %s (v%d, approved commit %s)", p.Name, held.ID, sha)
		s.syncRouting(w, "deploying static project "+p.Name)
		jsonOK(w, map[string]interface{}{
			"status":  "deployed",
			"domain":  p.Domain,
			"version": held.ID,
			"commit":  sha,
		})
		return
	}

	s.store.UpdateDeploymentStatus(held.ID, "released")
	s.runDeployOpts(w, p, held.Image, "", sha, true)
}

// jsonAccepted writes data as JSON with 202 Accepted: the request was valid
// and nothing went live.
func jsonAccepted(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(data)
}
