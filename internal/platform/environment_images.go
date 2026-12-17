package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type environmentImageRevision struct {
	Metadata             *VMMetadata               `json:"vm_metadata,omitempty"`
	ID                   string                    `json:"template_revision_id"`
	ImageID              string                    `json:"image_id"`
	Number               int                       `json:"revision_number"`
	Artifact             PinnedEnvironmentArtifact `json:"artifact"`
	Platform             EnvironmentPlatform       `json:"platform"`
	DeclaredCapabilities []string                  `json:"declared_capabilities"`
	MeasuredTools        []measuredEnvironmentTool `json:"measured_tools"`
	VerificationState    string                    `json:"verification_state"`
	VerificationIDs      []string                  `json:"verification_artifact_ids"`
	ManifestDigest       string                    `json:"manifest_sha256"`
	CreatedAt            time.Time                 `json:"created_at"`
	VerifiedAt           *time.Time                `json:"verified_at"`
}

type environmentImage struct {
	ID        string                     `json:"image_id"`
	Name      string                     `json:"name"`
	Tags      []string                   `json:"tags"`
	Status    string                     `json:"catalog_status"`
	Revision  string                     `json:"current_template_revision_id"`
	Revisions []environmentImageRevision `json:"revisions"`
	Version   int                        `json:"version"`
}

type environmentImageRecord struct {
	environmentImage
	RevisionData environmentImageRevision
	ProbeID      *string
	ObservedAt   *time.Time
	ExpiresAt    *time.Time
	Runtime      *string
	Identity     *string
	BuildRef     *string
	Marker       *string
	Details      map[string]string
}

type environmentCompute struct {
	CPUCount int
	MemoryMB int
}

func (c environmentCompute) known() bool {
	return c.CPUCount > 0 && c.MemoryMB > 0 && c.CPUCount <= 256 && c.MemoryMB <= 1048576
}

func (c environmentCompute) satisfies(cpus, memory int) bool {
	return c.known() && (cpus == 0 || cpus == c.CPUCount) && (memory == 0 || memory == c.MemoryMB)
}

func (i environmentImageRecord) e2bDefaultCompute() environmentCompute {
	if i.RevisionData.VerificationState != "verified" {
		return environmentCompute{}
	}
	cpus, _ := strconv.Atoi(i.Details["build_default_vcpu"])
	memory, _ := strconv.Atoi(i.Details["build_default_memory_mb"])
	return environmentCompute{CPUCount: cpus, MemoryMB: memory}
}

const imageFields = `i.id,i.name,i.tags,i.status,i.template_revision_id,i.version,
	i.artifact,i.platform,i.declared_capabilities,i.manifest_sha256,i.created_at,
	i.runtime_instance_id,i.provider_identity,i.build_ref,i.marker_sha256,p.id,p.observed_at,p.expires_at,p.outcome,p.platform,p.tools,p.details,coalesce((SELECT revision FROM vm_image_revisions WHERE tenant_id=i.tenant_id AND id=i.template_revision_id),1)`

const imageJoins = ` FROM environment_images i LEFT JOIN LATERAL (
	SELECT id,observed_at,expires_at,outcome,platform,tools,details,factory_revision_id FROM environment_image_probes
	WHERE tenant_id=i.tenant_id AND template_revision_id=i.template_revision_id
	AND runtime_instance_id=i.runtime_instance_id AND provider_identity=i.provider_identity
	AND build_ref=i.build_ref AND marker_sha256=i.marker_sha256
	AND (left(i.template_revision_id,6)<>'vmimg_' OR factory_revision_id IS NOT NULL)
 ORDER BY observed_at DESC,id DESC LIMIT 1) p ON true`

