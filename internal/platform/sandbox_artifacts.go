package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

const (
	ArtifactChunkSize            = 256 << 10
	MaxSandboxArtifactBytes      = guestarchive.MaxSandboxArtifactBytes
	ArtifactStorageChunkSize     = guestarchive.ArtifactRangeChunk
	DefaultArtifactQuotaBytes    = int64(10) << 30
	MaxArtifactQuotaBytes        = int64(10) << 40
	artifactPendingTTL           = "6 hours"
	artifactEmptySHA256          = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	artifactSaveAction           = "sandbox.artifact.save"
	artifactQuotaExceededCode    = "ARTIFACT_QUOTA_EXCEEDED"
	artifactSaveStreamMode       = "stream"
	artifactSaveInlineMode       = "inline"
	artifactSaveBusyCode         = "SANDBOX_BUSY"
	artifactVerifiedConflictText = "The artifact could not be verified."
)

type SandboxArtifact struct {
	ID       string     `json:"artifact_id"`
	Project  string     `json:"project_id"`
	Sandbox  string     `json:"sandbox_id"`
	Filename string     `json:"filename"`
	Size     int64      `json:"size_bytes"`
	SHA256   string     `json:"sha256"`
	Created  time.Time  `json:"created_at"`
	Expires  *time.Time `json:"expires_at"`
}

type SandboxArtifactUsage struct {
	UsedBytes     int64 `json:"used_bytes"`
	ReservedBytes int64 `json:"reserved_bytes"`
	QuotaBytes    int64 `json:"quota_bytes"`
}

type DeletedSandboxArtifact struct {
	ArtifactID string `json:"artifact_id"`
	Deleted    bool   `json:"deleted"`
}

type ArtifactChunk struct {
	ID       string `json:"artifact_id"`
	Size     int64  `json:"size_bytes"`
	SHA256   string `json:"sha256"`
	Offset   int    `json:"offset"`
	Next     *int   `json:"next_offset"`
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}

var filenamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,119}$`)
var devicePattern = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)

func artifactName(name string) string {
	n := path.Base(name)
	if !filenamePattern.MatchString(n) || strings.HasSuffix(n, ".") || devicePattern.MatchString(n) {
		return "artifact.bin"
	}
	return n
}

func validArtifactQuota(value int64) bool {
	return value >= 0 && value <= MaxArtifactQuotaBytes
}

const artifactFields = `a.id,a.project_id,a.sandbox_id,a.filename,a.size_bytes,a.digest,a.created_at,a.expires_at`
const artifactSelect = ` FROM sandbox_artifacts a JOIN projects p ON (p.tenant_id,p.id)=(a.tenant_id,a.project_id)
 LEFT JOIN workspaces w ON (w.tenant_id,w.project_id,w.id)=(a.tenant_id,a.project_id,a.workspace_id)
 WHERE a.tenant_id=$1 AND a.owner_id=$2 AND (a.expires_at IS NULL OR a.expires_at>clock_timestamp())
 AND (a.workspace_id IS NULL OR w.id IS NOT NULL) AND ` + readPrivateWorkspace + ` AND ` + readProjectPermission

func artifactSource(ctx context.Context, tx pgx.Tx, a Actor, id string) (sandboxRecord, error) {
	if err := authorizeSandboxWrite(ctx, tx, a, id, nil); err != nil {
		return sandboxRecord{}, err
	}
	b, err := readOwnSandbox(ctx, tx, a, id, true)
	if err != nil {
		return b, err
	}
	if b.WorkspaceID != nil {
		var ok bool
		if err = tx.QueryRow(ctx, `SELECT true FROM workspaces w WHERE tenant_id=$1 AND id=$2 AND project_id=$3 AND (private_owner_id IS NULL OR private_owner_id=$4) FOR SHARE`, a.TenantID, *b.WorkspaceID, b.ProjectID, a.UserID).Scan(&ok); err != nil {
			return b, visibleError(err)
		}
	}
	return b, nil
}

func lockArtifactQuota(ctx context.Context, tx pgx.Tx, tenant, owner string) (int64, error) {
	var quota int64
	err := tx.QueryRow(ctx, `SELECT artifact_quota_bytes FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$2 FOR NO KEY UPDATE`, tenant, owner).Scan(&quota)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, Unauthorized()
	}
	return quota, err
}

func artifactQuotaUsage(ctx context.Context, tx pgx.Tx, tenant, owner string) (used, reserved int64, err error) {
	err = tx.QueryRow(ctx, `SELECT
		COALESCE(sum(size_bytes) FILTER (WHERE ready AND (expires_at IS NULL OR expires_at>clock_timestamp())),0),
		COALESCE(sum(size_bytes) FILTER (WHERE NOT ready AND expires_at>clock_timestamp()),0)
		FROM sandbox_artifacts WHERE tenant_id=$1 AND owner_id=$2`, tenant, owner).Scan(&used, &reserved)
	return used, reserved, err
}

func checkArtifactQuota(quota, used, reserved, size int64) error {
	if size < 0 || size > MaxSandboxArtifactBytes {
		return Invalid("The artifact size is invalid.")
	}
	if quota < 0 || used < 0 || reserved < 0 || used > quota || reserved > quota-used || size > quota-used-reserved {
		return &Error{Code: artifactQuotaExceededCode,
			Message: "The account artifact quota would be exceeded. Delete saved artifacts or ask an administrator to increase the quota.",
			Status:  http.StatusTooManyRequests}
	}
	return nil
}

func reserveArtifactBytes(ctx context.Context, tx pgx.Tx, tenant, owner string, size int64) error {
	quota, err := lockArtifactQuota(ctx, tx, tenant, owner)
	if err != nil {
		return err
	}
	used, reserved, err := artifactQuotaUsage(ctx, tx, tenant, owner)
	if err != nil {
		return err
	}
	return checkArtifactQuota(quota, used, reserved, size)
}

func (s *Service) SandboxArtifactUsage(ctx context.Context, actor Actor) (SandboxArtifactUsage, error) {
	var usage SandboxArtifactUsage
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT artifact_quota_bytes FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$2`,
			a.TenantID, a.UserID).Scan(&usage.QuotaBytes); err != nil {
			return visibleError(err)
		}
		usage.UsedBytes, usage.ReservedBytes, err = artifactQuotaUsage(ctx, tx, a.TenantID, a.UserID)
		return err
	})
	return usage, err
}

