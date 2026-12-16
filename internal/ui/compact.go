package ui

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Marcone-Santos1/argus/internal/config"
	"github.com/Marcone-Santos1/argus/internal/history"
	"github.com/Marcone-Santos1/argus/internal/i18n"
	"github.com/Marcone-Santos1/argus/internal/status"
)

// ---------- keeping a long conversation small ----------
//
// Every turn sends the whole conversation again, so a session near its
// context limit costs far more per message than a fresh one, and Claude
// Code's own compact fires when the window is full: usually mid-task. Argus
// compacts between turns instead (compact_at), and C hands the work over to
// a new conversation in the same place.

// settle is how long after a turn ends Argus waits before typing into the
// session: the status line reports the context a moment after the Stop
// hook, and the prompt box needs to be back.
var settle = 1500 * time.Millisecond

// turnEnded runs when a session goes from working to done.
func (p *Panel) turnEnded(id string) {
	ch := p.asyncC
	go func() {
		time.Sleep(settle)
		ch <- func() {
			if _, ok := p.handoffs[id]; ok {
				p.finishHandoff(id)
				return
			}
			if p.d.Config.HandoffAt > 0 {
				p.autoHandoff(id)
				return
			}
			p.autoCompact(id)
		}
	}()
}

// agentByID is the session with this id (nil when it is gone).
func (p *Panel) agentByID(id string) *agent {
	for i := range p.agents {
		if p.agents[i].ID == id {
			return &p.agents[i]
		}
	}
	return nil
}

// isClaude: compact and handoff are Claude Code commands.
func (p *Panel) isClaude(a agent) (config.Profile, bool) {
	prof, ok := p.profileOf(a.Profile)
	return prof, ok && prof.Label() == history.Claude
}

// typeInto types a line into a session's prompt and submits it. Enter goes
// a moment later: sent with the text, the TUI takes it as part of a paste.
func (p *Panel) typeInto(pane, text string) error {
	if _, err := p.d.Tmux.Run("send-keys", "-t", pane, "-l", text); err != nil {
		return err
	}
	tc := p.d.Tmux
	go func() {
		time.Sleep(400 * time.Millisecond)
		_, _ = tc.Run("send-keys", "-t", pane, "Enter")
	}()
	return nil
}

// shouldCompact: a Claude session that finished a turn above the threshold,
// out of sight, with a context reading taken after the last compact.
func (p *Panel) shouldCompact(a agent) bool {
	at := p.d.Config.CompactAt
	if at <= 0 || a.Status != status.Done || !a.Asleep.IsZero() || p.bgAgents[a.ID] > 0 {
		return false
	}
	if _, ok := p.isClaude(a); !ok {
		return false
	}
	in, ok := p.usage[a.ID]
	if !ok || in.Context < float64(at) || !in.At.After(p.compacted[a.ID]) {
		return false
	}
	return !p.focusedOn(a)
}

func (p *Panel) autoCompact(id string) {
	a := p.agentByID(id)
	if a == nil || !p.shouldCompact(*a) {
		return
	}
	pct := p.usage[id].Context
	if p.compact(a) {
		p.flash(i18n.T("msg.compacting", a.Name, int(pct)))
	}
}

// compact sends /compact with the configured focus.
func (p *Panel) compact(a *agent) bool {
	if err := p.typeInto(a.Pane, "/compact "+p.d.Config.CompactFocus); err != nil {
		p.flash(err.Error())
		return false
	}
	p.compacted[a.ID] = time.Now()
	return true
}

// compactSelected is c: compact the selected session now.
func (p *Panel) compactSelected() {
	a := p.current()
	if a == nil {
		return
	}
	if _, ok := p.isClaude(*a); !ok {
		p.flash(i18n.T("msg.onlyClaude"))
		return
	}
	if !a.Asleep.IsZero() || a.Status == status.Working || a.Status == status.Waiting {
		p.flash(i18n.T("msg.notIdle", a.Name))
		return
	}
	if p.compact(a) {
		p.flash(i18n.T("msg.compacting", a.Name, int(p.usage[a.ID].Context)))
	}
}

