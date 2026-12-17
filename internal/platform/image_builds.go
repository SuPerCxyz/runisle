package platform

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

const imageBuildOperation = "image.build"

type ImageBuild struct {
	ID        string     `json:"image_build_id"`
	Operation string     `json:"operation_id"`
	State     string     `json:"state"`
	Runtime   string     `json:"runtime_instance_id"`
	RecipeID  string     `json:"recipe_artifact_id"`
	Digest    string     `json:"recipe_sha256"`
	Revision  *string    `json:"result_template_revision_id"`
	Logs      []string   `json:"log_artifact_ids"`
	Evidence  []string   `json:"verification_artifact_ids"`
	Error     *string    `json:"error_code"`
	Created   time.Time  `json:"created_at"`
	Finished  *time.Time `json:"finished_at"`
}

type ImageBuildSummary struct {
	ImageBuild
	Name string `json:"name"`
}

type imageBuildEvent struct {
	Stage string    `json:"stage"`
	At    time.Time `json:"at"`
}

type ImageBuildArtifact struct {
	ID           string             `json:"artifact_id"`
	Build        string             `json:"image_build_id"`
	Digest       string             `json:"sha256"`
	Recipe       ImageRecipe        `json:"recipe"`
	Events       []imageBuildEvent  `json:"events,omitempty"`
	Verification *imageVerification `json:"verification,omitempty"`
}

const buildColumns = `SELECT b.id,b.operation_id,b.name,b.state,b.runtime_instance_id,b.recipe_artifact_id,b.recipe_sha256,
 b.result_template_revision_id,b.log_id,b.verification_id,o.error_code,b.created_at,o.completed_at
 FROM image_builds b JOIN operations o ON (o.tenant_id,o.id)=(b.tenant_id,b.operation_id) WHERE b.tenant_id=$1`

func scanImageBuild(row pgx.Row) (ImageBuildSummary, error) {
	var build ImageBuildSummary
	var log string
	var proof *string
	err := row.Scan(&build.ID, &build.Operation, &build.Name, &build.State, &build.Runtime, &build.RecipeID, &build.Digest, &build.Revision, &log, &proof, &build.Error, &build.Created, &build.Finished)
	build.Logs, build.Evidence = []string{log}, []string{}
	if proof != nil {
		build.Evidence = append(build.Evidence, *proof)
	}
	return build, visibleError(err)
}

func readImageBuild(ctx context.Context, tx pgx.Tx, tenant, id string) (ImageBuild, error) {
	b, err := scanImageBuild(tx.QueryRow(ctx, buildColumns+" AND b.id=$2", tenant, id))
	return b.ImageBuild, err
}

func (s *Service) GetImageBuild(ctx context.Context, actor Actor, id string) (ImageBuild, error) {
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (ImageBuild, error) {
		return readImageBuild(ctx, tx, actor.TenantID, id)
	})
}

func (s *Service) ListImageBuilds(ctx context.Context, actor Actor, cursor string, limit int) (environmentPage[ImageBuildSummary], error) {
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (environmentPage[ImageBuildSummary], error) {
		var page environmentPage[ImageBuildSummary]
		if limit < 1 || limit > 200 || cursor != "" && !ValidID(cursor) {
			return page, Invalid("Invalid image build page.")
		}
		rows, err := tx.Query(ctx, buildColumns+` AND ($2='' OR (b.created_at,b.id)<(SELECT created_at,id FROM image_builds WHERE tenant_id=$1 AND id=$2))
      ORDER BY b.created_at DESC,b.id DESC LIMIT $3`, actor.TenantID, cursor, limit+1)
		if err != nil {
			return page, err
		}
		defer rows.Close()
		items := make([]ImageBuildSummary, 0, limit)
		for rows.Next() {
			item, err := scanImageBuild(rows)
			if err != nil {
				return page, err
			}
			items = append(items, item)
		}
		return environmentPageOf(items, limit, func(item ImageBuildSummary) string { return item.ID }), rows.Err()
	})
}

