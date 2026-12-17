package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"runisle/internal/platform"
)

func initWebAdmin(ctx context.Context, service *platform.Service, tenant, user, path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("use an absolute private bootstrap file path")
	}
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("use a private bootstrap directory owned by the service account")
	}
	return service.InitializeWebAdmin(ctx, tenant, user, func(password string) error {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return errors.New("cannot create the private bootstrap file")
		}
		err = json.NewEncoder(f).Encode(map[string]string{"tenant_id": tenant, "user_id": user, "username": "admin", "temporary_password": password})
		if err == nil {
			err = f.Sync()
		}
		if errors.Join(err, f.Close()) != nil {
			return errors.New("cannot persist the private bootstrap file")
		}
		return nil
	})
}
