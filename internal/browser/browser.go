// Package browser brings up the browser of a Playwright MCP server running
// over HTTP (@playwright/mcp --port N): the one the agents drive, with their
// tabs and logins. Argus is one more MCP client of that server, so the
// window it shows is the server's own; opening the same profile by hand
// would lock it and break the agents' tools while it stays open.
package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

// protocol is the MCP revision Argus speaks.
const protocol = "2025-06-18"

// Client is Argus's MCP session with the server. The server opens its
// browser on the first tool call and keeps it while a session that used it
// lives; Argus never opens the event stream, so the server does not ping it
// and the session stays without traffic. Its id is kept in File, so a
// restarted panel goes on with the same session instead of leaving one
// behind.
type Client struct {
	URL  string
	File string

	mu  sync.Mutex
	sid string
	ids atomic.Int64
}

// ErrNoServer: nothing answers at the address.
var ErrNoServer = errors.New("no server")

// errNoSession: the server does not know the session (it restarted, or the
// session was ended); a new one is needed.
var errNoSession = errors.New("session not found")

// Show opens the browser when it is closed and brings its window to the
// front, on its current tab.
func (c *Client) Show(ctx context.Context) error {
	list, err := c.tool(ctx, "browser_tabs", map[string]any{"action": "list"})
	if err != nil {
		return err
	}
	args := map[string]any{"action": "new"} // every tab was closed
	if i, ok := currentTab(list); ok {
		args = map[string]any{"action": "select", "index": i} // brings it to the front
	}
	_, err = c.tool(ctx, "browser_tabs", args)
	return err
}

// Release ends Argus's session: the server closes the browser when no other
// client is using it. Errors are ignored; the panel is going away.
func (c *Client) Release(ctx context.Context) {
	sid := c.session()
	if sid == "" {
		return
	}
	if resp, err := c.send(ctx, "DELETE", sid, nil); err == nil {
		resp.close() // send read the status: the server has ended the session
	}
	c.setSession("")
}

var currentRe = regexp.MustCompile(`(?m)^- (\d+): \(current\)`)

// currentTab finds the current tab in browser_tabs' list ("- 0: (current) [title](url)").
func currentTab(list string) (int, bool) {
	m := currentRe.FindStringSubmatch(list)
	if m == nil {
		return 0, false
	}
	var i int
	_, err := fmt.Sscan(m[1], &i)
	return i, err == nil
}

// tool calls a tool, starting a session when there is none or the server
// forgot it, and returns its text.
func (c *Client) tool(ctx context.Context, name string, args map[string]any) (string, error) {
	params := map[string]any{"name": name, "arguments": args}
	sid := c.session()
	if sid == "" {
		var err error
		if sid, err = c.start(ctx); err != nil {
			return "", err
		}
	}
	res, err := c.rpc(ctx, sid, "tools/call", params)
	if errors.Is(err, errNoSession) {
		if sid, err = c.start(ctx); err != nil {
			return "", err
		}
		res, err = c.rpc(ctx, sid, "tools/call", params)
	}
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	var text []string
	for _, c := range out.Content {
		if c.Type == "text" {
			text = append(text, c.Text)
		}
	}
	all := strings.Join(text, "\n")
	if out.IsError {
		msg := strings.TrimSpace(strings.TrimPrefix(all, "### Error"))
		msg, _, _ = strings.Cut(msg, "\n")
		return "", fmt.Errorf("%s: %s", name, msg)
	}
	return all, nil
}

// start opens a session (initialize, then the initialized notice) and keeps
// its id.
func (c *Client) start(ctx context.Context) (string, error) {
	res, sid, err := c.post(ctx, "", c.message("initialize", map[string]any{
		"protocolVersion": protocol,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "argus", "version": "1"},
	}))
	if err != nil {
		return "", err
	}
	if _, err := decodeReply(res); err != nil {
		return "", err
	}
	if sid == "" {
		return "", errors.New("the server gave no session id")
	}
	note, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if _, _, err := c.post(ctx, sid, note); err != nil {
		return "", err
	}
	c.setSession(sid)
	return sid, nil
}

// rpc sends one request in the session and returns its result.
func (c *Client) rpc(ctx context.Context, sid, method string, params any) (json.RawMessage, error) {
	res, _, err := c.post(ctx, sid, c.message(method, params))
	if err != nil {
		return nil, err
	}
	return decodeReply(res)
}

func (c *Client) message(method string, params any) []byte {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.ids.Add(1), "method": method, "params": params})
	return b
}

// post sends a JSON-RPC message and returns the answer's JSON (read from an
// event stream when the server answers with one) and the session id header.
func (c *Client) post(ctx context.Context, sid string, body []byte) ([]byte, string, error) {
	resp, err := c.send(ctx, "POST", sid, body)
	if err != nil {
		return nil, "", orCtx(ctx, err)
	}
	defer resp.close()
	newSid := resp.header["mcp-session-id"]
	switch {
	case resp.status == 404 && sid != "":
		return nil, "", errNoSession
	case resp.status == 202:
		return nil, newSid, nil
	case resp.status != 200:
		msg, _ := io.ReadAll(io.LimitReader(resp.body, 200))
		return nil, "", fmt.Errorf("HTTP %d: %s", resp.status, strings.TrimSpace(string(msg)))
	}
	if !strings.HasPrefix(resp.header["content-type"], "text/event-stream") {
		b, err := io.ReadAll(io.LimitReader(resp.body, 1<<20))
		return b, newSid, orCtx(ctx, err)
	}
	b, err := firstReply(resp.body)
	return b, newSid, orCtx(ctx, err)
}

// firstReply reads an event stream up to the first message that answers a
// request (has an id and a result or an error); notices before it are
// skipped.
func firstReply(r io.Reader) ([]byte, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var data []byte
	for sc.Scan() {
		l := sc.Text()
		if v, ok := strings.CutPrefix(l, "data:"); ok {
			data = append(data, strings.TrimPrefix(v, " ")...)
			continue
		}
		if l != "" || len(data) == 0 {
			continue
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &m) == nil && len(m.ID) > 0 && (m.Result != nil || m.Error != nil) {
			return data, nil
		}
		data = nil
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("the server closed the stream without an answer")
}

// decodeReply returns a JSON-RPC answer's result, or its error.
func decodeReply(b []byte) (json.RawMessage, error) {
	var m struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m.Error != nil {
		return nil, errors.New(m.Error.Message)
	}
	return m.Result, nil
}

// session is the current session id: the one in memory, or the one a
// previous panel left in File.
func (c *Client) session() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sid == "" && c.File != "" {
		if b, err := os.ReadFile(c.File); err == nil && !strings.ContainsAny(strings.TrimSpace(string(b)), "\r\n") {
			c.sid = strings.TrimSpace(string(b))
		}
	}
	return c.sid
}

func (c *Client) setSession(sid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sid = sid
	if c.File == "" {
		return
	}
	if sid == "" {
		_ = os.Remove(c.File)
		return
	}
	_ = os.WriteFile(c.File, []byte(sid+"\n"), 0o600)
}
