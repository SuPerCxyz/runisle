package httpapi

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

// This fixture drives the Host registry through the same observer interface as
// the production Host Agent. Only the PostgreSQL product test uses it.
type matrixHostFixture struct {
	*matrixProvider
	fixture *matrixGuestFixture
	slots   atomic.Int32
}

func (host *matrixHostFixture) ObserveNativeHost(context.Context) (runtime.NativeHostStatus, error) {
	host.fixture.mu.Lock()
	defer host.fixture.mu.Unlock()
	active := 0
	for _, instance := range host.fixture.instances {
		if instance.State == "running" {
			active++
		}
	}
	return runtime.NativeHostStatus{Agent: "matrix-fixture", Architecture: "amd64", KVM: true, Firecracker: runtime.NativeFirecrackerVersion,
		CPUCount: 8, MemoryMiB: 8192, AvailableMemoryMiB: 6144, Slots: int(host.slots.Load()), ActiveGuests: active,
		MaxGuestCPU: 4, MaxGuestMemoryMiB: 2048, MaxGuestDiskMiB: 8192, DiskAvailable: 8 << 30, GuestDiskBytes: 1 << 30}, nil
}

func (host *matrixHostFixture) assertMatrixAdmission(t *testing.T, ctx context.Context, server *testServer, db *pgx.Conn,
	owner platform.Actor, token, project, instance string, input schema) {
	t.Helper()
	path := "/api/v1/hosts/" + instance
	matrix := "/api/v1/test-runs"
	host.slots.Store(1)
	requestJSON(t, server, "POST", path+"/probe", token, "low-slots", 0, schema{}, 200)
	tooSmall := requestJSON(t, server, "POST", matrix, token, "reject-capacity", 1, input, 409)
	if tooSmall["code"] != "ENVIRONMENT_REVALIDATION_REQUIRED" || !strings.Contains(tooSmall["message"].(string), "Guest slots") {
		t.Fatalf("consumed the last available slot before aggregate capacity admission: %v", tooSmall)
	}
	host.slots.Store(4)
	requestJSON(t, server, "POST", path+"/probe", token, "restored-slots", 0, schema{}, 200)
	requestJSON(t, server, "PATCH", path+"/scheduling", token, "drain-matrix", 1, schema{"scheduling": "draining"}, 200)
	blocked := requestJSON(t, server, "POST", matrix, token, "reject-drain", 1, input, 409)
	if blocked["code"] != "ENVIRONMENT_REVALIDATION_REQUIRED" || !strings.Contains(blocked["message"].(string), "draining") {
		t.Fatalf("a drained host accepted a frozen matrix: %v", blocked)
	}
	requestJSON(t, server, "PATCH", path+"/scheduling", token, "resume-matrix", 2, schema{"scheduling": "active"}, 200)
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM operations WHERE tenant_id=$1 AND project_id=$2 AND (kind='test.run' OR parent_test_operation_id IS NOT NULL)`, owner.TenantID, project).Scan(&count); err != nil || count != 0 {
		t.Fatalf("capacity or drain block created a test operation: %d %v", count, err)
	}
}
