//go:build linux

package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runisle/internal/nativeguest"
)

func TestNativeGracefulStopRecoversCleanupWithoutGuest(t *testing.T) {
	root := t.TempDir()
	ref := Ref{ID: "native-graceful-retry", CreationKey: "native-graceful-retry"}
	done := make(chan struct{})
	close(done)
	vm := &nativeVM{instance: Instance{ID: ref.ID, State: "running", GracefulShutdown: true}, done: done,
		dir: filepath.Join(root, "attempt"), slot: 0}
	n := &Native{cfg: NativeConfig{Root: root, GracefulStop: true}, vms: map[string]*nativeVM{ref.ID: vm},
		slots: []bool{true}, fingerprint: "native-fixture"}
	if err := os.Mkdir(vm.dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Simulate failure to write the final claim after receiving the Guest
	// shutdown acknowledgment and observing an already exited VMM.
	if err := n.GracefulStop(context.Background(), ref); err == nil || vm.cleaned {
		t.Fatal("the missing claim directory did not preserve the cleanup retry")
	}
	if err := os.Mkdir(filepath.Join(root, "claims"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := n.GracefulStop(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if n.slots[0] || !vm.cleaned {
		t.Fatal("retry did not release the original runtime slot")
	}
	observed, err := n.Get(context.Background(), ref)
	if err != nil || observed.State != "stopped" || !observed.GracefulShutdown {
		t.Fatalf("the settled receipt did not preserve the graceful exit: %+v %v", observed, err)
	}
}

func TestNativeShutdownExchange(t *testing.T) {
	const challenge = "0123456789abcdef0123456789abcdef"
	for _, test := range []struct {
		name, proto, response string
		ok                    bool
	}{
		{"legacy", "", "{\"Error\":\"\",\"Exit\":null,\"Ready\":null,\"File\":null}", true},
		{"ack", nativeguest.ShutdownV1, "{\"Error\":\"\",\"ShutdownChallenge\":\"" + challenge + "\"}", true},
		{"missing", nativeguest.ShutdownV1, "{}", false},
		{"legacy-confused", "", "{\"Error\":\"\",\"ShutdownChallenge\":\"" + challenge + "\"}", false},
		{"malformed", nativeguest.ShutdownV1, "{\"Error\":\"\",\"ShutdownChallenge\":\"not_a_nonce\"}", false},
		{"sync-error", nativeguest.ShutdownV1, "{\"Error\":\"GUEST_SHUTDOWN_SYNC_FAILED\"}", false},
		{"null", "", "null", false},
		{"missing-state", "", "{}", false},
		{"unexpected-reply", "", "{\"Error\":\"\",\"File\":{}}", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var wire bytes.Buffer
			err := requestShutdown(&wire, bufio.NewReader(strings.NewReader(test.response+"\n")), "vm1", test.proto)
			if (err == nil) != test.ok {
				t.Fatalf("unexpected exchange error %v", err)
			}
			decoder := json.NewDecoder(&wire)
			var req nativeguest.Request
			if decoder.Decode(&req) != nil || req.Action != "shutdown" || req.Tag != test.proto || req.Incarnation != "vm1" {
				t.Fatal("wrong target or protocol")
			}
			if test.ok && test.proto != "" {
				var ack nativeguest.Request
				if decoder.Decode(&ack) != nil || ack.Action != "shutdown_ack" || ack.Tag != challenge || ack.Incarnation != "vm1" {
					t.Fatal("acknowledgment did not match sync receipt")
				}
			}
			if decoder.More() {
				t.Fatal("unexpected extra response")
			}
		})
	}
}
