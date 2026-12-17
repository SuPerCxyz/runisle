package runtime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"sync"
	"time"

	"runisle/internal/guestpty"
)

// envd Connect does not replay output. The database retains the last byte
// offset and stream identifier, never the transcript or stdin.
type EnvdPTYCursor struct {
	Stream     string
	Offset     int64
	Next       int64
	Rows, Cols int
}

type envdStreams struct {
	sync.Mutex
	items map[string]*envdStream
}

type envdStream struct {
	mu                     sync.Mutex
	cancel                 context.CancelFunc
	id                     string
	base                   int64
	output                 []byte
	ready                  chan struct{}
	started, failed, ended bool
	expires                time.Time
	timer                  *time.Timer
}

func envdTerminalTag(ref Ref, q guestpty.Request) string {
	sum := sha256.Sum256([]byte(ref.ID + "\x00" + ref.CreationKey + "\x00" + q.Incarnation + "\x00" + q.ID))
	return fmt.Sprintf("pty-%x", sum[:])
}

func envdUnavailable() error {
	return &Error{Code: "PTY_SESSION_MISSING", Message: "The Guest terminal cannot be confirmed. No input has been retried.", Status: 409}
}

// Closing a stream only detaches the observer. The provider owns the terminal.
func (cache *envdStreams) remove(tag string, p *envdStream) {
	cache.Lock()
	defer cache.Unlock()
	if cache.items[tag] == p {
		delete(cache.items, tag)
		p.timer.Stop()
		p.cancel()
		p.mu.Lock()
		clear(p.output)
		p.output = nil
		p.mu.Unlock()
	}
}

func (e *E2B) attachTerminal(ctx context.Context, d e2bInstance, tag string, q guestpty.Request, c EnvdPTYCursor) (*envdStream, error) {
	deadline := q.Deadline
	if !d.EndAt.IsZero() && d.EndAt.Before(deadline) {
		deadline = d.EndAt
	}
	budget := min(time.Until(deadline), 24*time.Hour)
	if budget <= 0 {
		return nil, envdUnavailable()
	}
	cache := &e.terminals
	cache.Lock()
	if cache.items == nil {
		cache.items = map[string]*envdStream{}
	}
	p := cache.items[tag]
	if p != nil {
		p.mu.Lock()
		valid := !p.failed && time.Now().Before(p.expires) && (c.Stream == "" || c.Stream == p.id)
		if !valid {
			delete(cache.items, tag)
			p.timer.Stop()
			p.cancel()
			clear(p.output)
			p.output = nil
		}
		p.mu.Unlock()
		if !valid {
			p = nil
		}
	}
	if p == nil {
		if len(cache.items) >= 256 {
			cache.Unlock()
			return nil, &Error{Code: "PTY_CAPACITY", Message: "Too many active Guest terminal streams.", Status: 429}
		}
		live, cancel := context.WithDeadline(context.Background(), deadline)
		p = &envdStream{id: rand.Text(), cancel: cancel, ready: make(chan struct{}), expires: deadline}
		// Reserve one gap byte so any client at the old offset observes
		// truncation even when nothing new has arrived after reconnect.
		if q.Action != guestpty.Open {
			p.base = c.Offset + 1
		}
		p.timer = time.AfterFunc(min(45*time.Second, budget), func() { cache.remove(tag, p) })
		cache.items[tag] = p
		go e.readTerminal(live, p, d, tag, q, budget)
	} else {
		p.timer.Reset(min(45*time.Second, budget))
	}
	cache.Unlock()
	select {
	case <-ctx.Done():
		return nil, transportFailure()
	case <-p.ready:
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.started || p.failed {
			return nil, envdUnavailable()
		}
		return p, nil
	}
}

func (e *E2B) readTerminal(ctx context.Context, p *envdStream, d e2bInstance, tag string, q guestpty.Request, budget time.Duration) {
	defer p.cancel()
	path := "/process.Process/Connect"
	var body any = map[string]any{"process": processSelector(tag)}
	if q.Action == guestpty.Open {
		path = "/process.Process/Start"
		input := Command{Executable: q.Executable, Args: q.Args, Env: maps.Clone(q.Env), Directory: q.Directory, Timeout: budget, Tag: tag,
			PTY: &TerminalSize{Rows: q.Rows, Columns: q.Cols}}
		if input.Env == nil {
			input.Env = map[string]string{}
		}
		if _, exists := input.Env["TERM"]; !exists {
			input.Env["TERM"] = "xterm-256color"
		}
		body = envdStart(supervisedCommand(input, "pty"))
	}
	stream, err := e.openEnvdStream(ctx, d, path, body, budget+3*time.Second)
	var exit Exit
	if err == nil {
		defer stream.Close()
		exit, err = consumeEnvdStream(io.LimitReader(stream, maxStreamBytes), func(_ uint32, data []byte) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !p.started {
				p.started = true
				close(p.ready)
			}
			if len(data) > guestpty.MaxOutput {
				p.base += int64(len(p.output) + len(data) - guestpty.MaxOutput)
				p.output = append(p.output[:0], data[len(data)-guestpty.MaxOutput:]...)
			} else {
				if drop := len(p.output) + len(data) - guestpty.MaxOutput; drop > 0 {
					copy(p.output, p.output[drop:])
					p.output = p.output[:len(p.output)-drop]
					p.base += int64(drop)
				}
				p.output = append(p.output, data...)
			}
			return nil
		})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = true
	p.failed = err != nil || !terminalComplete(exit)
	if !p.started {
		close(p.ready)
	}
}

