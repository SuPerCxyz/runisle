package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"os"
	"path/filepath"
	"runisle/internal/runtime"
	"slices"
	"time"
)

func (s *Service) runVMFactory(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.vmStep(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("image factory deferred", "error_type", fmt.Sprintf("%T", err))
			}
		}
	}
}

// Serialise Host builds across worker processes without holding an open
// transaction while disks are checked or Firecracker is booting.
func (s *Service) vmStep(ctx context.Context) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(8120623356)").Scan(&locked); err != nil || !locked {
		return err
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if _, err := conn.Exec(clean, "SELECT pg_advisory_unlock(8120623356)"); err != nil {
			_ = conn.Conn().Close(clean)
		}
	}()
	var v vmRow
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		var err error
		v, err = scanVM(tx.QueryRow(ctx, "SELECT "+vmFields+` FROM vm_image_revisions WHERE cleanup_pending OR state IN ('queued','building','verifying','deleting') OR (state IN ('uploading','failed') AND expires_at<now()) ORDER BY updated_at LIMIT 1 FOR UPDATE SKIP LOCKED`))
		if err != nil {
			return err
		}
		if v.cleanup || v.State == "deleting" {
			return nil
		}
		if v.ExpiresAt != nil && !v.ExpiresAt.After(time.Now()) {
			v.State = "cancelled"
			v.cleanup = true
			v.ErrorCode = "UPLOAD_EXPIRED"
		} else if v.receipt != nil {
			v.State = "verifying"
		} else {
			v.State = "building"
		}
		return v.save(ctx, tx)
	})
	if sessionNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if v.State == "deleting" {
		return s.finishVMDeletion(ctx, v)
	}
	cfg, err := s.vmRuntime(v.tenant, v.Instance)
	if err != nil {
		return err
	}
	factory, _ := vmFactory(cfg)
	if v.cleanup {
		return s.cleanupVM(ctx, v, factory)
	}
	run, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	watch := v
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				if s.vmPermit(run, watch) != nil {
					cancel()
					return
				}
			}
		}
	}()
	receipt, buildErr := s.buildVM(run, &v, factory)
	cancel()
	<-done
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err = s.finishVM(ctx, v, *cfg, receipt, buildErr)
	if err == nil && buildErr == nil {
		return s.syncVMImages(ctx)
	}
	if err != nil && buildErr == nil && !sessionNotFound(err) {
		return s.finishVM(ctx, v, *cfg, runtime.ImageReceipt{}, err)
	}
	return err
}

func (v vmRow) permit(ctx context.Context, tx pgx.Tx) (string, error) {
	a, err := currentActor(ctx, tx, v.actor)
	if err != nil {
		return "", err
	}
	if !v.canManage(a) {
		return "", Forbidden()
	}
	live, err := readVM(ctx, tx, v.tenant, v.ID, "")
	if err != nil {
		return "", err
	}
	if live.State != v.State || live.actor.KeyID != v.actor.KeyID {
		return "", StaleVersion()
	}
	if err := v.checkKernelSource(ctx, tx, false); err != nil {
		return "", err
	}
	if v.Parent != "" {
		base, err := baseVM(ctx, tx, v.tenant, v.Parent)
		if err != nil {
			return "", err
		}
		if base.Instance != v.Instance || v.KernelSize != base.receipt.KernelSizeBytes || (v.KernelSHA != "" && v.KernelSHA != base.receipt.KernelSHA256) {
			return "", conflicts("INVALID_PROOF", "The base kernel binding has changed.")
		}
		return base.receipt.BuildRef, nil
	}
	return "", nil
}
func (s *Service) vmPermit(ctx context.Context, v vmRow) error {
	return s.transaction(ctx, func(tx pgx.Tx) error { _, err := v.permit(ctx, tx); return err })
}

