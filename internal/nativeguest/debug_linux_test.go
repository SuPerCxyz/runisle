package nativeguest

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDebugAdapterPins(t *testing.T) {
	raw, err := os.ReadFile("../../versions.lock.json")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Native struct {
			Versions map[string]string `json:"debug_adapters"`
		} `json:"native_runtime"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	for _, adapter := range []struct{ name, prefix, expected string }{
		{"delve", "Version: ", delveVersion}, {"debugpy", "debugpy ", debugpyVersion},
	} {
		version := lock.Native.Versions[adapter.name]
		if version == "" || version != adapter.expected {
			t.Fatalf("%s probe and lock disagree", adapter.name)
		}
		if !matchesAdapterVersion("adapter\n"+adapter.prefix+version+"\n", adapter.prefix, version) {
			t.Fatal("locked adapter rejected")
		}
		for _, unverified := range []string{"", "0.0.1", version + ".1", version + "-dev", "invalid\n" + adapter.prefix + version} {
			if matchesAdapterVersion(adapter.prefix+unverified, adapter.prefix, version) {
				t.Fatalf("%s accepted an unverified version", adapter.name)
			}
		}
	}
}
