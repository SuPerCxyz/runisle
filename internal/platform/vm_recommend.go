package platform

import (
	"context"
	"github.com/jackc/pgx/v5"
	"slices"
	"strings"
)

type VMRequirements struct {
	Distribution        string `json:"distribution,omitempty"`
	DistributionVersion string `json:"distribution_version,omitempty"`
	Minimum             int64  `json:"min_rootfs_bytes,omitempty"`
}

func (req VMRequirements) accepts(v vmRow, image environmentImageRecord) bool {
	if v.receipt == nil || v.receipt.SizeBytes != v.Size || v.Size < v.Minimum || v.Size < req.Minimum || v.receipt.BuildRef != valueOrEmpty(image.BuildRef) {
		return false
	}
	measured := image.RevisionData.Platform
	return measured.Distribution == v.receipt.Distribution && measured.DistributionVersion == v.receipt.DistributionVersion &&
		environmentPlatformMatches(EnvironmentPlatform{Distribution: req.Distribution, DistributionVersion: req.DistributionVersion}, measured)
}

type VMIntent struct {
	VMRequirements
	Project     string                       `json:"project_id"`
	Task        string                       `json:"task"`
	Preferences []string                     `json:"preferences,omitempty"`
	Template    string                       `json:"template_revision_id,omitempty"`
	Context     EnvironmentContext           `json:"environment_context,omitempty"`
	Tools       []EnvironmentToolRequirement `json:"tool_requirements,omitempty"`
	CPU         int                          `json:"vcpu,omitempty"`
	Memory      int                          `json:"memory_mb,omitempty"`
}
type VMCandidate struct {
	Distribution        string   `json:"distribution,omitempty"`
	DistributionVersion string   `json:"distribution_version,omitempty"`
	Size                int64    `json:"size_bytes,omitempty"`
	ID                  string   `json:"template_revision_id"`
	Name                string   `json:"name"`
	Score               int      `json:"score"`
	Reasons             []string `json:"reasons"`
}
type VMRecommendation struct {
	Status     string        `json:"status"`
	Plan       string        `json:"plan_id,omitempty"`
	Template   string        `json:"template_revision_id,omitempty"`
	Reasons    []string      `json:"reasons"`
	Candidates []VMCandidate `json:"candidates"`
}
type vmChoice struct {
	intent VMIntent
	result VMRecommendation
}

