// Package history lists past Claude Code conversations (.jsonl transcripts),
// opencode conversations and Antigravity CLI ones (sqlite databases), so they
// can be resumed.
package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Marcone-Santos1/argus/internal/i18n"
)

// Tools.
const (
	Claude   = "claude"
	Opencode = "opencode"
	Agy      = "agy" // Antigravity's CLI
)

// Entry is a conversation that can be resumed.
type Entry struct {
	Tool    string    `json:"tool"`
	ID      string    `json:"id"`
	Dir     string    `json:"dir"`
	Title   string    `json:"title"`
	Account string    `json:"account"` // accountUuid (Claude)
	Updated time.Time `json:"updated"`
	Profile string    `json:"-"` // suggested profile; empty = ask
	// Handoffs (Claude): the id this conversation was started from (in its
	// first prompt) and the one it wrote for the next conversation (into an
	// Argus handoff file). They link a chain of handoffs.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// Key identifies the conversation across tools.
func (e Entry) Key() string { return e.Tool + ":" + e.ID }

// Loader knows where to look for conversations.
type Loader struct {
	ClaudeProjects  string            // ~/.claude/projects
	Cache           string            // index so unchanged transcripts are not read again
	Accounts        map[string]string // accountUuid -> perfil
	OpencodeDB      string            // empty = no opencode
	OpencodeProfile string
	AgyDir          string // ~/.gemini/antigravity-cli; empty = no Antigravity
	AgyProfile      string
	SQLite          string // sqlite3 binary (default: from PATH)

	mu sync.Mutex
}

type cacheItem struct {
	Size  int64 `json:"size"`
	MTime int64 `json:"mtime"`
	V     int   `json:"v,omitempty"`
	Entry Entry `json:"entry"`
}

// cacheVersion changes when ParseTranscript reads something new: older
// items are read again once (version 1: the handoff ids).
const cacheVersion = 1

// Chunk is how much is read from the start and the end of each transcript.
const Chunk = 512 << 10

// Load returns the conversations that can still be resumed, newest first.
func (l *Loader) Load() []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	cache := map[string]cacheItem{}
	if l.Cache != "" {
		if b, err := os.ReadFile(l.Cache); err == nil {
			_ = json.Unmarshal(b, &cache)
		}
	}
	fresh := map[string]cacheItem{}
	var out []Entry

	dirs, _ := os.ReadDir(l.ClaudeProjects)
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(l.ClaudeProjects, d.Name()))
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			path := filepath.Join(l.ClaudeProjects, d.Name(), f.Name())
			fi, err := f.Info()
			if err != nil || fi.Size() == 0 {
				continue
			}
			item, ok := cache[path]
			if !ok || item.Size != fi.Size() || item.MTime != fi.ModTime().UnixNano() || item.V != cacheVersion {
				e, ok := ParseTranscript(path, fi.Size())
				if !ok {
					continue
				}
				e.Updated = fi.ModTime()
				item = cacheItem{Size: fi.Size(), MTime: fi.ModTime().UnixNano(), V: cacheVersion, Entry: e}
			}
			fresh[path] = item
			out = append(out, item.Entry)
		}
	}
	if l.Cache != "" {
		if b, err := json.Marshal(fresh); err == nil {
			tmp := l.Cache + ".tmp"
			if os.WriteFile(tmp, b, 0o644) == nil {
				_ = os.Rename(tmp, l.Cache)
			}
		}
	}
	for i := range out {
		out[i].Profile = l.Accounts[out[i].Account]
		if out[i].Account == "" && len(l.Accounts) == 1 {
			for _, p := range l.Accounts {
				out[i].Profile = p
			}
		}
	}
	out = append(out, l.opencode()...)
	out = append(out, l.agy()...)

	kept := out[:0]
	for _, e := range out {
		if e.Dir != "" && isDir(e.Dir) {
			kept = append(kept, e)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].Updated.After(kept[j].Updated) })
	return kept
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// AccountOf reads the logged-in account from a .claude.json.
func AccountOf(claudeJSON string) string {
	b, err := os.ReadFile(claudeJSON)
	if err != nil {
		return ""
	}
	var c struct {
		OAuth struct {
			AccountUUID string `json:"accountUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(b, &c) != nil {
		return ""
	}
	return c.OAuth.AccountUUID
}

var cwdRe = regexp.MustCompile(`"cwd":"((?:[^"\\]|\\.)*)"`)

func readAt(f *os.File, off, n int64) []byte {
	buf := make([]byte, n)
	k, _ := f.ReadAt(buf, off)
	return buf[:k]
}

