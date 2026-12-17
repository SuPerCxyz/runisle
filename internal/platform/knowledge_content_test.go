package platform

import (
	"strings"
	"testing"
)

func TestKnowledgeExcludesSensitiveSources(t *testing.T) {
	for _, name := range []string{"keys/.env.prod", ".git/example.go", ".m2/settings.xml", "venv/lib/trace.py", "user/cookies.txt", "credentials.extra.yml",
		"secrets/hidden.md", "build/trace.py", "docs/password=fixture.txt", ".ssh/notes.txt"} {
		if knowledgePathAllowed(name) {
			t.Error("sensitive input path was permitted")
		}
	}
	for _, value := range []string{
		"password=test", "authorization: Basic test", "Set-Cookie: id=test", "# API_KEY = fixture",
		"token\n  :\n    placeholder", "Bearer this_is_a_fixture", "https://placeholder@demo.invalid",
		"ssh://example:placeholder@demo.invalid", "-----BEGIN OPENSSH " + "PRIVATE KEY-----", "密钥=示例",
		"?access_token%3Dfixture", "--password example", "readme\n" + strings.Repeat("x", maxKnowledgeExcerpt) + "\nCookie:\n next",
	} {
		if !secretKnowledgeText.MatchString(value) {
			t.Error("sensitive content was permitted")
		}
	}
	if !knowledgePathAllowed("docs/authorization.md") || secretKnowledgeText.MatchString("Fix cookie rendering in the password dialog") {
		t.Error("ordinary debugging documentation must stay searchable")
	}
}
