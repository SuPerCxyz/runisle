package platform

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"strings"
	"unicode"
)

type GitIndexEntry struct {
	Path  string `json:"path"`
	Mode  string `json:"mode"`
	OID   string `json:"oid"`
	Stage int    `json:"stage"`
}

type GitArchiveManifest struct {
	ObjectFormat string          `json:"object_format"`
	HeadOID      string          `json:"head_oid,omitempty"`
	BranchRef    string          `json:"branch_ref,omitempty"`
	Index        []GitIndexEntry `json:"index"`
	Files        []File          `json:"files"`
	PackDigest   string          `json:"pack_sha256"`
	PackSize     int64           `json:"pack_size"`
}

const maxVerifiedPackBytes = 512 << 20
const maxVerifiedPackObjects = 200000
const maxVerifiedObjectsBytes = 1 << 30
const maxGitObjectBytes = 64 << 20
const maxGitTreeBytes = 8 << 20
const gitPackHeaderBytes = 12
const lfsPointer = "version https://git-lfs.github.com/spec/v1"

var errInvalidGitArchive = errors.New("invalid or incomplete Git archive")

func gitObjectLength(format string) int {
	switch format {
	case "sha1":
		return sha1.Size
	case "sha256":
		return sha256.Size
	default:
		return 0
	}
}

func validGitOID(value string, length int) bool {
	decoded, err := hex.DecodeString(value)
	return length > 0 && err == nil && len(decoded) == length && strings.ToLower(value) == value
}

func allowedGitPath(name string) bool {
	if !validManifestPath(name) {
		return false
	}
	for item := range strings.SplitSeq(strings.ToLower(name), "/") {
		switch item {
		case ".hg", ".svn", ".ssh", ".aws", ".gnupg", ".netrc", "_netrc", ".npmrc", ".pypirc",
			".git-credentials", ".gitmodules", "credentials.json", "secrets.json", "secrets.yaml", "secrets.yml",
			"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519":
			return false
		}
		if item == ".env" || strings.HasPrefix(item, ".env.") || strings.HasSuffix(item, ".pem") ||
			strings.HasSuffix(item, ".key") || strings.HasSuffix(item, ".p12") || strings.HasSuffix(item, ".pfx") {
			return false
		}
	}
	return true
}

func (a GitArchiveManifest) validate() error {
	idLen := gitObjectLength(a.ObjectFormat)
	if idLen == 0 || (a.HeadOID == "" && a.BranchRef == "") ||
		(a.HeadOID != "" && !validGitOID(a.HeadOID, idLen)) ||
		(a.BranchRef != "" && !validGitBranch(a.BranchRef)) ||
		!digestPattern.MatchString(a.PackDigest) || a.PackSize < int64(gitPackHeaderBytes+idLen) ||
		a.PackSize > maxVerifiedPackBytes || len(a.Index) > 3*maxManifestFiles || a.Index == nil || a.Files == nil {
		return errInvalidGitArchive
	}
	lastPath, lastStage := "", -1
	for _, entry := range a.Index {
		if !allowedGitPath(entry.Path) || !validGitOID(entry.OID, idLen) || entry.Stage < 0 || entry.Stage > 3 ||
			entry.Path < lastPath || (entry.Path == lastPath && (lastStage == 0 || entry.Stage <= lastStage)) ||
			(entry.Mode != "100644" && entry.Mode != "100755" && entry.Mode != "120000") {
			return errInvalidGitArchive
		}
		lastPath, lastStage = entry.Path, entry.Stage
	}
	var size int64
	for _, file := range a.Files {
		if !allowedGitPath(file.Path) || file.Size < 0 || file.Size > maxVerifiedObjectsBytes-size {
			return errInvalidGitArchive
		}
		size += file.Size
	}
	if err := ValidateSourceManifest(a.Files); err != nil {
		return errInvalidGitArchive
	}
	return nil
}

