package platform

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"
)

// RepositorySecretSource is accepted only from a private deployment manifest.
// No API input supplies a file path, username, host, credential or target.
type RepositorySecretSource struct {
	ID         string    `json:"source_id"`
	Tenant     string    `json:"tenant_id"`
	User       string    `json:"user_id"`
	Project    string    `json:"project_id"`
	Repository string    `json:"repository_id"`
	Remote     string    `json:"repository_url"`
	Name       string    `json:"remote_name"`
	Purpose    string    `json:"purpose"`
	Username   string    `json:"username"`
	File       string    `json:"token_file"`
	Expires    time.Time `json:"expires_at"`
	Provision  bool      `json:"provision_for_import,omitempty"`
}

type RepositorySecretOption struct {
	ID         string    `json:"source_id"`
	User       string    `json:"user_id"`
	Project    string    `json:"project_id"`
	Repository string    `json:"repository_id"`
	Remote     string    `json:"repository_url"`
	Name       string    `json:"remote_name"`
	Purpose    string    `json:"purpose"`
	Expires    time.Time `json:"expires_at"`
}

type RepositorySecret struct {
	RepositorySecretOption
	ID        string     `json:"credential_connection_id"`
	Ref       string     `json:"secret_ref"`
	Version   int        `json:"version"`
	State     string     `json:"state"`
	Activated time.Time  `json:"activated_at"`
	Closed    *time.Time `json:"closed_at"`
}

type repositorySecretVersion struct {
	RepositorySecret
	Membership  int
	Grant       string
	Fingerprint []byte
	Config      string
}

type repositoryCredential struct {
	Username string `json:"-"`
	Token    string `json:"-"`
	Version  int    `json:"-"`
	purpose  string
	expires  time.Time
	remote   string
}

func (repositoryCredential) String() string   { return "[private]" }
func (repositoryCredential) GoString() string { return "[private]" }

type repositoryLink struct {
	Ref, Remote, SecretRef string
	Version                int
}

func (source RepositorySecretSource) option() RepositorySecretOption {
	return RepositorySecretOption{ID: source.ID, User: source.User, Project: source.Project, Repository: source.Repository,
		Remote: source.Remote, Name: source.Name, Purpose: source.Purpose, Expires: source.Expires.UTC().Truncate(time.Microsecond)}
}

var repositoryName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
var repositoryToken = regexp.MustCompile(`^[!-~]{20,}$`)
var repositoryPath = regexp.MustCompile(`^/[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`)

func (s *Service) ConfigureRepositorySecrets(sources []RepositorySecretSource) error {
	invalid := errors.New("invalid repository credential policy")
	if len(sources) == 0 || len(sources) > 512 || s.repositoryProbe == nil || s.repositorySecrets != nil {
		return invalid
	}
	out := make(map[string]RepositorySecretSource, len(sources))
	for _, source := range sources {
		u, err := parseRepositoryHTTPS(source.Remote)
		if err != nil || u.String() != source.Remote || u.Host != strings.ToLower(u.Host) || !s.repositoryProbe.origins[repositoryOrigin(u)] ||
			len(u.Path) > 2048 || !repositoryPath.MatchString(u.Path) || strings.HasSuffix(u.Path, "/") || !repositoryName.MatchString(source.Name) ||
			!ValidID(source.User) || !ValidID(source.Project) || !ValidID(source.Repository) || !ValidID(source.ID) || !ValidID(source.Tenant) ||
			!repositoryName.MatchString(source.Username) || source.Expires.IsZero() || !filepath.IsAbs(source.File) || filepath.Clean(source.File) != source.File ||
			!slices.Contains([]string{"repository_probe", "repository_push"}, source.Purpose) || source.Provision && source.Purpose != "repository_probe" {
			return invalid
		}
		if u.Hostname() == githubCloudInstance {
			repo, ok := githubRepositoryPath(source.Remote)
			if !ok || source.Remote != "https://github.com/"+repo+".git" || !allowsGitHubCloud(s.repositoryProbe) {
				return invalid
			}
		}
		key := source.Tenant + "/" + source.ID
		if _, found := out[key]; found {
			return invalid
		}
		out[key] = source
	}
	s.repositorySecrets = out
	return nil
}

func unavailableSecret() *Error {
	return conflicts("CREDENTIAL_UNAVAILABLE", "The repository credential is absent, expired, rotated or outside its authorized scope.")
}

func (s *Service) ConfigureRepositorySecretsFile(path string) error {
	raw, err := readRepositorySecretFile(path, 512<<10)
	if err != nil {
		return err
	}
	var sources []RepositorySecretSource
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&sources) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		return errors.New("invalid repository credentials manifest")
	}
	return s.ConfigureRepositorySecrets(sources)
}

