package runtime

import (
	"errors"
	"testing"

	"runisle/internal/guestpty"
)

func TestEnvdSupervisorReceipts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		code      int
		stderr    string
		lost      bool
		success   bool
		want      int
		timeout   bool
		cancelled bool
	}{
		{"standard", 7, "", false, true, 7, false, false},
		{"cancelled", 221, "", true, true, 221, false, true},
		{"timeout", 222, "", false, true, 222, true, false},
		{"unconfirmed", 223, "", false, false, 0, false, false},
		{"reserved_user_exit", 224, "message221", false, true, 221, false, false},
		{"reserved_control_character", 224, "message224", false, true, 224, false, false},
		{"lost_user_exit", 224, "", true, false, 0, false, false},
		{"forged_exit", 224, "other579", false, false, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exit, err := parseSupervisedExit(Exit{Code: tc.code, Stderr: tc.stderr}, nil, tc.lost)
			if (err == nil) != tc.success || tc.success && (exit.Code != tc.want || exit.Cancelled != tc.cancelled || exit.TimedOut != tc.timeout || exit.Truncated != tc.lost) {
				t.Fatal("incorrect terminal receipt")
			}
			if tc.success && tc.code == guestpty.EscapedExit && exit.Stderr != "message" {
				t.Fatal("escaped receipt reached stderr")
			}
		})
	}
	if out, err := parseSupervisedExit(Exit{Code: guestpty.Cancelled}, errors.New("lost trailers"), false); err == nil || out.Cancelled {
		t.Fatal("accepted an incomplete cancellation")
	}
}

func TestEnvdTerminalIdentity(t *testing.T) {
	ref := Ref{"example", "first"}
	q := guestpty.Request{ID: "pty", Incarnation: "original"}
	a := envdTerminalTag(ref, q)
	if a == envdTerminalTag(Ref{"example", "other"}, q) || a == envdTerminalTag(Ref{"another", "first"}, q) || a == envdTerminalTag(ref, guestpty.Request{ID: q.ID, Incarnation: "replaced"}) || a == envdTerminalTag(ref, guestpty.Request{ID: "another", Incarnation: q.Incarnation}) {
		t.Fatal("a terminal tag crossed a creation, Guest, incarnation or terminal boundary")
	}
}
