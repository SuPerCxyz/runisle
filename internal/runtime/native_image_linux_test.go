//go:build linux && amd64

package runtime

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNativeImageValidation(t *testing.T) {
	digest := strings.Repeat("f", 64)
	in := ImageRequest{TenantID: "studio", JobID: "vmimg_ab12", TemplateRevisionID: "vmimg_ab12", RuntimeInstanceID: "rocky-local", SourceSHA256: digest, SourceSize: 16 << 20}
	if err := checkImageInputs(in); err != nil {
		t.Fatal(err)
	}
	in.AutoCleanup = true
	if err := checkImageInputs(in); err != nil {
		t.Fatalf("base import auto cleanup rejected: %v", err)
	}
	in.AutoCleanup = false
	for _, mutate := range []func(*ImageRequest){
		func(p *ImageRequest) { p.JobID = "../other" },
		func(p *ImageRequest) { p.TemplateRevisionID = "vmimg_other" },
		func(p *ImageRequest) { p.TenantID = "../studio" },
		func(p *ImageRequest) { p.SourceSize = 8<<30 + 512 },
		func(p *ImageRequest) { p.SourceSize-- },
		func(p *ImageRequest) { p.Script = "not allowed with import" },
		func(p *ImageRequest) { p.BaseBuildRef = "sha256:" + digest },
	} {
		p := in
		mutate(&p)
		if checkImageInputs(p) == nil {
			t.Error("invalid raw input accepted")
		}
	}
	in.SourceSize = 0
	in.SourceSHA256 = ""
	in.BaseBuildRef = "sha256:" + digest
	in.Script = "true"
	pkg := ImagePackage{Name: "tool.deb", Size: 42, SHA256: digest}
	in.Packages = []ImagePackage{pkg}
	if err := checkImageInputs(in); err != nil {
		t.Fatal(err)
	}
	in.AutoCleanup = true
	if checkImageInputs(in) == nil {
		t.Fatal("custom build accepted auto cleanup")
	}
	in.AutoCleanup = false
	in.Packages = append(in.Packages, pkg)
	if checkImageInputs(in) == nil {
		t.Error("duplicate package name accepted")
	}
	in.Packages = in.Packages[:1]
	in.Packages[0].Name = "../tool"
	if checkImageInputs(in) == nil {
		t.Error("unsafe package name accepted")
	}
}
func TestNativeImageTrustedInput(t *testing.T) {
	store := t.TempDir()
	if err := os.Chmod(store, 0700); err != nil {
		t.Fatal(err)
	}
	n := Native{cfg: NativeConfig{ImageFactory: &NativeImageConfig{Store: store, UploadUID: os.Getuid()}}}
	req := ImageRequest{TenantID: "studio", JobID: "vmimg_demo"}
	name := filepath.Join(store, req.TenantID, req.JobID, "root.ext4")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Dir(name), 0700))
	data := []byte("test fixture")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	must(os.WriteFile(name, data, 0600))
	check := func(d string, want bool) {
		t.Helper()
		err := n.copyImageInput(context.Background(), req, "root.ext4", int64(len(data)), d, io.Discard)
		if (err == nil) != want {
			t.Fatalf("expected input accepted=%v; err=%v", want, err)
		}
	}
	check(digest, true)
	check(strings.Repeat("0", 64), false)
	must(os.Link(name, name+".link"))
	check(digest, false)
	must(os.Remove(name))
	must(os.Symlink(name+".link", name))
	check(digest, false)
}
func TestNativeImageReceiptIntegrity(t *testing.T) {
	digest := strings.Repeat("c", 64)
	n := Native{cfg: NativeConfig{Root: t.TempDir(), ImageFactory: &NativeImageConfig{TenantID: "studio", GuestAgentSHA256: digest}, Kernel: NativeAsset{SHA256: digest}}, fingerprint: digest, build: "sha256:" + digest}
	req := ImageRequest{TenantID: "studio", JobID: "vmimg_test"}
	dir := filepath.Join(n.imagesDir(), req.JobID)
	if _, err := n.imageRequest(context.Background(), "image_release", &req); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := n.imageRequest(context.Background(), "image_release", &req); err == nil {
		t.Fatal("corrupt image treated as absent")
	}
	if err := os.WriteFile(filepath.Join(dir, "root.ext4"), []byte("ok"), 0400); err != nil {
		t.Fatal(err)
	}
	r := ImageReceipt{SizeBytes: 2, MarkerSHA256: digest, KernelSHA256: digest, RootFSSHA256: digest, GuestAgentSHA256: digest, ColdBoots: 2}
	r.BuildRef = n.imageBuildRef(r)
	r.ProbeSHA256 = imageDigest(r)
	img := sealedImage{TenantID: req.TenantID, JobID: req.JobID, RequestDigest: imageDigest(req), Host: n.fingerprint, Receipt: r}
	if err := saveSealedImage(dir, img); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readImage(req.JobID); err != nil {
		t.Fatal(err)
	}
	img.Receipt.Distribution = "changed"
	if err := saveSealedImage(dir, img); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readImage(req.JobID); err == nil {
		t.Fatal("altered probe accepted")
	}
	img.Receipt = r
	if err := saveSealedImage(dir, img); err != nil {
		t.Fatal(err)
	}
	req.BaseBuildRef = "sha256:" + digest
	release := func() error { _, err := n.imageRequest(context.Background(), "image_release", &req); return err }
	if release() == nil {
		t.Fatal("accepted another build")
	}
	req.BaseBuildRef = r.BuildRef
	n.vms = map[string]*nativeVM{"busy": {image: nativeImage{build: r.BuildRef}}}
	if release() == nil {
		t.Fatal("released live guest")
	}
	delete(n.vms, "busy")
	if err := release(); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(n.imagesDir(), ".released-"+req.JobID)
	if err := os.Mkdir(gone, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gone, "part"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatal("release replay left disk data")
	}

}

