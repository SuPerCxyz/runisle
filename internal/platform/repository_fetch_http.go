package platform

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const fetchMedia = "application/x-git-upload-pack-"
const fetchWireLimit int64 = 64 << 20
const fetchExpandedLimit int64 = 192 << 20

// These fields cross a private pipe only. The parent never invokes a shell
// or Git with a caller's URL. The isolated child only speaks upload-pack.
type remoteReadRequest struct {
	Remote, Username, Token, Ref, Format, Want, Have string
	Expires                                          time.Time
}

func (remoteReadRequest) String() string   { return "[private]" }
func (remoteReadRequest) GoString() string { return "[private]" }

func isolateRepositoryFetch(ctx context.Context, req remoteReadRequest, out io.Writer) error {
	data, err := json.Marshal(req)
	if err != nil || len(data) > maxRepositoryExchange || os.Geteuid() == 0 {
		return unavailableSecret()
	}
	child := exec.CommandContext(ctx, "/proc/self/exe", "repository-fetch-internal")
	child.Env = []string{}
	child.Dir = "/"
	child.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	child.Stdin = bytes.NewReader(data)
	child.Stdout = out
	if err := child.Run(); err != nil {
		return remoteUnavailable()
	}
	return nil
}
func remoteUnavailable() *Error {
	return conflicts("REMOTE_UNAVAILABLE", "Cannot verify or read the approved branch. Check access and retry, or use a saved revision.")
}

func RunRepositoryFetch(ctx context.Context, input io.Reader, output io.Writer) error {
	if os.Geteuid() == 0 || unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil || unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil {
		return unavailableSecret()
	}
	data, err := io.ReadAll(io.LimitReader(input, maxRepositoryExchange+1))
	if err != nil || len(data) > maxRepositoryExchange {
		return unavailableSecret()
	}
	var req remoteReadRequest
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		return unavailableSecret()
	}
	u, err := parseRepositoryHTTPS(req.Remote)
	if err != nil {
		return unavailableSecret()
	}
	s := &Service{}
	if err = s.ConfigureRepositoryProbe(repositoryOrigin(u)); err != nil {
		return unavailableSecret()
	}
	return s.repositoryProbe.readGitRemote(ctx, req, output)
}

func (p *repositoryProbeClient) readGitRemote(ctx context.Context, r remoteReadRequest, out io.Writer) error {
	u, err := parseRepositoryHTTPS(r.Remote)
	width := gitObjectLength(r.Format)
	if err != nil || r.Remote != u.String() || !p.origins[repositoryOrigin(u)] || !repositoryPath.MatchString(u.Path) || strings.HasSuffix(u.Path, "/") || len(u.Path) > 2048 ||
		!repositoryName.MatchString(r.Username) || !repositoryToken.MatchString(r.Token) || len(r.Token) > 4096 ||
		!validGitBranch(r.Ref) || width == 0 || !time.Now().Before(r.Expires) {
		return unavailableSecret()
	}
	ctx, cancel := context.WithDeadline(ctx, r.Expires)
	defer cancel()
	var body io.Reader
	verb, kind := "GET", "advertisement"
	if r.Want == "" {
		if r.Have != "" {
			return unavailableSecret()
		}
		u.Path += "/info/refs"
		u.RawQuery = "service=git-upload-pack"
	} else {
		if !validGitOID(r.Want, width) || r.Have != "" && !validGitOID(r.Have, width) {
			return unavailableSecret()
		}
		verb, kind = "POST", "result"
		u.Path += "/git-upload-pack"
		// No thin packs: a delta must resolve to another object in this response.
		caps := ""
		if r.Format == "sha256" {
			caps = " object-format=sha256"
		}
		command := gitPacket("want "+r.Want+caps+"\n") + "0000"
		if r.Have != "" {
			command += gitPacket("have " + r.Have + "\n")
		}
		body = strings.NewReader(command + gitPacket("done\n"))
	}
	req, err := http.NewRequestWithContext(ctx, verb, u.String(), body)
	if err != nil {
		return remoteUnavailable()
	}
	req.SetBasicAuth(r.Username, r.Token)
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Accept", fetchMedia+kind)
	req.Header.Set("Accept-Encoding", "identity")
	if body != nil {
		req.Header.Set("Content-Type", fetchMedia+"request")
	}
	response, err := p.client.Do(req)
	if err != nil {
		return remoteUnavailable()
	}
	defer response.Body.Close()
	typ, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || response.StatusCode != 200 || typ != fetchMedia+kind || response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity" {
		return remoteUnavailable()
	}
	if r.Want == "" {
		data, err := io.ReadAll(io.LimitReader(response.Body, maxRefAdvertisement+1))
		if err != nil || len(data) > maxRefAdvertisement {
			return remoteUnavailable()
		}
		oid, err := advertisedFetchHead(data, r.Ref, r.Format)
		if err != nil {
			return remoteUnavailable()
		}
		_, err = io.WriteString(out, oid)
		return err
	}
	reader := bufio.NewReader(response.Body)
	var prefix [4]byte
	if _, err = io.ReadFull(reader, prefix[:]); err != nil {
		return remoteUnavailable()
	}
	n, err := strconv.ParseUint(string(prefix[:]), 16, 16)
	if err != nil || n < 5 || n > 128 {
		return remoteUnavailable()
	}
	line := make([]byte, n-4)
	if _, err = io.ReadFull(reader, line); err != nil || string(line) != "NAK\n" && (r.Have == "" || string(line) != "ACK "+r.Have+"\n") {
		return remoteUnavailable()
	}
	written, err := io.Copy(out, io.LimitReader(reader, fetchWireLimit+1))
	if err != nil || written > fetchWireLimit || written < int64(gitPackHeaderBytes+width) {
		return remoteUnavailable()
	}
	return nil
}
func advertisedFetchHead(input []byte, ref, format string) (string, error) {
	if _, err := advertisedGitRefs(input); err != nil {
		return "", err
	}
	data := gitPacketReader(input)
	_, _ = data.next()
	_, _ = data.next()
	var head string
	for i := 0; i <= 1001; i++ {
		line, err := data.next()
		if err != nil {
			return "", err
		}
		if line == "" {
			break
		}
		if i == 0 {
			var caps string
			line, caps, _ = strings.Cut(line, "\x00")
			declared := false
			alg := "sha1"
			for _, cap := range strings.Fields(caps) {
				if value, ok := strings.CutPrefix(cap, "object-format="); ok {
					if declared {
						return "", errReceivePacket
					}
					alg, declared = value, true
				}
			}
			if alg != format {
				return "", errReceivePacket
			}
		}
		oid, name, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok || !validGitOID(oid, gitObjectLength(format)) {
			return "", errReceivePacket
		}
		if name == ref {
			if head != "" || strings.Trim(oid, "0") == "" {
				return "", errReceivePacket
			}
			head = oid
		}
	}
	if head == "" {
		return "", errReceivePacket
	}
	return head, nil
}