func terminalComplete(exit Exit) bool {
	return exit.Code == 0 || exit.Code == guestpty.Cancelled || exit.Code == guestpty.TimedOut
}

func (e *E2B) stopTerminal(ctx context.Context, d e2bInstance, tag string) error {
	err := e.processCall(ctx, d, "SendSignal", map[string]any{"process": processSelector(tag), "signal": "SIGNAL_SIGTERM"})
	if err != nil && !IsMissing(err) && !IsUncertain(err) {
		return err
	}
	stream, err := e.openEnvdStream(ctx, d, "/process.Process/Connect", map[string]any{"process": processSelector(tag)}, 3*time.Second)
	if err != nil {
		return err
	}
	defer stream.Close()
	exit, err := consumeEnvdStream(io.LimitReader(stream, maxStreamBytes), func(uint32, []byte) error { return nil })
	if err != nil || !terminalComplete(exit) {
		return envdUnavailable()
	}
	cache := &e.terminals
	cache.Lock()
	p := cache.items[tag]
	cache.Unlock()
	if p != nil {
		cache.remove(tag, p)
	}
	return nil
}

func (e *E2B) EnvdTerminal(ctx context.Context, ref Ref, q guestpty.Request, c EnvdPTYCursor) (guestpty.State, string, error) {
	state := guestpty.State{ID: q.ID, Rows: c.Rows, Cols: c.Cols, State: guestpty.Running, NextInputSequence: c.Next}
	if q.ID == "" || q.Incarnation == "" || q.Cursor < 0 || c.Offset < 0 || !guestpty.ValidSize(c.Rows, c.Cols) {
		return state, "", protocolFailure()
	}
	d, err := e.supervisedGuest(ctx, ref)
	if err != nil {
		return state, "", err
	}
	tag := envdTerminalTag(ref, q)
	if q.Action == guestpty.Close {
		if err := e.stopTerminal(ctx, d, tag); err != nil {
			return state, "", err
		}
		state.State, state.EOF = guestpty.Closed, true
		return state, "", nil
	}
	if q.Action == guestpty.Write || q.Action == guestpty.Resize {
		payload := map[string]any{"process": processSelector(tag)}
		action := "Update"
		if q.Action == guestpty.Write {
			if q.Sequence != c.Next || len(q.Input) > guestpty.MaxInput {
				return state, "", protocolFailure()
			}
			payload["input"] = map[string]any{"pty": q.Input}
			action = "SendInput"
			state.NextInputSequence++
		} else {
			if !guestpty.ValidSize(q.Rows, q.Cols) {
				return state, "", protocolFailure()
			}
			payload["pty"] = map[string]any{"size": TerminalSize{Rows: q.Rows, Columns: q.Cols}}
			state.Rows, state.Cols = q.Rows, q.Cols
		}
		if err := e.processCall(ctx, d, action, payload); err != nil {
			return guestpty.State{}, "", err
		}
		state.Cursor = c.Offset
		return state, c.Stream, nil
	}
	if q.Action != guestpty.Read && q.Action != guestpty.Open {
		return state, "", protocolFailure()
	}
	p, err := e.attachTerminal(ctx, d, tag, q, c)
	if err != nil {
		return state, "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed {
		return state, "", envdUnavailable()
	}
	state.Cursor = p.base + int64(len(p.output))
	if q.Cursor > state.Cursor {
		return state, "", &Error{Code: "INVALID_ARGUMENT", Status: 400, Message: "The terminal cursor exceeds observed output."}
	}
	state.Truncated = q.Cursor < p.base
	state.Output = append([]byte(nil), p.output[max(int64(0), q.Cursor-p.base):]...)
	if p.ended {
		state.State, state.EOF = guestpty.Exited, true
	}
	return state, p.id, nil
}
