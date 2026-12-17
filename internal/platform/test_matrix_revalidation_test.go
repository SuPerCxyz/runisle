package platform

import (
	"encoding/json"
	"testing"
	"time"

	"runisle/internal/runtime"
)

func TestMatrixCoverageAndJSONBRoundTrip(t *testing.T) {
	spec := testPlanSpec{Target: "target", TargetVersion: 1, Parallelism: 2, Timeout: 60, Matrix: testMatrixSpec{MaxCells: 2},
		Components: []testComponent{{Key: "runner", Role: "test_runner", Scope: EnvironmentScope{Kind: "project"}, TestCommand: json.RawMessage(`{}`)}}}
	preview := testPreview{Resolver: testMatrixResolver, ProjectID: "project", PlanID: "plan", CellCount: 1, RawCount: 1, RequiredSupported: 1,
		Budget: testBudget{Cells: 2, Parallelism: 1, Attempts: 1, Timeout: 60}}
	selections := []testSelection{}
	id, err := contentDigest([]any{"project", "plan", selections, "target"})
	if err != nil {
		t.Fatal(err)
	}
	route := json.RawMessage(`{"kind":"direct","base_url":"http://127.0.0.1:8080"}`)
	component := testComponentPlan{Key: "runner", Role: "test_runner", PlanID: ptrTestString("resolved"), RuntimeID: ptrTestString("host"),
		TemplateRevision: ptrTestString("image"), Capability: "supported"}
	preview.Cells = []testCell{{ID: "cell-" + id, PlanID: "fixed", Selections: selections, RunnerKey: "runner", RunnerPlan: component.PlanID,
		Required: true, TargetID: "target", TargetVersion: 1, Route: &route, Capability: "supported", Components: []testComponentPlan{component}}}
	preview.Hash, err = preview.digest()
	if err != nil {
		t.Fatal(err)
	}
	route = json.RawMessage(`{"base_url": "http://127.0.0.1:8080", "kind": "direct"}`)
	if err := preview.checkDigest(preview.Hash); err != nil {
		t.Fatalf("JSONB key order changed the digest: %v", err)
	}
	if err := preview.checkCoverage(spec); err != nil {
		t.Fatal(err)
	}
	if err := preview.checkBudget(spec, MatrixQuota{Cells: 1, Parallelism: 2, Attempts: 1, Timeout: 60}); err != nil {
		t.Fatal(err)
	}
	preview.Cells[0].Required = false
	if preview.checkCoverage(spec) == nil || preview.checkDigest(preview.Hash) == nil {
		t.Fatal("missing required cell passed validation")
	}
	preview.Cells[0].Required = true
	preview.Cells[0].Components[0].PlanID = nil
	if preview.checkCoverage(spec) == nil {
		t.Fatal("missing runner plan accepted")
	}
	preview.Cells[0].Components[0].PlanID = component.PlanID
	preview.Cells = append(preview.Cells, preview.Cells[0])
	preview.CellCount++
	if preview.checkCoverage(spec) == nil {
		t.Fatal("duplicate cell accepted")
	}
}

func TestMatrixPeakResourcesAndBudget(t *testing.T) {
	memory := peakMatrixDemand([]int{1024, 256, 1280}, 2)
	guests := peakMatrixDemand([]int{1, 2, 1}, 2)
	if memory != 2304 || guests != 3 {
		t.Fatalf("wrong peak matrix demand: %d, %d", memory, guests)
	}
	const disk = 1024
	host := NativeHost{Status: runtime.NativeHostStatus{Slots: 4, MemoryMiB: 8192, AvailableMemoryMiB: uint64(memory + guests*runtime.NativeVMMOverheadMiB),
		MaxGuestDiskMiB: 8192, GuestDiskBytes: disk, DiskAvailable: 4 * disk}, Reserved: 1, pending: 1}
	if !host.hasGuestCapacity(guests, memory) {
		t.Fatal("all components fit including VMM overhead")
	}
	host.Status.AvailableMemoryMiB--
	if host.hasGuestCapacity(guests, memory) {
		t.Fatal("full peak memory demand must fit")
	}
	host.Status.AvailableMemoryMiB++
	host.Status.DiskAvailable--
	if host.hasGuestCapacity(guests, memory) {
		t.Fatal("pending copies must count toward the matrix disk requirement")
	}
	spec := testPlanSpec{Matrix: testMatrixSpec{MaxCells: 200}, Parallelism: 5, Timeout: 100, Retry: &testRetryPolicy{Attempts: 2}}
	quota := MatrixQuota{Cells: 200, Parallelism: 100, Attempts: 5, Timeout: MaxTestSeconds}
	if _, err := matrixBudget(spec, 1, quota, false); err == nil {
		t.Fatal("untrusted parallelism exceeds the server maximum")
	}
	spec.Parallelism = 4
	if _, err := matrixBudget(spec, 25, quota, false); err == nil {
		t.Fatal("server cell cap bypassed")
	}
	got, err := matrixBudget(spec, 24, quota, false)
	if err != nil || got.Cells*got.Attempts != 48 || got.Parallelism != 4 {
		t.Fatalf("unexpected peak attempt count: %+v %v", got, err)
	}
}

func TestLegacyCellRebuild(t *testing.T) {
	build := func(expires time.Time, origin string) testCell {
		t.Helper()
		data, err := json.Marshal(nativeTestRoute{Kind: "managed_tunnel", BaseURL: origin, Expiration: &expires})
		if err != nil {
			t.Fatal(err)
		}
		route := json.RawMessage(data)
		return testCell{Route: &route, Capability: "supported", Components: []testComponentPlan{
			{Key: "app", PlanID: ptrTestString("fixed-app")}, {Key: "runner", PlanID: ptrTestString("fixed-runner")}}}
	}
	const origin = "http://app:8080"
	start := time.Unix(1000, 0).UTC()
	legacy := build(start, origin)
	digest, err := contentDigest([]any{"plan", "revision", legacy})
	if err != nil {
		t.Fatal(err)
	}
	legacy.PlanID = "cell-plan-" + digest
	refreshed := build(start.Add(time.Minute), origin)
	if checkLegacyCell(legacy, refreshed, "plan", "revision") == nil {
		t.Fatal("a retired private route survived a lease refresh")
	}
	direct := json.RawMessage(`{"kind":"direct","base_url":"http://127.0.0.1:3197"}`)
	one := testCell{Route: &direct, Capability: "supported", Components: []testComponentPlan{{Key: "runner", PlanID: ptrTestString("fixed-runner")}}}
	key, err := contentDigest([]any{"plan", "revision", one})
	if err != nil {
		t.Fatal(err)
	}
	saved := one
	saved.PlanID = "cell-plan-" + key
	if err := checkLegacyCell(saved, one, "plan", "revision"); err != nil {
		t.Fatal(err)
	}
	if checkLegacyCell(saved, one, "plan", "changed") == nil {
		t.Fatal("accepted nonmatching project revision")
	}
	changed := build(start, "http://other:8080")
	if checkLegacyCell(legacy, changed, "plan", "revision") == nil ||
		checkLegacyCell(legacy, refreshed, "plan", "another") == nil {
		t.Fatal("accepted changed route or project revision")
	}
	refreshed.Components[0].PlanID = ptrTestString("new-app")
	if checkLegacyCell(legacy, refreshed, "plan", "revision") == nil {
		t.Fatal("accepted different environment plan")
	}
}
