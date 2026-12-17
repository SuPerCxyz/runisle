package platform

import (
	"encoding/json"
	"testing"
)

func TestNativeRetiredRoutes(t *testing.T) {
	direct := json.RawMessage(`{"kind":"direct","base_url":"http://127.0.0.1:3181"}`)
	tunnel := json.RawMessage(`{"kind":"managed_tunnel"}`)
	alias := json.RawMessage(`{"kind":"direct","tunnel_id":"legacy"}`)
	if (testCell{Route: &direct, Components: []testComponentPlan{{Key: "runner"}}}).disabledTopology() {
		t.Fatal("rejected same-Guest application")
	}
	for _, cell := range []testCell{
		{Route: &tunnel}, {Route: &alias},
		{Route: &direct, Components: []testComponentPlan{{Key: "app"}, {Key: "runner"}}},
		{Route: &direct, Components: []testComponentPlan{{Key: "runner", ServiceBindings: []json.RawMessage{direct}}}},
	} {
		if !cell.disabledTopology() {
			t.Fatal("accepted retired test route")
		}
		cell.Capability = "supported"
		if _, err := testAllocationCell(testPreview{Cells: []testCell{cell}}, testJob{}); err == nil {
			t.Fatal("admitted disabled child")
		}
	}
}
