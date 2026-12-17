package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"runisle/internal/platform"
)

func (s *Server) events(w http.ResponseWriter, r request) (response, error) {
	value := r.URL.Query().Get("after")
	if r.Header.Get("Last-Event-ID") != "" {
		value = r.Header.Get("Last-Event-ID")
	}
	var cursor int64
	if value != "" {
		var err error
		cursor, err = strconv.ParseInt(value, 10, 64)
		if err != nil || cursor < 0 {
			return response{}, platform.Invalid("Invalid event cursor.")
		}
	}
	events, err := s.service.Events(r.Context(), r.Actor, cursor)
	if err != nil {
		return response{}, err
	}
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		if len(events) > 0 {
			cursor = events[len(events)-1].Sequence
		}
		return response{status: 200, data: map[string]any{"items": events, "next_cursor": cursor}}, nil
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return response{}, platform.Unsupported("Event streaming is unavailable.")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return response{}, nil
	}
	flusher.Flush()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	window := time.NewTimer(25 * time.Second)
	defer window.Stop()
	for {
		for _, event := range events {
			data, err := json.Marshal(event)
			if err != nil {
				return response{}, nil
			}
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.Sequence, data); err != nil {
				return response{}, nil
			}
			cursor = event.Sequence
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return response{}, nil
		case <-window.C:
			return response{}, nil
		case <-tick.C:
		}
		actor, err := s.service.RevalidateActor(r.Context(), r.Actor)
		if err != nil {
			return response{}, nil
		}
		events, err = s.service.Events(r.Context(), actor, cursor)
		if err != nil {
			return response{}, nil
		}
	}
}

func (s *Server) audit(_ http.ResponseWriter, r request) (response, error) {
	limit := 50
	if value := r.URL.Query().Get("limit"); value != "" {
		var err error
		limit, err = strconv.Atoi(value)
		if err != nil {
			return response{}, platform.Invalid("Invalid audit page size.")
		}
	}
	page, err := s.service.Audit(r.Context(), r.Actor, r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: page}, err
}

func (s *Server) metrics(w http.ResponseWriter, r request) (response, error) {
	if r.Actor.Role != "admin" {
		return response{}, platform.Forbidden()
	}
	counts, err := s.service.OperationCounts(r.Context(), r.Actor)
	if err != nil {
		return response{}, err
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	if _, err := fmt.Fprint(w, "# TYPE runisle_operations gauge\n"); err != nil {
		return response{}, nil
	}
	for _, item := range counts {
		if _, err := fmt.Fprintf(w, "runisle_operations{state=%q} %d\n", item.State, item.Count); err != nil {
			return response{}, nil
		}
	}
	return response{}, nil
}
