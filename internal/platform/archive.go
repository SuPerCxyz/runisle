package platform

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type PreparedWorkspaceArchive struct {
	Size           int64
	SHA256         string
	ManifestDigest string
	Manifest       []File
	containsGit    bool
	file           archiveScratch
	release        func()
	closeOnce      sync.Once
	closeErr       error
}

func (a *PreparedWorkspaceArchive) Read(p []byte) (int, error) { return a.file.Read(p) }
func (a *PreparedWorkspaceArchive) Close() error {
	a.closeOnce.Do(func() {
		a.closeErr = a.file.Close()
		a.release()
	})
	return a.closeErr
}

type archiveWriter struct {
	destination io.Writer
	limit       int64
	size        int64
	exceeded    bool
}

func (w *archiveWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.limit-w.size {
		w.exceeded = true
		return 0, &Error{Code: "QUOTA_EXCEEDED", Message: "The prepared archive exceeds the storage transfer limit.", Status: http.StatusRequestEntityTooLarge}
	}
	n, err := w.destination.Write(p)
	w.size += int64(n)
	return n, err
}

func (s *Service) WorkspaceArchive(ctx context.Context, actor Actor, id, checkpointID string) (*PreparedWorkspaceArchive, error) {
	return s.prepareWorkspaceArchive(ctx, actor, id, checkpointID, workspaceArchiveOptions{redact: true})
}

type workspaceArchiveOptions struct {
	restoreGit bool
	redact     bool
}

func (s *Service) prepareWorkspaceArchive(ctx context.Context, actor Actor, id, checkpointID string, options workspaceArchiveOptions) (*PreparedWorkspaceArchive, error) {
	if !ValidID(id) || !ValidID(checkpointID) {
		return nil, Invalid("A workspace and an immutable checkpoint are required.")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	var handedOff bool
	defer func() {
		if !handedOff {
			cancel()
		}
	}()
	store, err := s.objectStore()
	if err != nil {
		return nil, err
	}
	w, err := readWorkspace(ctx, s.pool, actor, id, false)
	if err != nil {
		return nil, err
	}
	checkpoint, err := readCheckpoint(ctx, s.pool, actor, w, checkpointID)
	if err != nil {
		return nil, err
	}
	digest, err := contentDigest(checkpoint.Files)
	if err != nil {
		return nil, err
	}
	if digest != checkpoint.ManifestDigest {
		return nil, errSnapshotDigest
	}
	files := checkpoint.Files
	if options.redact {
		files, err = workspaceExportAllowedFiles(files)
		if err != nil {
			return nil, err
		}
		digest, err = contentDigest(files)
		if err != nil {
			return nil, err
		}
	}
	if err := verifyManifestReferences(ctx, s.pool, actor.TenantID, w.ProjectID, files); err != nil {
		return nil, err
	}
	var git workspaceGitFiles
	if len(checkpoint.Git) != 0 && !options.restoreGit && !options.redact {
		return nil, Unsupported("The selected runtime cannot restore the saved Git checkout.")
	}
	if options.restoreGit {
		git, err = s.prepareWorkspaceGit(ctx, actor, checkpoint, store)
		if err != nil {
			return nil, err
		}
		if len(git.files) != 0 {
			files = append(slices.Clone(files), git.files...)
			slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
		}
	}
	stage, release, reserved, err := s.reserveArchiveFile(ctx, actor, files)
	if err != nil {
		return nil, err
	}
	result, err := prepareFileArchive(ctx, stage, files, digest, reserved, func(file File, target io.Writer) error {
		if generated, ok := git.generated[file.Path]; ok {
			_, err := target.Write(generated)
			return err
		}
		return store.readFile(ctx, actor.TenantID, file, target)
	})
	if err != nil {
		stage.Close()
		release()
		return nil, err
	}
	result.containsGit = len(git.files) != 0
	result.release = func() {
		cancel()
		release()
	}
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		_, err = readWorkspace(ctx, tx, actor, id, false)
		return err
	}); err != nil {
		result.Close()
		return nil, err
	}
	handedOff = true
	context.AfterFunc(ctx, func() { result.Close() })
	return result, nil
}

