package ui

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Marcone-Santos1/argus/internal/history"
	"github.com/Marcone-Santos1/argus/internal/i18n"
)

func TestParseMouse(t *testing.T) {
	got := parseKeys([]byte("\x1b[<0;12;5M\x1b[<0;12;5m\x1b[<64;3;1M\x1b[<65;3;1M\x1b[<2;3;1Mj"))
	want := []string{"mouse:click:4:11", "mouse:wheelup", "mouse:wheeldown", "j"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseKeys: %q, want %q", got, want)
	}
	if got := parseKeys([]byte("\x1b[C\x1b[D")); !reflect.DeepEqual(got, []string{"right", "left"}) {
		t.Fatalf("arrows: %q", got)
	}
}

func TestClickTheList(t *testing.T) {
	p := testPanel(t)
	p.w, p.h = 60, 30
	now := time.Now()
	p.histAll = []history.Entry{
		{Tool: "claude", ID: "c1", Dir: "/p/api", Title: "One", Updated: now},
		{Tool: "claude", ID: "c2", Dir: "/p/api", Title: "Two", Updated: now},
		{Tool: "claude", ID: "c3", Dir: "/p/docs", Title: "Docs", Updated: now},
	}
	p.rebuildItems("")
	p.viewListApp()
	row := func(key string) int {
		for r, t := range p.rowTarget {
			if t >= 0 && p.itemKey(t) == key {
				return r
			}
		}
		t.Fatalf("no line for %s: %v", key, p.rowTarget)
		return -1
	}
	click := func(r int) {
		p.handleKey("mouse:click:" + itoa(r))
		p.viewListApp()
	}
	// A click on the past conversations' row opens it, and one on a folder
	// opens the folder; its conversations get lines too.
	click(row("f:" + recentKey))
	p.lastClick = time.Time{}
	click(row("f:/p/api"))
	if !p.expanded["/p/api"] || p.selKey() != "f:/p/api" {
		t.Fatalf("click opens the folder: %v %s", p.expanded, p.selKey())
	}
	// One click on a conversation only selects it.
	p.lastClick = time.Time{}
	click(row("r:claude:c2"))
	if p.selKey() != "r:claude:c2" || p.mode != modeList {
		t.Fatalf("click selects: %s", p.selKey())
	}
	// A click on an empty line or the footer does nothing.
	p.lastClick = time.Time{}
	click(p.h - 1)
	if p.selKey() != "r:claude:c2" {
		t.Fatal("a click on the footer changed the selection")
	}
	// The wheel moves the selection.
	p.handleKey("mouse:wheelup")
	if p.selKey() != "r:claude:c1" {
		t.Fatalf("wheel: %s", p.selKey())
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

// The ◎ at the right of the search field brings up the agents' browser; a
// click on the field itself does not, and without browser_mcp there is no
// button.
func TestBrowserButton(t *testing.T) {
	p := testPanel(t)
	p.w, p.h = 40, 30
	p.viewListApp()
	for _, tg := range p.rowTarget {
		if tg == clickBrowser {
			t.Fatal("a button without browser_mcp")
		}
	}
	p.handleKey("o")
	if p.msg != i18n.T("msg.browserOff") {
		t.Fatalf("o without browser_mcp: %q", p.msg)
	}

	p.d.Config.BrowserMCP = "http://127.0.0.1:1/mcp" // nothing listens there
	p.browser = newBrowser(p.d)
	lines := p.viewListApp()
	row := -1
	for r, tg := range p.rowTarget {
		if tg == clickBrowser {
			row = r
		}
	}
	if row < 0 {
		t.Fatal("no button line")
	}
	if s := stripANSI(lines[row]); !strings.HasSuffix(s, " ◎ o  ") || width(s) != p.w {
		t.Fatalf("button line %q (%d columns)", s, width(s))
	}
	p.handleKey("mouse:click:" + itoa(row) + ":5")
	if p.browserBusy {
		t.Fatal("a click on the search field opened the browser")
	}
	p.handleKey("mouse:click:" + itoa(row) + ":" + itoa(p.w-4))
	if !p.browserBusy {
		t.Fatal("a click on ◎ did not open the browser")
	}
	select {
	case f := <-p.asyncC:
		f()
	case <-time.After(5 * time.Second):
		t.Fatal("no answer")
	}
	if p.browserBusy || p.msg != i18n.T("msg.browserNoServer", "http://127.0.0.1:1/mcp") {
		t.Fatalf("busy %v, msg %q", p.browserBusy, p.msg)
	}
}
