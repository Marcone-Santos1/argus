// Package procs finds the shells a session left running in the background
// (Claude Code's run_in_background commands): they outlive the turn, so the
// session reads "done" while tests or builds are still going.
package procs

import (
	"strings"
	"sync"
)

// Proc is one process: its id, parent, short command name and start time
// (which tells a reused id apart).
type Proc struct {
	PID, PPID int
	Comm      string
	Start     int64
}

func isShell(comm string) bool {
	switch comm {
	case "zsh", "bash", "sh", "dash", "fish", "-zsh", "-bash":
		return true
	}
	return false
}

// Shells counts, under root, the shells started by a program that is not a
// shell itself (an agent running a command). Shells inside shells count once,
// and root does not count.
func Shells(all []Proc, root int) int { return countShells(all, root, nil) }

// countShells is Shells leaving out the shells skip says are not commands.
func countShells(all []Proc, root int, skip func(Proc) bool) int {
	kids := map[int][]Proc{}
	for _, p := range all {
		kids[p.PPID] = append(kids[p.PPID], p)
	}
	n := 0
	var walk func(pid int, parentShell bool, depth int)
	walk = func(pid int, parentShell bool, depth int) {
		if depth > 6 {
			return
		}
		for _, c := range kids[pid] {
			sh := isShell(c.Comm)
			if sh && !parentShell {
				if skip == nil || !skip(c) {
					n++
				}
				continue // what runs inside it is that one command
			}
			walk(c.PID, sh, depth+1)
		}
	}
	rootShell := false
	for _, p := range all {
		if p.PID == root {
			rootShell = isShell(p.Comm)
		}
	}
	walk(root, rootShell, 0)
	return n
}

// ---------- an agent's own helpers are not commands ----------
//
// Since 2.1.348 Claude Code keeps a git fsmonitor daemon under each session
// for as long as it runs, started through a /bin/sh wrapper that kills it
// when Claude Code's end of a pipe closes:
//
//	/bin/sh -c 'exec 3<&0; "$@" & watcher=$!; (read -r _ <&3; kill 0) & ...' sh git ... fsmonitor--daemon run
//
// Counted as a background command, it held every idle session "working"
// and kept it from hibernating. The commands Claude Code runs for the
// conversation (Bash, run_in_background, Monitor) go through the user's
// shell instead (zsh -c source <snapshot> ...), so the wrapper is only
// ever a helper.

// helperScript starts the wrapper's script.
const helperScript = `exec 3<&0; "$@" & watcher=$!;`

// isHelper: a shell's arguments are the wrapper's.
func isHelper(argv []string) bool {
	return len(argv) >= 3 && argv[1] == "-c" && strings.HasPrefix(argv[2], helperScript)
}

// helperCache remembers the answer for each process: its arguments are read
// once (one kernel call on macOS), not on each 2 s reading.
type helperCache struct {
	mu sync.Mutex
	m  map[[2]int64]bool // pid, start -> helper
}

var helpers = &helperCache{m: map[[2]int64]bool{}}

// helperCacheMax: past this, answers for processes gone are dropped.
const helperCacheMax = 64

func (h *helperCache) is(p Proc) bool {
	k := [2]int64{int64(p.PID), p.Start}
	h.mu.Lock()
	v, ok := h.m[k]
	h.mu.Unlock()
	if ok {
		return v
	}
	argv, err := args(p.PID)
	if err != nil {
		return false // gone, or not ours to read: count it, as before
	}
	v = isHelper(argv)
	h.mu.Lock()
	h.m[k] = v
	h.mu.Unlock()
	return v
}

// prune drops the answers for processes not in all.
func (h *helperCache) prune(all []Proc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.m) <= helperCacheMax {
		return
	}
	live := make(map[[2]int64]bool, len(all))
	for _, p := range all {
		live[[2]int64{int64(p.PID), p.Start}] = true
	}
	for k := range h.m {
		if !live[k] {
			delete(h.m, k)
		}
	}
}

// Table is one read of the process table.
type Table struct {
	all  []Proc
	kids map[int][]int
}

// Read reads the process table once (one sysctl on macOS, no child process).
func Read() (*Table, bool) {
	all, err := list()
	if err != nil {
		return nil, false
	}
	helpers.prune(all)
	t := &Table{all: all, kids: map[int][]int{}}
	for _, p := range all {
		t.kids[p.PPID] = append(t.kids[p.PPID], p.PID)
	}
	return t, true
}

// Shells is Shells(all, root) on this table, without the agents' own
// helpers (see isHelper).
func (t *Table) Shells(root int) int { return countShells(t.all, root, helpers.is) }

// Tree is root and every process under it.
func (t *Table) Tree(root int) []int {
	out := []int{root}
	for i := 0; i < len(out) && i < 4096; i++ {
		out = append(out, t.kids[out[i]]...)
	}
	return out
}

// Usage is a process's CPU time so far (ns) and resident memory (bytes).
func Usage(pid int) (cpu, rss uint64, ok bool) { return usage(pid) }

// Count returns the background shells under each root, reading the process
// table once. ok is false where it cannot be read.
func Count(roots []int) (map[int]int, bool) {
	all, err := list()
	if err != nil {
		return nil, false
	}
	out := make(map[int]int, len(roots))
	for _, r := range roots {
		out[r] = countShells(all, r, helpers.is)
	}
	return out, true
}

// parseProcArgs reads macOS's kern.procargs2 buffer: a 32-bit argc, the
// executable's path, NUL padding, then argc NUL-ended arguments. Kept here,
// with no build tag, so it is tested everywhere.
func parseProcArgs(b []byte) []string {
	if len(b) < 4 {
		return nil
	}
	argc := int(uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24)
	b = b[4:]
	i := 0
	for i < len(b) && b[i] != 0 { // the executable's path
		i++
	}
	for i < len(b) && b[i] == 0 {
		i++
	}
	var out []string
	for len(out) < argc && i < len(b) {
		j := i
		for j < len(b) && b[j] != 0 {
			j++
		}
		out = append(out, string(b[i:j]))
		i = j + 1
	}
	return out
}