func scanEnvironmentImage(row pgx.Row, catalog bool) (environmentImageRecord, error) {
	var image environmentImageRecord
	r := &image.RevisionData
	var outcome *string
	var observedPlatform *EnvironmentPlatform
	fields := []any{&image.ID, &image.Name, &image.Tags, &image.Status, &image.Revision, &image.Version,
		&r.Artifact, &r.Platform, &r.DeclaredCapabilities, &r.ManifestDigest, &r.CreatedAt, &image.Runtime, &image.Identity,
		&image.BuildRef, &image.Marker, &image.ProbeID, &image.ObservedAt, &image.ExpiresAt, &outcome, &observedPlatform, &r.MeasuredTools, &image.Details, &r.Number}
	var vm *VMImage
	var receipt *runtime.ImageReceipt
	var state *string
	var current *bool
	var proof vmEvidence
	if catalog {
		fields = append(fields, &vm, &receipt, &state, &current, &proof)
	}
	err := row.Scan(fields...)
	if err != nil {
		return image, visibleError(err)
	}
	r.ID, r.ImageID, r.VerificationState = image.Revision, image.ID, "unverified"
	r.VerificationIDs = []string{}
	if r.MeasuredTools == nil {
		r.MeasuredTools = []measuredEnvironmentTool{}
	}
	if image.ProbeID != nil {
		r.VerificationIDs = []string{*image.ProbeID}
		if observedPlatform != nil {
			r.Platform = *observedPlatform
		}
		if image.ExpiresAt.After(time.Now()) {
			r.VerificationState = *outcome
			if *outcome == "verified" {
				r.VerifiedAt = image.ObservedAt
			}
		}
	}
	if vm != nil && state != nil && current != nil && vm.ID == r.ID {
		vm.State, vm.Current = *state, *current
		r.Metadata = vm.metadata(receipt, proof)
		if r.Metadata.Verification != "verified" {
			r.VerificationState = "unverified"
			r.VerifiedAt = nil
		}
	}
	image.Revisions = []environmentImageRevision{*r}
	return image, nil
}

func readEnvironmentImage(ctx context.Context, query queryRow, actor Actor, imageID, revisionID string) (environmentImageRecord, error) {
	return readImage(ctx, query, actor, imageID, revisionID, false)
}
func readImage(ctx context.Context, query queryRow, actor Actor, imageID, revisionID string, catalog bool) (environmentImageRecord, error) {
	fields := imageFields + imageJoins
	if catalog {
		fields = catalogFields
	}
	return scanEnvironmentImage(query.QueryRow(ctx, `SELECT `+fields+
		` WHERE i.tenant_id=$1 AND ($2='' OR i.id=$2) AND ($3='' OR i.template_revision_id=$3) AND `+vmCatalogAccess("$4", "$5"), actor.TenantID, imageID, revisionID, actor.UserID, actor.Role), catalog)
}

func listEnvironmentImages(ctx context.Context, query queryRows, actor Actor, a environmentArgs) (environmentPage[environmentImage], error) {
	limit := a.num("limit", 50)
	items := make([]environmentImage, 0, limit)
	rows, err := query.Query(ctx, `SELECT `+catalogFields+` WHERE i.tenant_id=$1 AND i.id>$2 AND (m.id IS NULL OR m.current_release)
		AND ($3='' OR i.status=$3) AND ($4='' OR COALESCE(i.runtime_instance_id,i.artifact->>'runtime_instance_id')=$4)
		AND ($5='' OR $5=ANY(i.tags)) AND `+vmCatalogAccess("$7", "$8")+` ORDER BY i.id LIMIT $6`, actor.TenantID, a.text("cursor"), a.text("catalog_status"),
		a.text("runtime_instance_id"), a.text("tag"), limit+1, actor.UserID, actor.Role)
	if err != nil {
		return environmentPage[environmentImage]{}, err
	}
	defer rows.Close()
	used := 0
	for rows.Next() {
		record, err := scanEnvironmentImage(rows, true)
		if err != nil {
			return environmentPage[environmentImage]{}, err
		}
		fits, err := fitsImagePage(&used, record.environmentImage)
		if err != nil {
			return environmentPage[environmentImage]{}, err
		}
		items = append(items, record.environmentImage)
		if !fits && len(items) > 1 {
			limit = len(items) - 1
			break
		}
	}
	return environmentPageOf(items, limit, func(item environmentImage) string { return item.ID }), rows.Err()
}

