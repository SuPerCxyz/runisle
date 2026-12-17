package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

type mcpSubscription struct {
	*mcp.ClientSession
	ack    chan *mcp.SubscriptionsAcknowledgedParams
	update chan *mcp.ResourceUpdatedNotificationParams
	end    chan error
}

func openMCPSubscriber(t *testing.T, ctx context.Context, transport mcp.Transport, version string) *mcpSubscription {
	t.Helper()
	events := &mcpSubscription{
		ack:    make(chan *mcp.SubscriptionsAcknowledgedParams, 32),
		update: make(chan *mcp.ResourceUpdatedNotificationParams, 32),
		end:    make(chan error, 32),
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "runisle-subscriptions", Version: "1"}, &mcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			events.update <- req.Params
		},
	})
	client.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "notifications/subscriptions/acknowledged" {
				events.ack <- req.(*mcp.ClientRequest[*mcp.SubscriptionsAcknowledgedParams]).Params
			}
			return next(ctx, method, req)
		}
	})
	client.AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if method == "subscriptions/listen" {
				events.end <- err
			}
			return res, err
		}
	})
	session, err := client.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	events.ClientSession = session
	_, httpMode := transport.(*mcp.StreamableClientTransport)
	negotiated := session.InitializeResult().ProtocolVersion
	if negotiated != mcpapi.ModernProtocol && negotiated != mcpapi.LegacyProtocol ||
		(negotiated == mcpapi.ModernProtocol) != (version == mcpapi.ModernProtocol) ||
		session.InitializeResult().Capabilities.Resources.Subscribe != (negotiated == mcpapi.ModernProtocol || !httpMode) {
		t.Fatalf("wrong subscription capabilities or version for %s", version)
	}
	return events
}

