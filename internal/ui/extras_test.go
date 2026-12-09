package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/Marcone-Santos1/argus/internal/config"
	"github.com/Marcone-Santos1/argus/internal/gitinfo"
	"github.com/Marcone-Santos1/argus/internal/history"
	"github.com/Marcone-Santos1/argus/internal/i18n"
	"github.com/Marcone-Santos1/argus/internal/paths"
	"github.com/Marcone-Santos1/argus/internal/status"
	"github.com/Marcone-Santos1/argus/internal/tmux"
	"github.com/Marcone-Santos1/argus/internal/usage"
)

func TestLaunchFirstPrompt(t *testing.T) {
	p := testPanel(t)
	prof := p.d.Config.Profiles[0]
	p.firstPrompt = "leia o NOTES.md"
	_, cmd := p.launch("a1", prof, nil)
	if !strings.Contains(cmd[len(cmd)-1], "claude 'leia o NOTES.md'") {
		t.Fatalf("first message: %q", cmd[len(cmd)-1])
	}
	if p.firstPrompt != "" {
		t.Fatal("the first message is used once")
	}
	_, cmd = p.launch("a2", prof, nil)
	if strings.Contains(cmd[len(cmd)-1], "ONDE") {
		t.Fatal("the next session starts without it")
	}
	oc, _ := p.d.Config.Profile("opencode")
	p.firstPrompt = "oi"
	if _, cmd = p.launch("a3", oc, nil); !strings.HasSuffix(cmd[len(cmd)-1], "opencode '--prompt' 'oi'") {
		t.Fatalf("opencode: %q", cmd[len(cmd)-1])
	}
	p.firstPrompt = "oi"
	if _, cmd = p.launch("a4", prof, &history.Entry{Tool: "claude", ID: "abc"}); strings.Contains(cmd[len(cmd)-1], "oi") {
		t.Fatal("a resumed conversation gets no first message")
	}
}

func TestLaunchResumeSkipsAccountDialog(t *testing.T) {
	p := testPanel(t)
	work, _ := p.d.Config.Profile("work")
	oc, _ := p.d.Config.Profile("opencode")
	has := func(env []string, kv string) bool {
		for i := 0; i+1 < len(env); i += 2 {
			if env[i] == "-e" && env[i+1] == kv {
				return true
			}
		}
		return false
	}
	off := accountDialogEnv + "=1"
	if env, _ := p.launch("a1", work, &history.Entry{Tool: history.Claude, ID: "abc"}); !has(env, off) {
		t.Fatalf("a resumed Claude conversation goes on without the account question: %q", env)
	}
	if env, _ := p.launch("a2", work, nil); has(env, off) {
		t.Fatal("a new conversation keeps Claude Code's default")
	}
	if env, _ := p.launch("a3", oc, &history.Entry{Tool: history.Opencode, ID: "ses_x"}); has(env, off) {
		t.Fatal("opencode does not get Claude's variable")
	}
	// A profile's own value wins, and another profile setting it does not
	// make the launch unset the one Argus adds.
	p.d.Config.Profiles[1].Env = map[string]string{accountDialogEnv: "0"}
	work, _ = p.d.Config.Profile("work")
	if env, _ := p.launch("a4", work, &history.Entry{Tool: history.Claude, ID: "abc"}); has(env, off) || !has(env, accountDialogEnv+"=0") {
		t.Fatalf("the profile's value: %q", env)
	}
	personal, _ := p.d.Config.Profile("personal")
	env, cmd := p.launch("a5", personal, &history.Entry{Tool: history.Claude, ID: "abc"})
	if !has(env, off) || strings.Contains(cmd[len(cmd)-1], "unset "+accountDialogEnv) {
		t.Fatalf("kept on the other account: %q %q", env, cmd[len(cmd)-1])
	}
}

