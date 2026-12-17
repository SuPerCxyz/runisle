package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const environmentDetectorVersion = "runisle-static/1"

type environmentAnalysis struct {
	ID           string                       `json:"analysis_id"`
	ProjectID    string                       `json:"project_id"`
	RevisionID   string                       `json:"project_revision_manifest_id"`
	Context      EnvironmentContext           `json:"environment_context"`
	Fingerprint  string                       `json:"dependency_fingerprint"`
	Detector     string                       `json:"detector_version"`
	Requirements []EnvironmentToolRequirement `json:"tool_requirements"`
	Evidence     []environmentEvidence        `json:"evidence"`
	Uncertainty  []string                     `json:"uncertainties"`
	CreatedAt    time.Time                    `json:"created_at"`
}

func (s *Service) computeEnvironmentAnalysis(ctx context.Context, query queryRow, actor Actor, project, revisionID string,
	intent EnvironmentContext, workspace *workspaceRecord) (environmentAnalysis, error) {
	result := environmentAnalysis{ProjectID: project, RevisionID: revisionID, Context: intent, Detector: environmentDetectorVersion,
		Requirements: []EnvironmentToolRequirement{}, Evidence: []environmentEvidence{}, Uncertainty: []string{}, CreatedAt: time.Now().UTC()}
	if !intent.valid() {
		return result, Invalid("Invalid environment context.")
	}
	revision, err := readRevision(ctx, query, actor.TenantID, project, revisionID)
	if sessionNotFound(err) {
		return result, conflicts("REVISION_MISSING", "The fixed project revision is unavailable.")
	}
	if err != nil {
		return result, err
	}
	var mount string
	if intent.Scope.Kind != "project" {
		for _, item := range revision.Items {
			if item.InputID() == intent.Scope.SourceID {
				mount = item.MountPath
				break
			}
		}
		if mount == "" {
			return result, NotFound()
		}
	}
	var files []File
	if workspace != nil {
		if workspace.ProjectID != project || workspace.BaseRevisionID != revisionID {
			return result, NotFound()
		}
		files = workspace.Files
	} else {
		files, err = projectFiles(ctx, query, actor.TenantID, revision)
		if err != nil {
			return result, err
		}
	}
	type dependencyInput struct{ Path, Digest, Link string }
	inputs := make([]dependencyInput, 0)
	fixedPath := intent.Scope.Path == ""
	if !fixedPath {
		base := path.Join(mount, intent.Scope.Path) + "/"
		sourceFiles, err := projectFiles(ctx, query, actor.TenantID, revision)
		if err != nil {
			return result, err
		}
		fixedPath = slices.ContainsFunc(sourceFiles, func(file File) bool { return strings.HasPrefix(file.Path, base) })
	}
	if !fixedPath {
		return result, NotFound()
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		name := file.Path
		if mount != "" && mount != "." {
			relative, within := strings.CutPrefix(name, mount+"/")
			if !within {
				continue
			}
			name = relative
		}
		if intent.Scope.Path != "" && !strings.HasPrefix(name, intent.Scope.Path+"/") {
			// 只继承祖先目录的环境文件，例如服务下的 workspace 通用锁文件。
			parent := path.Dir(name)
			if parent != "." && parent != intent.Scope.Path && !strings.HasPrefix(intent.Scope.Path, parent+"/") {
				continue
			}
		}
		kind := environmentFileKind(name)
		if kind == "" {
			continue
		}
		inputs = append(inputs, dependencyInput{name, file.SHA256, file.LinkTarget})
		if len(inputs) > 256 {
			return result, Unsupported("The selected scope has too many environment files. Choose a narrower source or path.")
		}
		source := intent.Scope.SourceID
		if source == "" {
			for _, item := range revision.Items {
				if item.MountPath == "." || strings.HasPrefix(file.Path, item.MountPath+"/") {
					source = item.InputID()
					break
				}
			}
		}
		if len(result.Evidence) < 100 {
			result.Evidence = append(result.Evidence, environmentEvidence{SourceType: kind, SourceID: source,
				Path: file.Path, Digest: file.SHA256, Summary: "Static dependency or environment configuration."})
		}
		if file.LinkTarget != "" {
			result.Uncertainty = append(result.Uncertainty, "An environment file is a symbolic link: "+file.Path)
			continue
		}
		requirements, uncertain, err := s.readEnvironmentRequirements(ctx, actor.TenantID, file)
		if err != nil {
			return result, err
		}
		result.Requirements = append(result.Requirements, requirements...)
		if uncertain != "" {
			result.Uncertainty = append(result.Uncertainty, uncertain)
		}
	}
	slices.SortFunc(inputs, func(a, b dependencyInput) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(result.Requirements, func(a, b EnvironmentToolRequirement) int {
		return strings.Compare(a.Name+"\x00"+a.VersionConstraint, b.Name+"\x00"+b.VersionConstraint)
	})
	result.Requirements = slices.Compact(result.Requirements)
	if len(result.Requirements) > 100 || len(result.Uncertainty) > 100 {
		return result, Unsupported("The selected scope has too many unresolved environment requirements.")
	}
	result.Fingerprint, err = contentDigest([]any{result.Detector, intent.Scope, inputs, result.Requirements})
	return result, err
}

func environmentFileKind(name string) string {
	base := path.Base(name)
	switch base {
	case "go.sum", "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock", "uv.lock", "poetry.lock", "Pipfile.lock":
		return "lockfile"
	case "go.mod", "go.work", "package.json", "pyproject.toml", "Pipfile", ".go-version", ".node-version", ".nvmrc", ".python-version", ".tool-versions":
		return "project_config"
	case "devcontainer.json", "Dockerfile", "playwright.config.ts", "playwright.config.js":
		return "project_config"
	}
	if strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt") ||
		strings.HasPrefix(name, ".github/workflows/") && (strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")) {
		return "project_config"
	}
	return ""
}

var exactEnvironmentVersion = regexp.MustCompile(`^v?[0-9]+(?:\.[0-9]+){0,2}$`)
var pythonRequires = regexp.MustCompile(`(?m)^\s*requires-python\s*=\s*["']([^"']+)["']`)

func (s *Service) readEnvironmentRequirements(ctx context.Context, tenant string, file File) ([]EnvironmentToolRequirement, string, error) {
	name := path.Base(file.Path)
	switch name {
	case "go.mod", "go.work", "package.json", ".go-version", ".node-version", ".nvmrc", ".python-version", ".tool-versions", "pyproject.toml":
	default:
		return nil, "", nil
	}
	if file.Size > 256<<10 {
		return nil, "A version declaration exceeds the static analysis limit: " + file.Path, nil
	}
	store, err := s.objectStore()
	if err != nil {
		return nil, "", err
	}
	var data bytes.Buffer
	if err := store.readFile(ctx, tenant, file, &data); err != nil {
		if errors.Is(err, errObjectUnavailable) {
			return nil, "", conflicts("NEEDS_SYNC", "An environment input must be uploaded again.")
		}
		return nil, "", err
	}
	var result []EnvironmentToolRequirement
	add := func(tool, constraint, purpose string) {
		if len(constraint) > 0 && len(constraint) <= 256 {
			result = append(result, EnvironmentToolRequirement{Name: tool, VersionConstraint: constraint, Required: true, Purpose: purpose})
		}
	}
	switch name {
	case "go.mod", "go.work":
		var minimum, toolchain string
		for _, line := range strings.Split(data.String(), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			if fields[0] == "go" && exactEnvironmentVersion.MatchString(fields[1]) {
				minimum = fields[1]
			}
			if fields[0] == "toolchain" && strings.HasPrefix(fields[1], "go") {
				toolchain = strings.TrimPrefix(fields[1], "go")
			}
		}
		if toolchain != "" && !exactEnvironmentVersion.MatchString(toolchain) {
			return nil, "Unsupported Go toolchain declaration: " + file.Path, nil
		}
		if minimum != "" {
			add("go", ">="+minimum, "compiler")
		}
		if toolchain != "" {
			add("go", ">="+toolchain, "compiler")
		}
	case "package.json":
		var pkg struct {
			Engines        map[string]string `json:"engines"`
			PackageManager string            `json:"packageManager"`
		}
		if err := json.Unmarshal(data.Bytes(), &pkg); err != nil {
			return nil, "Could not read package version requirements: " + file.Path, nil
		}
		add("node", pkg.Engines["node"], "runtime")
		if tool, version, ok := strings.Cut(pkg.PackageManager, "@"); ok && (tool == "npm" || tool == "pnpm" || tool == "yarn") {
			add(tool, version, "package_manager")
		}
	case "pyproject.toml":
		if py := pythonRequires.FindStringSubmatch(data.String()); len(py) == 2 {
			add("python3", py[1], "runtime")
		}
	case ".tool-versions":
		for _, line := range strings.Split(data.String(), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			switch fields[0] {
			case "nodejs":
				add("node", fields[1], "runtime")
			case "python":
				add("python3", fields[1], "runtime")
			case "golang", "go":
				add("go", fields[1], "compiler")
			}
		}
	default:
		tool := map[string]string{".go-version": "go", ".node-version": "node", ".nvmrc": "node", ".python-version": "python3"}[name]
		add(tool, strings.TrimSpace(data.String()), "runtime")
	}
	return result, "", nil
}

func (s *Service) analyzeEnvironment(ctx context.Context, cmd Command, a environmentArgs) (environmentAnalysis, error) {
	intent, err := environmentDecode[EnvironmentContext](a, "environment_context")
	if err != nil {
		return environmentAnalysis{}, err
	}
	project, revision := a.text("project_id"), a.text("project_revision_manifest_id")
	return mutate(ctx, s, cmd, "environment.analyze", a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		if err := sessionWriter(tx, actor); err != nil {
			return err
		}
		return readEnvironmentProject(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (environmentAnalysis, error) {
		var workspace *workspaceRecord
		if version := a.int("expected_version"); version != nil {
			var current int
			if err := tx.QueryRow(ctx, `SELECT version FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project).Scan(&current); err != nil {
				return environmentAnalysis{}, err
			}
			if current != *version {
				return environmentAnalysis{}, StaleVersion()
			}
		}
		var generation *int
		var workspaceID *string
		if id := a.text("workspace_id"); id != "" {
			w, err := readWorkspace(ctx, tx, actor, id, true)
			if err != nil {
				return environmentAnalysis{}, err
			}
			if w.CurrentGeneration != a.num("expected_workspace_generation", -1) {
				return environmentAnalysis{}, StaleVersion()
			}
			workspace, generation, workspaceID = &w, &w.CurrentGeneration, &w.ID
		}
		result, err := s.computeEnvironmentAnalysis(ctx, tx, actor, project, revision, intent, workspace)
		if err != nil {
			return environmentAnalysis{}, err
		}
		result.ID = NewID("analysis")
		if _, err := tx.Exec(ctx, `INSERT INTO environment_analyses(tenant_id,project_id,id,workspace_id,workspace_generation,result)
			VALUES($1,$2,$3,$4,$5,$6)`, actor.TenantID, project, result.ID, workspaceID, generation, result); err != nil {
			return environmentAnalysis{}, err
		}
		return result, record(ctx, tx, cmd, &project, nil, "environment.analyze", result.ID, "analyzed")
	})
}
