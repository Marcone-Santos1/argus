package history

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func line(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b) + "\n"
}

func writeTranscript(t *testing.T, dir, id string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseTranscriptSmall(t *testing.T) {
	dir := t.TempDir()
	path := writeTranscript(t, dir, "s1",
		line(map[string]any{"type": "user", "cwd": "/p/api", "isMeta": true, "message": map[string]any{"content": "internal"}}),
		line(map[string]any{"type": "user", "cwd": "/p/api", "message": map[string]any{"content": "<command>x</command>"}}),
		line(map[string]any{"type": "user", "cwd": "/p/api", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "  fix   the test  "}}}}),
		line(map[string]any{"type": "session-owner", "accountUuid": "acc-1"}),
	)
	fi, _ := os.Stat(path)
	e, ok := ParseTranscript(path, fi.Size())
	if !ok {
		t.Fatal("valid transcript rejected")
	}
	if e.ID != "s1" || e.Dir != "/p/api" || e.Account != "acc-1" || e.Tool != Claude {
		t.Fatalf("entry: %+v", e)
	}
	if e.Title != "fix the test" {
		t.Fatalf("without a title, the first real prompt is used: %q", e.Title)
	}
}

func TestParseTranscriptLatestTitleWins(t *testing.T) {
	dir := t.TempDir()
	path := writeTranscript(t, dir, "s2",
		line(map[string]any{"type": "user", "cwd": "/p/x"}),
		line(map[string]any{"type": "ai-title", "aiTitle": "Old title"}),
		line(map[string]any{"type": "custom-title", "customTitle": "Title the user gave"}),
	)
	fi, _ := os.Stat(path)
	e, _ := ParseTranscript(path, fi.Size())
	if e.Title != "Title the user gave" {
		t.Fatalf("title: %q", e.Title)
	}
}

// A large transcript: the folder is only at the start and the title only at
// the end, with a huge line in between. The parser reads only the two ends.
func TestParseTranscriptLarge(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("x", 2*Chunk)
	path := writeTranscript(t, dir, "s3",
		line(map[string]any{"type": "user", "cwd": `/p/with "quotes"`}),
		line(map[string]any{"type": "session-owner", "accountUuid": "acc-head"}),
		line(map[string]any{"type": "api-request-blob", "blob": big}),
		line(map[string]any{"type": "ai-title", "aiTitle": "At the end"}),
	)
	fi, _ := os.Stat(path)
	e, ok := ParseTranscript(path, fi.Size())
	if !ok || e.Dir != `/p/with "quotes"` || e.Title != "At the end" || e.Account != "acc-head" {
		t.Fatalf("entry: ok=%v %+v", ok, e)
	}
}

func TestParseTranscriptWithoutCwd(t *testing.T) {
	dir := t.TempDir()
	path := writeTranscript(t, dir, "s4", line(map[string]any{"type": "ai-title", "aiTitle": "x"}))
	fi, _ := os.Stat(path)
	if _, ok := ParseTranscript(path, fi.Size()); ok {
		t.Fatal("without a folder it cannot be resumed")
	}
}

