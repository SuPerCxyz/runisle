package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const receiveService = "git-receive-pack"
const receiveMedia = "application/x-git-receive-pack-"

var errReceivePacket = errors.New("invalid receive-pack packet")

type gitPacketReader string

func (p *gitPacketReader) next() (string, error) {
	if len(*p) < 4 {
		return "", errReceivePacket
	}
	n, err := strconv.ParseUint(string((*p)[:4]), 16, 16)
	if err != nil || n > 65520 || n > uint64(len(*p)) || n != 0 && n < 5 {
		return "", errReceivePacket
	}
	if n == 0 {
		*p = (*p)[4:]
		return "", nil
	}
	data := (*p)[4:n]
	*p = (*p)[n:]
	return string(data), nil
}

func gitPacket(value string) string { return fmt.Sprintf("%04x%s", len(value)+4, value) }

// Only a strict single-ref receive-pack v0 update is supported. An absent
// branch is sent as an all-zero expected tip, never an unconditional update.
func advertisedPushHead(raw []byte, ref, format string) (string, error) {
	p := gitPacketReader(raw)
	if line, err := p.next(); err != nil || line != "# service=git-receive-pack\n" {
		return "", errReceivePacket
	}
	if line, err := p.next(); err != nil || line != "" {
		return "", errReceivePacket
	}
	width := gitObjectLength(format)
	if width == 0 || !validGitBranch(ref) {
		return "", errReceivePacket
	}
	zero := strings.Repeat("0", width*2)
	current := zero
	seen := map[string]bool{}
	for count := 0; count <= 1001; count++ {
		line, err := p.next()
		if err != nil {
			return "", err
		}
		if line == "" {
			if count == 0 || len(p) != 0 {
				return "", errReceivePacket
			}
			return current, nil
		}
		line = strings.TrimSuffix(line, "\n")
		if seen["capabilities^{}"] {
			return "", errReceivePacket
		}
		if count == 0 {
			var caps string
			line, caps, _ = strings.Cut(line, "\x00")
			status, alg, declared := false, "sha1", false
			for _, cap := range strings.Fields(caps) {
				if cap == "report-status" {
					if status {
						return "", errReceivePacket
					}
					status = true
				}
				if strings.HasPrefix(cap, "object-format=") {
					if declared {
						return "", errReceivePacket
					}
					declared = true
					alg = strings.TrimPrefix(cap, "object-format=")
				}
			}
			if !status || alg != format {
				return "", errReceivePacket
			}
		}
		oid, name, ok := strings.Cut(line, " ")
		if !ok || !validGitOID(oid, width) || !utf8.ValidString(name) || seen[name] || strings.ContainsAny(name, " \n\r\x00") {
			return "", errReceivePacket
		}
		if name == "capabilities^{}" && oid == zero && count == 0 {
			seen[name] = true
			continue
		}
		if oid == zero || !strings.HasPrefix(name, "refs/") || len(name) > 4096 {
			return "", errReceivePacket
		}
		seen[name] = true
		if name == ref {
			current = oid
		}
	}
	return "", errReceivePacket
}

func receiveReport(raw []byte, ref string) string {
	p := gitPacketReader(raw)
	unpack, err := p.next()
	if err != nil || !strings.HasPrefix(unpack, "unpack ") {
		return "unknown"
	}
	line, err := p.next()
	if err != nil {
		return "unknown"
	}
	if end, err := p.next(); err != nil || end != "" || len(p) != 0 {
		return "unknown"
	}
	if unpack == "unpack ok\n" && line == "ok "+ref+"\n" {
		return "accepted"
	}
	if strings.HasPrefix(line, "ng "+ref+" ") {
		return "rejected"
	}
	return "unknown"
}

type pushEndpoint struct {
	probe      *repositoryProbeClient
	remote     *url.URL
	credential repositoryCredential
	expires    time.Time
}

// Never forward server-controlled error messages, headers or credentials.
func (e pushEndpoint) exchange(ctx context.Context, command string, pack io.Reader, size int64) ([]byte, error) {
	if e.credential.purpose != pushPurpose || e.credential.remote != e.remote.String() || !time.Now().Before(e.expires) {
		return nil, Forbidden()
	}
	ctx, cancel := context.WithDeadline(ctx, e.expires)
	defer cancel()
	u := *e.remote
	u.Path = strings.TrimSuffix(e.remote.Path, "/")
	var body io.Reader
	method, media, limit := http.MethodGet, "advertisement", int64(maxRefAdvertisement)
	if pack == nil {
		u.Path += "/info/refs"
		u.RawQuery = "service=" + receiveService
	} else {
		u.Path += "/" + receiveService
		method, media, limit = http.MethodPost, "result", 64<<10
		body = io.MultiReader(strings.NewReader(command), pack)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, Invalid("Invalid repository endpoint.")
	}
	req.SetBasicAuth(e.credential.Username, e.credential.Token)
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Accept", receiveMedia+media)
	req.Header.Set("Accept-Encoding", "identity")
	if body != nil {
		req.ContentLength = int64(len(command)) + size
		req.Header.Set("Content-Type", receiveMedia+"request")
	}
	response, err := e.probe.client.Do(req)
	if err != nil {
		return nil, Unsupported("The approved repository did not respond.")
	}
	defer response.Body.Close()
	kind, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode != 200 || err != nil || kind != receiveMedia+media || response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity" {
		return nil, Unsupported("The remote did not return an approved Git response.")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, Unsupported("The Git response is missing or exceeds the transfer limit.")
	}
	return raw, nil
}

func (e pushEndpoint) head(ctx context.Context, ref, format string) (string, error) {
	data, err := e.exchange(ctx, "", nil, 0)
	if err != nil {
		return "", err
	}
	oid, err := advertisedPushHead(data, ref, format)
	if err != nil {
		return "", Unsupported("The repository did not advertise compatible receive-pack status and object format.")
	}
	return oid, nil
}

func (e pushEndpoint) update(ctx context.Context, p RepositoryPushPlan, pack io.Reader, size int64) string {
	caps := "report-status"
	if p.Format == "sha256" {
		caps += " object-format=sha256"
	}
	command := gitPacket(p.Expected+" "+p.Head+" "+p.Destination+"\x00"+caps+"\n") + "0000"
	report, err := e.exchange(ctx, command, pack, size)
	if err != nil {
		return "unknown"
	}
	return receiveReport(report, p.Destination)
}
