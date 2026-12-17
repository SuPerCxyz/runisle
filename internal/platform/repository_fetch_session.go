package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type remoteFetchTarget struct {
	Project            string
	Item               RevisionItem
	Ref, Format, Scope string
}
type remoteFetchPlan struct {
	Key            [32]byte
	Request, Scope string
	Version        int
	Base           ProjectRevision
	Targets        []remoteFetchTarget
	Heads          []string
	Import         bool
}

func (*remoteFetchPlan) Error() string { return "prepare approved remote sources" }
func normalizeFetchRef(ref string) string {
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	if !validGitBranch(ref) {
		return ""
	}
	return ref
}
func requestedRefs(base ProjectRevision, in SessionOpen) (map[string]string, error) {
	invalid := Invalid("Choose one approved branch per Git source. Both source_id and repository_id identify its registered repository.")
	refs := map[string]string{}
	if len(in.Baseline.SourceRefs) == 0 {
		if len(base.Items) != 1 || base.Items[0].SourceType != "git" {
			return nil, invalid
		}
		refs[base.Items[0].RepositoryID] = normalizeFetchRef(in.Baseline.RemoteRef)
	} else {
		var entries []struct {
			Source     string `json:"source_id"`
			Repository string `json:"repository_id"`
			Ref        string `json:"remote_ref"`
		}
		if in.Baseline.RemoteRef != "" || json.Unmarshal(in.Baseline.SourceRefs, &entries) != nil {
			return nil, invalid
		}
		for _, entry := range entries {
			if _, dup := refs[entry.Repository]; dup || entry.Repository != entry.Source {
				return nil, invalid
			}
			refs[entry.Repository] = normalizeFetchRef(entry.Ref)
		}
	}
	n := 0
	for _, item := range base.Items {
		if item.SourceType != "git" {
			continue
		}
		if refs[item.RepositoryID] == "" {
			return nil, invalid
		}
		n++
	}
	if n == 0 || n != len(refs) {
		return nil, invalid
	}
	return refs, nil
}

func (s *Service) planSessionFetch(ctx context.Context, tx pgx.Tx, a Actor, cmd Command, project string, in SessionOpen) (*remoteFetchPlan, error) {
	p := &remoteFetchPlan{Key: sha256.Sum256([]byte(cmd.Key))}
	var revision string
	err := tx.QueryRow(ctx, `SELECT version,current_revision_id FROM projects WHERE tenant_id=$1 AND id=$2 AND state='active' AND kind IN ('git','mixed')`, a.TenantID, project).Scan(&p.Version, &revision)
	if err != nil {
		return nil, visibleError(err)
	}
	p.Base, err = readRevision(ctx, tx, a.TenantID, project, revision)
	if err != nil {
		return nil, err
	}
	refs, err := requestedRefs(p.Base, in)
	if err != nil {
		return nil, err
	}
	chosen, ambiguous := in.Hints.fetchRemote()
	if ambiguous || len(refs) != 1 && (chosen != "" || in.Hints.RepositoryID != "") {
		return nil, conflicts("AMBIGUOUS_REMOTE", "Choose the registered source for each repository.")
	}
	for _, item := range p.Base.Items {
		if item.SourceType != "git" {
			continue
		}
		grant, err := s.fetchGrant(ctx, tx, a, project, item.RepositoryID, refs[item.RepositoryID])
		if err != nil {
			return nil, err
		}
		if chosen != "" && chosen != grant.Request.Remote || in.Hints.RepositoryID != "" && in.Hints.RepositoryID != item.RepositoryID {
			return nil, identityChanged()
		}
		var format string
		err = tx.QueryRow(ctx, `SELECT archive->>'object_format' FROM repository_revisions WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND id=$4`,
			a.TenantID, project, item.RepositoryID, item.RevisionID).Scan(&format)
		if err != nil || gitObjectLength(format) == 0 {
			return nil, errInvalidGitArchive
		}
		p.Targets = append(p.Targets, remoteFetchTarget{project, item, refs[item.RepositoryID], format, grant.Scope})
	}
	p.Request, err = contentDigest(in)
	if err != nil {
		return nil, err
	}
	p.Scope, err = contentDigest(p.Targets)
	return p, err
}

