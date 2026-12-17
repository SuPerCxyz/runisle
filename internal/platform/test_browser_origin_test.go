package platform

import "testing"

func TestNativeBrowserOriginDenial(t *testing.T) {
	denied, other := 3, 1
	for _, exit := range []Execution{
		{State: "exited", ExitCode: &other, Stderr: "TARGET_ORIGIN_DENIED"},
		{State: "exited", Stdout: "TARGET_ORIGIN_DENIED"},
		{State: "running", ExitCode: &denied},
		{State: "cancelled", ExitCode: &denied},
	} {
		if nativeBrowserDenied(exit) {
			t.Fatal("incomplete or unrelated receipt became a scope denial")
		}
	}
	if !nativeBrowserDenied(Execution{State: "exited", ExitCode: &denied}) {
		t.Fatal("a fixed runner denial was lost")
	}
	state, reason := nativeTestError(conflicts("TARGET_ORIGIN_DENIED", "unavailable"), false)
	if state != "blocked" || valueOrEmpty(reason) != "TARGET_ORIGIN_DENIED" {
		t.Fatal("scope refusal classified incorrectly")
	}
	job := testJob{}
	attempt := newTestAttempt()
	attempt.Cleanup.State = "completed"
	attempt.State, attempt.Error, attempt.FinishedAt = state, reason, testNow()
	job.setAttempt(attempt)
	if job.mayRetry(&testRetryPolicy{Attempts: 2, On: []string{"assertion_failed", "environment_error", "browser_disconnected", "artifact_error", "timed_out"}}) {
		t.Fatal("scope denial was retried")
	}
	if result := summarizeTestRun([]testJob{{State: "passed", Required: true}, job}); result.AllPassed || result.OptionalBad != 1 || !failedTestJob(job) {
		t.Fatal("an optional denied action bypassed the overall refusal")
	}
	job.Required = true
	if result := summarizeTestRun([]testJob{job}); result.AllPassed || result.Passed != 0 || result.Total != 1 {
		t.Fatal("required refusal was lost")
	}
	if state, _ := nativeTestError(conflicts("TARGET_ORIGIN_DENIED", "unavailable"), true); state != "cancelled" {
		t.Fatal("explicit cancellation was discarded")
	}
}
