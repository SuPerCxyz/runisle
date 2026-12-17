//go:build linux && amd64 && runisle_browser_fixture

package runtime

import (
	"bytes"
	"context"
	"os"
)

// NewNativeBrowserFixture is the non-root Host Agent harness for the isolated KVM test.
func NewNativeBrowserFixture(ctx context.Context, cfg NativeConfig) (*Native, error) {
	return newNative(ctx, cfg, true)
}

func ConnectNativeBrowserFixture(ctx context.Context, socket string) (*NativeClient, NativeDescription, error) {
	return newNativeClient(ctx, socket, uint32(os.Getuid()))
}

// NativeBrowserFixtureBootFailures returns only known host boot indicators from the test VMM log.
func NativeBrowserFixtureBootFailures(n *Native) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var failed []string
	for id, vm := range n.vms {
		vm.log.mu.Lock()
		if bytes.Contains(vm.log.data, []byte("KVM_EXIT_FAIL_ENTRY")) {
			failed = append(failed, id+": KVM_EXIT_FAIL_ENTRY")
		}
		if bytes.Contains(vm.log.data, []byte("Kernel panic")) {
			failed = append(failed, id+": guest kernel panic")
		}
		vm.log.mu.Unlock()
	}
	return failed
}