func (s *Service) GetImageBuildArtifact(ctx context.Context, actor Actor, id, artifact string) (ImageBuildArtifact, error) {
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (ImageBuildArtifact, error) {
		a := ImageBuildArtifact{ID: artifact, Build: id}
		err := tx.QueryRow(ctx, `SELECT recipe,CASE WHEN log_id=$3 THEN logs END,CASE WHEN verification_id=$3 THEN verification END
       FROM image_builds WHERE tenant_id=$1 AND id=$2 AND (log_id=$3 OR verification_id=$3)`, actor.TenantID, id, artifact).Scan(&a.Recipe, &a.Events, &a.Verification)
		if err != nil {
			return ImageBuildArtifact{}, visibleError(err)
		}
		a.Digest, err = contentDigest([]any{a.Build, a.ID, a.Recipe, a.Events, a.Verification})
		return a, err
	})
}

func (s *Service) startImageBuild(ctx context.Context, cmd Command, a environmentArgs) (ImageBuild, error) {
	refs, err := environmentDecode[[]string](a, "credential_secret_refs")
	if err != nil {
		return ImageBuild{}, err
	}
	if len(refs) != 0 {
		return ImageBuild{}, Unsupported("Only fixed, operator-managed builder credentials are supported.")
	}
	name, instance, recipeID, sha, base := a.text("name"), a.text("runtime_instance_id"), a.text("recipe_artifact_id"), a.text("recipe_sha256"), a.text("base_template_revision_id")
	if !validName(name, 256) || strings.ContainsAny(name, "\r\n") || !ValidID(recipeID) || !ValidID(instance) || !digestPattern.MatchString(sha) {
		return ImageBuild{}, Invalid("A name, runtime instance and immutable recipe are required.")
	}
	if a.num("expected_version", 0) != 0 {
		return ImageBuild{}, StaleVersion()
	}
	return mutate(ctx, s, cmd, "image.build.start", a.businessFields(), requireAdmin, func(tx pgx.Tx, actor Actor) (ImageBuild, error) {
		slot := s.imageBuilder(actor.TenantID, recipeID)
		if slot == nil {
			return ImageBuild{}, Unsupported("No approved image builder is configured for this recipe.")
		}
		if slot.Recipe.Runtime != instance || slot.digest != sha || base != "" && base != slot.Recipe.BaseTemplate {
			return ImageBuild{}, conflicts("ARTIFACT_DIFFERENT", "The runtime, recipe digest or locked base does not match the approved slot.")
		}
		if err := s.validateBuildBase(ctx, tx, slot); err != nil {
			return ImageBuild{}, err
		}
		old, err := scanImageBuild(tx.QueryRow(ctx, buildColumns+` AND b.runtime_instance_id=$2 AND b.recipe_sha256=$3 AND (b.reconciliation_required OR b.state NOT IN ('failed','cancelled'))`, actor.TenantID, instance, sha))
		if err == nil {
			if old.State == "failed" {
				return ImageBuild{}, buildCleanupUnknown()
			}
			if old.State == "succeeded" {
				image, err := readEnvironmentImage(ctx, tx, actor, "", *old.Revision)
				if err != nil {
					return ImageBuild{}, err
				}
				if image.Status == "disabled" || image.Status == "deprecated" || image.RevisionData.VerificationState != "verified" {
					return ImageBuild{}, conflicts("IMAGE_UNVERIFIED", "Retired or stale builds require a new approved recipe or fresh verification.")
				}
				if err := s.requireImageBinding(ctx, actor.TenantID, image); err != nil {
					return ImageBuild{}, err
				}
			}
			if err := record(ctx, tx, cmd, nil, &old.Operation, "image.build.reused", old.ID, old.State); err != nil {
				return ImageBuild{}, err
			}
			return old.ImageBuild, nil
		}
		if !sessionNotFound(err) {
			return ImageBuild{}, err
		}
		if err := s.checkImageBuildSlot(ctx, tx, slot); err != nil {
			return ImageBuild{}, err
		}
		id, op := NewID("build"), NewID("op")
		if _, err := tx.Exec(ctx, `INSERT INTO operations(tenant_id,id,user_id,key_id,resource_id,kind,request_id,payload)
       VALUES($1,$2,$3,$4,$5,'image.build',$6,$7)`, actor.TenantID, op, actor.UserID, actor.KeyID, id, cmd.RequestID, map[string]string{"image_build_id": id, "recipe_artifact_id": recipeID, "recipe_sha256": sha}); err != nil {
			return ImageBuild{}, err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO image_builds(tenant_id,id,operation_id,name,runtime_instance_id,recipe_artifact_id,recipe_sha256,recipe,state,log_id,logs)
       VALUES($1,$2,$3,$4,$5,$6,$7,$8,'queued',$9,jsonb_build_array(jsonb_build_object('stage','queued','at',clock_timestamp()))) ON CONFLICT DO NOTHING`,
			actor.TenantID, id, op, name, instance, recipeID, sha, slot.Recipe, NewID("buildlog"))
		if err != nil {
			return ImageBuild{}, err
		}
		if tag.RowsAffected() != 1 {
			return ImageBuild{}, conflicts("BUILD_IN_PROGRESS", "This fixed recipe is already being built.")
		}
		if err := record(ctx, tx, cmd, nil, &op, "image.build.start", id, "queued"); err != nil {
			return ImageBuild{}, err
		}
		return readImageBuild(ctx, tx, actor.TenantID, id)
	})
}

func (s *Service) validateBuildBase(ctx context.Context, tx pgx.Tx, slot *ImageBuilder) error {
	r := slot.Recipe
	if r.Kind == runtime.NativeKind {
		return nil
	}
	config := s.configuredRuntime(r.Tenant, r.Runtime, r.BaseTemplate)
	if config == nil || config.BuildRef != r.BaseBuild || config.Provider.Kind() != runtime.E2BKind || !providerMatchesRecipe(config.Provider, r) {
		return Unsupported("The pinned E2B base, guest user and helper must match this deployment.")
	}
	var status, build, identity, marker string
	err := tx.QueryRow(ctx, `SELECT status,build_ref,provider_identity,marker_sha256 FROM environment_images
    WHERE tenant_id=$1 AND template_revision_id=$2 AND runtime_instance_id=$3 FOR SHARE`, r.Tenant, r.BaseTemplate, r.Runtime).Scan(&status, &build, &identity, &marker)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if status != "enabled" || build != config.BuildRef || identity != config.Provider.Fingerprint() || marker != config.BuildMarkerSHA256 {
		return conflicts("IMAGE_DISABLED", "The approved E2B base is unavailable or its runtime ownership has changed.")
	}
	return nil
}

func (s *Service) checkImageBuildSlot(ctx context.Context, tx pgx.Tx, slot *ImageBuilder) error {
	r := slot.Recipe
	if r.Kind == runtime.NativeKind {
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM native_hosts WHERE runtime_instance_id=$1)
       OR EXISTS(SELECT 1 FROM image_builds WHERE runtime_instance_id=$1 AND reconciliation_required)`, r.Runtime).Scan(&used); err != nil {
			return err
		}
		if used || slices.ContainsFunc(s.runtimeBindings(), func(b RuntimeBinding) bool { return b.InstanceID == r.Runtime }) {
			return conflicts("BUILD_SLOT_OCCUPIED", "This Native Host slot is already assigned. Provision a separate fixed slot.")
		}
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := slot.request(probe, "check", ""); err != nil {
		return Unsupported("The isolated builder did not verify this fixed recipe.")
	}
	return nil
}
