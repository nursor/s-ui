//go:build !windows

package nginx

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alireza0/s-ui/internal/testnginx"
)

func testManager(t *testing.T, body string) (*Manager, string) {
	t.Helper()
	dir := testnginx.Install(t, body)
	return NewManager(), dir
}

// waitUntil polls cond for up to five seconds and returns the moment it
// holds. The budget is a ceiling, not the wait: a loaded or -race host, or
// one that assesses a new executable before its first run (macOS, ~0.5 s).
func waitUntil(cond func() bool) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

func outputHas(m *Manager, line string) bool {
	return outputCount(m, line) > 0
}

// outputCount counts the lines equal to line in the current run: Start
// clears the ring, so nothing of a previous run's is in it.
func outputCount(m *Manager, line string) int {
	n := 0
	for _, l := range m.LastOutput(50) {
		if l == line {
			n++
		}
	}
	return n
}

// groupGone reports whether nothing is left in the process group, the
// sleep the fake scripts leave behind included.
func groupGone(pgid int) bool {
	return syscall.Kill(-pgid, 0) == syscall.ESRCH
}

func TestManagerLifecycle(t *testing.T) {
	m, _ := testManager(t, testnginx.Foreground)
	t.Cleanup(func() { _ = m.Stop() })

	if ok, reason := m.Available(); !ok {
		t.Fatalf("manager is unavailable: %s", reason)
	}
	if err := m.Test(); err != nil {
		t.Fatalf("Test: %v", err)
	}
	if err := m.Reload(); err != ErrNotRunning {
		t.Fatalf("Reload before Start: %v, want ErrNotRunning", err)
	}
	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := m.Start(); err != ErrAlreadyRunning {
		t.Errorf("second Start: %v, want ErrAlreadyRunning", err)
	}
	if !waitUntil(func() bool { return outputHas(m, "started") }) {
		t.Errorf("nginx output never reached the ring buffer: %v", m.LastOutput(50))
	}
	st := m.Status()
	if !st.Running || st.Pid <= 0 || st.StartedAt == 0 {
		t.Errorf("Status after Start: %+v", st)
	}
	m.mu.Lock()
	pgid := m.pgid
	m.mu.Unlock()

	if err := m.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if st = m.Status(); st.LastReloadAt == 0 {
		t.Error("Reload was not recorded in Status")
	}
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	st = m.Status()
	if st.Running || st.Pid != 0 || st.LastExitError != "" {
		t.Errorf("Status after a clean Stop: %+v", st)
	}
	if !waitUntil(func() bool { return groupGone(pgid) }) {
		t.Errorf("process group %d survived Stop", pgid)
	}
	if err := m.Reload(); err != ErrNotRunning {
		t.Errorf("Reload after Stop: %v, want ErrNotRunning", err)
	}
	if err := m.Stop(); err != nil {
		t.Errorf("Stop when not running: %v", err)
	}
}

func TestManagerStartConfirmed(t *testing.T) {
	// Start's nil means fork went well; a master that cannot bind dies within
	// milliseconds, and only watching the run for a grace sees it.
	t.Run("a master that dies inside the grace is the start's error", func(t *testing.T) {
		// The grace here is exitWait, not the 50 ms of the next case: this
		// is the fake's first exec, and a host that assesses a new
		// executable before running it (macOS syspolicyd, ~0.5 s) holds the
		// script's first line past any tighter grace. In the service the
		// fake is warm by the time Start runs -- -t ran it first. The
		// grace only bounds the wait if the master never dies; the death
		// itself ends it at once.
		m, _ := testManager(t, testnginx.BindFail)
		err := m.StartConfirmed(exitWait)
		if !errors.Is(err, ErrDiedOnStart) || !strings.Contains(err.Error(), "Address already in use") {
			t.Errorf("StartConfirmed = %v; want ErrDiedOnStart carrying the emerg line", err)
		}
		if m.Running() {
			t.Error("the dead master is still reported as running")
		}
	})
	t.Run("a master alive after the grace is started", func(t *testing.T) {
		m, _ := testManager(t, testnginx.Foreground)
		t.Cleanup(func() { _ = m.Stop() })
		begin := time.Now()
		if err := m.StartConfirmed(50 * time.Millisecond); err != nil {
			t.Fatalf("StartConfirmed: %v", err)
		}
		if elapsed := time.Since(begin); elapsed > 2*time.Second {
			t.Errorf("StartConfirmed took %s, want about the grace", elapsed)
		}
		if !m.Running() {
			t.Error("the master is not reported as running")
		}
	})
	t.Run("a Start that fails is returned as it was", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir()) // no nginx anywhere
		m := NewManager()
		if err := m.StartConfirmed(50 * time.Millisecond); !errors.Is(err, ErrUnavailable) {
			t.Errorf("StartConfirmed without nginx = %v, want ErrUnavailable", err)
		}
	})
}

