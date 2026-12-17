package platform

import (
	"bytes"
	"encoding/xml"
	"testing"
)

func TestBrowserReportsRetainVerifiedShardAndRetries(t *testing.T) {
	var spec testPlanSpec
	spec.Artifacts.Kinds = []string{"junit", "html_report"}
	spec.Artifacts.Collect = "failure"
	attempt := newTestAttempt()
	attempt.Browsers = []observedTestBrowser{{Brand: "chromium", Version: "151.0.7922.34"}}
	attempt.Counts = testCounts{Total: 2, Passed: 2}
	attempt.Coverage = &testCoverage{Inventory: "fixed-inventory", Shard: testShard{Index: 2, Count: 3}, FrameworkVersion: nativeSuiteVersion, Complete: true}
	cases := []nativeSuiteCaseResult{{ID: "settings", Outcomes: []bool{false, true}}, {ID: "billing", Outcomes: []bool{true}}}
	attempt.Retries = 1
	artifacts, err := appendTestReports(nil, spec, attempt, cases, true)
	if err != nil || len(artifacts) != 2 {
		t.Fatalf("verified flaky attempt did not retain reports: %v %v", len(artifacts), err)
	}
	var suite struct {
		Tests    int `xml:"tests,attr"`
		Failures int `xml:"failures,attr"`
		Cases    []struct {
			Name    string `xml:"name,attr"`
			Retries string `xml:"system-out"`
		} `xml:"testcase"`
	}
	if err := xml.Unmarshal(artifacts[0].body, &suite); err != nil || suite.Tests != 2 || suite.Failures != 0 ||
		len(suite.Cases) != 2 || suite.Cases[0].Name != "settings" || suite.Cases[0].Retries != "failed → passed" || suite.Cases[1].Retries != "" {
		t.Fatalf("JUnit lost coverage or retry evidence: %+v %v", suite, err)
	}
	for _, expected := range []string{"2/3", "fixed-inventory", "failed → passed", "chromium 151.0.7922.34"} {
		if !bytes.Contains(artifacts[1].body, []byte(expected)) {
			t.Fatalf("HTML report omits %q", expected)
		}
	}
	if bytes.Contains(artifacts[1].body, []byte("<script")) {
		t.Fatal("HTML report contains a script element")
	}
}
