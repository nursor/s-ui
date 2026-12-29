// Package testnginx puts a fake nginx on PATH for tests.
//
// The panel drives nginx through its process interface only: `nginx -t`,
// `nginx -g "daemon off;"`, and signals. The fake answers those the same
// way -- `-t` succeeds unless a flag file asks it to fail, and the
// foreground run executes a shell body the test picks (a master that exits
// on SIGTERM, one that ignores it, a crash). Install it before building a
// Manager, which reads PATH and SUI_NGINX_CONF once.
package testnginx

import (
	"os"
	"path/filepath"
	"testing"
)

// Bodies for Install.
const (
	// Foreground exits 0 as soon as SIGTERM arrives, like nginx's fast
	// shutdown, and takes SIGHUP -- the reload signal -- without dying, like
	// a master that re-read its config (ignored, not trapped: a trap would
	// interrupt `wait`, and the script would run off its end and exit). The
	// sleep stands in for a worker, running detached from the output; Orphan
	// is the one whose worker holds it, the way nginx's workers really do.
	Foreground = "trap '' HUP\ntrap 'exit 0' TERM\necho started\nsleep 30 >/dev/null 2>&1 &\nwait\n"
	// Stubborn ignores SIGTERM -- the case WaitDelay's kill exists for.
	Stubborn = "trap '' HUP\ntrap '' TERM\necho started\nsleep 30 >/dev/null 2>&1 &\nwait\n"
	// Orphan is Foreground with the worker holding the script's stdout, the
	// way nginx's workers hold the master's: a master killed with SIGKILL
	// leaves them behind, and Wait used to sit on the pipe they inherit.
	Orphan = "trap '' HUP\ntrap 'exit 0' TERM\necho started\nsleep 30 &\nwait\n"
)

// Install writes the fake binary and its body into a fresh directory, puts
// the directory first on PATH and points SUI_NGINX_CONF at it. It returns
// the directory, which the other functions take.
func Install(t testing.TB, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  -t) if [ -f \"" + dir + "/reject\" ]; then echo 'nginx: [emerg] unknown \"stream\" directive' >&2; exit 1; fi; exit 0 ;;\n" +
		"esac\n" +
		". \"" + dir + "/body\"\n"
	write(t, filepath.Join(dir, "nginx"), script, 0o755)
	write(t, filepath.Join(dir, "body"), body, 0o644)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SUI_NGINX_CONF", filepath.Join(dir, "nginx.conf"))
	return dir
}

// Reject makes the next `nginx -t` fail with a config error on stderr.
func Reject(t testing.TB, dir string) {
	t.Helper()
	write(t, filepath.Join(dir, "reject"), "1", 0o644)
}

// Accept makes `nginx -t` pass again.
func Accept(t testing.TB, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, "reject")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// SetBody changes what the next foreground run does.
func SetBody(t testing.TB, dir, body string) {
	t.Helper()
	write(t, filepath.Join(dir, "body"), body, 0o644)
}

func write(t testing.TB, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}
