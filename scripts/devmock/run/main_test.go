package main

import (
	"testing"

	"runisle/internal/runtime"
	"runisle/scripts/devmock"
)

func TestExplicitSimulation(t *testing.T) {
	for _, args := range [][]string{nil, {"--simulate", "extra"}, {"--production"}} {
		if err := run(args); err == nil {
			t.Fatal("implicit simulator execution")
		}
	}
	p, err := devmock.New(true, true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := exercise(t.Context(), p)
	if err != nil || got.Provider != devmock.Kind || got.Version != devmock.Version || !got.Simulation ||
		got.Receipt != "uncertain" || !got.Recovered || got.Readiness != runtime.StatusUnverified ||
		got.Execution != "unsupported" || !got.Released {
		t.Fatalf("unexpected development simulation: %+v, %v", got, err)
	}
}
