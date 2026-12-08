package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/Marcone-Santos1/argus/internal/history"
	"github.com/Marcone-Santos1/argus/internal/i18n"
	"github.com/Marcone-Santos1/argus/internal/status"
	"github.com/Marcone-Santos1/argus/internal/usage"
)

const (
	reset  = "\x1b[0m"
	bold   = "\x1b[1m"
	dim    = "\x1b[2m"
	red    = "\x1b[1;31m"
	yellow = "\x1b[1;33m"
	cyan   = "\x1b[36m"
)

func (p *Panel) resize() {
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w < 1 || h < 4 { // the strip is 6 wide: only a failed read is replaced
		w, h = 40, 20
	}
	p.w, p.h = w, h
}

// fit cuts or pads with spaces to w columns.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	n := utf8.RuneCountInString(s)
	if n <= w {
		return s + strings.Repeat(" ", w-n)
	}
	r := []rune(s)
	return string(r[:w-1]) + "…"
}

func (p *Panel) render() {
	lines := p.frame()
	p.draw(lines)
}

// frame is the screen's lines for the current mode.
func (p *Panel) frame() []string {
	var lines []string
	switch p.mode {
	case modePickDir:
		lines = p.viewPicker()
	case modePickProfile:
		lines = p.viewProfiles()
	case modeHistory:
		lines = p.viewHistory()
	case modeHelp:
		lines = p.viewHelp()
	case modeTemplates:
		lines = p.viewTemplates()
	case modeTheme:
		lines = p.viewThemes()
	case modeOverview:
		lines = p.viewOverview()
	case modeTimeline:
		lines = p.viewTimeline()
	default:
		if p.rail && p.mode == modeList {
			lines = p.viewRail()
		} else if p.appLook() {
			lines = p.viewListApp()
		} else {
			lines = p.viewList()
		}
		if p.mode == modeConfirm && len(lines) >= 2 {
			// The question also goes on top: at the foot of a long list it
			// was easy to miss, and any other key declines it.
			lines[0] = line(p.w, bgWait, sp(" "+p.confirmMsg, "\x1b[1m"+cWaiting))
			lines[1] = line(p.w, bgWait, sp(" "+i18n.T("msg.confirmKeys"), cQuiet))
		}
	}
	return lines
}

func (p *Panel) draw(lines []string) {
	// Redraw only the lines that changed since the last frame.
	if len(p.prevLines) != p.h {
		p.prevLines = make([]string, p.h)
		for i := range p.prevLines {
			p.prevLines[i] = "\x00" // forces the first full draw
		}
	}
	b := p.out
	for i := 0; i < p.h; i++ {
		l := ""
		if i < len(lines) {
			l = lines[i]
		}
		if l == p.prevLines[i] {
			continue
		}
		p.prevLines[i] = l
		// Clear the line before writing: clearing after would erase the last
		// column (without autowrap the cursor stays on it).
		fmt.Fprintf(b, "\x1b[%d;1H\x1b[2K%s%s", i+1, l, reset)
	}
	_ = b.Flush()

	if !p.rendered {
		p.rendered = true
		p.metrics["startup_ms"] = float64(time.Since(p.d.Started).Microseconds()) / 1000
		p.saveMetrics()
	}
	if !p.swapStart.IsZero() {
		p.metrics["switch_ms"] = float64(time.Since(p.swapStart).Microseconds()) / 1000
		p.swapStart = time.Time{}
		p.saveMetrics()
	}
	if p.benchAck != "" {
		_ = os.WriteFile(filepath.Join(p.d.Paths.State, "_bench.ack"), []byte(p.benchAck), 0o644)
		p.benchAck = ""
	}
}

// Width of the CPU sparkline (one block per 2 s reading).
const sparkLen = 8

