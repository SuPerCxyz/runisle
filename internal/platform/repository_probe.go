package platform

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxRefAdvertisement = 4 << 20

type RepositoryProbe struct {
	RepositoryID      *string   `json:"repository_id"`
	PlatformHas       bool      `json:"platform_has_repository"`
	Status            string    `json:"remote_check_status"`
	CanonicalIdentity *string   `json:"canonical_identity"`
	CheckedAt         time.Time `json:"checked_at"`
	Refs              []string  `json:"refs,omitempty"`
}

type repositoryProbeClient struct {
	client   *http.Client
	origins  map[string]bool
	exchange func(context.Context, repositoryExchange) (repositoryObservation, error)
}

func (s *Service) ConfigureRepositoryProbe(origins string) error {
	configured := make(map[string]bool)
	for origin := range strings.SplitSeq(origins, ",") {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || !validRepositoryHost(u) || u.Path != "" ||
			u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return errors.New("repository probe origins must be exact HTTPS origins")
		}
		configured[repositoryOrigin(u)] = true
	}
	if len(configured) == 0 {
		return nil
	}
	transport := &http.Transport{DialContext: dialRepositoryHost, TLSHandshakeTimeout: 4 * time.Second, DisableKeepAlives: true,
		ResponseHeaderTimeout: 5 * time.Second, MaxResponseHeaderBytes: 32 << 10}
	s.repositoryProbe = &repositoryProbeClient{origins: configured, exchange: isolateRepositoryExchange, client: &http.Client{Transport: transport,
		Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	return nil
}

func validRepositoryHost(u *url.URL) bool {
	host := u.Hostname()
	if host == "" || strings.HasSuffix(host, ".") || strings.ContainsAny(host, " %\x00\\") {
		return false
	}
	if port := u.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 || strconv.Itoa(number) != port {
			return false
		}
	}
	return true
}

func repositoryOrigin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return "https://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

var blockedRepositoryNetworks = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"),
}

func routableRepositoryIP(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsGlobalUnicast() || address.IsPrivate() || address.IsLinkLocalUnicast() || address.Zone() != "" {
		return false
	}
	for _, blocked := range blockedRepositoryNetworks {
		if blocked.Contains(address) {
			return false
		}
	}
	return true
}

func dialRepositoryHost(ctx context.Context, network, endpoint string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		return nil, errors.New("invalid repository endpoint")
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return nil, errors.New("repository DNS lookup failed")
	}
	for _, address := range addresses {
		if !routableRepositoryIP(address) {
			return nil, errors.New("repository address is outside the public routing policy")
		}
	}
	dialer := net.Dialer{Timeout: 4 * time.Second}
	for _, address := range addresses {
		connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(address.Unmap().String(), port))
		if err == nil {
			return connection, nil
		}
	}
	return nil, errors.New("repository connection failed")
}

func (s *Service) probeRepository(ctx context.Context, actor Actor, a environmentArgs) (RepositoryProbe, error) {
	return s.probeRepositoryAtRef(ctx, actor, a, "")
}

func (s *Service) ProbeRepositoryRef(ctx context.Context, actor Actor, fields map[string]any, ref string) (RepositoryProbe, error) {
	if ref != "" && (len(ref) > 4096 || !utf8.ValidString(ref) || !strings.HasPrefix(ref, "refs/") || !gitRefPattern.MatchString(ref)) {
		return RepositoryProbe{}, Invalid("A normalized Git reference is required.")
	}
	return s.probeRepositoryAtRef(ctx, actor, fields, ref)
}

