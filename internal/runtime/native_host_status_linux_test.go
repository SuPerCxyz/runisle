package runtime

import (
	"encoding/json"
	"testing"
)

func TestNativeHostOwnershipIncludesDebugCapabilities(t *testing.T) {
	host := &Native{fingerprint: "pinned", build: "build", cfg: NativeConfig{DebugTools: []string{"delve", "debugpy"}}}
	desc := host.NativeHostDescription()
	req := nativeRequest{Action: "status", nativeHostOwner: nativeHostOwner{ExpectedDescription: desc}}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var copy nativeRequest
	if err := json.Unmarshal(body, &copy); err != nil || !host.matchesHost(copy.nativeHostOwner) {
		t.Fatalf("ownership did not survive RPC round trip: %v", err)
	}
	copy.ExpectedDescription.DebugTools[0] = "unknown"
	if reply := host.handleHost(t.Context(), copy); reply.Error == nil || reply.Error.Code != "RUNTIME_OWNER_MISMATCH" {
		t.Fatal("changed capability set passed owner validation")
	}
	if reply := host.handleHost(t.Context(), nativeRequest{Action: "create"}); reply.Error == nil || reply.Error.Code != "RUNTIME_OWNER_MISMATCH" {
		t.Fatal("ownerless creation was accepted")
	}
}