func (p *Panel) viewList() []string {
	w := p.w
	var body []string
	if p.mode == modeFilter || p.listFilter != "" {
		cursor := ""
		if p.mode == modeFilter {
			cursor = "█"
		}
		body = append(body, line(w, "", sp(" / ", cAccent), sp(p.listFilter+cursor, "")), "")
	}
	focusLine := -1
	now := time.Now()
	num := 0
	if len(p.agents) == 0 && p.listFilter == "" {
		body = append(body, line(w, "", sp(i18n.T("list.empty1"), cQuiet)), line(w, "", sp(i18n.T("list.empty2"), cQuiet)))
	}
	recents := false
	p.folderW = 0
	for _, it := range p.items {
		if it.folder {
			p.folderW = max(p.folderW, width(p.folderName(it.dir)))
		}
	}
	p.folderW = min(p.folderW, max(w/3, 8))
	var targets []int
	mark := func(t int) {
		for len(targets) < len(body) {
			targets = append(targets, t)
		}
	}
	selDir := ""
	if p.sel >= 0 && p.sel < len(p.items) && p.items[p.sel].agent >= 0 && p.mode != modeFilter {
		selDir = p.items[p.sel].dir
	}
	group := ""
	for idx, it := range p.items {
		mark(-1)
		sel := idx == p.sel && p.mode != modeFilter
		if it.agent < 0 && !recents {
			recents = true
			body = append(body, "", line(w, "", sp(" "+i18n.T("sec.recent"), cFaint)))
		}
		if it.agent >= 0 && it.dir != group {
			if group != "" {
				body = append(body, "")
				mark(-1)
			}
			group = it.dir
			body = append(body, p.groupHeader(it.dir, it.dir == selDir, w))
			mark(idx) // a click on the folder selects its first session
		}
		if idx == p.sel {
			focusLine = len(body)
		}
		switch {
		case it.agent >= 0:
			num++
			a := p.agents[it.agent]
			body = append(body, p.agentRows(a, num, sel, now, w)...)
			if pr, ok := p.prompts[a.ID]; ok && a.Status == status.Waiting {
				pl := p.promptLines(pr, w)
				body = append(body, pl[len(pl)-1]) // the options; the question is on the row
			}
		case it.folder:
			body = append(body, p.folderRow(it, sel, now, w))
		default:
			body = append(body, p.entryRow(it.entry, sel, now, w))
		}
		mark(idx)
	}
	if p.hiddenFolders > 0 && p.listFilter == "" {
		body = append(body, line(w, "", sp(i18n.T("list.more", p.hiddenFolders), cFaint)))
	}
	if len(p.items) == 0 && p.listFilter != "" {
		body = append(body, line(w, "", sp(i18n.T("list.nothing"), cQuiet)))
	}
	p.syncPanelTitle()
	return p.layoutClick(body, targets, p.footer(), max(focusLine, 0))
}

// section is a part's heading: a small label and a rule to the edge.
func section(label string, w int) string {
	return line(w, "", sp(" "+label+" ", "\x1b[1m"+cQuiet), sp(strings.Repeat("─", max(w-width(label)-2, 0)), cFaint))
}

// panelTitle is the text tmux draws on the panel's top border: the name and,
// on its right, how many sessions are in each state.
func (p *Panel) panelTitle() string {
	if p.appLook() {
		return p.appPanelTitle()
	}
	counts := map[string]int{}
	for _, a := range p.agents {
		st := a.Status
		if p.shells[a.ID] > 0 {
			st = status.Working // still running in the background
		}
		counts[st]++
	}
	t := " #[fg=#7aa2f7,bold]argus#[nobold] "
	for _, st := range []string{status.Working, status.Waiting, status.Done} {
		if counts[st] == 0 {
			continue
		}
		icon, color, _ := statusStyle(st)
		t += fmt.Sprintf(" #[fg=%s]%s %d", tmuxColor(color), icon, counts[st])
	}
	total := i18n.T("list.sessions", len(p.agents))
	if len(p.agents) == 1 {
		total = i18n.T("list.session")
	}
	return t + " #[fg=#6c717c]· " + total + " #[default]"
}

// syncPanelTitle updates the panel's border title, only when it changes.
func (p *Panel) syncPanelTitle() {
	t := p.panelTitle()
	if p.titles[p.d.Self] == t || p.d.Self == "" {
		return
	}
	if err := p.d.Tmux.SetPaneOptions(p.d.Self, "@argus_title", t); err == nil {
		p.titles[p.d.Self] = t
	}
}

func (p *Panel) footer() []string {
	w := p.w
	var foot []string
	switch {
	case p.mode == modeConfirm:
		foot = append(foot, line(w, "", sp(" "+p.confirmMsg, yellow)))
	case p.mode == modeAnswer:
		foot = append(foot, p.answerLines(w)...)
	case p.mode == modeInput:
		foot = append(foot, line(w, "", sp(" "+p.inputPrompt, yellow)), line(w, "", sp(" > "+p.input+"█", "")))
	case p.msg != "":
		foot = append(foot, line(w, "", sp(" "+p.msg, cyan)))
	}
	if p.reading.Storm {
		foot = append(foot, line(w, "", sp(i18n.T("list.storm", p.reading.PerMinute), red)))
	}
	if h := p.heavyWarning(); h != "" {
		foot = append(foot, line(w, "", sp(h, cWorking)))
	}
	if r := p.reading; r.DiskFree > 0 && r.DiskFree < diskLow {
		foot = append(foot, line(w, "", sp(i18n.T("list.diskLow", size(r.DiskFree)), red)))
	}
	if p.appLook() {
		foot = append(foot, "")
	} else {
		foot = append(foot, line(w, "", sp(strings.Repeat("─", w), cFaint)))
	}
	foot = append(foot, p.statsLines(w)...)
	for _, h := range wrapHints(tr(p.hintKeys()...), w) {
		foot = append(foot, line(w, "", sp(stripANSI(h), cFaint)))
	}
	return foot
}