func (s *Service) probeRepositoryAtRef(ctx context.Context, actor Actor, a environmentArgs, ref string) (RepositoryProbe, error) {
	result := RepositoryProbe{Status: "not_checked", CheckedAt: time.Now().UTC()}
	id, remote := a.text("repository_id"), a.text("repository_url")
	if isLocalSource(remote) {
		return result, LocalSourceUnavailable()
	}
	check, _ := a["check_remote"].(bool)
	if (id == "" && remote == "") || (id != "" && !ValidID(id)) {
		return result, Invalid("A repository ID or remote URL is required.")
	}
	if connection := a.text("credential_connection_id"); connection != "" {
		return s.probeWithRepositorySecret(ctx, actor, id, remote, ref, connection, check)
	}
	if s.pool != nil {
		var err error
		actor, err = s.RevalidateActor(ctx, actor)
		if err != nil {
			return result, err
		}
	}
	var expectedIdentity *string
	var mapped bool
	if id != "" {
		var registered string
		var instance, provider *string
		err := s.pool.QueryRow(ctx, `SELECT r.id,r.provider_instance_id,r.provider_repo_id, EXISTS(SELECT 1 FROM repository_aliases a WHERE a.tenant_id=r.tenant_id AND a.project_id=r.project_id AND a.repository_id=r.id AND a.source='admin_mapping') FROM project_repositories r JOIN projects p ON (p.tenant_id,p.id)=(r.tenant_id,r.project_id)
			WHERE r.tenant_id=$1 AND r.id=$4 AND p.state NOT IN ('deleting','deleted') AND `+readProjectPermission,
			actor.TenantID, actor.UserID, actor.Role, id).Scan(&registered, &instance, &provider, &mapped)
		if err != nil {
			return result, visibleError(err)
		}
		result.RepositoryID, result.PlatformHas = &registered, true
		if instance != nil && provider != nil {
			value := (RepositoryIdentity{ProviderInstanceID: *instance, ProviderID: *provider}).canonical()
			expectedIdentity = &value
		}
	}
	if remote == "" {
		result.CanonicalIdentity = expectedIdentity
		return result, nil
	}
	if _, recognized := githubRepositoryPath(remote); !recognized && s.pool != nil {
		match, err := s.lookupAdminAlias(ctx, actor, remote, id)
		if err != nil {
			return result, err
		}
		if mapped && match == nil {
			return result, identityChanged()
		}
		if match != nil {
			result.CanonicalIdentity = &match.canonical
			result.RepositoryID, result.PlatformHas = match.repo, true
			if check && match.target == "" {
				return result, Invalid("Select one registered repository before probing a shared alias.")
			}
			if check {
				remote = match.target
			}
		}
	} else if mapped {
		return result, identityChanged()
	}
	if !check {
		if result.CanonicalIdentity != nil || aliasSSHAddress(remote) {
			return result, nil
		}
		if _, recognized := githubRepositoryPath(remote); recognized {
			return result, nil
		}
		_, err := parseRepositoryHTTPS(remote)
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	identity := s.repositoryProbe.githubIdentity(ctx, remote)
	if identity != nil {
		changed, err := s.observeProvider(ctx, actor, *identity, "", result.CheckedAt)
		if err != nil {
			return result, err
		}
		if changed {
			return result, identityChanged()
		}
		canonical := identity.canonical()
		if expectedIdentity != nil && *expectedIdentity != canonical {
			return result, identityChanged()
		}
		result.CanonicalIdentity = &canonical
		if result.RepositoryID == nil {
			registered, found, err := readVerifiedRepository(ctx, s.pool, actor, *identity)
			if err != nil {
				return result, err
			}
			result.RepositoryID, result.PlatformHas = registered, found
		}
		remote = "https://github.com/" + identity.CanonicalPath + ".git"
	}
	if name, ok := githubRepositoryPath(remote); ok && identity == nil && s.pool != nil {
		if err := s.expireObservedURL(ctx, actor, providerURL(name), "", result.CheckedAt); err != nil {
			return result, err
		}
	}
	if expectedIdentity != nil && identity == nil {
		return result, conflicts("SYNC_CONFLICT", "The supplied remote did not prove its stored repository identity.")
	}
	u, err := parseRepositoryHTTPS(remote)
	if err != nil {
		return result, err
	}
	if s.repositoryProbe == nil || !s.repositoryProbe.origins[repositoryOrigin(u)] {
		return result, Forbidden()
	}
	result.Status, result.Refs = s.repositoryProbe.discover(ctx, u)
	if identity != nil && (result.Status == "forbidden" || result.Status == "auth_required_or_not_found") {
		if err := s.expireObservedURL(ctx, actor, providerURL(identity.CanonicalPath), "", result.CheckedAt); err != nil {
			return result, err
		}
	}
	if ref != "" && (result.Status == "accessible_empty" || (result.Status == "accessible_with_refs" && !slices.Contains(result.Refs, ref))) {
		result.Status = "ref_not_found"
	}
	result.CheckedAt = time.Now().UTC()
	return result, nil
}

func parseRepositoryHTTPS(raw string) (*url.URL, error) {
	if strings.ContainsAny(raw, "?#") || len(raw) > 8192 || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 ||
		strings.ContainsAny(raw, "\\%") {
		return nil, Invalid("Invalid repository URL.")
	}
	u, err := url.Parse(raw)
	if err != nil || strings.HasSuffix(u.Host, ":") || u.Scheme != "https" || u.User != nil || !validRepositoryHost(u) ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path == "" || u.Path == "/" ||
		path.Clean(strings.TrimSuffix(u.Path, "/")) != strings.TrimSuffix(u.Path, "/") {
		return nil, Invalid("The repository probe requires an exact HTTPS URL without credentials, query, or fragment.")
	}
	return u, nil
}

func (p *repositoryProbeClient) discover(ctx context.Context, origin *url.URL) (string, []string) {
	if p.exchange != nil {
		if !p.origins[repositoryOrigin(origin)] {
			return "forbidden", nil
		}
		result, err := p.publicExchange(ctx, origin.String(), true)
		if err != nil {
			return "unreachable", nil
		}
		return result.Status, result.Refs
	}
	return p.discoverAuthorized(ctx, origin, "", "")
}

func (p *repositoryProbeClient) discoverAuthorized(ctx context.Context, origin *url.URL, user, token string) (string, []string) {
	u := *origin
	u.Path = strings.TrimSuffix(origin.Path, "/") + "/info/refs"
	u.RawQuery = "service=git-upload-pack"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "unknown", nil
	}
	request.Header.Set("Cache-Control", "no-store")
	if token != "" {
		request.SetBasicAuth(user, token)
	}
	res, err := p.client.Do(request)
	if err != nil {
		return "unreachable", nil
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusNotFound, http.StatusGone:
		return "auth_required_or_not_found", nil
	case http.StatusForbidden:
		return "forbidden", nil
	case http.StatusOK:
	default:
		if res.StatusCode >= 500 {
			return "unreachable", nil
		}
		return "unknown", nil
	}
	mediaType, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-git-upload-pack-advertisement" {
		return "unknown", nil
	}
	response, err := io.ReadAll(io.LimitReader(res.Body, maxRefAdvertisement+1))
	if err != nil || len(response) > maxRefAdvertisement {
		return "unknown", nil
	}
	refs, err := advertisedGitRefs(response)
	if err != nil {
		return "unknown", nil
	}
	if len(refs) == 0 {
		return "accessible_empty", nil
	}
	return "accessible_with_refs", refs
}

