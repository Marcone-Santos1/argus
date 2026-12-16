package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// taskLines builds transcript lines the way Claude Code 2.1.34x writes a
// CronCreate or CronDelete call and its result.
type taskLines struct {
	now   time.Time
	lines []string
}

func (b *taskLines) add(v map[string]any) {
	s, _ := json.Marshal(v)
	b.lines = append(b.lines, string(s))
}

func (b *taskLines) create(ago time.Duration, use, id, cron, prompt string, recurring bool, next time.Time, isErr bool) {
	ts := b.now.Add(-ago).UTC().Format(time.RFC3339Nano)
	b.add(map[string]any{"type": "assistant", "timestamp": ts, "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": use, "name": "CronCreate",
			"input": map[string]any{"cron": cron, "prompt": prompt, "recurring": recurring}}}}})
	res := map[string]any{"id": id, "humanSchedule": cron, "recurring": recurring, "durable": false}
	if !next.IsZero() {
		res["nextFireAt"] = next.UnixMilli()
	}
	if isErr {
		res = map[string]any{}
	}
	b.add(map[string]any{"type": "user", "timestamp": ts, "toolUseResult": res, "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": use, "is_error": isErr, "content": "Scheduled task " + id}}}})
}

func (b *taskLines) remove(use, id string) {
	b.add(map[string]any{"type": "assistant", "timestamp": b.now.UTC().Format(time.RFC3339Nano), "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": use, "name": "CronDelete", "input": map[string]any{"id": id}}}}})
	b.add(map[string]any{"type": "user", "toolUseResult": map[string]any{"id": id}, "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": use, "content": "Cancelled job " + id + "."}}}})
}

func TestPendingTasks(t *testing.T) {
	now := time.Now()
	b := &taskLines{now: now}
	later, earlier := now.Add(3*time.Hour), now.Add(-time.Hour)
	b.create(5*time.Hour, "u1", "a1", "47 10 16 12 *", "post comment 3", false, later, false)
	b.create(5*time.Hour, "u2", "a2", "7 8 16 12 *", "already ran", false, earlier, false)
	b.create(40*24*time.Hour, "u3", "a3", "7 * * * *", "expired hourly", true, later, false)
	b.create(24*time.Hour, "u4", "a4", "13 9 * * *", "daily check", true, later, false)
	b.create(4*time.Hour, "u5", "a5", "43 13 16 12 *", "cancelled", false, later, false)
	b.remove("u6", "a5")
	b.create(4*time.Hour, "u7", "", "bad", "rejected", false, time.Time{}, true)
	b.lines = append(b.lines, `{"type":"user","message":{"content":"`+strings.Repeat("x", taskLineMax+10)+`"}}`)
	// A later conversation recreates the one-shot it was handed: one job.
	b.create(time.Hour, "u8", "b1", "47 10 16 12 *", "post comment 3", false, later, false)
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(b.lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := PendingTasks(path, now)
	if len(got) != 2 || got[0].Prompt != "post comment 3" || got[1].Prompt != "daily check" {
		t.Fatalf("the future one-shot (once) and the recent recurring job, in order: %+v", got)
	}
	if got[0].Recurring || !got[0].Next.Equal(later.Truncate(time.Millisecond)) || got[0].Cron != "47 10 16 12 *" {
		t.Fatalf("one-shot kept exactly: %+v", got[0])
	}
	if !got[1].Recurring || got[1].Created.Before(now.Add(-25*time.Hour)) {
		t.Fatalf("recurring, with its creation time: %+v", got[1])
	}

	// Deleting the recreated copy deletes the job.
	b.remove("u9", "b1")
	_ = os.WriteFile(path, []byte(strings.Join(b.lines, "\n")+"\n"), 0o644)
	if got := PendingTasks(path, now); len(got) != 1 || got[0].Prompt != "daily check" {
		t.Fatalf("after CronDelete of the copy: %+v", got)
	}
	if PendingTasks(filepath.Join(t.TempDir(), "none.jsonl"), now) != nil || PendingTasks("", now) != nil {
		t.Fatal("no transcript, no tasks")
	}
}