// hintKeys are the keys that make sense for what is selected.
func (p *Panel) hintKeys() []string {
	if p.sel >= 0 && p.sel < len(p.items) {
		it := p.items[p.sel]
		switch {
		case it.agent >= 0:
			keys := []string{"hint.enter", "hint.overview"}
			if p.agents[it.agent].Status == status.Waiting {
				keys = append(keys, "hint.answer")
			}
			return append(keys, "hint.diff", "hint.close", "hint.help")
		case it.folder:
			return []string{"hint.expand", "hint.new", "hint.history", "hint.help"}
		default:
			return []string{"hint.resume", "hint.new", "hint.help"}
		}
	}
	return []string{"hint.new", "hint.history", "hint.help"}
}

// autoName reports whether a session still has the name Argus gave it: the
// folder name, or "folder 2", "folder 3"... for more sessions in the folder.
func autoName(name, dir string) bool {
	base := filepath.Base(dir)
	if name == "" || name == base {
		return true
	}
	rest, ok := strings.CutPrefix(name, base+" ")
	if !ok || rest == "" {
		return false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// sessionText is what names a session: the name given with r, otherwise the
// conversation's title, otherwise "new conversation".
func (p *Panel) sessionText(a agent) string {
	if !autoName(a.Name, a.Dir) {
		return a.Name
	}
	if t := p.titleOf[a.Session]; t != "" && a.Session != "" {
		return t
	}
	return i18n.T("list.newConv")
}

// tag is a profile's short account label ("emp", "oc").
func (p *Panel) tag(profile string) string {
	if pr, ok := p.profileOf(profile); ok {
		return pr.Tag()
	}
	return "?"
}

// rowBar is the column every row starts with: blue on the selection, amber
// on a session waiting for you.
func rowBar(sel, waiting bool) (bg string, bar span) {
	switch {
	case sel:
		return bgSel, sp("▌", cAccent)
	case waiting:
		return bgWait, sp("▌", cAmber)
	}
	return "", sp(" ", "")
}

// groupHeader is the folder line above its sessions: the name and, on the
// right, its git state. soft: the selected session is in this folder.
func (p *Panel) groupHeader(dir string, soft bool, w int) string {
	bg := ""
	if soft {
		bg = bgSoft
	}
	name := p.folderName(dir)
	right := p.gitText(dir)
	return lineLR(w, bg, []span{sp(" ", ""), sp(name, cFolder)}, []span{sp(right, cQuiet), sp(" ", "")})
}

// spinFrames turn while a session works. The frame comes from the clock, so
// it only moves when the panel redraws for another reason (no extra timer).
var spinFrames = []string{"◜", "◝", "◞", "◟"}

// agentRows is an open session in two lines. First: number, status icon,
// title and, on the right, model and time. Second: what it is asking (when
// waiting), its last reply (when done) or the context in use, and the
// account tag on the right.
func (p *Panel) agentRows(a agent, num int, sel bool, now time.Time, w int) []string {
	icon, color, _ := statusStyle(a.Status)
	shells := p.shells[a.ID]
	if a.Status == status.Working || shells > 0 {
		icon = spinFrames[int(now.UnixMilli()/500)%len(spinFrames)]
		color = cWorking
	}
	waiting := a.Status == status.Waiting
	el := ""
	if !a.Since.IsZero() {
		el = status.Short(now.Sub(a.Since))
	}
	in, hasUsage := p.usage[a.ID]
	timeStyle := cQuiet
	if waiting {
		timeStyle = cWaiting
	}
	right := []span{}
	if hasUsage && in.Model != "" && w >= 40 {
		right = append(right, sp(in.Model+" ", cFaint))
	}
	right = append(right, sp(el, timeStyle), sp(" ", ""))
	n := " "
	if num <= 9 {
		n = fmt.Sprint(num)
	}
	textStyle := ""
	switch {
	case waiting:
		textStyle = cWaiting
	case a.Displayed || sel:
		textStyle = "\x1b[1m"
	}
	bg, bar := rowBar(sel, waiting)
	first := lineLR(w, bg, []span{bar, sp(n, cFaint), sp(" "+icon+" ", color), sp(p.sessionText(a)+"  ", textStyle)}, right)

	bg2 := bg
	bar2 := sp(" ", "")
	switch {
	case waiting:
		bar2 = sp("▌", cAmber)
	case sel:
		bg2 = bgSoft
	}
	var left []span
	ctx := hasUsage && in.Context >= 0
	pr, asking := p.prompts[a.ID]
	reply := p.reply[a.ID]
	switch {
	case !a.Asleep.IsZero():
		left = []span{sp(i18n.T("list.asleep"), cFaint)}
		if reply != "" {
			left = append(left, sp(" · ", cFaint), sp(reply, "\x1b[3m"+cFaint))
		}
		ctx = false
	case waiting && asking && (pr.Context != "" || pr.Question != ""):
		q := pr.Context
		if q == "" {
			q = pr.Question
		}
		left = append(riskSpans(pr, cEnded), sp(q, cWaiting))
	case reply != "" && replyShown(a):
		left = []span{sp("↳ ", cFaint), sp(reply, "\x1b[3m"+cQuiet)}
		if bg := p.backgroundSpans(a); bg != nil {
			left = append(append(bg, sp(" · ", cFaint)), left...)
		}
	case p.backgroundSpans(a) != nil:
		left = p.backgroundSpans(a)
	case ctx:
		left = ctxSpans(in)
		ctx = false
	}
	var r2 []span
	if ctx && ctxColorOf(in) != cQuiet { // the reply took the line; a heavy context still shows
		r2 = append(ctxSpans(in), sp("  ", ""))
	}
	r2 = append(r2, p.cpuSpans(a.ID)...)
	if a.Worktree != "" {
		r2 = append(r2, sp("⑂ ", cQuiet))
	}
	r2 = append(r2, sp(p.tag(a.Profile), p.accountColor(a.Profile)), sp(" ", ""))
	second := lineLR(w, bg2, append([]span{bar2, sp("    ", "")}, append(left, sp("  ", ""))...), r2)
	return []string{first, second}
}

// ctxSpans is "ctx ▰▰▰▱▱ 207k": the bar is the share Claude Code reports,
// the number the tokens every message sends again ("56%" when unknown).
func ctxSpans(in usage.Info) []span {
	color := ctxColorOf(in)
	barColor := cFaint
	if color != cQuiet {
		barColor = color
	}
	on, off := cells(in.Context, 5)
	return []span{sp("ctx ", cFaint), sp(on, barColor), sp(off, cFaint), sp(" "+ctxLabel(in), color)}
}

// Tokens in the context from which a session shows as heavy: every message
// sends the whole conversation again, so its cost grows with them.
const (
	ctxWarnTokens  = 150_000
	ctxAlertTokens = 250_000
)

// ctxColorOf colors a context reading by its tokens (yellow from 150k, red
// from 250k), or by its share when the tokens are unknown.
func ctxColorOf(in usage.Info) string {
	if in.Tokens <= 0 {
		return ctxColor(in.Context)
	}
	switch {
	case in.Tokens >= ctxAlertTokens:
		return cEnded
	case in.Tokens >= ctxWarnTokens:
		return cWorking
	}
	return cQuiet
}

// ctxLabel is "207k" (or "1.2M"), or "56%" when the tokens are unknown.
func ctxLabel(in usage.Info) string {
	switch {
	case in.Tokens >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(in.Tokens)/1e6)
	case in.Tokens > 0:
		return fmt.Sprintf("%dk", (in.Tokens+500)/1000)
	}
	return fmt.Sprintf("%.0f%%", in.Context)
}

// cells is a small bar of n cells for a percentage.
func cells(pct float64, n int) (on, off string) {
	full := min(max(int(pct/100*float64(n)+0.5), 0), n)
	if pct > 0 && full == 0 {
		full = 1
	}
	return strings.Repeat("▰", full), strings.Repeat("▱", n-full)
}

// lineLR is a line with spans on the left and on the right; the left side is
// cut with "…" so the right side always shows.
func lineLR(w int, bg string, left, right []span) string {
	rw := 0
	for _, s := range right {
		rw += width(s.text)
	}
	if rw+1 >= w {
		return line(w, bg, right...)
	}
	// One column always separates the sides, even when the left is cut.
	return line(w-rw-1, bg, left...) + line(rw+1, bg, append([]span{sp(" ", "")}, right...)...)
}

// folderRow is a folder of past conversations: name, how many and the age of
// the newest. ▸ / ▾ tell whether it is open; on a wide list, the newest
// title shows too.
func (p *Panel) folderRow(it item, sel bool, now time.Time, w int) string {
	bg, bar := rowBar(sel, false)
	arrow := "▸"
	if p.expanded[it.dir] || p.listFilter != "" {
		arrow = "▾"
	}
	right := fmt.Sprintf("%2d · %3s", it.count, status.Short(now.Sub(it.entry.Updated)))
	name := fit(p.folderName(it.dir), max(p.folderW, 1))
	nameStyle := cMuted
	if sel {
		nameStyle = cFolder
	}
	titleW := max(w-1-3-width(name)-2-width(right)-3, 0)
	title := strings.Repeat(" ", titleW)
	if titleW >= 24 && arrow == "▸" { // open, its conversations show below
		title = fit(it.entry.Title, titleW)
	}
	return line(w, bg, bar, sp(" "+arrow+" ", cFaint), sp(name, nameStyle), sp("  ", ""),
		sp(title, cFaint), sp("  ", ""), sp(right, cFaint), sp(" ", ""))
}

func (p *Panel) folderName(dir string) string {
	if p.d.Paths.Pretty(dir) == "~" {
		return "~"
	}
	return filepath.Base(dir)
}

// entryRow is a past conversation inside an open folder.
func (p *Panel) entryRow(e history.Entry, sel bool, now time.Time, w int) string {
	bg, bar := rowBar(sel, false)
	tag := p.entryTag(e)
	age := fmt.Sprintf("%3s", status.Short(now.Sub(e.Updated)))
	titleW := max(w-1-5-width(tag)-2-width(age)-3, 1)
	titleStyle := cQuiet
	if sel {
		titleStyle = ""
	}
	return line(w, bg, bar, sp("     ", ""), sp(fit(e.Title, titleW), titleStyle), sp("  ", ""),
		sp(tag, p.accountColor(e.Profile)), sp("  ", ""), sp(age, cFaint), sp(" ", ""))
}

func (p *Panel) entryTag(e history.Entry) string {
	if e.Tool == history.Opencode {
		return "oc"
	}
	if pr, ok := p.profileOf(e.Profile); ok {
		return pr.Tag()
	}
	return "?"
}

func wrapHints(hints []string, w int) []string {
	var lines []string
	cur := ""
	for _, h := range hints {
		cand := cur + "  " + h
		if cur == "" {
			cand = " " + h
		}
		if utf8.RuneCountInString(cand) > w && cur != "" {
			lines = append(lines, dim+fit(cur, w)+reset)
			cand = " " + h
		}
		cur = cand
	}
	if cur != "" {
		lines = append(lines, dim+fit(cur, w)+reset)
	}
	return lines
}

// layout fits body and footer to the screen height, scrolling the body so the
// focus line stays visible.
func layout(body, foot []string, h, focus int) []string {
	out, _ := layoutAt(body, foot, h, focus)
	return out
}

// layoutAt is layout that also tells the first body line shown.
func layoutAt(body, foot []string, h, focus int) ([]string, int) {
	room := max(h-len(foot), 1)
	start := 0
	if len(body) > room {
		start = min(max(focus-room/2, 0), len(body)-room)
		body = body[start : start+room]
	}
	out := append([]string{}, body...)
	for len(out) < room {
		out = append(out, "")
	}
	return append(out, foot...), start
}

// layoutClick is layout that also records, for each screen line, what a
// click there selects: targets[i] for body line i (-1 or missing: nothing).
func (p *Panel) layoutClick(body []string, targets []int, foot []string, focus int) []string {
	out, start := layoutAt(body, foot, p.h, focus)
	p.rowTarget = p.rowTarget[:0]
	room := len(out) - len(foot)
	for r := range out {
		t := -1
		if i := start + r; r < room && i < len(targets) {
			t = targets[i]
		}
		p.rowTarget = append(p.rowTarget, t)
	}
	return out
}

// listTargets: body line first+i selects choice i, for n choices.
func listTargets(first, n int) []int {
	t := make([]int, first+n)
	for i := range t {
		t[i] = i - first
	}
	return t
}

func (p *Panel) viewPicker() []string {
	w := p.w
	body := []string{
		bold + fit(" "+i18n.T("pick.project"), w) + reset, "",
		fit(" > "+p.filter+"█", w), "",
	}
	if len(p.filtered) == 0 {
		body = append(body, dim+fit(i18n.T("list.nothing"), w)+reset)
	}
	for i, pr := range p.filtered {
		mark := "  "
		if pr.Last > 0 {
			mark = "· "
		}
		text := " " + mark + pr.Rel
		if pr.Create {
			text = " ＋ " + i18n.T("pick.create", pr.Rel)
		}
		line := fit(text, w)
		if i == p.pickSel {
			line = bgSel + line + reset
		}
		body = append(body, line)
	}
	foot := []string{dim + strings.Repeat("─", w) + reset}
	hints := []string{"hint.type", "hint.path", "hint.pick", "hint.ok", "hint.cancel", "hint.used"}
	if isPathQuery(p.filter) {
		hints = []string{"hint.tabInto", "hint.pick", "hint.ok", "hint.cancel"}
	}
	foot = append(foot, wrapHints(tr(hints...), w)...)
	return p.layoutClick(body, listTargets(4, len(p.filtered)), foot, p.pickSel+4)
}

func (p *Panel) viewProfiles() []string {
	w := p.w
	title := i18n.T("pick.profile")
	switch {
	case p.resume != nil:
		title = i18n.T("pick.resumeAccount")
	case p.worktreeOf != "":
		title = i18n.T("pick.worktreeProfile")
	case p.switching != "":
		title = i18n.T("pick.switchAccount")
	}
	body := []string{bold + fit(" "+title, w) + reset, dim + fit(" "+p.d.Paths.Pretty(p.chosenDir), w) + reset, ""}
	for i, pr := range p.profChoices {
		text := fmt.Sprintf(" %d  %-16s %s", i+1, pr.Name, pr.Group)
		if i == p.profSel {
			body = append(body, bgSel+fit(text, w)+reset)
		} else {
			body = append(body, fit(text, w))
		}
	}
	n := len(p.profChoices)
	if p.codeOnlyChoice() {
		text := fmt.Sprintf(" %d  %s", n+1, i18n.T("pick.codeOnly"))
		if p.profSel == n {
			body = append(body, bgSel+fit(text, w)+reset)
		} else {
			body = append(body, cQuiet+fit(text, w)+reset)
		}
		n++
	}
	foot := []string{dim + strings.Repeat("─", w) + reset}
	foot = append(foot, wrapHints(tr("hint.pick", "hint.open", "hint.back"), w)...)
	return p.layoutClick(body, listTargets(3, n), foot, p.profSel+3)
}

func (p *Panel) viewHistory() []string {
	w := p.w
	status2 := ""
	if p.searching {
		status2 = "  " + i18n.T("history.searching")
	} else if n := len(p.contentHits); n > 0 {
		inText := 0
		for _, e := range p.histShown {
			if p.isContentHit(e) {
				inText++
			}
		}
		if inText > 0 {
			status2 = "  " + i18n.T("history.inText", inText)
		}
	}
	body := []string{
		bold + fit(" "+i18n.T("history.title", len(p.histAll)), w) + reset, "",
		line(w, "", sp(" > "+p.filter+"█", ""), sp(status2, cQuiet)), "",
	}
	if len(p.histShown) == 0 {
		body = append(body, dim+fit(i18n.T("list.nothing"), w)+reset)
	}
	now := time.Now()
	projW := min(22, max(10, w/5))
	const ageW = 4
	tagW := 4
	titleW := w - 1 - projW - 2 - tagW - 1 - ageW - 1
	for i, e := range p.histShown {
		title := e.Title
		if p.isContentHit(e) {
			title = "≈ " + title
		}
		line := " " + fit(filepath.Base(e.Dir), projW) + "  " + fit(title, titleW) + " " +
			fit(p.entryTag(e), tagW) + fmt.Sprintf("%*s ", ageW, status.Short(now.Sub(e.Updated)))
		switch {
		case i == p.histSel:
			line = bgSel + fit(line, w) + reset
		case e.Profile == "":
			line = dim + fit(line, w) + reset
		}
		body = append(body, line)
	}
	foot := []string{dim + strings.Repeat("─", w) + reset}
	if p.histSel < len(p.histShown) {
		if snip, ok := p.contentHits[p.histShown[p.histSel].Key()]; ok && p.isContentHit(p.histShown[p.histSel]) {
			foot = append(foot, line(w, "", sp(" ❝ ", cAccent), sp(snip, cQuiet)))
		}
	}
	foot = append(foot, wrapHints(tr("hint.typeHistory", "hint.pick", "hint.resume", "hint.back"), w)...)
	return p.layoutClick(body, listTargets(4, len(p.histShown)), foot, p.histSel+4)
}

// tr translates a list of message keys.
func tr(keys ...string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = i18n.T(k)
	}
	return out
}

