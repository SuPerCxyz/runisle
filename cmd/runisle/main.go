package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"runisle/contracts"
	"runisle/internal/httpapi"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/repobroker"
)

func main() {
	if os.Getenv("RUNISLE_REPO_PROMPT") != "" {
		if repobroker.Prompt() != nil {
			os.Exit(1)
		}
		return
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, logger, os.Args[1:]); err != nil {
		logger.Error("runisle stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger, args []string) error {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	mode := args[0]
	if mode == "repository-broker" && len(args) == 1 {
		return repobroker.Serve(ctx)
	}
	if mode == "reconcile-internal" {
		return reconcile(ctx, args[1:], os.Stdin, os.Stdout)
	}
	if mode == "repository-fetch-internal" && len(args) == 1 {
		return platform.RunRepositoryFetch(ctx, os.Stdin, os.Stdout)
	}
	if mode == "repository-probe-internal" && len(args) == 1 {
		return platform.RunRepositoryExchange(ctx, os.Stdin, os.Stdout)
	}
	initMode := mode == "init-admin" || mode == "init-web-admin"
	if (mode != "serve" && mode != "migrate" && mode != "worker" && mode != "mcp-stdio" && !initMode && mode != "openapi" && mode != "inventory-internal" && mode != "snapshot-internal") ||
		(initMode && len(args) != 4) || (!initMode && len(args) != 1) {
		return errors.New("usage: runisle [serve|worker|mcp-stdio|migrate|openapi|init-admin TENANT_ID TENANT_NAME ADMIN_NAME|init-web-admin TENANT_ID USER_ID FILE]")
	}
	if mode == "openapi" {
		schemas, err := contracts.Load()
		if err != nil {
			return fmt.Errorf("load wire contracts: %w", err)
		}
		return httpapi.WriteOpenAPI(os.Stdout, schemas, logger)
	}
	if (mode == "serve" || mode == "worker" || mode == "mcp-stdio") && (os.Getenv("RUNISLE_PREVIEW_ORIGIN") != "" || os.Getenv("RUNISLE_PREVIEW_LISTEN") != "") {
		return platform.GuestIngressDisabled()
	}
	startupContext, cancelStartup := context.WithTimeout(ctx, 30*time.Second)
	defer cancelStartup()
	databaseURL, err := secretSetting("RUNISLE_DATABASE_URL")
	if err != nil {
		return err
	}
	service, err := platform.Open(startupContext, databaseURL, logger)
	if err != nil {
		return err
	}
	defer service.Close()
	if err := service.ConfigureCheckpointInterval(os.Getenv("RUNISLE_CHECKPOINT_INTERVAL_SECONDS")); err != nil {
		return err
	}
	if err := service.ConfigureObjects(os.Getenv("RUNISLE_OBJECT_DIR")); err != nil {
		return err
	}
	if mode == "inventory-internal" || mode == "snapshot-internal" {
		auditCtx, done := context.WithTimeout(ctx, 30*time.Minute)
		defer done()
		if err := service.StorageInventory(auditCtx, os.Stdout, mode == "snapshot-internal", os.Stdin); err != nil {
			return errors.New("offline inventory failed: verify source database, workspace data and immutable objects")
		}
		return nil
	}
	if err := service.Migrate(startupContext); err != nil {
		return err
	}
	if mode == "serve" || mode == "worker" || mode == "mcp-stdio" {
		if err := service.ConfigureRepositoryProbe(os.Getenv("RUNISLE_REPOSITORY_PROBE_ORIGINS")); err != nil {
			return err
		}
		if file := os.Getenv("RUNISLE_REPOSITORY_SECRETS_FILE"); file != "" {
			if err := service.ConfigureRepositorySecretsFile(file); err != nil {
				return err
			}
		}
		if file := os.Getenv("RUNISLE_REPOSITORY_FETCH_FILE"); file != "" {
			if err := service.ConfigureRepositoryFetchFile(file); err != nil {
				return err
			}
		}
		if err := configureRuntime(startupContext, service); err != nil {
			return err
		}
		if err := service.ConfigureVMStore(startupContext, os.Getenv("RUNISLE_IMAGE_STORE")); err != nil {
			return err
		}
		go service.WatchVMImages(ctx)
		if err := configureImageBuilders(startupContext, service); err != nil {
			return err
		}
		if err := configureBrowserProviders(service); err != nil {
			return err
		}
	}
	if (mode == "serve" || mode == "mcp-stdio") && os.Getenv("RUNISLE_EXTERNAL_WORKER") == "1" {
		stop := service.WatchImageBuilds(ctx)
		defer stop()
	}
	switch mode {
	case "migrate":
		logger.Info("database migrations applied")
		return nil
	case "init-web-admin":
		return initWebAdmin(startupContext, service, args[1], args[2], args[3])
	case "init-admin":
		actor, token, err := service.Bootstrap(startupContext, args[1], args[2], args[3])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(struct {
			platform.Actor
			Token string `json:"token"`
		}{actor, token})
	case "worker":
		logger.Info("operation worker started")
		service.RunWorker(ctx)
		return nil
	}
	schemas, err := contracts.Load()
	if err != nil {
		return fmt.Errorf("load wire contracts: %w", err)
	}
	cancelStartup()
	if mode == "mcp-stdio" {
		token, err := secretSetting("RUNISLE_MCP_API_KEY")
		if err != nil {
			return err
		}
		stopWorker := startWorker(ctx, logger, service)
		defer stopWorker()
		return mcpapi.Stdio(ctx, service, schemas, logger, token)
	}
	return serve(ctx, logger, service, schemas)
}

func serve(ctx context.Context, logger *slog.Logger, service *platform.Service, schemas *contracts.Registry) error {
	mcpEndpoint, err := mcpapi.HTTP(service, schemas, logger, os.Getenv("RUNISLE_MCP_ALLOWED_ORIGINS"))
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpEndpoint)
	var api http.Handler
	tenant, origins, file := os.Getenv("RUNISLE_WEB_LOGIN_TENANT"), os.Getenv("RUNISLE_WEB_LOGIN_ORIGINS"), os.Getenv("RUNISLE_WEB_PROXY_TOKEN_FILE")
	if tenant == "" && origins == "" && file == "" {
		api = httpapi.New(service, schemas, logger)
	} else {
		token, err := readSecretFile("RUNISLE_WEB_PROXY_TOKEN", file, 66)
		if err != nil {
			return err
		}
		api, err = httpapi.NewWeb(service, schemas, logger, tenant, origins, token)
		if err != nil {
			return err
		}
	}
	if err := registerConsole(mux, api, os.Getenv("RUNISLE_WEB_ROOT")); err != nil {
		return err
	}
	address := os.Getenv("RUNISLE_LISTEN")
	if address == "" {
		address = "127.0.0.1:8080"
	}
	server := &http.Server{Addr: address, Handler: mux,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: time.Minute}
	stopWorker := startWorker(ctx, logger, service)
	defer stopWorker()
	errChannel := make(chan error, 1)
	defer server.Close()
	go func() {
		logger.Info("control plane listening", "address", address)
		errChannel <- server.ListenAndServe()
	}()
	select {
	case err := <-errChannel:
		return err
	case <-ctx.Done():
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownContext); err != nil {
			return errors.Join(err, server.Close())
		}
		return nil
	}
}

func startWorker(ctx context.Context, logger *slog.Logger, service *platform.Service) func() {
	if os.Getenv("RUNISLE_EXTERNAL_WORKER") == "1" {
		return func() {}
	}
	workerContext, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunWorker(workerContext)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			logger.Warn("operation worker shutdown timed out")
		}
	}
}