func digestValue(value string) bool {
	return strings.HasPrefix(value, "sha256:") && digestPattern.MatchString(value[7:])
}

func (a PinnedEnvironmentArtifact) valid() bool {
	switch a.Kind {
	case "oci":
		return digestValue(a.ImageDigest) && !strings.ContainsAny(a.ImageRef, "\x00\r\n\t ?#")
	case "firecracker":
		return digestValue(a.KernelDigest) && digestValue(a.RootFSDigest) && digestValue(a.GuestAgentDigest) && validName(a.FirecrackerVersion, 128)
	case "e2b_build":
		return ValidID(a.TemplateID) && ValidID(a.RuntimeInstanceID) && runtime.ValidBuildRef("runisle/template:"+a.BuildID)
	default:
		return false
	}
}

func (s *Service) registerRuntimeImage(ctx context.Context, binding RuntimeBinding) error {
	var tenantExists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenants WHERE id=$1)`, binding.TenantID).Scan(&tenantExists); err != nil {
		return err
	}
	if !tenantExists {
		// 引导命令可先配置服务，再初始化租户。首次探测时也会注册此构建。
		return nil
	}
	_, err := ensureRuntimeImage(ctx, s.pool, binding)
	return err
}

func ensureRuntimeImage(ctx context.Context, query queryRow, binding RuntimeBinding) (bool, error) {
	artifact := binding.CatalogArtifact
	if binding.Provider.Kind() == runtime.E2BKind {
		upstream, build, _ := strings.Cut(binding.BuildRef, ":")
		key := sha256.Sum256([]byte(upstream))
		artifact = PinnedEnvironmentArtifact{Kind: "e2b_build", TemplateID: "e2b-" + hex.EncodeToString(key[:12]),
			BuildID: build, RuntimeInstanceID: binding.InstanceID}
	}
	if artifact.Kind == "" {
		return false, nil
	}
	if !artifact.valid() {
		return false, Invalid("The configured runtime catalog artifact has invalid immutable digests.")
	}
	digest, err := contentDigest([]any{artifact, binding.BuildRef, binding.BuildMarkerSHA256, binding.InstanceID})
	if err != nil {
		return false, err
	}
	var preserved string
	err = query.QueryRow(ctx, `INSERT INTO environment_images AS i(tenant_id,id,template_revision_id,name,artifact,platform,manifest_sha256,
		runtime_instance_id,provider_identity,build_ref,marker_sha256) VALUES($1,$2,$3,$3,$4,'{"os":"unknown","architecture":"amd64"}',$5,$6,$7,$8,$9)
		ON CONFLICT(tenant_id,template_revision_id) DO UPDATE SET name=i.name
		WHERE i.runtime_instance_id=EXCLUDED.runtime_instance_id AND i.provider_identity=EXCLUDED.provider_identity
		AND i.build_ref=EXCLUDED.build_ref AND i.marker_sha256=EXCLUDED.marker_sha256 AND i.artifact=EXCLUDED.artifact
		RETURNING i.id`, binding.TenantID, NewID("image"), binding.TemplateRevisionID, artifact, digest, binding.InstanceID,
		binding.Provider.Fingerprint(), binding.BuildRef, binding.BuildMarkerSHA256).Scan(&preserved)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, conflicts("ARTIFACT_DIFFERENT", "This template revision already belongs to another immutable build.")
	}
	return err == nil, err
}

func (s *Service) registerEnvironmentImage(ctx context.Context, cmd Command, a environmentArgs) (environmentImage, error) {
	artifact, err := environmentDecode[PinnedEnvironmentArtifact](a, "artifact")
	if err != nil || !artifact.valid() || !validName(a.text("name"), 256) {
		return environmentImage{}, Invalid("An immutable image artifact and name are required.")
	}
	if a.text("credential_connection_ref") != "" {
		return environmentImage{}, Unsupported("This catalog does not fetch externally credentialed artifacts.")
	}
	platform, err := environmentDecode[EnvironmentPlatform](a, "platform")
	if err != nil {
		return environmentImage{}, err
	}
	declared, err := environmentDecode[[]string](a, "declared_capabilities")
	if err != nil {
		return environmentImage{}, err
	}
	tags, err := environmentDecode[[]string](a, "tags")
	if err != nil {
		return environmentImage{}, err
	}
	if v := a.int("expected_version"); v != nil && *v != 0 {
		return environmentImage{}, StaleVersion()
	}
	declared, tags = sortedEnvironmentValues(declared), sortedEnvironmentValues(tags)
	return mutate(ctx, s, cmd, "image.catalog.register", []any{a.text("name"), tags, artifact, platform, declared},
		requireAdmin, func(tx pgx.Tx, actor Actor) (environmentImage, error) {
			digest, err := contentDigest([]any{artifact, platform, declared})
			if err != nil {
				return environmentImage{}, err
			}
			id := NewID("image")
			_, err = tx.Exec(ctx, `INSERT INTO environment_images(tenant_id,id,template_revision_id,name,tags,artifact,platform,declared_capabilities,manifest_sha256)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, actor.TenantID, id, NewID("template"), a.text("name"), tags, artifact, platform, declared, digest)
			if err != nil {
				return environmentImage{}, err
			}
			row, err := readEnvironmentImage(ctx, tx, actor, id, "")
			if err != nil {
				return environmentImage{}, err
			}
			return row.environmentImage, record(ctx, tx, cmd, nil, nil, "image.catalog.register", id, "unverified")
		})
}

