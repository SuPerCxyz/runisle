package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const maxKnowledgeInput = 24 << 20
const maxKnowledgeFile = 128 << 10
const maxKnowledgeEntries = 16000
const maxKnowledgeExcerpt = 4096

// Check all input bytes before selecting lines or extracting symbols, including
// split header values, shell/JSON assignments and credentials in URLs.
var secretKnowledgeText = regexp.MustCompile(`(?i)(?:` +
	`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|runisle_[a-z0-9_-]{16,}|gh[pousr]_[a-z0-9]{24,}|github_pat_[a-z0-9_]{24,}|AKIA[A-Z0-9]{16}` +
	`|(?:[a-z][a-z0-9+.-]*://)[^/@\s]+@|\b(?:bearer|basic)\s+[a-z0-9_+/=.-]{6,}` +
	`|(?:token|secret|api[_-]?key|password|passwd|credential|authorization|cookie|private[_-]?key|密码|密钥|令牌)["'\\\s]*(?:[:=]|%3[ad])` +
	`|--(?:token|password|api-key)\s+\S+)`)

func (s *Service) knowledgeInputs(ctx context.Context, tx pgx.Tx, actor Actor, scope knowledgeScope, kinds []string) ([]KnowledgeEntry, error) {
	revision, err := readRevision(ctx, tx, actor.TenantID, scope.project, scope.revision)
	if err != nil {
		return nil, err
	}
	if scope.source != "" && !slices.ContainsFunc(revision.Items, func(item RevisionItem) bool { return item.InputID() == scope.source }) {
		return nil, NotFound()
	}
	files, err := s.knowledgeFiles(ctx, tx, actor, scope, revision)
	if err != nil {
		return nil, err
	}
	store, err := s.objectStore()
	if err != nil {
		return nil, err
	}
	entries := []KnowledgeEntry{}
	var read int64
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		source, sourceRevision := knowledgeSource(revision, scope, file.Path)
		if scope.source != "" && scope.source != source {
			continue
		}
		kind, plain, symbols := knowledgeClassification(file.Path, kinds)
		if !knowledgePathAllowed(file.Path) || file.LinkTarget != "" || file.Size > maxKnowledgeFile || (!plain && !symbols) {
			continue
		}
		read += file.Size
		if read > maxKnowledgeInput {
			return nil, conflicts("INDEX_LIMIT_EXCEEDED", "Select a smaller versioned project source to index.")
		}
		var data bytes.Buffer
		if err := store.readFile(ctx, actor.TenantID, file, &data); err != nil {
			return nil, err
		}
		if content := data.Bytes(); !utf8.Valid(content) || bytes.ContainsRune(content, 0) || secretKnowledgeText.Match(content) {
			continue
		}
		base := KnowledgeEntry{SourceID: source, SourceRevision: sourceRevision, Path: file.Path, Digest: file.SHA256, Kind: kind}
		if plain {
			entries = append(entries, knowledgeTextEntries(base, data.String())...)
		}
		if symbols {
			entries = append(entries, knowledgeGoSymbols(base, data.Bytes())...)
		}
		if len(entries) > maxKnowledgeEntries {
			return nil, conflicts("INDEX_LIMIT_EXCEEDED", "Select a smaller versioned project source to index.")
		}
	}
	if scope.source == "" && scope.workspace == "" && slices.Contains(kinds, "task_records") {
		history, err := indexedTaskAndTestHistory(ctx, tx, actor, scope)
		if err != nil {
			return nil, err
		}
		if len(entries)+len(history) > maxKnowledgeEntries {
			return nil, conflicts("INDEX_LIMIT_EXCEEDED", "Split the requested index kinds.")
		}
		entries = append(entries, history...)
	}
	return entries, nil
}

func (s *Service) knowledgeFiles(ctx context.Context, tx pgx.Tx, actor Actor, scope knowledgeScope, revision ProjectRevision) ([]File, error) {
	var files []File
	if scope.workspace != "" {
		workspace, err := readWorkspace(ctx, tx, actor, scope.workspace, false)
		if err != nil {
			return nil, err
		}
		if workspace.ProjectID != scope.project || workspace.BaseRevisionID != scope.revision {
			return nil, NotFound()
		}
		saved, err := readCheckpoint(ctx, tx, actor, workspace, scope.checkpoint)
		if err != nil {
			return nil, err
		}
		digest, err := contentDigest(saved.Files)
		if err != nil {
			return nil, err
		}
		if saved.BaseRevisionID != scope.revision || digest != saved.ManifestDigest {
			return nil, errSnapshotDigest
		}
		files = saved.Files
	} else {
		var err error
		files, err = projectFiles(ctx, tx, actor.TenantID, revision)
		if err != nil {
			return nil, err
		}
	}
	if err := verifyManifestReferences(ctx, tx, actor.TenantID, scope.project, files); err != nil {
		return nil, err
	}
	return files, nil
}

func knowledgeSource(revision ProjectRevision, scope knowledgeScope, name string) (string, string) {
	for _, item := range revision.Items {
		if item.MountPath == "." || strings.HasPrefix(name, item.MountPath+"/") || name == item.MountPath {
			return item.InputID(), item.RevisionID
		}
	}
	if scope.workspace != "" {
		return scope.workspace, scope.checkpoint
	}
	return revision.ProjectID, revision.ID
}

