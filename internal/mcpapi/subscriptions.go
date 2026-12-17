package mcpapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/platform"
)

// Only subscriptions receive a sliding write deadline. The SDK writes SSE
// keep-alives every 30 s. A stalled client still has a finite write budget.
type subscriptionWriter struct{ http.ResponseWriter }

func (w subscriptionWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w subscriptionWriter) Write(data []byte) (int, error) {
	err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(40 * time.Second))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return w.ResponseWriter.Write(data)
}

const (
	watchInterval  = time.Second
	watchPerActor  = 16
	watchPerServer = 256
)

type watchKey struct {
	session *mcp.ServerSession
	uri     string
}

type listenKey struct{}
type listenStream struct{ end context.CancelFunc }

type resourceWatch struct {
	key     watchKey
	owner   platform.Actor
	stop    context.CancelFunc
	streams map[*listenStream]bool
}

type resourceWatches struct {
	api         *toolsServer
	lifetime    context.Context
	stdioNotify func(context.Context, *mcp.ResourceUpdatedNotificationParams) error
	mu          sync.Mutex
	active      map[watchKey]*resourceWatch
}

func newResourceWatches(ctx context.Context, api *toolsServer) *resourceWatches {
	return &resourceWatches{api: api, lifetime: ctx, active: make(map[watchKey]*resourceWatch)}
}

func (w *resourceWatches) listen(ctx context.Context, next mcp.MethodHandler, req *mcp.SubscriptionsListenRequest) (mcp.Result, error) {
	if req.Params == nil || req.Params.Meta[mcp.MetaKeyProtocolVersion] != ModernProtocol {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "Use subscriptions/listen with the modern protocol only."}
	}
	if filter := req.Params.Notifications; filter != nil {
		if len(filter.ResourceSubscriptions) > watchPerActor {
			return nil, watchLimit()
		}
		seen := make(map[string]bool)
		for _, uri := range filter.ResourceSubscriptions {
			if seen[uri] {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "A resource URI may occur once per listen."}
			}
			seen[uri] = true
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	return next(context.WithValue(ctx, listenKey{}, &listenStream{end: cancel}), "subscriptions/listen", req)
}

func watchLimit() error {
	return &jsonrpc.Error{Code: -32003, Message: "Too many resource subscriptions."}
}

// Keep the digest of the authorized JSON view only. Individual immutable files
// are read on demand and never fetched repeatedly by a background poller.
func (w *resourceWatches) digest(ctx context.Context, uri string) ([32]byte, error) {
	if len(uri) > 512 {
		return [32]byte{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Invalid resource URI."}
	}
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "microvm" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery ||
		parsed.Fragment != "" || parsed.RawPath != "" || parsed.String() != uri {
		return [32]byte{}, w.api.lookupError(ctx, "resources/subscribe", platform.NotFound())
	}
	parts := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	for _, part := range parts {
		if !platform.ValidID(part) {
			return [32]byte{}, w.api.lookupError(ctx, "resources/subscribe", platform.NotFound())
		}
	}
	if len(parts) == 3 && ((parsed.Host == "test-runs" && parts[1] == "artifacts") || ((parsed.Host == "workspaces" || parsed.Host == "sandbox") && parts[1] == "exports")) {
		return [32]byte{}, &jsonrpc.Error{Code: -32003, Message: "Subscribe to the artifact list or workspace instead of the binary content."}
	}
	resource, err := w.api.readResource(ctx, &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: uri}})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256([]byte(resource.Contents[0].Text)), nil
}

func (w *resourceWatches) subscribe(ctx context.Context, req *mcp.SubscribeRequest) error {
	stream, _ := ctx.Value(listenKey{}).(*listenStream)
	if req.Params == nil || req.Session == nil || (stream == nil && w.stdioNotify == nil) {
		return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "A resource URI and a notification stream are required."}
	}
	key := watchKey{session: req.Session, uri: req.Params.URI}
	call := actorFrom(ctx)
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	initial, err := w.digest(bounded, key.uri)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := bounded.Err(); err != nil {
		return err
	}
	if watch := w.active[key]; watch != nil {
		if watch.owner != call.Actor {
			return &jsonrpc.Error{Code: -32002, Message: "The resource is unavailable"}
		}
		if watch.streams[stream] {
			return nil
		}
	}
	total, count := 0, 0
	for _, watch := range w.active {
		total += len(watch.streams)
		if watch.owner.TenantID == call.TenantID && watch.owner.UserID == call.UserID {
			count += len(watch.streams)
		}
	}
	if count >= watchPerActor || total >= watchPerServer {
		return watchLimit()
	}
	if watch := w.active[key]; watch != nil {
		watch.streams[stream] = true
		return nil
	}
	base, stop := context.WithCancel(w.lifetime)
	watch := &resourceWatch{key: key, owner: call.Actor, stop: stop, streams: map[*listenStream]bool{stream: true}}
	w.active[key] = watch
	go w.observe(base, watch, initial)
	return nil
}

func (w *resourceWatches) unsubscribe(ctx context.Context, req *mcp.UnsubscribeRequest) error {
	if req.Params == nil {
		return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Missing URI."}
	}
	stream, _ := ctx.Value(listenKey{}).(*listenStream)
	key := watchKey{session: req.Session, uri: req.Params.URI}
	w.mu.Lock()
	defer w.mu.Unlock()
	if watch := w.active[key]; watch != nil {
		delete(watch.streams, stream)
		if len(watch.streams) == 0 {
			delete(w.active, key)
			watch.stop()
		}
	}
	return nil
}

func (w *resourceWatches) observe(ctx context.Context, watch *resourceWatch, last [32]byte) {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.active[watch.key] == watch {
			delete(w.active, watch.key)
			watch.stop()
			for stream := range watch.streams {
				if stream != nil {
					stream.end()
				}
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			current, err := w.check(ctx, watch, last)
			if err != nil {
				return
			}
			last = current
		}
	}
}

func (w *resourceWatches) check(ctx context.Context, watch *resourceWatch, last [32]byte) ([32]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	actor, err := w.api.service.RevalidateActor(ctx, watch.owner)
	if err != nil {
		return last, err
	}
	ctx = context.WithValue(ctx, callerKey{}, caller{actor, platform.NewID("req")})
	digest, err := w.digest(ctx, watch.key.uri)
	if err != nil || digest == last {
		return last, err
	}
	if err := ctx.Err(); err != nil {
		return last, err
	}
	// Resource loading may have raced a committed key revocation or role
	// downgrade. Never send a digest change using the previous authority.
	live, err := w.api.service.RevalidateActor(ctx, actor)
	if err != nil || live != actor {
		return last, platform.Unauthorized()
	}
	message := &mcp.ResourceUpdatedNotificationParams{URI: watch.key.uri}
	if w.stdioNotify != nil {
		// A stdio process serves just one session. The SDK uses the negotiated
		// version here, including clients that fell back from an older profile.
		err = w.stdioNotify(ctx, message)
	} else {
		err = watch.key.session.NotifyResourceUpdated(ctx, message)
	}
	return digest, err
}
