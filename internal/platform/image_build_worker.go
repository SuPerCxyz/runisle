package platform

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

const (
	imageBuildTimeout        = 15 * time.Minute
	imageVerificationTimeout = 80 * time.Second
)

// Only structured measurements and fixed event identifiers are retained.
// Builder stderr and Guest command output must not become user-visible logs.
type imageVerification struct {
	Suite          string                    `json:"suite"`
	Build          string                    `json:"build_ref"`
	Marker         string                    `json:"marker_sha256"`
	RuntimeVersion string                    `json:"runtime_version"`
	Kernel         string                    `json:"guest_kernel,omitempty"`
	Agent          string                    `json:"guest_agent_version"`
	Platform       EnvironmentPlatform       `json:"platform"`
	CPU            int                       `json:"vcpu"`
	Memory         int                       `json:"memory_mb"`
	Tools          []measuredEnvironmentTool `json:"tools"`
	Observed       time.Time                 `json:"observed_at"`
	Expires        time.Time                 `json:"expires_at"`
}

type imageBuildJob struct {
	ImageBuild
	Name               string
	Slot               *ImageBuilder
	Previous           *imageReceipt
	Binding            RuntimeBinding
	Probe              imageProbe
	Proof              imageVerification
	GuestID            *string
	Accepted, Observed bool
}

func (s *Service) runImageBuilder(ctx context.Context) {
	worker := NewID("imageworker")
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		job, err := s.claimOperationKind(ctx, worker, operationLease, imageBuildOperation)
		if err == nil && job != nil {
			err = s.processImageBuild(ctx, job)
			if err == nil || errors.Is(err, errLeaseLost) {
				continue
			}
		}
		if err != nil && ctx.Err() == nil {
			s.log.Warn("image build interrupted", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) prepareImageBuild(ctx context.Context, job *claim) (imageBuildJob, *Error, error) {
	var build imageBuildJob
	var problem *Error
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		tenant := job.Command.Actor.TenantID
		row, err := scanImageBuild(tx.QueryRow(ctx, buildColumns+" AND b.operation_id=$2 FOR UPDATE OF b", tenant, job.ID))
		if err != nil {
			return err
		}
		build.Name, build.ImageBuild = row.Name, row.ImageBuild
		if err := tx.QueryRow(ctx, `SELECT candidate,verification_guest_id,guest_termination_accepted,guest_termination_observed
      FROM image_builds WHERE tenant_id=$1 AND operation_id=$2`, tenant, job.ID).Scan(&build.Previous, &build.GuestID, &build.Accepted, &build.Observed); err != nil {
			return err
		}
		build.Slot = s.imageBuilder(tenant, row.RecipeID)
		if build.Slot == nil || build.Slot.digest != row.Digest {
			build.Slot = nil
			problem = buildCleanupUnknown()
			return nil
		}
		if state == "cancel_requested" {
			problem = conflicts("BUILD_CANCELLED", "The image build was cancelled.")
			return nil
		}
		actor, err := currentActor(ctx, tx, job.Command.Actor)
		if err != nil || actor.Role != "admin" {
			problem = Forbidden()
			return nil
		}
		if err := s.validateBuildBase(ctx, tx, build.Slot); err != nil {
			problem = conflicts("IMAGE_DISABLED", "The approved base is no longer available.")
			return nil
		}
		if build.Previous != nil {
			// Creation might already have been dispatched before the worker crashed.
			// Only reconcile the same creation key. Never send a second create.
			problem = conflicts("BUILD_INTERRUPTED", "The previous verification worker stopped before committing its evidence.")
			return nil
		}
		if job.Attempts > job.MaxAttempts {
			problem = conflicts("LEASE_EXPIRED", "The previous builder lease expired.")
			return nil
		}
		if row.State == "queued" {
			return changeImageBuildStage(ctx, tx, job, "building")
		}
		return nil
	})
	return build, problem, err
}

func changeImageBuildStage(ctx context.Context, tx pgx.Tx, job *claim, state string) error {
	_, err := tx.Exec(ctx, `UPDATE image_builds SET state=$3,logs=logs||jsonb_build_array(jsonb_build_object('stage',$3::text,'at',clock_timestamp()))
    WHERE tenant_id=$1 AND operation_id=$2`, job.Command.Actor.TenantID, job.ID, state)
	return err
}