// helpKeys lists every key with its description, in screen order.
var helpKeys = []struct{ key, msg string }{
	{"↑ ↓  j k", "help.move"},
	{"[ ]  ⇧↑↓", "help.reorder"},
	{"Enter", "help.enter"},
	{"Ctrl+\\", "help.toggle"},
	{"Tab", "help.tab"},
	{"1-9", "help.number"},
	{"n", "help.new"},
	{"w", "help.worktree"},
	{"h", "help.history"},
	{"/", "help.filter"},
	{"r", "help.rename"},
	{"R", "help.restart"},
	{"c", "help.compact"},
	{"C", "help.handoff"},
	{"e", "help.code"},
	{"b", "help.rail"},
	{"L", "help.look"},
	{"T", "help.theme"},
	{"a", "help.account"},
	{"y", "help.answer"},
	{"t", "help.templates"},
	{"d", "help.diff"},
	{"v", "help.overview"},
	{"g", "help.timeline"},
	{"< >", "help.width"},
	{"click", "help.click"},
	{"Esc", "help.hide"},
	{"x", "help.close"},
	{"z", "help.zoom"},
	{"q", "help.quit"},
}

func (p *Panel) viewHelp() []string {
	w := p.w
	body := []string{bold + fit(" "+i18n.T("help.title"), w) + reset, ""}
	for _, h := range helpKeys {
		body = append(body, " "+bold+fit(h.key, 10)+reset+" "+fit(i18n.T(h.msg), w-12))
	}
	body = append(body, "", dim+fit(" "+i18n.T("help.status"), w)+reset, dim+fit(" "+i18n.T("help.limits"), w)+reset)
	foot := []string{dim + strings.Repeat("─", w) + reset, dim + fit(" "+i18n.T("help.close.any"), w) + reset}
	return layout(body, foot, p.h, 0)
}

