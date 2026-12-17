package platform

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

const VMChunkSize = 4 << 20
const vmImageLimit = 8 << 30
const vmTenantQuota = 32 << 30

var vmPackageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,119}$`)

type VMAttributes struct {
	VMDeclarations
	Description string   `json:"description"`
	Purpose     string   `json:"purpose"`
	Tags        []string `json:"tags"`
	Preferences []string `json:"preferences"`
}
type VMFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size_bytes"`
	Digest string `json:"sha256,omitempty"`
}
type VMPart struct {
	VMFile
	Missing []int             `json:"missing_chunks"`
	Chunks  map[string]string `json:"chunk_sha256,omitempty"`
}
type VMCreate struct {
	Minimum        *int64 `json:"min_rootfs_bytes,omitempty"`
	KernelRevision string `json:"kernel_revision_id,omitempty"`
	VMAttributes
	Name        string   `json:"name"`
	ImageID     string   `json:"image_id,omitempty"`
	Instance    string   `json:"runtime_instance_id,omitempty"`
	Parent      string   `json:"parent_revision_id,omitempty"`
	Kernel      *VMFile  `json:"kernel,omitempty"`
	Source      *VMFile  `json:"source,omitempty"`
	Packages    []VMFile `json:"packages,omitempty"`
	Script      string   `json:"script,omitempty"`
	AutoCleanup bool     `json:"auto_cleanup,omitempty"`
}
type VMTool struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Executable string `json:"executable_path"`
	Default    bool   `json:"default_active"`
}
type VMImage struct {
	Metadata       *VMMetadata `json:"vm_metadata,omitempty"`
	Minimum        int64       `json:"min_rootfs_bytes,omitempty"`
	KernelRevision string      `json:"kernel_revision_id,omitempty"`
	VMAttributes
	ID           string               `json:"template_revision_id"`
	ImageID      string               `json:"image_id"`
	Revision     int                  `json:"revision_number"`
	Name         string               `json:"name"`
	Kind         string               `json:"kind"`
	Owner        string               `json:"owner_id"`
	Instance     string               `json:"runtime_instance_id"`
	Parent       string               `json:"parent_revision_id,omitempty"`
	State        string               `json:"state"`
	Current      bool                 `json:"is_current"`
	Version      int                  `json:"version"`
	Kernel       *VMPart              `json:"kernel,omitempty"`
	KernelSource string               `json:"kernel_source,omitempty"`
	KernelSHA    string               `json:"kernel_sha256,omitempty"`
	KernelSize   int64                `json:"kernel_size_bytes,omitempty"`
	GuestKernel  string               `json:"guest_kernel,omitempty"`
	Source       *VMPart              `json:"source,omitempty"`
	Packages     []VMPart             `json:"packages"`
	ChunkSize    int                  `json:"chunk_size"`
	CreatedAt    time.Time            `json:"created_at"`
	UpdatedAt    time.Time            `json:"updated_at"`
	ExpiresAt    *time.Time           `json:"expires_at,omitempty"`
	VerifiedAt   *time.Time           `json:"verified_at,omitempty"`
	ValidUntil   *time.Time           `json:"verification_expires_at,omitempty"`
	RootSHA      string               `json:"rootfs_sha256,omitempty"`
	Size         int64                `json:"size_bytes,omitempty"`
	Platform     *EnvironmentPlatform `json:"platform,omitempty"`
	Tools        []VMTool             `json:"measured_tools"`
	Desktop      *VMDesktop           `json:"desktop,omitempty"`
	Browsers     *VMBrowserSupport    `json:"browsers,omitempty"`
	ErrorCode    string               `json:"error_code,omitempty"`
	Actions      []string             `json:"actions"`
	ProbeSHA     string               `json:"probe_sha256,omitempty"`
	ColdBoots    int                  `json:"cold_boots,omitempty"`
	AutoCleanup  bool                 `json:"auto_cleanup,omitempty"`
}

// Internal document metadata. A supplied SHA-256 is an expectation, not
// evidence that the Worker actually read both complete inputs.
type vmDocument struct {
	VMImage
	KernelBuild   string `json:"kernel_build_ref,omitempty"`
	InputsChecked bool   `json:"inputs_checked,omitempty"`
}

type vmRow struct {
	VMImage
	tenant        string
	actor         Actor
	receipt       *runtime.ImageReceipt
	cleanup       bool
	reservation   int64
	kernelBuild   string
	inputsChecked bool
}

const vmFields = "document,tenant_id,actor_id,key_id,state,version,current_release,created_at,updated_at,expires_at,receipt,cleanup_pending,reservation"

