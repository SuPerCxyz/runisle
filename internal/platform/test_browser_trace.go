package platform

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"

	"runisle/internal/nativeguest"
)

// Playwright 1.62.0 emits version 8 traces. Only the action timeline is
// published. Request/response data, parameters, console messages, stack
// files and binary resources can contain credentials in arbitrary formats.
const nativeTraceVersion = 8

var traceResourceName = regexp.MustCompile(`^resources/(?:src@)?[a-f0-9]{40}(?:\.[a-z0-9]{1,12})?$`)

func redactBrowserTrace(body []byte, engine, framework string) ([]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil || len(z.File) == 0 || len(z.File) > 128 {
		return nil, errors.New("invalid browser trace archive")
	}
	const maxDecoded = 8 << 20
	var decoded uint64
	var timeline []byte
	seen := make(map[string]bool)
	for _, entry := range z.File {
		// The recorder uses these names for one context. The output contains only
		// the fixed trace.trace entry and never reuses an input member name.
		if !entry.Mode().IsRegular() || seen[entry.Name] || entry.UncompressedSize64 > maxDecoded-decoded {
			return nil, errors.New("invalid browser trace entry")
		}
		seen[entry.Name] = true
		decoded += entry.UncompressedSize64
		switch entry.Name {
		case "trace.trace", "trace.network", "trace.stacks":
		default:
			if !traceResourceName.MatchString(entry.Name) {
				return nil, errors.New("unexpected browser trace entry")
			}
		}
		reader, err := entry.Open()
		if err != nil {
			return nil, err
		}
		if entry.Name == "trace.trace" {
			timeline, err = traceTimeline(io.LimitReader(reader, int64(entry.UncompressedSize64)+1), engine, framework)
		} else {
			var count int64
			count, err = io.Copy(io.Discard, io.LimitReader(reader, int64(entry.UncompressedSize64)+1))
			if err == nil && uint64(count) != entry.UncompressedSize64 {
				err = errors.New("invalid browser trace resource size")
			}
		}
		if err := errors.Join(err, reader.Close()); err != nil {
			return nil, err
		}
	}
	if len(timeline) == 0 {
		return nil, errors.New("missing Playwright trace events")
	}
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	file, err := writer.Create("trace.trace")
	if err == nil {
		_, err = file.Write(timeline)
	}
	if err := errors.Join(err, writer.Close()); err != nil {
		return nil, err
	}
	if output.Len() > nativeguest.MaxFile {
		return nil, errors.New("redacted browser trace exceeds its allocation")
	}
	return output.Bytes(), nil
}

type browserTraceEvent struct {
	Kind      string          `json:"type"`
	Version   int             `json:"version"`
	Engine    string          `json:"browserName"`
	Framework string          `json:"playwrightVersion"`
	WallTime  float64         `json:"wallTime"`
	Monotonic float64         `json:"monotonicTime"`
	ID        string          `json:"callId"`
	Parent    string          `json:"parentId"`
	Method    string          `json:"method"`
	Start     float64         `json:"startTime"`
	End       float64         `json:"endTime"`
	Error     json.RawMessage `json:"error"`
}

type browserTraceCall struct {
	id      string
	start   float64
	settled bool
}

func traceTimeline(input io.Reader, engine, framework string) ([]byte, error) {
	var timeline bytes.Buffer
	encode := json.NewEncoder(&timeline)
	records := bufio.NewScanner(input)
	records.Buffer(make([]byte, 4096), 512<<10)
	actions := map[string]browserTraceCall{}
	var contextSeen bool
	for records.Scan() {
		if len(bytes.TrimSpace(records.Bytes())) == 0 {
			continue
		}
		var event browserTraceEvent
		if err := json.Unmarshal(records.Bytes(), &event); err != nil || event.Kind == "" {
			return nil, errors.New("invalid Playwright trace event")
		}
		if !contextSeen && event.Kind != "context-options" {
			return nil, errors.New("missing Playwright trace context")
		}
		var published map[string]any
		switch event.Kind {
		case "context-options":
			if contextSeen || event.Version != nativeTraceVersion || event.Engine != engine || event.Framework != framework || event.Monotonic < 0 {
				return nil, errors.New("Playwright trace context does not match the fixed browser")
			}
			contextSeen = true
			published = map[string]any{"type": "context-options", "version": nativeTraceVersion, "origin": "library",
				"browserName": engine, "playwrightVersion": framework, "platform": "linux", "sdkLanguage": "javascript",
				"contextId": "context", "monotonicTime": event.Monotonic, "wallTime": event.WallTime,
				"options": map[string]any{"viewport": map[string]int{"width": 320, "height": 240}}}
		case "before":
			if event.ID == "" || actions[event.ID].id != "" || event.Start < 0 || len(actions) >= 4096 {
				return nil, errors.New("invalid Playwright action identity")
			}
			call := browserTraceCall{id: "call@" + strconv.Itoa(len(actions)+1), start: event.Start}
			method := publishedTraceMethod(event.Method)
			published = map[string]any{"type": "before", "callId": call.id, "startTime": event.Start, "class": "Browser",
				"method": method, "title": method, "params": map[string]any{}}
			if parent, ok := actions[event.Parent]; ok {
				published["parentId"] = parent.id
			}
			actions[event.ID] = call
		case "after":
			call, ok := actions[event.ID]
			if !ok || call.settled || event.End < call.start {
				return nil, errors.New("invalid Playwright action completion")
			}
			published = map[string]any{"type": "after", "callId": call.id, "endTime": event.End}
			if len(event.Error) != 0 && !bytes.Equal(event.Error, []byte("null")) {
				published["error"] = map[string]string{"name": "Error", "message": "Browser action failed"}
			}
			call.settled = true
			actions[event.ID] = call
		}
		if published != nil {
			if err := encode.Encode(published); err != nil {
				return nil, err
			}
		}
	}
	if err := records.Err(); err != nil {
		return nil, err
	}
	if len(actions) == 0 {
		return nil, errors.New("Playwright trace has no browser actions")
	}
	return timeline.Bytes(), nil
}

func publishedTraceMethod(method string) string {
	switch method {
	case "newPage", "goto", "reload", "click", "dblclick", "tap", "fill", "press", "type", "hover",
		"check", "uncheck", "selectOption", "focus", "blur", "evaluateExpression", "evaluateExpressionHandle",
		"waitForSelector", "waitForLoadState", "waitForURL", "textContent", "innerText", "screenshot",
		"close", "tracingGroup", "expect":
		return method
	default:
		return "action"
	}
}
