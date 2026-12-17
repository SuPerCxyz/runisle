package nativeguest

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"
)

func TestShutdownConfirmation(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, check := range []string{"ack", "wrong", "missing", "timeout", "stale", "unsupported", "legacy"} {
		t.Run(check, func(t *testing.T) {
			a := &agent{ready: Ready{Incarnation: "current"}, root: root}
			if a.dispatch(Request{Action: "ready"}).Ready.ShutdownProtocol != "" || a.dispatch(Request{Action: "ready", Tag: ShutdownV1}).Ready.ShutdownProtocol != ShutdownV1 {
				t.Fatal("wrong compatibility marker")
			}
			guest, host := net.Pipe()
			defer guest.Close()
			defer host.Close()
			guest.SetDeadline(time.Now().Add(2 * time.Second))
			host.SetDeadline(time.Now().Add(2 * time.Second))
			req := Request{Action: "shutdown", Incarnation: "current", Tag: ShutdownV1}
			switch check {
			case "legacy":
				req.Tag = ""
			case "unsupported":
				req.Tag = "unknown"
			}
			result := make(chan bool, 1)
			go func() { result <- a.confirmShutdown(guest, bufio.NewReader(guest), req) }()
			var resp Response
			if err := ReadFrame(bufio.NewReader(host), &resp, 4096); err != nil {
				t.Fatal(err)
			}
			if check == "unsupported" {
				if resp.Error != "INVALID_ARGUMENT" {
					t.Fatal("unknown handshake did not fail closed")
				}
			} else if check == "legacy" {
				if resp.Error != "" || resp.ShutdownChallenge != "" {
					t.Fatal("legacy request tried negotiation")
				}
			} else {
				if resp.Error != "" || len(resp.ShutdownChallenge) != 32 {
					t.Fatal("missing receipt challenge")
				}
				if !a.dispatch(Request{Action: "ready"}).Ready.Quiesced {
					t.Fatal("work reopened before shutdown confirmation")
				}
				if repeated := a.prepareShutdown("current"); repeated.Error == "" {
					t.Fatal("concurrent shutdown accepted")
				}
				ack := Request{Action: "shutdown_ack", Incarnation: "current", Tag: resp.ShutdownChallenge}
				switch check {
				case "missing":
					host.Close()
				case "timeout":
					guest.SetReadDeadline(time.Now())
				default:
					if check == "wrong" {
						ack.Tag = "not-the-challenge"
					}
					if check == "stale" {
						ack.Incarnation = "preceding"
					}
					if err := json.NewEncoder(host).Encode(ack); err != nil {
						t.Fatal(err)
					}
				}
			}
			want := check == "legacy" || check == "ack"
			if <-result != want || a.shuttingDown != want {
				t.Fatal("unexpected decision or unconfirmed request left the Guest locked")
			}
		})
	}
}
