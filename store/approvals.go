package store

import (
	"database/sql"
	"fmt"
	"time"
)

// Commit approvals (card #1151 item 1). A project with RequiresApproval only
// deploys a workflow (OIDC) build whose commit has a live approval. An
// approval is single use and expires.

// SetProjectRequiresApproval flips the approval gate. Separate from
// UpdateProject, like the pause flag, so a generic configuration change can
// never toggle it.
func (s *Store) SetProjectRequiresApproval(name string, on bool) error {
	_, err := s.db.Exec(`UPDATE projects SET requires_approval = ? WHERE name = ?`, on, name)
	return err
}

// AddCommitApproval records an approval for commit sha on project, valid
// until expires.
func (s *Store) AddCommitApproval(project, sha string, now, expires time.Time) error {
	_, err := s.db.Exec(
		`INSERT INTO commit_approvals (project, commit_sha, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		project, sha, now.UTC(), expires.UTC(),
	)
	if err != nil {
		return fmt.Errorf("add approval: %w", err)
	}
	return nil
}

// ConsumeCommitApproval atomically uses one live approval for (project, sha).
// It reports false when none is unused and unexpired.
func (s *Store) ConsumeCommitApproval(project, sha string, now time.Time) (bool, error) {
	res, err := s.db.Exec(
		`UPDATE commit_approvals SET used_at = ?
		 WHERE id = (
		   SELECT id FROM commit_approvals
		   WHERE project = ? AND commit_sha = ? AND used_at IS NULL AND expires_at > ?
		   ORDER BY id LIMIT 1
		 )`,
		now.UTC(), project, sha, now.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("consume approval: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RecordDeploymentCommit is RecordDeployment with the commit the build came
// from (empty when unknown, e.g. a token deploy).
func (s *Store) RecordDeploymentCommit(project, image, status, sha string) (int64, error) {
	id, err := s.RecordDeployment(project, image, status)
	if err != nil || sha == "" {
		return id, err
	}
	if _, err := s.db.Exec(`UPDATE deployments SET commit_sha = ? WHERE id = ?`, sha, id); err != nil {
		return id, fmt.Errorf("record deployment commit: %w", err)
	}
	return id, nil
}

// LatestHeldDeployment returns the newest held build of commit sha for
// project, or nil.
func (s *Store) LatestHeldDeployment(project, sha string) (*Deployment, error) {
	d := &Deployment{}
	err := s.db.QueryRow(
		`SELECT d.id, d.project_id, p.name, d.image, d.status, d.deployed_at
		 FROM deployments d
		 JOIN projects p ON d.project_id = p.id
		 WHERE p.name = ? AND d.status = 'held' AND d.commit_sha = ?
		 ORDER BY d.id DESC LIMIT 1`, project, sha,
	).Scan(&d.ID, &d.ProjectID, &d.Project, &d.Image, &d.Status, &d.DeployedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("held deployment: %w", err)
	}
	return d, nil
}