func (in *VMIntent) validate() error {
	if !validDistribution(in.Distribution, in.DistributionVersion) || in.Minimum < 0 || in.Minimum > vmImageLimit {
		return Invalid("Invalid distribution or minimum root disk size.")
	}
	if in.Context == (EnvironmentContext{}) {
		in.Context = defaultEnvironmentContext()
	}
	if !ValidID(in.Project) || !validName(in.Task, 1024) || !in.Context.valid() || in.Context.TargetID != "" || in.Template != "" && !ValidID(in.Template) || in.CPU < 0 || in.CPU > 256 || in.Memory != 0 && (in.Memory < 128 || in.Memory > 1048576) || len(in.Tools) > 32 {
		return Invalid("Invalid image matching request.")
	}
	for _, req := range in.Tools {
		if !validName(req.Name, 64) || !validName(req.Purpose, 64) || len(req.VersionConstraint) > 128 {
			return Invalid("Invalid tool requirement.")
		}
	}
	attrs := VMAttributes{Preferences: in.Preferences}
	if err := attrs.validate(); err != nil {
		return err
	}
	in.Preferences = attrs.Preferences
	return nil
}
func (s *Service) RecommendVMImage(ctx context.Context, cmd Command, in VMIntent) (VMRecommendation, error) {
	if err := in.validate(); err != nil {
		return VMRecommendation{}, err
	}
	auth := func(tx pgx.Tx, a Actor) error {
		if err := sessionWriter(tx, a); err != nil {
			return err
		}
		return authorizeProjectWrite(ctx, tx, a, in.Project)
	}
	return mutate(ctx, s, cmd, "vm.image.recommend", in, auth, func(tx pgx.Tx, a Actor) (VMRecommendation, error) {
		if err := vmLock(ctx, tx, a.TenantID); err != nil {
			return VMRecommendation{}, err
		}
		choice := vmChoice{intent: in, result: VMRecommendation{Candidates: []VMCandidate{}, Reasons: []string{}}}
		var revision *string
		if err := tx.QueryRow(ctx, `SELECT current_revision_id FROM projects WHERE tenant_id=$1 AND id=$2 AND state='active'`, a.TenantID, in.Project).Scan(&revision); err != nil {
			return VMRecommendation{}, visibleError(err)
		}
		if revision == nil {
			return VMRecommendation{Status: "blocked", Candidates: []VMCandidate{}, Reasons: []string{"A current project revision is required."}}, nil
		}
		result, err := s.resolveEnvironment(ctx, tx, a, environmentResolveInput{Choice: &choice, Project: in.Project, Revision: *revision, Context: in.Context, Request: EnvironmentRequest{Mode: "auto"}, Tools: in.Tools, CPUCount: in.CPU, MemoryMB: in.Memory})
		if err != nil {
			return VMRecommendation{}, err
		}
		out := choice.result
		out.Status = result.Resolution.Status
		out.Reasons = result.Resolution.Reasons
		if result.Plan != nil {
			out.Plan = result.Plan.ID
			out.Template = result.Plan.TemplateRevisionID
		}
		return out, audit(ctx, tx, cmd, "vm.image.recommend", in.Project, out.Status)
	})
}
func (s *Service) vmCandidates(ctx context.Context, tx pgx.Tx, a Actor, input environmentResolveInput) ([]RuntimeBinding, error) {
	explicit := input.Template
	if input.Choice != nil && input.Choice.intent.Template != "" {
		explicit = input.Choice.intent.Template
	}
	rows, err := tx.Query(ctx, `SELECT id FROM vm_image_revisions WHERE tenant_id=$1 AND state='published' AND (kind='base' OR owner_id=$2 OR $3='admin') AND (current_release OR NOT $5) AND ((current_release AND $4='') OR id=$4) ORDER BY id`, a.TenantID, a.UserID, a.Role, explicit, input.Choice != nil)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var result []RuntimeBinding
	for _, id := range ids {
		if err := s.ensureVMBinding(ctx, tx, a.TenantID, id); err != nil {
			return nil, err
		}
		if cfg := s.configuredRuntime(a.TenantID, "", id); cfg != nil {
			result = append(result, *cfg)
		}
	}
	return result, nil
}
func scoreVMImage(v VMImage, in VMIntent) VMCandidate {
	c := VMCandidate{ID: v.ID, Name: v.Name, Reasons: []string{"Published, verified, authorized and within host capacity."}}
	c.Size = v.Size
	if v.Platform != nil {
		c.Distribution, c.DistributionVersion = v.Platform.Distribution, v.Platform.DistributionVersion
	}
	task := strings.ToLower(in.Task)
	seen := map[string]bool{}
	for _, value := range append(append(slices.Clone(v.Tags), v.Preferences...), v.Purpose, v.Name) {
		key := strings.ToLower(value)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if strings.Contains(task, key) {
			c.Score += 2
			c.Reasons = append(c.Reasons, "Task matches: "+value)
		}
		if slices.ContainsFunc(in.Preferences, func(term string) bool { return strings.EqualFold(term, value) }) {
			c.Score += 4
			c.Reasons = append(c.Reasons, "Preference matches: "+value)
		}
	}
	for _, tool := range v.Tools {
		key := strings.ToLower(tool.Name)
		if strings.Contains(task, key) && !seen["tool:"+key] {
			c.Score += 3
			c.Reasons = append(c.Reasons, "Measured: "+tool.Name+" "+tool.Version)
			seen["tool:"+key] = true
		}
	}
	return c
}
func (c *vmChoice) rank(ctx context.Context, tx pgx.Tx, a Actor, items []selectedRuntimeImage) (selectedRuntimeImage, *EnvironmentResolutionResult, error) {
	byID := map[string]selectedRuntimeImage{}
	incompatible := false
	for _, item := range items {
		v, err := readVM(ctx, tx, a.TenantID, item.Image.Revision, " FOR SHARE")
		if err != nil {
			return selectedRuntimeImage{}, nil, err
		}
		if !v.visible(a) || !v.verified() || v.State != "published" {
			continue
		}
		if !c.intent.accepts(v, item.Image) {
			incompatible = true
			continue
		}
		v.Platform = &item.Image.RevisionData.Platform
		candidate := scoreVMImage(v.VMImage, c.intent)
		if c.intent.Distribution != "" {
			candidate.Reasons = append(candidate.Reasons, "Measured distribution: "+v.Platform.Distribution+" "+v.Platform.DistributionVersion)
		}
		if c.intent.Minimum > 0 {
			candidate.Reasons = append(candidate.Reasons, "The verified root disk meets the minimum size.")
		}
		c.result.Candidates = append(c.result.Candidates, candidate)
		byID[v.ID] = item
	}
	candidates := c.result.Candidates
	slices.SortStableFunc(candidates, func(a, b VMCandidate) int { return b.Score - a.Score })
	if len(candidates) == 0 && incompatible {
		u := environmentUnresolved("incompatible", "choose_candidate", "No verified distribution and root disk meet the requested requirements.")
		return selectedRuntimeImage{}, &u, nil
	}
	if len(candidates) == 0 {
		u := environmentUnresolved("blocked", "revalidate", "The selected release changed during matching.")
		return selectedRuntimeImage{}, &u, nil
	}
	if len(candidates) > 1 && candidates[0].Score == candidates[1].Score {
		u := environmentUnresolved("needs_selection", "choose_candidate", "Several eligible images share the highest score. Select a revision explicitly.")
		return selectedRuntimeImage{}, &u, nil
	}
	return byID[candidates[0].ID], nil, nil
}
