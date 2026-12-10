package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func TestUserMessages(t *testing.T) {
	human := map[string]string{"kind": "human"}
	user := func(ts string, content any, extra map[string]any) map[string]any {
		m := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}, "timestamp": ts, "origin": human}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	image := map[string]any{"type": "image", "source": map[string]any{"data": strings.Repeat("A", 300<<10)}}
	var b strings.Builder
	for _, v := range []any{
		user("2026-12-09T08:00:00Z", "yesterday morning: too old", nil),
		map[string]any{"type": "summary", "summary": "not a message"},
		user("2026-12-10T13:08:55Z", "Agora estou no trabalho... sem pc", nil),
		user("2026-12-10T13:10:00Z", "Save an ai-memory handoff (memory_handoff_begin) now", nil),
		user("2026-12-10T13:10:30Z", "\n\n<pasted_content id=\"bf0e\">\nSave an ai-memory handoff (memory_handoff_begin) pasted\n</pasted_content id=\"bf0e\">", nil),
		user("2026-12-10T13:10:40Z", "<pasted_content id=\"a01f\">\nmy own paste\n</pasted_content id=\"a01f\">", nil),
		user("2026-12-10T13:11:00Z", "<command-name>/compact</command-name>", nil),
		user("2026-12-10T13:12:00Z", "skill text", map[string]any{"isMeta": true}),
		map[string]any{"type": "user", "timestamp": "2026-12-10T13:13:00Z", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "content": "ls output"}}}},
		map[string]any{"type": "user", "timestamp": "2026-12-10T13:36:15Z",
			"message":       map[string]any{"content": []any{map[string]any{"type": "tool_result", "content": "Your questions have been answered"}}},
			"toolUseResult": map[string]any{"questions": []any{map[string]any{"question": "Where does the button go?", "header": "Onde"}}, "answers": map[string]any{"Where does the button go?": "Title, Gallery"}, "annotations": map[string]any{"Where does the button go?": map[string]any{"notes": "not on the map"}}}},
		map[string]any{"type": "attachment", "timestamp": "2026-12-10T14:05:03Z", "attachment": map[string]any{"type": "queued_command", "prompt": "Porra.. já falei que estou fora de casa...", "origin": human, "timestamp": "2026-12-10T14:05:03.746Z"}},
		user("2026-12-10T14:06:00Z", []any{map[string]any{"type": "text", "text": "look at this screenshot"}, image}, nil),
		map[string]any{"type": "user", "timestamp": "2026-12-10T14:07:00Z", "origin": map[string]string{"kind": "task-notification"}, "message": map[string]any{"content": "<task-notification>done</task-notification>"}},
	} {
		b.WriteString(jsonLine(t, v))
	}
	b.WriteString(`{"type":"user","message":{"content":"half a line`) // cut while being written
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	got := UserMessages(path, since, []string{"Save an ai-memory handoff"})
	var texts []string
	for _, m := range got {
		texts = append(texts, m.Text)
	}
	want := []string{
		"Agora estou no trabalho... sem pc",
		"<pasted_content id=\"a01f\">\nmy own paste\n</pasted_content id=\"a01f\">",
		"Onde: Title, Gallery (note: not on the map)",
		"Porra.. já falei que estou fora de casa...",
		"look at this screenshot\n[with images]",
	}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q\nwant %q", texts, want)
	}
	if !got[2].Answer || got[0].Answer || got[1].Answer {
		t.Fatal("answers are marked")
	}
	if !got[3].At.Equal(time.Date(2026, 12, 10, 14, 5, 3, 746e6, time.UTC)) || !got[4].At.Equal(time.Date(2026, 12, 10, 14, 6, 0, 0, time.UTC)) {
		t.Fatalf("times: %v %v", got[3].At, got[4].At)
	}
	if UserMessages(filepath.Join(t.TempDir(), "none"), since, nil) != nil {
		t.Fatal("no transcript, no messages")
	}
}

func TestKeepMessages(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 10, h, 0, 0, 0, time.UTC) }
	ms := []Message{
		{At: at(12), Text: "b"},
		{At: at(3), Text: "too old"},
		{At: at(10), Text: "a"},
		{At: at(12), Text: "b"}, // carried and read again
		{At: at(13), Text: strings.Repeat("é", 50)},
	}
	got := KeepMessages(ms, at(5), 10, 1000)
	if len(got) != 3 || got[0].Text != "a" || got[1].Text != "b" || got[2].Text != strings.Repeat("é", 10)+" […]" {
		t.Fatalf("merged, oldest first, cut: %+v", got)
	}
	if got := KeepMessages(ms, at(5), 10, 14); len(got) != 1 || got[0].At != at(13) {
		t.Fatalf("only the newest that fit: %+v", got)
	}
}