// statsLines is the footer's machine part: CPU, memory and processes created
// per minute, on one line when they fit and wrapped (never cut) when the list
// is narrow. Colors only show up when something is high; the CPU sparkline
// only when there was load in the last 16 s.
func (p *Panel) statsLines(w int) []string {
	var out []string
	for _, acc := range p.usageGroups(time.Now()) {
		lines := wrapGroups(acc, w)
		if len(lines) > 1 && len(acc) > 1 && len(acc[0]) > 0 {
			// One window per line, 7d under 5h: the account's tag only on
			// the first, its width as indent on the others.
			indent := sp(strings.Repeat(" ", width(acc[0][0].text)), "")
			lines = nil
			for i, g := range acc {
				if i > 0 {
					g = append([]span{indent}, g...)
				}
				lines = append(lines, wrapGroups([][]span{g}, w)...)
			}
		}
		out = append(out, lines...)
	}
	return append(out, wrapGroups(p.machineGroups(), w)...)
}

// machineGroups is the machine's CPU, memory, free disk and processes per
// minute.
func (p *Panel) machineGroups() [][]span {
	r := p.reading
	calm := func(color string) string {
		if color == cDone {
			return ""
		}
		return color
	}
	var groups [][]span
	if r.CPU >= 0 {
		g := []span{sp("cpu ", cFaint)}
		if peak(p.cpuHist) >= 25 {
			g = append(g, sp(spark(p.cpuHist)+" ", loadColor(r.CPU)))
		}
		groups = append(groups, append(g, sp(fmt.Sprintf("%.0f%%", r.CPU), calm(loadColor(r.CPU)))))
	}
	if m := r.MemPercent(); m >= 0 {
		groups = append(groups, []span{sp("mem ", cFaint), sp(gb(r.MemUsed)+"/"+gb(r.MemTotal)+"G", calm(memColor(m)))})
	}
	if r.DiskFree > 0 {
		color := ""
		switch {
		case r.DiskFree < diskLow:
			color = cEnded
		case r.DiskFree < diskWarn:
			color = cWorking
		}
		groups = append(groups, []span{sp(i18n.T("list.disk")+" ", cFaint), sp(size(r.DiskFree), color)})
	}
	if r.PerMinute >= 0 {
		groups = append(groups, []span{sp(i18n.T("list.procs")+" ", cFaint), sp(fmt.Sprintf("%.0f", r.PerMinute), ""), sp("/min", cFaint)})
	}
	return groups
}

