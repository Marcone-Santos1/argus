package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Marcone-Santos1/argus/internal/config"
	"github.com/Marcone-Santos1/argus/internal/history"
	"github.com/Marcone-Santos1/argus/internal/paths"
	"github.com/Marcone-Santos1/argus/internal/status"
	"github.com/Marcone-Santos1/argus/internal/usage"
)

func TestShouldCompact(t *testing.T) {
	p := testPanel(t)
	p.d.Config.CompactAt = 70
	now := time.Now()
	a := agent{ID: "a1", Profile: "personal", Status: status.Done}
	p.usage["a1"] = usage.Info{Context: 82, At: now}
	if !p.shouldCompact(a) {
		t.Fatal("done above the threshold: compact")
	}
	p.compacted["a1"] = now.Add(time.Second)
	if p.shouldCompact(a) {
		t.Fatal("no new reading since the last compact: wait")
	}
	delete(p.compacted, "a1")
	for name, b := range map[string]agent{
		"working":  {ID: "a1", Profile: "personal", Status: status.Working},
		"asleep":   {ID: "a1", Profile: "personal", Status: status.Done, Asleep: now},
		"opencode": {ID: "a1", Profile: "opencode", Status: status.Done},
	} {
		if p.shouldCompact(b) {
			t.Errorf("%s: no compact", name)
		}
	}
	p.usage["a1"] = usage.Info{Context: 60, At: now}
	if p.shouldCompact(a) {
		t.Fatal("below the threshold")
	}
	p.d.Config.CompactAt = 0
	p.usage["a1"] = usage.Info{Context: 95, At: now}
	if p.shouldCompact(a) {
		t.Fatal("off by default")
	}
}

func TestShouldHandoff(t *testing.T) {
	p := testPanel(t)
	p.d.Config.HandoffAt = 150_000
	now := time.Now()
	a := agent{ID: "a1", Profile: "personal", Status: status.Done}
	p.usage["a1"] = usage.Info{Context: 40, Tokens: 162_000, At: now}
	if !p.shouldHandoff(a) {
		t.Fatal("done above handoff_at: hand over")
	}
	p.handoffs["a1"] = "f"
	if p.shouldHandoff(a) {
		t.Fatal("a handoff already under way")
	}
	delete(p.handoffs, "a1")
	p.compacted["a1"] = now.Add(time.Second)
	if p.shouldHandoff(a) {
		t.Fatal("the reading is from before the last compact")
	}
	delete(p.compacted, "a1")
	p.bgAgents["a1"] = 1
	if p.shouldHandoff(a) {
		t.Fatal("subagents still running")
	}
	delete(p.bgAgents, "a1")
	for name, b := range map[string]agent{
		"working":  {ID: "a1", Profile: "personal", Status: status.Working},
		"waiting":  {ID: "a1", Profile: "personal", Status: status.Waiting},
		"asleep":   {ID: "a1", Profile: "personal", Status: status.Done, Asleep: now},
		"opencode": {ID: "a1", Profile: "opencode", Status: status.Done},
	} {
		if p.shouldHandoff(b) {
			t.Errorf("%s: no handoff", name)
		}
	}
	p.usage["a1"] = usage.Info{Context: 95, Tokens: 120_000, At: now}
	if p.shouldHandoff(a) {
		t.Fatal("below handoff_at, however full the share is")
	}
	p.usage["a1"] = usage.Info{Context: 95, At: now}
	if p.shouldHandoff(a) {
		t.Fatal("tokens unknown: no handoff")
	}
	p.d.Config.HandoffAt = 0
	p.usage["a1"] = usage.Info{Tokens: 900_000, At: now}
	if p.shouldHandoff(a) {
		t.Fatal("off by default")
	}
}

func TestCtxLabelAndColor(t *testing.T) {
	for _, c := range []struct {
		in    usage.Info
		label string
		color string
	}{
		{usage.Info{Context: 12, Tokens: 48_200}, "48k", cQuiet},
		{usage.Info{Context: 52, Tokens: 207_000}, "207k", cWorking},
		{usage.Info{Context: 30, Tokens: 260_000}, "260k", cEnded},
		{usage.Info{Context: 99, Tokens: 1_200_000}, "1.2M", cEnded},
		{usage.Info{Context: 75}, "75%", cWorking}, // no tokens: the share decides
	} {
		if got := ctxLabel(c.in); got != c.label {
			t.Errorf("%+v: label %q, want %q", c.in, got, c.label)
		}
		if got := ctxColorOf(c.in); got != c.color {
			t.Errorf("%+v: color %q, want %q", c.in, got, c.color)
		}
	}
}