func (s *Service) reserveArchiveFile(ctx context.Context, actor Actor, files []File) (archiveScratch, func(), int64, error) {
	reserved := int64(1024)
	for _, file := range files {
		// PAX may be required for short non-ASCII paths as well as long names and links.
		padding := int64(1536)
		if len(file.Path) > 100 || len(file.LinkTarget) > 100 ||
			utf8.RuneCountInString(file.Path) != len(file.Path) || utf8.RuneCountInString(file.LinkTarget) != len(file.LinkTarget) {
			padding += int64(len(file.Path)+len(file.LinkTarget)) + 2048
		}
		if file.Size > maxFileSize-reserved-padding {
			return nil, nil, 0, &Error{Code: "QUOTA_EXCEEDED", Message: "The prepared archive exceeds the storage transfer limit.", Status: http.StatusRequestEntityTooLarge}
		}
		reserved += file.Size + padding
	}
	reservation, err := s.reserveArchiveTransfer(ctx, actor, reserved)
	return reservation.file, reservation.release, reserved, err
}

type archiveReservation struct {
	file    archiveScratch
	name    string
	limit   int64
	release func()
}

// A zero size is used when the incoming archive's final size will be known only after transfer.
func (s *Service) reserveArchiveTransfer(ctx context.Context, actor Actor, size int64) (archiveReservation, error) {
	var stage archiveScratch
	name := NewID("archive")
	reserved := size
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		quota, err := lockStorageBudget(ctx, tx, actor.TenantID)
		if err != nil {
			return err
		}
		if size == 0 {
			committed, inFlightBytes, inFlight, err := storageBytes(ctx, tx, actor.TenantID)
			if err != nil {
				return err
			}
			reserved = min(maxFileSize, quota-committed-inFlightBytes)
			if inFlight >= maxTenantStaging || reserved < 1024 {
				return &Error{Code: "QUOTA_EXCEEDED", Message: "The tenant cannot reserve space for a Guest archive.", Status: http.StatusTooManyRequests}
			}
		} else if err := reserveStorageBytes(ctx, tx, actor.TenantID, quota, reserved, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO object_archive_reservations(tenant_id,id,size_bytes) VALUES($1,$2,$3)`, actor.TenantID, name, reserved); err != nil {
			return err
		}
		if s.objects == nil || s.objects.scratch == nil {
			return Unsupported("Archive staging is not configured.")
		}
		stage, err = s.objects.scratch(ctx, actor.TenantID, name)
		return err
	})
	if err != nil {
		if stage != nil {
			stage.Close()
		}
		return archiveReservation{}, err
	}
	release := func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if _, err := s.pool.Exec(cleanup, `DELETE FROM object_archive_reservations WHERE tenant_id=$1 AND id=$2`, actor.TenantID, name); err != nil {
			s.log.Error("archive reservation cleanup delayed", "error_type", fmt.Sprintf("%T", err))
		}
	}
	return archiveReservation{file: stage, name: name, limit: reserved, release: release}, nil
}

func prepareFileArchive(ctx context.Context, stage archiveScratch, files []File, manifestDigest string, limit int64,
	readFile func(File, io.Writer) error) (*PreparedWorkspaceArchive, error) {
	archiveHash := sha256.New()
	counted := &archiveWriter{destination: io.MultiWriter(stage, archiveHash), limit: limit}
	stream := tar.NewWriter(counted)
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		header := tar.Header{Name: file.Path, Mode: int64(file.Mode), Size: file.Size, Typeflag: tar.TypeReg}
		if file.LinkTarget != "" {
			header.Typeflag, header.Linkname = tar.TypeSymlink, file.LinkTarget
		}
		if err := stream.WriteHeader(&header); err != nil {
			return nil, err
		}
		if file.LinkTarget == "" {
			if err := readFile(file, stream); err != nil {
				return nil, err
			}
		}
	}
	if err := stream.Close(); err != nil {
		return nil, err
	}
	size, err := stage.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if size != counted.size {
		return nil, errors.New("staged archive length mismatch")
	}
	if _, err := stage.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return &PreparedWorkspaceArchive{Size: counted.size, SHA256: hex.EncodeToString(archiveHash.Sum(nil)),
		ManifestDigest: manifestDigest, Manifest: files, file: stage}, nil
}
