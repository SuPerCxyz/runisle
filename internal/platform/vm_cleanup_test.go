package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"runisle/internal/runtime"
)

func TestVMCreateAutoCleanupValidation(t *testing.T) {
	root := VMFile{Name: "root.ext4", Size: 16 << 20}
	base := VMCreate{Name: "base", Source: &root, AutoCleanup: true}
	if err := base.validate("base"); err != nil {
		t.Fatalf("valid base auto cleanup rejected: %v", err)
	}
	custom := VMCreate{Name: "custom", Parent: "vmimg_parent", Script: "true"}
	if err := custom.validate("custom"); err != nil {
		t.Fatalf("custom build without auto cleanup rejected: %v", err)
	}
	custom.AutoCleanup = true
	if err := custom.validate("custom"); err == nil {
		t.Fatal("custom build accepted auto cleanup")
	}
}

func TestVMImageAutoCleanupRetry(t *testing.T) {
	expires := time.Now().Add(time.Hour)
	admin := Actor{TenantID: "tenant", UserID: "user", Role: "admin"}
	base := func() vmRow {
		return vmRow{tenant: admin.TenantID, actor: admin, VMImage: VMImage{
			ID: "vmimg_test", Kind: "base", State: "failed", ExpiresAt: &expires,
		}}
	}
	if err := checkVMAutoCleanup(base(), "retry", true); err != nil {
		t.Fatalf("failed base retry rejected: %v", err)
	}
	if err := checkVMAutoCleanup(base(), "publish", true); err == nil {
		t.Fatal("the non-retry action accepted auto cleanup")
	}
	if err := checkVMAutoCleanup(base(), "retry", false); err != nil {
		t.Fatalf("disabled auto cleanup rejected: %v", err)
	}
	for name, mutate := range map[string]func(*vmRow){
		"custom":  func(v *vmRow) { v.Kind = "custom" },
		"state":   func(v *vmRow) { v.State = "queued" },
		"receipt": func(v *vmRow) { v.receipt = &runtime.ImageReceipt{} },
		"revoked": func(v *vmRow) { v.State = "revoked" },
	} {
		v := base()
		mutate(&v)
		if err := checkVMAutoCleanup(v, "retry", true); err == nil {
			t.Fatalf("%s accepted auto cleanup", name)
		}
	}
	failed := base()
	if !slices.Contains(failed.actions(admin), "retry") {
		t.Fatal("failed base did not offer retry")
	}
	expired := base()
	expired.ExpiresAt = nil
	if slices.Contains(expired.actions(admin), "retry") {
		t.Fatal("expired failure offered retry")
	}
	failed.AutoCleanup = true
	view := failed.view(admin)
	if !view.AutoCleanup {
		t.Fatal("auto cleanup flag lost from revision view")
	}
	encoded, err := json.Marshal(view)
	if err != nil || !strings.Contains(string(encoded), `"auto_cleanup":true`) {
		t.Fatalf("auto cleanup flag missing from revision JSON: %s %v", encoded, err)
	}
	strict, err := json.Marshal(base().view(admin))
	if err != nil || strings.Contains(string(strict), "auto_cleanup") {
		t.Fatalf("disabled auto cleanup changed revision JSON: %s %v", strict, err)
	}
}
