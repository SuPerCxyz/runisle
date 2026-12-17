package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const workspaceCommitOperation = "workspace.commit"

type WorkspaceGitCommitInput struct {
	Workspace    string   `json:"workspace_id"`
	Repository   string   `json:"repository_id"`
	Message      string   `json:"message"`
	Paths        []string `json:"paths,omitempty"`
	ExpectedHead string   `json:"expected_head"`
	Version      *int     `json:"expected_version,omitempty"`
}

type workspaceCommitRequest struct {
	WorkspaceGitCommitInput
	Checkpoint    string    `json:"checkpoint_id"`
	Version       int       `json:"pinned_version"`
	ArchiveDigest string    `json:"archive_digest"`
	Author        string    `json:"author"`
	Date          time.Time `json:"date"`
}

func (s *Service) WorkspaceCommitAction(ctx context.Context, cmd Command, name string, fields map[string]any) (any, error) {
	if name != "workspace_commit" {
		return nil, Unsupported("Unknown workspace commit operation.")
	}
	a := environmentArgs(fields)
	paths, err := environmentDecode[[]string](a, "paths")
	if err != nil {
		return nil, err
	}
	return s.CommitWorkspaceGit(ctx, cmd, WorkspaceGitCommitInput{Workspace: a.text("workspace_id"),
		Repository: a.text("repository_id"), Message: a.text("message"), Paths: paths,
		ExpectedHead: a.text("expected_head"), Version: a.int("expected_version")})
}

func (s *Service) CommitWorkspaceGit(ctx context.Context, cmd Command, input WorkspaceGitCommitInput) (Operation, error) {
	if !ValidID(input.Workspace) || !ValidID(input.Repository) || !ValidID(input.ExpectedHead) ||
		!validName(input.Message, 16384) || !utf8.ValidString(input.Message) || len(input.Paths) > maxManifestFiles {
		return Operation{}, Invalid("A workspace, repository, expected HEAD and commit message are required.")
	}
	input.Paths = slices.Clone(input.Paths)
	slices.Sort(input.Paths)
	for i, name := range input.Paths {
		if !allowedGitPath(name) || (i > 0 && input.Paths[i-1] == name) {
			return Operation{}, Invalid("Commit paths must be distinct permitted paths in the selected repository.")
		}
	}
	return mutate(ctx, s, cmd, workspaceCommitOperation, input, func(tx pgx.Tx, actor Actor) error {
		return workspaceWrite(ctx, tx, actor, input.Workspace)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		w, checkpoint, revision, err := commitSnapshot(ctx, tx, actor, input, "")
		if err != nil {
			return Operation{}, err
		}
		var author string
		var date time.Time
		err = tx.QueryRow(ctx, `SELECT name,clock_timestamp() FROM users WHERE id=$1`, actor.UserID).Scan(&author, &date)
		if err != nil {
			return Operation{}, err
		}
		request := workspaceCommitRequest{WorkspaceGitCommitInput: input, Checkpoint: checkpoint.ID, Version: w.Version,
			ArchiveDigest: revision.Digest, Author: gitCommitIdentity(author, actor.UserID), Date: date}
		return enqueueGitOperation(ctx, tx, cmd, actor, w.ProjectID, w.ID, workspaceCommitOperation, request)
	})
}

