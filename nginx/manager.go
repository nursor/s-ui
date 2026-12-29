package nginx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/s-ui/config"
)

var (
	ErrNotRunning     = errors.New("nginx is not running")
	ErrAlreadyRunning = errors.New("nginx is already running")
	ErrStopping       = errors.New("nginx is stopping, try again in a few seconds")
	ErrUnavailable    = errors.New("nginx is not available")
	// ErrDiedOnStart is StartConfirmed's answer when the master exits inside
	// its grace: it came up and died -- on a port it could not bind, say --
	// and the error carries the master's last output.
	ErrDiedOnStart = errors.New("nginx exited right after starting")
)

const (
	// exitWait is how long nginx gets between SIGTERM and SIGKILL. nginx
	// shuts down fast on SIGTERM -- it drops every stream session at once
	// -- so anything still alive after this is a hung master.
	exitWait = 5 * time.Second
	// drainWait bounds how long wait sits on the output pump after Wait has
	// returned. The pipe's last holder is the last worker, which the group
	// kill a moment earlier reaches, so the pump ends within milliseconds.
	// One it cannot reach -- a worker stuck in uninterruptible I/O, its
	// SIGKILL pending -- holds the pipe until it wakes, and the Stop a
	// restart begins with must not hang on it.
	drainWait = 2 * time.Second
	// stopWait bounds Stop when done has not closed by itself: a hung
	// master's WaitDelay kill plus the longest pump wait. exitWait already
	// covers the slow case, so this is a ceiling, not the norm. Past it Stop
	// kills the group and waits on done with no bound -- a wait of
	// scheduling slack at most, since WaitDelay guarantees Wait returns
	// once the process is gone and the pump is bounded by drainWait.
	stopWait = exitWait + drainWait
)

// Status is what the SNI page shows.
type Status struct {
	Available         bool     `json:"available"`
	UnavailableReason string   `json:"unavailableReason"`
	Running           bool     `json:"running"`
	Pid               int      `json:"pid"`
	StartedAt         int64    `json:"startedAt"`    // unix seconds, 0 when not running
	LastReloadAt      int64    `json:"lastReloadAt"` // unix seconds, 0 never
	LastExitError     string   `json:"lastExitError"`
	LastOutput        []string `json:"lastOutput"`
}

// ringBuffer keeps the tail of nginx's output. It is the io.Writer the pump
// in Start copies the process's stdout and stderr into, through one pipe
// for both, so one pump writes per run. The mutex stays because an
// io.Writer does not control its callers: a pump that wait gave up on --
// drainWait -- can outlive its run and write alongside the next run's.
type ringBuffer struct {
	mu      sync.Mutex
	pending []byte
	lines   []string
	max     int
}

func newRingBuffer(max int) *ringBuffer {
	return &ringBuffer{max: max, lines: make([]string, 0, max)}
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append(r.pending, p...)
	for {
		i := bytes.IndexByte(r.pending, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(r.pending[:i]), "\r")
		r.pending = r.pending[i+1:]
		if line == "" {
			continue
		}
		r.lines = append(r.lines, line)
		if len(r.lines) > r.max {
			r.lines = r.lines[len(r.lines)-r.max:]
		}
	}
	// A process that logs without a newline forever must not grow this.
	// Only the incomplete tail is cut; a complete line is never dropped
	// here, the ring above is what bounds those.
	if len(r.pending) > 4096 {
		r.pending = r.pending[len(r.pending)-1024:]
	}
	return len(p), nil
}

// Last returns up to n most recent lines, oldest first; never nil.
func (r *ringBuffer) Last(n int) []string {
	if n <= 0 {
		return []string{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if n > len(r.lines) {
		n = len(r.lines)
	}
	out := make([]string, n)
	copy(out, r.lines[len(r.lines)-n:])
	return out
}

func (r *ringBuffer) LastLine() string {
	lines := r.Last(1)
	if len(lines) == 0 {
		return ""
	}
	return lines[0]
}

// Clear empties the ring and the pending tail: a new run starts with an
// empty log, so what is shown and reported is that run's alone.
func (r *ringBuffer) Clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.lines)
	r.lines = r.lines[:0]
	r.pending = nil
}

// Manager runs one nginx master in the foreground as a child of this
// process and talks to it with signals: SIGHUP reloads, SIGTERM stops.
type Manager struct {
	binPath  string
	confPath string

	available         bool
	unavailableReason string

	mu            sync.Mutex // guards the fields below; no waiting while held
	cmd           *exec.Cmd
	cancel        context.CancelFunc
	done          chan struct{} // closed by the wait goroutine once it has recorded the exit
	running       bool
	stopping      bool // the exit in progress was asked for by Stop
	pid           int
	pgid          int
	startedAt     time.Time
	lastReloadAt  time.Time
	lastExitError string

	// out holds the current run's output -- Start clears it, so the card's
	// log and the dying line StartConfirmed reports are this master's, not a
	// previous one's. The lines before a crash stay readable until the next
	// start.
	out *ringBuffer
}

