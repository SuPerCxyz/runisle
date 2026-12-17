// Package portrelay forwards a bounded private connection between two approved endpoints.
package portrelay

import (
	"context"
	"io"
)

const maxTransfer int64 = 32 << 20

func Forward(ctx context.Context, first, second io.ReadWriteCloser) {
	done := make(chan struct{}, 2)
	forward := func(target io.Writer, source io.Reader) {
		_, _ = io.Copy(target, io.LimitReader(source, maxTransfer))
		done <- struct{}{}
	}
	go forward(first, second)
	go forward(second, first)
	finished := 0
	select {
	case <-done:
		finished++
	case <-ctx.Done():
	}
	_ = first.Close()
	_ = second.Close()
	for ; finished < 2; finished++ {
		<-done
	}
}
