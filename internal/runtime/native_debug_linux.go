package runtime

import (
	"context"
	"slices"
	"time"

	"runisle/internal/guestdebug"
	"runisle/internal/nativeguest"
)

func (n *Native) DebugAdapters() []string { return slices.Clone(n.cfg.DebugTools) }

func (n *Native) GuestDebug(ctx context.Context, ref Ref, req guestdebug.Request) (guestdebug.View, error) {
	if len(n.cfg.DebugTools) == 0 || (req.Action == "start" && (req.Start == nil || !slices.Contains(n.cfg.DebugTools, req.Start.Adapter))) {
		return guestdebug.View{}, nativeProblem("UNSUPPORTED_CAPABILITY", "Guest debugging is unavailable on this Native Host.", 422)
	}
	vm, err := n.lookup(ref)
	if err != nil {
		return guestdebug.View{}, err
	}
	if req.Action == "start" {
		vm.mu.Lock()
		deadline := vm.instance.EndAt
		vm.mu.Unlock()
		if req.Deadline.After(deadline) || !time.Now().Before(req.Deadline) {
			return guestdebug.View{}, nativeProblem("EXPIRED", "The debug deadline exceeds this Guest's runtime.", 409)
		}
		req.CPUMillis = n.cfg.DebugCPUMillis
	}
	req.Incarnation = ref.ID
	reply, err := n.guest(ctx, ref, nativeguest.Request{Action: "debug", Debug: &req})
	if err != nil {
		return guestdebug.View{}, err
	}
	if reply.Debug == nil {
		return guestdebug.View{}, nativeUnknown()
	}
	return *reply.Debug, nil
}

func (c *NativeClient) DebugAdapters() []string { return slices.Clone(c.info.DebugTools) }

func (c *NativeClient) GuestDebug(ctx context.Context, ref Ref, req guestdebug.Request) (guestdebug.View, error) {
	reply, err := c.call(ctx, nativeRequest{Action: "debug", Ref: ref, Debug: &req})
	if err != nil {
		return guestdebug.View{}, err
	}
	if reply.Debug == nil {
		return guestdebug.View{}, nativeUnknown()
	}
	return *reply.Debug, nil
}

func (n *Native) verifiedDebugTools(detected []string) []string {
	var tools []string
	for _, adapter := range n.cfg.DebugTools {
		if slices.Contains(detected, adapter) {
			tools = append(tools, adapter)
		}
	}
	return tools
}