func enqueueGitOperation(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, project, resource, kind string, payload any) (Operation, error) {
	op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING `+operationFields,
		actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, project, resource, kind, cmd.RequestID, payload))
	if err != nil {
		return Operation{}, err
	}
	return op, record(ctx, tx, cmd, &project, &op.ID, "operation.accepted", op.ID, op.State)
}

func gitCommitIdentity(name, user string) string {
	name = strings.TrimSpace(strings.Map(func(value rune) rune {
		if unicode.IsControl(value) || value == '<' || value == '>' {
			return -1
		}
		return value
	}, name))
	if name == "" {
		name = user
	}
	return name + " <" + user + "@users.runisle.invalid>"
}

func commitSnapshot(ctx context.Context, tx pgx.Tx, actor Actor, input WorkspaceGitCommitInput, pinned string) (workspaceRecord, Checkpoint, GitRepositoryRevision, error) {
	w, err := readWorkspace(ctx, tx, actor, input.Workspace, true)
	if err != nil {
		return w, Checkpoint{}, GitRepositoryRevision{}, err
	}
	if input.Version != nil && w.Version != *input.Version {
		return w, Checkpoint{}, GitRepositoryRevision{}, StaleVersion()
	}
	var live, active bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE tenant_id=$1 AND id=$5 AND state='active'),
		EXISTS(SELECT 1 FROM runtime_sandboxes
		WHERE tenant_id=$1 AND workspace_id=$2 AND workspace_lease_id=$3 AND workspace_lease_epoch=$4
		AND state NOT IN ('STOPPED','KILLED','DELETED'))`, actor.TenantID, w.ID, w.WriterLease, w.WriterEpoch, w.ProjectID).Scan(&active, &live)
	if err != nil {
		return w, Checkpoint{}, GitRepositoryRevision{}, err
	}
	if !active {
		return w, Checkpoint{}, GitRepositoryRevision{}, conflicts("INVALID_STATE", "Git commits require an active project.")
	}
	if live || w.WriterID != nil {
		return w, Checkpoint{}, GitRepositoryRevision{}, conflicts("WORKSPACE_BUSY", "Save the workspace and release its active writer before committing.")
	}
	if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, w.ID); err != nil {
		return w, Checkpoint{}, GitRepositoryRevision{}, err
	}
	id := valueOrEmpty(w.LastCheckpointID)
	if id == "" {
		return w, Checkpoint{}, GitRepositoryRevision{}, conflicts("CHECKPOINT_REQUIRED", "Save the workspace before committing.")
	}
	if pinned != "" && pinned != id {
		return w, Checkpoint{}, GitRepositoryRevision{}, StaleVersion()
	}
	checkpoint, err := readCheckpoint(ctx, tx, actor, w, id)
	if err != nil {
		return w, checkpoint, GitRepositoryRevision{}, err
	}
	if checkpoint.BaseRevisionID != w.BaseRevisionID || checkpoint.Generation != w.CurrentGeneration || checkpoint.ManifestDigest != w.FileDigest || !sameWorkspaceGit(w.Git, checkpoint.Git) {
		return w, checkpoint, GitRepositoryRevision{}, conflicts("CHECKPOINT_REQUIRED", "Save the current workspace generation before committing.")
	}
	revision, err := readWorkspaceGitRevision(ctx, tx, actor, checkpoint, input.Repository)
	if err != nil {
		return w, checkpoint, revision, err
	}
	for _, name := range input.Paths {
		if revision.MountPath != "." && !strings.HasPrefix(name, revision.MountPath+"/") {
			return w, checkpoint, revision, Invalid("Every path must be relative to the workspace and inside the chosen repository.")
		}
	}
	// A source revision pins the original HEAD only while no Git overlay exists.
	captured := slices.ContainsFunc(checkpoint.Git, func(state workspaceGitState) bool { return state.RepositoryID == input.Repository })
	expect := input.ExpectedHead
	if expect != revision.Archive.HeadOID && expect != checkpoint.ID && (expect != revision.RevisionID || captured) {
		return w, checkpoint, revision, conflicts("GIT_HEAD_CHANGED", "The saved repository HEAD differs from the requested version.")
	}
	return w, checkpoint, revision, nil
}

func readWorkspaceGitRevision(ctx context.Context, query queryRow, actor Actor, c Checkpoint, repository string) (GitRepositoryRevision, error) {
	r, err := readRevision(ctx, query, actor.TenantID, c.ProjectID, c.BaseRevisionID)
	if err != nil {
		return GitRepositoryRevision{}, err
	}
	for _, item := range r.Items {
		if item.RepositoryID != repository || item.SourceType != "git" {
			continue
		}
		for _, captured := range c.Git {
			if captured.RepositoryID == repository {
				return captured.revision(item)
			}
		}
		return readGitRepositoryRevision(ctx, query, actor.TenantID, c.ProjectID, item)
	}
	return GitRepositoryRevision{}, NotFound()
}

