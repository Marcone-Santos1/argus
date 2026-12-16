package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Marcone-Santos1/argus/internal/history"
	"github.com/Marcone-Santos1/argus/internal/status"
)

// writeCron writes a Claude transcript under home with one CronCreate call
// and its result, the way Claude Code 2.1.34x records them.
func writeCron(t *testing.T, home, session, cron, prompt string, next time.Time) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", "-p-api")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	use, _ := json.Marshal(map[string]any{"type": "assistant", "timestamp": ts, "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": "toolu_1", "name": "CronCreate",
			"input": map[string]any{"cron": cron, "prompt": prompt, "recurring": false}}}}})
	res, _ := json.Marshal(map[string]any{"type": "user", "timestamp": ts,
		"toolUseResult": map[string]any{"id": "80f07721", "humanSchedule": cron, "recurring": false, "nextFireAt": next.UnixMilli()},
		"message":       map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "Scheduled one-shot task 80f07721"}}}})
	path := filepath.Join(dir, session+".jsonl")
	if err := os.WriteFile(path, append(append(use, '\n'), append(res, '\n')...), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A session with a scheduled job still due is not hibernated: closing the
// process would drop the job without a word. Once its time passes, it is.
func TestNoHibernateWithScheduledTasks(t *testing.T) {
	p := testPanel(t)
	now := time.Now()
	a := agent{ID: "a1", Profile: "personal", Session: "conv-1", Status: status.Done, Since: now.Add(-3 * time.Hour)}
	path := writeCron(t, p.d.Paths.Home, "conv-1", "47 10 16 12 *", "post comment 3", now.Add(2*time.Hour))
	if p.canHibernate(a, now, 2*time.Hour) {
		t.Fatal("a job still due: must not hibernate")
	}
	if !p.canHibernate(a, now.Add(3*time.Hour), 2*time.Hour) {
		t.Fatal("after the job's time: hibernates")
	}
	// The transcript changes (the job deleted by rewriting it here): read again.
	_ = os.WriteFile(path, []byte("{}\n"), 0o644)
	future := time.Unix(0, 0).Add(time.Hour)
	_ = os.Chtimes(path, future, future)
	if !p.canHibernate(a, now, 2*time.Hour) {
		t.Fatal("no job left: hibernates")
	}
}

// The jobs still due go to the next process in a file, exactly; a resumed
// conversation gets the note as its first message.
func TestCarryTasks(t *testing.T) {
	p := testPanel(t)
	now := time.Now()
	a := agent{ID: "a1", Profile: "personal", Session: "conv-2"}
	if p.carryTasks(a, now, tasksNote) != "" {
		t.Fatal("no transcript: nothing to carry")
	}
	prompt := "Velvet / Reddit: post comment 3 with the text of 'comentarios.md'"
	writeCron(t, p.d.Paths.Home, "conv-2", "47 10 16 12 *", prompt, now.Add(2*time.Hour))
	note := p.carryTasks(a, now, tasksNote)
	file := filepath.Join(p.d.Paths.State, "_handoff", "a1.tasks.json")
	if !strings.Contains(note, "Read "+file+" and recreate each one with CronCreate") {
		t.Fatalf("note names the file: %q", note)
	}
	var got []history.Task
	b, _ := os.ReadFile(file)
	if err := json.Unmarshal(b, &got); err != nil || len(got) != 1 || got[0].Prompt != prompt || got[0].Cron != "47 10 16 12 *" || got[0].Recurring {
		t.Fatalf("the job, exactly (%v):\n%s", err, b)
	}
	cmd := p.withTasks([]string{"/bin/zsh", "-l", "-i", "-c", "exec claude '--resume' 'conv-2'"}, a)
	if want := "exec claude '--resume' 'conv-2' " + shellQuote(strings.ReplaceAll(resumeTasksNote, "{file}", file)); cmd[4] != want {
		t.Fatalf("resume line with the note:\n%s\nwant\n%s", cmd[4], want)
	}
	// Its time passes: nothing is carried and the old file goes.
	if p.carryTasks(a, now.Add(3*time.Hour), tasksNote) != "" {
		t.Fatal("past one-shot: nothing to carry")
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("the file of an earlier carry is removed")
	}
	cmd = p.withTasks([]string{"sh", "-c", "exec opencode --session x"}, agent{ID: "a2", Profile: "opencode", Session: "x"})
	if cmd[2] != "exec opencode --session x" {
		t.Fatalf("other programs: unchanged: %q", cmd[2])
	}
}
