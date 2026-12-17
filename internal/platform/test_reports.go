package platform

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"html/template"
	"slices"
	"strconv"
	"strings"
	"time"
)

const testReportLimit = 64 << 10

type testReport struct {
	Attempt   string           `json:"attempt_id"`
	Browser   string           `json:"browser"`
	Framework string           `json:"framework_version"`
	Inventory string           `json:"test_inventory_sha256"`
	Started   string           `json:"started_at"`
	Shard     string           `json:"shard"`
	Counts    testCounts       `json:"test_counts"`
	Cases     []testReportCase `json:"cases"`
	Sources   []reportSource   `json:"sources,omitempty"`
}

type testReportCase struct {
	Name     string `json:"id"`
	Result   string `json:"result"`
	Outcomes string `json:"outcomes"`
	Retries  int    `json:"retries"`
	Shard    int    `json:"shard_index"`
}

func reportsRequested(spec testPlanSpec) bool {
	return slices.ContainsFunc(spec.Artifacts.Kinds, func(kind string) bool {
		return kind == "junit" || kind == "html_report" || kind == "coverage"
	})
}

func appendTestReports(artifacts []testArtifactData, spec testPlanSpec, attempt testAttempt, cases []nativeSuiteCaseResult, passed bool) ([]testArtifactData, error) {
	if !reportsRequested(spec) || (spec.Artifacts.Collect == "failure" && passed && attempt.Retries == 0) {
		return artifacts, nil
	}
	if attempt.Coverage == nil || !attempt.Coverage.Complete || len(attempt.Browsers) != 1 || attempt.StartedAt == nil {
		return artifacts, conflicts("BROWSER_RESULT_UNVERIFIED", "The browser observation and coverage are required for a test report.")
	}
	if len(cases) == 0 {
		cases = []nativeSuiteCaseResult{{ID: "suite", Outcomes: []bool{passed}}}
	}
	coverage, browser := attempt.Coverage, attempt.Browsers[0]
	report := testReport{Attempt: attempt.ID, Browser: browser.Brand + " " + browser.Version, Framework: coverage.FrameworkVersion,
		Inventory: coverage.Inventory, Started: attempt.StartedAt.Format(time.RFC3339), Counts: attempt.Counts,
		Shard: strconv.Itoa(coverage.Shard.Index) + "/" + strconv.Itoa(coverage.Shard.Count)}
	if err := report.addCases(cases, coverage.Shard.Index); err != nil {
		return artifacts, err
	}
	return renderTestReports(artifacts, spec, report)
}

func (report *testReport) addCases(cases []nativeSuiteCaseResult, shard int) error {
	for _, observed := range cases {
		if len(observed.Outcomes) == 0 {
			return conflicts("BROWSER_RESULT_UNVERIFIED", "A report case is missing its verified outcome.")
		}
		var outcomes []string
		for _, passed := range observed.Outcomes {
			result := "failed"
			if passed {
				result = "passed"
			}
			outcomes = append(outcomes, result)
		}
		report.Cases = append(report.Cases, testReportCase{Name: observed.ID, Result: outcomes[len(outcomes)-1],
			Outcomes: strings.Join(outcomes, " → "), Retries: len(outcomes) - 1, Shard: shard})
	}
	return nil
}

func renderTestReports(artifacts []testArtifactData, spec testPlanSpec, report testReport) ([]testArtifactData, error) {
	prefix := "test-artifact"
	if len(report.Sources) > 0 {
		prefix = "merged-report"
	}
	if slices.Contains(spec.Artifacts.Kinds, "junit") {
		body, err := testJUnitReport(report)
		if err != nil || len(body) > testReportLimit {
			return artifacts, conflicts("BROWSER_ARTIFACT_UNVERIFIED", "The JUnit report exceeds its bounded encoding.")
		}
		artifacts = append(artifacts, testArtifactData{id: NewID(prefix), kind: "junit", media: testArtifactMedia("junit"), body: body})
	}
	if slices.Contains(spec.Artifacts.Kinds, "html_report") {
		var body bytes.Buffer
		if err := testHTMLReport.Execute(&body, report); err != nil || body.Len() > testReportLimit {
			return artifacts, conflicts("BROWSER_ARTIFACT_UNVERIFIED", "The HTML report exceeds its bounded encoding.")
		}
		artifacts = append(artifacts, testArtifactData{id: NewID(prefix), kind: "html_report", media: testArtifactMedia("html_report"), body: body.Bytes()})
	}
	if slices.Contains(spec.Artifacts.Kinds, "coverage") {
		body, err := json.Marshal(report)
		if err != nil || len(body) > testReportLimit {
			return artifacts, conflicts("BROWSER_ARTIFACT_UNVERIFIED", "Case coverage exceeds its bounded encoding.")
		}
		artifacts = append(artifacts, testArtifactData{id: NewID(prefix), kind: "coverage", media: testArtifactMedia("coverage"), body: body})
	}
	return artifacts, nil
}