func knowledgePathAllowed(name string) bool {
	if !allowedGitPath(name) || secretKnowledgeText.MatchString(name) {
		return false
	}
	for part := range strings.SplitSeq(strings.ToLower(name), "/") {
		switch part {
		case ".git", ".yarn", ".pnpm-store", ".pytest_cache", ".gradle", ".m2", ".terraform", ".venv", "venv", ".next", "coverage",
			"node_modules", "dist", "vendor", "target", "build", ".cache", "__pycache__", ".kube", ".docker",
			"auth.json", "kubeconfig", "secrets", "credentials", "storage-state.json", "storage_state.json", "cookies.json":
			return false
		}
		root, _, _ := strings.Cut(part, ".")
		switch root {
		case "secrets", "credentials", "cookies", "kubeconfig", "id_rsa", "id_ed25519", "private-key", "private_key":
			return false
		}
	}
	return true
}

func knowledgeClassification(name string, kinds []string) (kind string, plain, symbols bool) {
	base := path.Base(name)
	ext := strings.ToLower(path.Ext(base))
	role := environmentFileKind(name)
	switch {
	case role == "lockfile" || role == "project_config" || base == "requirements.txt":
		return "dependency_manifest", slices.Contains(kinds, "dependencies"), false
	case ext == ".md" || ext == ".txt" || ext == ".rst" || ext == ".adoc":
		return "documentation", slices.Contains(kinds, "documents") || slices.Contains(kinds, "text"), false
	case slices.Contains([]string{".go", ".rs", ".py", ".ts", ".tsx", ".js", ".jsx", ".java", ".kt", ".rb", ".c", ".h", ".cpp",
		".cs", ".swift", ".sh", ".sql", ".yaml", ".yml", ".json", ".toml", ".html", ".css", ".xml"}, ext):
		return "source_code", slices.Contains(kinds, "text"), ext == ".go" && slices.Contains(kinds, "symbols")
	default:
		return "", false, false
	}
}

func knowledgeTextEntries(base KnowledgeEntry, text string) []KnowledgeEntry {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	entries := []KnowledgeEntry{}
	for start := 0; start < len(lines); {
		end := start
		var excerpt strings.Builder
		for end < len(lines) && end-start < 24 && (end == start || excerpt.Len()+len(lines[end])+1 <= maxKnowledgeExcerpt) {
			if end > start {
				excerpt.WriteByte('\n')
			}
			excerpt.WriteString(knowledgePrefix(lines[end], maxKnowledgeExcerpt))
			end++
		}
		value := excerpt.String()
		if strings.TrimSpace(value) != "" {
			base.ID, base.LineStart, base.LineEnd, base.Excerpt = NewID("entry"), start+1, end, value
			entries = append(entries, base)
		}
		start = end
	}
	return entries
}

func knowledgePrefix(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	for !utf8.RuneStart(value[maxBytes]) {
		maxBytes--
	}
	return value[:maxBytes]
}

func knowledgeGoSymbols(base KnowledgeEntry, raw []byte) []KnowledgeEntry {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, base.Path, raw, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	entries := []KnowledgeEntry{}
	for _, decl := range file.Decls {
		var names []string
		switch v := decl.(type) {
		case *ast.FuncDecl:
			names = append(names, v.Name.Name)
		case *ast.GenDecl:
			for _, spec := range v.Specs {
				switch item := spec.(type) {
				case *ast.TypeSpec:
					names = append(names, item.Name.Name)
				case *ast.ValueSpec:
					for _, name := range item.Names {
						names = append(names, name.Name)
					}
				}
			}
		}
		if len(names) == 0 {
			continue
		}
		base.ID, base.Kind = NewID("entry"), "source_code"
		base.LineStart, base.LineEnd = files.PositionFor(decl.Pos(), false).Line, files.PositionFor(decl.End(), false).Line
		base.Excerpt = knowledgePrefix(strings.Join(names, ", "), maxKnowledgeExcerpt)
		entries = append(entries, base)
	}
	return entries
}

func indexedTaskAndTestHistory(ctx context.Context, query queryRows, actor Actor, scope knowledgeScope) ([]KnowledgeEntry, error) {
	rows, err := query.Query(ctx, `SELECT id,version,state,goal,'task_record' FROM agent_tasks
		WHERE tenant_id=$1 AND project_id=$2 AND base_revision_id=$3 AND owner_id=$4
		UNION ALL
		SELECT r.id,(r.result->>'version')::int,r.state,
			concat('outcome=',r.result->>'outcome',' required_passed=',r.result#>>'{summary,required_passed}',
				' required_total=',r.result#>>'{summary,required_total}',' required_failed=',r.result#>>'{summary,required_failed}'),
			'test_result' FROM test_runs r
		JOIN test_matrix_previews p ON (r.tenant_id,r.project_id,r.preview_id)=(p.tenant_id,p.project_id,p.id)
		WHERE r.tenant_id=$1 AND r.project_id=$2 AND p.project_revision_id=$3
		ORDER BY id LIMIT 1001`, actor.TenantID, scope.project, scope.revision, actor.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KnowledgeEntry{}
	for rows.Next() {
		var id, name, state, kind string
		var version int
		if err := rows.Scan(&id, &version, &state, &name, &kind); err != nil {
			return nil, err
		}
		if len(out) >= 1000 {
			return nil, conflicts("INDEX_LIMIT_EXCEEDED", "This revision has too many task and test records.")
		}
		if secretKnowledgeText.MatchString(name) {
			name = ""
		}
		digest := sha256.Sum256([]byte(state + "\n" + name))
		out = append(out, KnowledgeEntry{ID: NewID("entry"), SourceID: id, SourceRevision: fmt.Sprintf("version-%d", version),
			Path: kind + "/" + id, Digest: hex.EncodeToString(digest[:]), Kind: kind,
			LineStart: 1, LineEnd: 1, Excerpt: knowledgePrefix(state+" "+name, maxKnowledgeExcerpt)})
	}
	return out, rows.Err()
}
