package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

// Input and response are intentionally disjoint. Retaining a value requires its current digest.
type PersonalFileInput struct {
	HomeInput
	Enabled *bool `json:"enabled,omitempty"`
}
type VariableInput struct {
	Name    string  `json:"name"`
	Value   *string `json:"value,omitempty"`
	SHA256  string  `json:"sha256,omitempty"`
	Enabled *bool   `json:"enabled,omitempty"`
}
type VariableInfo struct {
	Name    string `json:"name"`
	Size    int    `json:"size_bytes"`
	SHA256  string `json:"sha256"`
	Enabled bool   `json:"enabled"`
}
type PersonalFileInfo struct {
	HomeFileInfo
	Enabled bool `json:"enabled"`
}
type PersonalInput struct {
	Enabled   *bool                `json:"enabled"`
	Files     *[]PersonalFileInput `json:"home_files"`
	Variables *[]VariableInput     `json:"variables"`
}
type PersonalSettings struct {
	Version   int                `json:"version"`
	Enabled   bool               `json:"enabled"`
	Files     []PersonalFileInfo `json:"home_files"`
	Variables []VariableInfo     `json:"variables"`
}
type storedFile struct {
	runtime.HomeFile
	Enabled bool
}
type variable struct {
	Name, Value string
	Enabled     bool
}

func (v variable) info() VariableInfo {
	h := sha256.Sum256([]byte(v.Value))
	return VariableInfo{v.Name, len(v.Value), hex.EncodeToString(h[:]), v.Enabled}
}

type profile struct {
	Version   int
	Enabled   bool
	Files     []storedFile
	Variables []variable
}

func (p profile) visible() PersonalSettings {
	out := PersonalSettings{p.Version, p.Enabled, []PersonalFileInfo{}, []VariableInfo{}}
	for _, f := range p.Files {
		out.Files = append(out.Files, PersonalFileInfo{HomeFileInfo{f.Path, len(f.Content), f.SHA256}, f.Enabled})
	}
	for _, v := range p.Variables {
		out.Variables = append(out.Variables, v.info())
	}
	return out
}
func readProfile(ctx context.Context, q queryRow, tenant, user string) (profile, error) {
	p := profile{Enabled: true}
	err := q.QueryRow(ctx, `SELECT version,enabled,files,variables FROM personal_guest_settings WHERE tenant_id=$1 AND user_id=$2`, tenant, user).Scan(&p.Version, &p.Enabled, &p.Files, &p.Variables)
	if err == pgx.ErrNoRows {
		return p, nil
	}
	return p, err
}

var variableName = regexp.MustCompile("^[A-Z][A-Z0-9_]{0,63}$")
var forbiddenVariable = regexp.MustCompile(`(^|_)(PASS(WORD|WD)?|TOKEN|SECRET|AUTH(ORIZATION)?|CREDENTIALS?|KEY|COOKIE|BEARER|PRIVATE|CERT|APIKEY|ACCESSKEY|PROXY_PASSWORD)(_|$)|^(BASH|LD_|DYLD_|RUNISLE_|GIT_|SSH_|SUDO_|ENV$|IFS$|PATH$|HOME$|TMPDIR$|TMP$|TEMP$|USER$|LOGNAME$|SHELL$|TERM$|PWD$|OLDPWD$|SHLVL$|PYTHON(HOME|STARTUP|INSPECT|BREAKPOINT)$|PIP_CONFIG_FILE$|NODE_OPTIONS$|PERL5OPT$|RUBYOPT$|JAVA_TOOL_OPTIONS$|PROMPT_COMMAND$|CDPATH$|GCONV_PATH$|LOCPATH$|GLIBC_TUNABLES$|BUNDLE_|SSLKEYLOGFILE$)`)

