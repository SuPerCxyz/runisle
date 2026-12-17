package platform

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
)

type WorkspaceExportRequest struct {
	Format     string `json:"format"`
	Checkpoint string `json:"checkpoint_id,omitempty"`
	Revision   string `json:"project_revision_manifest_id,omitempty"`
	Repository string `json:"repository_id,omitempty"`
}

type WorkspaceExport struct {
	ID        string    `json:"artifact_id"`
	Size      int64     `json:"size_bytes"`
	SHA256    string    `json:"sha256"`
	URI       string    `json:"download_uri"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (input WorkspaceExportRequest) valid() bool {
	if input.Checkpoint != "" && !ValidID(input.Checkpoint) || input.Revision != "" && !ValidID(input.Revision) {
		return false
	}
	switch input.Format {
	case "tar", "zip":
		return input.Repository == "" && (input.Checkpoint == "" || input.Revision == "")
	case "patch", "git_bundle":
		return ValidID(input.Repository)
	default:
		return false
	}
}

func (input WorkspaceExportRequest) DownloadType() (string, string) {
	switch input.Format {
	case "zip":
		return "application/zip", "workspace.zip"
	case "patch":
		return "text/x-diff", "workspace.patch"
	case "git_bundle":
		return "application/x-git-bundle", "workspace.bundle"
	default:
		return "application/x-tar", "workspace.tar"
	}
}

// CreateWorkspaceExport records an expiring reference to bytes verified against fixed sources.
func (s *Service) CreateWorkspaceExport(ctx context.Context, cmd Command, id string, input WorkspaceExportRequest) (WorkspaceExport, error) {
	if !ValidID(id) || !input.valid() {
		return WorkspaceExport{}, Invalid("A workspace, export format and matching source references are required.")
	}
	w, err := readWorkspace(ctx, s.pool, cmd.Actor, id, false)
	if err != nil {
		return WorkspaceExport{}, err
	}
	input, err = s.pinWorkspaceExport(ctx, cmd.Actor, w, input)
	if err != nil {
		return WorkspaceExport{}, err
	}
	archive, err := s.prepareWorkspaceExport(ctx, cmd.Actor, w, input)
	if err != nil {
		return WorkspaceExport{}, err
	}
	defer archive.Close()

	var result WorkspaceExport
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		// Serialize new and renewed export tickets with the retention gate.
		if err := lockProjectRead(ctx, tx, actor, w.ProjectID); err != nil {
			return err
		}
		w, err := readWorkspace(ctx, tx, actor, id, false)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO workspace_export_artifacts AS a(tenant_id,project_id,workspace_id,creator_id,id,
			checkpoint_id,project_revision_id,repository_id,format,size_bytes,sha256,expires_at)
			VALUES($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),NULLIF($8,''),$9,$10,$11,clock_timestamp()+interval '15 minutes')
			ON CONFLICT ON CONSTRAINT workspace_export_dedup DO UPDATE SET
				id=CASE WHEN a.expires_at<=clock_timestamp() OR a.sha256<>EXCLUDED.sha256 OR a.size_bytes<>EXCLUDED.size_bytes THEN EXCLUDED.id ELSE a.id END,
				size_bytes=EXCLUDED.size_bytes,sha256=EXCLUDED.sha256,
				expires_at=CASE WHEN a.expires_at<=clock_timestamp() OR a.sha256<>EXCLUDED.sha256 OR a.size_bytes<>EXCLUDED.size_bytes THEN EXCLUDED.expires_at ELSE a.expires_at END
			RETURNING id,size_bytes,sha256,expires_at`,
			actor.TenantID, w.ProjectID, w.ID, actor.UserID, NewID("ws-export"), input.Checkpoint, input.Revision,
			input.Repository, input.Format, archive.Size, archive.SHA256).Scan(&result.ID, &result.Size, &result.SHA256, &result.ExpiresAt)
		if err != nil {
			return err
		}
		return audit(ctx, tx, cmd, "workspace.export", result.ID, "ready")
	})
	if err != nil {
		return WorkspaceExport{}, err
	}
	result.URI = "microvm://workspaces/" + id + "/exports/" + result.ID
	return result, nil
}

