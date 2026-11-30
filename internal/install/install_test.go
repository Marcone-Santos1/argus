package install

import (
	"bytes"
	"encoding/json"
	"github.com/tidwall/gjson"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Marcone-Santos1/argus/internal/config"
	"github.com/Marcone-Santos1/argus/internal/paths"
)

const hook = "/h/.local/share/argus/hook.sh"

const existing = `{
  "model": "opus",
  "hooks": {
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "rtk hook claude"}]}],
    "Stop": [{"matcher": "", "hooks": [{"type": "command", "command": "other-hook stop"}]}]
  }
}`

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, b)
	}
	return m
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestAddHooksKeepsOthers(t *testing.T) {
	out, added, err := AddHooks([]byte(existing), hook, ClaudeEvents, true)
	if err != nil {
		t.Fatal(err)
	}
	if added != len(ClaudeEvents) {
		t.Fatalf("events added: %d", added)
	}
	m := decode(t, out)
	if m["model"] != "opus" {
		t.Error("other keys must stay intact")
	}
	hooks := m["hooks"].(map[string]any)
	stop := hooks["Stop"].([]any)
	if len(stop) != 2 || !strings.Contains(mustJSON(stop[0]), "other-hook") {
		t.Fatalf("the existing hook stays first: %s", mustJSON(stop))
	}
	if !strings.Contains(mustJSON(stop[1]), hook+" stop") {
		t.Fatalf("the Argus hook comes after it: %s", mustJSON(stop))
	}
	if _, ok := hooks["PreToolUse"]; !ok {
		t.Error("events Argus does not use stay")
	}

	again, n, err := AddHooks(out, hook, ClaudeEvents, true)
	if err != nil || n != 0 || !bytes.Equal(again, out) {
		t.Fatalf("installing again changes nothing: n=%d err=%v", n, err)
	}

	back, removed, err := RemoveHooks(out, hook, ClaudeEvents)
	if err != nil || removed != len(ClaudeEvents) {
		t.Fatalf("removal: %d %v", removed, err)
	}
	hb := decode(t, back)["hooks"].(map[string]any)
	if len(hb) != 2 || len(hb["Stop"].([]any)) != 1 {
		t.Fatalf("after removing, only the original hooks remain: %s", back)
	}
}

func TestAddHooksEdgeCases(t *testing.T) {
	out, added, err := AddHooks(nil, hook, GeminiEvents, false)
	if err != nil || added != len(GeminiEvents) {
		t.Fatalf("empty file: %d %v", added, err)
	}
	m := decode(t, out)
	entry := m["hooks"].(map[string]any)["BeforeAgent"].([]any)[0].(map[string]any)
	if _, has := entry["matcher"]; has {
		t.Error("Gemini entries carry no matcher")
	}
	back, _, _ := RemoveHooks(out, hook, GeminiEvents)
	if _, has := decode(t, back)["hooks"]; has {
		t.Errorf("a hooks object Argus created is removed when empty: %s", back)
	}
	if _, _, err := AddHooks([]byte(`{"hooks": [`), hook, ClaudeEvents, true); err == nil {
		t.Fatal("invalid JSON must not be rewritten")
	}
}

