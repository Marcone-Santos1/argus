package ui

import (
	"context"
	"errors"
	"time"

	"github.com/Marcone-Santos1/argus/internal/browser"
	"github.com/Marcone-Santos1/argus/internal/i18n"
)

// ---------- the agents' browser (key o) ----------
//
// o, or a click on the ◎ at the right of the search field, brings up the
// browser of the Playwright MCP server set in browser_mcp: the one the
// agents drive. When it is closed, the server opens it for Argus's session,
// which lives until the panel quits. The calls run off the main loop; the
// panel only shows how they went.

const (
	clickBrowser = -2 // rowTarget of the search line: its right end is the ◎ button
	browserBtnW  = 6  // the button (" ◎ o ") and the margin after it
	browserWait  = 30 * time.Second
)

func newBrowser(d Deps) *browser.Client {
	if d.Config == nil || d.Config.BrowserMCP == "" {
		return nil
	}
	return &browser.Client{URL: d.Config.BrowserMCP, File: d.Paths.Browser()}
}

func (p *Panel) showBrowser() {
	if p.browser == nil {
		p.flash(i18n.T("msg.browserOff"))
		return
	}
	if p.browserBusy {
		return
	}
	p.browserBusy = true
	p.flash(i18n.T("msg.browserOpening"))
	b := p.browser
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), browserWait)
		defer cancel()
		err := b.Show(ctx)
		p.asyncC <- func() {
			p.browserBusy = false
			switch {
			case errors.Is(err, browser.ErrNoServer):
				p.flash(i18n.T("msg.browserNoServer", b.URL))
			case err != nil:
				p.flash(i18n.T("msg.browserErr", err))
			default:
				p.msg = ""
			}
		}
	}()
}

// releaseBrowser ends Argus's session when the panel quits: the server
// closes the browser if no agent is using it.
func (p *Panel) releaseBrowser() {
	if p.browser == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p.browser.Release(ctx)
}

// browserButton is the ◎ button at the right of the search field.
func browserButton() string {
	return line(browserBtnW-1, aCard, sp(" ◎ ", aSoft), sp("o ", aFaint)) + " "
}

// clickBrowserRow handles a click on the search line: only its button acts.
func (p *Panel) clickBrowserRow(col int) {
	if col >= p.w-browserBtnW && col < p.w-1 {
		p.showBrowser()
	}
}