// Never hold session, actor or project locks while contacting a remote.
// Roll back the initial resolution, then rerun all guards before publishing.
func (s *Service) executeFetch(ctx context.Context, cmd Command, p *remoteFetchPlan) error {
	if _, err := s.objectStore(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 28*time.Second)
	defer cancel()
	for _, target := range p.Targets {
		head, err := s.remoteHead(ctx, cmd.Actor, target)
		if err != nil {
			return err
		}
		p.Heads = append(p.Heads, head)
	}
	if err := s.pinFetch(ctx, cmd, p); err != nil {
		return err
	}
	budget := newFetchBudget()
	for i, target := range p.Targets {
		if err := s.fetchRepository(ctx, cmd, target, p.Heads[i], budget); err != nil {
			if errors.Is(err, errInvalidGitArchive) {
				return Invalid("The Git pack, object graph, paths or expansion limits are invalid or unsupported.")
			}
			return err
		}
	}
	// The same pinned references must still be advertised for every source.
	for i, target := range p.Targets {
		current, err := s.remoteHead(ctx, cmd.Actor, target)
		if err != nil {
			return err
		}
		if current != p.Heads[i] {
			return fetchConflict()
		}
	}
	return nil
}
func fetchConflict() *Error {
	return conflicts("SYNC_CONFLICT", "A remote ref or source changed. Review the source and open a new request.")
}
func (s *Service) remoteHead(ctx context.Context, a Actor, target remoteFetchTarget) (string, error) {
	grant, err := s.liveFetchGrant(ctx, a, target)
	if err != nil {
		return "", err
	}
	r := grant.Request
	r.Format = target.Format
	var result bytes.Buffer
	if err = s.fetchExchange(ctx, r, &result); err != nil || !validGitOID(result.String(), gitObjectLength(target.Format)) {
		return "", remoteUnavailable()
	}
	return result.String(), nil
}

func (s *Service) pinFetch(ctx context.Context, cmd Command, p *remoteFetchPlan) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		project := p.Base.ProjectID
		if err = authorizeProjectWrite(ctx, tx, a, project); err != nil {
			return err
		}
		if p.Import {
			return s.pinRemoteImport(ctx, tx, cmd, a, p)
		}
		if err = gitProjectBase(ctx, tx, a.TenantID, project, "", p.Version, &p.Base.ID); err != nil {
			return err
		}
		var same bool
		err = tx.QueryRow(ctx, `INSERT INTO remote_fetch_sessions AS f (tenant_id,user_id,key_hash,api_key_id,project_id,version,base_id,request_hash,scope_hash,tips)
    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (tenant_id,user_id,key_hash) DO UPDATE SET tips=f.tips
    RETURNING (f.api_key_id=$4 AND f.project_id=$5 AND f.version=$6 AND f.base_id=$7 AND f.request_hash=$8 AND f.scope_hash=$9 AND f.tips=$10::jsonb)`,
			a.TenantID, a.UserID, p.Key[:], a.KeyID, project, p.Version, p.Base.ID, p.Request, p.Scope, p.Heads).Scan(&same)
		if err != nil {
			return err
		}
		if !same {
			return fetchConflict()
		}
		return audit(ctx, tx, cmd, "repository.fetch", project, "pinned")
	})
}