func readRepositorySecretFile(path string, maxBytes int64) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", unavailableSecret()
	}
	// Bind every directory lookup to its parent fd. The final directory and
	// credential are private to the service; reject hard links and special files.
	const traverse = unix.O_PATH | unix.O_NOFOLLOW | unix.O_DIRECTORY | unix.O_CLOEXEC
	fd, err := unix.Open("/", traverse, 0)
	if err != nil {
		return "", unavailableSecret()
	}
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Dir(path), "/"), "/") {
		child, err := unix.Openat(fd, part, traverse, 0)
		unix.Close(fd)
		if err != nil {
			return "", unavailableSecret()
		}
		fd = child
	}
	defer unix.Close(fd)
	if _, ok := privateOwned(fd, unix.S_IFDIR); !ok {
		return "", unavailableSecret()
	}
	child, err := unix.Openat(fd, filepath.Base(path), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", unavailableSecret()
	}
	f := os.NewFile(uintptr(child), "repository-credential")
	defer f.Close()
	info, ok := privateOwned(child, unix.S_IFREG)
	if !ok || info.Mode&0700 != 0600 || info.Nlink != 1 || info.Size > maxBytes {
		return "", unavailableSecret()
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return "", unavailableSecret()
	}
	return string(data), nil
}

func readRepositoryToken(path string) (string, error) {
	data, err := readRepositorySecretFile(path, 4097)
	token := strings.TrimSuffix(data, "\n")
	if err != nil || len(token) > 4096 || !repositoryToken.MatchString(token) {
		return "", unavailableSecret()
	}
	return token, nil
}

func (source RepositorySecretSource) material() (repositoryCredential, []byte, error) {
	if !time.Now().Before(source.Expires) {
		return repositoryCredential{}, nil, unavailableSecret()
	}
	token, err := readRepositoryToken(source.File)
	if err != nil {
		return repositoryCredential{}, nil, err
	}
	// Do not serialize, publish or log this private high-entropy token fingerprint.
	digest := sha256.Sum256([]byte(token))
	return repositoryCredential{Username: source.Username, Token: token}, digest[:], nil
}

func projectSecretGrant(ctx context.Context, tx pgx.Tx, tenant string, scope RepositorySecretOption) (int, string, error) {
	return repositoryPrincipal(ctx, tx, tenant, scope, false)
}

func repositoryPrincipal(ctx context.Context, tx pgx.Tx, tenant string, scope RepositorySecretOption, provision bool) (int, string, error) {
	var membership int
	var role, owner string
	statement := `SELECT m.version,m.role,p.owner_id FROM tenant_memberships m JOIN projects p ON p.tenant_id=m.tenant_id
		WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.revoked_at IS NULL AND m.role IN ('admin','member')
		AND p.id=$3 AND p.state='active'`
	if provision {
		statement += ` AND p.kind IN ('git','mixed') AND NOT EXISTS(SELECT 1 FROM project_repositories r
		WHERE (r.tenant_id,r.project_id,r.id)=(p.tenant_id,p.id,$4) AND r.connector_id<>'@remote') FOR SHARE OF m,p`
	} else {
		statement += ` AND EXISTS (SELECT 1 FROM project_repositories r
		WHERE (r.tenant_id,r.project_id,r.id)=(p.tenant_id,p.id,$4) FOR SHARE OF r) FOR SHARE OF m,p`
	}
	err := tx.QueryRow(ctx, statement, tenant, scope.User, scope.Project, scope.Repository).Scan(&membership, &role, &owner)
	if err != nil {
		return 0, "", visibleError(err)
	}
	grant := "admin"
	if role != "admin" {
		grant = "owner"
		if owner != scope.User {
			err = tx.QueryRow(ctx, `SELECT secret_grant_id::text FROM project_members
			WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3 AND role='editor' FOR SHARE`, tenant, scope.Project, scope.User).Scan(&grant)
			if err != nil {
				return 0, "", visibleError(err)
			}
		}
	}
	return membership, grant, nil
}

const secretVersionFields = `SELECT v.ref_id,v.connection_id,v.version,v.source_id,v.project_id,v.repository_id,v.user_id,v.remote_name,v.remote_url,v.purpose,
	v.activated_at,v.expires_at,v.closed_at,coalesce(v.ended_by,'active'),v.membership_version,v.project_grant,v.private_fingerprint,v.private_config
	FROM repository_secret_versions v JOIN secret_refs k ON (k.tenant_id,k.id)=(v.tenant_id,v.ref_id)
	WHERE v.tenant_id=$1`
const secretCurrent = ` AND k.version=v.version AND v.closed_at IS NULL AND k.revoked_at IS NULL`