// NewManager looks for nginx and the config directory once; neither changes
// while the panel runs, and the page shows the reason when one is missing
// (a non-Docker install, say).
func NewManager() *Manager {
	m := &Manager{confPath: config.GetNginxConfPath(), out: newRingBuffer(200), available: true}
	if p, err := exec.LookPath("nginx"); err == nil {
		m.binPath = p
	} else {
		m.available, m.unavailableReason = false, "nginx not found in PATH"
		return m
	}
	if dir := filepath.Dir(m.confPath); dir != "" {
		if _, err := os.Stat(dir); err != nil {
			m.available, m.unavailableReason = false, fmt.Sprintf("config dir does not exist: %s", dir)
		}
	}
	return m
}

func (m *Manager) Available() (bool, string) {
	return m.available, m.unavailableReason
}

// ConfPath is the file Render's output goes to and nginx's main config
// includes.
func (m *Manager) ConfPath() string {
	return m.confPath
}

func (m *Manager) unavailableErr() error {
	return fmt.Errorf("%w: %s", ErrUnavailable, m.unavailableReason)
}

// Test runs nginx -t: nginx parses its whole main config, the included
// confPath among it, and opens what the config names. That includes binding
// the listen sockets: EADDRINUSE is the one bind error -t tolerates -- a
// port someone else holds is Start's to report, not Test's -- while any
// other, EACCES on a privileged port say, fails here. It also creates the
// pid and log files, empty, and leaves them behind; it never serves. The
// error carries nginx's stderr. It runs inside an HTTP handler and under
// the apply lock, so a hang here would block every apply -- hence the
// timeout.
func (m *Manager) Test() error {
	if !m.available {
		return m.unavailableErr()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, m.binPath, "-t").CombinedOutput()
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		return errors.New("nginx -t timed out after 10s")
	}
	if err != nil {
		return fmt.Errorf("nginx -t: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Start runs nginx in the foreground. The master becomes its own process
// group so the workers can be taken down with it.
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.available {
		return m.unavailableErr()
	}
	if m.stopping {
		// The stop's cleanup would wipe this start's bookkeeping and leave
		// an unsupervised nginx behind.
		return ErrStopping
	}
	if m.running {
		return ErrAlreadyRunning
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("starting nginx: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, m.binPath, "-g", "daemon off;")
	setProcessGroup(cmd)
	// SIGTERM is nginx's fast shutdown. SIGQUIT would be graceful: it waits
	// for live stream sessions, outlives exitWait, and the workers Go then
	// leaves behind go on holding the port.
	cmd.Cancel = func() error { return terminateCommand(cmd) }
	cmd.WaitDelay = exitWait
	// Output goes through a pipe this process owns rather than an io.Writer.
	// For a writer exec opens a pipe of its own and Wait sits on the copying
	// goroutine until every holder of the write end is gone -- and the
	// workers nginx forks inherit it. A master killed with SIGKILL was
	// reported only when WaitDelay closed that pipe, five seconds on, and a
	// restart inside the window raced the orphans for the port. With an
	// *os.File there is no goroutine and nothing for Wait to drain; the
	// pump below is ours, and wait bounds it.
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		cancel()
		return fmt.Errorf("starting nginx: %w", err)
	}
	// The parent's copy of the write end must go, or the pump never sees EOF.
	_ = pw.Close()
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		// A read error only means the pipe is gone; ringBuffer.Write splits
		// lines as they arrive, so what was read is in the ring.
		_, _ = io.Copy(m.out, pr)
		_ = pr.Close()
	}()
	m.cmd, m.cancel = cmd, cancel
	m.done = make(chan struct{})
	m.running, m.stopping = true, false
	m.pid, m.pgid = cmd.Process.Pid, cmd.Process.Pid
	m.startedAt = time.Now()
	m.lastExitError = ""
	// The ring is this run's alone: a stale [emerg] under a healthy pid, or
	// a dying line from another master, is a lie on the card. The previous
	// pump has returned by now -- wait sits on pumpDone before it closes
	// done, and every caller holds the apply lock -- or was given up on after
	// drainWait, and a stuck worker's late lines are nobody's to show either.
	m.out.Clear()
	go m.wait(cmd, m.done, pumpDone)
	return nil
}

// StartConfirmed is Start plus a watch on the run for grace. Start's nil only
// means fork and exec went well; a master that cannot bind dies within
// milliseconds -- too late for -t, which tolerates a busy port, and too early
// for the page to call it anything but a crash. When done closes inside the
// grace the exit is reported as the start's error, with the master's last
// output in it; past the grace the master is taken as up. Only Start paths
// use it: a reload is applied by the master on its own time, and there is
// nothing to watch. Callers hold the apply lock, so no other Start can
// replace done meanwhile.
func (m *Manager) StartConfirmed(grace time.Duration) error {
	if err := m.Start(); err != nil {
		return err
	}
	// done is read under the lock: it is the one Start just made, and nothing
	// else can replace it while the caller holds the apply lock.
	m.mu.Lock()
	done := m.done
	m.mu.Unlock()
	select {
	case <-done:
		// wait records the exit before it closes done, and the pump has
		// delivered the dying words by then; the ring has its own lock.
		last := m.out.LastLine()
		if last == "" {
			return ErrDiedOnStart
		}
		return fmt.Errorf("%w: %s", ErrDiedOnStart, last)
	case <-time.After(grace):
		return nil
	}
}

// wait reaps the master, clears the group it left behind and records the
// exit. It takes the lock only for the record -- never around Wait or the
// pump -- so a Stop waiting on done never waits on the lock.
func (m *Manager) wait(cmd *exec.Cmd, done chan struct{}, pumpDone <-chan struct{}) {
	err := cmd.Wait()
	// Only orphans can be left in the group: on a stop the master exits
	// last, after its workers; on a crash the workers outlive it and keep
	// the port. Killing them is what Stop would do next anyway, and here it
	// means done closes only once the port is on its way out. The group id
	// is the master's pid, which Wait has just reaped: a reused pid would
	// have to be allocated within the microseconds since.
	killGroup(cmd.Process.Pid)
	// The pipe's last holder is the last worker, so the pump's EOF is the
	// workers' exit -- and the dying words are in by then. drainWait is the
	// ceiling, for a worker the kill could not reach.
	select {
	case <-pumpDone:
	case <-time.After(drainWait):
	}
	m.mu.Lock()
	m.running = false
	stopping := m.stopping
	m.lastExitError = m.exitErrorLocked(err)
	if !stopping {
		// The card shows a crash, not a process; Stop's cleanup is not
		// coming on this path.
		m.pid, m.pgid, m.startedAt = 0, 0, time.Time{}
	}
	m.mu.Unlock()
	close(done)
}

// exitErrorLocked explains an exit for the status card. The last line is
// this run's: Start cleared the ring. A stop this process asked for is not
// an error -- not even when Wait reports it as one, which it does: once
// Cancel has run, Wait returns the context's error even for an exit 0.
func (m *Manager) exitErrorLocked(err error) string {
	if err == nil {
		return ""
	}
	if m.stopping {
		// exitWait passed with nginx still alive, and it had to be killed.
		// ErrWaitDelay guards a shape the stdio no longer has -- with an
		// *os.File there is no copying goroutine to overrun it -- and would
		// come back if stdio ever returned to an io.Writer.
		if killedBySigkill(err) || errors.Is(err, exec.ErrWaitDelay) {
			return fmt.Sprintf("nginx %s 内未退出，已强制结束", exitWait)
		}
		return ""
	}
	msg := "nginx exited: " + err.Error()
	if last := m.out.LastLine(); last != "" {
		msg += "; last output: " + last
	}
	return msg
}

// Reload tells the running master to re-read its configuration.
func (m *Manager) Reload() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.available {
		return m.unavailableErr()
	}
	if m.stopping {
		return ErrStopping
	}
	if !m.running {
		return ErrNotRunning
	}
	if err := reloadSignal(m.cmd); err != nil {
		return err
	}
	m.lastReloadAt = time.Now()
	return nil
}

