package platform

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

type checkpointObject struct {
	ObjectRef
	offset int64
}

type checkpointCapture struct {
	startedAt   time.Time
	files       []File
	objects     map[string]checkpointObject
	git         []workspaceGitState
	packOffsets []int64
	lineage     []map[string]bool
}

func (s *Service) captureGuestCheckpoint(ctx context.Context, job *claim, work runtimeWork, provider runtime.Provider) (*checkpointCapture, error) {
	b, actor := work.Sandbox, work.Actor
	deadline := b.activityDeadline()
	if idle := b.Budget.IdleDeleteAt; idle != nil {
		deadline = minDeadline(deadline, *idle)
	}
	if idle := b.Budget.IdleDeadlineAt; idle != nil && (valueOrEmpty(b.Budget.IdleAction) == "delete" || valueOrEmpty(b.Budget.IdleAction) == "stop") {
		deadline = minDeadline(deadline, *idle)
	}
	var keyDeadline time.Time
	if err := s.pool.QueryRow(ctx, `SELECT expires_at FROM api_keys WHERE tenant_id=$1 AND user_id=$2 AND id=$3 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, actor.TenantID, actor.UserID, actor.KeyID).Scan(&keyDeadline); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		return nil, Unauthorized()
	}
	ctx, cancel := context.WithDeadline(ctx, minDeadline(deadline, keyDeadline))
	defer cancel()
	exporter, ok := provider.(runtime.WorkspaceCheckpointExporter)
	if !ok || !runtime.GuestWorkspaceAvailable(provider) {
		return nil, Unsupported("The owning runtime cannot collect a current Workspace checkpoint.")
	}
	if err := b.verifyWorkspaceFence(ctx, s.pool, actor, false); err != nil {
		return nil, err
	}
	w, err := readWorkspace(ctx, s.pool, actor, *b.WorkspaceID, false)
	if err != nil {
		return nil, err
	}
	if w.CurrentGeneration != *b.WorkspaceGeneration {
		return nil, StaleVersion()
	}
	repositories, err := s.checkpointGitSources(ctx, provider, actor, w)
	if err != nil {
		return nil, err
	}
	selection := guestarchive.CheckpointSelection{IncludeNew: work.Payload.Checkpoint.IncludeNew}
	for _, repo := range repositories {
		selection.GitMounts = append(selection.GitMounts, repo.MountPath)
	}
	if !selection.IncludeNew {
		for _, file := range w.Files {
			if guestarchive.CheckpointPath(file.Path) {
				selection.KnownPaths = append(selection.KnownPaths, file.Path)
			}
		}
	}
	archive, err := s.reserveArchiveTransfer(ctx, actor, 0)
	if err != nil {
		return nil, err
	}
	defer archive.release()
	defer archive.file.Close()
	writer := &archiveWriter{destination: archive.file, limit: archive.limit}
	binding := guestarchive.Binding{WorkspaceID: w.ID, IncarnationID: b.Readiness.IncarnationID,
		Generation: int64(w.CurrentGeneration), LeaseEpoch: *b.WorkspaceLeaseEpoch}
	startedAt := time.Now().UTC()
	receipt, err := exporter.ExportWorkspaceCheckpoint(ctx, b.ref(), binding, selection, writer)
	if writer.exceeded {
		return nil, &Error{Code: "QUOTA_EXCEEDED", Message: "The Guest archive exceeded the tenant storage budget.", Status: http.StatusRequestEntityTooLarge}
	}
	if err != nil {
		return nil, err
	}
	if receipt.Binding != binding || receipt.Size != writer.size || receipt.GitMetadata != (len(repositories) != 0) ||
		guestarchive.Verify(ctx, receipt, io.NewSectionReader(archive.file, 0, writer.size)) != nil {
		return nil, conflicts("WORKSPACE_RECEIPT_MISMATCH", "The Guest archive did not match the current workspace and its bytes.")
	}
	contents, err := readCheckpointCapture(ctx, archive.file, receipt.Size, repositories)
	if err != nil {
		if errors.Is(err, guestarchive.ErrInvalid) {
			return nil, conflicts("INVALID_GUEST_ARCHIVE", "The Guest checkpoint contains unsupported entries.")
		}
		return nil, err
	}
	contents.startedAt = startedAt
	if err := s.verifyCapturedGitLineage(ctx, actor, contents, repositories); err != nil {
		return nil, err
	}
	if !selection.IncludeNew {
		known := fileIndex(w.Files)
		tracked := checkpointTrackedFiles(contents.git)
		for _, file := range contents.files {
			if _, exists := known[file.Path]; !exists && !tracked[file.Path] {
				return nil, conflicts("INVALID_GUEST_ARCHIVE", "The Guest checkpoint contains a file outside its selection.")
			}
		}
	}
	for _, file := range w.Files {
		if !guestarchive.CheckpointPath(file.Path) {
			contents.files = append(contents.files, file)
		}
	}
	slices.SortFunc(contents.files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	if err := ValidateSourceManifest(contents.files); err != nil {
		return nil, err
	}
	contents.git = contents.changedGit(repositories)
	if err := b.verifyWorkspaceFence(ctx, s.pool, actor, false); err != nil {
		return nil, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE object_archive_reservations SET size_bytes=$3 WHERE tenant_id=$1 AND id=$2
		AND size_bytes>=$3 AND expires_at>clock_timestamp()`, actor.TenantID, archive.name, receipt.Size)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, conflicts("ARCHIVE_RESERVATION_EXPIRED", "The temporary Guest archive reservation expired before publication.")
	}
	cmd := job.Command
	cmd.Actor = actor
	if err := s.storeCheckpointObjects(ctx, cmd, job.ID, w.ProjectID, archive.file, contents.referencedObjects()); err != nil {
		return nil, err
	}
	return &contents, nil
}