func testJUnitReport(report testReport) ([]byte, error) {
	type property struct {
		Name  string `xml:"name,attr"`
		Value string `xml:"value,attr"`
	}
	type failure struct {
		Type    string `xml:"type,attr"`
		Message string `xml:"message,attr"`
	}
	type testCase struct {
		Name     string   `xml:"name,attr"`
		Class    string   `xml:"classname,attr"`
		Failure  *failure `xml:"failure,omitempty"`
		RetryLog string   `xml:"system-out,omitempty"`
	}
	suite := struct {
		XMLName    xml.Name   `xml:"testsuite"`
		Name       string     `xml:"name,attr"`
		Tests      int        `xml:"tests,attr"`
		Failures   int        `xml:"failures,attr"`
		Errors     int        `xml:"errors,attr"`
		Skipped    int        `xml:"skipped,attr"`
		Properties []property `xml:"properties>property"`
		Cases      []testCase `xml:"testcase"`
	}{Name: report.Attempt, Tests: report.Counts.Total, Failures: report.Counts.Failed, Skipped: report.Counts.Skipped,
		Properties: []property{{"browser", report.Browser}, {"framework_version", report.Framework},
			{"inventory_sha256", report.Inventory}, {"shard", report.Shard}, {"started_at", report.Started}}}
	for _, source := range report.Sources {
		suite.Properties = append(suite.Properties, property{"shard_" + strconv.Itoa(source.Shard.Index), source.String()})
	}
	for _, item := range report.Cases {
		entry := testCase{Name: item.Name, Class: report.Browser}
		if len(report.Sources) > 0 {
			entry.Class += " / shard " + strconv.Itoa(item.Shard)
		}
		if item.Result == "failed" {
			entry.Failure = &failure{Type: "ASSERTION_FAILED", Message: "The verified assertion failed."}
		}
		if item.Retries > 0 {
			entry.RetryLog = item.Outcomes
		}
		suite.Cases = append(suite.Cases, entry)
	}
	encoded, err := xml.MarshalIndent(suite, "", "  ")
	return append([]byte(xml.Header), encoded...), err
}

var testHTMLReport = template.Must(template.New("test-report").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'">
<title>Browser test report</title>
<style>
:root{color-scheme:light dark}body{font:1rem/1.5 system-ui;margin:1rem}main{max-width:60rem;margin:auto}
h1{font-size:1.45rem}dt{font-weight:600}dd{margin:0 0 .5rem;overflow-wrap:anywhere}
table{border-collapse:collapse;table-layout:fixed;width:100%;font-size:.95rem}th,td{text-align:left;vertical-align:top;border-bottom:1px solid;padding:.35rem;overflow-wrap:anywhere}
th:first-child{width:37%}th:nth-child(2){width:27%}
</style></head><body><main>
<h1>Browser test report{{if .Sources}} · Merged shards{{end}}</h1>
<p>{{.Counts.Total}} {{if eq .Counts.Total 1}}case{{else}}cases{{end}} · {{.Counts.Passed}} passed · {{.Counts.Failed}} failed</p>
<table><thead><tr><th scope="col">Case</th><th scope="col">Result</th><th scope="col" aria-label="Framework retries">Retries</th></tr></thead><tbody>
{{range .Cases}}<tr><th scope="row">{{if $.Sources}}[{{.Shard}}] {{end}}{{.Name}}</th><td>{{.Result}}</td><td>{{if .Retries}}{{.Outcomes}}{{else}}0{{end}}</td></tr>{{end}}
</tbody></table>
<dl>{{range .Sources}}<dt>Shard {{.Shard.Index}}/{{.Shard.Count}}</dt><dd>{{.String}}</dd>{{end}}<dt>Attempt</dt><dd>{{.Attempt}}</dd><dt>Browser</dt><dd>{{.Browser}}</dd><dt>Framework</dt><dd>{{.Framework}}</dd>
<dt>Shard</dt><dd>{{.Shard}}</dd><dt>Test inventory SHA-256</dt><dd>{{.Inventory}}</dd><dt>Started</dt><dd>{{.Started}}</dd></dl>
</main></body></html>`))
