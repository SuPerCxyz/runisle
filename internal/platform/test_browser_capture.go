package platform

import (
	"bytes"
	"context"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"runisle/internal/nativeguest"
	"runisle/internal/runtime"
)

const nativeArtifactCapability = "runisle-native-artifacts/1"
const browserLogLimit = 128 << 10

type nativeArtifactCapture struct {
	Collect string   `json:"collect_on"`
	Kinds   []string `json:"kinds"`
}

type browserCaptureReceipt struct {
	Kind   string `json:"kind"`
	Size   int    `json:"size_bytes,omitempty"`
	Digest string `json:"sha256,omitempty"`
	Reason string `json:"unavailable_reason,omitempty"`
}

var nativeCaptureSuffix = map[string]string{
	"stdout": ".stdout.txt", "stderr": ".stderr.txt", "video": ".webm", "trace": ".trace.zip",
}

func plannedNativeCapture(spec testPlanSpec) *nativeArtifactCapture {
	capture := &nativeArtifactCapture{Collect: spec.Artifacts.Collect}
	for _, kind := range spec.Artifacts.Kinds {
		if nativeCaptureSuffix[kind] != "" && !slices.Contains(capture.Kinds, kind) {
			capture.Kinds = append(capture.Kinds, kind)
		}
	}
	if len(capture.Kinds) == 0 {
		return nil
	}
	return capture
}

func verifyNativeCapture(ctx context.Context, query queryRow, actor Actor, spec testPlanSpec, template string) error {
	if slices.ContainsFunc(spec.Artifacts.Kinds, func(kind string) bool { return testArtifactMedia(kind) == "" }) {
		return Unsupported("The Native browser route cannot collect one of the requested artifact kinds.")
	}
	if plannedNativeCapture(spec) == nil {
		return nil
	}
	image, err := readEnvironmentImage(ctx, query, actor, "", template)
	if err != nil {
		return err
	}
	if image.Details["native_browser_artifacts"] != nativeArtifactCapability {
		return Unsupported("Rebuild and verify the pinned Native runner with browser artifact capture.")
	}
	return nil
}

func collectBrowserCaptures(ctx context.Context, files runtime.GuestFiles, sandbox sandboxRecord, input nativeRunInput,
	observed nativeRunResult, attempt testAttempt) ([]testArtifactData, []browserCaptureReceipt, error) {
	if input.Capture == nil || input.Capture.Collect == "failure" && *observed.Passed && attempt.Retries == 0 {
		return nil, nil, nil
	}
	observations := make([]browserCaptureReceipt, 0, len(input.Capture.Kinds))
	data := make([]testArtifactData, 0, len(input.Capture.Kinds))
	malformed := conflicts("BROWSER_ARTIFACT_UNVERIFIED", "A Guest artifact did not match the fixed capture request.")
	if len(observed.Captures) != len(input.Capture.Kinds) {
		return nil, nil, malformed
	}
	for i, receipt := range observed.Captures {
		kind := input.Capture.Kinds[i]
		if receipt.Kind != kind {
			return nil, nil, malformed
		}
		switch receipt.Reason {
		case "NO_BROWSER_OUTPUT", "CAPTURE_UNAVAILABLE", "ARTIFACT_SIZE_LIMIT":
			if receipt.Digest != "" || receipt.Size != 0 {
				return nil, nil, malformed
			}
			observations = append(observations, receipt)
			continue
		case "":
		default:
			return nil, nil, malformed
		}
		limit := nativeguest.MaxFile
		if kind == "stdout" || kind == "stderr" {
			limit = browserLogLimit
		}
		if receipt.Size < 1 || receipt.Size > limit || !digestPattern.MatchString(receipt.Digest) {
			return nil, nil, malformed
		}
		filename := "suite-" + input.Tag + nativeCaptureSuffix[kind]
		file, err := files.ReadFile(ctx, sandbox.ref(), filename, 0, receipt.Size)
		if err != nil {
			return nil, nil, runtimeProblem(err)
		}
		if file.Path != filename || file.Truncated || file.Size != int64(receipt.Size) || len(file.Content) != receipt.Size ||
			file.SHA256 != receipt.Digest || artifactSHA(file.Content) != receipt.Digest {
			return nil, nil, malformed
		}
		item := testArtifactData{id: NewID("test-artifact"), kind: kind, media: testArtifactMedia(kind), body: file.Content}
		switch kind {
		case "stdout", "stderr":
			if !utf8.Valid(item.body) {
				return nil, nil, malformed
			}
			redacted := redactCapturedLog(item.body)
			if len(redacted) > browserLogLimit {
				observations = append(observations, browserCaptureReceipt{Kind: kind, Reason: "ARTIFACT_SIZE_LIMIT"})
				continue
			}
			if !bytes.Equal(item.body, redacted) {
				item.body, item.redaction = redacted, "redacted"
				receipt.Size, receipt.Digest = len(item.body), artifactSHA(item.body)
			}
		case "trace":
			redacted, err := redactBrowserTrace(item.body, input.Engine, input.Framework)
			if err != nil {
				observations = append(observations, browserCaptureReceipt{Kind: kind, Reason: "REDACTION_UNAVAILABLE"})
				continue
			}
			item.body, item.redaction = redacted, "redacted"
			receipt.Size, receipt.Digest = len(item.body), artifactSHA(item.body)
		case "video":
			if !bytes.HasPrefix(item.body, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
				return nil, nil, malformed
			}
		}
		observations = append(observations, receipt)
		data = append(data, item)
	}
	return data, observations, nil
}

var browserCredentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(runisle_[a-z0-9_-]{16,}|(?:bearer|basic)[ \t]+[a-z0-9+/=_.-]{8,})`),
	regexp.MustCompile(`(?i)(?:authorization|password|passwd|secret|api[_-]?key|access[_-]?token|set-cookie|cookie)[\"' \\]*[:=][\"' \\]*[^\s\"',;]{3,}`),
}

func redactBrowserLog(body []byte) []byte {
	for _, pattern := range browserCredentialPatterns {
		body = pattern.ReplaceAll(body, []byte("[REDACTED]"))
	}
	return body
}

// Browser console records are physical lines containing an escaped string.
// Drop the whole event when a credential field, URL query or cookie occurs.
// Replacing one scalar could leave adjacent, quoted or escaped values intact.
var browserSensitiveEvent = regexp.MustCompile(`(?i)(?:authorization|proxy-authorization|cookie|password|passwd|secret|session[_-]?(?:id|key)|api[_-]?key|token|credentials?|private[_-]?key|x-[-a-z\d]+[\\"' ]*[:=]|bearer\s+|basic\s+|(?:https?|wss?)://[^\s"']*[?@#]|[?&][a-z\d_.-]+=|runisle_[a-z\d_-]{12,}|eyj[a-z0-9_-]{10,}\.|\\u[0-9a-f]{4})`)

func redactCapturedLog(raw []byte) []byte {
	var result bytes.Buffer
	for _, line := range bytes.SplitAfter(raw, []byte("\n")) {
		if browserSensitiveEvent.Match(line) || strings.ContainsAny(string(line), "\x00\r\x1b") {
			result.WriteString("[REDACTED]\n")
			continue
		}
		result.Write(redactBrowserLog(line))
	}
	return result.Bytes()
}
