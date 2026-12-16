package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Marcone-Santos1/argus/internal/history"
)

// ---------- scheduled tasks: they live in the process, Argus carries them ----------
//
// Claude Code keeps CronCreate jobs only in the process that made them. So a
// session that scheduled something (posts for the afternoon, a check every
// hour) lost it at each handoff, and hibernation closed the process with the
// jobs still due, without a word. Argus reads the jobs still due from the
// transcript: it does not hibernate a session that has some, and hands them
// to the next process when it closes one itself (C, handoff_at, R, a, waking).

// tasksNote goes into the first message of the process that continues a
// session with jobs still due.
const tasksNote = "This session's scheduled tasks (CronCreate jobs live only in the process that created them) ended with the previous process. Read {file} and recreate each one with CronCreate exactly as listed there (same cron, recurring and prompt), once each, before anything else: this is part of picking the session up, not a new task. Skip a one-shot whose time has passed. If the handoff lists them too, do not create them twice."

// resumeTasksNote is the whole first message of a resumed conversation (R,
// a, waking), which otherwise starts with none.
const resumeTasksNote = tasksNote + " Then say in one line what you recreated and wait for my next message."

// taskRead is a transcript's jobs as last read, valid while its size and
// time stay the same.
type taskRead struct {
	size  int64
	mod   time.Time
	tasks []history.Task
}

// pendingTasks are the jobs a session's conversation scheduled that are
// still due. The transcript is read again only when it changed.
func (p *Panel) pendingTasks(a agent, now time.Time) []history.Task {
	path := p.transcriptOf(a) // "" for other programs
	if path == "" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil
	}
	r, ok := p.taskReads[path]
	if !ok || r.size != fi.Size() || !r.mod.Equal(fi.ModTime()) {
		r = taskRead{size: fi.Size(), mod: fi.ModTime(), tasks: history.Tasks(path)}
		p.taskReads[path] = r
	}
	return history.Due(r.tasks, now)
}

// carryTasks writes the session's jobs still due for the next process and
// returns note pointing at them ("" when there are none).
func (p *Panel) carryTasks(a agent, now time.Time, note string) string {
	file := filepath.Join(p.d.Paths.State, "_handoff", a.ID+".tasks.json")
	ts := p.pendingTasks(a, now)
	if len(ts) == 0 {
		_ = os.Remove(file)
		return ""
	}
	b, err := json.MarshalIndent(ts, "", "  ")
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