func TestLoader(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, "projects")
	alive := filepath.Join(home, "api")
	if err := os.MkdirAll(filepath.Join(projects, "-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(alive, 0o755); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(projects, "-api")
	old := writeTranscript(t, d, "old",
		line(map[string]any{"type": "user", "cwd": alive}),
		line(map[string]any{"type": "session-owner", "accountUuid": "acc-work"}),
		line(map[string]any{"type": "ai-title", "aiTitle": "Old"}))
	newer := writeTranscript(t, d, "new",
		line(map[string]any{"type": "user", "cwd": alive}),
		line(map[string]any{"type": "ai-title", "aiTitle": "New"}))
	writeTranscript(t, d, "gone", line(map[string]any{"type": "user", "cwd": filepath.Join(home, "deleted")}))
	_ = os.Chtimes(old, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
	_ = os.Chtimes(newer, time.Now(), time.Now())

	l := &Loader{ClaudeProjects: projects, Cache: filepath.Join(home, "cache.json"),
		Accounts: map[string]string{"acc-work": "claude-work"}}
	es := l.Load()
	if len(es) != 2 {
		t.Fatalf("a deleted folder disappears; expected 2: %+v", es)
	}
	if es[0].Title != "New" || es[1].Title != "Old" {
		t.Fatalf("newest first: %s, %s", es[0].Title, es[1].Title)
	}
	if es[1].Profile != "claude-work" {
		t.Errorf("a recorded account maps to a profile: %+v", es[1])
	}
	if es[0].Profile != "claude-work" {
		t.Errorf("no account and a single configured account: use it: %+v", es[0])
	}
	if _, err := os.Stat(l.Cache); err != nil {
		t.Fatal("the index should be written")
	}
	// A second read uses the index and gives the same result.
	if again := l.Load(); len(again) != 2 || again[0].ID != es[0].ID {
		t.Fatalf("with the index: %+v", again)
	}
}

func TestOpencodeRows(t *testing.T) {
	out := "ses_a\x1f/p/api\x1fFix build\x1f1795000000000\nbroken\n"
	es := ParseOpencodeRows(out, "opencode")
	if len(es) != 1 {
		t.Fatalf("rows: %+v", es)
	}
	e := es[0]
	if e.Tool != Opencode || e.ID != "ses_a" || e.Dir != "/p/api" || e.Title != "Fix build" ||
		e.Profile != "opencode" || e.Updated.UnixMilli() != 1795000000000 {
		t.Fatalf("entry: %+v", e)
	}
}

func TestAgyRows(t *testing.T) {
	out := "99449ef5-9e0e\x1f[\"file:///Users/m/Projects/my%20game\"]\x1fGame Design\x1fhello\x1f2026-11-30 14:25:07.215725+00:00\x1e\n" +
		"a4118850-365f\x1f[\"file:///Users/m/api\"]\x1f\x1fOlá, tu tem acesso?\x1f2026-11-14 15:08:59+00:00\x1e\n" +
		"bad;id\x1f[]\x1fx\x1fy\x1f2026-11-14 15:08:59+00:00\x1e\n"
	es := ParseAgyRows(out, "antigravity")
	if len(es) != 2 {
		t.Fatalf("rows (an unsafe id is dropped): %+v", es)
	}
	e := es[0]
	if e.Tool != Agy || e.ID != "99449ef5-9e0e" || e.Dir != "/Users/m/Projects/my game" || e.Title != "Game Design" ||
		e.Profile != "antigravity" || !e.Updated.Equal(time.Date(2026, 11, 30, 14, 25, 7, 215725000, time.UTC)) {
		t.Fatalf("entry: %+v", e)
	}
	if es[1].Title != "Olá, tu tem acesso?" || es[1].Dir != "/Users/m/api" {
		t.Fatalf("without a title the first message names it: %+v", es[1])
	}
	if got := strings.Join(ResumeArgs(Agy, "99449ef5"), " "); got != "--resume 99449ef5" {
		t.Errorf("agy resume: %v", got)
	}
}

func TestAgyLoad(t *testing.T) {
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not installed")
	}
	agyDir, work := t.TempDir(), t.TempDir()
	db := filepath.Join(agyDir, "conversation_summaries.db")
	uri, _ := json.Marshal([]string{"file://" + work})
	sql := `pragma journal_mode=wal;
create table conversation_summaries (conversation_id text primary key, title text not null default '',
  preview text not null default '', last_modified_time datetime not null, workspace_uris text not null,
  parent_conversation_id text not null default '', killed numeric not null default false);
insert into conversation_summaries values ('kept-1', 'Kept', '', '2026-11-30 14:25:07+00:00', '` + string(uri) + `', '', 0);
insert into conversation_summaries values ('deleted-1', 'Deleted', '', '2026-11-30 14:20:00+00:00', '` + string(uri) + `', '', 0);
insert into conversation_summaries values ('child-1', 'Subagent', '', '2026-11-30 14:21:00+00:00', '` + string(uri) + `', 'kept-1', 0);
insert into conversation_summaries values ('multi-1', '', 'first line
second line', '2026-11-30 14:22:00+00:00', '` + string(uri) + `', '', 0);`
	if out, err := exec.Command(bin, db, sql).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v %s", err, out)
	}
	_ = os.MkdirAll(filepath.Join(agyDir, "conversations"), 0o755)
	for _, id := range []string{"kept-1", "child-1", "multi-1"} { // deleted-1 has no saved conversation
		_ = os.WriteFile(filepath.Join(agyDir, "conversations", id+".db"), nil, 0o644)
	}
	l := &Loader{ClaudeProjects: t.TempDir(), AgyDir: agyDir, AgyProfile: "antigravity", SQLite: bin}
	es := l.Load()
	var got []string
	for _, e := range es {
		got = append(got, e.ID+"="+e.Title)
	}
	// With agy closed the WAL shared memory is gone: the immutable read still works.
	if strings.Join(got, ",") != "kept-1=Kept,multi-1=first line second line" {
		t.Fatalf("entries: %v", got)
	}
}

func TestResumeArgsAndSafeID(t *testing.T) {
	if got := ResumeArgs(Opencode, "ses_1"); strings.Join(got, " ") != "--session ses_1" {
		t.Errorf("opencode: %v", got)
	}
	if got := ResumeArgs(Claude, "abc"); strings.Join(got, " ") != "--resume abc" {
		t.Errorf("claude: %v", got)
	}
	for id, want := range map[string]bool{"f297298e-030f": true, "ses_e252cb55dffe": true, "a;rm -rf": false, "": false, "$(x)": false} {
		if SafeID(id) != want {
			t.Errorf("SafeID(%q) != %v", id, want)
		}
	}
}