func mutateArtifact[T any](ctx context.Context, s *Service, cmd Command, action string, input any,
	authorize func(pgx.Tx, Actor) error, apply func(pgx.Tx, Actor) (T, error)) (T, error) {
	var result T
	if strings.TrimSpace(cmd.Key) == "" || utf8.RuneCountInString(cmd.Key) > 128 {
		return result, Invalid("A valid Idempotency-Key is required.")
	}
	request, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	hash := sha256.Sum256(request)
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		// Lock the account quota row before currentActor takes its share lock.
		// This serializes artifact reservations and avoids a share-to-update
		// upgrade deadlock between concurrent saves for one account.
		var member string
		err := tx.QueryRow(ctx, `SELECT user_id FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$2 AND revoked_at IS NULL FOR NO KEY UPDATE`,
			cmd.Actor.TenantID, cmd.Actor.UserID).Scan(&member)
		if errors.Is(err, pgx.ErrNoRows) {
			return Unauthorized()
		}
		if err != nil {
			return err
		}
		actor, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		if authorize != nil {
			if err := authorize(tx, actor); err != nil {
				return err
			}
		}
		args := []any{actor.TenantID, actor.UserID, action, cmd.Key}
		tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys(tenant_id,user_id,action,idempotency_key,request_hash)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, append(args, hash[:])...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var storedHash []byte
			var response json.RawMessage
			if err := tx.QueryRow(ctx, `SELECT request_hash,response FROM idempotency_keys
				WHERE tenant_id=$1 AND user_id=$2 AND action=$3 AND idempotency_key=$4`, args...).Scan(&storedHash, &response); err != nil {
				return err
			}
			if !bytes.Equal(storedHash, hash[:]) {
				return conflicts("IDEMPOTENCY_CONFLICT", "This key is already bound to a different request.")
			}
			return json.Unmarshal(response, &result)
		}
		result, err = apply(tx, actor)
		if err != nil {
			return err
		}
		response, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE idempotency_keys SET response=$5
			WHERE tenant_id=$1 AND user_id=$2 AND action=$3 AND idempotency_key=$4`, append(args, response)...)
		return err
	})
	return result, err
}

type artifactManifest struct {
	chunkSize int64
	digests   []string
}

func parseArtifactManifest(size int64, chunkSize *int64, raw []byte) (*artifactManifest, error) {
	if chunkSize == nil && raw == nil {
		return nil, nil
	}
	if chunkSize == nil || raw == nil || *chunkSize <= 0 || *chunkSize > ArtifactStorageChunkSize {
		return nil, conflicts("ARTIFACT_UNVERIFIED", "The artifact manifest is invalid.")
	}
	var digests []string
	if err := json.Unmarshal(raw, &digests); err != nil {
		return nil, conflicts("ARTIFACT_UNVERIFIED", "The artifact manifest is invalid.")
	}
	expected := int64(0)
	if size > 0 {
		expected = (size + *chunkSize - 1) / *chunkSize
	}
	if int64(len(digests)) != expected {
		return nil, conflicts("ARTIFACT_UNVERIFIED", "The artifact manifest is invalid.")
	}
	for _, digest := range digests {
		if !guestarchive.ValidDigest(digest) {
			return nil, conflicts("ARTIFACT_UNVERIFIED", "The artifact manifest is invalid.")
		}
	}
	return &artifactManifest{chunkSize: *chunkSize, digests: digests}, nil
}

type artifactReservation struct {
	ID           string
	Mode         string
	Size         int64
	Digest       string
	Version      string
	Content      []byte
	ChunkDigests []string
	Reader       runtime.GuestArtifactReader
	Ref          runtime.Ref
	Deadline     time.Time
	Path         string
}

func (s *Service) SaveSandboxArtifact(ctx context.Context, cmd Command, id, name string) (SandboxArtifact, error) {
	var result SandboxArtifact
	if _, err := s.objectStore(); err != nil {
		return result, err
	}
	if cmd.Console {
		return result, Forbidden()
	}
	if !ValidID(id) || !validGuestFile(name) {
		return result, Invalid("A relative workspace file is required.")
	}
	var resume *artifactReservation
	authorize := func(tx pgx.Tx, a Actor) error {
		_, err := artifactSource(ctx, tx, a, id)
		return err
	}
	key, err := mutateArtifact(ctx, s, cmd, artifactSaveAction, []string{id, name}, authorize, func(tx pgx.Tx, a Actor) (string, error) {
		reservation, err := s.reserveSandboxArtifact(ctx, tx, a, id, name)
		if err != nil {
			return "", err
		}
		resume = reservation
		return reservation.ID, nil
	})
	if err != nil {
		return result, err
	}
	if resume == nil {
		// Replay of an already bound idempotency key: return a completed
		// artifact, or report that another request is still pending.
		err = s.transaction(ctx, func(tx pgx.Tx) error {
			a, err := currentActor(ctx, tx, cmd.Actor)
			if err != nil {
				return err
			}
			b, err := artifactSource(ctx, tx, a, id)
			if err != nil {
				return err
			}
			ready, _, err := s.loadArtifactSaveState(ctx, tx, a, id, key, b, &result)
			if err != nil {
				return err
			}
			if !ready {
				return conflicts(artifactSaveBusyCode, "This save is pending.")
			}
			return nil
		})
		return result, err
	}
	digest := resume.Digest
	chunkDigests := resume.ChunkDigests
	if resume.Mode == artifactSaveInlineMode {
		if err := s.objects.stage(ctx, cmd.Actor.TenantID, key, ObjectRef{SHA256: resume.Digest, Size: resume.Size}, bytes.NewReader(resume.Content)); err != nil {
			s.abortArtifactReservation(ctx, cmd, key)
			return result, err
		}
	} else {
		var err error
		digest, chunkDigests, err = s.streamSandboxArtifact(ctx, cmd, resume, key)
		if err != nil {
			s.abortArtifactReservation(ctx, cmd, key)
			return result, err
		}
	}
	if chunkDigests == nil {
		chunkDigests = []string{}
	}
	result, err = s.completeSandboxArtifact(ctx, cmd, id, key, digest, ArtifactStorageChunkSize, chunkDigests)
	if err != nil {
		s.abortArtifactReservation(ctx, cmd, key)
		return SandboxArtifact{}, err
	}
	return result, nil
}

func (s *Service) reserveSandboxArtifact(ctx context.Context, tx pgx.Tx, a Actor, sandboxID, name string) (*artifactReservation, error) {
	b, err := artifactSource(ctx, tx, a, sandboxID)
	if err != nil {
		return nil, err
	}
	if b.ParentTestOperation != nil {
		return nil, conflicts("TEST_RUN_MANAGED", "Read files from the owning TestRun's artifacts.")
	}
	if err := verifyPowerSession(ctx, tx, a, b); err != nil {
		return nil, err
	}
	if err := runtimeBusy(ctx, tx, a, b); err != nil {
		return nil, err
	}
	files, err := s.filesFor(a, b)
	if err != nil {
		return nil, err
	}
	var info guestarchive.ArtifactFileInfo
	streaming := false
	if reader, ok := files.(runtime.GuestArtifactReader); ok {
		readCtx, cancel := context.WithCancel(ctx)
		if deadline := b.activityDeadline(); !deadline.IsZero() {
			cancel()
			readCtx, cancel = context.WithDeadline(ctx, deadline)
		}
		info, err = reader.StatArtifactFile(readCtx, b.ref(), name)
		cancel()
		if err == nil {
			if info.Path != name || info.Size < 0 || info.Size > MaxSandboxArtifactBytes || !guestarchive.ValidDigest(info.Version) {
				return nil, conflicts("GUEST_FILE_UNVERIFIED", "The Guest file metadata does not match the receipt.")
			}
			streaming = true
		} else {
			mapped := runtimeProblem(err)
			if mapped.Code == "GUEST_FILE_LIMIT" {
				return nil, &Error{Code: "GUEST_FILE_LIMIT", Message: "The file exceeds the 10 GiB artifact limit.", Status: http.StatusUnprocessableEntity}
			}
			if mapped.Code != "UNSUPPORTED_CAPABILITY" {
				return nil, mapped
			}
		}
	}
	key := NewID("guest-export")
	if streaming {
		if err := reserveArtifactBytes(ctx, tx, a.TenantID, a.UserID, info.Size); err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO sandbox_artifacts(tenant_id,id,owner_id,project_id,sandbox_id,workspace_id,ownership_generation,incarnation_id,filename,size_bytes,digest,ready,expires_at,chunk_size,file_version)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,false,clock_timestamp()+interval '`+artifactPendingTTL+`',$12,$13)`,
			a.TenantID, key, a.UserID, b.ProjectID, sandboxID, b.WorkspaceID, b.Ownership, b.Readiness.IncarnationID, artifactName(name), info.Size, artifactEmptySHA256, ArtifactStorageChunkSize, info.Version)
		if err != nil {
			return nil, err
		}
		reader := files.(runtime.GuestArtifactReader)
		return &artifactReservation{ID: key, Mode: artifactSaveStreamMode, Size: info.Size, Version: info.Version,
			Reader: reader, Ref: b.ref(), Deadline: b.activityDeadline(), Path: name}, nil
	}
	// Legacy Guest Agent or helper: only files within the old 8 MiB range can
	// be read in full. Larger files get an explicit capability error.
	_, file, err := s.guestFileRead(ctx, tx, a, sandboxID, name, 0, guestarchive.MaxArtifactFileBytes)
	if err != nil {
		mapped := runtimeProblem(err)
		if mapped.Code == "GUEST_FILE_LIMIT" {
			return nil, Unsupported("Artifacts larger than 8 MiB require a Native Guest Agent with large artifact range support. Rebuild and encapsulate the image with the updated Guest Agent.")
		}
		return nil, mapped
	}
	if file.Truncated || file.Size > guestarchive.MaxArtifactFileBytes {
		return nil, Unsupported("Artifacts larger than 8 MiB require a Native Guest Agent with large artifact range support. Rebuild and encapsulate the image with the updated Guest Agent.")
	}
	if file.Path != name || file.Size < 0 || int64(len(file.Content)) != file.Size || guestarchive.FileDigest(file.Content) != file.SHA256 {
		return nil, conflicts("GUEST_FILE_UNVERIFIED", "The Guest file range or digest does not match the receipt.")
	}
	if err := reserveArtifactBytes(ctx, tx, a.TenantID, a.UserID, file.Size); err != nil {
		return nil, err
	}
	digests := []string{}
	if file.Size > 0 {
		digests = []string{file.SHA256}
	}
	manifest, err := json.Marshal(digests)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO sandbox_artifacts(tenant_id,id,owner_id,project_id,sandbox_id,workspace_id,ownership_generation,incarnation_id,filename,size_bytes,digest,ready,expires_at,chunk_size,chunk_digests)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,false,clock_timestamp()+interval '`+artifactPendingTTL+`',$12,$13::jsonb)`,
		a.TenantID, key, a.UserID, b.ProjectID, sandboxID, b.WorkspaceID, b.Ownership, b.Readiness.IncarnationID, artifactName(name), file.Size, file.SHA256, ArtifactStorageChunkSize, manifest)
	if err != nil {
		return nil, err
	}
	return &artifactReservation{ID: key, Mode: artifactSaveInlineMode, Size: file.Size, Digest: file.SHA256, Content: file.Content, ChunkDigests: digests}, nil
}

type artifactChunkWriter struct {
	dst     io.Writer
	hash    hash.Hash
	written int64
}

func (w *artifactChunkWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 {
		_, _ = w.hash.Write(p[:n])
		w.written += int64(n)
	}
	return n, err
}

func (s *Service) streamSandboxArtifact(ctx context.Context, cmd Command, reservation *artifactReservation, artifactID string) (string, []string, error) {
	streamCtx := ctx
	var cancel context.CancelFunc
	if !reservation.Deadline.IsZero() {
		streamCtx, cancel = context.WithDeadline(ctx, reservation.Deadline)
		defer cancel()
	}
	if err := streamCtx.Err(); err != nil {
		return "", nil, err
	}
	writer, err := s.objects.createArtifact(streamCtx, cmd.Actor.TenantID, artifactID)
	if err != nil {
		return "", nil, err
	}
	closed := false
	closeWriter := func() error {
		if closed {
			return nil
		}
		closed = true
		return writer.Close()
	}
	whole := sha256.New()
	chunkCount := int((reservation.Size + ArtifactStorageChunkSize - 1) / ArtifactStorageChunkSize)
	digests := make([]string, 0, chunkCount)
	var offset int64
	for offset < reservation.Size {
		length := min(ArtifactStorageChunkSize, reservation.Size-offset)
		chunkHash := sha256.New()
		chunkWriter := &artifactChunkWriter{dst: io.MultiWriter(writer, whole), hash: chunkHash}
		receipt, err := reservation.Reader.ReadArtifactRange(streamCtx, reservation.Ref, reservation.Path, reservation.Version, offset, length, chunkWriter)
		if err != nil {
			_ = closeWriter()
			mapped := runtimeProblem(err)
			if mapped.Code == "SYNC_CONFLICT" {
				return "", nil, conflicts("SYNC_CONFLICT", "The Guest file changed during export.")
			}
			if mapped.Code == "GUEST_FILE_LIMIT" {
				return "", nil, &Error{Code: "GUEST_FILE_LIMIT", Message: "The Guest file changed size or exceeded the artifact limit during export.", Status: http.StatusUnprocessableEntity}
			}
			return "", nil, mapped
		}
		if receipt.Path != reservation.Path || receipt.Size != reservation.Size || receipt.Version != reservation.Version ||
			receipt.Offset != offset || receipt.Length != length || chunkWriter.written != length {
			_ = closeWriter()
			return "", nil, conflicts("SYNC_CONFLICT", "The Guest file changed or the range receipt differs during export.")
		}
		digests = append(digests, hex.EncodeToString(chunkHash.Sum(nil)))
		offset += length
		if err := streamCtx.Err(); err != nil {
			_ = closeWriter()
			return "", nil, err
		}
	}
	if err := closeWriter(); err != nil {
		return "", nil, err
	}
	if err := s.objects.verifyArtifact(ctx, cmd.Actor.TenantID, artifactID, reservation.Size); err != nil {
		if errors.Is(err, errObjectUnavailable) || errors.Is(err, errObjectCorrupt) {
			return "", nil, conflicts("ARTIFACT_UNVERIFIED", artifactVerifiedConflictText)
		}
		return "", nil, err
	}
	if digests == nil {
		digests = []string{}
	}
	return hex.EncodeToString(whole.Sum(nil)), digests, nil
}

func (s *Service) completeSandboxArtifact(ctx context.Context, cmd Command, sandboxID, artifactID, digest string, chunkSize int64, chunkDigests []string) (SandboxArtifact, error) {
	var result SandboxArtifact
	manifest, err := json.Marshal(chunkDigests)
	if err != nil {
		return result, err
	}
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		b, err := artifactSource(ctx, tx, a, sandboxID)
		if err != nil {
			return err
		}
		ready, bound, err := s.loadArtifactSaveState(ctx, tx, a, sandboxID, artifactID, b, &result)
		if err != nil {
			return err
		}
		if ready {
			// Another replay already completed this exact artifact.
			result.SHA256 = digest
			return nil
		}
		if err := runtimeBusy(ctx, tx, a, b); err != nil {
			return err
		}
		if !bound {
			return StaleVersion()
		}
		if err := b.canExecute(); err != nil {
			return err
		}
		if err := verifyPowerSession(ctx, tx, a, b); err != nil {
			return err
		}
		if _, err := currentActor(ctx, tx, a); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `UPDATE sandbox_artifacts SET ready=true,digest=$3,chunk_size=$4,chunk_digests=$5::jsonb,
			created_at=statement_timestamp(),expires_at=NULL,cleanup_after=NULL
			WHERE tenant_id=$1 AND id=$2 AND NOT ready AND expires_at>clock_timestamp() RETURNING created_at,expires_at`,
			a.TenantID, artifactID, digest, chunkSize, manifest).Scan(&result.Created, &result.Expires)
		if err != nil {
			return visibleError(err)
		}
		result.SHA256 = digest
		return audit(ctx, tx, cmd, artifactSaveAction, artifactID, "ready")
	})
	return result, err
}

func (s *Service) loadArtifactSaveState(ctx context.Context, tx pgx.Tx, a Actor, sandboxID, artifactID string, b sandboxRecord, result *SandboxArtifact) (ready, bound bool, err error) {
	err = tx.QueryRow(ctx, `SELECT `+artifactFields+`,a.ready,
		(a.ownership_generation=$6 AND a.incarnation_id=$7 AND a.workspace_id IS NOT DISTINCT FROM $8::text AND a.project_id=$9)`+artifactSelect+`
		AND a.id=$4 AND a.sandbox_id=$5 FOR UPDATE OF a`,
		a.TenantID, a.UserID, a.Role, artifactID, sandboxID, b.Ownership, b.Readiness.IncarnationID, b.WorkspaceID, b.ProjectID).
		Scan(&result.ID, &result.Project, &result.Sandbox, &result.Filename, &result.Size, &result.SHA256, &result.Created, &result.Expires, &ready, &bound)
	err = visibleError(err)
	return ready, bound, err
}

func (s *Service) abortArtifactReservation(ctx context.Context, cmd Command, artifactID string) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	err := s.transaction(cleanup, func(tx pgx.Tx) error {
		var quota int64
		err := tx.QueryRow(cleanup, `SELECT artifact_quota_bytes FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$2 FOR NO KEY UPDATE`,
			cmd.Actor.TenantID, cmd.Actor.UserID).Scan(&quota)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var ready bool
		err = tx.QueryRow(cleanup, `SELECT ready FROM sandbox_artifacts WHERE tenant_id=$1 AND id=$2 AND owner_id=$3 FOR UPDATE`,
			cmd.Actor.TenantID, artifactID, cmd.Actor.UserID).Scan(&ready)
		if errors.Is(err, pgx.ErrNoRows) {
			if err := s.objects.remove(cleanup, cmd.Actor.TenantID, artifactID); err != nil {
				return err
			}
			_, err = tx.Exec(cleanup, `DELETE FROM idempotency_keys WHERE tenant_id=$1 AND user_id=$2 AND action=$3 AND idempotency_key=$4 AND response=to_jsonb($5::text)`,
				cmd.Actor.TenantID, cmd.Actor.UserID, artifactSaveAction, cmd.Key, artifactID)
			return err
		}
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		tag, err := tx.Exec(cleanup, `DELETE FROM sandbox_artifacts WHERE tenant_id=$1 AND id=$2 AND owner_id=$3 AND NOT ready`,
			cmd.Actor.TenantID, artifactID, cmd.Actor.UserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		if _, err := tx.Exec(cleanup, `DELETE FROM idempotency_keys WHERE tenant_id=$1 AND user_id=$2 AND action=$3 AND idempotency_key=$4 AND response=to_jsonb($5::text)`,
			cmd.Actor.TenantID, cmd.Actor.UserID, artifactSaveAction, cmd.Key, artifactID); err != nil {
			return err
		}
		return s.objects.remove(cleanup, cmd.Actor.TenantID, artifactID)
	})
	if err != nil {
		s.log.Error("artifact reservation cleanup delayed", "error_type", fmt.Sprintf("%T", err))
	}
}

func (s *Service) SandboxArtifacts(ctx context.Context, actor Actor, project, sandbox, cursor string, limit int) (environmentPage[SandboxArtifact], error) {
	var page environmentPage[SandboxArtifact]
	if limit < 1 || limit > 200 || project != "" && !ValidID(project) || sandbox != "" && !ValidID(sandbox) || cursor != "" && !exportFileID.MatchString(cursor) {
		return page, Invalid("Invalid artifact filters.")
	}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT "+artifactFields+artifactSelect+` AND a.ready AND ($4='' OR a.project_id=$4) AND ($5='' OR a.sandbox_id=$5) AND a.id>$6 ORDER BY a.id LIMIT $7`, a.TenantID, a.UserID, a.Role, project, sandbox, cursor, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		items := []SandboxArtifact{}
		for rows.Next() {
			var item SandboxArtifact
			if err := rows.Scan(&item.ID, &item.Project, &item.Sandbox, &item.Filename, &item.Size, &item.SHA256, &item.Created, &item.Expires); err != nil {
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		page = environmentPageOf(items, limit, func(item SandboxArtifact) string { return item.ID })
		return nil
	})
	return page, err
}

func (s *Service) loadArtifactRecord(ctx context.Context, tx pgx.Tx, a Actor, id string, lock string) (SandboxArtifact, *artifactManifest, error) {
	var item SandboxArtifact
	var chunkSize *int64
	var chunkDigests []byte
	args := []any{a.TenantID, a.UserID, a.Role, id}
	const from = artifactSelect + " AND a.ready AND a.id=$4"
	err := tx.QueryRow(ctx, "SELECT "+artifactFields+",a.chunk_size,a.chunk_digests"+from+lock, args...).
		Scan(&item.ID, &item.Project, &item.Sandbox, &item.Filename, &item.Size, &item.SHA256, &item.Created, &item.Expires, &chunkSize, &chunkDigests)
	if err != nil {
		return item, nil, visibleError(err)
	}
	manifest, err := parseArtifactManifest(item.Size, chunkSize, chunkDigests)
	if err != nil {
		return item, nil, err
	}
	return item, manifest, nil
}

func (s *Service) StreamSandboxArtifact(ctx context.Context, cmd Command, id string, consume func(SandboxArtifact, io.Reader) error) error {
	if _, err := s.objectStore(); err != nil {
		return err
	}
	if !exportFileID.MatchString(id) {
		return NotFound()
	}
	if consume == nil {
		return Invalid("An artifact consumer is required.")
	}
	var item SandboxArtifact
	var manifest *artifactManifest
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		item, manifest, err = s.loadArtifactRecord(ctx, tx, a, id, " FOR SHARE OF a")
		if err != nil {
			return err
		}
		if err = lockProjectRead(ctx, tx, a, item.Project); err != nil {
			return err
		}
		if _, err = currentActor(ctx, tx, a); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	reader, err := s.objects.openArtifactRange(ctx, cmd.Actor.TenantID, id, item.Size, 0, item.Size)
	if errors.Is(err, errObjectUnavailable) || errors.Is(err, errObjectCorrupt) {
		return conflicts("ARTIFACT_UNVERIFIED", artifactVerifiedConflictText)
	}
	if err != nil {
		return err
	}
	verifier := newArtifactVerifyingReader(contextReader{ctx, reader}, item.Size, item.SHA256, manifest)
	consumeErr := consume(item, verifier)
	if consumeErr == nil && !verifier.done {
		_, consumeErr = io.Copy(io.Discard, verifier)
	}
	closeErr := reader.Close()
	if consumeErr == nil {
		consumeErr = closeErr
	}
	if consumeErr != nil {
		if errors.Is(consumeErr, errObjectCorrupt) || errors.Is(consumeErr, errObjectUnavailable) {
			return conflicts("ARTIFACT_UNVERIFIED", artifactVerifiedConflictText)
		}
		return consumeErr
	}
	if !verifier.verified {
		return conflicts("ARTIFACT_UNVERIFIED", artifactVerifiedConflictText)
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		args := []any{a.TenantID, a.UserID, a.Role, id}
		const from = artifactSelect + " AND a.ready AND a.id=$4"
		var ok bool
		if err = tx.QueryRow(ctx, "SELECT true"+from, args...).Scan(&ok); err != nil {
			return visibleError(err)
		}
		if err = lockProjectRead(ctx, tx, a, item.Project); err != nil {
			return err
		}
		if _, err = currentActor(ctx, tx, a); err != nil {
			return err
		}
		return audit(ctx, tx, cmd, "sandbox.artifact.download", id, "read")
	})
}

func (s *Service) OpenSandboxArtifact(ctx context.Context, cmd Command, id string) (SandboxArtifact, []byte, error) {
	var result SandboxArtifact
	var data bytes.Buffer
	err := s.StreamSandboxArtifact(ctx, cmd, id, func(item SandboxArtifact, reader io.Reader) error {
		result = item
		_, err := io.Copy(&data, reader)
		return err
	})
	if err != nil {
		return SandboxArtifact{}, nil, err
	}
	return result, data.Bytes(), nil
}

type artifactVerifyingReader struct {
	reader     io.Reader
	size       int64
	expected   string
	manifest   *artifactManifest
	whole      hash.Hash
	chunk      hash.Hash
	read       int64
	chunkRead  int64
	chunkIndex int
	done       bool
	verified   bool
}

func newArtifactVerifyingReader(reader io.Reader, size int64, digest string, manifest *artifactManifest) *artifactVerifyingReader {
	v := &artifactVerifyingReader{reader: reader, size: size, expected: digest, manifest: manifest, whole: sha256.New()}
	if manifest != nil {
		v.chunk = sha256.New()
	}
	return v
}

func (v *artifactVerifyingReader) finishChunk() error {
	if v.manifest == nil || v.chunkIndex >= len(v.manifest.digests) || hex.EncodeToString(v.chunk.Sum(nil)) != v.manifest.digests[v.chunkIndex] {
		return errObjectCorrupt
	}
	v.chunkIndex++
	v.chunk.Reset()
	v.chunkRead = 0
	return nil
}

func (v *artifactVerifyingReader) finish() error {
	if v.done {
		return nil
	}
	if v.read != v.size {
		return errObjectCorrupt
	}
	if v.manifest != nil {
		if v.chunkRead > 0 {
			if err := v.finishChunk(); err != nil {
				return err
			}
		}
		if v.chunkIndex != len(v.manifest.digests) || v.chunkRead != 0 {
			return errObjectCorrupt
		}
	}
	if hex.EncodeToString(v.whole.Sum(nil)) != v.expected {
		return errObjectCorrupt
	}
	v.done = true
	v.verified = true
	return nil
}

func (v *artifactVerifyingReader) Read(p []byte) (int, error) {
	if v.done {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if v.read >= v.size {
		if err := v.finish(); err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	limit := int64(len(p))
	if remaining := v.size - v.read; limit > remaining {
		limit = remaining
	}
	if v.manifest != nil {
		if remaining := v.manifest.chunkSize - v.chunkRead; limit > remaining {
			limit = remaining
		}
	}
	n, err := v.reader.Read(p[:limit])
	if n > 0 {
		v.read += int64(n)
		_, _ = v.whole.Write(p[:n])
		if v.manifest != nil {
			v.chunkRead += int64(n)
			_, _ = v.chunk.Write(p[:n])
			if v.chunkRead > v.manifest.chunkSize {
				return 0, errObjectCorrupt
			}
			if v.chunkRead == v.manifest.chunkSize {
				if finishErr := v.finishChunk(); finishErr != nil {
					return 0, finishErr
				}
			}
		}
		if v.read > v.size {
			return 0, errObjectCorrupt
		}
		if v.read == v.size {
			if finishErr := v.finish(); finishErr != nil {
				return 0, finishErr
			}
			return n, nil
		}
	}
	if errors.Is(err, io.EOF) {
		if v.read != v.size {
			return 0, errObjectCorrupt
		}
		if finishErr := v.finish(); finishErr != nil {
			return 0, finishErr
		}
		if n > 0 {
			return n, nil
		}
		return 0, io.EOF
	}
	if err != nil {
		return n, err
	}
	return n, nil
}

func (s *Service) readArtifactObjectRange(ctx context.Context, tenant, id string, size, offset, length int64) ([]byte, error) {
	reader, err := s.objects.openArtifactRange(ctx, tenant, id, size, offset, length)
	if err != nil {
		if errors.Is(err, errObjectUnavailable) || errors.Is(err, errObjectCorrupt) {
			return nil, conflicts("ARTIFACT_UNVERIFIED", artifactVerifiedConflictText)
		}
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(contextReader{ctx, reader}, length+1))
	closeErr := reader.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if int64(len(data)) != length {
		return nil, conflicts("ARTIFACT_UNVERIFIED", artifactVerifiedConflictText)
	}
	return data, nil
}

func (s *Service) readArtifactRangeVerified(ctx context.Context, tenant string, item SandboxArtifact, manifest *artifactManifest, offset, length int64) ([]byte, error) {
	if offset < 0 || length < 0 || offset > item.Size || length > item.Size-offset {
		return nil, Invalid("Offset exceeds file size.")
	}
	if manifest == nil {
		if item.Size > MaxObjectSize {
			return nil, conflicts("ARTIFACT_UNVERIFIED", "The artifact manifest is missing.")
		}
		data, err := s.readArtifactObjectRange(ctx, tenant, item.ID, item.Size, 0, item.Size)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != item.SHA256 {
			return nil, conflicts("ARTIFACT_UNVERIFIED", artifactVerifiedConflictText)
		}
		return data[offset : offset+length], nil
	}
	if length == 0 {
		return []byte{}, nil
	}
	start, end := offset, offset+length
	first := start / manifest.chunkSize
	last := (end - 1) / manifest.chunkSize
	out := make([]byte, 0, length)
	for index := first; index <= last; index++ {
		chunkStart := index * manifest.chunkSize
		chunkLength := min(manifest.chunkSize, item.Size-chunkStart)
		chunk, err := s.readArtifactObjectRange(ctx, tenant, item.ID, item.Size, chunkStart, chunkLength)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(chunk)
		if hex.EncodeToString(sum[:]) != manifest.digests[index] {
			return nil, conflicts("ARTIFACT_UNVERIFIED", "The artifact chunk could not be verified.")
		}
		subStart := max(start, chunkStart)
		subEnd := min(end, chunkStart+chunkLength)
		out = append(out, chunk[subStart-chunkStart:subEnd-chunkStart]...)
	}
	return out, nil
}

func (s *Service) ReadSandboxArtifact(ctx context.Context, cmd Command, id string, offset, limit int) (ArtifactChunk, error) {
	if limit < 1 || limit > ArtifactChunkSize || offset < 0 {
		return ArtifactChunk{}, Invalid("Invalid artifact range.")
	}
	if _, err := s.objectStore(); err != nil {
		return ArtifactChunk{}, err
	}
	if !exportFileID.MatchString(id) {
		return ArtifactChunk{}, NotFound()
	}
	var out ArtifactChunk
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		item, manifest, err := s.loadArtifactRecord(ctx, tx, a, id, " FOR SHARE OF a")
		if err != nil {
			return err
		}
		if err = lockProjectRead(ctx, tx, a, item.Project); err != nil {
			return err
		}
		if int64(offset) > item.Size {
			return Invalid("Offset exceeds file size.")
		}
		end := min(int64(offset)+int64(limit), item.Size)
		data, err := s.readArtifactRangeVerified(ctx, a.TenantID, item, manifest, int64(offset), end-int64(offset))
		if err != nil {
			return err
		}
		if _, err = currentActor(ctx, tx, a); err != nil {
			return err
		}
		args := []any{a.TenantID, a.UserID, a.Role, id}
		const from = artifactSelect + " AND a.ready AND a.id=$4"
		var ok bool
		if err = tx.QueryRow(ctx, "SELECT true"+from, args...).Scan(&ok); err != nil {
			return visibleError(err)
		}
		if err = audit(ctx, tx, cmd, "sandbox.artifact.download", id, "read"); err != nil {
			return err
		}
		chunk := ArtifactChunk{ID: id, Size: item.Size, SHA256: item.SHA256, Offset: offset, Encoding: "base64", Content: base64.StdEncoding.EncodeToString(data)}
		if end < item.Size {
			next := int(end)
			chunk.Next = &next
		}
		out = chunk
		return nil
	})
	return out, err
}

func (s *Service) DeleteSandboxArtifact(ctx context.Context, cmd Command, id string) (DeletedSandboxArtifact, error) {
	var result DeletedSandboxArtifact
	if _, err := s.objectStore(); err != nil {
		return result, err
	}
	if !exportFileID.MatchString(id) {
		return result, NotFound()
	}
	result, err := mutateArtifact(ctx, s, cmd, "sandbox.artifact.delete", []string{id}, nil, func(tx pgx.Tx, a Actor) (DeletedSandboxArtifact, error) {
		if _, err := lockArtifactQuota(ctx, tx, a.TenantID, a.UserID); err != nil {
			return result, err
		}
		var item SandboxArtifact
		args := []any{a.TenantID, a.UserID, a.Role, id}
		const from = artifactSelect + " AND a.ready AND a.id=$4"
		if err := tx.QueryRow(ctx, "SELECT "+artifactFields+from+" FOR UPDATE OF a", args...).
			Scan(&item.ID, &item.Project, &item.Sandbox, &item.Filename, &item.Size, &item.SHA256, &item.Created, &item.Expires); err != nil {
			return result, visibleError(err)
		}
		if err := lockProjectRead(ctx, tx, a, item.Project); err != nil {
			return result, err
		}
		if _, err := currentActor(ctx, tx, a); err != nil {
			return result, err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM sandbox_artifacts WHERE tenant_id=$1 AND id=$2 AND owner_id=$3 AND ready`,
			a.TenantID, id, a.UserID)
		if err != nil {
			return result, err
		}
		if tag.RowsAffected() != 1 {
			return result, NotFound()
		}
		if err := s.objects.remove(ctx, a.TenantID, id); err != nil {
			return result, err
		}
		if err := audit(ctx, tx, cmd, "sandbox.artifact.delete", id, "deleted"); err != nil {
			return result, err
		}
		return DeletedSandboxArtifact{ArtifactID: id, Deleted: true}, nil
	})
	return result, err
}
