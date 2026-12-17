package httpapi

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercise the retired V3 requests on a real running E2B sandbox. The
// supported network observation must remain unchanged after every denial.
func verifyLiveE2BIsolation(t *testing.T, ctx context.Context, server *testServer, client *mcp.ClientSession, id, token, foreign string) {
	t.Helper()
	box := "/api/v1/sandboxes/" + id
	one := map[string]any{"sandbox_id": id}
	initial := requestJSON(t, server, "GET", box+"/network", token, "", 0, nil, 200)
	if initial["mode"] != "disabled" || initial["network_policy_id"] != "isolated" {
		t.Fatal("default network was not isolated")
	}
	requestJSON(t, server, "GET", box+"/network", foreign, "", 0, nil, 404)
	assertRetiredIngress(t, server, id, token)
	assertRetiredIngress(t, server, id, foreign)
	callMCP(t, ctx, client, "sandbox_network_policy_set", map[string]any{"sandbox_id": id, "network_policy_id": "isolated-preview", "idempotency_key": "v3-replay"}, "error", "FEATURE_DISABLED")
	final := callMCP(t, ctx, client, "sandbox_network_get", one, "ok", "")
	if final["applied_generation"] == nil || final["mode"] != initial["mode"] || final["network_policy_id"] != initial["network_policy_id"] || final["applied_generation"] != initial["applied_generation"] {
		t.Fatal("retired request altered network policy")
	}
}
