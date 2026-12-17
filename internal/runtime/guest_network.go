package runtime

import (
	"context"
	"encoding/json"

	"time"
)

type GuestNetwork interface {
	VerifyIsolation(context.Context, Ref) error
}

func networkUnverified() *Error {
	return &Error{Code: "NETWORK_UNVERIFIED", Status: 409, Message: "The runtime did not confirm isolated egress and private ingress."}
}

type e2bNetwork struct {
	Public   *bool                      `json:"allowPublicTraffic"`
	AllowOut []string                   `json:"allowOut"`
	Rules    map[string]json.RawMessage `json:"rules"`
	DNS      []string                   `json:"dnsServers"`
	Proxy    map[string]json.RawMessage `json:"egressProxy"`
	HTTPS    []int                      `json:"httpsPorts"`
}

func (e *E2B) isolated(ctx context.Context, ref Ref) (e2bInstance, error) {
	data, err := e.owned(ctx, ref)
	if err != nil {
		return e2bInstance{}, err
	}
	cfg := data.Network
	if data.State != "running" || !time.Now().Before(data.EndAt) || data.AllowInternet == nil || *data.AllowInternet ||
		cfg == nil || cfg.Public == nil || *cfg.Public || len(cfg.AllowOut)+len(cfg.Rules)+len(cfg.DNS)+len(cfg.Proxy)+len(cfg.HTTPS) != 0 {
		return e2bInstance{}, networkUnverified()
	}
	return data, nil
}

func (e *E2B) VerifyIsolation(ctx context.Context, ref Ref) error {
	_, err := e.isolated(ctx, ref)
	return err
}
