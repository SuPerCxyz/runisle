package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"strings"
	"testing"

	"runisle/internal/platform"
)

func TestSandboxArtifactDownloadHeaders(t *testing.T) {
	data := []byte("artifact download")
	sum := sha256.Sum256(data)
	item := platform.SandboxArtifact{ID: "guest-export_fixture", Filename: "result.bin", Size: int64(len(data)),
		SHA256: strings.ToLower(hexString(sum[:]))}
	recorder := httptest.NewRecorder()
	if err := writeSandboxArtifactHeaders(recorder, item); err != nil {
		t.Fatal(err)
	}
	headers := recorder.Header()
	if headers.Get("Content-Type") != "application/octet-stream" ||
		headers.Get("Content-Disposition") != `attachment; filename="result.bin"` ||
		headers.Get("Content-Length") != "17" ||
		headers.Get("Content-Digest") != "sha-256=:"+base64.StdEncoding.EncodeToString(sum[:])+":" ||
		headers.Get("X-Content-Type-Options") != "nosniff" ||
		headers.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("unexpected artifact download headers: %v", headers)
	}
	item.SHA256 = "invalid"
	if err := writeSandboxArtifactHeaders(recorder, item); err == nil {
		t.Fatal("invalid digest header accepted")
	}
}

func hexString(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(data)*2)
	for i, b := range data {
		out[i*2] = digits[b>>4]
		out[i*2+1] = digits[b&0xf]
	}
	return string(out)
}