func (s *Service) pinWorkspaceExport(ctx context.Context, actor Actor, w workspaceRecord, input WorkspaceExportRequest) (WorkspaceExportRequest, error) {
	if input.Format == "git_bundle" {
		if input.Checkpoint != "" && input.Revision != "" {
			return input, Invalid("Select a checkpoint or a revision for the Git bundle.")
		}
		if input.Checkpoint == "" && input.Revision == "" {
			input.Checkpoint = valueOrEmpty(w.LastCheckpointID)
		}
		if input.Checkpoint != "" {
			c, err := readCheckpoint(ctx, s.pool, actor, w, input.Checkpoint)
			if err != nil {
				return input, err
			}
			for _, state := range c.Git {
				if state.RepositoryID == input.Repository {
					return input, nil
				}
			}
			input.Revision, input.Checkpoint = c.BaseRevisionID, ""
		}
		if input.Revision == "" {
			input.Revision = w.BaseRevisionID
		}
		return input, nil
	}
	if input.Checkpoint == "" && (input.Format == "patch" || input.Revision == "") {
		input.Checkpoint = valueOrEmpty(w.LastCheckpointID)
		if input.Checkpoint == "" && (w.FileDigest != w.BaseDigest || w.WriterID != nil || w.WriterLease != nil ||
			input.Format == "patch" && input.Revision != "" && input.Revision != w.BaseRevisionID) {
			return input, conflicts("CHECKPOINT_REQUIRED", "Save the workspace before exporting its changes.")
		}
	}
	if input.Checkpoint == "" && input.Revision == "" {
		input.Revision = w.BaseRevisionID
	}
	if input.Format == "patch" && input.Revision == "" {
		c, err := readCheckpoint(ctx, s.pool, actor, w, input.Checkpoint)
		if err != nil {
			return input, err
		}
		input.Revision = c.BaseRevisionID
	}
	return input, nil
}

func (s *Service) OpenWorkspaceExport(ctx context.Context, actor Actor, id, artifactID string, maxBytes int64) (WorkspaceExportRequest, *PreparedWorkspaceArchive, error) {
	if !ValidID(id) || !ValidID(artifactID) {
		return WorkspaceExportRequest{}, nil, NotFound()
	}
	w, err := readWorkspace(ctx, s.pool, actor, id, false)
	if err != nil {
		return WorkspaceExportRequest{}, nil, err
	}
	read := func(query queryRow, actor Actor) (WorkspaceExportRequest, WorkspaceExport, error) {
		var input WorkspaceExportRequest
		var result WorkspaceExport
		err := query.QueryRow(ctx, `SELECT a.format,COALESCE(a.checkpoint_id,''),COALESCE(a.project_revision_id,''),
			COALESCE(a.repository_id,''),a.size_bytes,a.sha256 FROM workspace_export_artifacts a
			WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.workspace_id=$3 AND a.id=$4 AND a.creator_id=$5
			AND a.expires_at>clock_timestamp()`, actor.TenantID, w.ProjectID, id, artifactID, actor.UserID).
			Scan(&input.Format, &input.Checkpoint, &input.Revision, &input.Repository, &result.Size, &result.SHA256)
		return input, result, visibleError(err)
	}
	input, expected, err := read(s.pool, actor)
	if err != nil {
		return input, nil, err
	}
	if maxBytes > 0 && expected.Size > maxBytes {
		return input, nil, Unsupported("Use the authenticated REST download endpoint for this export size.")
	}
	archive, err := s.prepareWorkspaceExport(ctx, actor, w, input)
	if err != nil {
		return input, nil, err
	}
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if _, err := readWorkspace(ctx, tx, actor, id, false); err != nil {
			return err
		}
		currentInput, current, err := read(tx, actor)
		if err != nil {
			return err
		}
		if currentInput != input || current != expected || archive.Size != current.Size || archive.SHA256 != current.SHA256 {
			return conflicts("ARTIFACT_UNVERIFIED", "The workspace export bytes no longer match the published digest.")
		}
		return nil
	})
	if err != nil {
		archive.Close()
		return input, nil, err
	}
	return input, archive, nil
}

func (s *Service) workspaceExportFiles(ctx context.Context, actor Actor, w workspaceRecord, checkpointID, revisionID string) ([]File, error) {
	var files []File
	var err error
	if checkpointID != "" {
		checkpoint, err := readCheckpoint(ctx, s.pool, actor, w, checkpointID)
		if err != nil {
			return nil, err
		}
		digest, err := contentDigest(checkpoint.Files)
		if err != nil || digest != checkpoint.ManifestDigest {
			return nil, errSnapshotDigest
		}
		files = checkpoint.Files
	} else {
		revision, readErr := readRevision(ctx, s.pool, actor.TenantID, w.ProjectID, revisionID)
		if readErr != nil {
			return nil, readErr
		}
		files, err = projectFiles(ctx, s.pool, actor.TenantID, revision)
		if err != nil {
			return nil, err
		}
	}
	files, err = workspaceExportAllowedFiles(files)
	if err != nil {
		return nil, err
	}
	return files, verifyManifestReferences(ctx, s.pool, actor.TenantID, w.ProjectID, files)
}

