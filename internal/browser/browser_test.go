package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMCP answers like @playwright/mcp over streamable HTTP: replies come as
// an event stream, unknown sessions get 404, and browser_tabs keeps a list
// of tabs.
type fakeMCP struct {
	mu       sync.Mutex
	sessions map[string]bool
	next     int
	calls    []string // tool calls, as "action index"
	deleted  []string
	tabs     int // open tabs; 0 means the browser has none
	fail     string
}

func newFake() (*fakeMCP, *httptest.Server) {
	f := &fakeMCP{sessions: map[string]bool{}, tabs: 1}
	return f, httptest.NewServer(http.HandlerFunc(f.serve))
}

func (f *fakeMCP) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sid := r.Header.Get("Mcp-Session-Id")
	if sid != "" && !f.sessions[sid] {
		http.Error(w, "Session not found", http.StatusNotFound)
		return
	}
	if r.Method == http.MethodDelete {
		delete(f.sessions, sid)
		f.deleted = append(f.deleted, sid)
		return
	}
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &m)
	if m.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	switch m.Method {
	case "initialize":
		f.next++
		sid = fmt.Sprintf("s%d", f.next)
		f.sessions[sid] = true
		w.Header().Set("Mcp-Session-Id", sid)
		result = map[string]any{"protocolVersion": protocol}
	case "tools/call":
		a := m.Params.Arguments
		f.calls = append(f.calls, strings.TrimSpace(fmt.Sprint(a["action"], " ", fmtIndex(a["index"]))))
		text := "### Result\n"
		if f.fail != "" {
			result = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "### Error\n" + f.fail + "\nmore"}}}
			break
		}
		if a["action"] == "list" {
			for i := 0; i < f.tabs; i++ {
				cur := ""
				if i == f.tabs-1 {
					cur = "(current) "
				}
				text += fmt.Sprintf("- %d: %s[t](https://x/%d)\n", i, cur, i)
			}
		}
		result = map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	// A notice first: the client must skip it.
	fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\n")
	reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	if m.Method == "initialize" { // one piece, with a Content-Length
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", reply)
		return
	}
	// Tool answers go chunked, cut in the middle of the JSON.
	msg := fmt.Sprintf("event: message\ndata: %s\n\n", reply)
	half := len(msg) / 2
	fl := w.(http.Flusher)
	fl.Flush()
	fmt.Fprint(w, msg[:half])
	fl.Flush()
	fmt.Fprint(w, msg[half:])
}

func fmtIndex(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func TestShowSelectsTheCurrentTab(t *testing.T) {
	f, srv := newFake()
	defer srv.Close()
	f.tabs = 3
	file := filepath.Join(t.TempDir(), "_browser")
	c := &Client{URL: srv.URL, File: file}
	if err := c.Show(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "list,select 2" {
		t.Fatalf("calls = %q", got)
	}
	if b, _ := os.ReadFile(file); strings.TrimSpace(string(b)) != "s1" {
		t.Fatalf("session file = %q", b)
	}
}

func TestShowOpensATabWhenNoneIsOpen(t *testing.T) {
	f, srv := newFake()
	defer srv.Close()
	f.tabs = 0
	c := &Client{URL: srv.URL}
	if err := c.Show(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "list,new" {
		t.Fatalf("calls = %q", got)
	}
}

// A restarted panel goes on with the session the last one saved, and starts
// a new one when the server forgot it.
func TestShowReusesOrRenewsTheSavedSession(t *testing.T) {
	f, srv := newFake()
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "_browser")
	if err := (&Client{URL: srv.URL, File: file}).Show(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := (&Client{URL: srv.URL, File: file}).Show(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.next != 1 {
		t.Fatalf("sessions started = %d, want 1", f.next)
	}
	delete(f.sessions, "s1") // the server restarted
	if err := (&Client{URL: srv.URL, File: file}).Show(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); strings.TrimSpace(string(b)) != "s2" {
		t.Fatalf("session file = %q, want s2", b)
	}
}

func TestShowReportsTheToolError(t *testing.T) {
	f, srv := newFake()
	defer srv.Close()
	f.fail = "Browser is already in use"
	err := (&Client{URL: srv.URL}).Show(context.Background())
	if err == nil || err.Error() != "browser_tabs: Browser is already in use" {
		t.Fatalf("err = %v", err)
	}
}

func TestReleaseEndsTheSession(t *testing.T) {
	f, srv := newFake()
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "_browser")
	c := &Client{URL: srv.URL, File: file}
	if err := c.Show(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Release(context.Background())
	if len(f.deleted) != 1 || f.deleted[0] != "s1" {
		t.Fatalf("deleted = %v", f.deleted)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("session file still there: %v", err)
	}
	c.Release(context.Background()) // nothing left to end
	if len(f.deleted) != 1 {
		t.Fatalf("deleted again: %v", f.deleted)
	}
}

func TestShowWithoutServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if err := (&Client{URL: url}).Show(context.Background()); !errors.Is(err, ErrNoServer) {
		t.Fatalf("err = %v, want ErrNoServer", err)
	}
}

func TestShowGivesUpAtTheDeadline(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // accepts and never answers
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err = (&Client{URL: "http://" + ln.Addr().String() + "/mcp"}).Show(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}

func TestChunked(t *testing.T) {
	in := "4\r\nWiki\r\n6;ext=1\r\npedia \r\nE\r\nin \r\n\r\nchunks.\r\n0\r\n\r\n"
	b, err := io.ReadAll(&chunked{r: bufio.NewReader(strings.NewReader(in))})
	if err != nil || string(b) != "Wikipedia in \r\n\r\nchunks." {
		t.Fatalf("%q, %v", b, err)
	}
	if _, err := io.ReadAll(&chunked{r: bufio.NewReader(strings.NewReader("zz\r\n"))}); err == nil {
		t.Fatal("a bad size passed")
	}
}

func TestOnlyPlainHTTP(t *testing.T) {
	if err := (&Client{URL: "https://127.0.0.1:1/mcp"}).Show(context.Background()); err == nil || !strings.Contains(err.Error(), "only http://") {
		t.Fatalf("err = %v", err)
	}
}

func TestCurrentTab(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
		ok   bool
	}{
		{"### Result\n- 0: (current) [a](u)", 0, true},
		{"### Result\n- 0: [a](u)\n- 12: (current) [b](u)", 12, true},
		{"### Result\nNo open tabs.", 0, false},
	} {
		if i, ok := currentTab(c.in); i != c.want || ok != c.ok {
			t.Errorf("currentTab(%q) = %d, %v", c.in, i, ok)
		}
	}
}