func TestSessionExtrasFit(t *testing.T) {
	p := testPanel(t)
	now := time.Now()
	a := agent{ID: "a1", Name: "api", Dir: "/p/api", Profile: "personal", Status: status.Done, Since: now}
	p.git["/p/api"] = gitState{gitinfo.Info{Branch: "feature/um-branch-comprido", Changed: 12, Ahead: 3}, true}
	p.reply["a1"] = strings.Repeat("Corrigi o teste e subi o commit. ", 5)
	p.usage["a1"] = usage.Info{Context: 91, FiveHour: &usage.Limit{Percent: 64, Resets: now.Add(time.Hour)}, At: now}
	p.agents = []agent{a}
	for _, w := range []int{30, 60, 120} {
		rows := p.agentRows(a, 1, false, now, w)
		if len(rows) != 2 {
			t.Fatalf("done session: title and last reply: %d rows", len(rows))
		}
		for _, l := range append(rows, p.groupHeader(a.Dir, true, w)) {
			if width(visible(l)) != w {
				t.Fatalf("w=%d: %q", w, visible(l))
			}
		}
	}
	got := visible(strings.Join(append(p.agentRows(a, 1, false, now, 160), p.groupHeader(a.Dir, false, 160)), "\n"))
	for _, want := range []string{"⎇ feature/um-branch-comprido ✎12 ↑3", "ctx ▰▰▰▰▰ 91%", "↳ Corrigi o teste", "per"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	a.Status = status.Working
	if rows := visible(strings.Join(p.agentRows(a, 1, false, now, 60), "")); strings.Contains(rows, "Corrigi") || !strings.Contains(rows, "ctx") {
		t.Fatalf("the last reply hides while it works, the context shows: %q", rows)
	}
	foot := ""
	for _, l := range p.statsLines(80) {
		foot += visible(l)
	}
	if !strings.Contains(foot, "per 5h ▰▰▰▰▱│▱ 64%") {
		t.Fatalf("account usage in the footer: %q", foot)
	}
}

func TestTemplatesKeys(t *testing.T) {
	p := testPanel(t)
	p.d.Config.Templates = []config.Template{{Name: "conf", Dir: "/p", Profile: "personal"}}
	p.handleKey("t")
	if p.mode != modeTemplates || p.tplCount() != 1 {
		t.Fatalf("t opens the templates: %v %d", p.mode, p.tplCount())
	}
	p.handleKey("x")
	if p.mode != modeTemplates || len(p.d.Config.Templates) != 1 {
		t.Fatal("a config.toml template is not deleted from the panel")
	}
	p.w, p.h = 60, 20
	if v := visible(strings.Join(p.viewTemplates(), "\n")); !strings.Contains(v, "conf") {
		t.Fatalf("view: %q", v)
	}
	p.handleKey("esc")
	if p.mode != modeList {
		t.Fatal("esc closes")
	}
}

func TestUntilText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		35 * time.Minute: "35m", 2*time.Hour + 48*time.Minute: "2h48",
		4*24*time.Hour + 6*time.Hour: "4d6h", -time.Minute: "0m",
	} {
		if got := untilText(d); got != want {
			t.Errorf("untilText(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestBackgroundShellsKeepItRunning(t *testing.T) {
	p := testPanel(t)
	now := time.Now()
	a := agent{ID: "a1", Name: "api", Dir: "/p/api", Profile: "personal", Status: status.Done, Since: now}
	p.agents = []agent{a}
	p.reply["a1"] = "Tests are running; the commit is ready."
	p.shells["a1"] = 1
	rows := p.agentRows(a, 1, false, now, 60)
	got := visible(strings.Join(rows, "\n"))
	if strings.Contains(got, "✓") || !strings.Contains(got, "1 ") || !strings.Contains(rows[0], cWorking) {
		t.Fatalf("a done session with a background shell still shows as running: %q", got)
	}
	if h := p.panelTitle(); strings.Contains(h, "✓") {
		t.Fatalf("counted as done in the title: %q", h)
	}
}

func TestHeavySessionsAndDisk(t *testing.T) {
	p := testPanel(t)
	now := time.Now()
	p.agents = []agent{
		{ID: "a1", Dir: "/p/api", Profile: "personal", Status: status.Working, Since: now},
		{ID: "a2", Dir: "/p/web", Profile: "personal", Status: status.Working, Since: now},
	}
	p.rebuildItems("")
	p.res["a1"] = sessRes{CPU: 240, hot: hotTicks}
	p.res["a2"] = sessRes{CPU: 180, hot: hotTicks - 1}
	if h := p.heavyWarning(); h != "" {
		t.Fatalf("one heavy session on a calm machine is no warning: %q", h)
	}
	p.res["a2"] = sessRes{CPU: 180, hot: hotTicks}
	p.cpuSeries["a1"] = []float64{100, 200, 240}
	if h := p.heavyWarning(); !strings.Contains(h, "api 240% + web 180%") {
		t.Fatalf("two heavy sessions: %q", h)
	}
	if got := visible(strings.Join(p.agentRows(p.agents[0], 1, false, now, 60), "")); !strings.Contains(got, "cpu ▄▇█ 240%") {
		t.Fatalf("the session shows its CPU: %q", got)
	}
	p.reading.DiskFree = 2 << 30
	foot := visible(strings.Join(p.footer(), "\n"))
	if !strings.Contains(foot, "2.0G") || !strings.Contains(foot, "⚠") {
		t.Fatalf("low disk warning: %q", foot)
	}
	for b, want := range map[uint64]string{27 << 30: "27G", 4600 << 20: "4.5G", 820 << 20: "820M"} {
		if got := size(b); got != want {
			t.Errorf("size(%d) = %q, want %q", b, got, want)
		}
	}
}

func TestPace(t *testing.T) {
	// Half the limit used in the first hour of five: it runs out in an hour.
	if d, ok := paceEnds(50, 0.2, 5*time.Hour); !ok || d != time.Hour {
		t.Fatalf("paceEnds: %v %v", d, ok)
	}
	if _, ok := paceEnds(50, 0.05, 5*time.Hour); ok {
		t.Fatal("too early in the window to guess")
	}
	p := testPanel(t)
	now := time.Now()
	p.agents = []agent{{ID: "a1", Profile: "personal"}}
	p.usage["a1"] = usage.Info{FiveHour: &usage.Limit{Percent: 50, Resets: now.Add(4 * time.Hour)}, At: now}
	foot := visible(strings.Join(p.statsLines(80), ""))
	if !strings.Contains(foot, "▰│▰▰▱▱▱ 50% ⚠1h00") {
		t.Fatalf("pace marker and warning: %q", foot)
	}
	// A stale reading keeps the pace it had: read 40 min ago, it ends in 20.
	p.usage["a1"] = usage.Info{FiveHour: &usage.Limit{Percent: 50, Resets: now.Add(4*time.Hour - 40*time.Minute)}, At: now.Add(-40 * time.Minute)}
	if foot := visible(strings.Join(p.statsLines(80), "")); !strings.Contains(foot, "50% "+i18n.T("usage.age", "40m")+" ⚠20m") {
		t.Fatalf("stale reading: %q", foot)
	}
	// The status line stops at 99% once the limit is hit; past the forecast
	// end it shows the time until the limit comes back.
	p.usage["a1"] = usage.Info{FiveHour: &usage.Limit{Percent: 99, Resets: now.Add(7*time.Minute + 30*time.Second)}, At: now.Add(-10 * time.Minute)}
	if foot := visible(strings.Join(p.statsLines(80), "")); !strings.Contains(foot, "99% "+i18n.T("usage.age", "10m")+" ↻7m") {
		t.Fatalf("spent limit: %q", foot)
	}
	p.usage["a1"] = usage.Info{FiveHour: &usage.Limit{Percent: 100, Resets: now.Add(30*time.Minute + 30*time.Second)}, At: now}
	if foot := visible(strings.Join(p.statsLines(80), "")); !strings.Contains(foot, "100% ↻30m") {
		t.Fatalf("full limit: %q", foot)
	}
	// A 0% read 1h27 ago must say how old it is, not look current.
	p.usage["a1"] = usage.Info{FiveHour: &usage.Limit{Percent: 0, Resets: now.Add(35 * time.Minute)}, At: now.Add(-87 * time.Minute)}
	if foot := visible(strings.Join(p.statsLines(80), "")); !strings.Contains(foot, i18n.T("usage.age", "1h27")) {
		t.Fatalf("old reading shows its age: %q", foot)
	}
}

// Antigravity's extras join its account in the footer: the image MCP's
// spending against its daily limit and the image quota once it ran out.
func TestToolExtras(t *testing.T) {
	home := t.TempDir()
	cfg, err := config.Parse(`
[[profile]]
name = "antigravity"
command = "agy"
[[profile]]
name = "agy2"
command = "agy"
`, home)
	if err != nil {
		t.Fatal(err)
	}
	p := New(Deps{Paths: paths.For(home, "x"), Config: cfg, Tmux: tmux.New("argus-ui-test-missing")})
	now := time.Now()
	p.agents = []agent{{ID: "a1", Profile: "antigravity"}, {ID: "a2", Profile: "agy2"}}
	p.usage["a1"] = usage.Info{FiveHour: &usage.Limit{Percent: 20, Resets: now.Add(4 * time.Hour)}, At: now}
	p.usage["a2"] = usage.Info{FiveHour: &usage.Limit{Percent: 30, Resets: now.Add(4 * time.Hour)}, At: now}
	foot := func() string { return visible(strings.Join(p.statsLines(44), "\n")) }
	if strings.Contains(foot(), "img") {
		t.Fatalf("nothing spent, quota fine: no extra line: %q", foot())
	}
	p.meters["_meter.img"] = usage.Meter{Label: "img", Tool: "agy", Currency: "$", Day: now.Format("2006-01-02"),
		SpentDay: 1.5, Month: now.Format("2006-01"), SpentMonth: 3.25, LimitDay: 2}
	p.imgQuota = usage.ImageQuota{Out: true, At: now, Back: now.Add(3*time.Hour + 12*time.Minute + 30*time.Second)}
	got := foot()
	want := "$1.50 " + i18n.T("list.today") + " · " + i18n.T("list.month") + " 3.25"
	if strings.Count(got, want) != 1 || strings.Count(got, i18n.T("list.imgQuota")+" ↻3h12") != 1 {
		t.Fatalf("spend and quota once, under the first agy account: %q", got)
	}
	for _, l := range p.statsLines(44) {
		if width(visible(l)) != 44 || strings.Contains(visible(l), "…") {
			t.Fatalf("fits the panel uncut: %q", visible(l))
		}
	}
	// Past its reset the quota warning goes; a meter from last month too.
	p.imgQuota.Back = now.Add(-time.Minute)
	p.meters["_meter.img"] = usage.Meter{Label: "img", Tool: "agy", Day: "2001-01-01", Month: "2001-01", SpentMonth: 9}
	if got := foot(); strings.Contains(got, "↻3h") || strings.Contains(got, "img") {
		t.Fatalf("stale extras are hidden: %q", got)
	}
}

func TestScreenTail(t *testing.T) {
	rule := strings.Repeat("─", 40)
	screen := []string{"● Done.", "", "", "  details", rule, "❯ ", rule, "  ⏵⏵ auto mode on", "", ""}
	got := screenTail(screen, 10)
	if strings.Join(got, "|") != "● Done.||  details" {
		t.Fatalf("screenTail: %q", got)
	}
}

func TestTimelineRows(t *testing.T) {
	base := time.Date(2026, 11, 23, 9, 0, 0, 0, time.Local)
	ev := []stateEvent{
		{ID: "a", Name: "api", State: status.Working, At: base.Unix()},
		{ID: "a", State: status.Waiting, At: base.Add(30 * time.Minute).Unix()},
		{ID: "a", State: status.Working, At: base.Add(40 * time.Minute).Unix()},
		{ID: "b", Name: "idle", State: status.Idle, At: base.Unix()},
		{ID: "a", State: stClosed, At: base.Add(time.Hour).Unix()},
	}
	rows := timelineRows(ev, base.Add(2*time.Hour), map[string]bool{"b": true})
	if len(rows) != 1 || rows[0].name != "api" || rows[0].waited != 10*time.Minute {
		t.Fatalf("rows: %+v", rows)
	}
	if st := rows[0].stateAt(base.Add(31*time.Minute), base.Add(35*time.Minute)); st != status.Waiting {
		t.Fatalf("stateAt: %q", st)
	}
	if st := rows[0].stateAt(base.Add(70*time.Minute), base.Add(80*time.Minute)); st != "" {
		t.Fatalf("after closing: %q", st)
	}
}

func TestOverviewFits(t *testing.T) {
	p := testPanel(t)
	now := time.Now()
	p.agents = []agent{
		{ID: "a1", Dir: "/p/api", Profile: "personal", Status: status.Working, Since: now},
		{ID: "a2", Dir: "/p/web", Profile: "personal", Status: status.Waiting, Since: now},
		{ID: "a3", Dir: "/p/web", Profile: "personal", Status: status.Done, Since: now},
	}
	p.rebuildItems("")
	p.screens["a2"] = []string{"Do you want to proceed?", "❯ 1. Yes", "  2. No"}
	for _, size := range [][2]int{{60, 20}, {130, 30}, {204, 54}} {
		p.w, p.h = size[0], size[1]
		out := p.viewOverview()
		if len(out) != p.h {
			t.Fatalf("%v: %d lines", size, len(out))
		}
		for _, l := range out {
			if width(visible(l)) > p.w {
				t.Fatalf("%v: line too wide (%d): %q", size, width(visible(l)), visible(l))
			}
		}
		if all := visible(strings.Join(out, "\n")); !strings.Contains(all, "1. Yes") {
			t.Fatalf("%v: the waiting session's question shows", size)
		}
	}
	// Two columns at 130: the second tile is to the right of the first.
	p.w, p.h = 130, 30
	p.viewOverview()
	p.clickTile(0, p.ov.tileW+p.ov.gap+3)
	if p.ovSel != 1 {
		t.Fatalf("click selects the tile: %d", p.ovSel)
	}
}