func workspaceExportAllowedFiles(files []File) ([]File, error) {
	if err := ValidateSourceManifest(files); err != nil {
		return nil, err
	}
	// Reapply the secret exclusion to old snapshots that predate Guest collection.
	files = slices.DeleteFunc(files, func(file File) bool {
		exclusion := guestarchive.CheckpointExclusion(file.Path)
		return exclusion == "potential_secret" || exclusion == "repository_metadata"
	})
	// Removing an entry can change a link's resolution.
	if err := ValidateSourceManifest(files); err != nil {
		return nil, err
	}
	return files, nil
}

func (s *Service) prepareWorkspaceExport(ctx context.Context, actor Actor, w workspaceRecord, input WorkspaceExportRequest) (*PreparedWorkspaceArchive, error) {
	store, err := s.objectStore()
	if err != nil {
		return nil, err
	}
	if input.Format == "git_bundle" || input.Format == "patch" {
		return s.prepareGitExport(ctx, actor, w, input, store)
	}
	files, err := s.workspaceExportFiles(ctx, actor, w, input.Checkpoint, input.Revision)
	if err != nil {
		return nil, err
	}
	digest, err := contentDigest(files)
	if err != nil {
		return nil, err
	}
	readFile := func(file File, target io.Writer) error { return store.readFile(ctx, actor.TenantID, file, target) }
	if input.Format == "zip" {
		size := int64(128)
		for _, file := range files {
			// The name occurs in both ZIP headers. Stored entries do not have compression overhead.
			size += file.Size + int64(256+2*len(file.Path)+len(file.LinkTarget))
			if size > maxFileSize {
				return nil, workspaceExportSizeError()
			}
		}
		reservation, err := s.reserveArchiveTransfer(ctx, actor, size)
		if err != nil {
			return nil, err
		}
		return stageWorkspaceOutput(ctx, reservation, digest, func(w io.Writer) error {
			return writeWorkspaceZip(ctx, w, files, readFile)
		})
	}
	stage, release, limit, err := s.reserveArchiveFile(ctx, actor, files)
	if err != nil {
		return nil, err
	}
	archive, err := prepareFileArchive(ctx, stage, files, digest, limit, readFile)
	if err != nil {
		stage.Close()
		release()
		return nil, gitArchiveError(err)
	}
	archive.release = release
	context.AfterFunc(ctx, func() { archive.Close() })
	return archive, nil
}

func writeWorkspaceZip(ctx context.Context, target io.Writer, files []File, read func(File, io.Writer) error) error {
	stream := zip.NewWriter(target)
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		mode := os.FileMode(file.Mode)
		if file.LinkTarget != "" {
			mode |= os.ModeSymlink
		}
		header := zip.FileHeader{Name: file.Path, Method: zip.Store}
		header.SetMode(mode)
		output, err := stream.CreateHeader(&header)
		if err != nil {
			return err
		}
		if file.LinkTarget != "" {
			_, err = io.WriteString(output, file.LinkTarget)
		} else {
			err = read(file, output)
		}
		if err != nil {
			return err
		}
	}
	return stream.Close()
}

func stageWorkspaceOutput(ctx context.Context, reservation archiveReservation, manifestDigest string, write func(io.Writer) error) (*PreparedWorkspaceArchive, error) {
	digest := sha256.New()
	output := &archiveWriter{destination: io.MultiWriter(reservation.file, digest), limit: reservation.limit}
	result := &PreparedWorkspaceArchive{ManifestDigest: manifestDigest, file: reservation.file, release: reservation.release}
	if err := write(output); err != nil {
		result.Close()
		return nil, gitArchiveError(err)
	}
	if _, err := reservation.file.Seek(0, io.SeekStart); err != nil {
		result.Close()
		return nil, err
	}
	result.SHA256, result.Size = hex.EncodeToString(digest.Sum(nil)), output.size
	context.AfterFunc(ctx, func() { result.Close() })
	return result, nil
}

func (s *Service) cleanupExpiredWorkspaceExports(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `WITH expired AS (
		SELECT tenant_id,id FROM workspace_export_artifacts WHERE expires_at<=clock_timestamp()
		ORDER BY expires_at LIMIT 128 FOR UPDATE SKIP LOCKED
	) DELETE FROM workspace_export_artifacts a USING expired e WHERE (a.tenant_id,a.id)=(e.tenant_id,e.id)`)
	return err
}

func workspaceExportSizeError() error {
	return &Error{Code: "QUOTA_EXCEEDED", Message: fmt.Sprint("The export exceeds the ", maxFileSize, " byte transfer limit."), Status: 413}
}
