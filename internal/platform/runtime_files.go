package platform

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
	"runisle/internal/nativeguest"
	"runisle/internal/runtime"
)

type SandboxFileRead struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Encoding  string `json:"encoding"`
	SHA256    string `json:"sha256"`
	Truncated bool   `json:"truncated"`
}

type SandboxFileWrite struct {
	Path   string `json:"path"`
	Type   string `json:"type"`
	Size   int64  `json:"size_bytes"`
	Digest string `json:"content_sha256"`
}

type SandboxFileInput struct {
	Path           string
	Content        string
	Encoding       string
	ExpectedSHA256 *string
	Version        *int
}

func (s *Service) HasGuestFiles(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(config RuntimeBinding) bool {
		_, ok := config.Provider.(runtime.GuestFiles)
		return ok && runtime.GuestWorkspaceAvailable(config.Provider)
	})
}

func (s *Service) HasResidentLifecycle(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(config RuntimeBinding) bool {
		lifecycle, ok := config.Provider.(runtime.ResidentLifecycle)
		return ok && lifecycle.AllowsResidentPause()
	})
}

func validGuestFile(path string) bool {
	return guestarchive.ValidGuestFilePath(path)
}

func (s *Service) filesFor(actor Actor, b sandboxRecord) (runtime.GuestFiles, error) {
	provider, err := s.providerFor(actor, b)
	if err != nil {
		return nil, err
	}
	files, ok := provider.(runtime.GuestFiles)
	if !ok || !runtime.GuestWorkspaceAvailable(provider) {
		return nil, Unsupported("Guest file operations are unavailable for this runtime.")
	}
	if err := b.canExecute(); err != nil {
		return nil, err
	}
	return files, nil
}

func (s *Service) ReadSandboxFile(ctx context.Context, actor Actor, id, path string, offset, limit int) (SandboxFileRead, error) {
	if !validGuestFile(path) || offset < 0 || limit < 1 || limit > nativeguest.MaxFile {
		return SandboxFileRead{}, Invalid("Invalid Guest file path or range.")
	}
	var file runtime.GuestFile
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		current, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		_, file, err = s.guestFileRead(ctx, tx, current, id, path, offset, limit)
		return err
	})
	if err != nil {
		return SandboxFileRead{}, err
	}
	return SandboxFileRead{Path: file.Path, Content: base64.StdEncoding.EncodeToString(file.Content),
		Encoding: "base64", SHA256: file.SHA256, Truncated: file.Truncated}, nil
}

func (s *Service) WriteSandboxFile(ctx context.Context, cmd Command, id string, input SandboxFileInput) (SandboxFileWrite, error) {
	if !validGuestFile(input.Path) || (input.ExpectedSHA256 != nil && !digestPattern.MatchString(*input.ExpectedSHA256)) {
		return SandboxFileWrite{}, Invalid("Invalid Guest path or previous file digest.")
	}
	content := []byte(input.Content)
	switch input.Encoding {
	case "utf8":
	case "base64":
		var err error
		content, err = base64.StdEncoding.Strict().DecodeString(input.Content)
		if err != nil {
			return SandboxFileWrite{}, Invalid("Guest file content is not valid base64.")
		}
	default:
		return SandboxFileWrite{}, Invalid("Invalid Guest file encoding.")
	}
	if len(content) > nativeguest.MaxFile {
		return SandboxFileWrite{}, Invalid("Guest file content exceeds the size limit.")
	}
	return mutate(ctx, s, cmd, "sandbox.file.write", []any{id, input.Path, content, input.ExpectedSHA256, input.Version},
		func(tx pgx.Tx, actor Actor) error { return authorizeGuestWrite(ctx, tx, actor, id, cmd.test) },
		func(tx pgx.Tx, actor Actor) (SandboxFileWrite, error) {
			b, out, err := s.applyGuestWrite(ctx, tx, actor, cmd, id, "sandbox.file.write", actor.KeyID, input, content)
			if err != nil {
				return SandboxFileWrite{}, err
			}
			return out, record(ctx, tx, cmd, &b.ProjectID, nil, "sandbox.file.write", id, "written")
		})
}

func authorizeGuestWrite(ctx context.Context, tx pgx.Tx, actor Actor, id string, test *testRuntimeCommand) error {
	if err := authorizeSandboxWrite(ctx, tx, actor, id, test); err != nil {
		return err
	}
	b, err := readOwnSandbox(ctx, tx, actor, id, true)
	if err != nil {
		return err
	}
	return verifyPowerSession(ctx, tx, actor, b)
}