// The ring is per run. The card's log under a healthy pid must not show the
// previous master's [emerg] lines -- e2e round 3 found twelve, from two dead
// masters -- so Start clears it before the new pump can write.
func TestManagerStartClearsTheOutputRing(t *testing.T) {
	m, dir := testManager(t, testnginx.BindFail)
	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !waitUntil(func() bool { return !m.Running() }) {
		t.Fatal("the first master never died")
	}
	if got := strings.Join(m.LastOutput(50), "\n"); !strings.Contains(got, "Address already in use") {
		t.Fatalf("the first run's lines are not in the ring, so the test would prove nothing: %q", got)
	}
	testnginx.SetBody(t, dir, testnginx.Quiet)
	if err := m.Start(); err != nil {
		t.Fatalf("Start again: %v", err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	if got := m.LastOutput(50); len(got) != 0 {
		t.Errorf("the previous run's lines are still in the ring after Start: %q", got)
	}
}

// The dying line StartConfirmed reports, and the one the card shows, are the
// dead master's own. A master that dies without printing used to be reported
// with the previous master's last line -- e2e round 3: one from 1.5 minutes
// and another pid ago.
func TestManagerDyingLineIsTheDeadMasterOwn(t *testing.T) {
	const noise = "old noise from the previous master"
	runNoise := func(t *testing.T) (*Manager, string) {
		t.Helper()
		m, dir := testManager(t, "echo "+noise+"\nexit 3\n")
		if err := m.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if !waitUntil(func() bool { return !m.Running() }) {
			t.Fatal("the previous master never died")
		}
		return m, dir
	}
	t.Run("a master that dies with words of its own is reported with them", func(t *testing.T) {
		m, dir := runNoise(t)
		testnginx.SetBody(t, dir, testnginx.BindFail)
		err := m.StartConfirmed(exitWait)
		if !errors.Is(err, ErrDiedOnStart) || !strings.Contains(err.Error(), "Address already in use") || strings.Contains(err.Error(), noise) {
			t.Errorf("StartConfirmed = %v; want ErrDiedOnStart with the new master's line and none of the old", err)
		}
		if st := m.Status(); !strings.Contains(st.LastExitError, "Address already in use") || strings.Contains(st.LastExitError, noise) {
			t.Errorf("LastExitError = %q; want the dead master's own line", st.LastExitError)
		}
	})
	t.Run("a master that dies silent is not reported with the previous one's words", func(t *testing.T) {
		m, dir := runNoise(t)
		testnginx.SetBody(t, dir, "exit 3\n")
		err := m.StartConfirmed(exitWait)
		if !errors.Is(err, ErrDiedOnStart) || strings.Contains(err.Error(), noise) {
			t.Errorf("StartConfirmed = %v; want ErrDiedOnStart without the previous master's line", err)
		}
		if st := m.Status(); strings.Contains(st.LastExitError, noise) {
			t.Errorf("LastExitError = %q; carries the previous master's line", st.LastExitError)
		}
	})
}

func TestManagerStopKillsAStubbornMaster(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the exit delay")
	}
	m, _ := testManager(t, testnginx.Stubborn)
	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	if !waitUntil(func() bool { return outputHas(m, "started") }) {
		t.Fatalf("nginx never started: %v", m.LastOutput(50))
	}
	m.mu.Lock()
	pgid := m.pgid
	m.mu.Unlock()

	stopped := make(chan error, 1)
	begin := time.Now()
	go func() { stopped <- m.Stop() }()

	// While the stop is in flight nothing may start or reload: a new
	// process's bookkeeping would be wiped by the stop's cleanup.
	if !waitUntil(func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.stopping
	}) {
		t.Fatal("Stop never marked the manager as stopping")
	}
	if err := m.Start(); err != ErrStopping {
		t.Errorf("Start during Stop: %v, want ErrStopping", err)
	}
	if err := m.Reload(); err != ErrStopping {
		t.Errorf("Reload during Stop: %v, want ErrStopping", err)
	}
	// Status must answer while Stop waits on the process.
	answer := make(chan Status, 1)
	go func() { answer <- m.Status() }()
	select {
	case <-answer:
	case <-time.After(time.Second):
		t.Fatal("Status blocked while Stop was in flight")
	}

	if err := <-stopped; err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(begin); elapsed < 4*time.Second || elapsed > 12*time.Second {
		t.Errorf("Stop took %s, want about the %s exit delay", elapsed, exitWait)
	}
	st := m.Status()
	if st.Running {
		t.Error("nginx is still running after Stop")
	}
	if !strings.Contains(st.LastExitError, "已强制结束") {
		t.Errorf("a forced kill was not reported: %q", st.LastExitError)
	}
	// Only the group SIGKILL clears the sleep the script left behind.
	if !waitUntil(func() bool { return groupGone(pgid) }) {
		t.Errorf("process group %d survived Stop", pgid)
	}
}

