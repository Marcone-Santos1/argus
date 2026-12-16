package ui

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Marcone-Santos1/argus/internal/history"
)

// ---------- jobs that live in the process: Argus carries them ----------
//
// Claude Code keeps a conversation's CronCreate jobs, its /loop's next
// wakeup (ScheduleWakeup) and its Monitor watches only in the process that
// started them. So a session that scheduled something (posts for the
// afternoon, a check every hour) or was watching something (a CI run, a
// log) lost it at each handoff, and hibernation would close the process
// with the jobs still due, without a word. Argus reads them from the
// transcript: it does not hibernate a session that has some, and hands them
// to the next process when it closes one itself (C, handoff_at, R, a,
// waking).

// tasksNote goes into the first message of the process that continues a
// session with jobs still live.
const tasksNote = "Some of this session's work lived only in the previous process and ended with it: scheduled tasks (CronCreate), the next wakeup of a /loop (ScheduleWakeup) and Monitor watches. Before anything else, read {file} and recreate each item listed there, once: this is part of picking the session up, not a new task. cron_jobs: call CronCreate exactly as listed (same cron, recurring and prompt), and skip a one-shot whose time has passed. wakeup: call ScheduleWakeup with its input as listed. monitors: call Monitor with each input as listed. The delay and the timeouts were counted when Argus wrote the file, seconds before this message. If the handoff lists them too, do not create them twice."

// resumeTasksNote is the whole first message of a resumed conversation (R,
// a, waking), which otherwise starts with none.
const resumeTasksNote = tasksNote + " Then say in one line what you recreated and wait for my next message."

// taskRead is a transcript's jobs as last read, valid while its size and
// time stay the same.
type taskRead struct {
	size int64
	mod  time.Time
	jobs history.Jobs
}

// pendingJobs is what a session's conversation left in its process that is
// still live. The transcript is read again only when it changed.
func (p *Panel) pendingJobs(a agent, now time.Time) history.Jobs {
	path := p.transcriptOf(a) // "" for other programs
	if path == "" {
		return history.Jobs{}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return history.Jobs{}
	}
	r, ok := p.taskReads[path]
	if !ok || r.size != fi.Size() || !r.mod.Equal(fi.ModTime()) {
		r = taskRead{size: fi.Size(), mod: fi.ModTime(), jobs: history.ReadJobs(path)}
		p.taskReads[path] = r
	}
	return r.jobs.Due(now)
}

// carried is the file the next process reads. The wakeup and the monitors
// are the tool's own input, with the time left counted now.
type carried struct {
	CronJobs []history.Task   `json:"cron_jobs,omitempty"`
	Wakeup   *carriedWakeup   `json:"wakeup,omitempty"`
	Monitors []carriedMonitor `json:"monitors,omitempty"`
}

type carriedWakeup struct {
	Input struct {
		DelaySeconds int    `json:"delaySeconds"`
		Prompt       string `json:"prompt"`
		Reason       string `json:"reason"`
		Noop         bool   `json:"noop"`
	} `json:"input"`
	FireAt time.Time `json:"fire_at"`
}

type carriedMonitor struct {
	Input struct {
		Command     string          `json:"command,omitempty"`
		WS          json.RawMessage `json:"ws,omitempty"`
		Description string          `json:"description"`
		TimeoutMs   int64           `json:"timeout_ms"`
	} `json:"input"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// ScheduleWakeup takes a delay from 60 s to an hour; Monitor a timeout from
// 1 s to an hour.
const (
	wakeMin, wakeMax = 60, 3600
	monitorMaxMs     = 3600_000
)

// carryOf is the file's content for what is live at now.
func carryOf(j history.Jobs, now time.Time) carried {
	c := carried{CronJobs: j.Cron}
	if w := j.Wakeup; w != nil {
		cw := &carriedWakeup{FireAt: w.At}
		cw.Input.Prompt, cw.Input.Reason, cw.Input.Noop = w.Prompt, w.Reason, w.Noop
		cw.Input.DelaySeconds = min(max(int(math.Ceil(w.At.Sub(now).Seconds())), wakeMin), wakeMax)
		c.Wakeup = cw
	}
	for _, m := range j.Monitors {
		var cm carriedMonitor
		cm.Input.Command, cm.Input.WS, cm.Input.Description = m.Command, m.WS, m.Description
		left := m.Timeout
		if !m.Persistent {
			cm.ExpiresAt = m.Expires()
			left = cm.ExpiresAt.Sub(now)
		}
		cm.Input.TimeoutMs = min(max(int64(math.Ceil(left.Seconds()))*1000, 1000), monitorMaxMs)
		c.Monitors = append(c.Monitors, cm)
	}
	return c
}

// carryJSON is the file's text. Prompts and commands stay as typed: Go
// would write <, > and & as \u003c, \u003e and \u0026, and the next
// conversation would recreate "<<autonomous-loop-dynamic>>" or a command
// with && that way.
func carryJSON(c carried) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(c)
	return buf.Bytes(), err
}

// carryTasks writes what the session's process holds and is still live
// for the next process, and returns note pointing at it ("" when there is
// nothing).
func (p *Panel) carryTasks(a agent, now time.Time, note string) string {
	file := filepath.Join(p.d.Paths.State, "_handoff", a.ID+".tasks.json")
	j := p.pendingJobs(a, now)
	if j.Empty() {
		_ = os.Remove(file)
		return ""
	}
	b, err := carryJSON(carryOf(j, now))
	_ = os.MkdirAll(filepath.Dir(file), 0o755)
	if err != nil || writeFile(file, b) != nil {
		return ""
	}
	return strings.ReplaceAll(note, "{file}", file)
}

// withTasks adds a resumed conversation's first message to its command line
// when it has jobs to recreate. a is the session as it was, with the profile
// whose transcript holds the jobs.
func (p *Panel) withTasks(cmd []string, a agent) []string {
	if note := p.carryTasks(a, time.Now(), resumeTasksNote); note != "" {
		cmd[len(cmd)-1] += " " + shellQuote(note)
	}
	return cmd
}
