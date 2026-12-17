package main

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const sessionName = "__Host-runisle_session"

func owned(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Getuid()) && (fi.IsDir() || st.Nlink == 1)
}

func privateFile(path string, limit int64) ([]byte, error) {
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	fi, e := f.Stat()
	if e != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 || !owned(fi) || fi.Size() > limit {
		return nil, errors.New("private file required")
	}
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(data)) != fi.Size() {
		return nil, errors.New("invalid file")
	}
	return data, nil
}

func directory(path string) bool {
	fi, e := os.Lstat(path)
	return e == nil && fi.IsDir() && fi.Mode().Perm() == 0700 && owned(fi)
}

func parseHosts(raw string) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	for _, origin := range strings.Split(strings.TrimSuffix(raw, "\n"), ",") {
		h, port, e := net.SplitHostPort(strings.TrimPrefix(origin, "https://"))
		ip := net.ParseIP(h)
		if e != nil || origin != "https://"+h+":18899" || port != "18899" || seen[h] || len(names) >= 16 || (h != "localhost" && (ip.To4() == nil || h != ip.String() || (!ip.IsPrivate() && h != "127.0.0.1"))) {
			return nil, errors.New("invalid HTTPS origin")
		}
		seen[h] = true
		names = append(names, h)
	}
	if !seen["127.0.0.1"] || !seen["localhost"] {
		return nil, errors.New("loopback origins required")
	}
	return names, nil
}

func configuration(names []string) (string, error) {
	if !directory("identity") {
		return "", errors.New("invalid private directory")
	}
	for _, name := range names {
		hosts[name+":18899"] = true
	}
	if _, e := privateFile("identity/server-key.pem", 8192); e != nil {
		return "", e
	}
	chain, err := privateFile("identity/runisle-local-ca.crt", 8192)
	if err != nil {
		return "", err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(chain) {
		return "", errors.New("invalid local root")
	}
	server, err := privateFile("identity/server.crt", 8192)
	if err != nil {
		return "", err
	}
	block, tail := pem.Decode(server)
	if block == nil || block.Type != "CERTIFICATE" || len(tail) != 0 {
		return "", errors.New("invalid server certificate")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", err
	}
	for _, name := range names {
		if _, err = leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, CurrentTime: time.Now()}); err != nil {
			return "", err
		}
	}
	data, e := privateFile("proxy.hex", 65)
	if e != nil {
		return "", e
	}
	key := strings.TrimSuffix(string(data), "\n")
	if !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(key) {
		return "", errors.New("invalid relay configuration")
	}
	return key, nil
}
