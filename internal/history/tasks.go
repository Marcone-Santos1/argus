package history

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"regexp"
	"time"

	"github.com/tidwall/gjson"
)

// Task is a job a Claude Code conversation scheduled with CronCreate. Claude
// Code keeps these jobs only in the process that created them (CronCreate's
// "durable" does nothing), so whatever closes that process drops them: a
// handoff, a hibernation, R or a. On 2026-12-16 a session's three Reddit
// posts for the afternoon had to be scheduled again after each handoff.
type Task struct {
	Cron      string    `json:"cron"`
	Recurring bool      `json:"recurring"`
	Prompt    string    `json:"prompt"`
	Created   time.Time `json:"created"`
	Next      time.Time `json:"next_run,omitzero"` // a one-shot's run time
}

// taskLife: Claude Code deletes a recurring job 30 days after creating it.
const taskLife = 30 * 24 * time.Hour

// taskLineMax: lines that create or delete a job, or carry its result, are
// small; a longer one (an image, a big tool output) is skipped unread.
const taskLineMax = 1 << 20

var toolUseIDRe = regexp.MustCompile(`"tool_use_id":"([^"]+)"`)

// PendingTasks is the jobs of a transcript still due at now.
func PendingTasks(path string, now time.Time) []Task { return Due(Tasks(path), now) }

// Due keeps the jobs still to run at now: a one-shot whose time has not
// come, a recurring job younger than 30 days.
func Due(ts []Task, now time.Time) []Task {
	var out []Task
	for _, t := range ts {
		if t.Recurring && now.Sub(t.Created) < taskLife || !t.Recurring && t.Next.After(now) {
			out = append(out, t)
		}
	}
	return out
}

// Tasks reads a transcript's CronCreate and CronDelete calls and returns
// the jobs not deleted, in the order they were first made. The same job made
// again (same cron, kind and prompt, as a conversation does when it
// recreates the ones it was handed) counts once, with its latest copy, and
// deleting any copy deletes it.
func Tasks(path string) []Task {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	calls := map[string]Task{}   // tool_use id -> the CronCreate it asked for
	keyOf := map[string]string{} // job id -> key
	jobs := map[string]Task{}    // key -> job
	var order []string
	r := bufio.NewReaderSize(f, 64<<10)
	var line []byte
	long := false
	for {
		chunk, err := r.ReadSlice('\n')
		if !long && len(line)+len(chunk) <= taskLineMax {
			line = append(line, chunk...)
		} else {
			long = true
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if !long {
			taskLine(line, calls, keyOf, jobs, &order)
		}
		line, long = line[:0], false
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return nil
			}
			break
		}
	}
	var out []Task
	listed := map[string]bool{}
	for _, k := range order {
		if t, ok := jobs[k]; ok && !listed[k] {
			listed[k] = true
			out = append(out, t)
		}
	}
	return out
}

// taskLine applies one transcript line: a CronCreate or CronDelete call, or
// the result of a CronCreate (the job's id and run time).
func taskLine(line []byte, calls map[string]Task, keyOf map[string]string, jobs map[string]Task, order *[]string) {
	switch {
	case bytes.Contains(line, []byte(`"tool_use"`)) && bytes.Contains(line, []byte(`"Cron`)):
		at := gjson.GetBytes(line, "timestamp").Time().Local()
		gjson.GetBytes(line, "message.content").ForEach(func(_, c gjson.Result) bool {
			if c.Get("type").String() != "tool_use" {
				return true
			}
			in := c.Get("input")
			switch c.Get("name").String() {
			case "CronCreate":
				rec := in.Get("recurring")
				calls[c.Get("id").String()] = Task{
					Cron: in.Get("cron").String(), Prompt: in.Get("prompt").String(),
					Recurring: !rec.Exists() || rec.Bool(), Created: at,
				}
			case "CronDelete":
				if k, ok := keyOf[in.Get("id").String()]; ok {
					delete(jobs, k)
				}
			}
			return true
		})
	case bytes.Contains(line, []byte(`"toolUseResult"`)):
		m := toolUseIDRe.FindSubmatch(line)
		if m == nil {
			return
		}
		t, ok := calls[string(m[1])]
		if !ok {
			return
		}
		delete(calls, string(m[1]))
		res := gjson.GetBytes(line, "toolUseResult")
		id := res.Get("id").String()
		if id == "" || gjson.GetBytes(line, `message.content.#(type=="tool_result").is_error`).Bool() {
			return
		}
		if rec := res.Get("recurring"); rec.Exists() {
			t.Recurring = rec.Bool()
		}
		if n := res.Get("nextFireAt").Int(); n > 0 {
			t.Next = time.UnixMilli(n)
		}
		k := t.Cron + "\x00" + t.Prompt
		if t.Recurring {
			k += "\x00r"
		}
		*order = append(*order, k) // repeats are skipped when listing
		jobs[k] = t
		keyOf[id] = k
	}
}
