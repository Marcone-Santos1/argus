package usage

import (
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	js := `{"session_id":"abc","context_window":{"used_percentage":42.5},
"rate_limits":{"five_hour":{"used_percentage":34,"resets_at":1795300000},"seven_day":{"used_percentage":12.4,"resets_at":"2026-11-25T10:00:00Z"}}}`
	in, ok := Parse([]byte(js), time.Now())
	if !ok || in.Session != "abc" || in.Context != 42.5 {
		t.Fatalf("parse: %+v", in)
	}
	if in.FiveHour == nil || in.FiveHour.Percent != 34 || in.FiveHour.Resets.Unix() != 1795300000 {
		t.Fatalf("5h: %+v", in.FiveHour)
	}
	if in.SevenDay == nil || in.SevenDay.Resets.Year() != 2026 {
		t.Fatalf("7d: %+v", in.SevenDay)
	}
	cw := `{"session_id":"t","context_window":{"context_window_size":1000000,"used_percentage":65,
"current_usage":{"input_tokens":2,"output_tokens":271,"cache_creation_input_tokens":1678,"cache_read_input_tokens":256466}}}`
	if in, _ := Parse([]byte(cw), time.Now()); in.Tokens != 258146 || in.Context != 65 {
		t.Fatalf("tokens in the context = input + cache written + cache read: %+v", in)
	}
	in, ok = Parse([]byte(`{"session_id":"x"}`), time.Now())
	if !ok || in.FiveHour != nil || in.Context != -1 || in.Tokens != 0 {
		t.Fatalf("without limits (API key, or before the first reply): %+v", in)
	}
	if _, ok := Parse([]byte(`not json`), time.Now()); ok {
		t.Fatal("bad JSON")
	}
	if !(&Limit{Percent: 1, Resets: time.Now().Add(-time.Minute)}).Expired(time.Now()) {
		t.Fatal("a window that reset is expired")
	}
}

func TestParseAntigravity(t *testing.T) {
	// What agy passes to its status line (trimmed): quota per model family.
	js := `{"conversation_id":"99449ef5-9e0e","model":{"display_name":"Gemini 4 Neon (Medium)"},
"context_window":{"used_percentage":12},
"quota":{"3p-5h":{"remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},
"3p-weekly":{"remaining_fraction":0.5,"reset_time":"2026-12-07T13:35:55Z"},
"gemini-5h":{"remaining_fraction":0.75,"reset_time":"2026-11-30T18:35:55Z"},
"gemini-weekly":{"remaining_fraction":0.9745635,"reset_time":"2026-12-07T13:35:55Z"}}}`
	in, ok := Parse([]byte(js), time.Now())
	if !ok || in.Session != "99449ef5-9e0e" || in.Context != 12 || in.Model != "gemini-4-neon" {
		t.Fatalf("parse: %+v", in)
	}
	if in.FiveHour == nil || in.FiveHour.Percent != 25 || in.FiveHour.Resets.Hour() != 18 {
		t.Fatalf("Gemini's 5h window, used = 1 - remaining: %+v", in.FiveHour)
	}
	if in.SevenDay == nil || in.SevenDay.Percent < 2.5 || in.SevenDay.Percent > 2.6 {
		t.Fatalf("Gemini's weekly window: %+v", in.SevenDay)
	}
	other := strings.Replace(js, "Gemini 4 Neon (Medium)", "Claude Opus 5.5 (Thinking)", 1)
	in, _ = Parse([]byte(other), time.Now())
	if in.FiveHour == nil || in.FiveHour.Percent != 0 || !in.FiveHour.Resets.IsZero() {
		t.Fatalf("a third-party model reads the 3p window; an unused one has no reset: %+v", in.FiveHour)
	}
	if in.SevenDay == nil || in.SevenDay.Percent != 50 {
		t.Fatalf("3p weekly: %+v", in.SevenDay)
	}
}

func TestShortModel(t *testing.T) {
	for in, want := range map[string]string{"Opus 5.5": "opus-5.5", "Sonnet 5.5 (1M context)": "sonnet-5.5", "": ""} {
		if got := ShortModel(in); got != want {
			t.Errorf("ShortModel(%q) = %q, want %q", in, got, want)
		}
	}
}