func (s *Service) processWorkspaceGitCommit(ctx context.Context, job *claim) error {
	var cancelled atomic.Bool
	work, lease, stop := s.watchRuntimeLease(ctx, job, &cancelled)
	defer stop()
	// Stay inside the lifetime of a temporary archive reservation.
	bounded, cancel := context.WithTimeout(work, 110*time.Second)
	defer cancel()
	err := s.executeWorkspaceGitCommit(bounded, job)
	if err != nil && errors.Is(context.Cause(lease), errLeaseLost) {
		return errLeaseLost
	}
	if errors.Is(err, errInvalidGitArchive) {
		return Invalid("The selected Git state is invalid or exceeds the supported pack limits.")
	}
	if errors.Is(err, errSnapshotDigest) {
		return conflicts("NEEDS_SYNC", "The saved repository no longer matches its checkpoint.")
	}
	return err
}

func (s *Service) executeWorkspaceGitCommit(ctx context.Context, job *claim) error {
	var request workspaceCommitRequest
	if err := json.Unmarshal(job.Payload, &request); err != nil {
		return Invalid("The persisted commit request cannot be decoded.")
	}
	input := request.WorkspaceGitCommitInput
	input.Version = &request.Version
	var actor Actor
	var checkpoint Checkpoint
	var revision GitRepositoryRevision
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var err error
		actor, err = currentActor(ctx, tx, job.Command.Actor)
		if err != nil {
			return err
		}
		if err := workspaceWrite(ctx, tx, actor, input.Workspace); err != nil {
			return err
		}
		_, checkpoint, revision, err = commitSnapshot(ctx, tx, actor, input, request.Checkpoint)
		return err
	})
	if err != nil {
		return err
	}
	if revision.Digest != request.ArchiveDigest {
		return errSnapshotDigest
	}
	if revision.MountPath != "." {
		request.Paths = slices.Clone(request.Paths)
		for i, name := range request.Paths {
			request.Paths[i] = strings.TrimPrefix(name, revision.MountPath+"/")
		}
	}
	state, err := s.prepareWorkspaceCommit(ctx, job, actor, checkpoint, revision, request)
	if err != nil {
		return err
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, job.Command.Actor)
		if err != nil {
			return err
		}
		status, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if status == "cancel_requested" {
			return finishOperation(ctx, tx, job, "cancelled", nil, 0)
		}
		if err := workspaceWrite(ctx, tx, actor, input.Workspace); err != nil {
			return err
		}
		w, _, current, err := commitSnapshot(ctx, tx, actor, input, request.Checkpoint)
		if err != nil {
			return err
		}
		if current.Digest != revision.Digest {
			return errSnapshotDigest
		}
		return s.publishWorkspaceCommit(ctx, tx, job, actor, w, state)
	})
}

