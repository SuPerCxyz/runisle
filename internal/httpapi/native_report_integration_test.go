package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
)

func verifyReportConsole(t *testing.T, ctx context.Context, server *testServer, token, outside, project, run string) {
	t.Helper()
	const frontend = "../../frontend"
	root, err := filepath.Abs(frontend + "/dist")
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, "index.html")
	if _, err := os.Stat(index); err != nil {
		t.Fatalf("Build the test console with pnpm build in frontend: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", server.Config.Handler)
	mux.Handle("/assets/", http.FileServer(http.Dir(root)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, index) })
	console := httptest.NewServer(mux)
	defer console.Close()
	temp := t.TempDir()
	writeToken := func(name, token string) string {
		file := filepath.Join(temp, name)
		data := []byte(fmt.Sprintf(`{"token":%q}`, token))
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	output := os.Getenv("RUNISLE_REPORT_UI_OUTPUT")
	if output == "" {
		output = filepath.Join(temp, "artifacts")
	}
	command := exec.CommandContext(ctx, "node", "node_modules/@playwright/test/cli.js", "test", "tests/management-console.spec.ts", "tests/browser-capture.spec.ts", "--grep",
		"preview and download a verified browser (report|log)", "--output", output, "--reporter", "line")
	command.Dir = frontend
	command.Env = append(os.Environ(), "RUNISLE_UI_TEST_ADMIN_FILE="+writeToken("admin.json", token),
		"RUNISLE_UI_TEST_OUTSIDER_FILE="+writeToken("outsider.json", outside), "RUNISLE_UI_TEST_REPORT_PROJECT="+project,
		"RUNISLE_UI_TEST_REPORT_RUN="+run, "RUNISLE_UI_TEST_URL="+console.URL)
	if data, err := command.CombinedOutput(); err != nil {
		t.Fatalf("browser report UI failed: %v\n%s", err, data)
	} else {
		t.Logf("browser report UI exited 0\n%s", data)
	}
}