func TestParseLegacyAgentDigests(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, raw := range []string{"", "   ", "\t\n"} {
		got, err := ParseLegacyAgentDigests("TEST_LEGACY", raw)
		if err != nil || len(got) != 0 {
			t.Fatalf("empty legacy value %q rejected: %v %v", raw, got, err)
		}
	}
	got, err := ParseLegacyAgentDigests("TEST_LEGACY", " "+first+" , "+second+", "+first+" ")
	if err != nil || !slices.Equal(got, []string{first, second}) {
		t.Fatalf("legacy parsing/trim/dedup mismatch: %v %v", got, err)
	}
	for _, raw := range []string{
		strings.Repeat("A", 64),
		"sha256:" + first,
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
		first + ",," + second,
		first + ",",
		"*",
		"../" + first,
	} {
		if _, err := ParseLegacyAgentDigests("TEST_LEGACY", raw); err == nil {
			t.Fatalf("invalid legacy value accepted: %q", raw)
		}
	}
	maximum := make([]string, 0, MaxLegacyAgentDigests)
	for i := 0; i < MaxLegacyAgentDigests; i++ {
		maximum = append(maximum, fmt.Sprintf("%064x", i+1))
	}
	got, err = ParseLegacyAgentDigests("TEST_LEGACY", strings.Join(append(maximum, maximum[0]), ", "))
	if err != nil || len(got) != MaxLegacyAgentDigests {
		t.Fatalf("legacy maximum with duplicate rejected: len=%d err=%v", len(got), err)
	}
	tooMany := append(slices.Clone(maximum), fmt.Sprintf("%064x", MaxLegacyAgentDigests+1))
	if _, err := ParseLegacyAgentDigests("TEST_LEGACY", strings.Join(tooMany, ",")); err == nil {
		t.Fatal("legacy digest limit exceeded")
	}
}

