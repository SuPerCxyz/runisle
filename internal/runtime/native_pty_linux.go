package runtime

import (
	"context"
	"time"

	"runisle/internal/guestpty"
	"runisle/internal/nativeguest"
)

func (n *Native) GuestPTY(ctx context.Context, ref Ref, input guestpty.Request) (guestpty.State, error) {
	vm, err := n.lookup(ref)
	if err != nil {
		return guestpty.State{}, err
	}
	vm.mu.Lock()
	endAt := vm.instance.EndAt
	vm.mu.Unlock()
	// The Guest verifies its own boot identity. The application separately
	// fences the terminal against the platform Sandbox incarnation.
	input.Incarnation = ref.ID
	if input.Action == guestpty.Open && input.Deadline.After(endAt) {
		input.Deadline = endAt
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	response, err := n.guest(ctx, ref, nativeguest.Request{Action: "pty", PTY: &input})
	return checkPTYResponse(response.PTY, input, err)
}

func (c *NativeClient) GuestPTY(ctx context.Context, ref Ref, input guestpty.Request) (guestpty.State, error) {
	response, err := c.call(ctx, nativeRequest{Action: "pty", Ref: ref, PTY: &input})
	return checkPTYResponse(response.PTY, input, err)
}

func checkPTYResponse(state *guestpty.State, request guestpty.Request, err error) (guestpty.State, error) {
	if err != nil {
		return guestpty.State{}, err
	}
	if state == nil || state.ID != request.ID || state.Cursor < request.Cursor || len(state.Output) > guestpty.MaxOutput ||
		!guestpty.ValidSize(state.Rows, state.Cols) || state.NextInputSequence < 0 || state.NextInputSequence > guestpty.MaxSequence {
		return guestpty.State{}, nativeUnknown()
	}
	switch state.State {
	case guestpty.Running, guestpty.Exited, guestpty.Closed, guestpty.Expired, guestpty.Lost:
	default:
		return guestpty.State{}, nativeUnknown()
	}
	if state.EOF == (state.State == guestpty.Running) {
		return guestpty.State{}, nativeUnknown()
	}
	return *state, nil
}
