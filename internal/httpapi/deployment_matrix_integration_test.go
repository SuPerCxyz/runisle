package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

type matrixRecovery struct {
	Token    string   `json:"-"`
	Project  string   `json:"project"`
	Run      string   `json:"run"`
	Retained []string `json:"retained"`
	Expired  string   `json:"expired"`
}

// This fixture is only installed by scripts/test-deployment.py --business-data
// in a disposable stack. It uses the ordinary service UID, database role,
// test principal and object tree while the regular worker is stopped.
func TestDeploymentBusinessMatrix(t *testing.T) {
	if os.Getenv("RUNISLE_TEST_BUSINESS_MATRIX") != "isolated-compose" {
		t.Skip("requires a dedicated deployment test stack")
	}
	if os.Geteuid() == 0 {
		t.Fatal("requires a non-root service user")
	}
	admin, err := os.ReadFile("/fixture/admin")
	var auth struct {
		Token string `json:"token"`
	}
	if err != nil || json.Unmarshal(admin, &auth) != nil || auth.Token == "" {
		t.Fatal("test principal unavailable")
	}
	db, err := os.ReadFile("/run/secrets/database_url")
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(db)), "@db:5432/runisle?sslmode=disable") {
		t.Fatal("isolated database unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	r := &matrixRecovery{Token: auth.Token}
	runNativeMatrix(t, ctx, strings.TrimSpace(string(db)), fixtureMatrixBinding(), newMatrixGuest(t), r)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("recovery-receipt=%s", raw)
}
