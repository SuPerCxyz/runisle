package platform

import (
	"context"
	"runisle/internal/guestpreview"
	"time"
)

type PreviewTicket struct {
	URI    string    `json:"preview_uri"`
	Path   string    `json:"path"`
	Until  time.Time `json:"expires_at"`
	Ticket string    `json:"ticket,omitempty"`
}

func (*Service) IssuePreviewTicket(context.Context, Command, string, string, string) (PreviewTicket, error) {
	return PreviewTicket{}, GuestIngressDisabled()
}
func (*Service) RedeemPreview(context.Context, string, string) (guestpreview.Page, error) {
	return guestpreview.Page{}, GuestIngressDisabled()
}
