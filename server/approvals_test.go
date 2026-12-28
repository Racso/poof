package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/racso/poof/server"
	"github.com/racso/poof/store"
)

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type approvalFixture struct {
	srv    *server.Server
	st     *store.Store
	m      *testMocks
	gh     *fakeGitHub
	change string
	now    time.Time
}

// newApprovalFixture: container project "web" (racso/web, main) and static
// project "site" (racso/site, main), both requiring approval.
func newApprovalFixture(t *testing.T) *approvalFixture {
	t.Helper()
	srv, st, m := newTestServer(t)
	for _, p := range []store.Project{
		{Name: "web", Domain: "web.rac.so", Image: "ghcr.io/racso/web", Repo: "racso/web", Branch: "main", Port: 80},
		{Name: "site", Domain: "site.rac.so", Repo: "racso/site", Branch: "main", Static: "static"},
	} {
		if err := st.CreateProject(p); err != nil {
			t.Fatal(err)
		}
		if err := st.SetProjectRequiresApproval(p.Name, true); err != nil {
			t.Fatal(err)
		}
	}
	f := &approvalFixture{srv: srv, st: st, m: m, gh: newFakeGitHub(t, srv), now: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
	srv.SetClock(func() time.Time { return f.now })
	f.change = mkToken(t, srv, "web", "change")
	return f
}

func (f *approvalFixture) workflowDeploy(t *testing.T, sha, image string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/projects/web/deploy", strings.NewReader(`{"image":"`+image+`"}`))
	req.Header.Set("Authorization", "Bearer "+f.gh.tokenSHA(t, "racso/web", "1", "refs/heads/main", sha))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(server.RegistryTokenHeader, "ghs_job")
	rr := httptest.NewRecorder()
	f.srv.ServeHTTP(rr, req)
	return rr
}

func (f *approvalFixture) staticUpload(t *testing.T, sha string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/projects/site/deploy/static", strings.NewReader("tarball"))
	req.Header.Set("Authorization", "Bearer "+f.gh.tokenSHA(t, "racso/site", "2", "refs/heads/main", sha))
	req.Header.Set("Content-Type", "application/gzip")
	rr := httptest.NewRecorder()
	f.srv.ServeHTTP(rr, req)
	return rr
}

func (f *approvalFixture) approve(t *testing.T, project, sha, token string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, f.srv, "POST", "/projects/"+project+"/approve", map[string]string{"commit": sha}, token)
}

func TestApprovalBuildFirstIsHeldThenDeployedOnApproval(t *testing.T) {
	f := newApprovalFixture(t)
	rr := f.workflowDeploy(t, shaA, "ghcr.io/racso/web:"+shaA)
	if rr.Code != http.StatusAccepted || !strings.Contains(rr.Body.String(), `"held"`) {
		t.Fatalf("unapproved build should be held: %d %s", rr.Code, rr.Body.String())
	}
	if len(f.m.container.deployCalls) != 0 {
		t.Fatalf("held build must not touch the container")
	}
	if len(f.m.container.pullCalls) != 1 || f.m.container.pullCalls[0].RegistryToken != "ghs_job" {
		t.Fatalf("held build should be pulled with the job token: %+v", f.m.container.pullCalls)
	}
	// A plain redeploy must not pick up the held image.
	if last, _ := f.st.LastDeployment("web"); last != nil {
		t.Errorf("LastDeployment should ignore held builds, got %+v", last)
	}

	rr = f.approve(t, "web", shaA, f.change)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"deployed"`) {
		t.Fatalf("approval should deploy the held build: %d %s", rr.Code, rr.Body.String())
	}
	if len(f.m.container.deployCalls) != 1 {
		t.Fatalf("expected one deploy, got %d", len(f.m.container.deployCalls))
	}
	d := f.m.container.deployCalls[0]
	if d.Image != "ghcr.io/racso/web:"+shaA || !d.NoPull {
		t.Errorf("should deploy the held image from disk: %+v", d)
	}

	// Single use: the same build reporting in again is held, not deployed.
	rr = f.workflowDeploy(t, shaA, "ghcr.io/racso/web:"+shaA)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("an approval is single use: %d %s", rr.Code, rr.Body.String())
	}
}

func TestApprovalFirstDeploysWhenBuildArrives(t *testing.T) {
	f := newApprovalFixture(t)
	rr := f.approve(t, "web", strings.ToUpper(shaA), f.change)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"approved"`) {
		t.Fatalf("approve: %d %s", rr.Code, rr.Body.String())
	}
	// Another commit is still held.
	if rr := f.workflowDeploy(t, shaB, "ghcr.io/racso/web:"+shaB); rr.Code != http.StatusAccepted {
		t.Fatalf("other commit should be held: %d", rr.Code)
	}
	rr = f.workflowDeploy(t, shaA, "ghcr.io/racso/web:"+shaA)
	if rr.Code != http.StatusOK || len(f.m.container.deployCalls) != 1 {
		t.Fatalf("approved build should deploy: %d %s", rr.Code, rr.Body.String())
	}
	if f.m.container.deployCalls[0].NoPull {
		t.Errorf("a live build pulls normally")
	}
}

