package history

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Message is something the user wrote in a Claude conversation: a typed
// prompt, one sent while Claude was working, or answers to its questions.
type Message struct {
	At     time.Time `json:"at"`
	Text   string    `json:"text"`
	Answer bool      `json:"answer,omitempty"` // answers to Claude's questions
}

// Line limits for UserMessages: a transcript reaches tens of MB and a line
// with images several MB, so a long line keeps only its start (type and
// text) and its end (time and origin), and memory stays flat.
const (
	msgHead = 128 << 10
	msgTail = 4 << 10
)

var (
	tsRe     = regexp.MustCompile(`"timestamp":"([^"]+)"`)
	humanRe  = regexp.MustCompile(`"origin":\{"kind":"human"`)
	isMetaRe = regexp.MustCompile(`"isMeta":true`)
)

// UserMessages reads what the user wrote in a Claude Code transcript since
// a time, oldest first. Text that starts with one of skip (prompts a program
// typed, such as Argus's handoff) and internal messages (slash commands,
// "!" commands) are left out.
func UserMessages(path string, since time.Time, skip []string) []Message {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	var out []Message
	head := make([]byte, 0, 64<<10)
	tail := make([]byte, 0, msgTail)
	for {
		head, tail = head[:0], tail[:0]
		long := false
		for {
			chunk, err := r.ReadSlice('\n')
			if len(head) < msgHead {
				n := min(len(chunk), msgHead-len(head))
				head = append(head, chunk[:n]...)
				if n < len(chunk) {
					long = true
					tail = keepTail(tail, chunk[n:])
				}
			} else {
				long = true
				tail = keepTail(tail, chunk)
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return out
			}
			if len(chunk) == 0 && err != nil {
				return out
			}
			break
		}
		if m, ok := parseUserLine(head, tail, long); ok && !m.At.Before(since) && !skipped(m.Text, skip) {
			out = append(out, m)
		}
		if _, err := r.Peek(1); err != nil {
			return out
		}
	}
}

func keepTail(tail, b []byte) []byte {
	tail = append(tail, b...)
	if len(tail) > msgTail {
		tail = append(tail[:0], tail[len(tail)-msgTail:]...)
	}
	return tail
}

// pasteTagRe is how Claude Code (2.1.34x) stores a prompt that arrived as a
// paste, such as the ones Argus types through tmux:
// `<pasted_content id="bf0e">\nSave an ai-memory handoff…`.
var pasteTagRe = regexp.MustCompile(`^<pasted_content id="[^"]*">\s*`)

func skipped(text string, skip []string) bool {
	text = pasteTagRe.ReplaceAllString(text, "")
	for _, s := range skip {
		if s != "" && strings.HasPrefix(text, s) {
			return true
		}
	}
	return false
}

// parseUserLine turns one transcript line into a Message when it is the
// user's own: a typed prompt (origin human), a prompt sent mid-turn (a
// queued_command attachment) or the answers to AskUserQuestion.
func parseUserLine(head, tail []byte, long bool) (Message, bool) {
	isUser := bytes.Contains(head, []byte(`"type":"user"`)) || (long && bytes.Contains(tail, []byte(`"type":"user"`)))
	isQueued := bytes.Contains(head, []byte(`"queued_command"`))
	if !isUser && !isQueued {
		return Message{}, false
	}
	if long {
		// Only a prompt with images (or a huge paste) is this long: its text
		// comes first, its time and origin last.
		if !isUser || !humanRe.Match(tail) || isMetaRe.Match(head) || isMetaRe.Match(tail) {
			return Message{}, false
		}
		m := tsRe.FindSubmatch(tail)
		if m == nil {
			return Message{}, false
		}
		at, err := time.Parse(time.RFC3339Nano, string(m[1]))
		if err != nil {
			return Message{}, false
		}
		if text := gjson.GetBytes(head, "message.content.0.text").String(); text != "" {
			return userText(text, at, true)
		}
		return userText(gjson.GetBytes(head, "message.content").String(), at, false)
	}
	if !gjson.ValidBytes(head) {
		return Message{}, false
	}
	js := gjson.ParseBytes(head)
	at, _ := time.Parse(time.RFC3339Nano, js.Get("timestamp").String())
	switch js.Get("type").String() {
	case "attachment":
		a := js.Get("attachment")
		if a.Get("type").String() != "queued_command" || a.Get("origin.kind").String() != "human" {
			return Message{}, false
		}
		if t, err := time.Parse(time.RFC3339Nano, a.Get("timestamp").String()); err == nil {
			at = t
		}
		return userText(a.Get("prompt").String(), at, false)
	case "user":
		if res := js.Get("toolUseResult"); res.Get("answers").IsObject() {
			return answers(res, at)
		}
		if js.Get("origin.kind").String() != "human" || js.Get("isMeta").Bool() || js.Get("isCompactSummary").Bool() {
			return Message{}, false
		}
		c := js.Get("message.content")
		if c.Type == gjson.String {
			return userText(c.String(), at, false)
		}
		var parts []string
		images := false
		for _, b := range c.Array() {
			switch b.Get("type").String() {
			case "text":
				parts = append(parts, b.Get("text").String())
			case "image":
				images = true
			case "tool_result":
				return Message{}, false
			}
		}
		return userText(strings.Join(parts, "\n"), at, images)
	}
	return Message{}, false
}

func userText(text string, at time.Time, images bool) (Message, bool) {
	text = strings.TrimSpace(text)
	if at.IsZero() || text == "" || (strings.HasPrefix(text, "<") && !strings.HasPrefix(text, "<pasted_content")) {
		return Message{}, false
	}
	if images {
		text += "\n[with images]"
	}
	return Message{At: at, Text: text}, true
}

// answers is the user's choice in each AskUserQuestion question, with their
// notes.
func answers(res gjson.Result, at time.Time) (Message, bool) {
	headers := map[string]string{}
	for _, q := range res.Get("questions").Array() {
		headers[q.Get("question").String()] = q.Get("header").String()
	}
	var lines []string
	res.Get("answers").ForEach(func(q, a gjson.Result) bool {
		name := headers[q.String()]
		if name == "" {
			name = clip(q.String(), 120)
		}
		l := name + ": " + a.String()
		if n := res.Get("annotations").Get(gjson.Escape(q.String()) + ".notes").String(); n != "" {
			l += " (note: " + n + ")"
		}
		lines = append(lines, l)
		return true
	})
	if at.IsZero() || len(lines) == 0 {
		return Message{}, false
	}
	return Message{At: at, Text: strings.Join(lines, "\n"), Answer: true}, true
}

// clip cuts s to n runes, marking the cut.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + " […]"
}

// KeepMessages merges messages from several transcripts: without repeats,
// oldest first, none older than since, each cut to perMsg runes, and only the
// newest ones that fit in total runes.
func KeepMessages(ms []Message, since time.Time, perMsg, total int) []Message {
	seen := map[string]bool{}
	var out []Message
	for _, m := range ms {
		if m.At.Before(since) {
			continue
		}
		m.Text = clip(m.Text, perMsg)
		k := m.At.UTC().Format(time.RFC3339) + "\x00" + m.Text
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	size := 0
	for i := len(out) - 1; i >= 0; i-- {
		size += len([]rune(out[i].Text))
		if size > total {
			return out[i+1:]
		}
	}
	return out
}