// ---------- C: continue in a new conversation ----------

// handoffFile is where a session's handoff goes by default.
func (p *Panel) handoffFile(id string) string {
	return filepath.Join(p.d.Paths.State, "_handoff", id+".md")
}

// fillHandoff fills a handoff template: {file} is the session's handoff
// file, {name} its name and {handoff} what the session wrote in that file.
// With a memory tool that is the handoff's id and scope, so the new
// conversation claims that exact handoff: the tool's own session-end hook
// leaves a thinner one behind it, and the old session may have saved it
// under another project than the folder's.
func fillHandoff(tmpl, file, name, handoff string) string {
	return strings.NewReplacer("{file}", file, "{name}", name, "{handoff}", handoff).Replace(tmpl)
}

// keepScreen is what goes before the new conversation's command line so the
// old one's last screen survives. respawn-pane drops the visible screen
// instead of scrolling it into the pane's history, so the history ended in
// the middle of the old conversation's last answer: often one you had not
// read yet, when Argus did the handoff by itself. The screen is saved now
// and printed back by the new command, then a full clear scrolls it into
// the history (tmux's scroll-on-clear, on by default) and the new
// conversation starts on a clean screen.
func (p *Panel) keepScreen(pane, id string) string {
	const clear = `printf '\033[H\033[2J'; `
	out, err := p.d.Tmux.Run("capture-pane", "-p", "-e", "-t", pane)
	if err != nil || strings.TrimSpace(out) == "" {
		return clear
	}
	f := filepath.Join(p.d.Paths.State, "_handoff", id+".screen")
	if os.WriteFile(f, []byte(out+"\n"), 0o600) != nil {
		return clear
	}
	q := shellQuote(f)
	return "cat " + q + "; rm -f " + q + "; " + clear
}

// maxInlineHandoff caps what {handoff} puts into the new conversation's
// first message: it is meant for an id, not for a whole handoff.
const maxInlineHandoff = 1000

// inlineHandoff is the handoff file's text on one line, capped.
func inlineHandoff(file string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > maxInlineHandoff {
		s = strings.ToValidUTF8(s[:maxInlineHandoff], "")
	}
	return s
}

// autoResumeNote goes after handoff_resume when Argus started the handoff by
// itself: the session was waiting for you, so the new one must wait too.
const autoResumeNote = "Argus started this conversation by itself because the previous one grew too long. After loading the handoff, reply only with a short summary that starts with the user's situation now and the rules in force, then where the work stopped, and wait for my next message: do not start or continue any task."

// shouldHandoff: a Claude session that finished a turn with more than
// handoff_at tokens in its context, with a reading taken after its last
// compact, and no handoff under way.
func (p *Panel) shouldHandoff(a agent) bool {
	at := p.d.Config.HandoffAt
	if at <= 0 || a.Status != status.Done || !a.Asleep.IsZero() || p.bgAgents[a.ID] > 0 {
		return false
	}
	if _, ok := p.handoffs[a.ID]; ok {
		return false
	}
	if _, ok := p.isClaude(a); !ok {
		return false
	}
	in, ok := p.usage[a.ID]
	return ok && in.Tokens >= at && in.At.After(p.compacted[a.ID])
}

// autoHandoff continues a session that grew past handoff_at in a new
// conversation. The one on screen only gets a notice, once, since you may be
// reading or typing in it: C does it there.
func (p *Panel) autoHandoff(id string) {
	a := p.agentByID(id)
	if a == nil {
		return
	}
	if !p.shouldHandoff(*a) {
		if in, ok := p.usage[id]; !ok || in.Tokens < p.d.Config.HandoffAt {
			delete(p.handoffWarn, id)
		}
		return
	}
	p.handOver(*a, p.focusedOn(*a))
}

// handOver starts the handoff of a session past handoff_at, or only tells
// you about it (once) when it is on screen.
func (p *Panel) handOver(a agent, onScreen bool) {
	k := p.usage[a.ID].Tokens / 1000
	if onScreen {
		if !p.handoffWarn[a.ID] {
			p.handoffWarn[a.ID] = true
			p.flash(i18n.T("msg.handoffSuggest", a.Name, k))
		}
		return
	}
	if p.startHandoff(a.ID, true) {
		p.flash(i18n.T("msg.handoffAuto", a.Name, k))
	}
}

