package runtime

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Process a single explicit proxy request per connection. Never consult the
// service's environment proxy or follow a redirect on the client's behalf.
func (a *outboundAccess) web(c net.Conn) {
	deny := func() {
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	input := &io.LimitedReader{R: c, N: 32768}
	buf := bufio.NewReader(input)
	req, err := http.ReadRequest(buf)
	if err != nil || req.URL.User != nil || req.Host != req.URL.Host || req.ProtoMajor != 1 || req.Header.Get("Upgrade") != "" || req.Header.Get("Expect") != "" {
		deny()
		return
	}
	connect := req.Method == http.MethodConnect
	if !connect && req.URL.Scheme != "http" || connect && (req.URL.Path != "" || req.ContentLength != 0 || len(req.TransferEncoding) != 0) {
		deny()
		return
	}
	name := strings.ToLower(req.URL.Hostname())
	port := 80
	if raw := req.URL.Port(); raw != "" {
		port, err = strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			deny()
			return
		}
	} else if connect {
		deny()
		return
	}
	upstream, err := a.dialTCP(a.ctx, name, port)
	if err != nil {
		deny()
		return
	}
	defer upstream.Close()
	input.N = 1 << 62
	c.SetDeadline(time.Now().Add(2 * time.Minute))
	if connect {
		if _, err = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err == nil {
			pipe(a.ctx, c, buf, upstream)
		}
		return
	}
	req.RequestURI = ""
	req.Header.Del("Proxy-Authorization")
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Connection")
	req.Close = true
	upstream.SetDeadline(time.Now().Add(2 * time.Minute))
	done := context.AfterFunc(a.ctx, func() { upstream.Close() })
	defer done()
	if req.Write(upstream) != nil {
		return
	}
	_, _ = io.Copy(c, upstream)
}
