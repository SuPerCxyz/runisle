package webdriver

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
)

type ConsoleEntry struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

// /se/log is an optional Selenium extension. Never probe unrelated log types,
// follow a driver-supplied URL or expose the driver's raw error messages.
func (s *Session) console(ctx context.Context) ([]ConsoleEntry, string) {
	const unavailable = "WEBDRIVER_LOGS_UNAVAILABLE"
	collect, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	var kinds []string
	if s.command(collect, http.MethodGet, "/se/log/types", nil, &kinds) != nil || len(kinds) > 64 || !slices.Contains(kinds, "browser") {
		return nil, unavailable
	}
	var entries []ConsoleEntry
	if s.command(collect, http.MethodPost, "/se/log", map[string]string{"type": "browser"}, &entries) != nil || entries == nil {
		return nil, unavailable
	}
	if len(entries) > 512 {
		return nil, "ARTIFACT_SIZE_LIMIT"
	}
	bytes := 0
	for i := range entries {
		entry := &entries[i]
		entry.Level = strings.ToUpper(entry.Level)
		switch entry.Level {
		case "ALL", "DEBUG", "FINE", "INFO", "LOG", "WARNING", "WARN", "SEVERE", "ERROR":
		default:
			return nil, unavailable
		}
		if entry.Message == "" {
			return nil, unavailable
		}
		bytes += len(entry.Message)
		if len(entry.Message) > 8192 || bytes > 128<<10 {
			return nil, "ARTIFACT_SIZE_LIMIT"
		}
		if strings.Contains(entry.Message, s.id) {
			entry.Message = "[REDACTED]"
		}
	}
	return entries, ""
}
