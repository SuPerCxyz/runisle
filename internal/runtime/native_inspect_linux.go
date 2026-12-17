package runtime

import (
	"context"
	"math"
	"strings"

	"runisle/internal/nativeguest"
)

func (n *Native) InspectGuest(ctx context.Context, ref Ref, action string) (nativeguest.Inspection, error) {
	if action != "metrics" && action != "processes" {
		return nativeguest.Inspection{}, invalidTransfer()
	}
	reply, err := n.guest(ctx, ref, nativeguest.Request{Action: action, Incarnation: ref.ID})
	return verifiedInspection(action, reply.Inspection, err)
}

func (c *NativeClient) InspectGuest(ctx context.Context, ref Ref, action string) (nativeguest.Inspection, error) {
	if action != "metrics" && action != "processes" {
		return nativeguest.Inspection{}, invalidTransfer()
	}
	reply, err := c.call(ctx, nativeRequest{Action: action, Ref: ref})
	return verifiedInspection(action, reply.Inspection, err)
}

func verifiedInspection(action string, report *nativeguest.Inspection, err error) (nativeguest.Inspection, error) {
	var empty nativeguest.Inspection
	if err != nil {
		return empty, err
	}
	if report == nil {
		return empty, nativeUnknown()
	}
	if action == "metrics" {
		m := report.Metrics
		if report.Processes != nil || m == nil || m.ObservedAt.IsZero() || m.MemoryBytes > 1<<40 || m.DiskBytes > 1<<40 || m.CPUPercent != nil && (math.IsNaN(*m.CPUPercent) || *m.CPUPercent < 0 || *m.CPUPercent > 100) {
			return empty, protocolFailure()
		}
		return *report, nil
	}
	if action != "processes" || report.Metrics != nil || report.Processes == nil || len(report.Processes) > 256 {
		return empty, protocolFailure()
	}
	prior := 1
	for _, p := range report.Processes {
		if p.PID <= prior || p.PID > 2147483647 || p.ExecutionID != "" && !nativeID.MatchString(strings.ReplaceAll(p.ExecutionID, "_", "-")) {
			return empty, protocolFailure()
		}
		switch p.State {
		case "running", "sleeping", "waiting", "stopped", "exited", "idle", "unknown":
		default:
			return empty, protocolFailure()
		}
		prior = p.PID
	}
	return *report, nil
}