func TestManagerNoticesAKilledMasterWhileAWorkerHoldsThePipe(t *testing.T) {
	m, _ := testManager(t, testnginx.Orphan)
	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	if !waitUntil(func() bool { return outputHas(m, "started") }) {
		t.Fatalf("nginx never started: %v", m.LastOutput(50))
	}
	m.mu.Lock()
	pid, pgid := m.pid, m.pgid
	m.mu.Unlock()

	// Only the master dies; the worker lives on, holding the pipe -- and for
	// a real nginx the port. This is `kill -9` on the master from outside.
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// Noticed at once, not when WaitDelay gives up on the pipe.
	if !waitUntil(func() bool { return !m.Running() }) {
		t.Fatalf("the kill was not noticed within the wait window: %+v", m.Status())
	}
	st := m.Status()
	if !strings.Contains(st.LastExitError, "signal: killed") || !strings.Contains(st.LastExitError, "started") {
		t.Errorf("exit report lacks the signal or the last output: %q", st.LastExitError)
	}
	// The worker went with the group, and done waited for it.
	if !waitUntil(func() bool { return groupGone(pgid) }) {
		t.Errorf("process group %d survived the crash", pgid)
	}

	// A restart right after finds the port free, and a stop with the worker
	// holding the pipe no longer sits out the exit delay either. The new
	// run's "started" is the readiness signal -- the ring was cleared at
	// Start, so one line means this master's -- because Start sets pid
	// itself, and Status would answer with it before the master has run a
	// single line.
	if err := m.Start(); err != nil {
		t.Fatalf("Start after the crash: %v", err)
	}
	if !waitUntil(func() bool { return outputHas(m, "started") }) {
		t.Fatal("the restart never came up")
	}
	begin := time.Now()
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(begin); elapsed > 2*time.Second {
		t.Errorf("Stop took %s with a worker holding the pipe, want well under the %s exit delay", elapsed, exitWait)
	}
}

