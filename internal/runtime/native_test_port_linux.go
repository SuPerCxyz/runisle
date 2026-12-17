package runtime

import (
	"context"
	"io"
	"net/http"
)

// Keep the old Host RPC shape readable across a rolling upgrade. Both sides
// refuse new routes, even when the other side still advertises V3 capacity.
func retiredTestPort() error {
	return nativeProblem("UNSUPPORTED_CAPABILITY", "Cross-VM test routes are disabled. Run the application and browser in the same Guest.", 422)
}

func (*Native) PrivateTestCapacity() PrivateTestCapacity       { return PrivateTestCapacity{} }
func (*NativeClient) PrivateTestCapacity() PrivateTestCapacity { return PrivateTestCapacity{} }

func (*Native) ConfigureTestPort(context.Context, Ref, PrivateTestPort, bool) error {
	return retiredTestPort()
}
func (*NativeClient) ConfigureTestPort(context.Context, Ref, PrivateTestPort, bool) error {
	return retiredTestPort()
}
func (*Native) StartTestService(context.Context, Ref, Command) error {
	return retiredTestPort()
}
func (*NativeClient) StartTestService(context.Context, Ref, Command) error {
	return retiredTestPort()
}
func (*Native) OpenTestPort(context.Context, Ref, PrivateTestPort, bool) (io.ReadWriteCloser, error) {
	return nil, retiredTestPort()
}
func (*NativeClient) OpenTestPort(context.Context, Ref, PrivateTestPort, bool) (io.ReadWriteCloser, error) {
	return nil, retiredTestPort()
}
func (*Native) serveTestPort(_ context.Context, w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "Cross-VM test routes are disabled.", http.StatusGone)
}