// ParseTranscript reads only the start (folder, first prompt) and the end
// (title, account) of a Claude Code transcript; transcripts can reach hundreds of MB.
func ParseTranscript(path string, size int64) (Entry, bool) {
	f, err := os.Open(path)
	if err != nil {
		return Entry{}, false
	}
	defer f.Close()
	e := Entry{Tool: Claude, ID: strings.TrimSuffix(filepath.Base(path), ".jsonl")}

	head := readAt(f, 0, min(size, Chunk))
	tailOff := max(0, size-Chunk)
	tail := head
	if tailOff > 0 {
		tail = readAt(f, tailOff, size-tailOff)
		if i := bytes.IndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:] // the first line was cut
		}
	}
	if m := cwdRe.FindSubmatch(head); m != nil {
		var s string
		if json.Unmarshal([]byte(`"`+string(m[1])+`"`), &s) == nil {
			e.Dir = s
		}
	}
	scanMeta(tail, &e)
	if (e.Title == "" || e.Account == "") && tailOff > 0 {
		scanMeta(head, &e)
	}
	first := FirstPrompt(head)
	if e.Title == "" {
		e.Title = first
	}
	if m := handoffIDRe.FindStringSubmatch(first); m != nil {
		e.From = m[1]
	}
	e.To = handoffWritten(tail, e.From)
	return e, e.Dir != ""
}

