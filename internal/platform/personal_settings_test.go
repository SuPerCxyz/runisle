package platform

import (
	"testing"

	"runisle/internal/runtime"
)

func TestPersonalPolicy(t *testing.T) {
	for _, name := range []string{"HOME", "PATH", "USER", "LD_PRELOAD", "GIT_CONFIG", "SSH_AUTH_SOCK", "DB_PASSWORD", "API_KEY", "RUNISLE_CONFIG", "PYTHONSTARTUP", "PIP_CONFIG_FILE"} {
		if validVariable(name) {
			t.Errorf("reserved: %s", name)
		}
	}
	for _, name := range []string{"LANG", "GOPROXY", "PYTHONPATH"} {
		if !validVariable(name) {
			t.Errorf("unavailable: %s", name)
		}
	}
	for _, content := range []string{"[include]\npath = data", "[core]\nhooksPath = x", "[credential]\nhelper = x", "[alias]\nx = !id"} {
		if runtime.ValidManagedContent(".gitconfig", content) {
			t.Fatal("unsupported git directive")
		}
	}
	p := profile{Enabled: true, Files: []storedFile{{runtime.HomeFile{Path: ".gitconfig", Content: "[user]\nname=Example\n"}, true}}, Variables: []variable{{"LANG", "C", true}, {"GOPROXY", "off", true}, {"PYTHONPATH", "/workspace/lib", true}}}
	v := personalBinding{Inherit: true, SkipFiles: []string{".gitconfig"}, SkipVariables: []string{"GOPROXY"}, Variables: []variable{{"LANG", "C.UTF-8", true}}}
	r := guestSettingsRow{}
	env, err := resolveSettings(p, v, &r)
	if err != nil || len(env) != 2 || env["LANG"] != "C.UTF-8" || env["PYTHONPATH"] != "/workspace/lib" || len(r.Files) != 0 {
		t.Fatal("override or exclusion")
	}
	v.SkipFiles = nil
	v.SkipVariables = nil
	v.Variables = nil
	env, err = resolveSettings(p, v, &r)
	if err != nil || len(env) != 3 || env["LANG"] != "C" || len(r.Files) != 1 {
		t.Fatal("restore inheritance")
	}
}
