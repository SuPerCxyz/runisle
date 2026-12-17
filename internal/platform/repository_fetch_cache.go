package platform

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Service) fetchCache(ctx context.Context, q queryRow, a Actor, target remoteFetchTarget, head string, lock bool) (GitRepositoryRevision, error) {
	var f GitRepositoryRevision
	f.RevisionItem = target.Item
	tail := ""
	if lock {
		tail = " FOR UPDATE"
	}
	err := q.QueryRow(ctx, `SELECT archive,pack,digest,coalesce(revision_id,'') FROM remote_fetch_cache WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND scope_hash=$4 AND ref=$5 AND ($6::text='' OR head=$6)
 ORDER BY verified_at DESC LIMIT 1`+tail, a.TenantID, target.Project, target.Item.RepositoryID, target.Scope, target.Ref, head).Scan(&f.Archive, &f.pack, &f.Digest, &f.RevisionID)
	return f, err
}

func (s *Service) fetchRepository(ctx context.Context, cmd Command, target remoteFetchTarget, head string, b *fetchBudget) error {
	actor, project := cmd.Actor, target.Project
	cachedBudget := *b
	cache, err := s.fetchCache(ctx, s.pool, actor, target, head, false)
	if err == nil && cache.RevisionID == "" && cache.Archive.HeadOID == head {
		if err = s.verifyPendingFetch(ctx, actor, target, cache, &cachedBudget); err == nil {
			*b = cachedBudget
			return nil
		}
		var domain *Error
		if !errors.Is(err, errObjectUnavailable) && !(errors.As(err, &domain) && domain.Code == "NEEDS_SYNC") {
			return err
		}
		err = pgx.ErrNoRows
	}
	if errors.Is(err, pgx.ErrNoRows) {
		cache, err = s.fetchCache(ctx, s.pool, actor, target, "", false)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	usable := err == nil && cache.RevisionID != ""
	if usable {
		// Cache repair never reuses an incomplete pack as a Git "have".
		err = s.verifyManifest(ctx, s.pool, actor.TenantID, project, []File{cache.pack})
		if err != nil && !errors.Is(err, errObjectUnavailable) {
			return err
		}
		usable = err == nil
	}
	if usable && cache.Archive.HeadOID == head {
		if err = s.verifyStoredGitArchiveWith(ctx, s.pool, actor.TenantID, project, cache.Archive, cache.pack, cachedBudget.verifyCached); err == nil {
			*b = cachedBudget
			return nil
		}
		if !errors.Is(err, errObjectUnavailable) {
			return err
		}
	}
	stage, err := s.reserveArchiveTransfer(ctx, actor, 0)
	if err != nil {
		return err
	}
	defer stage.release()
	defer stage.file.Close()
	p := &gitRepack{file: stage.file, writer: &archiveWriter{destination: stage.file, limit: stage.limit}, width: gitObjectLength(target.Format), objects: map[string]gitPackedObject{}, entries: map[string]gitPackEntry{}}
	have := ""
	if usable {
		if cache.Archive.ObjectFormat != target.Format || cache.Archive.BranchRef != target.Ref {
			return fetchConflict()
		}
		p, err = loadGitRepack(ctx, cache, s.objects, actor, stage)
		if err != nil {
			return err
		}
		have = cache.Archive.HeadOID
	}
	if have != head {
		grant, err := s.liveFetchGrant(ctx, actor, target)
		if err != nil {
			return err
		}
		req := grant.Request
		req.Format = target.Format
		req.Want = head
		req.Have = have
		start := p.writer.size
		bounded := &archiveWriter{destination: p.writer, limit: b.wire}
		if err = s.fetchExchange(ctx, req, bounded); err != nil {
			if p.writer.exceeded {
				return conflicts("QUOTA_EXCEEDED", "The approved repository transfer exceeds the storage quota.")
			}
			if bounded.exceeded {
				return Invalid("The requested Git transfer exceeds the aggregate wire limit.")
			}
			return remoteUnavailable()
		}
		b.wire -= bounded.size
		if err = receiveFetchPack(ctx, p, section(stage, start, bounded.size), b, head, req); err != nil {
			return err
		}
	}
	archives := GitArchiveManifest{ObjectFormat: target.Format, HeadOID: head, BranchRef: target.Ref}
	objects := map[string]checkpointObject{}
	if err = p.fetchedFiles(ctx, &archives, b, objects); err != nil {
		return err
	}
	start, size, err := p.write(ctx, head, archives.Index)
	if err != nil {
		return err
	}
	file := File{Path: "objects.pack", Mode: 0600, Size: size}
	if err = gatherCheckpointFile(ctx, section(stage, start, size), &file, start, make([]byte, min(size, MaxObjectSize)), objects); err != nil {
		return err
	}
	archives.PackDigest = file.SHA256
	archives.PackSize = file.Size
	if err = archives.validate(); err != nil {
		return err
	}
	if err = newFetchBudget().verifyCached(ctx, section(stage, start, size), archives); err != nil {
		return err
	}
	digest, err := contentDigest(archives)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE object_archive_reservations SET size_bytes=$3 WHERE tenant_id=$1 AND id=$2 AND size_bytes>=$3 AND expires_at>clock_timestamp()`, actor.TenantID, stage.name, p.writer.size)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return conflicts("ARCHIVE_RESERVATION_EXPIRED", "The temporary Git transfer expired.")
	}
	if _, err = s.liveFetchGrant(ctx, actor, target); err != nil {
		return err
	}
	cmd.fetchScope = target.Scope
	if err = s.storeCheckpointObjects(ctx, cmd, NewID("fetch"), project, stage.file, objects); err != nil {
		return err
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if err := authorizeProjectWrite(ctx, tx, actor, project); err != nil {
			return err
		}
		grant, err := s.fetchGrant(ctx, tx, actor, project, target.Item.RepositoryID, target.Ref)
		if err != nil || grant.Scope != target.Scope || !time.Now().Before(grant.Request.Expires) {
			return unavailableSecret()
		}
		tag, err := tx.Exec(ctx, `INSERT INTO remote_fetch_cache AS f(tenant_id,project_id,repository_id,scope_hash,ref,head,archive,pack,digest)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT(tenant_id,project_id,repository_id,scope_hash,ref,head)
   DO UPDATE SET verified_at=clock_timestamp() WHERE f.digest=excluded.digest`, actor.TenantID, project, target.Item.RepositoryID, target.Scope, target.Ref, head, archives, file, digest)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fetchConflict()
		}
		return nil
	})
}