func (s *Service) processImageBuild(ctx context.Context, job *claim) error {
	var cancelled atomic.Bool
	run, lease, stop := s.watchRuntimeLease(ctx, job, &cancelled)
	defer stop()
	build, problem, err := s.prepareImageBuild(lease, job)
	if err != nil {
		return err
	}
	work, cancel := context.WithDeadline(run, build.Created.Add(imageBuildTimeout))
	defer cancel()
	if problem == nil {
		problem = s.runBuildSteps(work, lease, job, &build)
	}
	if lease.Err() != nil {
		return context.Cause(lease)
	}
	if cancelled.Load() {
		problem = conflicts("BUILD_CANCELLED", "The build was cancelled.")
	}
	if problem != nil && build.Slot != nil {
		if build.Previous != nil && !build.Observed {
			cleanup, end := context.WithTimeout(lease, 12*time.Second)
			if build.Binding.Provider == nil {
				build.Binding, _ = s.candidateBinding(cleanup, build.Slot, *build.Previous, "")
			}
			if build.Binding.Provider == nil || !s.cleanupBuildGuest(cleanup, job, &build) {
				problem = buildCleanupUnknown()
			}
			end()
		}
		if !build.Observed && build.Previous == nil {
			stop, err := build.Slot.request(lease, "cancel", build.ID)
			if err != nil || !slices.Contains([]string{"complete", "cancelled", "failed", "interrupted", "timed_out"}, stop.State) {
				problem = buildCleanupUnknown()
			}
		}
	}
	err = s.finishImageBuild(lease, job, &build, problem)
	if err == nil && problem == nil {
		_ = s.refreshImageBuilds(lease)
	}
	return err
}

