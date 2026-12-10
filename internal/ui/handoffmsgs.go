package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Marcone-Santos1/argus/internal/config"
	"github.com/Marcone-Santos1/argus/internal/history"
)

// A handoff is a summary written by the model, and each one is written from
// the one before: in a chain of them, what the user said about where they
// are, what they cannot do now and the rules they gave fades out (on
// 2026-12-10 "I'm at work, no PC" became a parenthesis, then nothing, and
// the next conversation woke the PC up). So Argus also hands over the user's
// own words, copied from the transcripts: those of the conversation ending
// now plus the ones carried from earlier handoffs of the same session,
// within handoff_messages hours.
const (
	msgPerMessage = 1200  // runes kept of each message
	msgTotal      = 12000 // runes kept in all (~3-4k tokens), newest first
)

// messagesNote goes after handoff_resume when there are messages to read.
const messagesNote = "Then read {file}: the user's own recent messages in this session, which Argus copies because a handoff loses details such as where the user is, what they cannot do now and rules they gave. Where they and the handoff disagree, the latest message wins."

// messagesFiles are the carried messages (JSON, for the next handoff) and
// the page the new conversation reads.
func (p *Panel) messagesFiles(id string) (data, page string) {
	dir := filepath.Join(p.d.Paths.State, "_handoff")
	return filepath.Join(dir, id+".messages.json"), filepath.Join(dir, id+".messages.md")
}

// carryMessages gathers the user's messages for the conversation that
// continues a session and returns the page to read ("" when there are none).
func (p *Panel) carryMessages(a agent, prof config.Profile, now time.Time) string {
	data, page := p.messagesFiles(a.ID)
	hours := p.d.Config.HandoffMessages
	if hours <= 0 {
		_ = os.Remove(data)
		_ = os.Remove(page)
		return ""
	}
	since := now.Add(-time.Duration(hours) * time.Hour)
	var ms []history.Message
	if b, err := os.ReadFile(data); err == nil {
		_ = json.Unmarshal(b, &ms)
	}
	projects := filepath.Join(prof.ClaudeConfigDir(p.d.Paths.Home), "projects")
	if path := history.TranscriptPath(projects, a.Session); path != "" {
		ms = append(ms, history.UserMessages(path, since, p.argusPrompts())...)
	}
	ms = history.KeepMessages(ms, since, msgPerMessage, msgTotal)
	if len(ms) == 0 {
		_ = os.Remove(data)
		_ = os.Remove(page)
		return ""
	}
	_ = os.MkdirAll(filepath.Dir(data), 0o755)
	b, err := json.Marshal(ms)
	if err != nil || writeFile(data, b) != nil || writeFile(page, []byte(messagesPage(ms, hours, now))) != nil {
		return ""
	}
	return page
}

// argusPrompts are the starts of the prompts Argus types or starts a
// conversation with: the text of each template before its first
// placeholder, so they do not pass for the user's.
func (p *Panel) argusPrompts() []string {
	var out []string
	for _, t := range []string{p.d.Config.HandoffPrompt, p.d.Config.HandoffResume} {
		if i := strings.IndexByte(t, '{'); i >= 0 {
			t = t[:i]
		}
		if t = strings.TrimSpace(t); len(t) >= 12 {
			out = append(out, t)
		}
	}
	return out
}

// messagesPage is what the new conversation reads.
func messagesPage(ms []history.Message, hours int, now time.Time) string {
	var b strings.Builder
	b.WriteString("# The user's own messages\n\n")
	fmt.Fprintf(&b, "Argus copied these from this session's conversations of the last %d h, oldest first, as the user wrote them (long ones are cut). A handoff is a summary and loses details: read these for where the user is, what they cannot do right now and the rules they gave. Their situation may have changed since a message: the latest one wins. Now: %s (local time).\n", hours, now.Format("2006-01-02 15:04"))
	for _, m := range ms {
		fmt.Fprintf(&b, "\n## %s", m.At.Local().Format("2006-01-02 15:04"))
		if m.Answer {
			b.WriteString(" · answers to your questions")
		}
		b.WriteString("\n\n")
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	return b.String()
}

// writeFile writes through a temporary file, so a reader never sees half.
func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
