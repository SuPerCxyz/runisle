package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVMImageRetryBody(t *testing.T) {
	decode := func(raw string) (bool, error) {
		r := request{Request: httptest.NewRequest("POST", "/api/v1/vm-images/vmimg_test/retry", strings.NewReader(raw))}
		input, err := body[struct {
			AutoCleanup bool `json:"auto_cleanup"`
		}](r)
		return input.AutoCleanup, err
	}
	for raw, want := range map[string]bool{
		`{}`:                     false,
		`{"auto_cleanup":false}`: false,
		`{"auto_cleanup":true}`:  true,
	} {
		got, err := decode(raw)
		if err != nil || got != want {
			t.Fatalf("decode %s = %t, %v; want %t", raw, got, err, want)
		}
	}
	for _, raw := range []string{`{"auto_cleanup":"yes"}`, `{"auto_cleanup":true,"extra":1}`, `{"auto_cleanup":true} {}`, ``} {
		if _, err := decode(raw); err == nil {
			t.Fatalf("invalid retry body accepted: %s", raw)
		}
	}
}