func (s *mcpSubscription) start(t *testing.T, ctx context.Context, uri string, denial int64) string {
	t.Helper()
	err := s.Subscribe(ctx, &mcp.SubscribeParams{URI: uri})
	if err == nil && s.InitializeResult().ProtocolVersion == mcpapi.ModernProtocol {
		select {
		case ack := <-s.ack:
			if denial != 0 || len(ack.Notifications.ResourceSubscriptions) != 1 || ack.Notifications.ResourceSubscriptions[0] != uri ||
				ack.Meta[mcp.MetaKeySubscriptionID] == nil {
				t.Fatal("unexpected subscription acknowledgment")
			}
			return fmt.Sprint(ack.Meta[mcp.MetaKeySubscriptionID])
		case err = <-s.end:
			if err == nil {
				t.Fatal("subscription ended without acknowledgment")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("subscription not acknowledged")
		}
	}
	var rpc *jsonrpc.Error
	if denial != 0 {
		if !errors.As(err, &rpc) || rpc.Code != denial {
			t.Fatalf("want subscription denial %d, got %v", denial, err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	return ""
}

func (s *mcpSubscription) quiet(t *testing.T) {
	t.Helper()
	select {
	case <-s.update:
		t.Fatal("unexpected resource update")
	case <-time.After(1250 * time.Millisecond):
	}
}

func (s *mcpSubscription) terminated(t *testing.T) {
	t.Helper()
	select {
	case <-s.update:
		t.Fatal("unauthorized notification")
	case <-s.end:
	case <-time.After(4 * time.Second):
		t.Fatal("resource listener did not terminate")
	}
}

func TestPostgresMCPResourceSubscriptions(t *testing.T) {
	dsn, binary := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_TEST_BINARY")
	if dsn == "" || binary == "" {
		t.Skip("use bash scripts/test-control-plane.sh for MCP wire and PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Subscriptions", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	other, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Outsider", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "initial", 0, map[string]any{"name": "Initial"}, 201)
	projectID := project["project_id"].(string)
	uri := "microvm://projects/" + projectID
	rename := func(t *testing.T) string {
		t.Helper()
		name := platform.NewID("confidential")
		project = requestJSON(t, server, "PATCH", "/api/v1/projects/"+projectID, token, platform.NewID("edit"),
			int(project["version"].(float64)), map[string]any{"name": name}, 200)
		return name
	}
	for _, version := range []string{mcpapi.ModernProtocol, mcpapi.LegacyProtocol, "2025-06-18"} {
		for _, mode := range []string{"http", "stdio"} {
			if mode == "http" && version == "2025-06-18" {
				continue
			}
			t.Run(version+"/"+mode, func(t *testing.T) {
				transport := mcpHTTP(server, token)
				if mode == "stdio" {
					transport = mcpStdio(ctx, binary, dsn, token)
				}
				sub := openMCPSubscriber(t, ctx, transport, version)
				if mode == "http" && version == mcpapi.LegacyProtocol {
					sub.start(t, ctx, uri, jsonrpc.CodeMethodNotFound)
					req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/mcp", nil)
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set("Accept", "text/event-stream")
					req.Header.Set("MCP-Protocol-Version", version)
					res, err := (mcpCredentials{token}).RoundTrip(req)
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					if res.StatusCode != 405 {
						t.Fatalf("stateless GET: %d", res.StatusCode)
					}
					return
				}
				id := sub.start(t, ctx, uri, 0)
				name := rename(t)
				select {
				case message := <-sub.update:
					raw, err := json.Marshal(message)
					if err != nil || message.URI != uri || strings.Contains(string(raw), name) || strings.Contains(string(raw), token) ||
						(id != "" && fmt.Sprint(message.Meta[mcp.MetaKeySubscriptionID]) != id) {
						t.Fatal("wrong URI, subscription ID, or exposed protected content")
					}
				case err := <-sub.end:
					t.Fatalf("listener ended before update: %v", err)
				case <-time.After(4 * time.Second):
					t.Fatal("missing resource update")
				}
				view, err := sub.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
				if err != nil || len(view.Contents) != 1 || !strings.Contains(view.Contents[0].Text, name) {
					t.Fatal("authorized resource no longer matches saved project")
				}
				sub.quiet(t)
				if err := sub.Unsubscribe(ctx, &mcp.UnsubscribeParams{URI: uri}); err != nil {
					t.Fatal(err)
				}
				if id != "" {
					sub.terminated(t)
				}
				rename(t)
				sub.quiet(t)
			})
		}
	}
	t.Run("isolation", func(t *testing.T) {
		s := openMCPSubscriber(t, ctx, mcpHTTP(server, outsider), mcpapi.ModernProtocol)
		s.start(t, ctx, uri, -32002)
		s.start(t, ctx, uri+"?token=forbidden", -32002)
		s.start(t, ctx, "microvm://test-runs/run1/artifacts/file", -32003)
		s = openMCPSubscriber(t, ctx, mcpStdio(ctx, binary, dsn, outsider), mcpapi.LegacyProtocol)
		s.start(t, ctx, uri, -32002)
	})
	t.Run("same-uri-in-another-tenant", func(t *testing.T) {
		// The primary key is (tenant_id, id). Create a collision that would
		// otherwise be vanishingly unlikely with generated opaque IDs.
		db, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(ctx)
		_, err = db.Exec(ctx, `INSERT INTO projects (tenant_id,id,owner_id,name,kind)
			VALUES ($1,$2,$3,'Independent project','empty')`, other.TenantID, projectID, other.UserID)
		if err != nil {
			t.Fatal(err)
		}
		a := openMCPSubscriber(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
		b := openMCPSubscriber(t, ctx, mcpHTTP(server, outsider), mcpapi.ModernProtocol)
		a.start(t, ctx, uri, 0)
		b.start(t, ctx, uri, 0)
		rename(t)
		select {
		case <-a.update:
		case <-time.After(4 * time.Second):
			t.Fatal("owner did not receive an update")
		}
		b.quiet(t)
	})
	t.Run("http-disconnect-releases-all-slots", func(t *testing.T) {
		// Each stateless POST has a fresh server session, even for the same URI.
		// Keep the resource unchanged: disconnect must work without a later write.
		for attempt := 0; attempt < 2; attempt++ {
			open := make([]*mcpSubscription, 16)
			for i := range open {
				open[i] = openMCPSubscriber(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
				open[i].start(t, ctx, uri, 0)
			}
			blocked := openMCPSubscriber(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
			blocked.start(t, ctx, uri, -32003)
			for _, s := range open {
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				s.terminated(t)
			}
		}
	})
	command := func() platform.Command {
		return platform.Command{Actor: owner, Key: platform.NewID("key"), RequestID: platform.NewID("req")}
	}
	for _, change := range []string{"downgrade", "revoke", "legacy-revoke"} {
		t.Run(change, func(t *testing.T) {
			user, err := server.CreateUser(ctx, command(), change, "admin")
			if err != nil {
				t.Fatal(err)
			}
			key, credential, err := server.IssueKey(ctx, command(), user.ID, change, time.Now().Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			transport, version := mcpHTTP(server, credential), mcpapi.ModernProtocol
			if change == "legacy-revoke" {
				transport, version = mcpStdio(ctx, binary, dsn, credential), mcpapi.LegacyProtocol
			}
			sub := openMCPSubscriber(t, ctx, transport, version)
			sub.start(t, ctx, uri, 0)
			if change == "downgrade" {
				_, err = server.SetRole(ctx, command(), user.ID, user.Version, "viewer", nil)
			} else {
				_, err = server.RevokeKey(ctx, command(), key.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			rename(t)
			if version == mcpapi.ModernProtocol {
				sub.terminated(t)
			}
			sub.quiet(t)
			if _, err := sub.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri}); err == nil {
				t.Fatal("resource remained readable after access loss")
			}
		})
	}
}
