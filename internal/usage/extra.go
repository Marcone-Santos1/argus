package usage

import (
	"encoding/json"
	"os"
	"strings"
	"time"
)

// ImageQuota is Antigravity's image-generation quota as the hook last saw it
// (the _imgquota file): out after a quota error, until it is whole again or
// an image is made. The quota refills gradually, so images may work before
// Back; the next one made clears the warning.
type ImageQuota struct {
	Out  bool
	At   time.Time // when the hook saw the error
	Back time.Time // when the quota is whole again; zero = unknown
}

// imageQuotaGuess is how long an "out" without a reset time is shown: the
// image quota's window.
const imageQuotaGuess = 5 * time.Hour

// ReadImageQuota reads the hook's file; a missing one means not out.
func ReadImageQuota(path string) ImageQuota {
	fi, err := os.Stat(path)
	if err != nil {
		return ImageQuota{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ImageQuota{}
	}
	return ParseImageQuota(data, fi.ModTime())
}

// ParseImageQuota reads "out" and the wait the error named ("3h58m48s"),
// counted from at, the file's time; anything else ("ok") is not out.
func ParseImageQuota(data []byte, at time.Time) ImageQuota {
	lines := strings.Split(string(data), "\n")
	if strings.TrimSpace(lines[0]) != "out" {
		return ImageQuota{}
	}
	q := ImageQuota{Out: true, At: at}
	if len(lines) > 1 {
		if d, err := time.ParseDuration(strings.TrimSpace(lines[1])); err == nil && d > 0 {
			q.Back = at.Add(d)
		}
	}
	return q
}

// Active reports whether the quota still counts as out at now.
func (q ImageQuota) Active(now time.Time) bool {
	if !q.Out {
		return false
	}
	if q.Back.IsZero() {
		return now.Before(q.At.Add(imageQuotaGuess))
	}
	return now.Before(q.Back)
}

// Meter is a spending count another tool keeps for the footer, in a file
// _meter.<name> of the state folder (the image MCP for agy writes
// _meter.img): what it spent today and this month, and its daily limit.
type Meter struct {
	Label      string  `json:"label"`
	Tool       string  `json:"tool"` // the agent whose footer lines it joins ("agy")
	Currency   string  `json:"currency"`
	Day        string  `json:"day"` // the date SpentDay counts: "2026-11-30"
	SpentDay   float64 `json:"spent_day"`
	Month      string  `json:"month"` // "2026-11"
	SpentMonth float64 `json:"spent_month"`
	LimitDay   float64 `json:"limit_day"` // 0 = none
}

// ReadMeter reads one meter file; it needs a label and a tool.
func ReadMeter(path string) (Meter, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Meter{}, false
	}
	var m Meter
	if json.Unmarshal(data, &m) != nil || m.Label == "" || m.Tool == "" {
		return Meter{}, false
	}
	return m, true
}

// Now is today's and this month's spend at now: a count from an earlier day
// or month is zero (the tool only rewrites the file when it spends).
func (m Meter) Now(now time.Time) (day, month float64) {
	if m.Day == now.Format("2006-01-02") {
		day = m.SpentDay
	}
	if m.Month == now.Format("2006-01") {
		month = m.SpentMonth
	}
	return day, month
}