func readCheckpointCapture(ctx context.Context, source io.ReaderAt, length int64, repositories []GitRepositoryRevision) (checkpointCapture, error) {
	result := checkpointCapture{files: []File{}, objects: make(map[string]checkpointObject),
		git: make([]workspaceGitState, len(repositories)), packOffsets: make([]int64, len(repositories)), lineage: make([]map[string]bool, len(repositories))}
	gitPaths := gitCapturePaths(repositories)
	section := io.NewSectionReader(source, 0, length)
	stream := tar.NewReader(section)
	seen := make(map[string]bool)
	buffer := make([]byte, MaxObjectSize)
	var padding int64
	for {
		if err := ctx.Err(); err != nil {
			return checkpointCapture{}, err
		}
		before, _ := section.Seek(0, io.SeekCurrent)
		header, err := stream.Next()
		offset, _ := section.Seek(0, io.SeekCurrent)
		if errors.Is(err, io.EOF) {
			if offset != length || offset-before != padding+1024 {
				return checkpointCapture{}, guestarchive.ErrInvalid
			}
			if err := result.verifyGit(ctx, source, repositories); err != nil {
				return checkpointCapture{}, err
			}
			return result, nil
		}
		if err != nil || seen[header.Name] || header.Mode < 0 || header.Mode > 0777 ||
			header.Size < 0 || header.Size > length-offset {
			return checkpointCapture{}, guestarchive.ErrInvalid
		}
		for key := range header.PAXRecords {
			if key != "path" && key != "linkpath" && key != "size" {
				return checkpointCapture{}, guestarchive.ErrInvalid
			}
		}
		seen[header.Name] = true
		padding = (512 - header.Size%512) % 512
		if entry, exists := gitPaths[header.Name]; exists {
			if err := entry.read(ctx, stream, header, offset, buffer, &result); err != nil {
				return checkpointCapture{}, err
			}
			continue
		}
		if len(result.files) >= maxManifestFiles || !guestarchive.CheckpointPath(header.Name) {
			return checkpointCapture{}, guestarchive.ErrInvalid
		}
		file := File{Path: header.Name, Mode: uint32(header.Mode), Size: header.Size}
		switch header.Typeflag {
		case tar.TypeReg:
			if err := gatherCheckpointFile(ctx, stream, &file, offset, buffer, result.objects); err != nil {
				return checkpointCapture{}, err
			}
		case tar.TypeSymlink:
			if header.Size != 0 || header.Linkname == "" {
				return checkpointCapture{}, guestarchive.ErrInvalid
			}
			file.LinkTarget = header.Linkname
		default:
			return checkpointCapture{}, guestarchive.ErrInvalid
		}
		result.files = append(result.files, file)
	}
}

func (capture checkpointCapture) referencedObjects() map[string]checkpointObject {
	result := make(map[string]checkpointObject, len(capture.objects))
	files := slices.Clone(capture.files)
	for _, state := range capture.git {
		files = append(files, state.Pack)
	}
	for _, file := range files {
		for _, ref := range file.objects() {
			if object, captured := capture.objects[ref.SHA256]; captured {
				result[ref.SHA256] = object
			}
		}
	}
	return result
}

func gatherCheckpointFile(ctx context.Context, source io.Reader, file *File, offset int64, buffer []byte, objects map[string]checkpointObject) error {
	hash := sha256.New()
	for left := file.Size; left > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		part := buffer[:min(int64(len(buffer)), left)]
		if _, err := io.ReadFull(source, part); err != nil {
			return guestarchive.ErrInvalid
		}
		_, _ = hash.Write(part)
		digest := sha256.Sum256(part)
		ref := ObjectRef{SHA256: hex.EncodeToString(digest[:]), Size: int64(len(part))}
		objects[ref.SHA256] = checkpointObject{ObjectRef: ref, offset: offset + file.Size - left}
		file.Chunks = append(file.Chunks, ref)
		left -= ref.Size
	}
	file.SHA256 = hex.EncodeToString(hash.Sum(nil))
	if len(file.Chunks) <= 1 {
		file.Chunks = nil
		if file.Size == 0 {
			objects[file.SHA256] = checkpointObject{ObjectRef: ObjectRef{SHA256: file.SHA256}, offset: offset}
		}
	}
	return nil
}

func (s *Service) storeCheckpointObjects(ctx context.Context, cmd Command, operationID, project string, source io.ReaderAt, objects map[string]checkpointObject) error {
	digests := slices.Sorted(maps.Keys(objects))
	for batch := range slices.Chunk(digests, maxUploadChunks) {
		refs := make([]ObjectRef, 0, len(batch))
		for _, digest := range batch {
			refs = append(refs, objects[digest].ObjectRef)
		}
		digest, err := contentDigest(refs)
		if err != nil {
			return err
		}
		cmd.Key = operationID + ":checkpoint:" + digest
		upload, err := s.BeginUpload(ctx, cmd, project, refs)
		if err != nil {
			return err
		}
		for _, ref := range upload.MissingChunks {
			if err := ctx.Err(); err != nil {
				return err
			}
			part := objects[ref.SHA256]
			if err := s.PutChunk(ctx, cmd, upload.ID, ref.Index, io.NewSectionReader(source, part.offset, part.Size)); err != nil {
				return err
			}
		}
	}
	return nil
}