var gitRefPattern = regexp.MustCompile(`^[^[:space:]~^:?*\[\x00-\x1f\x7f\\]+$`)

func advertisedGitRefs(input []byte) ([]string, error) {
	data := string(input)
	next := func() (string, error) {
		if len(data) < 4 {
			return "", io.ErrUnexpectedEOF
		}
		n, err := strconv.ParseUint(data[:4], 16, 16)
		if err != nil || (n != 0 && (n < 4 || int(n) > len(data))) {
			return "", errors.New("invalid Git packet length")
		}
		if n == 0 {
			data = data[4:]
			return "", nil
		}
		var entry string
		entry, data = data[4:n], data[n:]
		return entry, nil
	}
	service, err := next()
	if err != nil || service != "# service=git-upload-pack\n" {
		return nil, errors.New("Git advertisement must identify upload-pack")
	}
	if flush, err := next(); err != nil || flush != "" {
		return nil, errors.New("Git advertisement must delimit the service prefix")
	}
	refs := make([]string, 0)
	for i := 0; ; i++ {
		entry, err := next()
		if err != nil {
			return nil, err
		}
		if entry == "" {
			if data != "" {
				return nil, errors.New("unexpected data after Git advertisement")
			}
			break
		}
		if i >= 1001 {
			return nil, errors.New("Git reference count exceeds limit")
		}
		if i == 0 {
			entry, _, _ = strings.Cut(entry, "\x00")
		}
		oid, ref, ok := strings.Cut(strings.TrimSuffix(entry, "\n"), " ")
		if length := len(oid); !ok || (length != 40 && length != 64) {
			return nil, errors.New("invalid advertised Git object ID")
		}
		if _, err := hex.DecodeString(oid); err != nil {
			return nil, errors.New("invalid advertised Git object ID")
		}
		if ref == "capabilities^{}" && strings.Trim(oid, "0") == "" {
			continue
		}
		ref = strings.TrimSuffix(ref, "^{}")
		if len(ref) > 4096 || !utf8.ValidString(ref) || (ref != "HEAD" && !strings.HasPrefix(ref, "refs/")) || !gitRefPattern.MatchString(ref) {
			return nil, fmt.Errorf("invalid advertised Git reference")
		}
		if ref != "HEAD" {
			refs = append(refs, ref)
		}
	}
	slices.Sort(refs)
	return slices.Compact(refs), nil
}
