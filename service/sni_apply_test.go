package service

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/internal/testnginx"
	"github.com/alireza0/s-ui/nginx"
)

func readConf(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(b)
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

// nginxSaid reports whether line is among the last lines the fake printed.
// (The nginx package has outputHas on *nginx.Manager; this is the service
// package's equivalent, named differently so the two are not confused.)
func nginxSaid(s *SniService, line string) bool {
	for _, l := range s.manager.LastOutput(200) {
		if l == line {
			return true
		}
	}
	return false
}

func TestSniApplyStartsReloadsAndKeepsTheRunningConfig(t *testing.T) {
	s, dir := sniService(t)
	listenPort, err := s.GetSniListenPort()
	if err != nil {
		t.Fatal(err)
	}
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})

	result, err := s.Apply()
	if err != nil || !result.Applied || result.NginxError != "" || result.Warnings == nil {
		t.Fatalf("Apply = %+v, %v", result, err)
	}
	// The fake prints "started" only once its signal traps are in place; a
	// SIGHUP that lands before `trap '' HUP` was read kills it. Wait for the
	// line, or a slow CI turns the reload below into a crash.
	if !waitUntil(func() bool { return nginxSaid(s, "started") }) {
		t.Fatal("the fake nginx never reported its traps installed")
	}
	st, err := s.Status()
	if err != nil || !st.Running || st.Pid == 0 || !st.Enabled || st.ListenPort != listenPort || st.LastAppliedAt == 0 {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	pid := st.Pid
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "www.bing.com") {
		t.Errorf("the config on disk lacks the route:\n%s", conf)
	}
	if _, err := os.Stat(s.manager.ConfPath() + ".tmp"); !os.IsNotExist(err) {
		t.Error("the temp file survived the rename")
	}

	// A second apply reloads: same master, the reload recorded.
	addRoute(t, model.SniRoute{Enable: true, ServerName: "chat.bing.com", Target: "127.0.0.1:35005"})
	if result, err = s.Apply(); err != nil || !result.Applied {
		t.Fatalf("second Apply = %+v, %v", result, err)
	}
	st2, _ := s.Status()
	if st2.Pid != pid || st2.LastReloadAt == 0 {
		t.Errorf("a reload replaced the master or was not recorded: before %+v after %+v", st, st2)
	}
	before := readConf(t, s.manager.ConfPath())
	if !strings.Contains(before, "chat.bing.com") {
		t.Errorf("the reload did not follow the table:\n%s", before)
	}

	// A file nginx refuses is not left on disk, and the master keeps the
	// configuration it had. The stamp is a sentinel: the real ones are
	// seconds apart at most, which a "did not change" check cannot see.
	testnginx.Reject(t, dir)
	s.state.lastAppliedAt.Store(1)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.microsoft.com", Target: "127.0.0.1:35001"})
	result, err = s.Apply()
	if err == nil || result.Applied || !strings.Contains(result.NginxError, "nginx -t") {
		t.Fatalf("Apply with nginx -t failing = %+v, %v", result, err)
	}
	after := readConf(t, s.manager.ConfPath())
	if strings.Contains(after, "www.microsoft.com") {
		t.Errorf("the rejected config stayed on disk:\n%s", after)
	}
	if after != before {
		t.Errorf("the file nginx last accepted was not put back:\n%s", after)
	}
	if st3, _ := s.Status(); !st3.Running || st3.Pid != pid {
		t.Errorf("a failed apply took nginx down: %+v", st3)
	}
	if st3, _ := s.Status(); st3.LastAppliedAt != 1 {
		t.Errorf("a failed apply counted as applied: %+v", st3)
	}
	testnginx.Accept(t, dir)
	if result, err = s.Apply(); err != nil || !result.Applied {
		t.Errorf("Apply after the config was accepted again = %+v, %v", result, err)
	}
}

