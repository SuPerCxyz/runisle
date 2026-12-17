package platform

import (
	"time"

	"runisle/internal/guestpreview"
	"runisle/internal/runtime"
)

// Only the original worker has the provider's in-memory traffic token.
// The API may delegate one authorized GET. No access token or ticket crosses
// the socket and no fallback calls Connect, wakes a Guest or changes its TTL.
type previewRead struct {
	Tenant, User, Key                       string
	Project, Sandbox, Instance, Incarnation string
	Ref                                     runtime.Ref
	Ownership                               int64
	Generation                              int
	Mapping                                 string
	Request                                 guestpreview.Request
	Issued, Until                           int64
}

func (r previewRead) valid(now time.Time) bool {
	n := now.UnixMilli()
	if r.Issued > n || r.Issued < n-5000 || r.Until <= n || r.Until > r.Issued+5000 || !r.Request.Valid() || r.Generation <= 0 {
		return false
	}
	for _, value := range []string{r.Tenant, r.User, r.Key, r.Project, r.Sandbox, r.Instance, r.Incarnation, r.Ref.ID, r.Ref.CreationKey} {
		if !ValidID(value) {
			return false
		}
	}
	return r.Mapping == "" && r.Request.Path == "/" || ValidID(r.Mapping)
}