func TestNativeImageLegacyAgentConfig(t *testing.T) {
	digest := strings.Repeat("a", 64)
	valid := func() *NativeImageConfig {
		return &NativeImageConfig{
			Store: t.TempDir(), TenantID: "studio", RuntimeInstanceID: "fixture", UploadUID: 1,
			GuestAgentSHA256: digest, OutputAgentSHA256: strings.Repeat("b", 64),
			LegacyGuestAgentSHA256: []string{strings.Repeat("c", 64)}, LegacyOutputAgentSHA256: []string{strings.Repeat("d", 64)},
		}
	}
	if !valid().validAgents() {
		t.Fatal("valid legacy agent configuration rejected")
	}
	tooMany := make([]string, MaxLegacyAgentDigests+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("%064x", i+1)
	}
	for name, mutate := range map[string]func(*NativeImageConfig){
		"guest":       func(c *NativeImageConfig) { c.GuestAgentSHA256 = "" },
		"output":      func(c *NativeImageConfig) { c.OutputAgentSHA256 = "sha256:" + strings.Repeat("b", 64) },
		"legacyGuest": func(c *NativeImageConfig) { c.LegacyGuestAgentSHA256 = []string{strings.ToUpper(digest)} },
		"legacyOutput": func(c *NativeImageConfig) {
			c.LegacyOutputAgentSHA256 = []string{"*"}
		},
		"legacyEmpty": func(c *NativeImageConfig) { c.LegacyGuestAgentSHA256 = []string{""} },
		"legacyLimit": func(c *NativeImageConfig) { c.LegacyOutputAgentSHA256 = tooMany },
	} {
		c := valid()
		mutate(c)
		if c.validAgents() {
			t.Fatalf("invalid %s configuration accepted", name)
		}
		n := Native{cfg: NativeConfig{Root: t.TempDir(), ImageFactory: c, GracefulStop: true}}
		if err := n.loadImages(); err == nil {
			t.Fatalf("invalid %s configuration loaded images", name)
		}
	}
}

func TestNativeImageLegacyAgentReceipts(t *testing.T) {
	currentGuest := strings.Repeat("1", 64)
	currentOutput := strings.Repeat("2", 64)
	legacyGuest := strings.Repeat("3", 64)
	legacyOutput := strings.Repeat("4", 64)
	unlisted := strings.Repeat("5", 64)
	marker, kernel := strings.Repeat("6", 64), strings.Repeat("7", 64)
	cfg := &NativeImageConfig{TenantID: "studio", GuestAgentSHA256: currentGuest, OutputAgentSHA256: currentOutput,
		LegacyGuestAgentSHA256: []string{legacyGuest, legacyOutput}, LegacyOutputAgentSHA256: []string{legacyOutput}}
	n := Native{cfg: NativeConfig{Root: t.TempDir(), ImageFactory: cfg, Kernel: NativeAsset{SHA256: kernel}}, fingerprint: marker, build: "sha256:" + marker}
	if cfg.sealAgent() != currentOutput {
		t.Fatalf("sealAgent changed: %s", cfg.sealAgent())
	}
	seal := func(job, agent string) {
		t.Helper()
		dir := filepath.Join(n.imagesDir(), job)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "root.ext4"), []byte("ok"), 0400); err != nil {
			t.Fatal(err)
		}
		r := ImageReceipt{SizeBytes: 2, MarkerSHA256: marker, RootFSSHA256: marker, KernelSHA256: kernel, GuestAgentSHA256: agent, ColdBoots: 2}
		r.BuildRef = n.imageBuildRef(r)
		r.ProbeSHA256 = imageDigest(r)
		req := ImageRequest{TenantID: "studio", JobID: job}
		img := sealedImage{TenantID: "studio", JobID: job, RequestDigest: imageDigest(req), Host: marker, Receipt: r}
		if err := saveSealedImage(dir, img); err != nil {
			t.Fatal(err)
		}
	}
	for i, tc := range []struct {
		agent  string
		accept bool
	}{
		{currentGuest, true}, {currentOutput, true}, {legacyGuest, true}, {legacyOutput, true}, {unlisted, false},
	} {
		job := fmt.Sprintf("vmimg_legacy%d", i)
		seal(job, tc.agent)
		_, err := n.readImage(job)
		if (err == nil) != tc.accept {
			t.Fatalf("readImage agent %s accepted=%v err=%v", tc.agent, tc.accept, err)
		}
	}
	withoutLegacy := *cfg
	withoutLegacy.LegacyGuestAgentSHA256, withoutLegacy.LegacyOutputAgentSHA256 = nil, nil
	n.cfg.ImageFactory = &withoutLegacy
	job := "vmimg_legacy2"
	if _, err := n.readImage(job); err == nil {
		t.Fatal("unconfigured legacy digest accepted")
	}
}

