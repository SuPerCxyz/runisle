package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"runisle/internal/runtime"
)

func TestVMMetadataRequiresEvidence(t *testing.T) {
	now := time.Now().UTC()
	end := now.Add(time.Hour)
	v := VMImage{Kind: "base", State: "published", Current: true, Size: 16 << 20, VerifiedAt: &now, ValidUntil: &end, RootSHA: "disk", KernelSHA: "kernel", ProbeSHA: "probe"}
	r := runtime.ImageReceipt{SizeBytes: v.Size, VerifiedAt: now, ColdBoots: 2, RootFSSHA256: v.RootSHA, KernelSHA256: v.KernelSHA, ProbeSHA256: v.ProbeSHA, GuestKernel: "linux", MeasuredTools: []runtime.ImageTool{{Name: "go", Version: "1.2", Executable: "/bin/go"}}}
	e := vmEvidence{Enabled: true, Verified: true, Expires: &end, Tools: []measuredEnvironmentTool{{selectedEnvironmentTool: selectedEnvironmentTool{Name: "go", Version: "1.2", Executable: "/bin/go"}, ProbeID: "probe"}}}
	for _, m := range []*VMMetadata{v.metadata(nil, e), v.metadata(&r, vmEvidence{})} {
		if m.Eligible || m.Verification != "unverified" || len(m.Tools) > 0 {
			t.Fatal("unproven candidate")
		}
	}
	r.MeasuredTools[0].Version = "2.0"
	if v.metadata(&r, e).Eligible {
		t.Fatal("contradictory tool evidence")
	}
}

func TestVMMetadataPagination(t *testing.T) {
	s, ctx, cmd, _, _ := storageFixture(t)
	a := cmd.Actor
	// Legacy rows exercise joins without a VM receipt, tag and status filters
	// and a size boundary far below the client's requested page length.
	_, err := s.pool.Exec(ctx, `INSERT INTO environment_images(tenant_id,id,template_revision_id,name,tags,status,artifact,platform,manifest_sha256)
 SELECT $1,'cat-'||lpad(n::text,3,'0'),'legacy-'||n,'demo',
 array[CASE WHEN n%3=0 THEN 'omit' ELSE 'keep' END],CASE WHEN n%5=0 THEN 'disabled' ELSE 'enabled' END,
 '{"kind":"firecracker"}','{"os":"linux","architecture":"amd64"}',repeat('a',64)
 FROM generate_series(1,90) n`, a.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.pool.Exec(ctx, `UPDATE environment_images SET declared_capabilities=array_fill(repeat('a',120),array[128]) WHERE tenant_id=$1`, a.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	args := environmentArgs{"limit": 200, "tag": "keep", "catalog_status": "enabled"}
	n, pages := 1, 0
	for {
		page, err := listEnvironmentImages(ctx, s.pool, a, args)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) == 0 || pages > 10 {
			t.Fatal("non-progressing cursor")
		}
		pages++
		for _, item := range page.Items {
			for n%3 == 0 || n%5 == 0 {
				n++
			}
			if item.ID != fmt.Sprintf("cat-%03d", n) || item.Revisions[0].Metadata != nil {
				t.Fatal("wrong item or invented VM")
			}
			n++
		}
		if page.Next == nil {
			break
		}
		if *page.Next != page.Items[len(page.Items)-1].ID {
			t.Fatal("skipped the byte-boundary item")
		}
		args["cursor"] = *page.Next
	}
	if n != 90 || pages < 2 {
		t.Fatalf("end=%d pages=%d", n, pages)
	}

	// Large in-flight upload progress must still fit as a whole item.
	raw, _ := json.Marshal(VMImage{VMAttributes: VMAttributes{Description: strings.Repeat("界", 1024)}, Source: &VMPart{Chunks: map[string]string{"0": strings.Repeat("a", 64)}}})
	_, err = s.pool.Exec(ctx, `INSERT INTO vm_image_revisions(tenant_id,id,image_id,revision,kind,owner_id,actor_id,key_id,state,document,script_sha256,reservation)
 SELECT $1,'vmimg_'||lpad(n::text,3,'0'),'vmseries_test',n,'base',$2,$2,$3,'uploading',
 $4::jsonb || jsonb_build_object('template_revision_id','vmimg_'||lpad(n::text,3,'0'),'revision_number',n,'image_id','vmseries_test','kind','base','name','test'),repeat('a',64),0
 FROM generate_series(1,80) n`, a.TenantID, a.UserID, a.KeyID, raw)
	if err != nil {
		t.Fatal(err)
	}
	cursor := ""
	n, pages = 0, 0
	for {
		page, err := s.VMImages(ctx, a, cursor, "vmseries_test", 200)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) == 0 || pages > 10 {
			t.Fatal("VM cursor stalled")
		}
		pages++
		for _, item := range page.Items {
			n++
			if item.ID != fmt.Sprintf("vmimg_%03d", n) || item.Metadata == nil || item.Metadata.Eligible || len(item.Source.Chunks) != 1 {
				t.Fatal("lost upload data or VM cursor")
			}
		}
		if page.Next == nil {
			break
		}
		cursor = *page.Next
	}
	if pages < 2 || n != 80 {
		t.Fatal("VM page boundary")
	}
}
