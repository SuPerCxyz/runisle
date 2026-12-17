package platform

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
)

type fetchBudget struct {
	wire, expanded, files int64
	entries               int
}

func newFetchBudget() *fetchBudget {
	return &fetchBudget{wire: fetchWireLimit, expanded: fetchExpandedLimit, files: fetchExpandedLimit, entries: 50000}
}

// Cache hits and completed multi-source packs share the same final expansion
// ceiling. A small incremental transfer cannot bypass the restored copy limit.
func (b *fetchBudget) verifyCached(ctx context.Context, r io.Reader, m GitArchiveManifest) error {
	for _, file := range m.Files {
		n := file.Size + int64(len(file.LinkTarget))
		if n < 0 || n > b.files || b.entries < 1 {
			return errInvalidGitArchive
		}
		b.files -= n
		b.entries--
	}
	_, err := inspectGitObjectsBounded(ctx, r, m, func(_ gitPackEntry, obj gitPackedObject) {
		b.entries -= 1 + len(obj.edges)
	}, &b.expanded)
	if errors.Is(err, errCheckLimit) || b.entries < 0 {
		return errInvalidGitArchive
	}
	return err
}

type fetchObject struct {
	kind           byte
	offset, length int64
	depth          int
}

func applyFetchDelta(base, delta []byte, limit int64) ([]byte, error) {
	n, k := binary.Uvarint(delta)
	if k <= 0 || n != uint64(len(base)) {
		return nil, errInvalidGitArchive
	}
	delta = delta[k:]
	size, k := binary.Uvarint(delta)
	if k <= 0 || limit < 0 || size > uint64(min(maxGitObjectBytes, limit)) {
		return nil, errInvalidGitArchive
	}
	delta = delta[k:]
	result := make([]byte, 0, int(size))
	for len(delta) > 0 {
		cmd := delta[0]
		delta = delta[1:]
		if cmd == 0 {
			return nil, errInvalidGitArchive
		}
		if cmd&128 == 0 {
			count := int(cmd)
			if count > len(delta) || count > int(size)-len(result) {
				return nil, errInvalidGitArchive
			}
			result = append(result, delta[:count]...)
			delta = delta[count:]
			continue
		}
		var value uint64
		for shift := 0; shift < 7; shift++ {
			if cmd&(1<<shift) != 0 {
				if len(delta) == 0 {
					return nil, errInvalidGitArchive
				}
				value |= uint64(delta[0]) << (8 * shift)
				delta = delta[1:]
			}
		}
		offset, length := value&0xffffffff, value>>32
		if length == 0 {
			length = 65536
		}
		if offset+length > uint64(len(base)) || length > size-uint64(len(result)) {
			return nil, errInvalidGitArchive
		}
		result = append(result, base[offset:offset+length]...)
	}
	if len(result) != int(size) {
		return nil, errInvalidGitArchive
	}
	return result, nil
}

