package nativeguest

import "net"

// Only the network observation survives the V3 preview protocol.
func (a *agent) preview(req Request) Response {
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 1 || interfaces[0].Name != "lo" || interfaces[0].Flags&net.FlagLoopback == 0 {
		return Response{Error: "NETWORK_UNVERIFIED"}
	}
	a.mu.Lock()
	if req.Incarnation == "" || req.Incarnation != a.ready.Incarnation || a.poisoned || a.shuttingDown || a.snapshotToken != "" {
		a.mu.Unlock()
		return Response{Error: "SYNC_CONFLICT"}
	}
	if req.Action == "network" {
		a.mu.Unlock()
		return Response{Isolated: true}
	}
	a.mu.Unlock()
	return Response{Error: "FEATURE_DISABLED"}
}