// C: the session gets the handoff text; when its turn ends a new
// conversation starts in the same pane with the resume text.
func TestHandoffWithRealTmux(t *testing.T) {
	needTmux(t)
	home := t.TempDir()
	sock := fmt.Sprintf("argus-handoff-%d", os.Getpid())
	p := paths.For(home, sock)
	_ = os.MkdirAll(p.State, 0o755)
	logf := filepath.Join(t.TempDir(), "log")
	bin := filepath.Join(t.TempDir(), "claude") // the label decides it is Claude
	_ = os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'args:%s\\n' \"$*\" >> "+logf+"\nwhile read -r l; do printf 'typed:%s\\n' \"$l\" >> "+logf+"; done\n"), 0o755)
	cfg, _ := config.Parse("[[profile]]\nname = \"fake\"\ncommand = \""+bin+"\"\n", home)
	pn, tc := newServer(t, sock, p, cfg)
	t.Cleanup(func() { _, _ = tc.Run("kill-server") })
	pn.createAgent(t.TempDir(), cfg.Profiles[0], nil, "")
	time.Sleep(300 * time.Millisecond)
	pn.agents[0].Status = status.Done
	id, pane := pn.agents[0].ID, pn.agents[0].Pane

	pn.handoffSelected()
	if pn.mode != modeConfirm {
		t.Fatalf("C asks first (msg %q)", pn.msg)
	}
	fn := pn.confirmFn
	pn.mode, pn.confirmFn = modeList, nil
	fn()
	time.Sleep(800 * time.Millisecond)
	file := pn.handoffs[id]
	if b, _ := os.ReadFile(logf); !strings.Contains(string(b), "typed:Write a handoff to "+file) || !strings.Contains(string(b), `Also write in `+file+`, on a line of its own, "title: "`) {
		t.Fatalf("handoff text typed into the session, with the title line asked:\n%s", b)
	}

	// The turn ends without the file: nothing restarts.
	pn.finishHandoff(id)
	if !strings.Contains(pn.msg, "handoff") {
		t.Fatalf("missing file reported: %q", pn.msg)
	}
	pn.handoffs[id] = file
	_ = os.WriteFile(file, []byte("goal: x\ntitle: Velvet: karma no Reddit\n"), 0o644)
	// The conversation scheduled a post: the new one is told to recreate it.
	pn.agents[0].Session = "conv-cron"
	writeCron(t, home, "conv-cron", "37 16 16 12 *", "post comment 4", time.Now().Add(time.Hour))
	pn.finishHandoff(id)
	time.Sleep(500 * time.Millisecond)
	b, _ := os.ReadFile(logf)
	if !strings.Contains(string(b), "args:--name Velvet: karma no Reddit Continue the work described in "+file) {
		t.Fatalf("new conversation named after the handoff's title, with the resume text:\n%s", b)
	}
	if tasks := filepath.Join(p.State, "_handoff", id+".tasks.json"); !strings.Contains(string(b), "read "+tasks+" and recreate each item listed there") {
		t.Fatalf("the scheduled job is carried:\n%s", b)
	}
	pn.agents[0].Session = ""
	if len(pn.agents) != 1 || pn.agents[0].ID != id || pn.agents[0].Pane != pane {
		t.Fatalf("same session, same pane: %+v", pn.agents)
	}
	// The old conversation's last screen (the typed handoff prompt) is kept
	// in the pane's history, and the new one starts on a clean screen.
	screen, _ := tc.Run("capture-pane", "-p", "-t", pane)
	all, _ := tc.Run("capture-pane", "-p", "-S", "-", "-t", pane)
	if strings.Contains(screen, "Write a handoff") || !strings.Contains(all, "Write a handoff") {
		t.Fatalf("old screen in the history, new one clean:\nscreen:\n%s\nall:\n%s", screen, all)
	}
	if _, err := os.Stat(filepath.Join(p.State, "_handoff", id+".screen")); err == nil {
		t.Fatal("the saved screen is removed once printed")
	}
	if _, ok := pn.handoffs[id]; ok {
		t.Fatal("handoff done")
	}

	// handoff_at, out of sight: no question; the new conversation waits.
	pn.d.Config.HandoffAt = 150_000
	pn.agents[0].Status = status.Done
	pn.usage[id] = usage.Info{Tokens: 170_000, At: time.Now()}
	pn.autoHandoff(id)
	if !pn.handoffAuto[id] || pn.handoffs[id] == "" {
		t.Fatalf("Argus starts the handoff by itself (msg %q)", pn.msg)
	}
	_ = os.WriteFile(pn.handoffs[id], []byte("goal: y\n"), 0o644)
	pn.finishHandoff(id)
	time.Sleep(500 * time.Millisecond)
	b, _ = os.ReadFile(logf)
	if !strings.Contains(string(b), "Read it first. Argus started this conversation by itself") {
		t.Fatalf("the automatic one is told to wait:\n%s", b)
	}
	if pn.handoffAuto[id] {
		t.Fatal("auto flag cleared")
	}
}

