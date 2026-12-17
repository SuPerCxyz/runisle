package platform

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
)

type gitRepack struct {
	file    io.ReaderAt
	writer  *archiveWriter
	width   int
	objects map[string]gitPackedObject
	entries map[string]gitPackEntry
}

func loadGitRepack(ctx context.Context, input GitRepositoryRevision, store *objectAccess, actor Actor, archive archiveReservation) (*gitRepack, error) {
	digest, err := contentDigest(input.Archive)
	if err != nil || digest != input.Digest || input.Archive.validate() != nil || !input.pack.valid() || input.pack.Path != "objects.pack" || input.pack.LinkTarget != "" ||
		input.pack.Size != input.Archive.PackSize || input.pack.SHA256 != input.Archive.PackDigest {
		return nil, errSnapshotDigest
	}
	pack := &gitRepack{file: archive.file, writer: &archiveWriter{destination: archive.file, limit: archive.limit},
		width: gitObjectLength(input.Archive.ObjectFormat), objects: make(map[string]gitPackedObject), entries: make(map[string]gitPackEntry)}
	if err := store.readFile(ctx, actor.TenantID, input.pack, pack.writer); err != nil {
		return nil, gitArchiveError(err)
	}
	_, err = inspectGitObjects(ctx, io.NewSectionReader(pack.file, 0, input.pack.Size), input.Archive, func(entry gitPackEntry, value gitPackedObject) {
		pack.entries[entry.OID], pack.objects[entry.OID] = entry, value
	})
	return pack, err
}

func (p *gitRepack) stageObject(ctx context.Context, kind byte, size int64, source io.Reader, edges []gitTreeEdge) (string, error) {
	if size < 0 || size > maxGitObjectBytes || (kind == 2 && size > maxGitTreeBytes) {
		return "", Invalid("The selected Git object is too large.")
	}
	start := p.writer.size
	value, object := size, byte(size&15)|(kind<<4)
	value >>= 4
	var header []byte
	for value != 0 {
		header = append(header, object|128)
		object = byte(value & 127)
		value >>= 7
	}
	header = append(header, object)
	if _, err := p.writer.Write(header); err != nil {
		return "", err
	}
	digest := newGitHash(p.width)
	fmt.Fprintf(digest, "%s %d\x00", []string{"", "commit", "tree", "blob"}[kind], size)
	compressed := zlib.NewWriter(p.writer)
	_, err := io.CopyN(io.MultiWriter(compressed, digest), contextReader{ctx, source}, size)
	if err := errors.Join(err, compressed.Close()); err != nil {
		return "", err
	}
	oid := hex.EncodeToString(digest.Sum(nil))
	if _, found := p.entries[oid]; !found {
		p.entries[oid] = gitPackEntry{OID: oid, Kind: kind, Start: start, End: p.writer.size}
		p.objects[oid] = gitPackedObject{kind: kind, edges: edges}
	}
	return oid, nil
}

func (p *gitRepack) stageData(ctx context.Context, kind byte, data []byte, edges []gitTreeEdge) (string, error) {
	return p.stageObject(ctx, kind, int64(len(data)), bytes.NewReader(data), edges)
}

func (p *gitRepack) stageTree(ctx context.Context, current map[string]GitIndexEntry) (string, error) {
	tree := gitTreeEntries{files: make(map[string]GitIndexEntry), dirs: make(map[string]*gitTreeEntries)}
	for name, entry := range current {
		if !allowedGitPath(name) || entry.Stage != 0 {
			return "", errInvalidGitArchive
		}
		node := &tree
		parts := strings.Split(name, "/")
		if len(parts) > 128 {
			return "", Invalid("The selected Git tree exceeds the supported depth.")
		}
		for _, dir := range parts[:len(parts)-1] {
			if _, occupied := node.files[dir]; occupied {
				return "", conflicts("GIT_PATH_CONFLICT", "A selected Git path collides with a file.")
			}
			if node.dirs[dir] == nil {
				node.dirs[dir] = &gitTreeEntries{files: make(map[string]GitIndexEntry), dirs: make(map[string]*gitTreeEntries)}
			}
			node = node.dirs[dir]
		}
		leaf := parts[len(parts)-1]
		if node.dirs[leaf] != nil {
			return "", conflicts("GIT_PATH_CONFLICT", "A selected Git path collides with a directory.")
		}
		node.files[leaf] = entry
	}
	return p.stageTreeEntries(ctx, &tree)
}

