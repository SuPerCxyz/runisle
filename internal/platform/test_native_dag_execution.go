package platform

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
)

// The historical worker path is retained only for per-component cleanup.
func (s *Service) cleanupNativeDAG(ctx context.Context, claim *claim, run *testRun, job *testJob, attempt *testAttempt) ([]testArtifactData, error) {
	var evidence []testArtifactData
	var cleanupErr error
	for index := len(attempt.Workspaces) - 1; index >= 0; index-- {
		work := &attempt.Workspaces[index]
		proof, err := s.cleanupNativeComponent(ctx, claim, run, job, attempt, work, work.Key)
		if errors.Is(err, errLeaseLost) {
			return evidence, err
		}
		evidence = append(evidence, proof...)
		cleanupErr = errors.Join(cleanupErr, err)
	}
	result := "closed"
	if cleanupErr != nil {
		result = "unverified"
	}
	var routes []string
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, claim); err != nil {
			return err
		}
		var verified bool
		var err error
		routes, verified, err = confirmLegacyTestRoutes(ctx, tx, claim, run, job, attempt, cleanupErr == nil)
		if err == nil && !verified {
			result = "unverified"
			cleanupErr = errors.Join(cleanupErr, conflicts("CLEANUP_UNVERIFIED", "The old test service endpoints have not both been confirmed destroyed."))
		}
		return err
	})
	if err != nil {
		return evidence, errors.Join(cleanupErr, err)
	}
	if len(routes) > 0 {
		evidence = append(evidence, newTestProof(map[string]any{"private_route_ids": routes, "state": result, "expires_with_guest": true}, true))
	}
	if cleanupErr == nil && len(evidence) > 0 {
		attempt.Cleanup.State = "completed"
	}
	return evidence, cleanupErr
}
