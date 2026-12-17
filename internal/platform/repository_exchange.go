package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"
)

// The only private exchange between the isolated probe and its parent is a
// single request on a pipe. Never serialize this structure as a job or result.
type repositoryExchange struct {
	Remote, Username, Token string
	Ref, Expected           string
	IdentityOnly            bool
	AdvertisementOnly       bool
	Expires                 time.Time
}

func (repositoryExchange) String() string   { return "[private]" }
func (repositoryExchange) GoString() string { return "[private]" }

// Ref names and upstream errors are not forwarded. A remote could reflect
// authentication material into either field.
type repositoryObservation struct {
	Status   string
	Identity *RepositoryIdentity
	Conflict bool
	Refs     []string `json:"refs,omitempty"`
}

func isolateRepositoryExchange(ctx context.Context, in repositoryExchange) (repositoryObservation, error) {
	var out repositoryObservation
	data, err := json.Marshal(in)
	if err != nil || len(data) > maxRepositoryExchange || os.Geteuid() == 0 {
		return out, unavailableSecret()
	}
	cmd := exec.CommandContext(ctx, "/proc/self/exe", "repository-probe-internal")
	cmd.Env = []string{}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Stdin = bytes.NewReader(data)
	var response bytes.Buffer
	cmd.Stdout = &response
	limit := 4096
	if in.AdvertisementOnly {
		limit = 6*maxRefAdvertisement + 4096
	}
	if cmd.Run() != nil || response.Len() > limit || json.Unmarshal(response.Bytes(), &out) != nil || out.Status == "" {
		return repositoryObservation{}, unavailableSecret()
	}
	return out, nil
}

const maxRepositoryExchange = 64 << 10

// RunRepositoryExchange runs before service initialization, with no database,
// manifest or environment. Only fixed HTTPS requests are supported.
func RunRepositoryExchange(ctx context.Context, input io.Reader, output io.Writer) error {
	if os.Geteuid() == 0 || unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil || unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil {
		return unavailableSecret()
	}
	data, err := io.ReadAll(io.LimitReader(input, maxRepositoryExchange+1))
	if err != nil || len(data) > maxRepositoryExchange {
		return unavailableSecret()
	}
	var req repositoryExchange
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || !errors.Is(d.Decode(new(any)), io.EOF) || !time.Now().Before(req.Expires) {
		return unavailableSecret()
	}
	public := req.Username == "" && req.Token == ""
	if public && (req.AdvertisementOnly == req.IdentityOnly) || !public && (req.AdvertisementOnly || !repositoryName.MatchString(req.Username) ||
		len(req.Token) > 4096 || !repositoryToken.MatchString(req.Token)) {
		return unavailableSecret()
	}
	u, err := parseRepositoryHTTPS(req.Remote)
	if err != nil || u.String() != req.Remote || !public && (!repositoryPath.MatchString(u.Path) || len(u.Path) > 2048) {
		return unavailableSecret()
	}
	origins := repositoryOrigin(u)
	if !req.AdvertisementOnly && u.Hostname() == githubCloudInstance {
		origins += ",https://api.github.com"
	}
	s := &Service{}
	if err = s.ConfigureRepositoryProbe(origins); err != nil {
		return unavailableSecret()
	}
	out, err := s.repositoryProbe.runRepositoryExchange(ctx, req)
	if err != nil || json.NewEncoder(output).Encode(out) != nil {
		return unavailableSecret()
	}
	return nil
}

func (p *repositoryProbeClient) runRepositoryExchange(ctx context.Context, in repositoryExchange) (repositoryObservation, error) {
	out := repositoryObservation{Status: "not_checked"}
	u, err := parseRepositoryHTTPS(in.Remote)
	if err != nil || !p.origins[repositoryOrigin(u)] || !time.Now().Before(in.Expires) {
		return out, unavailableSecret()
	}
	ctx, cancel := context.WithDeadline(ctx, in.Expires)
	defer cancel()
	if in.AdvertisementOnly {
		if in.Token != "" || in.Username != "" || in.IdentityOnly {
			return out, Forbidden()
		}
		out.Status, out.Refs = p.discoverAuthorized(ctx, u, "", "")
		return out, nil
	}
	if u.Hostname() == githubCloudInstance {
		name, ok := githubRepositoryPath(in.Remote)
		if !ok || in.Remote != "https://github.com/"+name+".git" || !allowsGitHubCloud(p) {
			return out, Forbidden()
		}
		identity, err := p.lookupGitHubAuthorized(ctx, name, in.Token, &out.Status)
		if err != nil {
			return out, nil
		}
		out.Identity = &identity
		if in.Expected != "" && identity.canonical() != in.Expected {
			out.Conflict = true
			return out, nil
		}
		if in.IdentityOnly {
			out.Status = "verified"
			return out, nil
		}
	} else if in.IdentityOnly || in.Expected != "" {
		return out, Forbidden()
	}
	status, refs := p.discoverAuthorized(ctx, u, in.Username, in.Token)
	if in.Ref != "" && (status == "accessible_empty" || status == "accessible_with_refs" && !slices.Contains(refs, in.Ref)) {
		status = "ref_not_found"
	}
	out.Status = status
	return out, nil
}

