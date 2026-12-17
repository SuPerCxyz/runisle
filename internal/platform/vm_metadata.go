package platform

import (
	"encoding/json"
	"time"

	"runisle/internal/runtime"
)

// VMMetadata contains only the business fields shared by both read APIs.
// Never embed VMImage, a receipt, or the actor's upload and action state.
type VMMetadata struct {
	VMAttributes
	Series         string                  `json:"series_id"`
	ID             string                  `json:"template_revision_id"`
	Revision       int                     `json:"revision_number"`
	Name           string                  `json:"name"`
	Kind           string                  `json:"kind"`
	State          string                  `json:"state"`
	Current        bool                    `json:"is_current"`
	Parent         string                  `json:"parent_revision_id,omitempty"`
	KernelRevision string                  `json:"kernel_revision_id,omitempty"`
	KernelSource   string                  `json:"kernel_source"`
	KernelSHA      string                  `json:"kernel_sha256,omitempty"`
	KernelSize     int64                   `json:"kernel_size_bytes,omitempty"`
	GuestKernel    string                  `json:"guest_kernel,omitempty"`
	RootFormat     string                  `json:"rootfs_format"`
	RootSHA        string                  `json:"rootfs_sha256,omitempty"`
	Size           int64                   `json:"size_bytes,omitempty"`
	Minimum        int64                   `json:"min_rootfs_bytes,omitempty"`
	Platform       *EnvironmentPlatform    `json:"platform,omitempty"`
	Tools          []metadataTool          `json:"measured_tools"`
	Desktop        *VMDesktop              `json:"desktop,omitempty"`
	Browsers       *MetadataBrowserSupport `json:"browsers,omitempty"`
	Verification   string                  `json:"verification_state"`
	VerifiedAt     *time.Time              `json:"verified_at,omitempty"`
	ValidUntil     *time.Time              `json:"verification_expires_at,omitempty"`
	ColdBoots      int                     `json:"cold_boots,omitempty"`
	AgentSHA       string                  `json:"guest_agent_sha256,omitempty"`
	ProbeSHA       string                  `json:"probe_sha256,omitempty"`
	Eligible       bool                    `json:"candidate_eligible"`
}

type metadataTool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Default bool   `json:"default_active"`
}

// Reuse the latest immutable probe joined by imageJoins. One statement per
// page keeps authorization, publication, receipt and observation consistent.
const vmEvidenceSQL = `jsonb_build_object(
 'Enabled', i.status='enabled',
 'Parent', EXISTS (SELECT 1 FROM vm_image_revisions b WHERE b.tenant_id=m.tenant_id
   AND b.id=m.parent_id AND b.kind='base' AND b.state='published'
   AND (b.document->>'verification_expires_at')::timestamptz>now()),
 'Source', EXISTS (SELECT 1 FROM vm_image_revisions b WHERE b.tenant_id=m.tenant_id
   AND b.id=m.document->>'kernel_revision_id' AND b.kind='base' AND b.state='published'),
 'Verified', p.factory_revision_id=m.id AND p.outcome='verified'
   AND i.runtime_instance_id=m.document->>'runtime_instance_id'
   AND i.build_ref=m.receipt->>'BuildRef' AND i.marker_sha256=m.receipt->>'MarkerSHA256'
   AND i.artifact->>'kernel_digest'='sha256:'||(m.receipt->>'KernelSHA256')
   AND i.artifact->>'rootfs_digest'='sha256:'||(m.receipt->>'RootFSSHA256')
   AND i.artifact->>'guest_agent_digest'='sha256:'||(m.receipt->>'GuestAgentSHA256')
   AND p.platform=m.document->'platform' AND p.details->>'kernel'=m.receipt->>'GuestKernel',
 'Expires', p.expires_at, 'Tools', p.tools)`

type vmEvidence struct {
	Enabled, Parent, Source, Verified bool
	Expires                           *time.Time
	Tools                             []measuredEnvironmentTool
}

const vmReadFields = vmFields + `, (SELECT ` + vmEvidenceSQL + imageJoins +
	` WHERE i.tenant_id=m.tenant_id AND i.template_revision_id=m.id) FROM vm_image_revisions m`

