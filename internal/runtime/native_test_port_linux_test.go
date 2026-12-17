package runtime

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRetiredNativeTestPort(t *testing.T) {
	for _, p := range []PrivateTestPorts{&Native{}, &NativeClient{}} {
		if p.PrivateTestCapacity() != (PrivateTestCapacity{}) || p.StartTestService(t.Context(), Ref{}, Command{}) == nil {
			t.Fatal("old service was accepted")
		}
		for _, export := range []bool{true, false} {
			if p.ConfigureTestPort(t.Context(), Ref{}, PrivateTestPort{}, export) == nil {
				t.Fatal("route was configured")
			}
			if port, err := p.OpenTestPort(t.Context(), Ref{}, PrivateTestPort{}, export); err == nil || port != nil {
				t.Fatal("route opened")
			}
		}
	}
	recorder := httptest.NewRecorder()
	(&Native{}).serveTestPort(t.Context(), recorder, nil)
	if recorder.Code != http.StatusGone {
		t.Fatalf("old endpoint status %d", recorder.Code)
	}
}