// startHandoff types the handoff prompt into the session; finishHandoff
// starts the new conversation when that turn ends.
func (p *Panel) startHandoff(id string, auto bool) bool {
	a := p.agentByID(id)
	if a == nil {
		return false
	}
	file := p.handoffFile(id)
	_ = os.MkdirAll(filepath.Dir(file), 0o755)
	_ = os.Remove(file) // an old one must not pass for this one
	if err := p.typeInto(a.Pane, fillHandoff(p.d.Config.HandoffPrompt, file, a.Name, "")); err != nil {
		p.flash(err.Error())
		return false
	}
	p.handoffs[id] = file
	if auto {
		p.handoffAuto[id] = true
	}
	return true
}

// handoffSelected is C: the session writes its handoff; when that turn ends
// a new conversation starts in its pane (finishHandoff). C again cancels,
// also one Argus started by itself.
func (p *Panel) handoffSelected() {
	a := p.current()
	if a == nil {
		return
	}
	if _, ok := p.handoffs[a.ID]; ok {
		delete(p.handoffs, a.ID)
		delete(p.handoffAuto, a.ID)
		p.flash(i18n.T("msg.handoffCancel", a.Name))
		return
	}
	if _, ok := p.isClaude(*a); !ok {
		p.flash(i18n.T("msg.onlyClaude"))
		return
	}
	if !a.Asleep.IsZero() || a.Status == status.Working || a.Status == status.Waiting {
		p.flash(i18n.T("msg.notIdle", a.Name))
		return
	}
	id, name := a.ID, a.Name
	p.confirm(i18n.T("msg.handoffAsk", name), func() {
		if p.startHandoff(id, false) {
			p.flash(i18n.T("msg.handoffWriting", name))
		}
	})
}

// finishHandoff starts the new conversation in the session's own pane: same
// place in the list, name, folder and code column.
func (p *Panel) finishHandoff(id string) {
	file, auto := p.handoffs[id], p.handoffAuto[id]
	delete(p.handoffs, id)
	delete(p.handoffAuto, id)
	a := p.agentByID(id)
	if a == nil {
		return
	}
	prof, ok := p.isClaude(*a)
	if !ok {
		return
	}
	if strings.Contains(p.d.Config.HandoffPrompt, "{file}") {
		if fi, err := os.Stat(file); err != nil || fi.Size() == 0 {
			p.flash(i18n.T("msg.handoffMissing", a.Name))
			return
		}
	}
	p.firstPrompt = fillHandoff(p.d.Config.HandoffResume, file, a.Name, inlineHandoff(file))
	if page := p.carryMessages(*a, prof, time.Now()); page != "" {
		p.firstPrompt += " " + strings.ReplaceAll(messagesNote, "{file}", page)
	}
	if note := p.carryTasks(*a, time.Now(), tasksNote); note != "" {
		p.firstPrompt += " " + note
	}
	if auto {
		p.firstPrompt += " " + autoResumeNote
	}
	delete(p.handoffWarn, id)
	env, cmd := p.launch(id, prof, nil)
	p.firstPrompt = ""
	cmd[len(cmd)-1] = p.keepScreen(a.Pane, id) + cmd[len(cmd)-1]
	args := append([]string{"respawn-pane", "-k", "-t", a.Pane, "-c", a.Dir}, env...)
	if _, err := p.d.Tmux.Run(append(args, cmd...)...); err != nil {
		p.flash(err.Error())
		return
	}
	// The hook reports the new conversation's id on its first event.
	_ = p.d.Tmux.SetPaneOptions(a.Pane, "@argus_session", "")
	_ = os.WriteFile(p.d.Paths.Status(id), []byte(status.Working+"\n"), 0o644)
	delete(p.usage, id)
	_ = os.Remove(filepath.Join(p.d.Paths.Usage(), id))
	delete(p.compacted, id)
	p.flash(i18n.T("msg.handoffDone", a.Name))
	p.reconcile()
}