// wrapGroups lays groups of spans on lines of w columns, three spaces apart,
// starting a new line (never cutting) when the next group does not fit.
func wrapGroups(groups [][]span, w int) []string {
	var out []string
	var cur []span
	curW := 0
	for _, g := range groups {
		gw := 0
		for _, s := range g {
			gw += width(s.text)
		}
		sep := sp("   ", "")
		if cur == nil {
			sep = sp(" ", "")
		}
		if cur != nil && curW+3+gw > w {
			out = append(out, line(w, "", cur...))
			cur, curW, sep = nil, 0, sp(" ", "")
		}
		cur = append(append(cur, sep), g...)
		curW += width(sep.text) + gw
	}
	if cur != nil {
		out = append(out, line(w, "", cur...))
	}
	return out
}

// Free disk space: yellow below diskWarn, red and a warning below diskLow
// (Claude Code cannot even run a command on a full disk).
const (
	diskWarn = 10 << 30
	diskLow  = 3 << 30
)

// size formats bytes compactly: "27G", "4.6G", "820M".
func size(b uint64) string {
	g := float64(b) / (1 << 30)
	switch {
	case g >= 10:
		return fmt.Sprintf("%.0fG", g)
	case g >= 1:
		return fmt.Sprintf("%.1fG", g)
	}
	return fmt.Sprintf("%.0fM", float64(b)/(1<<20))
}