// {handoff} gives the new conversation what the session wrote in its file,
// on one line and capped: with ai-memory, the exact handoff to claim.
func TestFillHandoffInlinesTheFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "h.md")
	_ = os.WriteFile(file, []byte("handoff_id=01a2\n  workspace=default project=velvet\n"), 0o644)
	got := fillHandoff("Claim {handoff} of {name} ({file})", file, "dd", inlineHandoff(file))
	if want := "Claim handoff_id=01a2 workspace=default project=velvet of dd (" + file + ")"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	_ = os.WriteFile(file, []byte(strings.Repeat("é", 2000)), 0o644)
	if s := inlineHandoff(file); len(s) > maxInlineHandoff || !utf8.ValidString(s) || s == "" {
		t.Fatalf("capped on a rune boundary: %d bytes, valid %v", len(s), utf8.ValidString(s))
	}
	if s := inlineHandoff(filepath.Join(t.TempDir(), "none")); s != "" {
		t.Fatalf("no file, nothing inlined: %q", s)
	}
}

// The session on screen above handoff_at only gets a notice, once; under
// the threshold again, a later crossing tells you again.
func TestHandOverOnScreenOnlyWarns(t *testing.T) {
	p := testPanel(t)
	p.d.Config.HandoffAt = 150_000
	a := agent{ID: "a1", Name: "velvet", Profile: "personal", Status: status.Done}
	p.agents = []agent{a}
	p.usage["a1"] = usage.Info{Tokens: 180_000, At: time.Now()}
	p.handOver(a, true)
	if _, ok := p.handoffs["a1"]; ok || !strings.Contains(p.msg, "180k") {
		t.Fatalf("on screen: notice only (msg %q)", p.msg)
	}
	p.msg = ""
	p.handOver(a, true)
	if p.msg != "" {
		t.Fatalf("the notice is not repeated: %q", p.msg)
	}
	p.usage["a1"] = usage.Info{Tokens: 60_000, At: time.Now()}
	p.autoHandoff("a1")
	if p.handoffWarn["a1"] {
		t.Fatal("back under handoff_at: the notice can come again")
	}
}

