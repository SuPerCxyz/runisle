package nativeguest

import "testing"

func TestRetiredGuestTestPort(t *testing.T) {
	a := &agent{}
	for _, action := range []string{"test_service_start", "test_port_accept", "test_port_connect", "test_port_bind", "test_port_export"} {
		if reply := a.dispatch(Request{Action: action}); reply.Error != "UNSUPPORTED_CAPABILITY" {
			t.Fatalf("unexpected reply for %s", action)
		}
	}
}