func scanVM(row pgx.Row, extra ...any) (vmRow, error) {
	var v vmRow
	var doc vmDocument
	fields := []any{&doc, &v.tenant, &v.actor.UserID, &v.actor.KeyID, &doc.State, &doc.Version, &doc.Current, &doc.CreatedAt, &doc.UpdatedAt, &doc.ExpiresAt, &v.receipt, &v.cleanup, &v.reservation}
	err := row.Scan(append(fields, extra...)...)
	v.VMImage, v.inputsChecked = doc.VMImage, doc.InputsChecked
	v.kernelBuild = doc.KernelBuild
	v.actor.TenantID = v.tenant
	return v, visibleError(err)
}
func readVM(ctx context.Context, q queryRow, tenant, id, lock string) (vmRow, error) {
	return scanVM(q.QueryRow(ctx, "SELECT "+vmFields+" FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2"+lock, tenant, id))
}
func (v vmRow) canManage(a Actor) bool {
	return v.tenant == a.TenantID && (a.Role == "admin" || v.Kind == "custom" && a.Role == "member" && a.UserID == v.Owner)
}
func (v vmRow) visible(a Actor) bool {
	return v.State != "deleted" && v.tenant == a.TenantID && (v.canManage(a) || v.Owner == a.UserID && v.Kind == "custom" || v.Kind == "base" && v.State == "published")
}
func (v vmRow) verified() bool {
	return v.ValidUntil != nil && v.ValidUntil.After(time.Now()) && v.receipt != nil
}
func (v vmRow) actions(a Actor) []string {
	actions := []string{}
	if v.Kind == "base" && v.State == "published" && v.verified() && a.Role != "viewer" {
		actions = append(actions, "build")
	}
	if !v.canManage(a) || v.cleanup {
		return actions
	}
	if a.Role == "admin" && v.canDelete() {
		actions = append(actions, "delete")
	}
	if v.State == "deleting" || v.State == "delete_failed" || v.State == "deleted" {
		return actions
	}
	if v.State != "revoked" && v.State != "cancelled" {
		actions = append(actions, "edit")
	}
	switch v.State {
	case "uploading":
		actions = append(actions, "cancel")
		if v.complete() {
			actions = append(actions, "complete")
		}
	case "queued", "building", "verifying":
		actions = append(actions, "cancel")
	case "failed":
		if v.receipt == nil && v.ExpiresAt != nil && v.ExpiresAt.After(time.Now()) {
			actions = append(actions, "retry", "cancel")
		}
	case "published":
		actions = append(actions, "disable")
		if !v.Current && v.verified() {
			actions = append(actions, "rollback")
		}
	case "verified", "disabled":
		if v.verified() {
			actions = append(actions, "publish")
		}
	}
	if v.receipt != nil && !slices.Contains([]string{"revoked", "queued", "building", "verifying"}, v.State) {
		actions = append(actions, "revalidate", "revoke")
	}
	return actions
}
func (v vmRow) view(a Actor) VMImage {
	v.Actions = v.actions(a)
	v.ChunkSize = VMChunkSize
	if v.Minimum == 0 {
		v.Minimum = v.Size
		if v.Source != nil {
			v.Minimum = v.Source.Size
		}
	}
	if v.KernelSource == "" {
		v.KernelSource = "platform"
	}
	if v.receipt != nil {
		v.GuestKernel = v.receipt.GuestKernel
		v.KernelSHA = v.receipt.KernelSHA256
	}
	if !v.canManage(a) {
		v.Packages = []VMPart{}
		v.Source = nil
		v.Kernel = nil
	}
	if v.State != "uploading" {
		v.VMImage.OmitChunkDigests()
		// These parts are now private copies, so hiding unverified client
		// declarations does not remove the constraints used on retry.
		if v.receipt == nil && v.Source != nil && !v.inputsChecked {
			v.Source.Digest = ""
			if v.Kernel != nil {
				v.Kernel.Digest = ""
			}
		}
	}
	return v.VMImage
}