func validVariable(name string) bool {
	return variableName.MatchString(name) && !forbiddenVariable.MatchString(name)
}
func variables(in []VariableInput, old []variable) ([]variable, error) {
	if len(in) > 32 {
		return nil, Invalid("Too many variables.")
	}
	seen := map[string]bool{}
	result := []variable{}
	total := 0
	for _, item := range in {
		if !validVariable(item.Name) || seen[item.Name] {
			return nil, Invalid("Invalid, duplicate or reserved variable name.")
		}
		seen[item.Name] = true
		v := variable{Name: item.Name, Enabled: true}
		if item.Value == nil {
			found := false
			for _, prior := range old {
				if prior.Name == item.Name && prior.info().SHA256 == item.SHA256 {
					v = prior
					found = true
					break
				}
			}
			if !found {
				return nil, conflicts("HOME_FILE_CONFLICT", "The retained value has changed.")
			}
		} else {
			v.Value = *item.Value
			if item.SHA256 != "" || strings.TrimSpace(v.Value) == "" || len(v.Value) > 2048 || strings.ContainsAny(v.Value, "\r\n") || !runtime.ValidHomeContent(v.Value) {
				return nil, Invalid("Use bounded, non-sensitive single-line values.")
			}
		}
		if item.Enabled != nil {
			v.Enabled = *item.Enabled
		}
		total += len(v.Value)
		if total > 16384 {
			return nil, Invalid("Variables exceed 16 KiB.")
		}
		result = append(result, v)
	}
	return result, nil
}

func DecodePersonal(fields map[string]any) (PersonalInput, error) {
	var input PersonalInput
	b, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(b, &input) != nil || input.Enabled == nil && input.Files == nil && input.Variables == nil {
		return input, Invalid("Specify personal settings.")
	}
	return input, nil
}
func (s *Service) PersonalSettings(ctx context.Context, a Actor) (PersonalSettings, error) {
	p, err := readProfile(ctx, s.pool, a.TenantID, a.UserID)
	return p.visible(), err
}
func (s *Service) ChangePersonal(ctx context.Context, cmd Command, in PersonalInput, version int) (PersonalSettings, error) {
	return mutate(ctx, s, cmd, "personal.settings.set", []any{version, in}, func(tx pgx.Tx, a Actor) error {
		if a.Role != "admin" && a.Role != "member" {
			return Forbidden()
		}
		return nil
	}, func(tx pgx.Tx, a Actor) (PersonalSettings, error) {
		p, err := readProfile(ctx, tx, a.TenantID, a.UserID)
		if err != nil {
			return PersonalSettings{}, err
		}
		if p.Version != version {
			return PersonalSettings{}, StaleVersion()
		}
		if in.Enabled != nil {
			p.Enabled = *in.Enabled
		}
		if in.Files != nil {
			var input []HomeInput
			var old []runtime.HomeFile
			for _, f := range p.Files {
				old = append(old, f.HomeFile)
			}
			for _, f := range *in.Files {
				input = append(input, f.HomeInput)
			}
			files, err := homeFiles(input, old)
			if err != nil {
				return PersonalSettings{}, err
			}
			prev := p.Files
			p.Files = []storedFile{}
			for i, f := range files {
				x := (*in.Files)[i]
				enabled := true
				if x.Enabled != nil {
					enabled = *x.Enabled
				} else if x.Content == nil {
					for _, prior := range prev {
						if prior.Path == f.Path {
							enabled = prior.Enabled
						}
					}
				}
				p.Files = append(p.Files, storedFile{f, enabled})
			}
		}
		if in.Variables != nil {
			p.Variables, err = variables(*in.Variables, p.Variables)
			if err != nil {
				return PersonalSettings{}, err
			}
		}
		if p.Files == nil {
			p.Files = []storedFile{}
		}
		if p.Variables == nil {
			p.Variables = []variable{}
		}
		p.Version++
		tag, err := tx.Exec(ctx, `INSERT INTO personal_guest_settings(tenant_id,user_id,version,enabled,files,variables) VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(tenant_id,user_id) DO UPDATE SET version=excluded.version,enabled=excluded.enabled,files=excluded.files,variables=excluded.variables WHERE personal_guest_settings.version=excluded.version-1`, a.TenantID, a.UserID, p.Version, p.Enabled, p.Files, p.Variables)
		if err != nil {
			return PersonalSettings{}, err
		}
		if tag.RowsAffected() != 1 {
			return PersonalSettings{}, StaleVersion()
		}
		return p.visible(), audit(ctx, tx, cmd, "personal.settings.set", a.UserID, "updated")
	})
}