func TestAgyHook(t *testing.T) {
	// Antigravity's hooks.json maps hook names to events; another tool's entry stays.
	orig := []byte(`{
  "ai-memory": {
    "Stop": [{"type": "command", "command": "ai-memory hook --event stop"}]
  }
}`)
	out, changed, err := AddAgyHook(orig, hook)
	if err != nil || !changed {
		t.Fatalf("add: %v %v", changed, err)
	}
	m := decode(t, out)
	if _, ok := m["ai-memory"]; !ok {
		t.Fatalf("the other named hook is kept: %s", out)
	}
	a := m[AgyHookName].(map[string]any)
	if len(a) != 4 {
		t.Fatalf("one key per event name: %s", out)
	}
	flat := a["SessionStart"].([]any)[0].(map[string]any)
	if flat["command"] != hook+" start" || flat["type"] != "command" {
		t.Errorf("SessionStart lists the handler directly: %v", flat)
	}
	tools := a["PostToolUse"].([]any)
	grouped := tools[0].(map[string]any)
	if grouped["matcher"] != "" || grouped["hooks"].([]any)[0].(map[string]any)["command"] != hook+" tool" {
		t.Errorf("PostToolUse groups the handler under a matcher: %v", grouped)
	}
	if len(tools) != 2 {
		t.Fatalf("the image hook shares PostToolUse: %v", tools)
	}
	img := tools[1].(map[string]any)
	if img["matcher"] != "generate_image" || img["hooks"].([]any)[0].(map[string]any)["command"] != hook+" image" {
		t.Errorf("the image hook runs only for generate_image: %v", img)
	}
	if again, changed, _ := AddAgyHook(out, hook); changed || string(again) != string(out) {
		t.Error("a second install changes nothing")
	}
	back, removed := RemoveAgyHook(out)
	if !removed {
		t.Fatal("remove")
	}
	if m := decode(t, back); len(m) != 1 || m["ai-memory"] == nil {
		t.Fatalf("only the other hook remains: %s", back)
	}
	if _, _, err := AddAgyHook([]byte(`{"x": [`), hook); err == nil {
		t.Fatal("invalid JSON must not be rewritten")
	}
	if empty, changed, err := AddAgyHook(nil, hook); err != nil || !changed || decode(t, empty)[AgyHookName] == nil {
		t.Fatalf("a missing file gets the entry: %s %v", empty, err)
	}
}

func TestTargets(t *testing.T) {
	home := t.TempDir()
	p := paths.For(home, "")
	cfg, err := config.Parse(`
[[profile]]
name = "a"
command = "claude"
[[profile]]
name = "b"
command = "claude"
env = { CLAUDE_CONFIG_DIR = "~/.claude-work" }
[[profile]]
name = "g"
command = "gemini"
[[profile]]
name = "ag"
command = "agy"
`, home)
	if err != nil {
		t.Fatal(err)
	}
	ts := Targets(cfg, p)
	var got []string
	for _, x := range ts {
		got = append(got, x.Tool+" "+x.File)
	}
	want := []string{
		"claude " + filepath.Join(home, ".claude", "settings.json"),
		"claude " + filepath.Join(home, ".claude-work", "settings.json"),
		"gemini " + filepath.Join(home, ".gemini", "settings.json"),
		"agy " + filepath.Join(home, ".gemini", "config", "hooks.json"),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("targets:\n%s", strings.Join(got, "\n"))
	}
}

