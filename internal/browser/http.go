package browser

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"syscall"
)

// A small HTTP/1.1 client, one connection per request: the server is local
// and plain HTTP, and net/http would add 5 MB to the binary and to the
// panel's memory for three requests.

type response struct {
	status int
	header map[string]string // lower-case names
	body   io.Reader
	conn   net.Conn
	stop   func() bool
}

func (r *response) close() {
	r.stop()
	r.conn.Close()
}

// send makes one request (a JSON body when body is not nil) and reads the
// answer's status and headers; the body is left to read.
func (c *Client) send(ctx context.Context, method, sid string, body []byte) (*response, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" || u.Host == "" {
		return nil, fmt.Errorf("%s: only http:// addresses are supported", c.URL)
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "80")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", host)
	if errors.Is(err, syscall.ECONNREFUSED) {
		return nil, ErrNoServer
	}
	if err != nil {
		return nil, err
	}
	resp := &response{conn: conn, stop: context.AfterFunc(ctx, func() { conn.Close() })}

	var req bytes.Buffer
	fmt.Fprintf(&req, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", method, u.RequestURI(), u.Host)
	if body != nil {
		fmt.Fprintf(&req, "Content-Type: application/json\r\nAccept: application/json, text/event-stream\r\nContent-Length: %d\r\n", len(body))
	}
	if sid != "" {
		fmt.Fprintf(&req, "Mcp-Session-Id: %s\r\nMcp-Protocol-Version: %s\r\n", sid, protocol)
	}
	req.WriteString("\r\n")
	req.Write(body)
	if _, err := conn.Write(req.Bytes()); err != nil {
		resp.close()
		return nil, err
	}

	br := bufio.NewReader(conn)
	if err := resp.readHead(br); err != nil {
		resp.close()
		return nil, err
	}
	switch n, err := strconv.ParseInt(resp.header["content-length"], 10, 64); {
	case strings.EqualFold(resp.header["transfer-encoding"], "chunked"):
		resp.body = &chunked{r: br}
	case err == nil:
		resp.body = io.LimitReader(br, n)
	default:
		resp.body = br // until the server closes the connection
	}
	return resp, nil
}

// readHead reads the status line and the headers.
func (r *response) readHead(br *bufio.Reader) error {
	l, err := br.ReadString('\n')
	if err != nil {
		return err
	}
	f := strings.Fields(l)
	if len(f) < 2 || !strings.HasPrefix(f[0], "HTTP/") {
		return fmt.Errorf("not an HTTP answer: %q", strings.TrimSpace(l))
	}
	if r.status, err = strconv.Atoi(f[1]); err != nil {
		return fmt.Errorf("not an HTTP answer: %q", strings.TrimSpace(l))
	}
	r.header = map[string]string{}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return err
		}
		l = strings.TrimRight(l, "\r\n")
		if l == "" {
			return nil
		}
		if k, v, ok := strings.Cut(l, ":"); ok {
			r.header[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
}

// chunked reads a body sent with Transfer-Encoding: chunked.
type chunked struct {
	r    *bufio.Reader
	left int64 // bytes left in the current chunk
	done bool
}

func (c *chunked) Read(p []byte) (int, error) {
	for c.left == 0 {
		if c.done {
			return 0, io.EOF
		}
		l, err := c.r.ReadString('\n')
		if err != nil {
			return 0, err
		}
		l, _, _ = strings.Cut(strings.TrimSpace(l), ";")
		n, err := strconv.ParseInt(l, 16, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("bad chunk size %q", l)
		}
		if n == 0 {
			c.done = true
			return 0, io.EOF
		}
		c.left = n
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left == 0 && err == nil {
		_, err = c.r.Discard(2) // the CRLF after the chunk
	}
	return n, err
}

// orCtx reports the context's error when it is what cut the connection.
func orCtx(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