func sortedEnvironmentValues(values []string) []string {
	values = append([]string{}, values...)
	slices.Sort(values)
	return slices.Compact(values)
}

func (s *Service) setEnvironmentImageStatus(ctx context.Context, cmd Command, a environmentArgs) (environmentImage, error) {
	id, status, version := a.text("image_id"), a.text("catalog_status"), a.num("expected_version", -1)
	return mutate(ctx, s, cmd, "image.catalog.status", []any{id, status, version, a.text("reason")}, requireAdmin,
		func(tx pgx.Tx, actor Actor) (environmentImage, error) {
			current, err := readEnvironmentImage(ctx, tx, actor, id, "")
			if err != nil {
				return environmentImage{}, err
			}
			if strings.HasPrefix(current.Revision, "vmimg_") {
				return environmentImage{}, Forbidden()
			}
			if current.Version != version {
				return environmentImage{}, StaleVersion()
			}
			if status == "enabled" {
				if current.RevisionData.VerificationState != "verified" {
					return environmentImage{}, conflicts("IMAGE_UNVERIFIED", "A current Guest probe is required to publish this image.")
				}
				if err := s.requireImageBinding(ctx, actor.TenantID, current); err != nil {
					return environmentImage{}, err
				}
				if current.ExpiresAt == nil || !current.ExpiresAt.After(time.Now()) {
					return environmentImage{}, conflicts("IMAGE_UNVERIFIED", "The probe expired while verifying runtime ownership.")
				}
			}
			tag, err := tx.Exec(ctx, `UPDATE environment_images SET status=$3,status_reason=$4,version=version+1
				WHERE tenant_id=$1 AND id=$2 AND version=$5`, actor.TenantID, id, status, a.text("reason"), version)
			if err != nil {
				return environmentImage{}, err
			}
			if tag.RowsAffected() != 1 {
				return environmentImage{}, StaleVersion()
			}
			row, err := readEnvironmentImage(ctx, tx, actor, id, "")
			if err != nil {
				return environmentImage{}, err
			}
			return row.environmentImage, record(ctx, tx, cmd, nil, nil, "image.catalog.status", id, status)
		})
}