// OmitChunkDigests keeps progress data bounded on frequent PUT responses.
// GET while uploading always returns the full resume map to the owner.
func (v *VMImage) OmitChunkDigests() {
	v.Packages = slices.Clone(v.Packages)
	for i := range v.Packages {
		v.Packages[i].Chunks = nil
	}
	if v.Kernel != nil {
		part := *v.Kernel
		part.Chunks = nil
		v.Kernel = &part
	}
	if v.Source != nil {
		part := *v.Source
		part.Chunks = nil
		v.Source = &part
	}
}
func (v vmRow) complete() bool {
	if v.Source != nil && len(v.Source.Missing) > 0 || v.Kernel != nil && len(v.Kernel.Missing) > 0 {
		return false
	}
	for _, part := range v.Packages {
		if len(part.Missing) > 0 {
			return false
		}
	}
	return true
}
func (v *vmRow) save(ctx context.Context, tx pgx.Tx) error {
	return tx.QueryRow(ctx, `UPDATE vm_image_revisions SET document=$3,state=$4,version=version+1,current_release=$5,
  updated_at=clock_timestamp(),actor_id=$6,key_id=$7,expires_at=$8,receipt=$9,cleanup_pending=$10,reservation=$11
  WHERE tenant_id=$1 AND id=$2 RETURNING version,updated_at`, v.tenant, v.ID, vmDocument{VMImage: v.VMImage, InputsChecked: v.inputsChecked, KernelBuild: v.kernelBuild}, v.State, v.Current, v.actor.UserID, v.actor.KeyID, v.ExpiresAt, v.receipt, v.cleanup, v.reservation).Scan(&v.Version, &v.UpdatedAt)
}
func (a *VMAttributes) validate() error {
	if utf8.RuneCountInString(a.Description) > 1024 || utf8.RuneCountInString(a.Purpose) > 128 || strings.ContainsRune(a.Description+a.Purpose, 0) {
		return Invalid("Invalid image description or purpose.")
	}
	for _, field := range []*[]string{&a.Tags, &a.Preferences} {
		if len(*field) > 16 {
			return Invalid("Provide at most 16 image labels.")
		}
		out := []string{}
		for _, item := range *field {
			item = strings.TrimSpace(item)
			if !validName(item, 64) || strings.ContainsAny(item, "\n\r\x00") {
				return Invalid("Invalid image label.")
			}
			if !slices.Contains(out, item) {
				out = append(out, item)
			}
		}
		*field = out
	}
	return nil
}
func vmFactory(config *RuntimeBinding) (runtime.ImageFactory, error) {
	if config != nil && config.Provider.Kind() == runtime.NativeKind {
		if factory, ok := config.Provider.(runtime.ImageFactory); ok {
			return factory, nil
		}
	}
	return nil, Unsupported("No compatible local image factory is configured.")
}
func (s *Service) vmRuntime(tenant, instance string) (*RuntimeBinding, error) {
	if s.vmStore != "" {
		for _, c := range s.tenantRuntimes(tenant) {
			if instance != "" && c.InstanceID != instance {
				continue
			}
			if _, err := vmFactory(&c); err == nil {
				return &c, nil
			}
		}
	}
	return nil, Unsupported("Image storage or a Native builder is unavailable.")
}

type VMPage struct {
	Items     []VMImage `json:"items"`
	Next      *string   `json:"next_cursor"`
	Available bool      `json:"available"`
}

func (s *Service) VMImages(ctx context.Context, a Actor, after, imageID string, limit int) (VMPage, error) {
	if imageID != "" && !ValidID(imageID) || limit < 1 || limit > 200 || after != "" && !ValidID(after) {
		return VMPage{}, Invalid("Invalid page.")
	}
	result := VMPage{Items: []VMImage{}}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, a)
		if err != nil {
			return err
		}
		_, available := s.vmRuntime(a.TenantID, "")
		result.Available = available == nil
		rows, err := tx.Query(ctx, `SELECT `+vmReadFields+` WHERE tenant_id=$1 AND state<>'deleted' AND id>$2 AND ($6='' OR image_id=$6) AND
   ($3='admin' OR (kind='custom' AND owner_id=$4) OR (kind='base' AND state='published')) ORDER BY id LIMIT $5`, a.TenantID, after, live.Role, a.UserID, limit+1, imageID)
		if err != nil {
			return err
		}
		defer rows.Close()
		used := 0
		for rows.Next() {
			var proof *vmEvidence
			v, err := scanVM(rows, &proof)
			if err != nil {
				return err
			}
			item := v.metadataView(live, proof)
			fits, err := fitsImagePage(&used, item)
			if err != nil {
				return err
			}
			if len(result.Items) == limit || !fits && len(result.Items) > 0 {
				result.Next = &result.Items[len(result.Items)-1].ID
				break
			}
			result.Items = append(result.Items, item)
		}
		return rows.Err()
	})
	return result, err
}
func (s *Service) VMImage(ctx context.Context, a Actor, id string) (VMImage, error) {
	var out VMImage
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, a)
		if err != nil {
			return err
		}
		var proof *vmEvidence
		v, err := scanVM(tx.QueryRow(ctx, "SELECT "+vmReadFields+" WHERE tenant_id=$1 AND id=$2", live.TenantID, id), &proof)
		if err != nil {
			return err
		}
		if !v.visible(live) {
			return NotFound()
		}
		out = v.metadataView(live, proof)
		return nil
	})
	return out, err
}
func vmLock(ctx context.Context, tx pgx.Tx, tenant string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", fmt.Sprintf("vm-image:%s", tenant))
	return err
}