// Stop terminates nginx and waits until it is gone, workers included. It
// answers nil when nginx is not running, and concurrent callers are fine:
// the later ones either wait on the same done or find nothing running. The
// one that finds nothing running returns before the first caller's cleanup
// -- and before stopping clears, so a Start from it right away can still
// get ErrStopping: a window of microseconds, not worth a second wait.
func (m *Manager) Stop() error {
	if !m.available {
		return m.unavailableErr()
	}
	m.mu.Lock()
	if !m.running {
		m.mu.Unlock()
		return nil
	}
	m.stopping = true
	m.cancel()
	done, pgid := m.done, m.pgid
	m.mu.Unlock()

	select {
	case <-done:
	case <-time.After(stopWait):
		// WaitDelay and drainWait bound wait at exactly stopWait, so done
		// is about to close; the kill is for the case that says otherwise.
		killGroup(pgid)
		<-done
	}

	m.mu.Lock()
	if m.done == done {
		m.cmd, m.cancel, m.done = nil, nil, nil
		m.pid, m.pgid = 0, 0
		m.startedAt = time.Time{}
		m.stopping = false
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Status{
		Available:         m.available,
		UnavailableReason: m.unavailableReason,
		Running:           m.running,
		Pid:               m.pid,
		StartedAt:         unixSec(m.startedAt),
		LastReloadAt:      unixSec(m.lastReloadAt),
		LastExitError:     m.lastExitError,
		LastOutput:        m.out.Last(20),
	}
}

// LastOutput returns up to n recent lines of the current run's nginx output,
// oldest first; empty right after a start.
func (m *Manager) LastOutput(n int) []string {
	return m.out.Last(n)
}

func unixSec(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