// A master that dies on its first bind -- a host nginx holding 443 beside
// the container under --network host, which nginx -t tolerates -- is not an
// applied start: the page gets nginx's last words instead of a green toast
// followed by a red chip. The file stays: it passed -t, the failure is the
// environment's.
func TestSniApplyReportsAMasterThatDiesOnStart(t *testing.T) {
	s, dir := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	testnginx.SetBody(t, dir, testnginx.BindFail)

	result, err := s.Apply()
	if err == nil || result.Applied || !strings.Contains(result.NginxError, "Address already in use") {
		t.Fatalf("Apply into a dying master = %+v, %v; want it refused with nginx's last output", result, err)
	}
	if st, _ := s.Status(); st.Running || st.LastAppliedAt != 0 {
		t.Errorf("a start that died counts as running or applied: %+v", st)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "www.bing.com") {
		t.Errorf("the config that passed -t was not kept:\n%s", conf)
	}
}

// A listen port another process holds passes nginx -t, and the master that
// then tries it prints [emerg] every 500 ms, five times, and dies at ~2.6 s
// -- past any honest start grace, so the green toast still preceded the red
// chip (e2e round 3: a host nginx on 443 beside the container). The port is
// probed before Start instead. The fake never binds, which is why this has
// to be a probe and why the fake starting fine is the red.
func TestSniApplyRefusesAListenPortAnotherProcessHolds(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	holder, err := net.Listen("tcp4", "0.0.0.0:0") // the probe binds 0.0.0.0 as well
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	port := holder.Addr().(*net.TCPAddr).Port
	if err := s.SetSniSettings(true, port, "", false); err != nil {
		t.Fatal(err)
	}

	result, err := s.Apply()
	if err == nil || result.Applied || !strings.Contains(result.NginxError, "listen port") || !strings.Contains(result.NginxError, strconv.Itoa(port)) {
		t.Fatalf("Apply onto a held port = %+v, %v; want it refused, naming the port", result, err)
	}
	if st, _ := s.Status(); st.Running || st.LastAppliedAt != 0 || len(st.LastOutput) != 0 {
		t.Errorf("nginx was started onto a held port: %+v", st)
	}
	if s.state.appliedPort.Load() != 0 {
		t.Errorf("a refused start stored the port as applied: %d", s.state.appliedPort.Load())
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "www.bing.com") {
		t.Errorf("the config that passed -t was not kept:\n%s", conf)
	}

	// Once the port is free, the same config applies.
	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply after the port was freed = %+v, %v; want applied", result, err)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, fmt.Sprintf("listen %d;", port)) {
		t.Errorf("the config on disk lacks the held port:\n%s", conf)
	}
	if got := s.state.appliedPort.Load(); got != int64(port) {
		t.Errorf("applied port after the start = %d; want %d", got, port)
	}
}

// A listen-port change reaches a running master through a reload, and nginx
// binds the new port on reload: when another process holds it, the master logs
// [emerg], keeps its old configuration and its old listener, and -t tolerated
// the port -- so the page said applied, lastAppliedAt advanced, with nginx
// still on the old port (e2e round 4). The changed port is probed before the
// signal; the refusal is the Start refusal's twin: the file stays, it passed
// -t, the master keeps the config it runs, and nothing counts as applied.
func TestSniApplyRefusesAChangedListenPortAnotherProcessHolds(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply = %+v, %v", result, err)
	}
	// The fake prints "started" only once its signal traps are in place; a
	// SIGHUP that lands before `trap '' HUP` was read kills it.
	if !waitUntil(func() bool { return nginxSaid(s, "started") }) {
		t.Fatal("the fake nginx never reported its traps installed")
	}
	before, _ := s.Status()
	// The stamp is a sentinel: the real ones are seconds apart at most, which
	// a "did not change" check cannot see.
	s.state.lastAppliedAt.Store(1)

	holder, err := net.Listen("tcp4", "0.0.0.0:0") // the probe binds 0.0.0.0 as well
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	port := holder.Addr().(*net.TCPAddr).Port
	if err := s.SetSniSettings(true, port, "", false); err != nil {
		t.Fatal(err)
	}

	result, err := s.Apply()
	if want := fmt.Sprintf("listen port %d is taken by another process", port); err == nil || result.Applied || !strings.Contains(result.NginxError, want) {
		t.Fatalf("Apply with the port changed onto a held one = %+v, %v; want it refused, naming the port", result, err)
	}
	after, _ := s.Status()
	if !after.Running || after.Pid != before.Pid || after.LastAppliedAt != 1 {
		t.Errorf("the refused reload touched the master or counted as applied: before %+v after %+v", before, after)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, fmt.Sprintf("listen %d;", port)) {
		t.Errorf("the config that passed -t was not kept:\n%s", conf)
	}

	// Once the port is free, the same config applies -- through a reload,
	// the master being up -- and the port is then the master's own.
	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply after the port was freed = %+v, %v; want applied", result, err)
	}
	if after, _ := s.Status(); !after.Running || after.Pid != before.Pid || after.LastAppliedAt == 1 {
		t.Errorf("the reload replaced the master or was not recorded: %+v", after)
	}
	// The master now runs this port: an apply that leaves it alone must not
	// probe it. The test holds it, as the probe would find the master itself.
	holder, err = net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply with the port unchanged = %+v, %v; want applied, the port not probed", result, err)
	}
}

