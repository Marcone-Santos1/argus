package history

import (
	"bytes"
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

// add writes one line like Claude Code (Node), which keeps <, > and &.
func (b *taskLines) add(v map[string]any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	b.lines = append(b.lines, strings.TrimSuffix(buf.String(), "\n"))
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

// call and result write a tool call and its result as Claude Code 2.1.34x
// does.
func (b *taskLines) call(ago time.Duration, use, name string, input map[string]any) {
	b.add(map[string]any{"type": "assistant", "timestamp": b.now.Add(-ago).UTC().Format(time.RFC3339Nano), "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": use, "name": name, "input": input}}}})
}

func (b *taskLines) result(ago time.Duration, use string, res map[string]any, isErr bool) {
	b.add(map[string]any{"type": "user", "timestamp": b.now.Add(-ago).UTC().Format(time.RFC3339Nano), "toolUseResult": res, "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": use, "is_error": isErr, "content": "ok"}}}})
}

func (b *taskLines) wakeup(ago time.Duration, use, prompt string, at time.Time) {
	b.call(ago, use, "ScheduleWakeup", map[string]any{"delaySeconds": 1200, "prompt": prompt, "reason": "fallback", "noop": false})
	b.result(ago, use, map[string]any{"scheduledFor": at.UnixMilli(), "clampedDelaySeconds": 1200, "wasClamped": false}, false)
}

func (b *taskLines) monitor(ago time.Duration, use, task string, input map[string]any, timeout time.Duration) {
	b.call(ago, use, "Monitor", input)
	b.result(ago, use, map[string]any{"taskId": task, "timeoutMs": timeout.Milliseconds(), "persistent": false}, false)
}

// notify writes a background task's notice the way it is queued.
func (b *taskLines) notify(body string) {
	b.add(map[string]any{"type": "queue-operation", "operation": "enqueue", "timestamp": b.now.UTC().Format(time.RFC3339Nano),
		"content": "<task-notification>\n" + body + "\n</task-notification>"})
}

func (b *taskLines) write(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(b.lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A /loop's wakeup is pending from its call until it fires, is replaced or
// stopped; one whose time passed long ago no longer counts.
func TestWakeup(t *testing.T) {
	now := time.Now()
	b := &taskLines{now: now}
	b.wakeup(2*time.Hour, "w1", "loop A", now.Add(-100*time.Minute))
	b.add(map[string]any{"type": "system", "subtype": "scheduled_task_fire", "content": "Claude resuming /loop wakeup (Dec 16 9:20am)"})
	if j := ReadJobs(b.write(t)); j.Wakeup != nil {
		t.Fatalf("fired: none pending: %+v", j.Wakeup)
	}
	b.wakeup(time.Hour, "w2", "loop A", now.Add(20*time.Minute))
	// A command's output quoting a fire is not one.
	b.result(50*time.Minute, "x1", map[string]any{"stdout": `{"type":"system","subtype":"scheduled_task_fire","content":"Claude resuming /loop wakeup"}`}, false)
	j := ReadJobs(b.write(t))
	if j.Wakeup == nil || j.Wakeup.Prompt != "loop A" || j.Wakeup.Reason != "fallback" || !j.Wakeup.At.Equal(now.Add(20*time.Minute).Truncate(time.Millisecond)) {
		t.Fatalf("the latest wakeup: %+v", j.Wakeup)
	}
	if j.Due(now.Add(30*time.Minute)).Wakeup == nil {
		t.Fatal("10 min past its time (the process closed first): still carried")
	}
	if j.Due(now.Add(2*time.Hour)).Wakeup != nil || j.Due(now.Add(2*time.Hour)).Empty() != true {
		t.Fatal("long past: the loop is over")
	}
	b.call(40*time.Minute, "w3", "ScheduleWakeup", map[string]any{"stop": true})
	b.result(40*time.Minute, "w3", map[string]any{"scheduledFor": 0, "stopped": true, "cancelledWakeups": 1}, false)
	if j := ReadJobs(b.write(t)); j.Wakeup != nil {
		t.Fatalf("stopped: none pending: %+v", j.Wakeup)
	}
}

// A monitor is live from its start until its command ends, TaskStop, its
// expiry notice or its timeout.
func TestMonitors(t *testing.T) {
	now := time.Now()
	b := &taskLines{now: now}
	cmd := func(c string) map[string]any { return map[string]any{"command": c, "description": c, "timeout_ms": 1} }
	b.monitor(10*time.Minute, "m1", "t1", cmd("tail -f app.log | grep --line-buffered ERROR"), 30*time.Minute)
	b.monitor(40*time.Minute, "m2", "t2", cmd("timed out"), 30*time.Minute)
	b.monitor(5*time.Minute, "m3", "t3", cmd("ended"), 30*time.Minute)
	b.notify("<task-id>t3</task-id>\n<tool-use-id>m3</tool-use-id>\n<status>completed</status>\n<summary>Monitor \"ended\" stream ended</summary>")
	b.monitor(5*time.Minute, "m4", "t4", cmd("stopped"), 30*time.Minute)
	b.call(4*time.Minute, "s4", "TaskStop", map[string]any{"task_id": "t4"})
	b.monitor(time.Minute, "m5", "t5", map[string]any{"ws": map[string]any{"url": "wss://events.example/stream"}, "description": "deploy events", "timeout_ms": 300000}, 5*time.Minute)
	b.monitor(5*time.Minute, "m6", "t6", cmd("expired"), 30*time.Minute)
	b.notify("<task-id>t6</task-id>\n<summary>Monitor event: \"expired\"</summary>\n<event>[Monitor expired after 10m with no events delivered.]</event>")
	b.monitor(5*time.Minute, "m7", "t7", cmd("with events"), 30*time.Minute)
	b.notify("<task-id>t7</task-id>\n<summary>Monitor event: \"with events\"</summary>\n<event>ERROR boom</event>")
	b.call(5*time.Minute, "m8", "Monitor", cmd("rejected"))
	b.result(5*time.Minute, "m8", map[string]any{}, true)
	// Neither a command's output quoting a notice nor a copy of a call counts.
	b.result(time.Minute, "x1", map[string]any{"stdout": "<task-notification>\n<task-id>t1</task-id>\n<status>completed</status>"}, false)
	b.add(map[string]any{"type": "api-request-blob", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": "m9", "name": "Monitor", "input": cmd("copy")}}}})
	b.result(time.Minute, "m9", map[string]any{"taskId": "t9", "timeoutMs": 300000}, false)
	j := ReadJobs(b.write(t)).Due(now)
	if len(j.Monitors) != 3 || j.Monitors[0].TaskID != "t1" || j.Monitors[1].TaskID != "t5" || j.Monitors[2].TaskID != "t7" {
		t.Fatalf("t1, t5 and t7 live, in order: %+v", j.Monitors)
	}
	m := j.Monitors[0]
	if m.Command != "tail -f app.log | grep --line-buffered ERROR" || m.Timeout != 30*time.Minute ||
		m.Expires().Sub(now.Add(20*time.Minute)).Abs() > time.Millisecond {
		t.Fatalf("the monitor as started: %+v (expires %v)", m, m.Expires())
	}
	if string(j.Monitors[1].WS) != `{"url":"wss://events.example/stream"}` || j.Monitors[1].Command != "" {
		t.Fatalf("a WebSocket monitor keeps its source: %+v", j.Monitors[1])
	}
	if len(ReadJobs(b.write(t)).Due(now.Add(25*time.Minute)).Monitors) != 0 {
		t.Fatal("after their timeouts: none")
	}
}
