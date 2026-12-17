package platform

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestBrowserTracePublishesOnlyVerifiedTimeline(t *testing.T) {
	const input = `{"type":"context-options","version":8,"browserName":"chromium","playwrightVersion":"1.62.0","options":{"httpCredentials":{"username":"fixture-user","password":"fixture-context"}},"monotonicTime":1}
{"type":"before","callId":"call@old","startTime":2,"method":"goto","title":"fixture-title","params":{"url":"http://127.0.0.1/?query=fixture-query"}}
{"type":"event","params":{"headers":[{"name":"Cookie","value":"fixture-cookie"}]}}
{"type":"after","callId":"call@old","endTime":3,"result":{"value":"fixture-result"}}
`
	const resource = "resources/0123456789abcdef0123456789abcdef01234567.json"
	for _, test := range []struct {
		name    string
		entries [][2]string
		valid   bool
	}{
		{"normal", [][2]string{{"trace.trace", input}}, true},
		{"structured-network", [][2]string{{"trace.trace", input}, {"trace.network", `{"snapshot":{"request":{"headers":[{"name":"Authorization","value":"fixture-authorization"}],"cookies":[{"name":"test","value":"fixture-cookie"}]}}}`},
			{resource, "fixture-resource"}, {"trace.stacks", "fixture-stack"}}, true},
		{"invalid-name", [][2]string{{"trace.trace", input}, {"resources/trace.data", "unrecognized"}}, false},
		{"duplicates", [][2]string{{"trace.trace", input}, {"trace.trace", input}}, false},
		{"decoded-size", [][2]string{{"trace.trace", input}, {resource, strings.Repeat("a", 8<<20+1)}}, false},
		{"unknown-format", [][2]string{{"trace.trace", strings.Replace(input, `"version":8`, `"version":9`, 1)}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var buffer bytes.Buffer
			archive := zip.NewWriter(&buffer)
			for _, entry := range test.entries {
				part, err := archive.Create(entry[0])
				if err != nil {
					t.Fatal(err)
				}
				if _, err := part.Write([]byte(entry[1])); err != nil {
					t.Fatal(err)
				}
			}
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			data, err := redactBrowserTrace(buffer.Bytes(), "chromium", "1.62.0")
			if (err == nil) != test.valid {
				t.Fatalf("unexpected error: %v", err)
			}
			if !test.valid {
				return
			}
			z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil || len(z.File) != 1 || z.File[0].Name != "trace.trace" {
				t.Fatalf("unexpected sanitized archive: %v", err)
			}
			reader, err := z.File[0].Open()
			if err != nil {
				t.Fatal(err)
			}
			content, err := io.ReadAll(reader)
			reader.Close()
			if err != nil || bytes.Contains(content, []byte("fixture-")) ||
				!bytes.Contains(content, []byte(`"method":"goto"`)) || !bytes.Contains(content, []byte(`"callId":"call@1"`)) {
				t.Fatal("timeline lost an action or retained an untrusted value")
			}
		})
	}
}

func TestBrowserLogMasksRecognizedCredentials(t *testing.T) {
	const safe = "actual browser output"
	body := []byte(safe + ` {"authorization": "Bearer fixture-token_12345","password":"test-private-123", "state":"saved"}`)
	out := redactBrowserLog(body)
	if !bytes.Contains(out, []byte(safe)) || !bytes.Contains(out, []byte("saved")) ||
		bytes.Contains(out, []byte("fixture-token")) || bytes.Contains(out, []byte("test-private")) {
		t.Fatalf("redaction result=%q", out)
	}
}

func TestBrowserLogMasksAdjacentValues(t *testing.T) {
	raw := strings.Join([]string{
		"[info] \"page opened\"",
		"[warn] \"Cookie: sample=value; more=fixture-second\"",
		"[warn] \"password: \\\"fixture spaced value\\\"\"",
		"[error] \"X-Debug: fixture-admin\"",
		"[error] \"https://example.test/?query=fixture-query\"",
		"[error] \"https://sample:fixture-private@example.test\"",
		"[warn] \"authorization Basic fixture-private\"",
		"[warn] \"access_token: fixture-token\"",
		"[log] \"\\u0074oken=fixture-escaped\"",
	}, "\n")
	out := string(redactCapturedLog([]byte(raw)))
	if strings.Contains(out, "fixture") || !strings.Contains(out, "page opened") || strings.Count(out, "[REDACTED]") != 8 {
		t.Fatal("browser log retained a credential or removed safe output")
	}
}
