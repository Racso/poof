package store

import (
	"database/sql"
	"fmt"
	"log"
	"net"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

// CI modes select the shape of the GitHub Actions workflow Poof! commits.
//   - managed:  the workflow runs on its own (push-triggered); current default.
//   - callable: the workflow is a reusable workflow (on: workflow_call),
//     meant to be invoked from a user-owned outer workflow that adds
//     surrounding steps (tests, lint, matrix builds, etc.).
//
// CIMode is irrelevant when CI is false; persisted defaults to "managed".
const (
	CIModeManaged  = "managed"
	CIModeCallable = "callable"
)

type Project struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Domain   string `json:"domain"`
	Image    string `json:"image"`
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	Port     int    `json:"port"`
	Folder   string `json:"folder"`
	Static   string `json:"static"`
	Build    bool   `json:"build"`
	CI       bool   `json:"ci"`
	CIMode   string `json:"ci_mode"`
	Paused   bool   `json:"paused"`
	External string `json:"external"`
	// RequiresApproval gates workflow (OIDC) deploys on a commit approval
	// (card #1151 item 1). Set only through SetProjectRequiresApproval.
	RequiresApproval bool      `json:"requires_approval"`
	CreatedAt        time.Time `json:"created_at"`
}

// IsExternal reports whether this project routes to a container Poof does not
// manage, instead of deploying one of its own. External projects have no
// image, repo, or CI: Poof owns the domain and the routing, nothing else.
func (p Project) IsExternal() bool { return p.External != "" }

// HasRemoteUpstream reports whether an external project's upstream is an IP
// address rather than a container name: a service on another machine, reached
// over the network (e.g. a private network between hosts). There is no
// container to inspect or attach to a Docker network, so Poof only routes it.
func (p Project) HasRemoteUpstream() bool {
	return p.IsExternal() && net.ParseIP(p.External) != nil
}

// Upstream is the host:port Caddy proxies to — the project's own container
// normally, or the named external container when set.
func (p Project) Upstream() string {
	host := ContainerPrefix + p.Name
	if p.IsExternal() {
		host = p.External
	}
	return fmt.Sprintf("%s:%d", host, p.Port)
}

// IsStatic returns true if the project is a static site or SPA.
func (p Project) IsStatic() bool {
	return p.Static == "static" || p.Static == "spa"
}

type Volume struct {
	ID            int64     `json:"id"`
	Project       string    `json:"project"`
	HostPath      string    `json:"host_path"`
	ContainerPath string    `json:"container_path"`
	Managed       bool      `json:"managed"`
	CreatedAt     time.Time `json:"created_at"`
}

// Network is a Poof-managed Docker network definition. The name is the Docker
// network name; Internal mirrors `docker network create --internal`.
type Network struct {
	Name      string    `json:"name"`
	Internal  bool      `json:"internal"`
	CreatedAt time.Time `json:"created_at"`
}

type Redirect struct {
	ID         int64     `json:"id"`
	FromDomain string    `json:"from"`
	ToDomain   string    `json:"to"`
	CreatedAt  time.Time `json:"created_at"`
}

// WildcardCertificate registers a zone (e.g. "rac.so") whose direct
// subdomains are all served under one *.<zone> certificate instead of one
// certificate per host. Every certificate is published in Certificate
// Transparency logs, so per-host certificates make the full list of a zone's
// hostnames public; a single wildcard publishes only the zone.
//
// A wildcard can only be obtained through the ACME DNS-01 challenge, so the
// zone carries the Caddy DNS provider module to use and the name of the
// environment variable, inside the Caddy container, that holds its API token.
type WildcardCertificate struct {
	Zone        string    `json:"zone"`
	DNSProvider string    `json:"dns_provider"`
	TokenEnv    string    `json:"token_env"`
	CreatedAt   time.Time `json:"created_at"`
}

type Deployment struct {
	ID         int64     `json:"id"`
	ProjectID  int64     `json:"project_id"`
	Project    string    `json:"project"`
	Image      string    `json:"image"`
	Status     string    `json:"status"`
	DeployedAt time.Time `json:"deployed_at"`
}

