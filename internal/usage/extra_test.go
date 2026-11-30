package usage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestImageQuota(t *testing.T) {
	at := time.Date(2026, 11, 30, 12, 43, 0, 0, time.Local)
	q := ParseImageQuota([]byte("out\n3h58m48s\n"), at)
	if !q.Out || !q.Back.Equal(at.Add(3*time.Hour+58*time.Minute+48*time.Second)) {
		t.Fatalf("out with the wait the error named: %+v", q)
	}
	if !q.Active(at.Add(time.Hour)) || q.Active(at.Add(4*time.Hour)) {
		t.Fatal("out until it is whole again")
	}
	if q := ParseImageQuota([]byte("ok\n"), at); q.Out || q.Active(at) {
		t.Fatalf("an image made clears it: %+v", q)
	}
	// An error without a reset time: shown for the quota's window.
	q = ParseImageQuota([]byte("out\n\n"), at)
	if !q.Active(at.Add(4*time.Hour)) || q.Active(at.Add(6*time.Hour)) {
		t.Fatalf("unknown reset: %+v", q)
	}
	if q := ReadImageQuota(filepath.Join(t.TempDir(), "missing")); q.Out {
		t.Fatal("no file: not out")
	}
}

func TestMeter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "_meter.img")
	_ = os.WriteFile(path, []byte(`{"label":"img","tool":"agy","currency":"US$","day":"2026-11-29",
"spent_day":0.15,"month":"2026-11","spent_month":0.31,"limit_day":2}`), 0o644)
	m, ok := ReadMeter(path)
	if !ok || m.Label != "img" || m.Tool != "agy" || m.LimitDay != 2 {
		t.Fatalf("meter: %v %+v", ok, m)
	}
	day, month := m.Now(time.Date(2026, 11, 29, 23, 0, 0, 0, time.Local))
	if day != 0.15 || month != 0.31 {
		t.Fatalf("same day: %v %v", day, month)
	}
	if day, month := m.Now(time.Date(2026, 12, 1, 0, 5, 0, 0, time.Local)); day != 0 || month != 0 {
		t.Fatalf("a new day and month start at zero: %v %v", day, month)
	}
	if day, month := m.Now(time.Date(2026, 11, 30, 9, 0, 0, 0, time.Local)); day != 0 || month != 0.31 {
		t.Fatalf("next day, same month: %v %v", day, month)
	}
	_ = os.WriteFile(path, []byte(`{"label":"img"}`), 0o644)
	if _, ok := ReadMeter(path); ok {
		t.Fatal("a meter needs the tool it belongs to")
	}
}