// Decode only full objects and the negotiated in-pack REF_DELTA form. We
// never request thin-pack or ofs-delta, nor resolve bases from another source.
func receiveFetchPack(ctx context.Context, p *gitRepack, stream io.Reader, budget *fetchBudget, tip string, req remoteReadRequest) error {
	secret, auth := []byte(req.Token), []byte(base64.StdEncoding.EncodeToString([]byte(req.Username+":"+req.Token)))
	src := bufio.NewReaderSize(stream, 64<<10)
	r := &gitPackReader{Reader: src, digest: newGitHash(p.width)}
	var header [gitPackHeaderBytes]byte
	if _, err := io.ReadFull(r, header[:]); err != nil || string(header[:4]) != "PACK" || binary.BigEndian.Uint32(header[4:8]) != 2 {
		return errInvalidGitArchive
	}
	count := binary.BigEndian.Uint32(header[8:])
	if count == 0 || uint64(count) > uint64(budget.entries) {
		return errInvalidGitArchive
	}
	budget.entries -= int(count)
	seen := make(map[string]fetchObject, int(count))
	for range count {
		if err := ctx.Err(); err != nil {
			return err
		}
		kind, size, err := readPackHeader(r, true)
		if err != nil || size > budget.expanded {
			return errInvalidGitArchive
		}
		budget.expanded -= size
		var base fetchObject
		if kind == 7 {
			raw := make([]byte, p.width)
			if _, err := io.ReadFull(r, raw); err != nil {
				return errInvalidGitArchive
			}
			base = seen[hex.EncodeToString(raw)]
			if base.kind == 0 || base.depth >= 64 || base.length > budget.expanded {
				return errInvalidGitArchive
			}
			budget.expanded -= base.length
		}
		data, err := inflateFetch(r, size)
		if err != nil {
			return err
		}
		if kind == 7 {
			original := make([]byte, int(base.length))
			if _, err = p.file.ReadAt(original, base.offset); err != nil {
				return errInvalidGitArchive
			}
			data, err = applyFetchDelta(original, data, budget.expanded)
			if err != nil {
				return err
			}
			budget.expanded -= int64(len(data))
			kind = base.kind
		}
		if len(secret) == 0 || bytes.Contains(data, secret) || bytes.Contains(data, auth) {
			return errInvalidGitArchive
		}
		obj := fetchObject{kind, p.writer.size, int64(len(data)), base.depth + 1}
		if _, err = p.writer.Write(data); err != nil {
			return err
		}
		var edges []gitTreeEdge
		if kind != 3 && len(data) > maxGitTreeBytes {
			return errInvalidGitArchive
		}
		switch kind {
		case 1:
			edges, err = gitCommitEdges(data, p.width)
		case 2:
			edges, err = gitTreeEdges(data, p.width)
		case 3:
			if bytes.HasPrefix(data, []byte(lfsPointer)) {
				return Unsupported("This Git source requires separately verified LFS content.")
			}
		}
		if err != nil || len(edges) > budget.entries {
			return errInvalidGitArchive
		}
		budget.entries -= len(edges)
		oid, err := p.stageData(ctx, kind, data, edges)
		if err != nil {
			return err
		}
		if seen[oid].kind != 0 {
			return errInvalidGitArchive
		}
		seen[oid] = obj
	}
	checksum := make([]byte, p.width)
	if _, err := io.ReadFull(src, checksum); err != nil || !bytes.Equal(checksum, r.digest.Sum(nil)) {
		return errInvalidGitArchive
	}
	if _, err := src.ReadByte(); !errors.Is(err, io.EOF) {
		return errInvalidGitArchive
	}
	reachable, err := p.reachable(ctx, tip, nil)
	if err != nil {
		return err
	}
	for id := range seen {
		if !reachable[id] {
			return errInvalidGitArchive
		}
	}
	return nil
}

func inflateFetch(r io.Reader, n int64) ([]byte, error) {
	z, err := zlib.NewReader(r)
	if err != nil {
		return nil, errInvalidGitArchive
	}
	data := make([]byte, int(n))
	_, err = io.ReadFull(z, data)
	rest, extra := io.Copy(io.Discard, io.LimitReader(z, 1))
	if end := z.Close(); err != nil || extra != nil || end != nil || rest != 0 {
		return nil, errInvalidGitArchive
	}
	return data, nil
}

func (p *gitRepack) readFetchedBlob(id string, b *fetchBudget) ([]byte, error) {
	entry := p.entries[id]
	r := bufio.NewReader(io.NewSectionReader(p.file, entry.Start, entry.End-entry.Start))
	kind, size, err := gitPackObjectHeader(r)
	if err != nil || kind != 3 || size > b.files {
		return nil, errInvalidGitArchive
	}
	b.files -= size
	return inflateFetch(r, size)
}

func (p *gitRepack) fetchedFiles(ctx context.Context, archive *GitArchiveManifest, b *fetchBudget, objects map[string]checkpointObject) error {
	if _, err := p.reachable(ctx, archive.HeadOID, nil); err != nil {
		return err
	}
	files := map[string]GitIndexEntry{}
	if err := p.flattenBoundedTree(ctx, p.objects[archive.HeadOID].edges[0].oid, ".", 0, files, &b.entries); err != nil {
		return err
	}
	archive.Index = []GitIndexEntry{}
	archive.Files = []File{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		entry := files[name]
		data, err := p.readFetchedBlob(entry.OID, b)
		if err != nil {
			return err
		}
		file := File{Path: name, Mode: 0644, Size: int64(len(data))}
		if entry.Mode == "120000" {
			if len(data) == 0 || len(data) > 4096 {
				return WorkspacePathViolation()
			}
			file.LinkTarget = string(data)
			file.Mode = 0777
			file.Size = 0
		} else {
			if entry.Mode == "100755" {
				file.Mode = 0755
			}
			offset := p.writer.size
			if _, err = p.writer.Write(data); err != nil {
				return err
			}
			if err = gatherCheckpointFile(ctx, bytes.NewReader(data), &file, offset, make([]byte, min(len(data), MaxObjectSize)), objects); err != nil {
				return err
			}
		}
		if strings.HasPrefix(string(data[:min(len(data), len(lfsPointer))]), lfsPointer) {
			return errInvalidGitArchive
		}
		archive.Index = append(archive.Index, entry)
		archive.Files = append(archive.Files, file)
	}
	return ValidateSourceManifest(archive.Files)
}