// The new conversation also gets the user's own words: those of the
// conversation ending now plus the ones carried from earlier handoffs,
// without the prompts Argus typed.
func TestCarryMessages(t *testing.T) {
	p := testPanel(t)
	prof, _ := p.d.Config.Profile("personal")
	now := time.Now()
	write := func(session string, lines ...string) {
		dir := filepath.Join(p.d.Paths.Home, ".claude", "projects", "-p-api")
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, session+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
	msg := func(ago time.Duration, text string) string {
		b, _ := json.Marshal(map[string]any{"type": "user", "timestamp": now.Add(-ago).UTC().Format(time.RFC3339Nano),
			"origin": map[string]string{"kind": "human"}, "message": map[string]any{"content": text}})
		return string(b)
	}
	write("11111111-1111-1111-1111-111111111111",
		msg(30*time.Hour, "last week's plan"),
		msg(3*time.Hour, "I'm at work today: no PC"),
		msg(2*time.Hour, "Write a handoff to /tmp/x.md for whoever continues"))
	a := agent{ID: "a1", Name: "api", Profile: "personal", Session: "11111111-1111-1111-1111-111111111111"}
	page := p.carryMessages(a, prof, now)
	b, _ := os.ReadFile(page)
	if page == "" || !strings.Contains(string(b), "I'm at work today: no PC") || strings.Contains(string(b), "last week") || strings.Contains(string(b), "Write a handoff") {
		t.Fatalf("this conversation's messages, within the hours, without Argus's prompt:\n%s", b)
	}
	// The next conversation hands over: the earlier words come along.
	write("22222222-2222-2222-2222-222222222222", msg(time.Hour, "back home, the PC is on"))
	a.Session = "22222222-2222-2222-2222-222222222222"
	b, _ = os.ReadFile(p.carryMessages(a, prof, now))
	s := string(b)
	if i, j := strings.Index(s, "at work"), strings.Index(s, "back home"); i < 0 || j < i {
		t.Fatalf("carried, oldest first:\n%s", s)
	}
	p.d.Config.HandoffMessages = 0
	if p.carryMessages(a, prof, now) != "" {
		t.Fatal("handoff_messages = 0 turns it off")
	}
	if _, err := os.Stat(page); err == nil {
		t.Fatal("and removes what was carried")
	}
}

// The title the old session wrote names the new conversation: one line,
// no quotes, capped; it stays out of the inline handoff text.
func TestHandoffTitle(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		f := filepath.Join(dir, "h.md")
		_ = os.WriteFile(f, []byte(body), 0o644)
		return f
	}
	for _, c := range []struct{ body, want string }{
		{"handoff_id=01a2 workspace=default project=velvet\ntitle: Velvet: karma no Reddit\n", "Velvet: karma no Reddit"},
		{"Title:   \"Argus — nomes no handoff\"  \n", "Argus — nomes no handoff"},
		{"# Handoff\n\ntitle: `Plane`\ntitle: second\n", "Plane"},
		{"subtitle: no\nhandoff_id=1\n", ""},
		{"title: " + strings.Repeat("palavra ", 20), strings.TrimSpace(strings.Repeat("palavra ", 8)[:59]) + "…"},
	} {
		if got := handoffTitle(write(c.body)); got != c.want {
			t.Errorf("%q: %q, want %q", c.body, got, c.want)
		}
	}
	if handoffTitle(filepath.Join(dir, "none")) != "" {
		t.Fatal("no file, no title")
	}
	f := write("handoff_id=01a2 workspace=default project=velvet\ntitle: Velvet: karma no Reddit\n")
	if got := inlineHandoff(f); got != "handoff_id=01a2 workspace=default project=velvet" {
		t.Fatalf("inline text without the title: %q", got)
	}
}

// --name goes only to a new Claude conversation, and only once.
func TestLaunchName(t *testing.T) {
	p := testPanel(t)
	claude, _ := p.profileOf("personal")
	p.firstName, p.firstPrompt = "Velvet: karma no Reddit", "Continue"
	_, cmd := p.launch("a1", claude, nil)
	if !strings.Contains(cmd[4], " --name 'Velvet: karma no Reddit' 'Continue'") {
		t.Fatalf("new Claude conversation named: %s", cmd[4])
	}
	if p.firstName != "" {
		t.Fatal("used once")
	}
	if _, cmd = p.launch("a1", claude, nil); strings.Contains(cmd[4], "--name") {
		t.Fatalf("the next one is not: %s", cmd[4])
	}
	p.firstName = "x"
	if _, cmd = p.launch("a1", claude, &history.Entry{Tool: history.Claude, ID: "conv-1"}); strings.Contains(cmd[4], "--name") {
		t.Fatalf("a resumed conversation keeps its name: %s", cmd[4])
	}
	if oc, ok := p.profileOf("opencode"); ok {
		p.firstName = "x"
		if _, cmd = p.launch("a2", oc, nil); strings.Contains(cmd[4], "--name") {
			t.Fatalf("other programs: no --name: %s", cmd[4])
		}
	}
}