type personalBinding struct {
	Inherit                  bool
	Variables                []variable
	SkipFiles, SkipVariables []string
	Applied                  int
}

func binding(ctx context.Context, q queryRow, t, id string) (personalBinding, error) {
	var v personalBinding
	err := q.QueryRow(ctx, `SELECT inherit_personal,variables,exclude_files,exclude_variables,applied_version FROM sandbox_personal_settings WHERE tenant_id=$1 AND sandbox_id=$2`, t, id).Scan(&v.Inherit, &v.Variables, &v.SkipFiles, &v.SkipVariables, &v.Applied)
	if err == pgx.ErrNoRows {
		err = nil
	}
	return v, err
}
func (in GuestSettingsInput) personal() bool {
	return in.Inherit != nil || in.Variables != nil || in.SkipFiles != nil || in.SkipVariables != nil
}
func saveBinding(ctx context.Context, tx pgx.Tx, t, id string, in GuestSettingsInput, files []runtime.HomeFile) error {
	v, err := binding(ctx, tx, t, id)
	if err != nil {
		return err
	}
	if in.Inherit != nil {
		v.Inherit = *in.Inherit
	}
	if in.SkipFiles != nil {
		v.SkipFiles = *in.SkipFiles
	}
	if in.SkipVariables != nil {
		v.SkipVariables = *in.SkipVariables
	}
	if in.Variables != nil {
		v.Variables, err = variables(*in.Variables, v.Variables)
		if err != nil {
			return err
		}
	}
	if len(v.SkipFiles) > 8 || len(v.SkipVariables) > 32 {
		return Invalid("Too many exclusions.")
	}
	for i, name := range v.SkipFiles {
		if !runtime.ValidHomePath(name) || slices.Contains(v.SkipFiles[:i], name) {
			return Invalid("Invalid file exclusion.")
		}
		for _, f := range files {
			if name == f.Path {
				return Invalid("Cannot exclude a file override.")
			}
		}
	}
	for i, name := range v.SkipVariables {
		if !validVariable(name) || slices.Contains(v.SkipVariables[:i], name) {
			return Invalid("Invalid variable exclusion.")
		}
		for _, x := range v.Variables {
			if name == x.Name {
				return Invalid("Cannot exclude a variable override.")
			}
		}
	}
	if v.SkipFiles == nil {
		v.SkipFiles = []string{}
	}
	if v.SkipVariables == nil {
		v.SkipVariables = []string{}
	}
	if v.Variables == nil {
		v.Variables = []variable{}
	}
	_, err = tx.Exec(ctx, `INSERT INTO sandbox_personal_settings(tenant_id,sandbox_id,inherit_personal,variables,exclude_files,exclude_variables) VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(tenant_id,sandbox_id) DO UPDATE SET inherit_personal=excluded.inherit_personal, variables=excluded.variables,exclude_files=excluded.exclude_files,exclude_variables=excluded.exclude_variables`, t, id, v.Inherit, v.Variables, v.SkipFiles, v.SkipVariables)
	return err
}

// A boot snapshot stays on the control plane. Only file changes reach the Host.
// Subsequent commands reuse these variables, never the current profile.
type guestDelivery struct {
	runtime.GuestConfig
	owner          string
	inherit        bool
	profileVersion int
	environment    map[string]string
}

