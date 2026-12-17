package platform

import "runisle/internal/nativeguest"

// Mirror the deployed Guest limits in bytes, after environment activation.
// Personal variables are not persisted in the operation payload.
func checkNativeCommand(c GuestAction) error {
	if len(c.Executable) > 4096 || len(c.Args) > 256 || len(c.Environment) > 256 {
		return Invalid("Native executable, argument count or environment count exceeds the Guest limit.")
	}
	total := 2*len(c.Executable) + len(c.WorkingDir)
	for _, arg := range c.Args {
		if len(arg) > 16384 {
			return Invalid("A Native argument exceeds 16384 bytes.")
		}
		total += len(arg)
	}
	for name, value := range c.Environment {
		total += len(name) + len(value)
	}
	if total > nativeguest.MaxProgram {
		return Invalid("The combined Native command and environment exceed the Guest limit.")
	}
	return nil
}

// An operation can succeed while the program exits nonzero. Only a verified
// exit carries an exit code. Never infer a zero exit from an absent result.
func executionOutcome(e Execution) string {
	switch e.State {
	case "exited":
		if e.ExitCode == nil {
			return "unknown"
		}
		if *e.ExitCode != 0 {
			return "nonzero_exit"
		}
		return "succeeded"
	case "failed":
		switch valueOrEmpty(e.ErrorCode) {
		case "GUEST_EXEC_START_FAILED":
			return "start_failed"
		case "", "EXECUTION_OUTCOME_UNKNOWN", "PROVIDER_OUTCOME_UNKNOWN", "PROVIDER_UNAVAILABLE", "EXECUTION_CANCELLATION_UNVERIFIED", "PROVIDER_CANCELLATION_UNKNOWN", "GUEST_CLEANUP_UNVERIFIED":
			return "unknown"
		}
	}
	return e.State
}
