package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"runisle/internal/runtime"
)

type config struct {
	Host      runtime.NativeConfig
	Socket    string
	ClientUID int
	ClientGID int
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: runisle-native-host CONFIG.json")
	}
	var cfg config
	if err := load(args[0], &cfg); err != nil {
		return err
	}
	limitsPath, err := filepath.Abs(filepath.Join(filepath.Dir(args[0]), "host-limits.json"))
	if err != nil {
		return err
	}
	cfg.Host.LimitsFile = limitsPath
	if path := os.Getenv("RUNISLE_NATIVE_IMAGE_FACTORY"); path != "" {
		policy, err := imageFactoryPolicy(path)
		if err != nil {
			return err
		}
		if policy.UploadUID != cfg.ClientUID || cfg.Host.ImageFactory != nil {
			return errors.New("Native image factory owner does not match the service UID")
		}
		cfg.Host.ImageFactory = &policy
	}

	startup, cancel := context.WithTimeout(ctx, time.Minute)
	h, err := runtime.NewNative(startup, cfg.Host)
	cancel()
	if err != nil {
		return err
	}
	err = h.ServeHost(ctx, cfg.Socket, cfg.ClientUID, cfg.ClientGID)
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer stop()
	return errors.Join(err, h.Close(cleanup))
}

func load(path string, dest any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0022 != 0 ||
		stat.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || stat.Size() > 65536 {
		return errors.New("Native configuration must be a private, Host Agent-owned file")
	}
	decoder := json.NewDecoder(io.LimitReader(f, 65536))
	decoder.DisallowUnknownFields()
	var extra any
	if err := decoder.Decode(dest); err != nil || !errors.Is(decoder.Decode(&extra), io.EOF) {
		return errors.New("invalid Native Host Agent configuration")
	}
	return nil
}

func imageFactoryPolicy(path string) (runtime.NativeImageConfig, error) {
	var policy runtime.NativeImageConfig
	if err := load(path, &policy); err != nil {
		return policy, err
	}
	legacyGuest, err := runtime.ParseLegacyAgentDigests("RUNISLE_NATIVE_LEGACY_AGENT_SHA256", os.Getenv("RUNISLE_NATIVE_LEGACY_AGENT_SHA256"))
	if err != nil {
		return policy, err
	}
	legacyOutput, err := runtime.ParseLegacyAgentDigests("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256", os.Getenv("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256"))
	if err != nil {
		return policy, err
	}
	policy.OutputAgentSHA256 = os.Getenv("RUNISLE_OUTPUT_AGENT_SHA256")
	policy.LegacyGuestAgentSHA256 = legacyGuest
	policy.LegacyOutputAgentSHA256 = legacyOutput
	return policy, nil
}