func peak(vals []float64) float64 {
	m := 0.0
	for _, v := range vals {
		m = max(m, v)
	}
	return m
}

// gb formats bytes as gigabytes with one decimal ("11.2"), or none from 100 up.
func gb(b uint64) string {
	v := float64(b) / (1 << 30)
	if v >= 100 {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.1f", v)
}

// promptLines shows, under a session waiting for you, what it asks: the
// context (the command) and the options, with "y" to answer from here.
func (p *Panel) promptLines(pr prompt, w int) []string {
	lead := []span{sp("▌", cAmber), sp("      ", "")}
	var out []string
	if text := pr.Context; text != "" || pr.Question != "" {
		if text == "" {
			text = pr.Question
		}
		row := append(lead, riskSpans(pr, cEnded)...)
		out = append(out, line(w, bgWait, append(row, sp(text, cQuiet))...))
	}
	var opts []string
	for i, o := range pr.Options {
		opts = append(opts, fmt.Sprintf("%d %s", i+1, short(o, 16)))
	}
	hint := i18n.T("prompt.hint")
	optW := max(w-7-1-width(hint)-2, 8)
	out = append(out, line(w, bgWait, append(lead,
		sp(fit(strings.Join(opts, " · "), optW), cWaiting), sp("  ", ""), sp(hint, cAccent))...))
	return out
}

// riskSpans is the "⚠ deletes files · " lead of a risky prompt's line.
func riskSpans(pr prompt, color string) []span {
	if len(pr.Risks) == 0 {
		return nil
	}
	return []span{sp("⚠ "+pr.Risks[0]+" · ", "\x1b[1m"+color)}
}

// answerLines is the footer while answering a session (key y).
func (p *Panel) answerLines(w int) []string {
	pr := p.prompts[p.answering]
	name := ""
	for _, a := range p.agents {
		if a.ID == p.answering {
			name = p.sessionText(a)
		}
	}
	out := []string{line(w, "", sp(" "+i18n.T("prompt.title", name), yellow))}
	if len(pr.Risks) > 0 {
		out = append(out, line(w, "", sp("   ⚠ "+strings.Join(pr.Risks, " · "), "\x1b[1m"+cEnded)))
	}
	if pr.Context != "" {
		out = append(out, line(w, "", sp("   "+pr.Context, cQuiet)))
	}
	if pr.Question != "" {
		out = append(out, line(w, "", sp("   "+pr.Question, "")))
	}
	for i, o := range pr.Options {
		style := ""
		mark := "  "
		if i == pr.Selected {
			style, mark = cAccent, "❯ "
		}
		out = append(out, line(w, "", sp("   "+mark, cAccent), sp(fmt.Sprintf("%d  %s", i+1, o), style)))
	}
	keys := "prompt.keys"
	if len(pr.Risks) > 0 {
		keys = "prompt.keysRisky"
	}
	return append(out, line(w, "", sp(" "+i18n.T(keys), cFaint)))
}

// ctxColor: the context gets yellow from 70% and red from 90% (Claude
// compacts it near the end).
func ctxColor(pct float64) string {
	switch {
	case pct >= 90:
		return cEnded
	case pct >= 70:
		return cWorking
	}
	return cQuiet
}