func (s *Service) buildVM(ctx context.Context, v *vmRow, factory runtime.ImageFactory) (runtime.ImageReceipt, error) {
	req := runtime.ImageRequest{TenantID: v.tenant, JobID: v.ID, TemplateRevisionID: v.ID, RuntimeInstanceID: v.Instance}
	if v.Kind == "base" {
		req.AutoCleanup = v.AutoCleanup
	}
	var scriptHash string
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		base, err := v.permit(ctx, tx)
		if err != nil {
			return err
		}
		req.BaseBuildRef = base
		return tx.QueryRow(ctx, "SELECT script_sha256 FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2", v.tenant, v.ID).Scan(&scriptHash)
	})
	if err != nil {
		return runtime.ImageReceipt{}, err
	}
	if v.receipt != nil {
		return factory.RevalidateImage(ctx, v.tenant, v.ID)
	}
	dir := s.staging(v.tenant, v.ID)
	if v.Source != nil {
		if v.KernelSource == "reused" {
			req.KernelRevisionID, req.KernelBuildRef = v.KernelRevision, v.kernelBuild
			req.KernelSHA256, req.KernelSize = v.KernelSHA, v.KernelSize
		} else if v.Kernel != nil {
			path := filepath.Join(dir, "vmlinux")
			if err = digestVMPart(ctx, path, v.Kernel); err != nil {
				return runtime.ImageReceipt{}, err
			}
			if err = validateVMKernel(path, v.Kernel.Size); err != nil {
				return runtime.ImageReceipt{}, err
			}
			req.KernelSHA256, req.KernelSize = v.Kernel.Digest, v.Kernel.Size
		}
		if err = digestVMPart(ctx, filepath.Join(dir, "root.ext4"), v.Source); err != nil {
			return runtime.ImageReceipt{}, err
		}
		req.SourceSHA256 = v.Source.Digest
		req.SourceSize = v.Source.Size
		v.inputsChecked = true
	} else {
		script, err := os.ReadFile(filepath.Join(dir, "init"))
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(script)) != scriptHash {
			return runtime.ImageReceipt{}, conflicts("DIGEST_MISMATCH", "Initialization content changed.")
		}
		req.Script = string(script)
		for i := range v.Packages {
			part := &v.Packages[i]
			if err = digestVMPart(ctx, filepath.Join(dir, "packages", part.Name), part); err != nil {
				return runtime.ImageReceipt{}, err
			}
			req.Packages = append(req.Packages, runtime.ImagePackage{Name: part.Name, SHA256: part.Digest, Size: part.Size})
		}
	}
	if err = s.vmPermit(ctx, *v); err != nil {
		return runtime.ImageReceipt{}, err
	}
	return factory.Build(ctx, req)
}

func (s *Service) finishVM(ctx context.Context, start vmRow, cfg RuntimeBinding, receipt runtime.ImageReceipt, failure error) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if err := vmLock(ctx, tx, start.tenant); err != nil {
			return err
		}
		v, err := readVM(ctx, tx, start.tenant, start.ID, " FOR UPDATE")
		if err != nil || v.State != start.State || v.actor.KeyID != start.actor.KeyID {
			return err
		}
		if _, err = v.permit(ctx, tx); err != nil {
			failure = err
		}
		// Publish source digests only after the Worker has checked both
		// inputs. These are not evidence of a boot or a sealed artifact.
		if failure == nil || start.inputsChecked {
			v.Source, v.Kernel = start.Source, start.Kernel
			v.inputsChecked = start.inputsChecked
		}
		if failure == nil {
			v.Packages = start.Packages
			if err = v.recordProof(ctx, tx, cfg, receipt); err != nil {
				return err
			}
		} else {
			v.State = "failed"
			v.ErrorCode = "IMAGE_BUILD_FAILED"
			v.cleanup = v.receipt == nil
			if v.receipt != nil {
				v.State = "disabled"
				v.ErrorCode = "REVALIDATION_FAILED"
				v.ValidUntil = nil
			}
			var hostFailure *runtime.Error
			if errors.As(failure, &hostFailure) && slices.Contains([]string{
				"IMAGE_KERNEL_INVALID", "IMAGE_SCRIPT_FAILED", "IMAGE_SEAL_FAILED", "IMAGE_CAPACITY",
				"IMAGE_RUNTIME_DIR_NOT_EMPTY", "IMAGE_IDENTITY_REJECTED", "IMAGE_CLEANUP_FAILED", "IMAGE_INTEGRITY",
				"IMAGE_PLATFORM_MISMATCH", "IMAGE_SMOKE_FAILED", "IMAGE_PROBE_CHANGED",
				"IMAGE_FACTORY_UNAVAILABLE", "IMAGE_NOT_FOUND",
			}, hostFailure.Code) {
				v.ErrorCode = hostFailure.Code
			}
			var cause *Error
			if errors.As(failure, &cause) && slices.Contains([]string{"IMAGE_KERNEL_INVALID", "DIGEST_MISMATCH", "INVALID_PROOF", "FORBIDDEN", "AUTH_REQUIRED", "IMAGE_UNVERIFIED"}, cause.Code) {
				v.ErrorCode = cause.Code
			}
		}
		if err = v.save(ctx, tx); err != nil {
			return err
		}
		return audit(ctx, tx, Command{Actor: v.actor, RequestID: NewID("req")}, "vm.image.verify", v.ID, v.State)
	})
}

func (s *Service) cleanupVM(ctx context.Context, v vmRow, factory runtime.ImageFactory) error {
	var cleanupErr error
	if v.receipt == nil {
		cleanupErr = factory.ReleaseImage(ctx, v.tenant, v.ID, "")
	}
	if cleanupErr == nil && v.State != "failed" {
		cleanupErr = os.RemoveAll(s.staging(v.tenant, v.ID))
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		cur, err := readVM(ctx, tx, v.tenant, v.ID, " FOR UPDATE")
		if err != nil || !cur.cleanup {
			return err
		}
		if cleanupErr == nil {
			cur.cleanup = false
			if cur.ErrorCode == "CLEANUP_PENDING" {
				cur.ErrorCode = ""
			}
			if cur.State == "cancelled" {
				cur.reservation = 0
				cur.ExpiresAt = nil
			}
		} else if cur.ErrorCode == "" {
			cur.ErrorCode = "CLEANUP_PENDING"
		}
		return cur.save(ctx, tx)
	})
}