func (p *repositoryProbeClient) privateExchange(ctx context.Context, c repositoryCredential, ref, expected string, identityOnly bool) (repositoryObservation, error) {
	if p == nil || p.exchange == nil || c.purpose != "repository_probe" || c.Token == "" || !time.Now().Before(c.expires) {
		return repositoryObservation{}, unavailableSecret()
	}
	u, err := parseRepositoryHTTPS(c.remote)
	if err != nil || !p.origins[repositoryOrigin(u)] || u.Hostname() == githubCloudInstance && !allowsGitHubCloud(p) {
		return repositoryObservation{}, Forbidden()
	}
	deadline := time.Now().Add(12 * time.Second)
	if c.expires.Before(deadline) {
		deadline = c.expires
	}
	if parent, ok := ctx.Deadline(); ok && parent.Before(deadline) {
		deadline = parent
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	result, err := p.exchange(ctx, repositoryExchange{Remote: c.remote, Username: c.Username, Token: c.Token, Ref: ref,
		Expected: expected, IdentityOnly: identityOnly, Expires: deadline})
	if err != nil || ctx.Err() != nil || !time.Now().Before(deadline) {
		return repositoryObservation{}, unavailableSecret()
	}
	return result, nil
}

func (p *repositoryProbeClient) lookupGitHubWithCredential(ctx context.Context, name string, credential repositoryCredential) (RepositoryIdentity, error) {
	if credential.remote != "https://github.com/"+name+".git" || credential.purpose != "repository_probe" {
		return RepositoryIdentity{}, Forbidden()
	}
	result, err := p.privateExchange(ctx, credential, "", "", true)
	if err != nil {
		return RepositoryIdentity{}, err
	}
	if result.Identity == nil || result.Status != "verified" || result.Identity.CanonicalPath != name {
		return RepositoryIdentity{}, Unsupported("GitHub identity could not be verified.")
	}
	return *result.Identity, nil
}

func (s *Service) probeWithRepositorySecret(ctx context.Context, actor Actor, id, remote, ref, connection string, check bool) (RepositoryProbe, error) {
	var result RepositoryProbe
	var changed bool
	if !ValidID(connection) {
		return result, Invalid("A repository connection ID is required.")
	}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var project, repository string
		if err := tx.QueryRow(ctx, `SELECT project_id,repository_id FROM repository_secret_versions
			WHERE tenant_id=$1 AND user_id=$2 AND connection_id=$3 AND purpose='repository_probe' AND closed_at IS NULL`,
			actor.TenantID, actor.UserID, connection).Scan(&project, &repository); err != nil {
			return visibleError(err)
		}
		v, c, err := s.authorizeRepositorySecret(ctx, tx, actor, project, repository, "", "repository_probe", connection)
		if err != nil {
			return err
		}
		if id != "" && id != repository || remote != "" && remote != v.Remote {
			return Forbidden()
		}
		var instance, provider *string
		if err := tx.QueryRow(ctx, `SELECT r.provider_instance_id,r.provider_repo_id FROM project_repositories r WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=$3`,
			actor.TenantID, project, repository).Scan(&instance, &provider); err != nil {
			return visibleError(err)
		}
		result = RepositoryProbe{RepositoryID: &repository, PlatformHas: true, Status: "not_checked", CheckedAt: time.Now().UTC()}
		expected := ""
		if instance != nil && provider != nil {
			expected = (*instance) + ":" + (*provider)
			result.CanonicalIdentity = &expected
		}
		if !check {
			return nil
		}
		observation, err := s.repositoryProbe.privateExchange(ctx, c, ref, expected, false)
		if err != nil {
			return err
		}
		if _, err := s.repositorySecret(ctx, tx, actor, project, repository, v.Remote, "repository_probe", connection); err != nil {
			return err
		}
		if observation.Identity != nil {
			changed, err = retainProviderEvidence(ctx, tx, actor, *observation.Identity, connection, result.CheckedAt)
			if err != nil {
				return err
			}
			if observation.Conflict || changed {
				changed = true
				return audit(ctx, tx, Command{Actor: actor, RequestID: NewID("request")}, "secret.probe", connection, "identity_changed")
			}
			canonical := observation.Identity.canonical()
			result.CanonicalIdentity = &canonical
		}
		if observation.Identity == nil || observation.Status == "auth_required_or_not_found" || observation.Status == "forbidden" {
			if err := expireProviderEvidence(ctx, tx, actor, v.Remote, connection, result.CheckedAt); err != nil {
				return err
			}
			if observation.Status == "auth_required_or_not_found" || observation.Status == "forbidden" {
				result.CanonicalIdentity = nil
			}
		}
		result.Status = observation.Status
		result.CheckedAt = time.Now().UTC()
		return audit(ctx, tx, Command{Actor: actor, RequestID: NewID("request")}, "secret.probe", connection, result.Status)
	})
	if err != nil {
		return RepositoryProbe{}, err
	}
	if changed {
		return RepositoryProbe{}, identityChanged()
	}
	return result, nil
}

func (p *repositoryProbeClient) publicExchange(ctx context.Context, remote string, advertisement bool) (repositoryObservation, error) {
	deadline := time.Now().Add(10 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return p.exchange(ctx, repositoryExchange{Remote: remote, IdentityOnly: !advertisement, AdvertisementOnly: advertisement, Expires: deadline})
}