func (s *Service) runBuildSteps(ctx, lease context.Context, job *claim, b *imageBuildJob) *Error {
	slot := b.Slot
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	var receipt imageReceipt
	for {
		if ctx.Err() != nil {
			return conflicts("BUILD_TIMEOUT", "The build deadline elapsed.")
		}
		live, err := s.RevalidateActor(ctx, job.Command.Actor)
		if err != nil || live.Role != "admin" {
			return Forbidden()
		}
		receipt, err = slot.request(ctx, "build", b.ID)
		if err != nil {
			return conflicts("BUILDER_UNAVAILABLE", "The isolated builder did not return a valid receipt.")
		}
		if receipt.State == "complete" {
			break
		}
		switch receipt.State {
		case "unknown":
			return buildCleanupUnknown()
		case "interrupted":
			return conflicts("BUILD_INTERRUPTED", "The isolated builder stopped before recording its result.")
		case "timed_out":
			return conflicts("BUILD_TIMEOUT", "The builder exceeded its deadline.")
		case "busy":
			return conflicts("BUILD_IN_PROGRESS", "The isolated deployment slot is occupied.")
		case "building":
		default:
			return conflicts("BUILD_FAILED", "The fixed recipe did not complete. Verify the pinned assets and isolated builder.")
		}
		select {
		case <-ctx.Done():
			return conflicts("BUILD_TIMEOUT", "The build deadline elapsed.")
		case <-timer.C:
		}
	}
	config, err := s.candidateBinding(ctx, slot, receipt, NewID("template"))
	if err != nil || config.Provider.VerifyScope(ctx) != nil {
		return conflicts("ARTIFACT_DIFFERENT", "The candidate could not be bound to its pinned runtime.")
	}
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if state != "running" {
			return context.Canceled
		}
		live, err := currentActor(ctx, tx, job.Command.Actor)
		if err != nil || live.Role != "admin" {
			return Forbidden()
		}
		if err := s.validateBuildBase(ctx, tx, slot); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE image_builds SET candidate=$3 WHERE tenant_id=$1 AND operation_id=$2`, live.TenantID, job.ID, receipt); err != nil {
			return err
		}
		return changeImageBuildStage(ctx, tx, job, "validating")
	}); err != nil {
		return conflicts("BUILD_NOT_AUTHORIZED", "The deployment is no longer approved for verification.")
	}
	b.Binding, b.Previous = config, &receipt
	probe, stop := context.WithTimeout(ctx, imageVerificationTimeout)
	defer stop()
	problem := s.verifyImageGuest(probe, lease, job, b)
	if problem == nil {
		cleanup, end := context.WithTimeout(lease, 12*time.Second)
		defer end()
		if !s.cleanupBuildGuest(cleanup, job, b) {
			return conflicts("BUILD_CLEANUP_UNKNOWN", "Termination of the verification Guest was not confirmed.")
		}
	}
	return problem
}

func imageGuestKey(id string) string { return strings.Replace(id, "_", "-", 1) }

func (s *Service) verifyImageGuest(ctx, lease context.Context, job *claim, b *imageBuildJob) *Error {
	config := b.Binding
	p := config.Provider
	instance, err := p.Create(ctx, runtime.CreateRequest{BuildRef: config.BuildRef, CreationKey: imageGuestKey(b.ID), Timeout: 120 * time.Second, HardDeadline: time.Now().Add(120 * time.Second)})
	if err != nil || instance.ID == "" {
		if runtime.WasNotDispatched(err) {
			b.Previous = nil
		}
		return conflicts("BUILD_NOT_LAUNCHABLE", "The pinned build did not launch on its target runtime.")
	}
	b.GuestID = &instance.ID
	if err := s.saveImageGuest(lease, job, b); err != nil {
		return conflicts("BUILD_INTERRUPTED", "Guest ownership could not be recorded.")
	}
	ref := runtime.Ref{ID: instance.ID, CreationKey: imageGuestKey(b.ID)}
	ready, err := p.Probe(ctx, ref, config.BuildMarkerSHA256)
	if err != nil || !ready.GuestAgentReady || !ready.BuildVerified {
		return conflicts("BUILD_PROBE_FAILED", "Guest readiness or the locked build marker could not be verified.")
	}
	observed, err := p.Get(ctx, ref)
	if err != nil || observed.ID != ref.ID || observed.State != "running" || !(environmentCompute{CPUCount: observed.CPUCount, MemoryMB: observed.MemoryMB}).known() {
		return conflicts("BUILD_PROBE_FAILED", "Runtime ownership and observed capacity were not confirmed.")
	}
	version, agent, kernel := runtime.E2BVersion, observed.EnvdVersion, ""
	if p.Kind() == runtime.NativeKind {
		if ready.GuestAgentSHA256 != b.Slot.Recipe.Guest || !ValidID(strings.TrimSuffix(ready.GuestKernel, "+")) {
			return conflicts("BUILD_PROBE_FAILED", "The Guest Agent or kernel does not match the image.")
		}
		version, agent, kernel = runtime.NativeFirecrackerVersion, ready.GuestAgentVersion, ready.GuestKernel
	}
	if !ValidID(strings.TrimPrefix(agent, "runisle-guest/")) {
		return conflicts("BUILD_PROBE_FAILED", "The guest agent version is missing.")
	}
	probe := probeRuntimeImage(ctx, p, ref, config.BuildMarkerSHA256)
	if ctx.Err() != nil || probe.Outcome != "verified" || probe.Platform == nil || probe.Platform.Architecture != "amd64" ||
		p.Kind() == runtime.NativeKind && !slices.ContainsFunc(probe.Tools, func(tool measuredEnvironmentTool) bool { return tool.Name == "busybox" }) {
		return conflicts("BUILD_PROBE_FAILED", "The required platform or tool measurements are incomplete.")
	}
	if p.Kind() == runtime.E2BKind {
		probe.Details["build_default_vcpu"] = strconv.Itoa(observed.CPUCount)
		probe.Details["build_default_memory_mb"] = strconv.Itoa(observed.MemoryMB)
	}
	b.Probe = probe
	b.Proof = imageVerification{Suite: "runisle/image-smoke/1", Build: config.BuildRef, Marker: config.BuildMarkerSHA256, RuntimeVersion: version, Kernel: kernel, Agent: agent,
		Platform: *probe.Platform, CPU: observed.CPUCount, Memory: observed.MemoryMB, Tools: probe.Tools, Observed: probe.ObservedAt, Expires: probe.ObservedAt.Add(environmentProbeTTL)}
	return nil
}

func (s *Service) saveImageGuest(ctx context.Context, job *claim, b *imageBuildJob) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, job); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE image_builds SET verification_guest_id=$3,guest_termination_accepted=$4,guest_termination_observed=$5
     WHERE tenant_id=$1 AND operation_id=$2`, job.Command.Actor.TenantID, job.ID, b.GuestID, b.Accepted, b.Observed)
		return err
	})
}

func (s *Service) cleanupBuildGuest(ctx context.Context, job *claim, b *imageBuildJob) bool {
	p := b.Binding.Provider
	ref := runtime.Ref{CreationKey: imageGuestKey(b.ID)}
	if b.GuestID == nil {
		actual, err := p.FindCreation(ctx, ref.CreationKey)
		if err != nil || actual.ID == "" {
			return false
		}
		b.GuestID = &actual.ID
	}
	ref.ID = *b.GuestID
	if !b.Accepted {
		if err := p.Kill(ctx, ref); err != nil {
			return false
		}
		b.Accepted = true
		if err := s.saveImageGuest(ctx, job, b); err != nil {
			return false
		}
	}
	poll := time.NewTicker(250 * time.Millisecond)
	defer poll.Stop()
	for {
		if p.Kind() == runtime.NativeKind {
			last, err := p.Get(ctx, ref)
			b.Observed = err == nil && last.ID == ref.ID && last.State == "stopped"
		} else if proof, ok := p.(expiredE2BObserver); ok {
			b.Observed, _ = proof.ConfirmSandboxAbsent(ctx, ref)
		}
		if b.Observed {
			return s.saveImageGuest(ctx, job, b) == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-poll.C:
		}
	}
}

