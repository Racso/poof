package server_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/racso/poof/server"
	"github.com/racso/poof/store"
)

// tokenFixture: projects web and api, plus a token of each level for web.
type tokenFixture struct {
	srv      *server.Server
	st       *store.Store
	dataDir  string
	observe  string
	change   string
	apiToken string // change token for api
}

func mkToken(t *testing.T, srv *server.Server, project, level string) string {
	t.Helper()
	rr := do(t, srv, "POST", "/tokens", map[string]string{"project": project, "level": level, "name": "t"}, globalToken)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create token: %d %s", rr.Code, rr.Body.String())
	}
	var out map[string]interface{}
	decode(t, rr, &out)
	return out["token"].(string)
}

func newTokenFixture(t *testing.T) *tokenFixture {
	t.Helper()
	srv, st, mocks := newTestServer(t)
	for _, n := range []string{"web", "api"} {
		if err := st.CreateProject(store.Project{
			Name: n, Domain: n + ".rac.so", Image: "img", Repo: "racso/" + n, Branch: "main", Port: 80,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return &tokenFixture{
		srv: srv, st: st, dataDir: mocks.dataDir,
		observe:  mkToken(t, srv, "web", "observe"),
		change:   mkToken(t, srv, "web", "change"),
		apiToken: mkToken(t, srv, "api", "change"),
	}
}

func wantCode(t *testing.T, rr interface{ Result() *http.Response }, want int, what string) {
	t.Helper()
	if got := rr.Result().StatusCode; got != want {
		t.Errorf("%s: got %d, want %d", what, got, want)
	}
}

func TestTokenCreateListRevoke(t *testing.T) {
	f := newTokenFixture(t)

	rr := do(t, f.srv, "POST", "/tokens", map[string]string{"project": "web", "level": "change", "name": "ci"}, globalToken)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	var created map[string]interface{}
	decode(t, rr, &created)
	tok, _ := created["token"].(string)
	if !strings.HasPrefix(tok, "poofp_") || len(tok) < 40 {
		t.Fatalf("token format: %q", tok)
	}
	id := int64(created["id"].(float64))

	// The hash is what is stored, never the plaintext.
	sum := sha256.Sum256([]byte(tok))
	if got, _ := f.st.TokenByHash(hex.EncodeToString(sum[:])); got == nil || got.ID != id {
		t.Errorf("token not stored under its sha256")
	}
	if got, _ := f.st.TokenByHash(tok); got != nil {
		t.Errorf("plaintext token must not be a stored value")
	}

	// Listing never shows the secret, and filters by project.
	rr = do(t, f.srv, "GET", "/tokens?project=web", nil, globalToken)
	if rr.Code != 200 {
		t.Fatalf("list: %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), tok) || strings.Contains(rr.Body.String(), "hash") || strings.Contains(rr.Body.String(), "poofp_") {
		t.Errorf("list leaks token material: %s", rr.Body.String())
	}
	var list []map[string]interface{}
	decode(t, rr, &list)
	if len(list) != 3 {
		t.Errorf("web tokens: got %d, want 3", len(list))
	}
	rr = do(t, f.srv, "GET", "/tokens?project=api", nil, globalToken)
	decode(t, rr, &list)
	if len(list) != 1 || list[0]["project"] != "api" || list[0]["level"] != "change" {
		t.Errorf("api list: %v", list)
	}

	// Validation.
	wantCode(t, do(t, f.srv, "POST", "/tokens", map[string]string{"project": "nope", "level": "change"}, globalToken), 404, "unknown project")
	wantCode(t, do(t, f.srv, "POST", "/tokens", map[string]string{"project": "web", "level": "admin"}, globalToken), 400, "admin level")
	wantCode(t, do(t, f.srv, "POST", "/tokens", map[string]string{"project": "web", "level": ""}, globalToken), 400, "empty level")

	// Use stamps last_used_at.
	wantCode(t, do(t, f.srv, "GET", "/projects/web", nil, tok), 200, "use")
	ts, _ := f.st.ListTokens("web")
	stamped := false
	for _, x := range ts {
		if x.ID == id && x.LastUsedAt != nil {
			stamped = true
		}
	}
	if !stamped {
		t.Errorf("last_used_at not updated")
	}

	// Revoke, then the token is dead.
	wantCode(t, do(t, f.srv, "DELETE", "/tokens/999", nil, globalToken), 404, "revoke unknown")
	wantCode(t, do(t, f.srv, "DELETE", "/tokens/"+itoa(id), nil, globalToken), 200, "revoke")
	wantCode(t, do(t, f.srv, "GET", "/projects/web", nil, tok), 401, "revoked token")
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestTokenManagementIsAdminOnly(t *testing.T) {
	f := newTokenFixture(t)
	body := map[string]string{"project": "web", "level": "observe"}
	for _, tok := range []string{f.observe, f.change} {
		wantCode(t, do(t, f.srv, "POST", "/tokens", body, tok), 403, "create")
		wantCode(t, do(t, f.srv, "GET", "/tokens", nil, tok), 403, "list")
		wantCode(t, do(t, f.srv, "DELETE", "/tokens/1", nil, tok), 403, "revoke")
	}
	wantCode(t, do(t, f.srv, "GET", "/tokens", nil, ""), 401, "anonymous")
	wantCode(t, do(t, f.srv, "GET", "/tokens", nil, "poofp_bogus"), 401, "bogus token")
}

func TestObserveToken(t *testing.T) {
	f := newTokenFixture(t)
	for _, path := range []string{
		"/projects/web", "/projects/web/logs", "/projects/web/env", "/projects/web/volumes",
		"/projects/web/networks", "/projects/web/caddy", "/projects/web/ci", "/version",
	} {
		rr := do(t, f.srv, "GET", path, nil, f.observe)
		if rr.Code == 401 || rr.Code == 403 {
			t.Errorf("GET %s: %d %s", path, rr.Code, rr.Body.String())
		}
	}
	rr := do(t, f.srv, "PUT", "/projects/web/env", map[string]string{"A": "1"}, f.observe)
	if rr.Code != 403 || !strings.Contains(rr.Body.String(), "change") {
		t.Errorf("env set: %d %s", rr.Code, rr.Body.String())
	}
	wantCode(t, do(t, f.srv, "POST", "/projects/web/deploy", map[string]string{"image": "x"}, f.observe), 403, "deploy")
	wantCode(t, do(t, f.srv, "POST", "/projects/web/pause", nil, f.observe), 403, "pause")
	wantCode(t, do(t, f.srv, "GET", "/projects/api", nil, f.observe), 403, "other project")
}

func TestChangeToken(t *testing.T) {
	f := newTokenFixture(t)
	c := f.change

	wantCode(t, do(t, f.srv, "PUT", "/projects/web/env", map[string]string{"A": "1"}, c), 200, "env set")
	wantCode(t, do(t, f.srv, "DELETE", "/projects/web/env/A", nil, c), 200, "env unset")
	wantCode(t, do(t, f.srv, "POST", "/projects/web/pause", nil, c), 200, "pause")
	wantCode(t, do(t, f.srv, "POST", "/projects/web/resume", nil, c), 200, "resume")
	rr := do(t, f.srv, "POST", "/projects/web/deploy", map[string]string{"image": "ghcr.io/racso/web:abc"}, c)
	if rr.Code == 401 || rr.Code == 403 {
		t.Errorf("deploy: %d %s", rr.Code, rr.Body.String())
	}
	wantCode(t, do(t, f.srv, "POST", "/projects/web/volumes", map[string]string{"mount": "/app/data"}, c), 201, "managed volume")
	wantCode(t, do(t, f.srv, "PATCH", "/projects/web", map[string]interface{}{"branch": "dev", "port": 8080}, c), 200, "patch branch+port")

	// Reaching outside the project is refused.
	rr = do(t, f.srv, "PATCH", "/projects/web", map[string]interface{}{"domain": "x.rac.so"}, c)
	if rr.Code != 403 || !strings.Contains(rr.Body.String(), "domain") {
		t.Errorf("patch domain: %d %s", rr.Code, rr.Body.String())
	}
	p, _ := f.st.GetProject("web")
	if p.Domain != "web.rac.so" {
		t.Errorf("domain changed to %s", p.Domain)
	}
	wantCode(t, do(t, f.srv, "PUT", "/projects/web/caddy", map[string]string{"content": "respond ok"}, c), 403, "caddy set")
	wantCode(t, do(t, f.srv, "DELETE", "/projects/web/caddy", nil, c), 403, "caddy delete")
	wantCode(t, do(t, f.srv, "GET", "/networks", nil, c), 403, "networks")
	wantCode(t, do(t, f.srv, "POST", "/networks", map[string]string{"name": "n"}, c), 403, "net create")
	wantCode(t, do(t, f.srv, "POST", "/projects", map[string]string{"name": "new"}, c), 403, "create project")
	wantCode(t, do(t, f.srv, "DELETE", "/projects/web", nil, c), 403, "delete project")
	wantCode(t, do(t, f.srv, "POST", "/projects/web/clone", map[string]string{"suffix": "x"}, c), 403, "clone")
	wantCode(t, do(t, f.srv, "POST", "/tokens", map[string]string{"project": "web", "level": "change"}, c), 403, "token create")
	wantCode(t, do(t, f.srv, "GET", "/config", nil, c), 403, "config")
	wantCode(t, do(t, f.srv, "POST", "/gc", nil, c), 403, "gc")
	wantCode(t, do(t, f.srv, "GET", "/logs/server", nil, c), 403, "server logs")

	// Another project is off limits, including deploy.
	wantCode(t, do(t, f.srv, "PUT", "/projects/api/env", map[string]string{"A": "1"}, c), 403, "other env")
	wantCode(t, do(t, f.srv, "POST", "/projects/api/deploy", map[string]string{"image": "x"}, c), 403, "other deploy")
	wantCode(t, do(t, f.srv, "GET", "/projects/api", nil, c), 403, "other get")

	// Host-path volumes are Admin only, add and remove.
	host := f.dataDir + "/static/site"
	wantCode(t, do(t, f.srv, "POST", "/projects/web/volumes", map[string]string{"mount": host + ":/srv"}, c), 403, "host-path add")
	rr = do(t, f.srv, "POST", "/projects/web/volumes", map[string]string{"mount": host + ":/srv"}, globalToken)
	if rr.Code != 201 {
		t.Fatalf("admin host-path add: %d %s", rr.Code, rr.Body.String())
	}
	var v map[string]interface{}
	decode(t, rr, &v)
	id := itoa(int64(v["id"].(float64)))
	wantCode(t, do(t, f.srv, "DELETE", "/projects/web/volumes/"+id, nil, c), 403, "host-path remove")
	wantCode(t, do(t, f.srv, "DELETE", "/projects/web/volumes/"+id, nil, globalToken), 200, "admin host-path remove")
}

func TestListProjectsFilteredForProjectToken(t *testing.T) {
	f := newTokenFixture(t)
	for _, tok := range []string{f.observe, f.change} {
		var list []map[string]interface{}
		rr := do(t, f.srv, "GET", "/projects", nil, tok)
		decode(t, rr, &list)
		if len(list) != 1 || list[0]["name"] != "web" {
			t.Errorf("filtered list: %v", list)
		}
	}
	var list []map[string]interface{}
	decode(t, do(t, f.srv, "GET", "/projects", nil, globalToken), &list)
	if len(list) != 2 {
		t.Errorf("admin list: got %d, want 2", len(list))
	}
}

func TestEnvCopyNeedsChangeOnBoth(t *testing.T) {
	f := newTokenFixture(t)
	wantCode(t, do(t, f.srv, "POST", "/projects/web/env/copy-to/api", nil, f.change), 403, "copy to other project")
	wantCode(t, do(t, f.srv, "POST", "/projects/api/env/copy-to/web", nil, f.change), 403, "copy from other project")
	wantCode(t, do(t, f.srv, "POST", "/projects/web/env/copy-to/web", nil, f.change), 200, "copy to self")
	wantCode(t, do(t, f.srv, "POST", "/projects/web/env/copy-to/api", nil, globalToken), 200, "admin copy")
}

func TestRemovingProjectDeletesItsTokens(t *testing.T) {
	f := newTokenFixture(t)
	wantCode(t, do(t, f.srv, "DELETE", "/projects/web", nil, globalToken), 200, "delete project")
	ts, _ := f.st.ListTokens("web")
	if len(ts) != 0 {
		t.Errorf("tokens left: %v", ts)
	}
	wantCode(t, do(t, f.srv, "GET", "/projects/web", nil, f.change), 401, "token after project removal")
}

func TestHostPathVolumeRestriction(t *testing.T) {
	f := newTokenFixture(t)
	d := f.dataDir
	for _, host := range []string{"/var/run/docker.sock", "/", d + "/../etc", d, d + "/", "relative/path", "/etc"} {
		rr := do(t, f.srv, "POST", "/projects/web/volumes", map[string]string{"mount": host + ":/x"}, globalToken)
		if rr.Code != 400 {
			t.Errorf("host path %q: got %d, want 400 (%s)", host, rr.Code, rr.Body.String())
		}
	}
	// A managed container path cannot climb out of the project directory.
	wantCode(t, do(t, f.srv, "POST", "/projects/web/volumes", map[string]string{"mount": "/../../etc"}, globalToken), 400, "managed escape")
	wantCode(t, do(t, f.srv, "POST", "/projects/web/volumes", map[string]string{"mount": d + "/static/ohgg-live:/srv"}, globalToken), 201, "path inside data dir")
}