func (s *Service) prepareWorkspaceCommit(ctx context.Context, job *claim, actor Actor, c Checkpoint, revision GitRepositoryRevision, request workspaceCommitRequest) (workspaceGitState, error) {
	digest, err := contentDigest(c.Files)
	if err != nil || digest != c.ManifestDigest {
		return workspaceGitState{}, errSnapshotDigest
	}
	files := scopedGitExportFiles(c.Files, revision.MountPath)
	if err := ValidateSourceManifest(files); err != nil {
		return workspaceGitState{}, err
	}
	if err := verifyManifestReferences(ctx, s.pool, actor.TenantID, c.ProjectID, append(slices.Clone(files), revision.pack)); err != nil {
		return workspaceGitState{}, gitArchiveError(err)
	}
	store, err := s.objectStore()
	if err != nil {
		return workspaceGitState{}, err
	}
	reservation, err := s.reserveArchiveTransfer(ctx, actor, 0)
	if err != nil {
		return workspaceGitState{}, err
	}
	defer reservation.release()
	defer reservation.file.Close()
	pack, err := loadGitRepack(ctx, revision, store, actor, reservation)
	if err != nil {
		return workspaceGitState{}, gitArchiveError(err)
	}
	archive, err := pack.commit(ctx, store, actor.TenantID, revision.Archive, files, request)
	if err != nil {
		return workspaceGitState{}, err
	}
	start, size, err := pack.write(ctx, archive.HeadOID, archive.Index)
	if err != nil {
		return workspaceGitState{}, err
	}
	file := File{Path: "objects.pack", Mode: 0600, Size: size}
	objects := map[string]checkpointObject{}
	if err := gatherCheckpointFile(ctx, section(reservation, start, size), &file, start, make([]byte, min(size, MaxObjectSize)), objects); err != nil {
		return workspaceGitState{}, err
	}
	archive.PackDigest, archive.PackSize = file.SHA256, file.Size
	if err := archive.validate(); err != nil {
		return workspaceGitState{}, Invalid("The resulting Git state exceeds the supported archive limits.")
	}
	if err := verifyGitPack(ctx, section(reservation, start, size), archive); err != nil {
		return workspaceGitState{}, gitArchiveError(err)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE object_archive_reservations SET size_bytes=$3 WHERE tenant_id=$1 AND id=$2
		AND size_bytes>=$3 AND expires_at>clock_timestamp()`, actor.TenantID, reservation.name, pack.writer.size)
	if err != nil {
		return workspaceGitState{}, err
	}
	if tag.RowsAffected() != 1 {
		return workspaceGitState{}, conflicts("ARCHIVE_RESERVATION_EXPIRED", "The temporary Git pack reservation expired.")
	}
	cmd := job.Command
	cmd.Actor = actor
	if err := s.storeCheckpointObjects(ctx, cmd, job.ID, c.ProjectID, reservation.file, objects); err != nil {
		return workspaceGitState{}, err
	}
	digest, err = contentDigest(archive)
	return workspaceGitState{RepositoryID: revision.RepositoryID, SourceRevision: revision.RevisionID, Mount: revision.MountPath,
		Archive: archive, Pack: file, Digest: digest}, err
}

func (s *Service) publishWorkspaceCommit(ctx context.Context, tx pgx.Tx, job *claim, actor Actor, w workspaceRecord, value workspaceGitState) error {
	if err := verifyManifestReferences(ctx, tx, actor.TenantID, w.ProjectID, append(slices.Clone(w.Files), value.Pack)); err != nil {
		return gitArchiveError(err)
	}
	w.Git = slices.DeleteFunc(w.Git, func(state workspaceGitState) bool { return value.RepositoryID == state.RepositoryID })
	w.Git = append(w.Git, value)
	slices.SortFunc(w.Git, func(a, b workspaceGitState) int { return strings.Compare(a.RepositoryID, b.RepositoryID) })
	err := tx.QueryRow(ctx, `UPDATE workspaces SET git_state=$3,generation=generation+1,version=version+1,updated_at=now()
		WHERE tenant_id=$1 AND id=$2 RETURNING generation,version`, actor.TenantID, w.ID, w.Git).Scan(&w.CurrentGeneration, &w.Version)
	if err != nil {
		return err
	}
	checkpoint, err := saveCheckpoint(ctx, tx, actor, w, nil)
	if err != nil {
		return err
	}
	evidence, err := checkpointEvidence(ctx, tx, actor, checkpoint)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE operations SET resource_id=$3,result_checkpoint=$4 WHERE tenant_id=$1 AND id=$2`,
		actor.TenantID, job.ID, value.Archive.HeadOID, evidence); err != nil {
		return err
	}
	if err := record(ctx, tx, job.Command, &w.ProjectID, &job.ID, workspaceCommitOperation, value.Archive.HeadOID, "saved_local"); err != nil {
		return err
	}
	return finishOperation(ctx, tx, job, "succeeded", nil, 0)
}

func commitObject(tree, parent, ident, message string, date time.Time) []byte {
	content := "tree " + tree + "\n"
	if parent != "" {
		content += "parent " + parent + "\n"
	}
	author := fmt.Sprintf("%s %d +0000\n", ident, date.Unix())
	return []byte(content + "author " + author + "committer " + author + "\n" + strings.TrimRight(message, "\n") + "\n")
}
