package runtime

import (
	"context"

	"runisle/internal/nativeguest"
)

func (n *Native) VerifyIsolation(ctx context.Context, ref Ref) error {
	reply, err := n.guest(ctx, ref, nativeguest.Request{Action: "network", Incarnation: ref.ID})
	return verifyNetworkReport(reply.Isolated, err)
}

func (c *NativeClient) VerifyIsolation(ctx context.Context, ref Ref) error {
	reply, err := c.call(ctx, nativeRequest{Action: "network", Ref: ref})
	return verifyNetworkReport(reply.Isolated, err)
}

func verifyNetworkReport(isolated bool, err error) error {
	if err != nil {
		return err
	}
	if !isolated {
		return networkUnverified()
	}
	return nil
}