func TestApprovalExpiresAfterAnHour(t *testing.T) {
	f := newApprovalFixture(t)
	if rr := f.approve(t, "web", shaA, f.change); rr.Code != http.StatusOK {
		t.Fatalf("approve: %d", rr.Code)
	}
	f.now = f.now.Add(time.Hour + time.Second)
	if rr := f.workflowDeploy(t, shaA, "ghcr.io/racso/web:"+shaA); rr.Code != http.StatusAccepted {
		t.Fatalf("expired approval must not deploy: %d %s", rr.Code, rr.Body.String())
	}
}

func TestApprovalHeldImageGoneAsksForRerun(t *testing.T) {
	f := newApprovalFixture(t)
	f.workflowDeploy(t, shaA, "ghcr.io/racso/web:"+shaA)
	f.m.container.images = map[string]bool{} // garbage-collected
	rr := f.approve(t, "web", shaA, f.change)
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "re-run the workflow") {
		t.Fatalf("expected a re-run answer: %d %s", rr.Code, rr.Body.String())
	}
	// The approval stays valid for the re-run.
	f.m.container.images = nil
	if rr := f.workflowDeploy(t, shaA, "ghcr.io/racso/web:"+shaA); rr.Code != http.StatusOK {
		t.Fatalf("re-run within the hour should deploy: %d %s", rr.Code, rr.Body.String())
	}
}

func TestApprovalStaticHeldThenPublished(t *testing.T) {
	f := newApprovalFixture(t)
	siteToken := mkToken(t, f.srv, "site", "change")
	rr := f.staticUpload(t, shaA)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("unapproved upload should be held: %d %s", rr.Code, rr.Body.String())
	}
	if len(f.m.static.deployCalls) != 0 || len(f.m.static.stageCalls) != 1 {
		t.Fatalf("held upload is staged, not published: deploys=%d stages=%d", len(f.m.static.deployCalls), len(f.m.static.stageCalls))
	}
	rr = f.approve(t, "site", shaA, siteToken)
	if rr.Code != http.StatusOK || len(f.m.static.rollbackCalls) != 1 || f.m.static.rollbackCalls[0].DepID != f.m.static.stageCalls[0].DepID {
		t.Fatalf("approval should publish the staged version: %d %s", rr.Code, rr.Body.String())
	}
	// Approval first: the next upload of that commit publishes directly.
	f.approve(t, "site", shaB, siteToken)
	if rr := f.staticUpload(t, shaB); rr.Code != http.StatusOK || len(f.m.static.deployCalls) != 1 {
		t.Fatalf("approved upload should publish: %d %s", rr.Code, rr.Body.String())
	}
}

func TestApprovalRules(t *testing.T) {
	f := newApprovalFixture(t)
	observe := mkToken(t, f.srv, "web", "observe")
	wantCode(t, f.approve(t, "web", shaA, observe), http.StatusForbidden, "observe cannot approve")
	wantCode(t, f.approve(t, "web", "abc123", f.change), http.StatusBadRequest, "short sha refused")

	// Token deploys are governed by the token level, not by the gate.
	rr := do(t, f.srv, "POST", "/projects/web/deploy", map[string]string{"image": "ghcr.io/racso/web:x"}, f.change)
	wantCode(t, rr, http.StatusOK, "change token deploys without approval")

	// Turning the gate off needs Admin.
	wantCode(t, do(t, f.srv, "PATCH", "/projects/web", map[string]interface{}{"requires_approval": false}, f.change), http.StatusForbidden, "change cannot toggle the gate")
	wantCode(t, do(t, f.srv, "PATCH", "/projects/web", map[string]interface{}{"requires_approval": false}, globalToken), http.StatusOK, "admin toggles the gate")
	if p, _ := f.st.GetProject("web"); p.RequiresApproval {
		t.Fatalf("gate should be off")
	}
	// Without the gate, approving is refused and workflow builds deploy.
	wantCode(t, f.approve(t, "web", shaA, f.change), http.StatusConflict, "approve on an ungated project")
	wantCode(t, f.workflowDeploy(t, shaA, "ghcr.io/racso/web:"+shaA), http.StatusOK, "ungated workflow deploy")
}

func TestApprovalGateNeedsCommitInToken(t *testing.T) {
	f := newApprovalFixture(t)
	rr := f.workflowDeploy(t, "", "ghcr.io/racso/web:x")
	wantCode(t, rr, http.StatusForbidden, "no sha claim on a gated project")
}