type gitTreeEntries struct {
	files map[string]GitIndexEntry
	dirs  map[string]*gitTreeEntries
}

func (p *gitRepack) stageTreeEntries(ctx context.Context, tree *gitTreeEntries) (string, error) {
	edges := make([]gitTreeEdge, 0, len(tree.files)+len(tree.dirs))
	for name, file := range tree.files {
		edges = append(edges, gitTreeEdge{oid: file.OID, kind: 3, name: name, mode: file.Mode})
	}
	for name, dir := range tree.dirs {
		oid, err := p.stageTreeEntries(ctx, dir)
		if err != nil {
			return "", err
		}
		edges = append(edges, gitTreeEdge{oid: oid, kind: 2, name: name, mode: "40000"})
	}
	key := func(edge gitTreeEdge) string {
		if edge.kind == 2 {
			return edge.name + "/"
		}
		return edge.name
	}
	slices.SortFunc(edges, func(a, b gitTreeEdge) int { return strings.Compare(key(a), key(b)) })
	var data []byte
	for _, edge := range edges {
		data = append(data, []byte(edge.mode+" "+edge.name+"\x00")...)
		var err error
		data, err = hex.AppendDecode(data, []byte(edge.oid))
		if err != nil {
			return "", errInvalidGitArchive
		}
	}
	return p.stageData(ctx, 2, data, edges)
}

func (p *gitRepack) headFiles(ctx context.Context, head string) (map[string]GitIndexEntry, error) {
	files := make(map[string]GitIndexEntry)
	if head == "" {
		return files, nil
	}
	commit, found := p.objects[head]
	if !found || commit.kind != 1 || len(commit.edges) == 0 {
		return nil, errInvalidGitArchive
	}
	err := p.flattenTree(ctx, commit.edges[0].oid, ".", 0, files)
	return files, err
}

func (p *gitRepack) flattenTree(ctx context.Context, oid, directory string, depth int, files map[string]GitIndexEntry) error {
	return p.flattenBoundedTree(ctx, oid, directory, depth, files, nil)
}
func (p *gitRepack) flattenBoundedTree(ctx context.Context, oid, directory string, depth int, files map[string]GitIndexEntry, left *int) error {
	if left != nil {
		if *left < 1 {
			return errInvalidGitArchive
		}
		*left--
	}
	if depth > 128 {
		return errInvalidGitArchive
	}
	for _, edge := range p.objects[oid].edges {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := path.Join(directory, edge.name)
		if edge.kind == 2 {
			if err := p.flattenBoundedTree(ctx, edge.oid, name, depth+1, files, left); err != nil {
				return err
			}
			continue
		}
		if len(files) >= maxManifestFiles || !allowedGitPath(name) {
			return errInvalidGitArchive
		}
		files[name] = GitIndexEntry{Path: name, Mode: edge.mode, OID: edge.oid}
	}
	return nil
}

func (p *gitRepack) reachable(ctx context.Context, target string, index []GitIndexEntry) (map[string]bool, error) {
	stack := []gitTreeEdge{{oid: target, kind: 1}}
	for _, entry := range index {
		stack = append(stack, gitTreeEdge{oid: entry.OID, kind: 3})
	}
	visited := make(map[string]bool)
	for len(stack) != 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		edge := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		object, ok := p.objects[edge.oid]
		if !ok || object.kind != edge.kind {
			return nil, errInvalidGitArchive
		}
		if !visited[edge.oid] {
			stack = append(stack, object.edges...)
			visited[edge.oid] = true
		}
	}
	return visited, nil
}

