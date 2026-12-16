package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// ---------- what lives only in a Claude Code process ----------
//
// Claude Code keeps some of a conversation's work only in the process that
// started it: CronCreate jobs (their "durable" does nothing), the next
// wakeup a /loop asked for with ScheduleWakeup, and Monitor watches. So
// whatever closes that process drops them: a handoff, a hibernation, R or
// a. On 2026-12-16 a session's three Reddit posts for the afternoon had to
// be scheduled again after each handoff. These are read from the transcript
// so Argus can hand them to the next process.

// Task is a job a Claude Code conversation scheduled with CronCreate.
type Task struct {
	Cron      string    `json:"cron"`
	Recurring bool      `json:"recurring"`
	Prompt    string    `json:"prompt"`
	Created   time.Time `json:"created"`
	Next      time.Time `json:"next_run,omitzero"` // a one-shot's run time
}

// Wakeup is the next turn a conversation asked for with ScheduleWakeup (a
// /loop without an interval, or an alarm in case a notice does not come).
// A new call replaces it; it ends when it fires or with ScheduleWakeup's
// stop.
type Wakeup struct {
	Prompt, Reason string
	Noop           bool
	At             time.Time // when it fires
}

// Monitor is a watch started with the Monitor tool: a command (or a
// WebSocket) whose output lines come in as events. It ends when its command
// exits, with TaskStop, or at its timeout.
type Monitor struct {
	TaskID      string
	Command     string
	WS          json.RawMessage // a WebSocket source instead of a command
	Description string
	Started     time.Time
	Timeout     time.Duration
	Persistent  bool
}

// Expires is when the monitor is killed (zero for a persistent one).
func (m Monitor) Expires() time.Time {
	if m.Persistent {
		return time.Time{}
	}
	return m.Started.Add(m.Timeout)
}

// Jobs is what a conversation left that lives only in its process.
type Jobs struct {
	Cron     []Task
	Wakeup   *Wakeup
	Monitors []Monitor
}

// Empty: nothing would be lost with the process.
func (j Jobs) Empty() bool { return len(j.Cron) == 0 && j.Wakeup == nil && len(j.Monitors) == 0 }

// taskLife: Claude Code deletes a recurring job 30 days after creating it.
const taskLife = 30 * 24 * time.Hour

// wakeGrace: a wakeup whose time passed less than this ago still counts.
// The process closed before it fired (a turn was running, as during a
// handoff, or the process died), and the loop goes on in the next one.
// Later than that, the loop is taken as over.
const wakeGrace = time.Hour

// defaultMonitorTimeout is the Monitor tool's default.
const defaultMonitorTimeout = 5 * time.Minute

// taskLineMax: the lines read here are small; a longer one (an image, a big
// tool output) is skipped unread.
const taskLineMax = 1 << 20

var (
	toolUseIDRe = regexp.MustCompile(`"tool_use_id":"([^"]+)"`)
	taskIDRe    = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
)

// PendingTasks is the CronCreate jobs of a transcript still due at now.
func PendingTasks(path string, now time.Time) []Task { return Due(ReadJobs(path).Cron, now) }

// Tasks is the CronCreate jobs of a transcript not deleted.
func Tasks(path string) []Task { return ReadJobs(path).Cron }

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

// Due keeps what is still live at now: the jobs still to run, a wakeup not
// long past and the monitors not expired.
func (j Jobs) Due(now time.Time) Jobs {
	out := Jobs{Cron: Due(j.Cron, now)}
	if w := j.Wakeup; w != nil && now.Sub(w.At) < wakeGrace {
		out.Wakeup = w
	}
	for _, m := range j.Monitors {
		if m.Persistent || now.Before(m.Expires()) {
			out.Monitors = append(out.Monitors, m)
		}
	}
	return out
}

// ReadJobs reads a transcript's CronCreate, CronDelete, ScheduleWakeup,
// Monitor and TaskStop calls, the wakeups that fired and the monitors that
// ended, and returns what is left: the jobs not deleted, in the order they
// were first made (the same job made again, as a conversation does when it
// recreates the ones it was handed, counts once with its latest copy, and
// deleting any copy deletes it), the last wakeup not fired or stopped, and
// the monitors not ended. Times are not checked here: see Jobs.Due.
func ReadJobs(path string) Jobs {
	if path == "" {
		return Jobs{}
	}
	f, err := os.Open(path)
	if err != nil {
		return Jobs{}
	}
	defer f.Close()
	s := jobScan{calls: map[string]jobCall{}, keyOf: map[string]string{}, jobs: map[string]Task{}, monitors: map[string]Monitor{}}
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
			s.line(line)
		}
		line, long = line[:0], false
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return Jobs{}
			}
			break
		}
	}
	return s.result()
}

// jobCall is a call waiting for its result.
type jobCall struct {
	name string
	task Task
	wake Wakeup
	mon  Monitor
}

type jobScan struct {
	calls    map[string]jobCall // tool_use id -> the call, until its result
	keyOf    map[string]string  // cron job id -> key
	jobs     map[string]Task    // key -> job
	order    []string
	wakeup   *Wakeup
	monitors map[string]Monitor // task id -> monitor
	monOrder []string
}

func (s *jobScan) result() Jobs {
	out := Jobs{Wakeup: s.wakeup}
	listed := map[string]bool{}
	for _, k := range s.order {
		if t, ok := s.jobs[k]; ok && !listed[k] {
			listed[k] = true
			out.Cron = append(out.Cron, t)
		}
	}
	for _, id := range s.monOrder { // a task id is never reused
		if m, ok := s.monitors[id]; ok {
			out.Monitors = append(out.Monitors, m)
		}
	}
	return out
}

