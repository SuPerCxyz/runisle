package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func secretSetting(name string) (string, error) {
	value, filename := os.Getenv(name), os.Getenv(name+"_FILE")
	if filename == "" {
		return value, nil
	}
	if value != "" {
		return "", fmt.Errorf("configure only one of %s and %s_FILE", name, name)
	}
	return readSecretFile(name, filename, 8192)
}

func readSecretFile(name, filename string, maxBytes int64) (string, error) {
	file, err := os.OpenFile(filename, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", fmt.Errorf("cannot open %s_FILE", name)
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0077 != 0 || name == "RUNISLE_WEB_PROXY_TOKEN" && stat.Mode().Perm() != 0600 ||
		stat.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", fmt.Errorf("%s_FILE must be a private regular file", name)
	}
	content, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	value := strings.TrimSpace(string(content))
	if err != nil || value == "" || int64(len(content)) > maxBytes {
		return "", fmt.Errorf("invalid content in %s_FILE", name)
	}
	return value, nil
}

func registerConsole(mux *http.ServeMux, api http.Handler, root string) error {
	if root == "" {
		mux.Handle("/", api)
		return nil
	}
	index, err := os.ReadFile(filepath.Join(root, "index.html"))
	if err != nil || len(index) == 0 {
		return fmt.Errorf("cannot read the configured console index")
	}
	assets := http.FileServer(http.Dir(root))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ports" || r.URL.Path == "/preview" || strings.HasPrefix(r.URL.Path, "/preview/") {
			api.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/api", "/healthz", "/readyz", "/metrics":
			api.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/mcp/") ||
			(r.Method != http.MethodGet && r.Method != http.MethodHead) {
			api.ServeHTTP(w, r)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			if strings.HasSuffix(r.URL.Path, "/") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			assets.ServeHTTP(w, r)
			return
		}
		if path.Ext(r.URL.Path) != "" && r.URL.Path != "/index.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
	}))
	return nil
}