// handoffIDRe is an ai-memory handoff id as Argus passes it on.
var handoffIDRe = regexp.MustCompile(`handoff_id=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)

// handoffWritten is the last handoff id the conversation wrote into an
// Argus handoff file (a tool call that names _handoff/), other than the one
// it started from. Only tool calls count: a pasted id or a printed one is
// not a handoff this conversation made.
func handoffWritten(tail []byte, from string) string {
	lines := bytes.Split(tail, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if !bytes.Contains(l, []byte(`"tool_use"`)) || !bytes.Contains(l, []byte(`_handoff/`)) ||
			!bytes.Contains(l, []byte(`"type":"assistant"`)) {
			continue
		}
		ms := handoffIDRe.FindAllSubmatch(l, -1)
		for j := len(ms) - 1; j >= 0; j-- {
			if id := string(ms[j][1]); id != from {
				return id
			}
		}
	}
	return ""
}

// Chains links each conversation started from a handoff to the one that
// wrote it, so a list can show one row per chain.
type Chains struct {
	byTo      map[string]Entry // handoff id -> the conversation that wrote it
	continued map[string]bool  // keys of conversations another one continued
}

// NewChains indexes the conversations' handoffs.
func NewChains(es []Entry) Chains {
	c := Chains{byTo: map[string]Entry{}, continued: map[string]bool{}}
	for _, e := range es {
		if e.To == "" {
			continue
		}
		if old, ok := c.byTo[e.To]; !ok || e.Updated.After(old.Updated) {
			c.byTo[e.To] = e
		}
	}
	for _, e := range es {
		if prev, ok := c.byTo[e.From]; ok && e.From != "" && prev.Key() != e.Key() {
			c.continued[prev.Key()] = true
		}
	}
	return c
}

// Continued: a later conversation picked up this one's handoff.
func (c Chains) Continued(e Entry) bool { return c.continued[e.Key()] }

// Earlier lists the conversations before e in its chain, newest first.
func (c Chains) Earlier(e Entry) []Entry {
	var out []Entry
	seen := map[string]bool{e.Key(): true}
	for cur := e; cur.From != ""; {
		prev, ok := c.byTo[cur.From]
		if !ok || seen[prev.Key()] {
			break
		}
		seen[prev.Key()] = true
		out = append(out, prev)
		cur = prev
	}
	return out
}

// scanMeta searches backwards for the latest title and the account.
func scanMeta(b []byte, e *Entry) {
	lines := bytes.Split(b, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if len(l) > 64<<10 {
			continue
		}
		switch {
		case e.Title == "" && bytes.Contains(l, []byte(`"type":"custom-title"`)):
			var r struct {
				CustomTitle string `json:"customTitle"`
				Title       string `json:"title"`
			}
			if json.Unmarshal(l, &r) == nil {
				e.Title = firstNonEmpty(r.CustomTitle, r.Title)
			}
		case e.Title == "" && bytes.Contains(l, []byte(`"type":"ai-title"`)):
			var r struct {
				AITitle string `json:"aiTitle"`
			}
			if json.Unmarshal(l, &r) == nil {
				e.Title = r.AITitle
			}
		case e.Account == "" && bytes.Contains(l, []byte(`"type":"session-owner"`)):
			var r struct {
				AccountUUID string `json:"accountUuid"`
			}
			if json.Unmarshal(l, &r) == nil {
				e.Account = r.AccountUUID
			}
		}
		if e.Title != "" && e.Account != "" {
			return
		}
	}
}

// FirstPrompt returns the first prompt the user typed (skipping internal messages).
func FirstPrompt(head []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(head))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		l := sc.Bytes()
		if !bytes.Contains(l, []byte(`"type":"user"`)) || bytes.Contains(l, []byte(`"isMeta":true`)) {
			continue
		}
		var r struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil {
			continue
		}
		var text string
		if json.Unmarshal(r.Message.Content, &text) != nil {
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(r.Message.Content, &parts) == nil {
				for _, p := range parts {
					if p.Type == "text" {
						text = p.Text
						break
					}
				}
			}
		}
		text = strings.TrimSpace(text)
		if text == "" || strings.HasPrefix(text, "<") {
			continue
		}
		return strings.Join(strings.Fields(text), " ")
	}
	return i18n.T("history.untitled")
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// opencode reads opencode's database with the system sqlite3 (one process, only when opened).
func (l *Loader) opencode() []Entry {
	if l.OpencodeDB == "" || l.OpencodeProfile == "" {
		return nil
	}
	if _, err := os.Stat(l.OpencodeDB); err != nil {
		return nil
	}
	bin := l.sqlite()
	if bin == "" {
		return nil
	}
	q := `select id, directory, title, time_updated from session_v2 where parent_id is null and time_archived is null
union all select id, directory, title, time_updated from session where parent_id is null and time_archived is null
  and id not in (select id from session_v2);`
	cmd := exec.Command(bin, "-readonly", "-separator", "\x1f", "file:"+l.OpencodeDB+"?mode=ro", q)
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return ParseOpencodeRows(string(out), l.OpencodeProfile)
}

func (l *Loader) sqlite() string {
	if l.SQLite != "" {
		return l.SQLite
	}
	bin, _ := exec.LookPath("sqlite3")
	return bin
}

// agy reads the conversation index of Antigravity's CLI with the system
// sqlite3 (one process, only when opened). The index also keeps deleted
// conversations, so only the ones still saved (conversations/<id>.db) count;
// subagent conversations (with a parent) are left out.
func (l *Loader) agy() []Entry {
	if l.AgyDir == "" || l.AgyProfile == "" {
		return nil
	}
	db := filepath.Join(l.AgyDir, "conversation_summaries.db")
	bin := l.sqlite()
	if bin == "" || !isFile(db) {
		return nil
	}
	q := `select conversation_id, workspace_uris, replace(replace(title, char(10), ' '), char(13), ' '),
  replace(replace(preview, char(10), ' '), char(13), ' '), last_modified_time
from conversation_summaries where parent_conversation_id = '' and killed = 0;`
	// The database is in WAL mode: with agy closed its shared-memory file is
	// gone and a read-only open fails. The file is settled then, so it is
	// read as immutable.
	var out []byte
	var err error
	for _, uri := range []string{"file:" + db + "?mode=ro", "file:" + db + "?immutable=1"} {
		cmd := exec.Command(bin, "-readonly", "-separator", "\x1f", "-newline", "\x1e", uri, q)
		cmd.Stderr = io.Discard
		if out, err = cmd.Output(); err == nil {
			break
		}
	}
	if err != nil {
		return nil
	}
	var es []Entry
	for _, e := range ParseAgyRows(string(out), l.AgyProfile) {
		if isFile(filepath.Join(l.AgyDir, "conversations", e.ID+".db")) {
			es = append(es, e)
		}
	}
	return es
}

// ParseAgyRows interprets sqlite3 output from Antigravity's index (fields
// separated by 0x1f, rows by 0x1e): id, workspace URIs (JSON), title,
// preview (the first message, used when there is no title) and time.
func ParseAgyRows(out, profile string) []Entry {
	var es []Entry
	for _, row := range strings.Split(out, "\x1e") {
		f := strings.Split(strings.TrimLeft(row, "\n"), "\x1f")
		if len(f) != 5 || !SafeID(f[0]) {
			continue
		}
		var uris []string
		_ = json.Unmarshal([]byte(f[1]), &uris)
		dir := ""
		if len(uris) > 0 {
			if u, err := url.Parse(uris[0]); err == nil && u.Scheme == "file" {
				dir = u.Path
			}
		}
		title := strings.TrimSpace(f[2])
		if title == "" {
			title = strings.TrimSpace(f[3])
		}
		if r := []rune(title); len(r) > 120 {
			title = string(r[:120])
		}
		t, _ := time.Parse("2006-01-02 15:04:05.999999999-07:00", f[4])
		es = append(es, Entry{Tool: Agy, ID: f[0], Dir: dir, Title: title, Updated: t, Profile: profile})
	}
	return es
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// ParseOpencodeRows interprets sqlite3 output (fields separated by 0x1f).
func ParseOpencodeRows(out, profile string) []Entry {
	var es []Entry
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\x1f")
		if len(f) != 4 {
			continue
		}
		ms, _ := strconv.ParseInt(f[3], 10, 64)
		es = append(es, Entry{Tool: Opencode, ID: f[0], Dir: f[1], Title: f[2], Updated: time.UnixMilli(ms), Profile: profile})
	}
	return es
}

// PromptArgs start a new conversation with a first message.
func PromptArgs(tool, prompt string) []string {
	switch tool {
	case Opencode:
		return []string{"--prompt", prompt}
	case "gemini", "agy":
		return []string{"-i", prompt}
	}
	return []string{prompt}
}

// ResumeArgs are the arguments each tool uses to resume a conversation.
func ResumeArgs(tool, id string) []string {
	if tool == Opencode {
		return []string{"--session", id}
	}
	return []string{"--resume", id}
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// SafeID reports whether the id can go on a command line without escaping.
func SafeID(id string) bool { return safeID.MatchString(id) }