func TestManagerReportsAnUnexpectedExit(t *testing.T) {
	m, dir := testManager(t, "echo boom\nexit 3")
	if err := m.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !waitUntil(func() bool { return !m.Running() }) {
		t.Fatal("the exit was never noticed")
	}
	st := m.Status()
	if !strings.Contains(st.LastExitError, "exit status 3") || !strings.Contains(st.LastExitError, "boom") {
		t.Errorf("exit report lacks the status or the last output: %q", st.LastExitError)
	}

	// A restart clears it: the card must not show a crash that is over.
	testnginx.SetBody(t, dir, testnginx.Foreground)
	if err := m.Start(); err != nil {
		t.Fatalf("Start again: %v", err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	if st = m.Status(); st.LastExitError != "" {
		t.Errorf("the old exit error survived a restart: %q", st.LastExitError)
	}
}

func TestManagerTestReportsTheVerdict(t *testing.T) {
	m, dir := testManager(t, testnginx.Foreground)
	testnginx.Reject(t, dir)
	err := m.Test()
	if err == nil || !strings.Contains(err.Error(), "nginx -t") || !strings.Contains(err.Error(), `unknown "stream" directive`) {
		t.Errorf("Test with a bad config: %v, want the nginx stderr", err)
	}
	testnginx.Accept(t, dir)
	if err := m.Test(); err != nil {
		t.Errorf("Test after the config was fixed: %v", err)
	}
}

func TestManagerUnavailableWithoutNginx(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	m := NewManager()
	if ok, reason := m.Available(); ok || reason != "nginx not found in PATH" {
		t.Fatalf("Available = %v, %q", ok, reason)
	}
	for name, call := range map[string]func() error{
		"Start":  m.Start,
		"Test":   m.Test,
		"Reload": m.Reload,
		"Stop":   m.Stop,
	} {
		if err := call(); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s without nginx: %v, want ErrUnavailable", name, err)
		}
	}
	st := m.Status()
	if st.Available || st.UnavailableReason == "" {
		t.Errorf("Status without nginx: %+v", st)
	}
	if st.LastOutput == nil {
		t.Error("Status.LastOutput is nil; the page expects a list")
	}
}

func TestRingBuffer(t *testing.T) {
	t.Run("a burst keeps every complete line", func(t *testing.T) {
		// 60 lines of 100 bytes in one Write: 6000 bytes, past the 4096 cap
		// on the pending tail. exec's copying goroutine coalesces bursts
		// like this.
		r := newRingBuffer(200)
		var burst strings.Builder
		for i := 0; i < 60; i++ {
			fmt.Fprintf(&burst, "line %094d\n", i)
		}
		if burst.Len() != 6000 {
			t.Fatalf("burst is %d bytes, want 6000", burst.Len())
		}
		if _, err := r.Write([]byte(burst.String())); err != nil {
			t.Fatal(err)
		}
		got := r.Last(100)
		if len(got) != 60 {
			t.Fatalf("Last(100) kept %d of the 60 complete lines: %q", len(got), got)
		}
		for i, line := range got {
			if want := fmt.Sprintf("line %094d", i); line != want {
				t.Errorf("line %d = %q, want %q", i, line, want)
			}
		}
	})

	t.Run("splits on newline, trims CR, skips empty lines", func(t *testing.T) {
		r := newRingBuffer(200)
		r.Write([]byte("one\r\n\n\nthree\r\n\n"))
		if got := r.Last(100); !slices.Equal(got, []string{"one", "three"}) {
			t.Errorf("Last(100) = %q, want [one three]", got)
		}
	})

	t.Run("holds a line until its newline arrives", func(t *testing.T) {
		r := newRingBuffer(200)
		r.Write([]byte("part"))
		if got := r.Last(10); len(got) != 0 {
			t.Errorf("a line without a newline was emitted early: %q", got)
		}
		r.Write([]byte("ial line\n"))
		if got := r.Last(10); !slices.Equal(got, []string{"partial line"}) {
			t.Errorf("Last(10) = %q, want [partial line]", got)
		}
	})

	t.Run("Last returns the newest lines oldest first", func(t *testing.T) {
		r := newRingBuffer(200)
		for i := 1; i <= 8; i++ {
			fmt.Fprintf(r, "%d\n", i)
		}
		if got := r.Last(5); !slices.Equal(got, []string{"4", "5", "6", "7", "8"}) {
			t.Errorf("Last(5) = %q, want the newest five, oldest first", got)
		}
		for _, n := range []int{0, -1} {
			if got := r.Last(n); got == nil || len(got) != 0 {
				t.Errorf("Last(%d) = %#v, want an empty non-nil slice", n, got)
			}
		}
		// The ring itself drops the oldest lines past its cap.
		small := newRingBuffer(3)
		for i := 1; i <= 5; i++ {
			fmt.Fprintf(small, "%d\n", i)
		}
		if got := small.Last(5); !slices.Equal(got, []string{"3", "4", "5"}) {
			t.Errorf("a ring of 3 kept %q after five lines, want [3 4 5]", got)
		}
	})

	t.Run("bounds an unterminated tail", func(t *testing.T) {
		r := newRingBuffer(200)
		if _, err := r.Write([]byte(strings.Repeat("x", 10*1024))); err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		pending := len(r.pending)
		r.mu.Unlock()
		if pending > 4096 {
			t.Errorf("pending is %d bytes after a 10 KB write with no newline, want at most 4096", pending)
		}
		if got := r.Last(10); len(got) != 0 {
			t.Errorf("an unterminated write produced lines: %q", got)
		}
	})

	t.Run("Clear empties the ring and the pending tail", func(t *testing.T) {
		r := newRingBuffer(200)
		r.Write([]byte("one\npart"))
		r.Clear()
		if got := r.Last(10); got == nil || len(got) != 0 {
			t.Errorf("Last(10) after Clear = %#v, want an empty non-nil slice", got)
		}
		// What the next run prints stands on its own, not glued to a stale tail.
		r.Write([]byte("ial two\n"))
		if got := r.Last(10); !slices.Equal(got, []string{"ial two"}) {
			t.Errorf("Last(10) after Clear and a write = %q, want the new line alone", got)
		}
	})
}
