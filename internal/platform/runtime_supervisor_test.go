package platform

import (
	"runisle/internal/runtime"
	"testing"
)

func TestEnvdCancellationRequiresRequest(t *testing.T) {
	unrequested := supervisedResult(runtime.Exit{Cancelled: true}, false)
	if unrequested.Cancelled || unrequested.ExecState != "failed" || unrequested.Problem == nil || unrequested.Problem.Code != "EXECUTION_CANCELLATION_UNVERIFIED" {
		t.Fatal("self-termination became a platform cancellation")
	}
	confirmed := supervisedResult(runtime.Exit{Cancelled: true}, true)
	if !confirmed.Cancelled || confirmed.ExecState != "cancelled" || confirmed.Problem != nil {
		t.Fatal("confirmed cancellation lost")
	}
	late := supervisedResult(runtime.Exit{Code: 221}, true)
	if late.Cancelled || late.ExecState != "exited" || late.Execution == nil || late.Execution.Code != 221 {
		t.Fatal("a late cancellation masked a real user exit")
	}
}
