package platform

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const applicationReference = ` FROM active_issued_identities i JOIN projects p ON (p.tenant_id,p.id)=(i.tenant_id,i.project_id)
 WHERE p.tenant_id=$1 AND p.state='active' AND ` + readProjectPermission + `
 AND i.kind=$7 AND i.issuer_namespace=$4 AND i.evidence_ref=$5 AND 'sha256:'||encode(i.identity_key_hash,'hex')=$6`

func issuedReference(h IdentityHint) bool {
	return h.Kind == "external_application" || h.Kind == "test_suite" && h.Issuer != "runisle"
}

func findApplicationProjects(ctx context.Context, query sessionQuery, a Actor, hint IdentityHint, selected string) ([]ProjectCandidate, error) {
	if !validIssuer(hint.Issuer) || !ValidID(hint.ProofRef) {
		return nil, nil
	}
	visible, err := queryProjectCandidates(ctx, query, a, `EXISTS (
 SELECT 1 FROM active_issued_identities c
 WHERE c.kind=$7 AND c.tenant_id=p.tenant_id AND c.project_id=p.id AND c.issuer_namespace=$4 AND 'sha256:'||encode(c.identity_key_hash,'hex')=$6
 AND c.issuer_id=(SELECT i.issuer_id`+applicationReference+`))`,
		"strong", "registered_identity", hint.Issuer, hint.ProofRef, hint.Fingerprint, hint.Kind)
	if err != nil {
		return nil, err
	}
	if selected != "" {
		for _, candidate := range visible {
			if candidate.ID == selected {
				return []ProjectCandidate{candidate}, nil
			}
		}
	}
	return visible, nil
}

// A previously granted operation cannot be read back using a retired
// assertion. Acquire locks in the same order as revocation and binding.
func checkSessionApplications(ctx context.Context, tx pgx.Tx, a Actor, hints []IdentityHint) error {
	type proof struct {
		issuer, project, id string
		until               time.Time
	}
	var proofs []proof
	for _, h := range hints {
		if signedManifest(h) {
			m, err := verifyManifestBinding(ctx, tx, a, h)
			if err != nil {
				return err
			}
			proofs = append(proofs, proof{project: m.Project, id: m.Identity, until: time.Unix(m.Expires, 0)})
			continue
		}
		if !issuedReference(h) {
			continue
		}
		var v proof
		err := tx.QueryRow(ctx, `SELECT i.issuer_id,i.project_id,i.id,i.valid_until`+applicationReference, a.TenantID, a.UserID, a.Role, h.Issuer, h.ProofRef, h.Fingerprint, h.Kind).Scan(&v.issuer, &v.project, &v.id, &v.until)
		if errors.Is(err, pgx.ErrNoRows) {
			return applicationUnverified()
		}
		if err != nil {
			return err
		}
		proofs = append(proofs, v)
	}
	if len(proofs) == 0 {
		return nil
	}
	var issuers, projects, ids []string
	for _, v := range proofs {
		if v.issuer != "" {
			issuers = append(issuers, v.issuer)
		}
		projects = append(projects, v.project)
		ids = append(ids, v.id)
	}
	slices.Sort(issuers)
	slices.Sort(projects)
	slices.Sort(ids)
	check := func(stmt string, keys []string) error {
		keys = slices.Compact(keys)
		tag, err := tx.Exec(ctx, stmt, a.TenantID, keys)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(keys)) {
			return applicationUnverified()
		}
		return nil
	}
	if err := check(`SELECT id FROM application_issuers WHERE tenant_id=$1 AND id=ANY($2) AND revoked_at IS NULL ORDER BY id FOR SHARE`, issuers); err != nil {
		return err
	}
	if err := check(`SELECT id FROM projects WHERE tenant_id=$1 AND id=ANY($2) AND state='active' ORDER BY id FOR NO KEY UPDATE`, projects); err != nil {
		return err
	}
	if err := check(`SELECT id FROM project_identities WHERE tenant_id=$1 AND id=ANY($2) AND revoked_at IS NULL ORDER BY id FOR SHARE`, ids); err != nil {
		return err
	}
	for _, v := range proofs {
		if err := lockProjectRead(ctx, tx, a, v.project); err != nil {
			return err
		}
		if !v.until.After(time.Now()) {
			return applicationUnverified()
		}
	}
	return nil
}