func TestInstallEndToEnd(t *testing.T) {
	home := t.TempDir()
	p := paths.For(home, "")
	if err := os.MkdirAll(p.Conf, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `
[[profile]]
name = "personal"
command = "claude"
[[profile]]
name = "work"
command = "claude"
env = { CLAUDE_CONFIG_DIR = "~/.claude-work" }
[[profile]]
name = "opencode"
command = "opencode"
`
	if err := os.WriteFile(p.Config(), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(home, ".claude")
	work := filepath.Join(home, ".claude-work")
	for _, d := range []string{claude, work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	settings := filepath.Join(claude, "settings.json")
	if err := os.WriteFile(settings, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	// The work account points at the same file (a symlink).
	if err := os.Symlink(settings, filepath.Join(work, "settings.json")); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if err := Install(p, &log); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(work, "settings.json"))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the other account's settings.json symlink must stay a symlink")
	}
	if fi, _ := os.Stat(settings); fi.Mode().Perm() != 0o600 {
		t.Errorf("permission kept: %v", fi.Mode().Perm())
	}
	data, _ := os.ReadFile(settings)
	if strings.Count(string(data), p.Hook()+" stop") != 1 {
		t.Fatalf("the shared file gets the hook once:\n%s", data)
	}
	if baks, _ := filepath.Glob(settings + ".argus-bak-*"); len(baks) != 1 {
		t.Errorf("backup next to it: %v", baks)
	}
	plugin, err := os.ReadFile(filepath.Join(p.OpencodePlugins(), PluginFile))
	if err != nil || !strings.Contains(string(plugin), p.Opencode()) || strings.Contains(string(plugin), "__OPENCODE_DIR__") {
		t.Fatalf("opencode plugin with the right folder: %v", err)
	}
	conf, _ := os.ReadFile(p.TmuxConf())
	if strings.Contains(string(conf), "__") || !strings.Contains(string(conf), p.State) {
		t.Fatal("tmux.conf with every placeholder filled")
	}

	log.Reset()
	if err := Uninstall(p, &log); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(settings)
	if strings.Contains(string(data), p.Hook()) {
		t.Fatalf("uninstall removes the hooks:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(p.OpencodePlugins(), PluginFile)); err == nil {
		t.Fatal("uninstall removes the plugin")
	}
	for _, d := range []string{p.State, p.Share, p.Conf} {
		if _, err := os.Stat(d); err == nil {
			t.Errorf("uninstall deletes %s", d)
		}
	}
}

// The hook is plain shell; here it really runs.
func TestHookScript(t *testing.T) {
	state := t.TempDir()
	script := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(script, []byte(HookScript(state, Shell())), 0o755); err != nil {
		t.Fatal(err)
	}
	runIn := func(id, arg, stdin string) (string, string) {
		cmd := exec.Command(script, arg)
		cmd.Env = []string{"ARGUS_ID=" + id}
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil || len(out) > 0 {
			t.Fatalf("hook %s: err=%v output=%q (it must print nothing)", arg, err, out)
		}
		b, _ := os.ReadFile(filepath.Join(state, id))
		lines := strings.Split(string(b), "\n")
		for len(lines) < 2 {
			lines = append(lines, "")
		}
		return lines[0], lines[1]
	}
	run := func(id, arg string) string {
		if arg == "notify-idle" {
			st, _ := runIn(id, "notify", `{"hook_event_name":"Notification","notification_type":"idle_prompt"}`+"\n")
			return st
		}
		st, _ := runIn(id, arg, "")
		return st
	}

	// SessionStart carries the conversation id; it survives every later event.
	if st, sid := runIn("abc123", "start", `{"session_id":"7f3a-c2","cwd":"/p"}`+"\n"); st != "idle" || sid != "7f3a-c2" {
		t.Fatalf("start: %q %q", st, sid)
	}
	if _, sid := runIn("abc123", "prompt", ""); sid != "7f3a-c2" {
		t.Fatalf("the id stays: %q", sid)
	}
	// A file change only tells the panel which session made it.
	if st, _ := runIn("abc123", "edit", ""); st != "working" {
		t.Fatalf("edit keeps the state: %q", st)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "_edit")); string(b) != "abc123\n" {
		t.Fatalf("edit notice: %q", b)
	}
	if _, sid := runIn("abc123", "start", `{"session_id": "new-id", "x": 1}`); sid != "new-id" {
		t.Fatalf("a new SessionStart (/clear, /resume) updates the id, spaced JSON too: %q", sid)
	}
	if _, sid := runIn("abc123", "start", `{"session_id":"bad;id"}`); sid != "new-id" {
		t.Fatalf("an unsafe id is ignored and the old one kept: %q", sid)
	}
	agy := `{"artifactDirectoryPath":"/b","conversationId":"b3dad9fd-020d-4850","cwd":"/p","hookEventName":"SessionStart"}`
	if _, sid := runIn("abc123", "start", agy+"\n"); sid != "b3dad9fd-020d-4850" {
		t.Fatalf("Antigravity's conversationId is the id: %q", sid)
	}
	if _, sid := runIn("abc123", "start", `{"session_id":"new-id"}`); sid != "new-id" {
		t.Fatalf("back to a Claude id: %q", sid)
	}

	// Antigravity's image tool: a quota error notes the wait, another error
	// does not, an image made clears it; the session's state stays.
	quota := func() string { b, _ := os.ReadFile(filepath.Join(state, "_imgquota")); return string(b) }
	before, _ := runIn("abc123", "prompt", "")
	okImg := `{"conversationId":"c1","error":"","hookEventName":"PostToolUse","lastUserInput":"no quota talk","toolCall":{"name":"generate_image"}}`
	if st, _ := runIn("abc123", "image", okImg+"\n"); st != before || quota() != "" {
		t.Fatalf("an image made with nothing noted: state %q, file %q", st, quota())
	}
	fail := `{"conversationId":"c1","error":"image generation quota exceeded, try again later: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 3h58m48s.: RESOURCE_EXHAUSTED (code 429): You have exhausted your capacity on this model. Your quota will reset after 3h58m48s.","hookEventName":"PostToolUse","toolCall":{"name":"generate_image"}}`
	if runIn("abc123", "image", fail+"\n"); quota() != "out\n3h58m48s\n" {
		t.Fatalf("quota error: %q", quota())
	}
	other := `{"error":"failed to read image file \"/x.png\": no such file","lastUserInput":"why is my quota out?","toolCall":{"name":"generate_image"}}`
	if runIn("abc123", "image", other+"\n"); quota() != "out\n3h58m48s\n" {
		t.Fatalf("another error (quota only in the prompt) changes nothing: %q", quota())
	}
	if runIn("abc123", "image", okImg+"\n"); quota() != "ok\n" {
		t.Fatalf("an image made clears it: %q", quota())
	}
	if st, _ := runIn("abc123", "image", `{"error": "RESOURCE_EXHAUSTED", "x": 1}`+"\n"); st != before || quota() != "out\n\n" {
		t.Fatalf("spaced JSON, no reset time: state %q, file %q", st, quota())
	}

	steps := []struct{ arg, want string }{
		{"start", "idle"},
		{"notify", "idle"}, // a notification while not working changes nothing
		{"prompt", "working"},
		{"tool", "working"},
		{"notify", "waiting"},
		{"tool", "working"},     // permission answered
		{"notify-idle", "done"}, // "waiting for your input" ends a turn, it asks nothing
		{"prompt", "working"},
		{"perm", "waiting"},
		{"stop", "done"},
		{"unknown", "done"},
		{"end", "ended"},
	}
	for _, s := range steps {
		if got := run("abc123", s.arg); got != s.want {
			t.Fatalf("after %s: %q, want %q", s.arg, got, s.want)
		}
	}
	// Subagents: a background one still running when the turn ends keeps the
	// session working (and the idle notice is not a question) until it stops.
	subs := []struct{ arg, want string }{
		{"start", "idle"},
		{"prompt", "working"},
		{"substart", "working"},
		{"substart", "working"},
		{"substop", "working"}, // a foreground one finished inside the turn
		{"stop", "working"},
		{"notify", "working"},
		{"notify-idle", "working"},
		{"substop", "done"},
		{"prompt", "working"},
		{"stop", "done"},
		// An interrupted subagent that never stopped does not hold later turns.
		{"prompt", "working"},
		{"substart", "working"},
		{"prompt", "working"},
		{"stop", "done"},
	}
	for _, s := range subs {
		if got := run("sub1", s.arg); got != s.want {
			t.Fatalf("subagents, after %s: %q, want %q", s.arg, got, s.want)
		}
	}
	os.Remove(filepath.Join(state, "sub1"))
	// Outside Argus (no ARGUS_ID) or with an odd id, it does nothing.
	cmd := exec.Command(script, "prompt")
	cmd.Env = []string{}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if got := run("../x", "prompt"); got != "" {
		t.Fatalf("an invalid id cannot write outside the folder: %q", got)
	}
	if entries, _ := os.ReadDir(state); len(entries) != 3 { // the session's file, _edit and _imgquota
		t.Fatalf("only the session's file: %v", entries)
	}
}

func TestStatusLine(t *testing.T) {
	cmd := "/h/.local/share/argus/statusline.sh"
	js, added, err := AddStatusLine([]byte(`{"hooks":{}}`), cmd)
	if err != nil || !added || !strings.Contains(string(js), cmd) {
		t.Fatalf("add: %s %v %v", js, added, err)
	}
	if _, again, _ := AddStatusLine(js, cmd); again {
		t.Fatal("added twice")
	}
	own := []byte(`{"statusLine":{"type":"command","command":"~/my.sh"}}`)
	if out, added, _ := AddStatusLine(own, cmd); added || string(out) != string(own) {
		t.Fatal("the user's own status line is kept")
	}
	if _, removed := RemoveStatusLine(own, cmd); removed {
		t.Fatal("never removes the user's status line")
	}
	out, removed := RemoveStatusLine(js, cmd)
	if !removed || strings.Contains(string(out), "statusLine") {
		t.Fatalf("remove: %s", out)
	}
	// agy: stacked under its own line, which keeps showing.
	agy, added, err := AddAgyStatusLine([]byte(`{"model":"Gemini 4 Neon (Medium)"}`), cmd)
	if err != nil || !added || gjson.GetBytes(agy, "statusLine.command").String() != cmd ||
		!gjson.GetBytes(agy, "statusLine.stack_with_default").Bool() || gjson.GetBytes(agy, "model").String() == "" {
		t.Fatalf("agy status line: %s %v", agy, err)
	}
	if back, removed := RemoveStatusLine(agy, cmd); !removed || gjson.GetBytes(back, "statusLine").Exists() {
		t.Fatalf("agy removal: %s", back)
	}
	s := StatusLineScript("/st", "/bin/dash")
	if !strings.Contains(s, "/st/_usage/$ARGUS_ID") || !strings.HasPrefix(s, "#!/bin/dash") {
		t.Fatal(s)
	}
}

func TestEditHookEntry(t *testing.T) {
	js, n, err := AddHooks([]byte(`{}`), "/bin/dash /h.sh", ClaudeEvents, true)
	if err != nil || n != len(ClaudeEvents) {
		t.Fatalf("added %d: %v", n, err)
	}
	post := gjson.GetBytes(js, "hooks.PostToolUse").Array()
	if len(post) != 2 || post[0].Get("matcher").String() != "" || post[1].Get("matcher").String() != "Edit|Write|MultiEdit|NotebookEdit" {
		t.Fatalf("PostToolUse: %s", gjson.GetBytes(js, "hooks.PostToolUse").Raw)
	}
	if _, n, _ := AddHooks(js, "/bin/dash /h.sh", ClaudeEvents, true); n != 0 {
		t.Fatalf("a second install adds %d", n)
	}
	// An install from before the edit hook gains just that entry.
	old, _, _ := AddHooks([]byte(`{}`), "/bin/dash /h.sh", ClaudeEvents[:len(ClaudeEvents)-1], true)
	if _, n, _ := AddHooks(old, "/bin/dash /h.sh", ClaudeEvents, true); n != 1 {
		t.Fatalf("upgrade adds %d", n)
	}
}

func TestPaletteThemesAreValid(t *testing.T) {
	for mode := range Palettes {
		var c, f map[string]any
		if err := json.Unmarshal([]byte(ClaudeTheme(mode)), &c); err != nil || c["base"] != "dark" {
			t.Fatalf("%s claude: %v %v", mode, err, c["base"])
		}
		body := FreshThemes()["argus-"+mode]
		if err := json.Unmarshal([]byte(body), &f); err != nil || f["name"] != "argus-"+mode {
			t.Fatalf("%s fresh: %v", mode, err)
		}
	}
}
