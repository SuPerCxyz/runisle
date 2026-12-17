package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"runisle/internal/platform"
)

// A recovery request stays on the API container's own loopback interface. No
// arbitrary URL, method, request body, redirect or proxy is accepted here.
func reconcile(ctx context.Context, args []string, auth io.Reader, out io.Writer) error {
	if os.Getenv("RUNISLE_RECOVERY") != "isolated" || os.Getenv("RUNISLE_LISTEN") != "127.0.0.1:8080" ||
		os.Getenv("RUNISLE_EXTERNAL_WORKER") != "1" || len(args) < 1 {
		return errors.New("an isolated recovery context is required")
	}
	var input struct {
		Token string `json:"token"`
	}
	raw, err := io.ReadAll(io.LimitReader(auth, 8193))
	if err != nil || len(raw) > 8192 || json.Unmarshal(raw, &input) != nil || !strings.HasPrefix(input.Token, "runisle_") || len(input.Token) > 128 || strings.ContainsAny(input.Token, " \r\n\t") {
		return errors.New("provide a valid credential JSON on standard input")
	}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(method, route, body string, version int, result any) error {
		req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:8080/api/v1/"+route, strings.NewReader(body))
		if err != nil {
			return errors.New("invalid recovery path")
		}
		req.Header.Set("Authorization", "Bearer "+input.Token)
		if method != "GET" {
			req.Header.Set("Idempotency-Key", platform.NewID("reconcile"))
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if version > 0 {
			req.Header.Set("If-Match", fmt.Sprintf("\"%d\"", version))
		}
		res, err := client.Do(req)
		if err != nil {
			return errors.New("local API unavailable; keep recovery isolated")
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("recovery request denied (HTTP %d)", res.StatusCode)
		}
		if result != nil {
			return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(result)
		}
		return nil
	}
	var actor platform.Actor
	if err := send("GET", "me", "", 0, &actor); err != nil {
		return err
	}
	if len(args) == 1 && args[0] == "whoami" {
		return json.NewEncoder(out).Encode(actor)
	}
	if actor.Role != "admin" {
		return errors.New("a tenant administrator is required")
	}
	invalid := errors.New("invalid recovery operation, identifier or expected version")
	for _, id := range args[1:] {
		if !platform.ValidID(id) || id == "." || id == ".." {
			return invalid
		}
	}
	method, route, body, version := "DELETE", "", "", 0
	switch {
	case len(args) == 2 && args[0] == "revoke-key":
		route = "api-keys/" + args[1]
	case len(args) == 2 && args[0] == "operation":
		var op struct {
			ID      string `json:"operation_id"`
			State   string `json:"state"`
			Version int    `json:"version"`
		}
		if err := send("GET", "operations/"+args[1], "", 0, &op); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(op)
	case len(args) >= 3:
		version, err = strconv.Atoi(args[len(args)-1])
		if err != nil || version <= 0 {
			return invalid
		}
		switch {
		case args[0] == "cancel" && len(args) == 3:
			method, route = "POST", "operations/"+args[1]+"/cancel"
		case args[0] == "revoke-member" && len(args) == 3:
			method, route, body = "PATCH", "users/"+args[1]+"/membership", `{"role":"viewer","revoked":true}`
		case args[0] == "revoke-secret" && len(args) == 3:
			route = "secret-refs/" + args[1]
		case args[0] == "revoke-application" && len(args) == 3:
			route = "application-issuers/" + args[1]
		case args[0] == "revoke-suite" && len(args) == 3:
			route = "suite-issuers/" + args[1]
		case args[0] == "revoke-project-member" && len(args) == 4:
			route = "projects/" + args[1] + "/members/" + args[2]
		case args[0] == "revoke-identity" && len(args) == 4:
			route = "projects/" + args[1] + "/identities/" + args[2]
		case args[0] == "revoke-delete" && len(args) == 4:
			route = "projects/" + args[1] + "/deletion-grants/" + args[2]
		case args[0] == "revoke-push" && len(args) == 5:
			route = "projects/" + args[1] + "/repositories/" + args[2] + "/push-grants/" + args[3]
		default:
			return invalid
		}
	default:
		return invalid
	}
	if err := send(method, route, body, version, nil); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{"tenant_id": actor.TenantID, "user_id": actor.UserID, "action": args[0], "target": args[1]})
}