const environmentProbeTTL = 24 * time.Hour

type imageProbe struct {
	ID         string
	Platform   *EnvironmentPlatform
	Tools      []measuredEnvironmentTool
	Details    map[string]string
	Outcome    string
	ObservedAt time.Time
}

var observedToolVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][0-9A-Za-z.]+)?$`)

type imageToolProbe struct{ name, executable, flag string }

var imageToolProbes = []imageToolProbe{
	{"busybox", "/bin/busybox", ""}, {"go", "/usr/local/go/bin/go", "version"},
	{"go", "/usr/bin/go", "version"}, {"node", "/usr/bin/node", "--version"},
	{"python3", "/usr/local/bin/python3", "--version"}, {"python3", "/usr/bin/python3", "--version"}, {"pnpm", "/usr/bin/pnpm", "--version"},
}

func runImageProbe(ctx context.Context, provider runtime.Provider, ref runtime.Ref, executable string, args ...string) (string, string) {
	tag := NewID("probe")
	dir := "/"
	env := map[string]string{"GOTOOLCHAIN": "local", "LANG": "C"}
	if provider.Kind() == runtime.NativeKind {
		dir = "/workspace"
		// A probe runs before user commands, sometimes against a new workspace.
		// The Guest always mounts sysfs read-only. Keeping probe settings under
		// that mount prevents tool telemetry from writing to the user's HOME.
		const probeHome = "/sys/runisle-probe"
		env["HOME"] = probeHome
		env["XDG_CONFIG_HOME"] = probeHome
		env["XDG_CACHE_HOME"] = probeHome
		env["GOENV"] = "off"
		env["GOWORK"] = "off"
	}
	exit, err := provider.Exec(ctx, ref, runtime.Command{Executable: executable, Args: args, Directory: dir,
		Env: env, Timeout: time.Second, Tag: tag})
	line, _, _ := strings.Cut(strings.TrimSpace(exit.Stdout), "\n")
	if err != nil || exit.Code != 0 || exit.Truncated || len(line) > 2048 {
		return "", ""
	}
	return line, tag
}

func observeImageTool(ctx context.Context, provider runtime.Provider, ref runtime.Ref, spec imageToolProbe) (string, string) {
	var args []string
	if spec.flag != "" {
		args = []string{spec.flag}
	}
	out, tag := runImageProbe(ctx, provider, ref, spec.executable, args...)
	return parseImageToolVersion(spec.name, out), tag
}

func parseImageToolVersion(tool, output string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	fields := strings.Fields(line)
	var version string
	switch tool {
	case "go":
		if len(fields) == 4 && fields[0] == "go" && fields[1] == "version" && strings.HasPrefix(fields[2], "go") {
			version = strings.TrimPrefix(fields[2], "go")
		}
	case "python3":
		if len(fields) == 2 && fields[0] == "Python" {
			version = fields[1]
		}
	case "busybox":
		if len(fields) > 1 && fields[0] == "BusyBox" {
			version = strings.TrimPrefix(fields[1], "v")
		}
	case "node", "pnpm":
		if len(fields) == 1 {
			version = strings.TrimPrefix(fields[0], "v")
		}
	}
	if !observedToolVersion.MatchString(version) {
		return ""
	}
	return version
}

func observePlannedTools(ctx context.Context, provider runtime.Provider, ref runtime.Ref, plan environmentPlanRecord) ([]measuredEnvironmentTool, *Error) {
	tools := make([]measuredEnvironmentTool, 0, len(plan.Tools))
	for _, expected := range plan.Tools {
		index := slices.IndexFunc(imageToolProbes, func(probe imageToolProbe) bool {
			return probe.name == expected.Name && probe.executable == expected.Executable
		})
		if index < 0 {
			return tools, conflicts("GUEST_TOOL_MISMATCH", "The plan references a tool without an approved probe.")
		}
		version, tag := observeImageTool(ctx, provider, ref, imageToolProbes[index])
		if version != "" {
			observed := expected
			observed.Version = version
			tools = append(tools, measuredEnvironmentTool{selectedEnvironmentTool: observed, ProbeID: tag, Observed: time.Now().UTC()})
		}
		if version != expected.Version {
			return tools, conflicts("GUEST_TOOL_MISMATCH", "A selected Guest tool no longer matches the fixed plan.")
		}
	}
	return tools, nil
}

func activateEnvironmentTool(input GuestAction, plan environmentPlanRecord) (GuestAction, error) {
	if plan.Constraints.WorkingDirectory != "" && input.WorkingDir != plan.Constraints.WorkingDirectory {
		return input, conflicts("GUEST_WORKDIR_MISMATCH", "The execution directory differs from the fixed profile.")
	}
	var goBin string
	for _, tool := range plan.Tools {
		if input.Executable != tool.Executable && strings.HasSuffix(input.Executable, "/"+tool.Name) {
			return input, conflicts("GUEST_TOOL_MISMATCH", "Use the executable path selected by the plan.")
		}
		if tool.Name == "go" {
			goBin = path.Dir(tool.Executable)
		}
	}
	if goBin != "" {
		const defaultGuestPath = "/usr/local/bin:/usr/bin:/bin"
		variables := make(map[string]string, len(input.Environment)+3)
		maps.Copy(variables, input.Environment)
		searchPath, supplied := variables["PATH"]
		if !supplied {
			searchPath = defaultGuestPath
		}
		dirs := []string{goBin}
		for dir := range strings.SplitSeq(searchPath, ":") {
			if dir != "" && dir != goBin {
				dirs = append(dirs, dir)
			}
		}
		variables["PATH"] = strings.Join(dirs, ":")
		// 由所选 Go 程序根据实际安装位置解析 GOROOT，兼容指向安装目录的软链接。
		variables["GOROOT"] = ""
		variables["GOTOOLCHAIN"] = "local"
		input.Environment = variables
	}
	return input, nil
}

func probeRuntimeImage(ctx context.Context, provider runtime.Provider, ref runtime.Ref, marker string) imageProbe {
	probe := imageProbe{ID: NewID("probe"), Tools: []measuredEnvironmentTool{}, Details: map[string]string{},
		Outcome: "unverified", ObservedAt: time.Now().UTC()}
	arch, _ := runImageProbe(ctx, provider, ref, "/usr/bin/uname", "-m")
	if arch == "" {
		arch, _ = runImageProbe(ctx, provider, ref, "/bin/busybox", "uname", "-m")
	}
	switch arch {
	case "x86_64":
		arch = "amd64"
	case "aarch64":
		arch = "arm64"
	}
	if arch != "amd64" && arch != "arm64" {
		return probe
	}
	probe.Platform = &EnvironmentPlatform{OS: "linux", Architecture: arch}
	observedDefaults := map[string]string{}
	for _, spec := range imageToolProbes {
		version, tag := observeImageTool(ctx, provider, ref, spec)
		if version == "" {
			continue
		}
		// Probe the Guest account's actual PATH once per tool. Unavailable or
		// ambiguous lookup never promotes an installed path to a default.
		if _, ok := observedDefaults[spec.name]; !ok {
			var resolved, lookupID string
			if provider.Kind() == runtime.NativeKind {
				resolved, lookupID = runImageProbe(ctx, provider, ref, "/bin/busybox", "which", spec.name)
			} else {
				resolved, lookupID = runImageProbe(ctx, provider, ref, "/usr/bin/which", spec.name)
				if resolved == "" {
					resolved, lookupID = runImageProbe(ctx, provider, ref, "/bin/busybox", "which", spec.name)
				}
				// Merged /usr distributions can expose the same executable
				// through /bin and /usr/bin. Do not equate them without proof.
				if spec.name == "busybox" && resolved == "/usr/bin/busybox" {
					actual, _ := runImageProbe(ctx, provider, ref, "/usr/bin/readlink", "-f", spec.executable)
					if actual == resolved {
						resolved = spec.executable
					}
				}
			}
			observedDefaults[spec.name] = resolved
			if lookupID != "" {
				probe.Details["default_lookup_"+spec.name] = lookupID
			}
		}
		active := observedDefaults[spec.name] == spec.executable
		if active {
			probe.Details["default_path_"+spec.name] = spec.executable
		}
		probe.Tools = append(probe.Tools, measuredEnvironmentTool{
			Default:                 active,
			selectedEnvironmentTool: selectedEnvironmentTool{Name: spec.name, Version: version, Executable: spec.executable, ProbeArtifact: probe.ID},
			ProbeID:                 tag, Observed: probe.ObservedAt,
		})
		probe.Details[spec.executable] = version
	}
	probeToolCombinations(ctx, provider, ref, &probe)
	probe.Details["build_marker_sha256"] = marker
	probe.Outcome = "verified"
	return probe
}

func (s *Service) saveRuntimeImageProbe(ctx context.Context, tx pgx.Tx, job *claim, b sandboxRecord, probe imageProbe, observed runtime.Instance) error {
	config := s.configuredRuntime(job.Command.Actor.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID)
	if config == nil || config.BuildRef != b.BuildRef || config.BuildMarkerSHA256 != b.MarkerSHA256 ||
		config.Provider.Fingerprint() != b.ProviderIdentity {
		return nil
	}
	available, err := ensureRuntimeImage(ctx, tx, *config)
	if err != nil || !available {
		return err
	}
	compute := environmentCompute{CPUCount: observed.CPUCount, MemoryMB: observed.MemoryMB}
	if b.ProviderKind == runtime.E2BKind && probe.Outcome == "verified" && compute.known() {
		if err := saveE2BBuildCompute(ctx, tx, job, b, observed, &probe); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO environment_image_probes(tenant_id,template_revision_id,id,runtime_instance_id,provider_identity,
		build_ref,marker_sha256,sandbox_id,operation_id,platform,tools,details,outcome,observed_at,expires_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) ON CONFLICT DO NOTHING`,
		job.Command.Actor.TenantID, b.TemplateRevisionID, probe.ID, b.RuntimeInstanceID, b.ProviderIdentity, b.BuildRef, b.MarkerSHA256,
		b.ID, job.ID, probe.Platform, probe.Tools, probe.Details, probe.Outcome, probe.ObservedAt, probe.ObservedAt.Add(environmentProbeTTL))
	return err
}

func saveE2BBuildCompute(ctx context.Context, tx pgx.Tx, job *claim, b sandboxRecord, observed runtime.Instance, probe *imageProbe) error {
	var defaults bool
	err := tx.QueryRow(ctx, `SELECT COALESCE((payload->>'e2b_build_defaults')::boolean,false)
		FROM operations WHERE tenant_id=$1 AND id=$2 AND resource_id=$3 AND kind='sandbox.create'`,
		job.Command.Actor.TenantID, strings.Replace(b.CreationKey, "-", "_", 1), b.ID).Scan(&defaults)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !defaults {
		image, err := readEnvironmentImage(ctx, tx, job.Command.Actor, "", b.TemplateRevisionID)
		if err != nil {
			return err
		}
		defaults = image.e2bDefaultCompute().satisfies(observed.CPUCount, observed.MemoryMB)
	}
	if defaults {
		probe.Details["build_default_vcpu"] = strconv.Itoa(observed.CPUCount)
		probe.Details["build_default_memory_mb"] = strconv.Itoa(observed.MemoryMB)
	}
	return nil
}