// GCKeepDefault is the retention used when nothing has been configured.
const GCKeepDefault = 3

const (
	settingGCKeep     = "gc-keep"
	settingGCDisabled = "gc-disabled"
)

// GCConfig is the image-retention policy. There is exactly one, and it applies
// to every project: keep the N newest tags per image repo, plus anything a
// running container needs.
type GCConfig struct {
	Keep     int  `json:"keep"`
	Disabled bool `json:"disabled,omitempty"`
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS projects (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			name       TEXT UNIQUE NOT NULL,
			domain     TEXT NOT NULL,
			image      TEXT NOT NULL,
			repo       TEXT NOT NULL,
			branch     TEXT NOT NULL,
			port       INTEGER NOT NULL,
			token      TEXT NOT NULL,
			folder     TEXT NOT NULL DEFAULT '',
			static     TEXT NOT NULL DEFAULT '',
			build      INTEGER NOT NULL DEFAULT 0,
			ci         INTEGER NOT NULL DEFAULT 1,
			ci_mode    TEXT NOT NULL DEFAULT 'managed',
			paused     INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS deployments (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			project_id  INTEGER NOT NULL,
			image       TEXT NOT NULL,
			status      TEXT NOT NULL DEFAULT 'success',
			deployed_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS env_vars (
			project TEXT NOT NULL,
			key     TEXT NOT NULL,
			value   TEXT NOT NULL,
			PRIMARY KEY (project, key),
			FOREIGN KEY (project) REFERENCES projects(name) ON DELETE CASCADE
		);

		CREATE TABLE IF NOT EXISTS redirects (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			from_domain TEXT NOT NULL UNIQUE,
			to_domain   TEXT NOT NULL,
			created_at  DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS volumes (
			id             INTEGER PRIMARY KEY AUTOINCREMENT,
			project        TEXT NOT NULL,
			host_path      TEXT NOT NULL,
			container_path TEXT NOT NULL,
			managed        BOOLEAN NOT NULL DEFAULT 0,
			created_at     DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (project) REFERENCES projects(name) ON DELETE CASCADE
		);

		CREATE TABLE IF NOT EXISTS networks (
			name       TEXT PRIMARY KEY,
			internal   INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS network_members (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			network    TEXT NOT NULL,
			member     TEXT NOT NULL,
			kind       TEXT NOT NULL DEFAULT 'project',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE (network, member, kind)
		);

		CREATE TABLE IF NOT EXISTS settings (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS caddy_snippets (
			project TEXT PRIMARY KEY,
			content TEXT NOT NULL,
			FOREIGN KEY (project) REFERENCES projects(name) ON DELETE CASCADE
		);

		CREATE TABLE IF NOT EXISTS api_tokens (
			id           INTEGER PRIMARY KEY AUTOINCREMENT,
			project      TEXT NOT NULL,
			level        TEXT NOT NULL,
			name         TEXT NOT NULL DEFAULT '',
			token_hash   TEXT NOT NULL UNIQUE,
			created_at   DATETIME DEFAULT CURRENT_TIMESTAMP,
			last_used_at DATETIME
		);

		CREATE TABLE IF NOT EXISTS wildcard_certificates (
			zone         TEXT PRIMARY KEY,
			dns_provider TEXT NOT NULL,
			token_env    TEXT NOT NULL,
			created_at   DATETIME DEFAULT CURRENT_TIMESTAMP
		);
	`)
	if err != nil {
		return err
	}

	// Incremental column migrations for pre-existing databases.
	s.db.Exec(`ALTER TABLE projects ADD COLUMN folder TEXT NOT NULL DEFAULT ''`)
	s.db.Exec(`ALTER TABLE projects ADD COLUMN static TEXT NOT NULL DEFAULT ''`)
	s.db.Exec(`ALTER TABLE projects ADD COLUMN build INTEGER NOT NULL DEFAULT 0`)
	s.db.Exec(`ALTER TABLE projects ADD COLUMN ci INTEGER NOT NULL DEFAULT 1`)
	s.db.Exec(`ALTER TABLE projects ADD COLUMN ci_mode TEXT NOT NULL DEFAULT 'managed'`)
	s.db.Exec(`ALTER TABLE projects ADD COLUMN paused INTEGER NOT NULL DEFAULT 0`)
	// Per-repo deploy tokens (POOF_TOKEN) were retired in v0.42: deploys
	// authenticate with GitHub OIDC. Drop the table and any token copy.
	s.db.Exec(`DROP TABLE IF EXISTS repo_tokens`)
	s.db.Exec(`UPDATE projects SET token = '' WHERE token != ''`)
	s.db.Exec(`ALTER TABLE projects ADD COLUMN external TEXT NOT NULL DEFAULT ''`)
	// Subpath routing was removed; drop the column where it still exists.
	s.db.Exec(`ALTER TABLE projects DROP COLUMN subpath`)

	// Retention collapsed from per-project GC policies to one global setting.
	// Carry the old global row's keep_count over, then drop the table.
	if err := s.migrateGCPolicies(); err != nil {
		return fmt.Errorf("gc-policy migration: %w", err)
	}

	// Structural migration: add project IDs, rewrite deployments table.
	if err := s.migrateProjectIDs(); err != nil {
		return fmt.Errorf("project-id migration: %w", err)
	}

	// Commit approvals (card #1151 item 1). After the structural migration,
	// which rebuilds both tables without these columns.
	s.db.Exec(`ALTER TABLE projects ADD COLUMN requires_approval INTEGER NOT NULL DEFAULT 0`)
	s.db.Exec(`ALTER TABLE deployments ADD COLUMN commit_sha TEXT NOT NULL DEFAULT ''`)
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS commit_approvals (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		project    TEXT NOT NULL,
		commit_sha TEXT NOT NULL,
		created_at DATETIME NOT NULL,
		expires_at DATETIME NOT NULL,
		used_at    DATETIME
	)`); err != nil {
		return fmt.Errorf("create commit_approvals: %w", err)
	}

	_, err = s.db.Exec(`PRAGMA foreign_keys = ON`)
	return err
}

// migrateGCPolicies collapses the old per-project gc_policies table into the
// single global GC setting. Only the global ("*") row carried meaning in
// practice; per-project overrides and the time-based condition were removed.
// Idempotent: the table is dropped once carried over, and a database that
// never had it is untouched.
func (s *Store) migrateGCPolicies() error {
	var exists int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'gc_policies'`,
	).Scan(&exists)
	if err != nil {
		return err
	}
	if exists == 0 {
		return nil
	}

	// Only carry over if the new setting has not been written yet, so a
	// re-created legacy table can never clobber a deliberate later change.
	if cur, _ := s.GetSetting(settingGCKeep); cur == "" {
		var keep sql.NullInt64
		var disabled int
		err := s.db.QueryRow(
			`SELECT keep_count, disabled FROM gc_policies WHERE project = '*'`,
		).Scan(&keep, &disabled)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil {
			c := GCConfig{Keep: GCKeepDefault, Disabled: disabled != 0}
			if keep.Valid {
				c.Keep = int(keep.Int64)
			}
			if err := s.SetGCConfig(c); err != nil {
				return err
			}
			log.Printf("gc: migrated global policy to settings (keep=%d disabled=%v)", c.Keep, c.Disabled)
		}
	}

	_, err = s.db.Exec(`DROP TABLE gc_policies`)
	return err
}

// migrateProjectIDs converts the legacy schema (projects keyed by name,
// deployments referencing project by name with ON DELETE CASCADE) to the new
// schema (projects with autoincrement id, deployments referencing project_id,
// no cascade). This is a one-time, idempotent migration.
func (s *Store) migrateProjectIDs() error {
	// Detect old schema: deployments table has a TEXT 'project' column.
	var hasOldCol int
	if err := s.db.QueryRow(`
		SELECT COUNT(*) FROM pragma_table_info('deployments')
		WHERE name = 'project'
	`).Scan(&hasOldCol); err != nil {
		return fmt.Errorf("check schema: %w", err)
	}
	if hasOldCol == 0 {
		return nil // Fresh DB or already migrated.
	}

	// FK checks must be off to DROP and recreate referenced tables.
	if _, err := s.db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("disable fk: %w", err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// --- Recreate projects with autoincrement id ---
	if _, err := tx.Exec(`CREATE TABLE projects_new (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		name       TEXT UNIQUE NOT NULL,
		domain     TEXT NOT NULL,
		image      TEXT NOT NULL,
		repo       TEXT NOT NULL,
		branch     TEXT NOT NULL,
		port       INTEGER NOT NULL,
		token      TEXT NOT NULL,
		folder     TEXT NOT NULL DEFAULT '',
		static     TEXT NOT NULL DEFAULT '',
		build      INTEGER NOT NULL DEFAULT 0,
		ci         INTEGER NOT NULL DEFAULT 1,
		ci_mode    TEXT NOT NULL DEFAULT 'managed',
		paused     INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		return fmt.Errorf("create projects_new: %w", err)
	}
	if _, err := tx.Exec(`
		INSERT INTO projects_new (name, domain, image, repo, branch, port, token, folder, static, build, ci, ci_mode, paused, created_at)
		SELECT name, domain, image, repo, branch, port, token, folder, static, build, ci, ci_mode, paused, created_at
		FROM projects
	`); err != nil {
		return fmt.Errorf("copy projects: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE projects`); err != nil {
		return fmt.Errorf("drop projects: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE projects_new RENAME TO projects`); err != nil {
		return fmt.Errorf("rename projects: %w", err)
	}

	// --- Recreate deployments with project_id (no FK, no cascade) ---
	if _, err := tx.Exec(`CREATE TABLE deployments_new (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		project_id  INTEGER NOT NULL,
		image       TEXT NOT NULL,
		status      TEXT NOT NULL DEFAULT 'success',
		deployed_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		return fmt.Errorf("create deployments_new: %w", err)
	}
	// Resolve project name → id. Orphan deployments (project already deleted
	// under the old CASCADE regime) are silently dropped.
	if _, err := tx.Exec(`
		INSERT INTO deployments_new (id, project_id, image, status, deployed_at)
		SELECT d.id, p.id, d.image, d.status, d.deployed_at
		FROM deployments d
		JOIN projects p ON d.project = p.name
	`); err != nil {
		return fmt.Errorf("copy deployments: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE deployments`); err != nil {
		return fmt.Errorf("drop deployments: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE deployments_new RENAME TO deployments`); err != nil {
		return fmt.Errorf("rename deployments: %w", err)
	}

	return tx.Commit()
}

// --- Projects ---

func (s *Store) CreateProject(p Project) error {
	if p.CIMode == "" {
		p.CIMode = CIModeManaged
	}
	_, err := s.db.Exec(
		`INSERT INTO projects (name, domain, image, repo, branch, port, token, folder, static, build, ci, ci_mode, external)
		 VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?)`,
		p.Name, p.Domain, p.Image, p.Repo, p.Branch, p.Port, p.Folder, p.Static, p.Build, p.CI, p.CIMode, p.External,
	)
	if err != nil {
		return fmt.Errorf("create project: %w", err)
	}
	return nil
}

func (s *Store) GetProject(name string) (*Project, error) {
	p := &Project{}
	err := s.db.QueryRow(
		`SELECT id, name, domain, image, repo, branch, port, folder, static, build, ci, ci_mode, paused, external, requires_approval, created_at
		 FROM projects WHERE name = ?`, name,
	).Scan(&p.ID, &p.Name, &p.Domain, &p.Image, &p.Repo, &p.Branch, &p.Port, &p.Folder, &p.Static, &p.Build, &p.CI, &p.CIMode, &p.Paused, &p.External, &p.RequiresApproval, &p.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	return p, nil
}

func (s *Store) ListProjects() ([]Project, error) {
	rows, err := s.db.Query(
		`SELECT id, name, domain, image, repo, branch, port, folder, static, build, ci, ci_mode, paused, external, requires_approval, created_at
		 FROM projects ORDER BY name`,
	)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var projects []Project
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Domain, &p.Image, &p.Repo, &p.Branch, &p.Port, &p.Folder, &p.Static, &p.Build, &p.CI, &p.CIMode, &p.Paused, &p.External, &p.RequiresApproval, &p.CreatedAt); err != nil {
			return nil, err
		}
		projects = append(projects, p)
	}
	return projects, rows.Err()
}

func (s *Store) CountProjectsForRepo(repo string) (int, error) {
	var count int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM projects WHERE repo = ?`, repo,
	).Scan(&count)
	return count, err
}

// CountCIEnabledProjectsForRepo counts projects in the same repo that have
// CI enabled, excluding the named project. Used to decide whether it's safe
// to remove shared repo secrets.
func (s *Store) CountCIEnabledProjectsForRepo(repo, excludeName string) (int, error) {
	var count int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM projects WHERE repo = ? AND ci = 1 AND name != ?`, repo, excludeName,
	).Scan(&count)
	return count, err
}

func (s *Store) UpdateProject(p Project) error {
	if p.CIMode == "" {
		p.CIMode = CIModeManaged
	}
	_, err := s.db.Exec(
		`UPDATE projects SET domain=?, image=?, repo=?, branch=?, port=?, folder=?, static=?, build=?, ci=?, ci_mode=?, external=? WHERE name=?`,
		p.Domain, p.Image, p.Repo, p.Branch, p.Port, p.Folder, p.Static, p.Build, p.CI, p.CIMode, p.External, p.Name,
	)
	return err
}

// SetProjectPaused flips the pause flag. Deliberately separate from
// UpdateProject so configuration changes can never toggle pause state.
func (s *Store) SetProjectPaused(name string, paused bool) error {
	_, err := s.db.Exec(`UPDATE projects SET paused = ? WHERE name = ?`, paused, name)
	return err
}

func (s *Store) DeleteProject(name string) error {
	// Tokens and approvals are scoped to the project and die with it.
	if _, err := s.db.Exec(`DELETE FROM api_tokens WHERE project = ?`, name); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM commit_approvals WHERE project = ?`, name); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM projects WHERE name = ?`, name)
	return err
}

// --- Deployments ---

func (s *Store) RecordDeployment(project, image, status string) (int64, error) {
	var projectID int64
	if err := s.db.QueryRow(
		`SELECT id FROM projects WHERE name = ?`, project,
	).Scan(&projectID); err != nil {
		return 0, fmt.Errorf("record deployment: project %q: %w", project, err)
	}
	res, err := s.db.Exec(
		`INSERT INTO deployments (project_id, image, status) VALUES (?, ?, ?)`,
		projectID, image, status,
	)
	if err != nil {
		return 0, fmt.Errorf("record deployment: %w", err)
	}
	return res.LastInsertId()
}

func (s *Store) UpdateDeploymentStatus(id int64, status string) error {
	_, err := s.db.Exec(`UPDATE deployments SET status = ? WHERE id = ?`, status, id)
	return err
}

// LastDeployment returns the most recent deployment for a project.
func (s *Store) LastDeployment(project string) (*Deployment, error) {
	d := &Deployment{}
	err := s.db.QueryRow(
		`SELECT d.id, d.project_id, p.name, d.image, d.status, d.deployed_at
		 FROM deployments d
		 JOIN projects p ON d.project_id = p.id
		 WHERE p.name = ? AND d.status NOT IN ('held', 'released')
		 ORDER BY d.id DESC LIMIT 1`, project,
	).Scan(&d.ID, &d.ProjectID, &d.Project, &d.Image, &d.Status, &d.DeployedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("last deployment: %w", err)
	}
	return d, nil
}

// PreviousDeployment returns the second-to-last successful deployment (for rollback).
// Uses ORDER BY d.id DESC (not deployed_at) because SQLite timestamps have second
// resolution and multiple deployments in the same second would be non-deterministic.
func (s *Store) PreviousDeployment(project string) (*Deployment, error) {
	d := &Deployment{}
	err := s.db.QueryRow(
		`SELECT d.id, d.project_id, p.name, d.image, d.status, d.deployed_at
		 FROM deployments d
		 JOIN projects p ON d.project_id = p.id
		 WHERE p.name = ? AND d.status = 'success'
		 ORDER BY d.id DESC LIMIT 1 OFFSET 1`, project,
	).Scan(&d.ID, &d.ProjectID, &d.Project, &d.Image, &d.Status, &d.DeployedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("previous deployment: %w", err)
	}
	return d, nil
}

func (s *Store) ListDeployments(project string, limit int) ([]Deployment, error) {
	if limit <= 0 {
		limit = -1 // SQLite: -1 means no limit.
	}
	rows, err := s.db.Query(
		`SELECT d.id, d.project_id, p.name, d.image, d.status, d.deployed_at
		 FROM deployments d
		 JOIN projects p ON d.project_id = p.id
		 WHERE p.name = ?
		 ORDER BY d.deployed_at DESC LIMIT ?`, project, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list deployments: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var deployments []Deployment
	for rows.Next() {
		var d Deployment
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.Project, &d.Image, &d.Status, &d.DeployedAt); err != nil {
			return nil, err
		}
		deployments = append(deployments, d)
	}
	return deployments, rows.Err()
}

// ListOrphanDeploymentImages returns distinct Docker image refs from
// deployments whose project has been deleted or converted to static.
// These images are Poof-managed but no longer associated with an active
// container project — safe candidates for cleanup.
func (s *Store) ListOrphanDeploymentImages() ([]string, error) {
	rows, err := s.db.Query(`
		SELECT DISTINCT d.image FROM deployments d
		LEFT JOIN projects p ON d.project_id = p.id
		WHERE d.image != 'static'
		  AND (p.id IS NULL OR p.static != '')
	`)
	if err != nil {
		return nil, fmt.Errorf("list orphan images: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var images []string
	for rows.Next() {
		var img string
		if err := rows.Scan(&img); err != nil {
			return nil, err
		}
		images = append(images, img)
	}
	return images, rows.Err()
}

// --- Env Vars ---

func (s *Store) SetEnvVar(project, key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO env_vars (project, key, value) VALUES (?, ?, ?)
		 ON CONFLICT(project, key) DO UPDATE SET value = excluded.value`,
		project, key, value,
	)
	return err
}

func (s *Store) UnsetEnvVar(project, key string) error {
	_, err := s.db.Exec(`DELETE FROM env_vars WHERE project = ? AND key = ?`, project, key)
	return err
}

func (s *Store) GetEnvVars(project string) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT key, value FROM env_vars WHERE project = ?`, project)
	if err != nil {
		return nil, fmt.Errorf("get env vars: %w", err)
	}
	defer func() { _ = rows.Close() }()

	vars := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		vars[k] = v
	}
	return vars, rows.Err()
}

// CopyEnvVars copies env vars from source to target. If keys is nil or
// contains "*", all vars are copied. Otherwise only the listed keys.
// Returns the list of keys that were actually copied.
func (s *Store) CopyEnvVars(source, target string, keys []string) ([]string, error) {
	vars, err := s.GetEnvVars(source)
	if err != nil {
		return nil, err
	}

	copyAll := len(keys) == 0 || (len(keys) == 1 && keys[0] == "*")
	if !copyAll {
		allowed := make(map[string]bool, len(keys))
		for _, k := range keys {
			allowed[k] = true
		}
		for k := range vars {
			if !allowed[k] {
				delete(vars, k)
			}
		}
	}

	copied := make([]string, 0, len(vars))
	for k, v := range vars {
		if err := s.SetEnvVar(target, k, v); err != nil {
			return nil, fmt.Errorf("copy env var %q: %w", k, err)
		}
		copied = append(copied, k)
	}
	return copied, nil
}

// --- Redirects ---

func (s *Store) CreateRedirect(from, to string) (*Redirect, error) {
	res, err := s.db.Exec(
		`INSERT INTO redirects (from_domain, to_domain) VALUES (?, ?)`,
		from, to,
	)
	if err != nil {
		return nil, fmt.Errorf("create redirect: %w", err)
	}
	id, _ := res.LastInsertId()
	return s.GetRedirect(id)
}

func (s *Store) GetRedirect(id int64) (*Redirect, error) {
	r := &Redirect{}
	err := s.db.QueryRow(
		`SELECT id, from_domain, to_domain, created_at FROM redirects WHERE id = ?`, id,
	).Scan(&r.ID, &r.FromDomain, &r.ToDomain, &r.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get redirect: %w", err)
	}
	return r, nil
}

func (s *Store) ListRedirects() ([]Redirect, error) {
	rows, err := s.db.Query(
		`SELECT id, from_domain, to_domain, created_at FROM redirects ORDER BY id`,
	)
	if err != nil {
		return nil, fmt.Errorf("list redirects: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var redirects []Redirect
	for rows.Next() {
		var r Redirect
		if err := rows.Scan(&r.ID, &r.FromDomain, &r.ToDomain, &r.CreatedAt); err != nil {
			return nil, err
		}
		redirects = append(redirects, r)
	}
	return redirects, rows.Err()
}

func (s *Store) DeleteRedirect(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM redirects WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete redirect: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// --- Wildcard certificates ---

func (s *Store) CreateWildcardCertificate(zone, dnsProvider, tokenEnv string) (*WildcardCertificate, error) {
	_, err := s.db.Exec(
		`INSERT INTO wildcard_certificates (zone, dns_provider, token_env) VALUES (?, ?, ?)`,
		zone, dnsProvider, tokenEnv,
	)
	if err != nil {
		return nil, fmt.Errorf("create wildcard certificate: %w", err)
	}
	return s.GetWildcardCertificate(zone)
}

func (s *Store) GetWildcardCertificate(zone string) (*WildcardCertificate, error) {
	c := &WildcardCertificate{}
	err := s.db.QueryRow(
		`SELECT zone, dns_provider, token_env, created_at FROM wildcard_certificates WHERE zone = ?`, zone,
	).Scan(&c.Zone, &c.DNSProvider, &c.TokenEnv, &c.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get wildcard certificate: %w", err)
	}
	return c, nil
}

func (s *Store) ListWildcardCertificates() ([]WildcardCertificate, error) {
	rows, err := s.db.Query(
		`SELECT zone, dns_provider, token_env, created_at FROM wildcard_certificates ORDER BY zone`,
	)
	if err != nil {
		return nil, fmt.Errorf("list wildcard certificates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var certs []WildcardCertificate
	for rows.Next() {
		var c WildcardCertificate
		if err := rows.Scan(&c.Zone, &c.DNSProvider, &c.TokenEnv, &c.CreatedAt); err != nil {
			return nil, err
		}
		certs = append(certs, c)
	}
	return certs, rows.Err()
}

func (s *Store) DeleteWildcardCertificate(zone string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM wildcard_certificates WHERE zone = ?`, zone)
	if err != nil {
		return false, fmt.Errorf("delete wildcard certificate: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// --- Volumes ---

func (s *Store) CreateVolume(v Volume) (*Volume, error) {
	res, err := s.db.Exec(
		`INSERT INTO volumes (project, host_path, container_path, managed) VALUES (?, ?, ?, ?)`,
		v.Project, v.HostPath, v.ContainerPath, v.Managed,
	)
	if err != nil {
		return nil, fmt.Errorf("create volume: %w", err)
	}
	id, _ := res.LastInsertId()
	return s.GetVolume(id)
}

func (s *Store) GetVolume(id int64) (*Volume, error) {
	v := &Volume{}
	err := s.db.QueryRow(
		`SELECT id, project, host_path, container_path, managed, created_at FROM volumes WHERE id = ?`, id,
	).Scan(&v.ID, &v.Project, &v.HostPath, &v.ContainerPath, &v.Managed, &v.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get volume: %w", err)
	}
	return v, nil
}

func (s *Store) ListVolumes(project string) ([]Volume, error) {
	rows, err := s.db.Query(
		`SELECT id, project, host_path, container_path, managed, created_at FROM volumes WHERE project = ? ORDER BY id`,
		project,
	)
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var volumes []Volume
	for rows.Next() {
		var v Volume
		if err := rows.Scan(&v.ID, &v.Project, &v.HostPath, &v.ContainerPath, &v.Managed, &v.CreatedAt); err != nil {
			return nil, err
		}
		volumes = append(volumes, v)
	}
	return volumes, rows.Err()
}

func (s *Store) DeleteVolume(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM volumes WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete volume: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// --- Networks ---

func (s *Store) CreateNetwork(n Network) (*Network, error) {
	_, err := s.db.Exec(
		`INSERT INTO networks (name, internal) VALUES (?, ?)`,
		n.Name, n.Internal,
	)
	if err != nil {
		return nil, fmt.Errorf("create network: %w", err)
	}
	return s.GetNetwork(n.Name)
}

func (s *Store) GetNetwork(name string) (*Network, error) {
	n := &Network{}
	err := s.db.QueryRow(
		`SELECT name, internal, created_at FROM networks WHERE name = ?`, name,
	).Scan(&n.Name, &n.Internal, &n.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get network: %w", err)
	}
	return n, nil
}

func (s *Store) ListNetworks() ([]Network, error) {
	rows, err := s.db.Query(
		`SELECT name, internal, created_at FROM networks ORDER BY name`,
	)
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var networks []Network
	for rows.Next() {
		var n Network
		if err := rows.Scan(&n.Name, &n.Internal, &n.CreatedAt); err != nil {
			return nil, err
		}
		networks = append(networks, n)
	}
	return networks, rows.Err()
}

func (s *Store) DeleteNetwork(name string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM networks WHERE name = ?`, name)
	if err != nil {
		return false, fmt.Errorf("delete network: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// --- Settings ---

func (s *Store) GetSetting(key string) (string, error) {
	var value string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

func (s *Store) DeleteSetting(key string) error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE key = ?`, key)
	return err
}

func (s *Store) GetAllSettings() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT key, value FROM settings ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	settings := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		settings[k] = v
	}
	return settings, rows.Err()
}

// --- Caddy Snippets ---

func (s *Store) GetCaddySnippet(project string) (string, error) {
	var content string
	err := s.db.QueryRow(`SELECT content FROM caddy_snippets WHERE project = ?`, project).Scan(&content)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get caddy snippet: %w", err)
	}
	return content, nil
}

func (s *Store) SetCaddySnippet(project, content string) error {
	_, err := s.db.Exec(
		`INSERT INTO caddy_snippets (project, content) VALUES (?, ?)
		 ON CONFLICT(project) DO UPDATE SET content = excluded.content`,
		project, content,
	)
	return err
}

func (s *Store) DeleteCaddySnippet(project string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM caddy_snippets WHERE project = ?`, project)
	if err != nil {
		return false, fmt.Errorf("delete caddy snippet: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) GetAllCaddySnippets() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT project, content FROM caddy_snippets ORDER BY project`)
	if err != nil {
		return nil, fmt.Errorf("list caddy snippets: %w", err)
	}
	defer func() { _ = rows.Close() }()
	snippets := make(map[string]string)
	for rows.Next() {
		var p, c string
		if err := rows.Scan(&p, &c); err != nil {
			return nil, err
		}
		snippets[p] = c
	}
	return snippets, rows.Err()
}

// --- GC Config ---

// GetGCConfig returns the global retention policy, falling back to the
// built-in default when nothing has been set.
func (s *Store) GetGCConfig() GCConfig {
	c := GCConfig{Keep: GCKeepDefault}
	if v, _ := s.GetSetting(settingGCKeep); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			c.Keep = n
		}
	}
	if v, _ := s.GetSetting(settingGCDisabled); v == "1" {
		c.Disabled = true
	}
	return c
}

// SetGCConfig stores the global retention policy.
func (s *Store) SetGCConfig(c GCConfig) error {
	if err := s.SetSetting(settingGCKeep, strconv.Itoa(c.Keep)); err != nil {
		return fmt.Errorf("set gc keep: %w", err)
	}
	disabled := ""
	if c.Disabled {
		disabled = "1"
	}
	if err := s.SetSetting(settingGCDisabled, disabled); err != nil {
		return fmt.Errorf("set gc disabled: %w", err)
	}
	return nil
}