// Only public catalog reads join the VM document. Internal scheduler reads
// keep their original shape, including all frozen plan and history inputs.
const catalogFields = imageFields + `,m.document - 'source' - 'kernel' - 'packages',
 m.receipt,m.state,m.current_release,` + vmEvidenceSQL + imageJoins +
	` LEFT JOIN vm_image_revisions m ON m.tenant_id=i.tenant_id AND m.id=i.template_revision_id`

func (v VMImage) metadata(r *runtime.ImageReceipt, e vmEvidence) *VMMetadata {
	m := &VMMetadata{VMAttributes: v.VMAttributes, Series: v.ImageID, ID: v.ID, Revision: v.Revision, Name: v.Name,
		Kind: v.Kind, State: v.State, Current: v.Current, KernelSource: v.KernelSource, RootFormat: "raw_ext4",
		Minimum: v.Minimum, Tools: []metadataTool{}, Verification: "unverified"}
	if m.KernelSource == "" {
		m.KernelSource = "platform"
	}
	if m.Minimum == 0 {
		m.Minimum = v.Size
	}
	if e.Parent {
		m.Parent = v.Parent
	}
	if e.Source {
		m.KernelRevision = v.KernelRevision
	}
	if r == nil || !e.Verified || e.Expires == nil || v.ValidUntil == nil || v.VerifiedAt == nil ||
		!v.VerifiedAt.Equal(r.VerifiedAt) || r.ColdBoots < 2 || r.GuestKernel == "" || r.SizeBytes != v.Size || v.Size < m.Minimum ||
		r.KernelSizeBytes != v.KernelSize || r.KernelSHA256 != v.KernelSHA || r.RootFSSHA256 != v.RootSHA ||
		r.ProbeSHA256 != v.ProbeSHA || len(e.Tools) != len(r.MeasuredTools) {
		return m
	}
	for i, t := range r.MeasuredTools {
		ob := e.Tools[i]
		if t.Name != ob.Name || t.Version != ob.Version || t.Executable != ob.Executable || t.Default != ob.Default || ob.ProbeID != r.ProbeSHA256 {
			return m
		}
	}
	for _, t := range e.Tools {
		m.Tools = append(m.Tools, metadataTool{t.Name, t.Version, t.Default})
	}
	if !v.matchesReceiptProbeContent(r) {
		return m
	}
	m.Desktop = imageDesktopToVM(r.Desktop)
	m.Browsers = metadataBrowserSupport(r.Browsers)
	m.Platform = v.Platform
	m.RootSHA, m.Size, m.KernelSHA, m.KernelSize = r.RootFSSHA256, r.SizeBytes, r.KernelSHA256, r.KernelSizeBytes
	m.GuestKernel, m.AgentSHA, m.ColdBoots, m.ProbeSHA = r.GuestKernel, r.GuestAgentSHA256, r.ColdBoots, r.ProbeSHA256
	m.VerifiedAt, m.ValidUntil = v.VerifiedAt, v.ValidUntil
	if e.Expires.Before(*v.ValidUntil) {
		until := e.Expires.UTC()
		m.ValidUntil = &until
	}
	m.Verification = "expired"
	if m.ValidUntil.After(time.Now()) {
		m.Verification = "verified"
		m.Eligible = e.Enabled && v.State == "published" && v.Current && (v.Kind == "base" || e.Parent)
	}
	return m
}

// MCP sends both structuredContent and JSON text. Leave room for escaping
// and framing under the 1 MiB stdio line limit. Never cut an item in half.
func fitsImagePage(used *int, item any) (bool, error) {
	wire, err := json.Marshal(item)
	if err != nil {
		return false, err
	}
	*used += len(wire) + 1
	return *used <= 256<<10, nil
}

func (v vmRow) metadataView(a Actor, proof *vmEvidence) VMImage {
	image := v.view(a)
	if proof == nil {
		proof = &vmEvidence{}
	}
	image.Metadata = image.metadata(v.receipt, *proof)
	return image
}
