package runtime

import (
	"context"

	"runisle/internal/nativeguest"
)

type ExecutionOutputReader interface {
	ExecutionOutput(context.Context, Ref, string, string, int) (nativeguest.Output, error)
}

func (n *Native) ExecutionOutput(ctx context.Context, ref Ref, tag, stream string, offset int) (nativeguest.Output, error) {
	r, err := n.guest(ctx, ref, nativeguest.Request{Action: "output", Tag: tag, Incarnation: ref.ID, Path: stream, Offset: offset, Limit: nativeguest.OutputChunk})
	return verifyOutput(r.Output, err, tag, stream, offset)
}

func (c *NativeClient) ExecutionOutput(ctx context.Context, ref Ref, tag, stream string, offset int) (nativeguest.Output, error) {
	r, err := c.call(ctx, nativeRequest{Action: "exec_output", Ref: ref, Tag: tag, Path: stream, Offset: offset})
	return verifyOutput(r.Output, err, tag, stream, offset)
}

func verifyOutput(page *nativeguest.Output, err error, tag, stream string, offset int) (nativeguest.Output, error) {
	if err != nil {
		return nativeguest.Output{}, err
	}
	if page == nil || page.Tag != tag || page.Stream != stream || page.Offset != offset || offset < 0 || offset > nativeguest.MaxExecutionStream-len(page.Data) || len(page.Data) > nativeguest.OutputChunk {
		return nativeguest.Output{}, nativeUnknown()
	}
	return *page, nil
}
