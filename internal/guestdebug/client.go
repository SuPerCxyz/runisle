// Package guestdebug implements the bounded subset of DAP used inside a Guest.
package guestdebug

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxMessage = 256 << 10

var (
	ErrProtocol   = errors.New("debug adapter protocol could not be verified")
	ErrRejected   = errors.New("debug adapter rejected the operation")
	ErrBreakpoint = errors.New("a breakpoint was not verified by the debug adapter")
)

type message struct {
	Type    string          `json:"type"`
	ReplyTo int             `json:"request_seq"`
	Success bool            `json:"success"`
	Command string          `json:"command"`
	Event   string          `json:"event"`
	Body    json.RawMessage `json:"body"`
}

type pausedFrame struct {
	Frame
	reference int
}

type Client struct {
	send           io.Writer
	incoming       chan message
	ended          chan struct{}
	pending        map[int]message
	breakpoints    map[string][]int
	next           int
	thread         int
	initialized    bool
	state          string
	event          string
	frames         []pausedFrame
	frameID        int
	stackTruncated bool
}

func NewClient(ctx context.Context, input io.Reader, output io.Writer) *Client {
	c := &Client{send: output, incoming: make(chan message, 32), ended: make(chan struct{}),
		pending: map[int]message{}, breakpoints: map[string][]int{}, state: "starting"}
	go func() {
		defer close(c.ended)
		defer close(c.incoming)
		reader := bufio.NewReaderSize(input, 512)
		for {
			msg, err := readMessage(reader)
			if err != nil {
				return
			}
			if msg.Type == "event" && msg.Event == "output" {
				continue
			}
			select {
			case c.incoming <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	return c
}

func readMessage(reader *bufio.Reader) (message, error) {
	length := 0
	for lines := 0; lines < 3; lines++ {
		raw, err := reader.ReadSlice('\n')
		if err != nil || !strings.HasSuffix(string(raw), "\r\n") {
			return message{}, ErrProtocol
		}
		line := strings.TrimSuffix(string(raw), "\r\n")
		if line == "" && length > 0 {
			break
		}
		name, data, found := strings.Cut(line, ": ")
		if !found {
			return message{}, ErrProtocol
		}
		switch name {
		case "Content-Length":
			if length != 0 {
				return message{}, ErrProtocol
			}
			length, err = strconv.Atoi(data)
			if err != nil || length < 1 || length > maxMessage {
				return message{}, ErrProtocol
			}
		case "Content-Type":
		default:
			return message{}, ErrProtocol
		}
		if lines == 2 {
			return message{}, ErrProtocol
		}
	}
	data := make([]byte, length)
	var msg message
	if _, err := io.ReadFull(reader, data); err != nil || json.Unmarshal(data, &msg) != nil {
		return msg, ErrProtocol
	}
	return msg, nil
}

func (c *Client) sendRequest(command string, args any) (int, error) {
	c.next++
	packet, err := json.Marshal(map[string]any{"seq": c.next, "type": "request", "command": command, "arguments": args})
	if err != nil || len(packet) > maxMessage {
		return 0, ErrProtocol
	}
	wire := append(fmt.Appendf(nil, "Content-Length: %d\r\n\r\n", len(packet)), packet...)
	if n, err := c.send.Write(wire); err != nil || n != len(wire) {
		return 0, ErrProtocol
	}
	return c.next, nil
}

func (c *Client) accept(msg message) error {
	switch msg.Type {
	case "response":
		if msg.ReplyTo < 1 || msg.ReplyTo > c.next || len(c.pending) >= 8 {
			return ErrProtocol
		}
		c.pending[msg.ReplyTo] = msg
	case "event":
		switch msg.Event {
		case "initialized":
			c.initialized = true
		case "stopped":
			var body struct {
				Reason string `json:"reason"`
				Thread int    `json:"threadId"`
			}
			if json.Unmarshal(msg.Body, &body) != nil || body.Thread < 1 || body.Thread > 2147483647 {
				return ErrProtocol
			}
			reason := body.Reason
			switch reason {
			case "breakpoint", "step", "pause", "entry", "exception":
			default:
				reason = "stopped"
			}
			c.state, c.event, c.thread = "paused", reason, body.Thread
			c.frames = nil
		case "continued":
			c.state, c.event = "running", "continued"
			c.frames = nil
		case "exited", "terminated":
			c.state, c.event = "stopped", "terminated"
			c.frames = nil
		}
	default:
		// Reject adapter-initiated actions such as runInTerminal.
		return ErrProtocol
	}
	return nil
}

func (c *Client) receive(ctx context.Context) error {
	select {
	case msg, ok := <-c.incoming:
		if !ok {
			return ErrProtocol
		}
		return c.accept(msg)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) wait(ctx context.Context, seq int, command string, result any) error {
	for {
		if reply, ok := c.pending[seq]; ok {
			delete(c.pending, seq)
			if reply.Command != command {
				return ErrProtocol
			}
			if !reply.Success {
				return ErrRejected
			}
			if result != nil && json.Unmarshal(reply.Body, result) != nil {
				return ErrProtocol
			}
			return nil
		}
		if err := c.receive(ctx); err != nil {
			return err
		}
	}
}

func (c *Client) call(ctx context.Context, command string, args, result any) error {
	seq, err := c.sendRequest(command, args)
	if err != nil {
		return err
	}
	return c.wait(ctx, seq, command, result)
}

func (c *Client) Launch(ctx context.Context, spec Start, workspace, python string) error {
	if err := c.call(ctx, "initialize", map[string]any{"adapterID": spec.Adapter, "clientID": "runisle",
		"pathFormat": "path", "linesStartAt1": true, "columnsStartAt1": true, "supportsVariablePaging": true}, nil); err != nil {
		return err
	}
	args := map[string]any{"program": path.Join(workspace, spec.Program), "cwd": path.Join(workspace, spec.WorkingDir), "args": spec.Args}
	if spec.Adapter == Delve {
		args["mode"] = "exec"
		args["stopOnEntry"] = true
	} else {
		args["python"] = []string{python}
		args["console"] = "internalConsole"
		args["justMyCode"] = true
		args["stopOnEntry"] = true
		args["subProcess"] = false
	}
	if args["args"] == nil || spec.Args == nil {
		args["args"] = []string{}
	}
	seq, err := c.sendRequest("launch", args)
	if err != nil {
		return err
	}
	for !c.initialized {
		if reply, ok := c.pending[seq]; ok && !reply.Success {
			return ErrRejected
		}
		if err := c.receive(ctx); err != nil {
			return err
		}
	}
	if err := c.SetBreakpoints(ctx, workspace, spec.Breakpoints); err != nil {
		return err
	}
	if err := c.call(ctx, "configurationDone", map[string]any{}, nil); err != nil {
		return err
	}
	if err := c.wait(ctx, seq, "launch", nil); err != nil {
		return err
	}
	if c.state == "starting" {
		c.state, c.event = "running", "launched"
	}
	return nil
}

func (c *Client) SetBreakpoints(ctx context.Context, workspace string, points []Breakpoint) error {
	next := make(map[string][]int)
	for _, point := range points {
		source := path.Join(workspace, point.Path)
		next[source] = append(next[source], point.Line)
	}
	paths := make([]string, 0, len(c.breakpoints)+len(next))
	for source := range next {
		paths = append(paths, source)
	}
	for source := range c.breakpoints {
		if _, found := next[source]; !found {
			paths = append(paths, source)
		}
	}
	sort.Strings(paths)
	for _, source := range paths {
		lines := next[source]
		breakpoints := make([]map[string]int, 0, len(lines))
		for _, line := range lines {
			breakpoints = append(breakpoints, map[string]int{"line": line})
		}
		var reply struct {
			Breakpoints []struct{ Verified bool } `json:"breakpoints"`
		}
		if err := c.call(ctx, "setBreakpoints", map[string]any{"source": map[string]string{"path": source}, "breakpoints": breakpoints}, &reply); err != nil {
			return err
		}
		if len(reply.Breakpoints) != len(breakpoints) {
			return ErrProtocol
		}
		// The adapter replaces each file separately. Track partially applied
		// files so that the next edit can also clear their breakpoints.
		if len(lines) == 0 {
			delete(c.breakpoints, source)
		} else {
			c.breakpoints[source] = lines
		}
		for _, bp := range reply.Breakpoints {
			if !bp.Verified {
				return ErrBreakpoint
			}
		}
	}
	return nil
}

func (c *Client) Drain() error {
	for i := 0; i < 128; i++ {
		select {
		case msg, ok := <-c.incoming:
			if !ok {
				if c.state == "stopped" {
					return nil
				}
				return ErrProtocol
			}
			if err := c.accept(msg); err != nil {
				return err
			}
		default:
			return nil
		}
	}
	return ErrProtocol
}

func (c *Client) Advance(ctx context.Context, action string) error {
	names := map[string]string{"continue": "continue", "next": "next", "pause": "pause", "step_in": "stepIn", "step_out": "stepOut"}
	command, ok := names[action]
	if !ok || c.state != "paused" && action != "pause" || c.state != "running" && action == "pause" {
		return ErrRejected
	}
	thread := c.thread
	if thread == 0 && action == "pause" {
		var reply struct {
			Threads []struct {
				ID int `json:"id"`
			} `json:"threads"`
		}
		if err := c.call(ctx, "threads", map[string]any{}, &reply); err != nil {
			return err
		}
		if len(reply.Threads) == 0 || reply.Threads[0].ID <= 0 {
			return ErrRejected
		}
		thread = reply.Threads[0].ID
	}
	seq, err := c.sendRequest(command, map[string]int{"threadId": thread})
	if err != nil {
		return err
	}
	savedState, savedEvent := c.state, c.event
	if action != "pause" {
		c.state, c.event = "running", action
	}
	err = c.wait(ctx, seq, command, nil)
	if errors.Is(err, ErrRejected) && c.state == "running" && c.event == action {
		c.state, c.event = savedState, savedEvent
	}
	return err
}

func (c *Client) View() View { return View{State: c.state, Event: c.event} }

func (c *Client) Inspect(ctx context.Context, workspace string, frameID *int, vars bool) (View, error) {
	view := c.View()
	if view.State != "paused" {
		return view, nil
	}
	if c.frames == nil {
		if err := c.readStack(ctx, workspace); err != nil {
			if errors.Is(err, ErrRejected) && (!vars || c.state != "paused") {
				// Entry stops can precede the debugger publishing its first stack.
				return c.View(), nil
			}
			return view, err
		}
	}
	view.Truncated = c.stackTruncated
	for _, frame := range c.frames {
		view.Frames = append(view.Frames, frame.Frame)
	}
	if !vars || len(c.frames) == 0 {
		return view, nil
	}
	for _, frame := range c.frames {
		if frame.Path != "" && (frameID == nil || frame.ID == *frameID) {
			return c.addVariables(ctx, view, frame.reference)
		}
	}
	return view, ErrRejected
}

func (c *Client) readStack(ctx context.Context, workspace string) error {
	var reply struct {
		Frames []struct {
			ID     int    `json:"id"`
			Name   string `json:"name"`
			Source struct {
				Path string `json:"path"`
			} `json:"source"`
			Line int `json:"line"`
		} `json:"stackFrames"`
		Total int `json:"totalFrames"`
	}
	if err := c.call(ctx, "stackTrace", map[string]int{"threadId": c.thread, "startFrame": 0, "levels": MaxFrames}, &reply); err != nil {
		return err
	}
	c.stackTruncated = reply.Total > MaxFrames || len(reply.Frames) > MaxFrames
	c.frames = make([]pausedFrame, 0, min(len(reply.Frames), MaxFrames))
	for _, item := range reply.Frames[:min(len(reply.Frames), MaxFrames)] {
		if item.ID < 0 || item.ID > 2147483647 {
			continue
		}
		c.frameID++
		frame := Frame{ID: c.frameID, Name: bounded(item.Name, 255)}
		if value, ok := strings.CutPrefix(item.Source.Path, workspace+"/"); ok && ValidPath(value) && value != "." &&
			item.Line > 0 && item.Line <= 2147483647 {
			frame.Path, frame.Line = value, item.Line
		}
		c.frames = append(c.frames, pausedFrame{Frame: frame, reference: item.ID})
	}
	return nil
}

func (c *Client) addVariables(ctx context.Context, view View, frame int) (View, error) {
	var scopes struct {
		Scopes []struct {
			Name      string `json:"name"`
			Reference int    `json:"variablesReference"`
			Expensive bool   `json:"expensive"`
		} `json:"scopes"`
	}
	if err := c.call(ctx, "scopes", map[string]int{"frameId": frame}, &scopes); err != nil {
		return view, err
	}
	for _, scope := range scopes.Scopes {
		if scope.Reference <= 0 || scope.Expensive || (scope.Name != "Locals" && scope.Name != "Arguments") {
			continue
		}
		var result struct {
			Variables []struct {
				Name  string
				Value string
				Type  string
			} `json:"variables"`
		}
		remaining := MaxVariables - len(view.Variables)
		if remaining == 0 {
			view.Truncated = true
			break
		}
		if err := c.call(ctx, "variables", map[string]int{"variablesReference": scope.Reference, "start": 0, "count": remaining}, &result); err != nil {
			return view, err
		}
		for _, variable := range result.Variables[:min(remaining, len(result.Variables))] {
			view.Truncated = view.Truncated || len(variable.Value) > 1024 || len(variable.Name) > 255
			view.Variables = append(view.Variables, Variable{Name: bounded(variable.Name, 255), Type: bounded(variable.Type, 128), Value: bounded(variable.Value, 1024)})
		}
		view.Truncated = view.Truncated || len(result.Variables) >= remaining
	}
	return view, nil
}

func bounded(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	s = s[:limit]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