func validGitBranch(ref string) bool {
	if !strings.HasPrefix(ref, "refs/heads/") || len(ref) > 1024 || strings.Contains(ref, "..") ||
		strings.Contains(ref, "@{") || strings.ContainsAny(ref, "~^:?*[\\") || strings.HasSuffix(ref, ".") ||
		strings.IndexFunc(ref, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

type gitTreeEdge struct {
	oid  string
	kind byte
	name string
	mode string
}

type gitPackedObject struct {
	kind  byte
	edges []gitTreeEdge
}

type gitPackReader struct {
	*bufio.Reader
	digest hash.Hash
	offset int64
	entry  hash.Hash32
}

func (r *gitPackReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.digest.Write(p[:n])
	if r.entry != nil {
		r.entry.Write(p[:n])
	}
	r.offset += int64(n)
	return n, err
}

func (r *gitPackReader) ReadByte() (byte, error) {
	value, err := r.Reader.ReadByte()
	if err == nil {
		r.digest.Write([]byte{value})
		if r.entry != nil {
			r.entry.Write([]byte{value})
		}
		r.offset++
	}
	return value, err
}

func newGitHash(size int) hash.Hash {
	if size == sha1.Size {
		return sha1.New()
	}
	return sha256.New()
}

func verifyGitPack(ctx context.Context, pack io.Reader, meta GitArchiveManifest) error {
	_, err := inspectGitPack(ctx, pack, meta, nil)
	return err
}

// GitPackBoundaries returns the end offsets of the header, each verified object and the checksum.
func GitPackBoundaries(ctx context.Context, pack io.Reader, meta GitArchiveManifest) ([]int64, error) {
	if err := meta.validate(); err != nil {
		return nil, err
	}
	ends := []int64{gitPackHeaderBytes}
	if _, err := inspectGitPack(ctx, io.LimitReader(pack, meta.PackSize+1), meta, func(entry gitPackEntry) {
		ends = append(ends, entry.End)
	}); err != nil {
		return nil, err
	}
	end := ends[len(ends)-1] + int64(gitObjectLength(meta.ObjectFormat))
	if end != meta.PackSize {
		return nil, errInvalidGitArchive
	}
	return append(ends, end), nil
}

type gitPackEntry struct {
	OID        string
	Start, End int64
	CRC32      uint32
	Kind       byte
}

func inspectGitPack(ctx context.Context, pack io.Reader, meta GitArchiveManifest, visit func(gitPackEntry)) ([]byte, error) {
	if visit == nil {
		return inspectGitObjects(ctx, pack, meta, nil)
	}
	return inspectGitObjects(ctx, pack, meta, func(entry gitPackEntry, _ gitPackedObject) { visit(entry) })
}

func inspectGitObjects(ctx context.Context, pack io.Reader, meta GitArchiveManifest, visit func(gitPackEntry, gitPackedObject)) ([]byte, error) {
	return inspectGitObjectsBounded(ctx, pack, meta, visit, nil)
}

// 在线校验同一个检查点的多个仓库时共享解压上限。
func inspectGitObjectsBounded(ctx context.Context, pack io.Reader, meta GitArchiveManifest, visit func(gitPackEntry, gitPackedObject), remaining *int64) ([]byte, error) {
	idLen := gitObjectLength(meta.ObjectFormat)
	if idLen == 0 {
		return nil, errInvalidGitArchive
	}
	source := bufio.NewReaderSize(pack, 64<<10)
	r := &gitPackReader{Reader: source, digest: newGitHash(idLen)}
	var header [gitPackHeaderBytes]byte
	if _, err := io.ReadFull(r, header[:]); err != nil || string(header[:4]) != "PACK" ||
		(binary.BigEndian.Uint32(header[4:8]) != 2 && binary.BigEndian.Uint32(header[4:8]) != 3) {
		return nil, errInvalidGitArchive
	}
	count := binary.BigEndian.Uint32(header[8:12])
	if count > maxVerifiedPackObjects {
		return nil, errInvalidGitArchive
	}
	if visit != nil {
		r.entry = crc32.NewIEEE()
	}
	objects := make(map[string]gitPackedObject, int(count))
	var expanded int64
	for range count {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start := r.offset
		if r.entry != nil {
			r.entry.Reset()
		}
		kind, size, err := gitPackObjectHeader(r)
		if err != nil || size > maxVerifiedObjectsBytes-expanded {
			return nil, errInvalidGitArchive
		}
		if remaining != nil {
			if size > *remaining {
				return nil, errCheckLimit
			}
			*remaining -= size
		}
		oid, object, err := readGitPackObject(r, idLen, kind, size)
		if err != nil {
			return nil, errInvalidGitArchive
		}
		if _, exists := objects[oid]; exists {
			return nil, errInvalidGitArchive
		}
		objects[oid] = object
		expanded += size
		if visit != nil {
			visit(gitPackEntry{OID: oid, Start: start, End: r.offset, CRC32: r.entry.Sum32(), Kind: kind}, object)
		}
	}
	checksum := make([]byte, idLen)
	if _, err := io.ReadFull(source, checksum); err != nil || !bytes.Equal(checksum, r.digest.Sum(nil)) {
		return nil, errInvalidGitArchive
	}
	if _, err := source.ReadByte(); !errors.Is(err, io.EOF) {
		return nil, errInvalidGitArchive
	}
	return checksum, verifyGitGraph(ctx, objects, meta)
}

func gitPackObjectHeader(r io.ByteReader) (byte, int64, error) {
	return readPackHeader(r, false)
}
func readPackHeader(r io.ByteReader, allowRefDelta bool) (byte, int64, error) {
	start, err := r.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	kind, size, tail := (start>>4)&7, int64(start&15), start
	for shift := 4; tail&128 != 0; shift += 7 {
		tail, err = r.ReadByte()
		if err != nil || shift > 25 {
			return 0, 0, errInvalidGitArchive
		}
		size |= int64(tail&127) << shift
	}
	if kind < 1 || kind > 3 && !(allowRefDelta && kind == 7) || size > maxGitObjectBytes || (kind != 3 && kind != 7 && size > maxGitTreeBytes) {
		return 0, 0, errInvalidGitArchive
	}
	return kind, size, nil
}

func readGitPackObject(r *gitPackReader, idLen int, kind byte, size int64) (string, gitPackedObject, error) {
	compressed, err := zlib.NewReader(r)
	if err != nil {
		return "", gitPackedObject{}, err
	}
	digest := newGitHash(idLen)
	fmt.Fprintf(digest, "%s %d\x00", []string{"", "commit", "tree", "blob"}[kind], size)
	body := bytes.Buffer{}
	var write io.Writer = digest
	if kind != 3 || size <= 1024 {
		write = io.MultiWriter(digest, &body)
	}
	written, err := io.Copy(write, io.LimitReader(compressed, size+1))
	if closeErr := compressed.Close(); err != nil || closeErr != nil || written != size {
		return "", gitPackedObject{}, errInvalidGitArchive
	}
	object := gitPackedObject{kind: kind}
	switch kind {
	case 1:
		object.edges, err = gitCommitEdges(body.Bytes(), idLen)
	case 2:
		object.edges, err = gitTreeEdges(body.Bytes(), idLen)
	case 3:
		if bytes.HasPrefix(body.Bytes(), []byte(lfsPointer)) {
			err = errInvalidGitArchive
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), object, err
}

func gitCommitEdges(data []byte, idLen int) ([]gitTreeEdge, error) {
	tree, data, found := bytes.Cut(data, []byte{'\n'})
	if !found || !bytes.HasPrefix(tree, []byte("tree ")) || !validGitOID(string(tree[5:]), idLen) {
		return nil, errInvalidGitArchive
	}
	edges := []gitTreeEdge{{oid: string(tree[5:]), kind: 2}}
	for bytes.HasPrefix(data, []byte("parent ")) {
		var parent []byte
		parent, data, found = bytes.Cut(data, []byte{'\n'})
		if !found || !validGitOID(string(parent[7:]), idLen) || len(edges) >= 10000 {
			return nil, errInvalidGitArchive
		}
		edges = append(edges, gitTreeEdge{oid: string(parent[7:]), kind: 1})
	}
	if !bytes.HasPrefix(data, []byte("author ")) || !bytes.Contains(data, []byte("\ncommitter ")) ||
		!bytes.Contains(data, []byte("\n\n")) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errInvalidGitArchive
	}
	return edges, nil
}

func gitTreeEdges(data []byte, idLen int) ([]gitTreeEdge, error) {
	edges := []gitTreeEdge{}
	seen := make(map[string]bool)
	last := ""
	for len(data) > 0 {
		entry, rest, found := bytes.Cut(data, []byte{0})
		mode, rawName, modeFound := bytes.Cut(entry, []byte{' '})
		name := string(rawName)
		if !found || !modeFound || len(rest) < idLen || len(edges) >= maxManifestFiles ||
			!allowedGitPath(name) || strings.Contains(name, "/") || seen[name] {
			return nil, errInvalidGitArchive
		}
		key, kind := name, byte(3)
		switch string(mode) {
		case "40000":
			key, kind = name+"/", 2
		case "100644", "100755", "120000":
		default:
			return nil, errInvalidGitArchive
		}
		if key <= last {
			return nil, errInvalidGitArchive
		}
		seen[name], last = true, key
		edges = append(edges, gitTreeEdge{oid: hex.EncodeToString(rest[:idLen]), kind: kind, name: name, mode: string(mode)})
		data = rest[idLen:]
	}
	return edges, nil
}

func verifyGitGraph(ctx context.Context, objects map[string]gitPackedObject, meta GitArchiveManifest) error {
	queue := []gitTreeEdge{}
	if meta.HeadOID != "" {
		queue = append(queue, gitTreeEdge{oid: meta.HeadOID, kind: 1})
	}
	for _, entry := range meta.Index {
		queue = append(queue, gitTreeEdge{oid: entry.OID, kind: 3})
	}
	seen := make(map[string]bool, len(objects))
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		index := len(queue) - 1
		item := queue[index]
		queue = queue[:index]
		object, exists := objects[item.oid]
		if !exists || object.kind != item.kind {
			return errInvalidGitArchive
		}
		if !seen[item.oid] {
			seen[item.oid] = true
			queue = append(queue, object.edges...)
		}
	}
	if len(seen) != len(objects) {
		return errInvalidGitArchive
	}
	return nil
}

func (s *Service) verifyStoredGitArchive(ctx context.Context, query queryRows, tenant, project string, manifest GitArchiveManifest, pack File) error {
	return s.verifyStoredGitArchiveWith(ctx, query, tenant, project, manifest, pack, verifyGitPack)
}

type gitPackVerifier func(context.Context, io.Reader, GitArchiveManifest) error

func (s *Service) verifyStoredGitArchiveWith(ctx context.Context, query queryRows, tenant, project string, manifest GitArchiveManifest, pack File, verify gitPackVerifier) error {
	if err := manifest.validate(); err != nil {
		return Invalid("Invalid Git archive manifest.")
	}
	if pack.Path != "objects.pack" || pack.SHA256 != manifest.PackDigest || pack.Size != manifest.PackSize || pack.LinkTarget != "" ||
		!pack.valid() {
		return Invalid("The uploaded Git pack does not match its manifest.")
	}
	if err := verifyManifestReferences(ctx, query, tenant, project, []File{pack}); err != nil {
		return err
	}
	store, err := s.objectStore()
	if err != nil {
		return err
	}
	if err := readStoredGitPack(ctx, store, tenant, pack, func(reader io.Reader) error {
		return verify(ctx, reader, manifest)
	}); err != nil {
		if errors.Is(err, errInvalidGitArchive) {
			return Invalid("Git pack is corrupt, unsupported or missing required objects.")
		}
		return err
	}
	if err := s.verifyManifest(ctx, query, tenant, project, manifest.Files); err != nil {
		return err
	}
	for _, file := range manifest.Files {
		if file.LinkTarget != "" || file.Size > 1024 || file.Size < int64(len(lfsPointer)) {
			continue
		}
		var data bytes.Buffer
		if err := store.readFile(ctx, tenant, file, &data); err != nil {
			return err
		}
		if bytes.HasPrefix(data.Bytes(), []byte(lfsPointer)) {
			return Invalid("Import Git LFS content before publishing the worktree.")
		}
	}
	return nil
}

func readStoredGitPack(ctx context.Context, store *objectAccess, tenant string, pack File, inspect func(io.Reader) error) error {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := store.readFile(ctx, tenant, pack, writer)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	inspectErr := inspect(reader)
	_ = reader.Close()
	storageErr := <-done
	if inspectErr == nil || (errors.Is(inspectErr, errInvalidGitArchive) && storageErr != nil && !errors.Is(storageErr, io.ErrClosedPipe)) {
		return storageErr
	}
	return inspectErr
}