// The port the master already holds is its own: a reload that leaves the port
// alone must not probe it, or every apply would be refused -- nginx is the
// process holding the port. (The fake never binds, so the test holds the port
// in nginx's stead.)
func TestSniApplyDoesNotProbeThePortTheMasterAlreadyHolds(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply = %+v, %v", result, err)
	}
	if !waitUntil(func() bool { return nginxSaid(s, "started") }) {
		t.Fatal("the fake nginx never reported its traps installed")
	}
	port, err := s.GetSniListenPort()
	if err != nil {
		t.Fatal(err)
	}
	holder, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		t.Fatalf("holding the port the master runs on (the fake never binds): %v", err)
	}
	defer holder.Close()

	addRoute(t, model.SniRoute{Enable: true, ServerName: "chat.bing.com", Target: "127.0.0.1:35005"})
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply with the port unchanged and held = %+v, %v; want applied, the port not probed", result, err)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "chat.bing.com") {
		t.Errorf("the reload did not follow the table:\n%s", conf)
	}
}

func TestSniApplyStopsNginxWhenDisabled(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply = %+v, %v", result, err)
	}
	if err := s.SetSniSettings(false, 443, "", false); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply with routing disabled = %+v, %v", result, err)
	}
	if st, _ := s.Status(); st.Running || st.Enabled {
		t.Errorf("nginx is still running with routing disabled: %+v", st)
	}
	if s.state.appliedPort.Load() != 0 {
		t.Errorf("the stop left a port recorded as applied: %d", s.state.appliedPort.Load())
	}
	// Applying again is fine and starts nothing.
	if result, err := s.Apply(); err != nil || !result.Applied || s.manager.Running() {
		t.Errorf("Apply again = %+v, %v, running = %v", result, err, s.manager.Running())
	}
}

func TestSniApplyReportsUnavailableNginx(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no nginx anywhere
	settingTestDB(t)
	s := newSniService(nginx.NewManager(), &sniState{})
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	result, err := s.Apply()
	if err == nil || result.Applied || result.NginxError != "nginx not found in PATH" {
		t.Errorf("Apply without nginx = %+v, %v", result, err)
	}
	// Unavailable comes before disabled: the card must say why nothing
	// runs, whatever the switch says.
	if err := s.SetSniSettings(false, 443, "", false); err != nil {
		t.Fatal(err)
	}
	result, err = s.Apply()
	if err == nil || result.Applied || result.NginxError != "nginx not found in PATH" {
		t.Errorf("Apply without nginx, disabled = %+v, %v", result, err)
	}
	if st, err := s.Status(); err != nil || st.Available || st.UnavailableReason == "" {
		t.Errorf("Status = %+v, %v", st, err)
	}
	s.Shutdown() // must not fail on an unavailable manager
}

