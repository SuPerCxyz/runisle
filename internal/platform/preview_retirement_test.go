package platform

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestRetiredIngressNeverDispatches(t *testing.T) {
	ctx, s := t.Context(), new(Service)
	check := func(err error) {
		t.Helper()
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "FEATURE_DISABLED" || problem.Status != 410 || problem.Retryable {
			t.Fatalf("unexpected migration response: %v", err)
		}
	}
	_, err := s.ExposePort(ctx, Command{}, "old", ExposePort{Port: 8000})
	check(err)
	_, err = s.ListPorts(ctx, Actor{}, "old", "", 10)
	check(err)
	_, err = s.RevokePort(ctx, Command{}, "old", "mapping", nil)
	check(err)
	_, err = s.IssuePreviewTicket(ctx, Command{}, "old", "mapping", "/")
	check(err)
	_, err = s.RedeemPreview(ctx, "mapping", "old")
	check(err)
	_, err = s.ConfigurePreviewChannel(ctx, ".", true)
	check(err)
	_, err = s.SetNetwork(ctx, Command{}, "old", "isolated-preview", nil)
	check(err)
	_, err = s.EnvironmentAction(ctx, Command{}, "image_catalog_register", map[string]any{})
	check(err)
}

// Use rollback-only copies of the actual table columns. No fixture can
// mutate the shared PG database, even if the upgrade assertion fails.
func TestPostgresGuestIngressUpgrade(t *testing.T) {
	s, ctx := integrationService(t)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run := func(statement string) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE TEMP TABLE runtime_port_mappings AS SELECT * FROM runtime_port_mappings WITH NO DATA;
 CREATE TEMP TABLE runtime_sandboxes AS SELECT * FROM runtime_sandboxes WITH NO DATA;
 CREATE TEMP TABLE test_service_bindings AS SELECT * FROM test_service_bindings WITH NO DATA;
 CREATE TEMP TABLE audit_logs AS SELECT * FROM audit_logs WITH NO DATA;
 SET LOCAL search_path TO pg_temp;
 INSERT INTO runtime_port_mappings(tenant_id,id,ticket_hash,ticket_path,ticket_until)
  VALUES('tenant','active',decode(repeat('01',32),'hex'),'/private',now()+interval '60 seconds');
 INSERT INTO runtime_port_mappings(tenant_id,id,revoked_at) VALUES('tenant','prior',now()-interval '3 days');
 INSERT INTO runtime_sandboxes(id,network_policy_id,network_generation,version) VALUES ('old','isolated-preview',7,4),('plain','isolated',2,1);
 INSERT INTO test_service_bindings(state) VALUES ('active'),('reserved'),('unverified'),('closed');
 INSERT INTO audit_logs(action,resource_id) VALUES('sandbox.port.expose','active');`)
	sql, err := migrations.ReadFile("migrations/0061_disable_guest_ingress.sql")
	if err != nil {
		t.Fatal(err)
	}
	run(string(sql))
	var ok bool
	err = tx.QueryRow(ctx, `SELECT
 (SELECT count(*)=2 AND bool_and(revoked_at IS NOT NULL AND ticket_hash IS NULL AND ticket_path IS NULL AND ticket_until IS NULL) FROM runtime_port_mappings)
 AND EXISTS(SELECT 1 FROM runtime_port_mappings WHERE id='prior' AND revoked_at=now()-interval '3 days')
 AND EXISTS(SELECT 1 FROM runtime_sandboxes WHERE id='old' AND network_policy_id='isolated' AND version=5 AND network_generation=8)
 AND EXISTS(SELECT 1 FROM runtime_sandboxes WHERE id='plain' AND version=1 AND network_generation=2)
 AND (SELECT count(*)=3 FROM test_service_bindings WHERE state='unverified')
 AND (SELECT count(*)=1 FROM test_service_bindings WHERE state='closed')
 AND (SELECT count(*)=2 FROM audit_logs)
 AND EXISTS(SELECT 1 FROM audit_logs WHERE resource_id='active' AND action='sandbox.port.expose')
 AND EXISTS(SELECT 1 FROM audit_logs WHERE resource_id='active' AND action='sandbox.port.retired' AND outcome='revoked')`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("historical data was lost or ingress survived", err)
	}
	for _, sql := range []string{`UPDATE runtime_port_mappings SET revoked_at=NULL`, `UPDATE runtime_port_mappings SET ticket_path='/again'`, `UPDATE runtime_sandboxes SET network_policy_id='isolated-preview'`, `UPDATE test_service_bindings SET state='active'`} {
		run("SAVEPOINT verify_constraint")
		_, err := tx.Exec(ctx, sql)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23514" {
			t.Fatalf("retired state was not constrained: %v", err)
		}
		run("ROLLBACK TO SAVEPOINT verify_constraint")
	}
}