func (s *Service) finishImageBuild(ctx context.Context, job *claim, b *imageBuildJob, problem *Error) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if problem == nil {
			actor, err := currentActor(ctx, tx, job.Command.Actor)
			switch {
			case err != nil || actor.Role != "admin":
				problem = Forbidden()
			case !b.Observed || !b.Accepted || b.Probe.Outcome != "verified":
				problem = conflicts("BUILD_PROBE_FAILED", "Missing complete verification evidence.")
			case time.Since(b.Created) >= imageBuildTimeout:
				problem = conflicts("BUILD_TIMEOUT", "The build deadline elapsed.")
			case s.validateBuildBase(ctx, tx, b.Slot) != nil:
				problem = conflicts("IMAGE_DISABLED", "The locked base changed before verification completed.")
			}
		}
		if state == "cancel_requested" && (problem == nil || problem.Code != "BUILD_CLEANUP_UNKNOWN") {
			return settleImageBuild(ctx, tx, job, "cancelled", nil)
		}
		if problem != nil {
			return settleImageBuild(ctx, tx, job, "failed", problem)
		}
		if err := s.saveImageCandidate(ctx, tx, job, b); err != nil {
			return err
		}
		return settleImageBuild(ctx, tx, job, "succeeded", nil)
	})
}

func settleImageBuild(ctx context.Context, tx pgx.Tx, job *claim, state string, problem *Error) error {
	if problem != nil && problem.Code == "BUILD_CLEANUP_UNKNOWN" {
		if _, err := tx.Exec(ctx, `UPDATE image_builds SET reconciliation_required=true WHERE tenant_id=$1 AND operation_id=$2`, job.Command.Actor.TenantID, job.ID); err != nil {
			return err
		}
	}
	if err := changeImageBuildStage(ctx, tx, job, state); err != nil {
		return err
	}
	return finishOperation(ctx, tx, job, state, problem, 0)
}

func (s *Service) saveImageCandidate(ctx context.Context, tx pgx.Tx, job *claim, b *imageBuildJob) error {
	c, probe := b.Binding, b.Probe
	available, err := ensureRuntimeImage(ctx, tx, c)
	if err != nil {
		return err
	}
	if !available {
		return Unsupported("The build does not have an immutable runtime artifact.")
	}
	if c.Provider.Kind() == runtime.NativeKind {
		host, err := saveNativeHostObservation(ctx, tx, c)
		if err != nil {
			return err
		}
		if host.Health != "online" {
			return Unsupported("The dedicated Native Host is no longer ready.")
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE environment_images SET status='quarantined',status_reason='Awaiting controlled release',name=$3,platform=$4
    WHERE tenant_id=$1 AND template_revision_id=$2`, c.TenantID, c.TemplateRevisionID, b.Name, probe.Platform); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE image_builds SET state='succeeded',result_template_revision_id=$3,verification_id=$4,verification=$5
    WHERE tenant_id=$1 AND operation_id=$2`, c.TenantID, job.ID, c.TemplateRevisionID, probe.ID, b.Proof); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO environment_image_probes(tenant_id,template_revision_id,id,runtime_instance_id,provider_identity,
      build_ref,marker_sha256,image_build_id,operation_id,platform,tools,details,outcome,observed_at,expires_at)
      VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		c.TenantID, c.TemplateRevisionID, probe.ID, c.InstanceID, c.Provider.Fingerprint(), c.BuildRef, c.BuildMarkerSHA256, b.ID, job.ID,
		probe.Platform, probe.Tools, probe.Details, probe.Outcome, probe.ObservedAt, b.Proof.Expires)
	return err
}

func buildCleanupUnknown() *Error {
	return conflicts("BUILD_CLEANUP_UNKNOWN", "The isolated compiler, provider receipt or guest cleanup is unconfirmed. Verify the dedicated slot before retrying.")
}

func failExhaustedImageBuild(ctx context.Context, tx pgx.Tx, job *claim) (bool, error) {
	var unresolved bool
	err := tx.QueryRow(ctx, `UPDATE image_builds SET reconciliation_required=state<>'queued' AND NOT guest_termination_observed
		WHERE tenant_id=$1 AND operation_id=$2 RETURNING reconciliation_required`, job.Command.Actor.TenantID, job.ID).Scan(&unresolved)
	if err != nil {
		return false, err
	}
	return unresolved, changeImageBuildStage(ctx, tx, job, "failed")
}