func assertMatrixReports(t *testing.T, ctx context.Context, server *testServer, client, outsideClient *mcp.ClientSession, db *pgx.Conn,
	token, outside, project string, run map[string]any) {
	t.Helper()
	runID := run["test_run_id"].(string)
	attempt := run["jobs"].([]any)[0].(map[string]any)["attempts"].([]any)[0].(map[string]any)
	attemptID := attempt["attempt_id"]
	coverage := attempt["coverage"].(map[string]any)
	if run["coverage_complete"] != true || attempt["error_code"] != "ASSERTION_FAILED" {
		t.Fatalf("report policy changed assertion or coverage: %v", attempt)
	}
	path := "/api/v1/test-runs/" + runID + "/artifacts"
	meta := callMCP(t, ctx, client, "test_artifact_list", map[string]any{"project_id": project, "test_run_id": runID}, "ok", "")
	verifyLog := os.Getenv("RUNISLE_REPORT_UI") == "1"
	if verifyLog {
		verifyReportConsole(t, ctx, server, token, outside, project, runID)
	}
	seen := make(map[string]bool)
	for _, raw := range meta["items"].([]any) {
		artifact := raw.(map[string]any)
		kind := artifact["kind"].(string)
		switch kind {
		case "environment_proof":
			continue
		case "junit", "html_report", "coverage", "stdout", "trace":
			if seen[kind] || artifact["attempt_id"] != attemptID {
				t.Fatalf("report is not bound to its verified attempt: %v", artifact)
			}
		default:
			t.Fatalf("unexpected artifact under the report-only policy: %v", artifact)
		}
		seen[kind] = true
		id := artifact["artifact_id"].(string)
		response := rawRequest(t, server, "GET", path+"/"+id, token, nil, 200)
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || artifact["sha256"] != object(body).SHA256 || artifact["size_bytes"] != float64(len(body)) ||
			response.Header.Get("Content-Type") != artifact["media_type"] || response.Header.Get("Content-Disposition") != "attachment" ||
			!strings.HasPrefix(response.Header.Get("Content-Security-Policy"), "sandbox;") {
			t.Fatalf("report download does not match its metadata or attachment policy: %v", err)
		}
		contents := &mcp.ReadResourceParams{URI: artifact["resource_uri"].(string)}
		download, err := client.ReadResource(ctx, contents)
		if err != nil || len(download.Contents) != 1 || !bytes.Equal(download.Contents[0].Blob, body) {
			t.Fatalf("MCP did not return the same report bytes: %v", err)
		}
		rawRequest(t, server, "GET", path+"/"+id, outside, nil, 404).Body.Close()
		if _, err := outsideClient.ReadResource(ctx, contents); err == nil {
			t.Fatal("unrelated tenant read a report")
		}
		if kind == "coverage" {
			var counts struct {
				Attempt   string         `json:"attempt_id"`
				Inventory string         `json:"test_inventory_sha256"`
				Counts    map[string]int `json:"test_counts"`
			}
			if json.Unmarshal(body, &counts) != nil || counts.Attempt != attemptID || counts.Inventory != coverage["test_inventory_sha256"] || counts.Counts["total"] != 1 || counts.Counts["failed"] != 1 {
				t.Fatal("artifact coverage differs from the verified attempt")
			}
			member := requestJSON(t, server, "POST", "/api/v1/users", token, "report-reader", 0, map[string]any{"name": "Report reader", "role": "member"}, 201)
			key := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "report-key", 0, map[string]any{"user_id": member["user_id"], "name": "Report access", "expires_at": time.Now().UTC().Add(time.Hour)}, 201)["token"].(string)
			changeTestGrant(t, server, token, project, member["user_id"].(string), "viewer", "report-add")
			temporary := connectMCP(t, ctx, mcpHTTP(server, key), mcpapi.ModernProtocol)
			rawRequest(t, server, "GET", path+"/"+id, key, nil, 200).Body.Close()
			if _, err := temporary.ReadResource(ctx, contents); err != nil {
				t.Fatal("authorized reader could not read report")
			}
			changeTestGrant(t, server, token, project, member["user_id"].(string), "", "report-remove")
			rawRequest(t, server, "GET", path+"/"+id, key, nil, 404).Body.Close()
			if _, err := temporary.ReadResource(ctx, contents); err == nil {
				t.Fatal("reader retained a report after membership revocation")
			}
		}
		if kind == "trace" {
			archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
			if err != nil || len(archive.File) != 1 || archive.File[0].Name != "trace.trace" || artifact["redaction_state"] != "redacted" {
				t.Fatalf("trace archive or redaction did not survive persistence: %v", err)
			}
			events, err := archive.Open("trace.trace")
			if err != nil {
				t.Fatal(err)
			}
			timeline, err := io.ReadAll(events)
			events.Close()
			if err != nil || bytes.Contains(timeline, []byte("fixture-sensitive-")) || !bytes.Contains(timeline, []byte(`"method":"click"`)) {
				t.Fatal("the authorized download returned private input or lost the verified trace")
			}
		}
		if kind == "junit" {
			var suite struct {
				Name  string `xml:"name,attr"`
				Tests int    `xml:"tests,attr"`
				Cases []struct {
					Name    string `xml:"name,attr"`
					Failure struct {
						Type string `xml:"type,attr"`
					} `xml:"failure"`
				} `xml:"testcase"`
				Failures int `xml:"failures,attr"`
			}
			if err := xml.Unmarshal(body, &suite); err != nil || suite.Name != attemptID || suite.Tests != 1 || suite.Failures != 1 ||
				len(suite.Cases) != 1 || suite.Cases[0].Name != "suite" || suite.Cases[0].Failure.Type != "ASSERTION_FAILED" {
				t.Fatalf("unexpected JUnit assertions or counts: %v %v", suite, err)
			}
		} else if kind == "html_report" && (!bytes.Contains(body, []byte("Browser test report")) || !bytes.Contains(body, []byte(attemptID.(string))) ||
			!bytes.Contains(body, []byte(coverage["test_inventory_sha256"].(string))) || bytes.Contains(body, []byte("<script"))) {
			t.Fatal("the HTML report omits verified data or includes active content")
		}
		if kind == "junit" {
			if _, err := db.Exec(ctx, `UPDATE test_artifacts SET body=set_byte(body,0,0) WHERE project_id=$1 AND run_id=$2 AND id=$3`,
				project, runID, id); err != nil {
				t.Fatal(err)
			}
			rawRequest(t, server, "GET", path+"/"+id, token, nil, 409).Body.Close()
			if _, err := client.ReadResource(ctx, contents); err == nil {
				t.Fatal("modified report bytes were accepted")
			}
		}
		if _, err := db.Exec(ctx, `UPDATE test_artifacts SET expires_at=clock_timestamp()-interval '1 second'
			WHERE project_id=$1 AND run_id=$2 AND id=$3`, project, runID, id); err != nil {
			t.Fatal(err)
		}
		rawRequest(t, server, "GET", path+"/"+id, token, nil, 404).Body.Close()
		if _, err := client.ReadResource(ctx, contents); err == nil {
			t.Fatal("expired report remained readable")
		}
		t.Logf("verified report kind=%s size=%d sha256=%s", kind, len(body), artifact["sha256"])
	}
	if !seen["coverage"] || !seen["junit"] || !seen["html_report"] || seen["stdout"] != verifyLog || seen["trace"] != verifyLog {
		t.Fatalf("run did not publish the requested reports and log: %v", seen)
	}
}