func TestSniAfterShutdownNothingStarts(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply = %+v, %v", result, err)
	}
	s.Shutdown()
	if s.manager.Running() {
		t.Fatal("nginx survived Shutdown")
	}
	for name, call := range map[string]func() (ApplyResult, error){"Apply": s.Apply, "Restart": s.Restart} {
		if result, err := call(); err == nil || err.Error() != "panel is stopping" || result.Applied {
			t.Errorf("%s after Shutdown = %+v, %v", name, result, err)
		}
	}
	// Bootstrap on the shut-down instance -- a Start queued behind the
	// Stop -- must not bring nginx back either.
	s.Bootstrap()
	if s.manager.Running() {
		t.Error("Bootstrap on a shut-down instance started nginx")
	}
	// RestartApp runs Stop and then Start in one process: the new Start
	// builds a fresh instance, and that one may start nginx again.
	fresh := newSniService(s.manager, s.state)
	t.Cleanup(fresh.Shutdown)
	fresh.Bootstrap()
	if !s.manager.Running() {
		t.Error("a fresh instance after Shutdown could not start nginx")
	}
}

func TestSniRestartReplacesTheProcess(t *testing.T) {
	s, dir := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	if result, err := s.Apply(); err != nil || !result.Applied {
		t.Fatalf("Apply = %+v, %v", result, err)
	}
	before, _ := s.Status()

	result, err := s.Restart()
	if err != nil || !result.Applied {
		t.Fatalf("Restart = %+v, %v", result, err)
	}
	after, _ := s.Status()
	if !after.Running || after.Pid == before.Pid {
		t.Errorf("Restart kept the old master: before %+v after %+v", before, after)
	}

	// A master that dies at once is the restart's error, with its last
	// words, and the crash is on the card until a restart succeeds.
	testnginx.SetBody(t, dir, "echo boom\nexit 3")
	if result, err := s.Restart(); err == nil || result.Applied || !strings.Contains(result.NginxError, "boom") {
		t.Fatalf("Restart into a crashing nginx = %+v, %v; want it refused with the last output", result, err)
	}
	// StartConfirmed returns only after the exit is recorded; no wait needed.
	if st := s.manager.Status(); st.Running || !strings.Contains(st.LastExitError, "exit status 3") {
		t.Fatalf("the crash never reached the status: %+v", st)
	}
	testnginx.SetBody(t, dir, testnginx.Foreground)
	if result, err := s.Restart(); err != nil || !result.Applied {
		t.Fatalf("Restart after the crash = %+v, %v", result, err)
	}
	if st, _ := s.Status(); st.LastExitError != "" || !st.Running {
		t.Errorf("the crash survived a successful restart: %+v", st)
	}
}

func TestSniBootstrapSeedsTheTableOnce(t *testing.T) {
	s, _ := sniService(t)
	// An operator's edit to a name the static config shipped is kept.
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35009", Remark: "edited"})

	s.Bootstrap()
	routes, err := s.Routes()
	if err != nil || len(routes) != 3 {
		t.Fatalf("Routes after Bootstrap = %d rows, %v; want 3", len(routes), err)
	}
	for _, r := range routes {
		if r.ServerName == "www.bing.com" && (r.Target != "127.0.0.1:35009" || r.Remark != "edited") {
			t.Errorf("the existing route was overwritten: %+v", r)
		}
	}
	if seeded, err := s.getSniSeeded(); err != nil || !seeded {
		t.Errorf("getSniSeeded = %v, %v", seeded, err)
	}
	// The migration is not an operator's edit: it leaves no audit trail.
	var logged int64
	if err := database.GetDB().Model(&model.Changes{}).Where("`key` = ?", "sni").Count(&logged).Error; err != nil || logged != 0 {
		t.Errorf("Bootstrap wrote %d audit rows (%v)", logged, err)
	}
	if st, _ := s.Status(); !st.Running {
		t.Errorf("Bootstrap did not start nginx: %+v", st)
	}

	// The next boot -- a fresh instance, as RestartApp builds one -- seeds
	// nothing more.
	addRoute(t, model.SniRoute{Enable: true, ServerName: "extra.bing.com", Target: "127.0.0.1:35010"})
	s.Shutdown()
	fresh := newSniService(s.manager, s.state)
	t.Cleanup(fresh.Shutdown)
	fresh.Bootstrap()
	if routes, err = fresh.Routes(); err != nil || len(routes) != 4 {
		t.Errorf("Routes after the second Bootstrap = %d rows, %v; want 4", len(routes), err)
	}
}
