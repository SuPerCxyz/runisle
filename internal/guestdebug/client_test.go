package guestdebug

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestUnverifiedBreakpointCanBeCleared(t *testing.T) {
	var input, output bytes.Buffer
	for i, points := range []string{`[{"verified":false}]`, `[]`} {
		body := fmt.Sprintf(`{"type":"response","request_seq":%d,"success":true,"command":"setBreakpoints","body":{"breakpoints":%s}}`, i+1, points)
		fmt.Fprintf(&input, "Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := NewClient(ctx, &input, &output)
	err := client.SetBreakpoints(ctx, "/workspace", []Breakpoint{{Path: "main.go", Line: 17}})
	if !errors.Is(err, ErrBreakpoint) {
		t.Fatalf("adapter did not verify the line, got %v", err)
	}
	output.Reset()
	if err := client.SetBreakpoints(ctx, "/workspace", nil); err != nil ||
		!strings.Contains(output.String(), `"breakpoints":[]`) || !strings.Contains(output.String(), `"/workspace/main.go"`) {
		t.Fatalf("failed to clear the rejected breakpoint: %v", err)
	}
}
