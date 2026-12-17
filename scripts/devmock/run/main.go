// Command run is an opt-in development simulation. No production configuration is read.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"runisle/internal/runtime"
	"runisle/scripts/devmock"
)

type report struct {
	Provider   string `json:"provider_kind"`
	Version    string `json:"adapter_version"`
	Simulation bool   `json:"simulation_only"`
	Receipt    string `json:"initial_receipt"`
	Recovered  bool   `json:"creation_found"`
	Readiness  string `json:"guest_readiness"`
	Execution  string `json:"process_exec"`
	Released   bool   `json:"released"`
}

func exercise(ctx context.Context, p runtime.Provider) (report, error) {
	result := report{Provider: p.Kind(), Version: devmock.Version, Simulation: true}
	if p.Kind() != devmock.Kind || p.VerifyScope(ctx) != nil {
		return result, errors.New("mock provider required")
	}
	created := runtime.CreateRequest{CreationKey: "demo", BuildRef: devmock.Build, CPUCount: 1, MemoryMB: 128, Timeout: time.Minute}
	if _, err := p.Create(ctx, created); !runtime.IsUncertain(err) {
		return result, errors.New("expected a missing creation receipt")
	}
	result.Receipt = "uncertain"
	observed, err := p.FindCreation(ctx, created.CreationKey)
	if err != nil {
		return result, err
	}
	result.Recovered = observed.ID != ""
	ref := runtime.Ref{ID: observed.ID, CreationKey: created.CreationKey}
	connected, err := p.Connect(ctx, ref, time.Second)
	if err != nil || connected.ID != ref.ID {
		return result, errors.New("ownership not confirmed")
	}
	ready, err := p.Probe(ctx, ref, "")
	if !runtime.IsUncertain(err) || ready.GuestAgentReady || ready.BuildVerified {
		return result, errors.New("unexpected Guest evidence")
	}
	result.Readiness = runtime.StatusUnverified
	var rejected *runtime.Error
	if _, err := p.Exec(ctx, ref, runtime.Command{Executable: "synthetic-command"}); !errors.As(err, &rejected) || rejected.Code != "UNSUPPORTED_CAPABILITY" {
		return result, errors.New("execution must be unavailable")
	}
	result.Execution = "unsupported"
	if err := p.Kill(ctx, ref); err != nil {
		return result, err
	}
	_, err = p.Get(ctx, ref)
	if !runtime.IsMissing(err) {
		return result, errors.New("could not confirm simulated removal")
	}
	result.Released = true
	return result, nil
}

func run(args []string) error {
	if len(args) != 1 || args[0] != "--simulate" {
		return errors.New("devmock is disabled unless --simulate is explicitly provided")
	}
	p, err := devmock.New(true, true)
	if err != nil {
		return err
	}
	snapshot, err := exercise(context.Background(), p)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(snapshot)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
