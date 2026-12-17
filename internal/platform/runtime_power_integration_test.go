package platform

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type powerHostFixture struct{ residentBudgetFixture }

func (*powerHostFixture) Fingerprint() string { return "native-power-reservation" }

func (*powerHostFixture) ObserveNativeHost(context.Context) (runtime.NativeHostStatus, error) {
	return runtime.NativeHostStatus{Agent: "test", Architecture: "amd64", Firecracker: runtime.NativeFirecrackerVersion,
		KVM: true, CPUCount: 2, MemoryMiB: 2048, AvailableMemoryMiB: 1024, Slots: 1,
		MaxGuestCPU: 2, MaxGuestMemoryMiB: 512, MaxGuestDiskMiB: 8192, GuestDiskBytes: 1 << 20, DiskAvailable: 1 << 20}, nil
}

func TestPostgresPowerReservation(t *testing.T) {
	s, ctx, cmd, _, _ := storageFixture(t)
	tenant := cmd.Actor.TenantID
	provider := new(powerHostFixture)
	binding := RuntimeBinding{TenantID: tenant, InstanceID: "power-host", TemplateRevisionID: "power-image",
		BuildRef: "sha256:" + strings.Repeat("b", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}
	if err := s.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	b := sandboxRecord{Sandbox: Sandbox{ProviderKind: runtime.NativeKind, TemplateRevisionID: binding.TemplateRevisionID,
		RuntimeInstanceID: binding.InstanceID}, ProviderIdentity: provider.Fingerprint(),
		BuildRef: binding.BuildRef, MarkerSHA256: binding.BuildMarkerSHA256, CreationKey: "start-request"}
	check := func(request, code string) {
		t.Helper()
		err := s.transaction(ctx, func(tx pgx.Tx) error {
			return s.checkPowerReservation(ctx, tx, tenant, request, b)
		})
		if code == "" && err != nil || code != "" && (err == nil || runtimeProblem(err).Code != code) {
			t.Fatalf("expected reservation result %q, got %v", code, err)
		}
	}
	change := func(query string) {
		t.Helper()
		if tag, err := s.pool.Exec(ctx, query, tenant); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("could not adjust power host: %v", err)
		}
	}
	if err := s.transaction(ctx, func(tx pgx.Tx) error { return admitNativePlacement(ctx, tx, binding, 1, 192, true) }); err != nil {
		t.Fatal(err)
	}
	change(`UPDATE native_hosts SET status=jsonb_set(status,'{disk_available_bytes}','0') WHERE tenant_id=$1`)
	check("start_request", "")
	check("other_request", "RUNTIME_OWNER_MISMATCH")
	b.MarkerSHA256 = strings.Repeat("c", 64)
	check("start_request", "RUNTIME_OWNER_MISMATCH")
	b.MarkerSHA256 = binding.BuildMarkerSHA256
	change(`UPDATE native_hosts SET last_heartbeat=clock_timestamp()-interval '1 minute' WHERE tenant_id=$1`)
	check("start_request", "NATIVE_HOST_UNKNOWN")
	change(`UPDATE native_hosts SET last_heartbeat=clock_timestamp(),provider_identity='other-host' WHERE tenant_id=$1`)
	check("start_request", "RUNTIME_OWNER_MISMATCH")
	change(`DELETE FROM native_hosts WHERE tenant_id=$1`)
	check("start_request", "NATIVE_HOST_UNKNOWN")
}
