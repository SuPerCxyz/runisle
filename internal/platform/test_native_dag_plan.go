package platform

import "encoding/json"

const disabledTestRoute = "Cross-VM test services and managed tunnels are disabled. Run the application and browser in the same Guest, or choose an existing authorized external target."
const disabledRemoteLoopback = "A remote browser cannot use a Guest-local service. Select a browser in the same Guest or an authorized external URL."

func unsupportedTestRoute() error {
	return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", disabledTestRoute)
}

// A historical matrix remains readable. It cannot confer routing authority
// on an upgraded worker, even if a V3 preview or lease is still current.
func (cell testCell) disabledTopology() bool {
	if len(cell.Components) > 1 {
		return true
	}
	for _, component := range cell.Components {
		if len(component.ServiceBindings) > 0 {
			return true
		}
	}
	if cell.Route == nil {
		return false
	}
	var route nativeTestRoute
	return json.Unmarshal(*cell.Route, &route) != nil || route.Kind != "direct" || route.Tunnel != nil
}
