package platform

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type VMLanguage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Nil means an older client omitted the field. An explicit empty string
// or list clears a prior declaration, without affecting measured evidence.
type VMDeclarations struct {
	Distribution        *string       `json:"declared_distribution,omitempty"`
	DistributionVersion *string       `json:"declared_distribution_version,omitempty"`
	Languages           *[]VMLanguage `json:"declared_languages,omitempty"`
	ReleaseNotes        *string       `json:"release_notes,omitempty"`
}

var vmLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

func (d *VMDeclarations) merge(old VMDeclarations) error {
	if d.Distribution == nil {
		d.Distribution = old.Distribution
	}
	if d.DistributionVersion == nil {
		d.DistributionVersion = old.DistributionVersion
	}
	if d.Languages == nil {
		d.Languages = old.Languages
	}
	if d.ReleaseNotes == nil {
		d.ReleaseNotes = old.ReleaseNotes
	}
	if !validDistribution(valueOrEmpty(d.Distribution), valueOrEmpty(d.DistributionVersion)) {
		return Invalid("Provide a valid distribution and optional version.")
	}
	if s := valueOrEmpty(d.ReleaseNotes); utf8.RuneCountInString(s) > 1024 || strings.ContainsRune(s, 0) {
		return Invalid("Invalid release notes.")
	}
	if d.Languages != nil {
		items := *d.Languages
		if len(items) > 32 {
			return Invalid("Provide at most 32 language versions.")
		}
		seen := map[VMLanguage]bool{}
		for i, l := range items {
			l.Name = strings.ToLower(l.Name)
			if !vmLabel.MatchString(l.Name) || !vmLabel.MatchString(l.Version) || seen[l] {
				return Invalid("Invalid or duplicate language version.")
			}
			seen[l] = true
			items[i] = l
		}
	}
	return nil
}

func validDistribution(id, version string) bool {
	return id == "" && version == "" || vmLabel.MatchString(id) && (version == "" || vmLabel.MatchString(version))
}

type VMKernelOption struct {
	ID          string `json:"template_revision_id"`
	Name        string `json:"name"`
	Revision    int    `json:"revision_number"`
	Instance    string `json:"runtime_instance_id"`
	KernelSize  int64  `json:"kernel_size_bytes"`
	KernelSHA   string `json:"kernel_sha256"`
	GuestKernel string `json:"guest_kernel"`
}
type VMImportOptions struct {
	Available int64            `json:"reservation_available_bytes"`
	Remaining int64            `json:"tenant_remaining_bytes"`
	Kernels   []VMKernelOption `json:"kernels"`
}

// Match the same latest, still valid Guest proof used by environment selection.
// A document alone cannot authorize reuse after a stale or disabled binding.
const kernelSourceSQL = ` FROM vm_image_revisions v WHERE tenant_id=$1 AND kind='base' AND current_release AND state='published'
 AND document->>'kernel_source' IN ('uploaded','reused')
 AND EXISTS (SELECT 1 ` + imageJoins + ` WHERE i.tenant_id=v.tenant_id AND i.template_revision_id=v.id
 AND i.status='enabled' AND i.runtime_instance_id=v.document->>'runtime_instance_id'
 AND i.build_ref=v.receipt->>'BuildRef' AND i.marker_sha256=v.receipt->>'MarkerSHA256'
 AND p.outcome='verified' AND p.expires_at>now())`

func (s *Service) VMImportOptions(ctx context.Context, actor Actor) (VMImportOptions, error) {
	out := VMImportOptions{Kernels: []VMKernelOption{}}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err = requireAdmin(tx, a); err != nil {
			return err
		}
		if _, err = s.vmRuntime(a.TenantID, ""); err != nil {
			return err
		}
		out.Remaining, out.Available, err = s.vmBudget(ctx, tx, a.TenantID)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT "+vmFields+kernelSourceSQL+" ORDER BY id", a.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			v, err := scanVM(rows)
			if err != nil {
				return err
			}
			if _, err = s.vmRuntime(a.TenantID, v.Instance); err != nil || !v.reusableKernel() {
				continue
			}
			out.Kernels = append(out.Kernels, VMKernelOption{v.ID, v.Name, v.Revision, v.Instance, v.KernelSize, v.receipt.KernelSHA256, v.receipt.GuestKernel})
		}
		return rows.Err()
	})
	return out, err
}

func (v vmRow) reusableKernel() bool {
	return v.Kind == "base" && v.State == "published" && v.Current && v.verified() &&
		(v.KernelSource == "uploaded" || v.KernelSource == "reused") && v.receipt.ColdBoots >= 2 &&
		v.matchesKernel(RuntimeBinding{}, *v.receipt) && v.KernelSHA == v.receipt.KernelSHA256
}

// This dependency ends when the independent copy has been sealed. Historical
// plans and revalidation continue to use the new revision's own receipt.
func (v *vmRow) checkKernelSource(ctx context.Context, tx pgx.Tx, pin bool) error {
	if v.KernelSource != "reused" || v.Kind != "base" || v.receipt != nil {
		return nil
	}
	src, err := scanVM(tx.QueryRow(ctx, "SELECT "+vmFields+kernelSourceSQL+" AND v.id=$2 FOR SHARE OF v", v.tenant, v.KernelRevision))
	if err != nil && !sessionNotFound(err) {
		return err
	}
	if err == nil && src.reusableKernel() && (v.Instance == src.Instance || pin && v.Instance == "") {
		if pin {
			v.Instance, v.KernelSize, v.KernelSHA, v.kernelBuild = src.Instance, src.KernelSize, src.KernelSHA, src.receipt.BuildRef
		}
		if v.kernelBuild == src.receipt.BuildRef && v.KernelSize == src.KernelSize && v.KernelSHA == src.KernelSHA {
			return nil
		}
	}
	return conflicts("IMAGE_KERNEL_INVALID", "Select a current verified kernel on this host.")
}