func scanRepositorySecret(row pgx.Row) (repositorySecretVersion, error) {
	var v repositorySecretVersion
	err := row.Scan(&v.Ref, &v.ID, &v.Version, &v.RepositorySecretOption.ID, &v.Project, &v.Repository, &v.User, &v.Name, &v.Remote, &v.Purpose,
		&v.Activated, &v.Expires, &v.Closed, &v.State, &v.Membership, &v.Grant, &v.Fingerprint, &v.Config)
	v.Expires = v.Expires.UTC()
	return v, visibleError(err)
}

func privateSourceHash(source RepositorySecretSource) string {
	values := []any{source.option(), source.Username}
	if source.Provision {
		values = append(values, "remote-import")
	}
	digest, _ := contentDigest(values)
	return digest
}

func (s *Service) activeSecret(ctx context.Context, tx pgx.Tx, tenant string, v repositorySecretVersion) (repositoryCredential, error) {
	source, ok := s.repositorySecrets[tenant+"/"+v.RepositorySecretOption.ID]
	if !ok || v.Closed != nil || privateSourceHash(source) != v.Config || source.option() != v.RepositorySecretOption {
		return repositoryCredential{}, unavailableSecret()
	}
	version, grant, err := projectSecretGrant(ctx, tx, tenant, v.RepositorySecretOption)
	if err != nil || version != v.Membership || grant != v.Grant {
		return repositoryCredential{}, unavailableSecret()
	}
	credential, hash, err := source.material()
	if err != nil || subtle.ConstantTimeCompare(hash, v.Fingerprint) != 1 {
		return repositoryCredential{}, unavailableSecret()
	}
	credential.Version = v.Version
	credential.purpose = v.Purpose
	credential.expires = v.Expires
	credential.remote = v.Remote
	return credential, nil
}

func (s *Service) authorizeRepositorySecret(ctx context.Context, tx pgx.Tx, actor Actor, project, repository, name, purpose, ref string) (repositorySecretVersion, repositoryCredential, error) {
	var none repositorySecretVersion
	var noCred repositoryCredential
	live, err := currentActor(ctx, tx, actor)
	if err != nil {
		return none, noCred, err
	}
	if live.Role == "viewer" || !ValidID(project) || !ValidID(repository) || (name == "" && ref == "") {
		return none, noCred, Forbidden()
	}
	v, err := scanRepositorySecret(tx.QueryRow(ctx, secretVersionFields+secretCurrent+` AND v.project_id=$2 AND v.repository_id=$3
		AND v.user_id=$4 AND v.purpose=$5 AND ($6::text='' OR v.remote_name=$6) AND ($7::text='' OR v.connection_id=$7)
		FOR SHARE OF k,v`, live.TenantID, project, repository, live.UserID, purpose, name, ref))
	if err != nil {
		return none, noCred, err
	}
	credential, err := s.activeSecret(ctx, tx, live.TenantID, v)
	if err != nil {
		return none, noCred, err
	}
	var expiry time.Time
	if err = tx.QueryRow(ctx, `SELECT expires_at FROM api_keys WHERE tenant_id=$1 AND id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, live.TenantID, live.KeyID).Scan(&expiry); err != nil {
		return none, noCred, Unauthorized()
	}
	if expiry.Before(credential.expires) {
		credential.expires = expiry
	}
	return v, credential, nil
}

func (s *Service) repositoryConnection(ctx context.Context, tx pgx.Tx, actor Actor, project, repository, name, purpose string) (repositoryLink, error) {
	if name == "" {
		name = "origin"
	}
	v, _, err := s.authorizeRepositorySecret(ctx, tx, actor, project, repository, name, purpose, "")
	if err != nil {
		return repositoryLink{}, err
	}
	return repositoryLink{Ref: v.ID, SecretRef: v.Ref, Remote: v.Remote, Version: v.Version}, nil
}

func (s *Service) repositorySecret(ctx context.Context, tx pgx.Tx, actor Actor, project, repository, remote, purpose, ref string) (repositoryCredential, error) {
	v, credential, err := s.authorizeRepositorySecret(ctx, tx, actor, project, repository, "", purpose, ref)
	if err != nil {
		return repositoryCredential{}, err
	}
	if remote != v.Remote {
		return repositoryCredential{}, Forbidden()
	}
	return credential, nil
}

func (s *Service) HasRepositorySecret(actor Actor, purpose string) bool {
	for _, source := range s.repositorySecrets {
		if source.Tenant == actor.TenantID && source.User == actor.UserID && source.Purpose == purpose && time.Now().Before(source.Expires) {
			return true
		}
	}
	return false
}
