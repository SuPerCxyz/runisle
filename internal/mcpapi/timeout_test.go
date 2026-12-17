package mcpapi

import (
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPRequestTimeoutAllowsSnapshotReclaimHashing(t *testing.T) {
	reclaim := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_snapshot_reclaim"}}
	if got := mcpRequestTimeout("tools/call", reclaim); got != 3*time.Minute {
		t.Fatalf("snapshot reclaim timeout = %s", got)
	}
	ordinary := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_list"}}
	if got := mcpRequestTimeout("tools/call", ordinary); got != 35*time.Second {
		t.Fatalf("ordinary tool timeout changed: %s", got)
	}
	save := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sandbox_artifact_save"}}
	if got := mcpRequestTimeout("tools/call", save); got != 6*time.Hour {
		t.Fatalf("artifact save timeout = %s", got)
	}
	if got := mcpRequestTimeout("tools/list", nil); got != 35*time.Second {
		t.Fatalf("non-call request timeout changed: %s", got)
	}
}
