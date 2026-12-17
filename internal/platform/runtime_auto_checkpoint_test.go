package platform

import "testing"

func TestCheckpointIntervalBounds(t *testing.T) {
	var s Service
	if err := s.ConfigureCheckpointInterval(""); err != nil || s.checkpointSeconds() != 300 || checkpointGrace.Seconds() != 15 {
		t.Fatal("unexpected default periods")
	}
	for _, raw := range []string{"-1", "0", "29", "86401", "3.5", "none"} {
		if err := s.ConfigureCheckpointInterval(raw); err == nil || s.checkpointSeconds() != 300 {
			t.Fatal("invalid interval was applied")
		}
	}
	for _, raw := range []string{"30", "86400"} {
		if err := s.ConfigureCheckpointInterval(raw); err != nil {
			t.Fatal(err)
		}
	}
}
