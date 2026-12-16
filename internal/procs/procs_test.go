package procs

import (
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestShells(t *testing.T) {
	all := []Proc{
		{1, 0, "tmux", 0},
		{10, 1, "claude", 0},
		{11, 10, "node", 0}, // an MCP server
		{12, 10, "zsh", 0},  // a background command
		{13, 12, "docker", 0},
		{14, 12, "zsh", 0},  // inside it: not another one
		{15, 10, "bash", 0}, // a second background command
		{20, 1, "sh", 0},    // a session started through sh -c
		{21, 20, "claude", 0},
		{22, 21, "zsh", 0},
	}
	if n := Shells(all, 10); n != 2 {
		t.Fatalf("claude: %d shells, want 2", n)
	}
	if n := Shells(all, 20); n != 1 {
		t.Fatalf("sh -c claude: %d shells, want 1", n)
	}
	if n := Shells(all, 11); n != 0 {
		t.Fatalf("MCP server: %d", n)
	}
}

func TestCountReadsTheTable(t *testing.T) {
	if _, ok := Count([]int{1}); !ok {
		t.Skip("no process table here")
	}
}

func TestUsageOfThisProcess(t *testing.T) {
	tb, ok := Read()
	if !ok {
		t.Skip("no process table here")
	}
	me := os.Getpid()
	if tree := tb.Tree(os.Getppid()); !contains(tree, me) {
		t.Fatalf("the parent's tree has this process: %v", tree)
	}
	// Busy long enough to show: Linux counts CPU in 10 ms ticks.
	busy := 0
	for end := time.Now().Add(60 * time.Millisecond); time.Now().Before(end); {
		for i := 0; i < 100_000; i++ {
			busy += i % 7
		}
	}
	cpu, rss, ok := Usage(me)
	if !ok || cpu == 0 || rss < 1<<20 {
		t.Fatalf("usage: cpu=%d rss=%d ok=%v (%d)", cpu, rss, ok, busy)
	}
}

func contains(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// Claude Code's helper wrapper (a git fsmonitor daemon kept for the
// session's life) is not a background command; its own commands are.
func TestHelperNotCounted(t *testing.T) {
	all := []Proc{
		{10, 1, "claude", 0},
		{11, 10, "sh", 5}, // the wrapper
		{12, 11, "git", 0},
		{13, 11, "sh", 0},  // its stopper subshell
		{14, 10, "zsh", 0}, // a background command
		{15, 14, "sleep", 0},
	}
	skip := func(p Proc) bool { return p.PID == 11 }
	if n := countShells(all, 10, skip); n != 1 {
		t.Fatalf("the command only: %d", n)
	}
	if !isHelper([]string{"/bin/sh", "-c", `exec 3<&0; "$@" & watcher=$!; (read -r _ <&3; kill 0) & stopper=$!; wait $watcher; kill $stopper`, "sh", "/usr/bin/git", "fsmonitor--daemon", "run"}) {
		t.Fatal("the wrapper is a helper")
	}
	for _, argv := range [][]string{
		{"/bin/zsh", "-c", "source snapshot.sh && sleep 25"},
		{"/bin/sh", "-c", "sleep 5"},
		{"/bin/sh"},
	} {
		if isHelper(argv) {
			t.Fatalf("not a helper: %q", argv)
		}
	}
	// kern.procargs2: argc, path, padding, argv, then the environment.
	buf := append([]byte{3, 0, 0, 0}, "/bin/sh\x00\x00\x00\x00/bin/sh\x00-c\x00exec 3<&0; x\x00HOME=/x\x00"...)
	if got := parseProcArgs(buf); !slices.Equal(got, []string{"/bin/sh", "-c", "exec 3<&0; x"}) {
		t.Fatalf("procargs2: %q", got)
	}
	if parseProcArgs([]byte{1}) != nil {
		t.Fatal("short buffer")
	}
}

// With real processes: the wrapper under this test is left out, a plain
// sh -c is counted.
func TestHelperLive(t *testing.T) {
	if _, ok := Read(); !ok {
		t.Skip("no process table here")
	}
	wrap := exec.Command("/bin/sh", "-c", helperScript+` (read -r _ <&3; kill 0) & stopper=$!; wait $watcher; kill $stopper`, "sh", "sleep", "30")
	in, _ := wrap.StdinPipe()
	plain := exec.Command("/bin/sh", "-c", "sleep 30; :")
	for _, c := range []*exec.Cmd{wrap, plain} {
		// Its own group: the wrapper ends with kill 0, which would take
		// this test (and whatever shares its group) with it.
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); _ = c.Wait() }()
	}
	defer in.Close()
	time.Sleep(200 * time.Millisecond)
	tb, _ := Read()
	if n := tb.Shells(os.Getpid()); n != 1 {
		t.Fatalf("only the plain sh -c: %d", n)
	}
	if n := Shells(tb.all, os.Getpid()); n != 2 {
		t.Fatalf("without the check both count: %d", n)
	}
}