func resolveSettings(p profile, v personalBinding, r *guestSettingsRow) (map[string]string, error) {
	files := make([]HomeInput, 0, len(r.Files))
	env := map[string]string{}
	for _, f := range r.Files {
		files = append(files, HomeInput{Path: f.Path, Content: &f.Content})
	}
	if v.Inherit && p.Enabled {
		for _, f := range p.Files {
			if !f.Enabled || slices.Contains(v.SkipFiles, f.Path) || slices.ContainsFunc(r.Files, func(x runtime.HomeFile) bool { return x.Path == f.Path }) {
				continue
			}
			files = append(files, HomeInput{Path: f.Path, Content: &f.Content})
		}
		for _, x := range p.Variables {
			if x.Enabled && !slices.Contains(v.SkipVariables, x.Name) {
				env[x.Name] = x.Value
			}
		}
	}
	for _, x := range v.Variables {
		if x.Enabled {
			env[x.Name] = x.Value
		}
	}
	var input []VariableInput
	for name, value := range env {
		input = append(input, VariableInput{Name: name, Value: &value})
	}
	if _, err := variables(input, nil); err != nil {
		return nil, err
	}
	var err error
	r.Files, err = homeFiles(files, nil)
	return env, err
}

func bootProfile(ctx context.Context, tx pgx.Tx, t string, b sandboxRecord, r *guestSettingsRow, c *guestDelivery) error {
	v, err := binding(ctx, tx, t, b.ID)
	if err != nil {
		return err
	}
	if !supportsSettings(b) {
		if len(v.Variables) != 0 || len(r.Files) != 0 || len(r.LastFiles) != 0 {
			return Unsupported("An independent Native sandbox is required.")
		}
		return nil
	}
	c.owner = valueOrEmpty(b.Principal)
	var p profile
	if v.Inherit {
		p, err = readProfile(ctx, tx, t, c.owner)
		if err != nil {
			return err
		}
		c.inherit = true
		c.profileVersion = p.Version
	}
	c.environment, err = resolveSettings(p, v, r)
	if err != nil {
		return err
	}
	if r.Version == 0 && (p.Version > 0 || len(c.environment) > 0) {
		if err = saveGuestSettings(ctx, tx, Actor{TenantID: t, UserID: c.owner}, b.ID, b.ProjectID, guestSettingsRow{Policy: offlinePolicy()}, GuestSettingsInput{Outbound: &r.Policy}); err != nil {
			return err
		}
		saved, err := readGuestSettings(ctx, tx, t, b.ID)
		if err != nil {
			return err
		}
		saved.Files = r.Files
		*r = saved
	}
	return nil
}
func (c guestDelivery) checkVersion(ctx context.Context, tx pgx.Tx) error {
	if c.inherit {
		var version int
		err := tx.QueryRow(ctx, `SELECT version FROM personal_guest_settings WHERE tenant_id=$1 AND user_id=$2 FOR SHARE`, c.TenantID, c.owner).Scan(&version)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if version != c.profileVersion {
			return StaleVersion()
		}
	}
	return nil
}
func (c guestDelivery) confirm(ctx context.Context, tx pgx.Tx) error {
	if err := bindRepositories(ctx, tx, c); err != nil {
		return err
	}
	environment := c.environment
	if environment == nil {
		environment = map[string]string{}
	}
	_, err := tx.Exec(ctx, `UPDATE sandbox_personal_settings SET applied_version=$3,applied_env=$4 WHERE tenant_id=$1 AND sandbox_id=$2`, c.TenantID, c.SandboxID, c.profileVersion, environment)
	return err
}
func applyPersonalEnvironment(ctx context.Context, q queryRow, a Actor, b sandboxRecord, cmd *GuestAction) error {
	if !b.IsOwner {
		return Forbidden()
	}
	var env map[string]string
	err := q.QueryRow(ctx, `SELECT applied_env FROM sandbox_personal_settings WHERE tenant_id=$1 AND sandbox_id=$2`, a.TenantID, b.ID).Scan(&env)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if len(env) == 0 {
		return nil
	}
	for k, v := range cmd.Environment {
		env[k] = v
	}
	cmd.Environment = env
	return nil
}
