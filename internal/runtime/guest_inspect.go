package runtime

import (
	"context"

	"runisle/internal/nativeguest"
)

// GuestInspector exposes only measurements collected by the pinned Guest
// agent. The Host Agent never inspects processes in the Host PID namespace.
type GuestInspector interface {
	InspectGuest(context.Context, Ref, string) (nativeguest.Inspection, error)
}