// jobTools are the calls read here; a cheap test before parsing a line.
var jobTools = [][]byte{[]byte(`"Cron`), []byte(`"ScheduleWakeup"`), []byte(`"Monitor"`), []byte(`"TaskStop"`)}

// line applies one transcript line. The tests on the raw line are cheap and
// only pick candidates: quoted keys and values inside a string (a command,
// a tool's output) are escaped there, and the line's type is checked after.
func (s *jobScan) line(line []byte) {
	switch {
	case bytes.Contains(line, []byte(`"toolUseResult"`)):
		s.toolResult(line)
	case bytes.Contains(line, []byte(`"tool_use"`)) && containsAny(line, jobTools):
		s.toolCalls(line)
	case bytes.Contains(line, []byte(`<task-notification>`)):
		s.notification(line)
	case bytes.Contains(line, []byte(`"scheduled_task_fire"`)):
		if gjson.GetBytes(line, "type").String() == "system" &&
			strings.Contains(gjson.GetBytes(line, "content").String(), "/loop wakeup") {
			s.wakeup = nil
		}
	}
}

func containsAny(b []byte, subs [][]byte) bool {
	for _, s := range subs {
		if bytes.Contains(b, s) {
			return true
		}
	}
	return false
}

// toolCalls reads an assistant turn's calls.
func (s *jobScan) toolCalls(line []byte) {
	if gjson.GetBytes(line, "type").String() != "assistant" {
		return
	}
	at := gjson.GetBytes(line, "timestamp").Time().Local()
	gjson.GetBytes(line, "message.content").ForEach(func(_, c gjson.Result) bool {
		if c.Get("type").String() != "tool_use" {
			return true
		}
		in, id, name := c.Get("input"), c.Get("id").String(), c.Get("name").String()
		switch name {
		case "CronCreate":
			rec := in.Get("recurring")
			s.calls[id] = jobCall{name: name, task: Task{
				Cron: in.Get("cron").String(), Prompt: in.Get("prompt").String(),
				Recurring: !rec.Exists() || rec.Bool(), Created: at,
			}}
		case "CronDelete":
			if k, ok := s.keyOf[in.Get("id").String()]; ok {
				delete(s.jobs, k)
			}
		case "ScheduleWakeup":
			s.calls[id] = jobCall{name: name, wake: Wakeup{
				Prompt: in.Get("prompt").String(), Reason: in.Get("reason").String(), Noop: in.Get("noop").Bool(),
			}}
		case "Monitor":
			m := Monitor{Command: in.Get("command").String(), Description: in.Get("description").String()}
			if ws := in.Get("ws"); ws.IsObject() {
				m.WS = json.RawMessage(ws.Raw)
			}
			s.calls[id] = jobCall{name: name, mon: m}
		case "TaskStop":
			task := in.Get("task_id").String()
			if task == "" {
				task = in.Get("shell_id").String()
			}
			delete(s.monitors, task)
		}
		return true
	})
}

// toolResult applies the result of a call read before: the job's id and
// run time, the wakeup's time, the monitor's task id and timeout.
func (s *jobScan) toolResult(line []byte) {
	m := toolUseIDRe.FindSubmatch(line)
	if m == nil {
		return
	}
	c, ok := s.calls[string(m[1])]
	if !ok {
		return
	}
	delete(s.calls, string(m[1]))
	if gjson.GetBytes(line, `message.content.#(type=="tool_result").is_error`).Bool() {
		return
	}
	res := gjson.GetBytes(line, "toolUseResult")
	switch c.name {
	case "CronCreate":
		t := c.task
		id := res.Get("id").String()
		if id == "" {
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
		s.order = append(s.order, k) // repeats are skipped when listing
		s.jobs[k] = t
		s.keyOf[id] = k
	case "ScheduleWakeup":
		if n := res.Get("scheduledFor").Int(); n > 0 && !res.Get("stopped").Bool() {
			w := c.wake
			w.At = time.UnixMilli(n)
			s.wakeup = &w
		} else {
			s.wakeup = nil // stop cancels the pending one
		}
	case "Monitor":
		mon := c.mon
		mon.TaskID = res.Get("taskId").String()
		if mon.TaskID == "" {
			return
		}
		mon.Started = gjson.GetBytes(line, "timestamp").Time().Local()
		mon.Timeout = time.Duration(res.Get("timeoutMs").Int()) * time.Millisecond
		if mon.Timeout <= 0 {
			mon.Timeout = defaultMonitorTimeout
		}
		mon.Persistent = res.Get("persistent").Bool()
		s.monitors[mon.TaskID] = mon
		s.monOrder = append(s.monOrder, mon.TaskID)
	}
}

// notification reads a background task's notice: one with a status
// (completed, failed, stopped, also the ones a resumed conversation gets
// for tasks of the process before) or a monitor's expiry ends the monitor;
// its other events do not.
func (s *jobScan) notification(line []byte) {
	var text string
	switch gjson.GetBytes(line, "type").String() {
	case "queue-operation":
		text = gjson.GetBytes(line, "content").String()
	case "user":
		if c := gjson.GetBytes(line, "message.content"); c.Type == gjson.String {
			text = c.String()
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(text), "<task-notification>") {
		return
	}
	if !strings.Contains(text, "<status>") && !strings.Contains(text, "[Monitor expired") {
		return
	}
	for _, m := range taskIDRe.FindAllStringSubmatch(text, -1) {
		delete(s.monitors, m[1])
	}
}
