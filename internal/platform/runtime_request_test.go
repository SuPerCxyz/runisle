package platform

import (
	"encoding/json"
	"testing"
)

func TestDecodeSandboxCreateDiskSize(t *testing.T) {
	input, err := DecodeSandboxCreate(map[string]any{
		"project_id": "prj_test", "template_id": "template-test", "disk_size_mb": json.Number("2048"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.DiskSizeMB != 2048 {
		t.Fatalf("disk_size_mb was not decoded: %+v", input)
	}
	without, err := DecodeSandboxCreate(map[string]any{"project_id": "prj_test", "template_id": "template-test"})
	if err != nil || without.DiskSizeMB != 0 {
		t.Fatalf("omitted disk_size_mb mismatch: %+v %v", without, err)
	}
	if _, err := DecodeSandboxCreate(map[string]any{"project_id": "prj_test", "template_id": "template-test", "disk_size_mb": "bad"}); err == nil {
		t.Fatal("non-integer disk_size_mb accepted")
	}
}