func (s *Service) checkFetchReceipt(ctx context.Context, tx pgx.Tx, a Actor, cmd Command, in SessionOpen) error {
	key := sha256.Sum256([]byte(cmd.Key))
	var project, revision, scope, apiKey, request string
	var version int
	var completed bool
	err := tx.QueryRow(ctx, `SELECT project_id,version,base_id,scope_hash,api_key_id,request_hash,revision_id IS NOT NULL FROM remote_fetch_sessions
  WHERE tenant_id=$1 AND user_id=$2 AND key_hash=$3`, a.TenantID, a.UserID, key[:]).Scan(&project, &version, &revision, &scope, &apiKey, &request, &completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	digest, err := contentDigest(in)
	if err != nil || digest != request {
		return conflicts("IDEMPOTENCY_CONFLICT", "This key is already bound to another session request.")
	}
	if apiKey != a.KeyID || s.fetchExchange == nil {
		return unavailableSecret()
	}
	if err = authorizeProject(ctx, tx, a, project, ""); err != nil {
		return err
	}
	base, err := readRevision(ctx, tx, a.TenantID, project, revision)
	if err != nil {
		return err
	}
	refs, err := requestedRefs(base, in)
	if err != nil {
		return err
	}
	var targets []remoteFetchTarget
	var earliest time.Time
	for _, item := range base.Items {
		if item.SourceType != "git" {
			continue
		}
		g, err := s.fetchGrant(ctx, tx, a, project, item.RepositoryID, refs[item.RepositoryID])
		if err != nil {
			return err
		}
		var format string
		if err = tx.QueryRow(ctx, `SELECT archive->>'object_format' FROM repository_revisions WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND id=$4`, a.TenantID, project, item.RepositoryID, item.RevisionID).Scan(&format); err != nil {
			return err
		}
		if earliest.IsZero() || g.Request.Expires.Before(earliest) {
			earliest = g.Request.Expires
		}
		targets = append(targets, remoteFetchTarget{project, item, refs[item.RepositoryID], format, g.Scope})
	}
	value, err := contentDigest(targets)
	if err != nil || value != scope {
		return unavailableSecret()
	}
	if !completed {
		return gitProjectBase(ctx, tx, a.TenantID, project, "", version, &revision)
	}
	return checkFetchDeadline(ctx, tx, a, earliest)
}

// Locks pin the database rows, but neither those locks nor idempotency extend
// an expiring authorization. Verify every source against a final clock read.
func checkFetchDeadline(ctx context.Context, tx pgx.Tx, a Actor, until time.Time) error {
	var valid bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM api_keys WHERE tenant_id=$1 AND user_id=$2 AND id=$3 AND revoked_at IS NULL
	 AND least(expires_at,$4::timestamptz)>clock_timestamp())`, a.TenantID, a.UserID, a.KeyID, until).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid || !time.Now().Before(until) {
		return unavailableSecret()
	}
	return nil
}

func (s *Service) publishFetch(ctx context.Context, tx pgx.Tx, a Actor, cmd Command, p *remoteFetchPlan) (string, error) {
	project := p.Base.ProjectID
	items := slices.Clone(p.Base.Items)
	verified := newFetchBudget()
	for i, target := range p.Targets {
		f, err := s.fetchCache(ctx, tx, a, target, p.Heads[i], true)
		if err != nil {
			return "", err
		}
		if err = s.activateFetch(ctx, tx, a, target, f); err != nil {
			return "", err
		}
		if err = s.verifyStoredGitArchiveWith(ctx, tx, a.TenantID, project, f.Archive, f.pack, verified.verifyCached); err != nil {
			return "", gitArchiveError(err)
		}
		digest, err := contentDigest(f.Archive)
		if err != nil || digest != f.Digest || f.Archive.HeadOID != p.Heads[i] || f.Archive.BranchRef != target.Ref {
			return "", fetchConflict()
		}
		if f.RevisionID == "" {
			previous, err := readGitRepositoryRevision(ctx, tx, a.TenantID, project, target.Item)
			if err != nil {
				return "", err
			}
			f.RevisionID = NewID("git-rev")
			_, err = tx.Exec(ctx, `INSERT INTO repository_revisions(tenant_id,project_id,repository_id,id,parent_id,archive,pack,archive_digest,files,tombstones)
    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, a.TenantID, project, target.Item.RepositoryID, f.RevisionID, target.Item.RevisionID, f.Archive, f.pack, f.Digest, f.Archive.Files, gitDeletedFiles(previous.Archive.Files, f.Archive.Files))
			if err != nil {
				return "", err
			}
			_, err = tx.Exec(ctx, `UPDATE remote_fetch_cache SET revision_id=$7 WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND scope_hash=$4 AND ref=$5 AND head=$6`, a.TenantID, project, target.Item.RepositoryID, target.Scope, target.Ref, p.Heads[i], f.RevisionID)
			if err != nil {
				return "", err
			}
		}
		for k, item := range items {
			if item.RepositoryID == target.Item.RepositoryID {
				items[k].RevisionID = f.RevisionID
			}
		}
	}
	digest, err := contentDigest(items)
	if err != nil {
		return "", err
	}
	var id string
	err = tx.QueryRow(ctx, `SELECT id FROM project_revision_manifests WHERE tenant_id=$1 AND project_id=$2 AND manifest_digest=$3 AND items=$4 ORDER BY created_at LIMIT 1`, a.TenantID, project, digest, items).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		id = NewID("rev")
		_, err = tx.Exec(ctx, `INSERT INTO project_revision_manifests(tenant_id,project_id,id,items,manifest_digest) VALUES($1,$2,$3,$4,$5)`, a.TenantID, project, id, items, digest)
	}
	if err != nil {
		return "", err
	}
	tag, err := tx.Exec(ctx, `UPDATE remote_fetch_sessions SET revision_id=$4 WHERE tenant_id=$1 AND user_id=$2 AND key_hash=$3 AND scope_hash=$5 AND tips=$6 AND revision_id IS NULL`, a.TenantID, a.UserID, p.Key[:], id, p.Scope, p.Heads)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", fetchConflict()
	}
	return id, record(ctx, tx, cmd, &project, nil, "repository.fetch", id, fmt.Sprintf("fetched-%d", len(p.Targets)))
}