func (p *gitRepack) write(ctx context.Context, target string, index []GitIndexEntry) (int64, int64, error) {
	objects, err := p.reachable(ctx, target, index)
	if err != nil || len(objects) > maxVerifiedPackObjects {
		return 0, 0, errors.Join(errInvalidGitArchive, err)
	}
	start := p.writer.size
	sum := newGitHash(p.width)
	encoded := io.MultiWriter(p.writer, sum)
	header := binary.BigEndian.AppendUint32([]byte("PACK\x00\x00\x00\x02"), uint32(len(objects)))
	if _, err := encoded.Write(header); err != nil {
		return 0, 0, err
	}
	for _, oid := range slices.Sorted(maps.Keys(objects)) {
		part := p.entries[oid]
		reader := io.NewSectionReader(p.file, part.Start, part.End-part.Start)
		if _, err := io.Copy(encoded, contextReader{ctx, reader}); err != nil {
			return 0, 0, err
		}
	}
	if _, err := p.writer.Write(sum.Sum(nil)); err != nil {
		return 0, 0, err
	}
	size := p.writer.size - start
	if size > maxVerifiedPackBytes {
		return 0, 0, workspaceExportSizeError()
	}
	return start, size, nil
}

func section(archive archiveReservation, start, size int64) *io.SectionReader {
	return io.NewSectionReader(archive.file, start, size)
}

func (p *gitRepack) commit(ctx context.Context, store *objectAccess, tenant string, archive GitArchiveManifest, worktree []File, request workspaceCommitRequest) (GitArchiveManifest, error) {
	before, err := p.headFiles(ctx, archive.HeadOID)
	if err != nil {
		return archive, err
	}
	var tree map[string]GitIndexEntry
	index := slices.Clone(archive.Index)
	if slices.ContainsFunc(index, func(entry GitIndexEntry) bool { return entry.Stage != 0 }) {
		return archive, conflicts("GIT_INDEX_CONFLICT", "Resolve conflicted Git paths before committing.")
	}
	if len(request.Paths) == 0 {
		tree = make(map[string]GitIndexEntry, len(index))
		for _, entry := range index {
			tree[entry.Path] = entry
		}
	} else {
		tree = maps.Clone(before)
		files := fileIndex(worktree)
		selected := make(map[string]bool, len(request.Paths))
		for _, name := range request.Paths {
			selected[name] = true
		}
		staged := make(map[string]bool)
		index = slices.DeleteFunc(index, func(entry GitIndexEntry) bool {
			if selected[entry.Path] {
				staged[entry.Path] = true
			}
			return selected[entry.Path]
		})
		for _, name := range request.Paths {
			file, exists := files[name]
			if !exists {
				if _, tracked := before[name]; !tracked && !staged[name] {
					return archive, Invalid("A selected commit path is absent from the saved repository.")
				}
				delete(tree, name)
				continue
			}
			oid, err := p.stageBlob(ctx, store, tenant, file)
			if err != nil {
				return archive, err
			}
			entry := GitIndexEntry{Path: name, OID: oid, Mode: gitFileMode(file)}
			tree[name] = entry
			index = append(index, entry)
		}
		slices.SortFunc(index, func(a, b GitIndexEntry) int {
			if order := strings.Compare(a.Path, b.Path); order != 0 {
				return order
			}
			return a.Stage - b.Stage
		})
	}
	if maps.Equal(before, tree) {
		return archive, conflicts("GIT_NOTHING_TO_COMMIT", "The saved selection has no changes to commit.")
	}
	if len(tree) > maxManifestFiles {
		return archive, Invalid("The selected Git tree exceeds the supported size.")
	}
	treeOID, err := p.stageTree(ctx, tree)
	if err != nil {
		return archive, err
	}
	data := commitObject(treeOID, archive.HeadOID, request.Author, request.Message, request.Date)
	edges, err := gitCommitEdges(data, p.width)
	if err != nil {
		return archive, err
	}
	archive.HeadOID, err = p.stageData(ctx, 1, data, edges)
	// Like Guest checkpoints, keep worktree files in the immutable Workspace
	// manifest, separate from the Git index and the new local branch.
	archive.Index, archive.Files = index, []File{}
	archive.BranchRef = "refs/heads/runisle/" + request.Workspace
	return archive, err
}

func (p *gitRepack) stageBlob(ctx context.Context, store *objectAccess, tenant string, file File) (string, error) {
	if file.LinkTarget != "" {
		return p.stageData(ctx, 3, []byte(file.LinkTarget), nil)
	}
	var oid string
	err := readStoredGitPack(ctx, store, tenant, file, func(source io.Reader) error {
		var err error
		oid, err = p.stageObject(ctx, 3, file.Size, source, nil)
		return err
	})
	return oid, gitArchiveError(err)
}