func TestAccountOf(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".claude.json")
	if AccountOf(path) != "" {
		t.Fatal("missing file")
	}
	_ = os.WriteFile(path, []byte(`{"oauthAccount":{"accountUuid":"u-1"},"outro":1}`), 0o600)
	if got := AccountOf(path); got != "u-1" {
		t.Fatalf("account: %q", got)
	}
}

const (
	hA = "01a2859b-6483-7c72-a23b-e1538180f419"
	hB = "01a288d5-7428-7cf3-9638-eb010f0f4126"
	hC = "01a281ec-7bde-7993-8bd9-f723a37fec33"
)

// handoffTranscript is a conversation started from handoff from that wrote
// handoff to into an Argus handoff file at the end.
func handoffTranscript(from, to string) []string {
	ls := []string{line(map[string]any{"type": "user", "cwd": "/p/x", "message": map[string]any{
		"content": "Continue the work of session x from its ai-memory handoff (handoff_id=" + from + " workspace=default project=x)."}})}
	ls = append(ls,
		// An id printed in a reply or read by a command is not a handoff made here.
		line(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "the old one was handoff_id=" + hC}}}}),
		line(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": "grep handoff_id=" + hC + " ~/notes"}}}}}),
	)
	if to != "" {
		ls = append(ls, line(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "name": "Write", "input": map[string]any{
				"file_path": "/home/u/.local/state/argus/_handoff/abc123.md",
				"content":   "handoff_id=" + to + " workspace=default project=x\ntitle: Next step\n"}}}}}))
	}
	return ls
}

func TestParseTranscriptHandoffs(t *testing.T) {
	dir := t.TempDir()
	path := writeTranscript(t, dir, "h1", handoffTranscript(hA, hB)...)
	fi, _ := os.Stat(path)
	e, _ := ParseTranscript(path, fi.Size())
	if e.From != hA || e.To != hB {
		t.Fatalf("from %q to %q", e.From, e.To)
	}
	// Started from a handoff and wrote none (yet): only From.
	path = writeTranscript(t, dir, "h2", handoffTranscript(hA, "")...)
	fi, _ = os.Stat(path)
	if e, _ := ParseTranscript(path, fi.Size()); e.From != hA || e.To != "" {
		t.Fatalf("no handoff written: from %q to %q", e.From, e.To)
	}
}

// An index written before the handoff ids is read again once.
func TestLoaderReadsOldIndexAgain(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, "projects")
	d := filepath.Join(projects, "-x")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	ls := handoffTranscript(hA, hB)
	ls[0] = strings.Replace(ls[0], `"/p/x"`, `"`+home+`"`, 1)
	path := writeTranscript(t, d, "h1", ls...)
	fi, _ := os.Stat(path)
	cache := filepath.Join(home, "cache.json")
	old := map[string]any{path: map[string]any{"size": fi.Size(), "mtime": fi.ModTime().UnixNano(),
		"entry": map[string]any{"tool": Claude, "id": "h1", "dir": home, "title": "cached"}}}
	b, _ := json.Marshal(old)
	_ = os.WriteFile(cache, b, 0o644)

	es := (&Loader{ClaudeProjects: projects, Cache: cache}).Load()
	if len(es) != 1 || es[0].From != hA || es[0].To != hB {
		t.Fatalf("old index item read again: %+v", es)
	}
}

func TestChains(t *testing.T) {
	now := time.Now()
	a := Entry{Tool: Claude, ID: "a", To: hA, Updated: now.Add(-3 * time.Hour)}
	b := Entry{Tool: Claude, ID: "b", From: hA, To: hB, Updated: now.Add(-2 * time.Hour)}
	c := Entry{Tool: Claude, ID: "c", From: hB, Updated: now.Add(-time.Hour)}
	c2 := Entry{Tool: Claude, ID: "c2", From: hB, Updated: now}   // the same handoff opened twice
	alone := Entry{Tool: Claude, ID: "d", From: hC, Updated: now} // its handoff's writer is gone
	ch := NewChains([]Entry{c2, c, alone, b, a})
	for _, e := range []Entry{a, b} {
		if !ch.Continued(e) {
			t.Errorf("%s was continued", e.ID)
		}
	}
	for _, e := range []Entry{c, c2, alone} {
		if ch.Continued(e) {
			t.Errorf("%s is the newest of its chain", e.ID)
		}
	}
	ids := func(es []Entry) string {
		var s []string
		for _, e := range es {
			s = append(s, e.ID)
		}
		return strings.Join(s, ",")
	}
	if got := ids(ch.Earlier(c)); got != "b,a" {
		t.Errorf("earlier than c: %s", got)
	}
	if got := ids(ch.Earlier(c2)); got != "b,a" {
		t.Errorf("earlier than c2: %s", got)
	}
	if got := ids(ch.Earlier(alone)); got != "" {
		t.Errorf("earlier than a conversation whose handoff's writer is gone: %s", got)
	}
}