func (s *Service) guestFileRead(ctx context.Context, tx pgx.Tx, actor Actor, id, path string, offset, limit int) (sandboxRecord, runtime.GuestFile, error) {
	b, err := readOwnSandbox(ctx, tx, actor, id, true)
	if err != nil {
		return b, runtime.GuestFile{}, err
	}
	if b.ParentTestOperation != nil {
		return b, runtime.GuestFile{}, conflicts("TEST_RUN_MANAGED", "Read files from the owning TestRun's artifacts.")
	}
	if err := verifyPowerSession(ctx, tx, actor, b); err != nil {
		return b, runtime.GuestFile{}, err
	}
	if err := runtimeBusy(ctx, tx, actor, b); err != nil {
		return b, runtime.GuestFile{}, err
	}
	files, err := s.filesFor(actor, b)
	if err != nil {
		return b, runtime.GuestFile{}, err
	}
	read, cancel := context.WithDeadline(ctx, b.activityDeadline())
	defer cancel()
	file, err := files.ReadFile(read, b.ref(), path, offset, limit)
	if err != nil {
		return b, runtime.GuestFile{}, runtimeProblem(err)
	}
	start := min(int64(offset), file.Size)
	end := min(start+int64(limit), file.Size)
	if file.Path != path || file.Size < 0 || file.Size > guestarchive.MaxArtifactFileBytes || !guestarchive.ValidDigest(file.SHA256) || int64(len(file.Content)) != end-start ||
		file.Truncated != (end < file.Size) || start == 0 && end == file.Size && guestarchive.FileDigest(file.Content) != file.SHA256 {
		return b, runtime.GuestFile{}, conflicts("GUEST_FILE_UNVERIFIED", "The Guest file range or digest does not match the receipt.")
	}
	return b, file, nil
}

func guestWriteIdempotencyTag(tenantID, userID, keyID, sandboxID, incarnationID, action, key string) string {
	hash := sha256.Sum256([]byte(strings.Join([]string{tenantID, userID, keyID, sandboxID, incarnationID, action, key}, "\x00")))
	return hex.EncodeToString(hash[:])
}

func (s *Service) applyGuestWrite(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, id, action, keyID string, input SandboxFileInput, content []byte) (sandboxRecord, SandboxFileWrite, error) {
	b, err := readOwnSandbox(ctx, tx, actor, id, true)
	if err != nil {
		return sandboxRecord{}, SandboxFileWrite{}, err
	}
	if input.Version != nil && b.Version != *input.Version {
		return sandboxRecord{}, SandboxFileWrite{}, StaleVersion()
	}
	if err := runtimeBusy(ctx, tx, actor, b); err != nil {
		return sandboxRecord{}, SandboxFileWrite{}, err
	}
	if b.WorkspaceID != nil {
		if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, *b.WorkspaceID); err != nil {
			return sandboxRecord{}, SandboxFileWrite{}, err
		}
	}
	files, err := s.filesFor(actor, b)
	if err != nil {
		return sandboxRecord{}, SandboxFileWrite{}, err
	}
	if b.WorkspaceID != nil {
		if err := b.verifyWorkspaceFence(ctx, tx, actor, true); err != nil {
			return sandboxRecord{}, SandboxFileWrite{}, err
		}
	}
	write, cancel := context.WithDeadline(ctx, b.activityDeadline())
	defer cancel()
	tag := guestWriteIdempotencyTag(actor.TenantID, actor.UserID, keyID, id, b.Readiness.IncarnationID, action, cmd.Key)
	result, err := files.WriteFile(write, b.ref(), input.Path, tag, input.ExpectedSHA256, content)
	if err != nil {
		return sandboxRecord{}, SandboxFileWrite{}, runtimeProblem(err)
	}
	if result.Path != input.Path || result.Size != int64(len(content)) || result.SHA256 != guestarchive.FileDigest(content) {
		return sandboxRecord{}, SandboxFileWrite{}, conflicts("GUEST_FILE_UNVERIFIED", "The Guest did not acknowledge the exact file digest and size.")
	}
	if err := recordSandboxActivity(ctx, tx, actor.TenantID, id, true); err != nil {
		return sandboxRecord{}, SandboxFileWrite{}, err
	}
	return b, SandboxFileWrite{Path: result.Path, Type: "file", Size: result.Size, Digest: result.SHA256}, nil
}