func TestNativeImageHelperFailure(t *testing.T) {
	for _, tc := range []struct {
		line       string
		err        error
		installing bool
		code       string
	}{
		{"dirty\n", nil, false, "IMAGE_RUNTIME_DIR_NOT_EMPTY"},
		{"identity\n", nil, false, "IMAGE_IDENTITY_REJECTED"},
		{"cleanup\n", nil, false, "IMAGE_CLEANUP_FAILED"},
		{"dirty\n", nil, true, "IMAGE_RUNTIME_DIR_NOT_EMPTY"},
		{"identity\n", nil, true, "IMAGE_IDENTITY_REJECTED"},
		{"cleanup\n", nil, true, "IMAGE_CLEANUP_FAILED"},
		{"identity\n", io.EOF, false, "IMAGE_SEAL_FAILED"},
		{"dirty\n", io.ErrUnexpectedEOF, true, "IMAGE_SCRIPT_FAILED"},
		{"dirty", nil, false, "IMAGE_SEAL_FAILED"},
		{"identity\r\n", nil, false, "IMAGE_SEAL_FAILED"},
		{"dirty private-sentinel\n", nil, false, "IMAGE_SEAL_FAILED"},
		{"private-sentinel dirty\n", nil, false, "IMAGE_SEAL_FAILED"},
		{"identity private-sentinel\n", nil, false, "IMAGE_SEAL_FAILED"},
		{"private-sentinel identity\n", nil, true, "IMAGE_SCRIPT_FAILED"},
		{"private-sentinel\n", nil, true, "IMAGE_SCRIPT_FAILED"},
	} {
		got := imageHelperFailure([]byte(tc.line), tc.err, tc.installing)
		if got.Code != tc.code || got.Status != 422 || strings.Contains(got.Message, "private-sentinel") {
			t.Fatalf("expected %s, got %s", tc.code, got.Code)
		}
	}
}

func TestNativeImageHelperLineBoundary(t *testing.T) {
	for _, keyword := range []string{"dirty", "identity", "cleanup"} {
		for _, stream := range []string{"private-sentinel\n" + keyword + "\n", keyword + "\nprivate-sentinel\n"} {
			line, err := bufio.NewReader(strings.NewReader(stream)).ReadSlice('\n')
			got := imageHelperFailure(line, err, false)
			if strings.Contains(got.Error(), "private-sentinel") || (got.Code == "IMAGE_SEAL_FAILED") != strings.HasPrefix(stream, "private-sentinel") {
				t.Fatalf("response boundary error: %s", got.Code)
			}
		}
	}
}

func TestImageRequestAutoCleanupEncoding(t *testing.T) {
	base := ImageRequest{TenantID: "studio", JobID: "vmimg_cleanup", SourceSHA256: strings.Repeat("a", 64), SourceSize: 16 << 20}
	strict, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(strict), "AutoCleanup") {
		t.Fatalf("disabled auto cleanup changed the request encoding: %s", strict)
	}
	strictDigest := imageDigest(base)
	auto := base
	auto.AutoCleanup = true
	encoded, err := json.Marshal(auto)
	if err != nil || !strings.Contains(string(encoded), `"AutoCleanup":true`) {
		t.Fatalf("enabled auto cleanup missing from encoding: %s %v", encoded, err)
	}
	if imageDigest(auto) == strictDigest || imageDigest(base) != strictDigest {
		t.Fatal("auto cleanup did not change the request digest only when enabled")
	}
	var decoded ImageRequest
	if err := json.Unmarshal(encoded, &decoded); err != nil || !decoded.AutoCleanup {
		t.Fatalf("auto cleanup lost in request transport: %v", err)
	}
}
