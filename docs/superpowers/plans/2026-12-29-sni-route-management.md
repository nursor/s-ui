# SNI 路由管理 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 面板新增「SNI 路由」页：在页面上增删改 SNI → `host:port` 路由、改监听设置，保存后由 sui 托管的 nginx 进程热重载生效；Docker 镜像内置 nginx，不再需要进容器改配置。

**Architecture:** 新表 `sui_sni_routes`（随备份迁移）+ 5 个受保护的设置键；`nginx/` 包负责渲染 stream 配置模板并以子进程方式托管 nginx（`-t` 校验、SIGHUP 重载、SIGTERM 停止、进程组清理）；`service/sni*.go` 串行化「写文件 → `nginx -t` → 失败回滚 → 重载/启动」并负责校验与播种；`api/sniHandler.go` 暴露 `api/sni/*` 路由组；前端独立页面 `SniRoutes.vue` 自建轮询。设计依据：`docs/superpowers/specs/2026-12-29-sni-route-management-design.md`（下称 spec）。

**Tech Stack:** Go 1.27 + Gin + GORM(sqlite)、`os/exec` + `text/template` + `//go:embed`；Vue 3 + Vuetify 4 + vue-i18n + Vitest；Alpine `nginx` + `nginx-mod-stream`。

---

## 约定（每个任务都适用）

- 仓库根：`/Users/mac/MyProgram/GoProgram/nursor/sui`，分支 `feat/liang`。前端是子模块 `frontend/`（同名分支）；**不要** `git submodule update --remote`，`frontend-src/` 已废弃、不碰。
- 说明文字用中文，代码、注释、标识符用英文（与 `database/backup_test.go`、`database/schema.go` 的风格一致）。
- **Go 测试命令**（必须带 tags，否则 sing-box 用 stub 注册）：
  ```bash
  . ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" <包路径> -run '<正则>' -v
  ```
  例：包路径 `./nginx/`、`./service/`、`./api/`、`./database/`。首次编译约 40s。
- **Go lint**（CI 同款）：`gofmt -l . | grep -v '^frontend/'`（必须无输出）+ `go vet ./...`。
- **前端命令**（在 `frontend/` 下）：`npm run build`（= `vue-tsc --noEmit && vite build`）、`npm run lint`、`npm test`（= `vitest run`）。
- **提交**：每个任务结束提交一次；提交信息中文、`feat(sni): …` 风格，末尾加一行 `Co-Authored-By: Claude Code <noreply@anthropic.com>`。**不要** `git add .serena/`；**不要**用 `-c core.hooksPath=/dev/null`；前端改动先在子模块内提交并 `git push origin feat/liang`，再在父仓库提交 gitlink（`git add frontend && git commit`）。
- 没装 testify；断言用 `if ... { t.Errorf(...) }`。测试数据库：`database.InitDB(filepath.Join(t.TempDir(), "test.db"))`（`service` 包已有 `settingTestDB(t)`，`api` 包直接调 `InitDB`）。
- GORM 陷阱：带 `gorm:"default:true"` 的 bool 字段在 `Create` 时零值会被列默认值覆盖——`SniRoute.Enable` **不加** default 标签；测试里造 `Enable=false` 的 `Inbound` 必须先 Create 再 `Update("enable", false)`。
- 错误文本：面向用户的中文（spec 原文：3 条软校验 warning、「已强制结束」）；内部错误英文。`common.NewError` 用 `fmt.Sprintln` 拼接，末尾带换行，新代码一律用 `fmt.Errorf`/`errors.New`。

## 文件结构

| 文件 | 职责 | 任务 |
|---|---|---|
| `database/model/sni.go` | `SniRoute` 模型 | 1 |
| `database/schema.go`、`database/backup_test.go`、`database/sni_test.go` | 建表 + 备份 | 1 |
| `config/config.go` | `GetNginxConfPath()` | 2 |
| `nginx/nginx.conf.tmpl`、`nginx/render.go`、`nginx/render_test.go`、`nginx/testdata/sni.conf.golden` | 模板与渲染 | 2 |
| `internal/testnginx/fake.go` | 测试用假 nginx（三个包共用） | 3 |
| `nginx/manager.go`、`nginx/proc_unix.go`、`nginx/proc_windows.go`、`nginx/manager_test.go` | 进程管理器 | 3 |
| `service/setting.go`、`service/sni_validate.go`、`service/sni_validate_test.go` | 设置键 + 硬校验 | 4 |
| `service/sni.go`、`service/sni_test.go` | `SniService`：读表、渲染、行校验、入站查询 | 5 |
| `service/sni_apply.go`、`service/sni_apply_test.go` | Apply/Restart/Bootstrap/Shutdown、播种、原子写 | 6 |
| `service/sni_save.go`、`service/sni_save_test.go` | 保存路由/设置 + 审计 | 7 |
| `api/sniHandler.go`、`api/sniHandler_test.go`、`api/apiService.go`、`api/apiHandler.go`、`app/app.go` | API + 装配 | 8 |
| `Dockerfile`、`nginx-main.conf`、`nginx.conf` | 镜像内置 nginx | 9 |
| `frontend/src/types/sni.ts`、`frontend/src/layouts/modals/SniRoute.vue`、`frontend/src/views/SniRoutes.vue`、`frontend/src/views/SniRoutes.test.ts`、`frontend/src/router/index.ts`、`frontend/src/layouts/default/Drawer.vue`、`frontend/src/locales/{en,zhcn,zhtw,ru,vi,fa}.ts` | 前端页面 | 10 |
| `NGINX_INSTALL.md` | 运维文档 | 12 |

任务顺序即依赖顺序：1→2→3→4→5→6→7→8→9→10→11（Docker 验证）→12（文档）。任务 10 与 9 无依赖，可并行。

---

## Task 1: SNI 路由表模型（建表 + 随备份迁移）

**Files:**
- Create: `database/model/sni.go`
- Create: `database/sni_test.go`
- Modify: `database/schema.go:44-48`（最后一个条目后加一行）
- Modify: `database/backup_test.go:40-44`（`seedEveryTable` 的 `rows` 列表末尾加一行）

- [ ] **Step 1: 写失败的测试**

新建 `database/sni_test.go`：

```go
package database

import (
	"path/filepath"
	"testing"

	"github.com/alireza0/s-ui/database/model"
)

// Enable must not carry a column default. With one, gorm's Create replaces
// the zero value with the default and a route saved disabled comes back
// enabled -- the same trap the inbounds table had.
func TestCreateKeepsADisabledSniRouteDisabled(t *testing.T) {
	if err := InitDB(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatal(err)
	}
	route := &model.SniRoute{Enable: false, ServerName: "off.bing.com", Target: "127.0.0.1:35004"}
	if err := db.Create(route).Error; err != nil {
		t.Fatal(err)
	}
	var stored model.SniRoute
	if err := db.First(&stored, route.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Enable {
		t.Error("a route created disabled came back enabled: Enable must not carry a gorm default")
	}
}
```

再给 `database/backup_test.go` 的 `seedEveryTable` 加种子行——在 `&model.FrpLog{ServerId: 1, Level: "info", Message: "started"},` 之后加：

```go
		// SNI 路由表(本 fork 新增)
		&model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004", Remark: "seeded"},
```

- [ ] **Step 2: 跑测试确认失败**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./database/ -run 'Sni|BackupCarriesEveryTable' -v`
Expected: 编译失败 `undefined: model.SniRoute`。

- [ ] **Step 3: 写模型**

新建 `database/model/sni.go`：

```go
package model

import "time"

// SniRoute is one line of the SNI map: the server name a TLS handshake
// asks for, and the host:port nginx's stream block forwards it to. The
// panel renders the table into nginx.conf and reloads nginx (service/sni.go).
//
// Enable has no column default on purpose: gorm writes the default over a
// zero value on Create, so a default:true would turn a route saved disabled
// back on (see database/backup_test.go, TestBackupKeepsDisabledInboundsDisabled).
type SniRoute struct {
	Id         uint      `json:"id" gorm:"primaryKey;autoIncrement"`
	Enable     bool      `json:"enable" gorm:"index"`
	ServerName string    `json:"serverName" gorm:"size:255;uniqueIndex"` // the SNI, lower-case
	Target     string    `json:"target" gorm:"size:255"`                 // host:port; an empty host means 127.0.0.1
	Remark     string    `json:"remark" gorm:"size:255"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

func (SniRoute) TableName() string { return "sui_sni_routes" }
```

- [ ] **Step 4: 再跑测试，确认换了一种失败**

Run: 同 Step 2。
Expected: 编译通过；`TestCreateKeepsADisabledSniRouteDisabled` 与 `TestBackupCarriesEveryTable` 失败，错误含 `no such table: sui_sni_routes`。

- [ ] **Step 5: 登记到 schema**

`database/schema.go`，在 `{"sui_frp_logs", &model.FrpLog{}, copyRows[model.FrpLog]},` 之后、`}` 之前加：

```go
		// SNI 路由表(本 fork 新增,配置数据,随备份迁移)
		{"sui_sni_routes", &model.SniRoute{}, copyRows[model.SniRoute]},
```

- [ ] **Step 6: 跑测试确认通过**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./database/ -v`
Expected: 全部 `ok`，含 `--- PASS: TestCreateKeepsADisabledSniRouteDisabled`、`--- PASS: TestBackupCarriesEveryTable`。

- [ ] **Step 7: 提交**

```bash
git add database/model/sni.go database/sni_test.go database/schema.go database/backup_test.go
git commit -m "$(cat <<'EOF'
feat(sni): SNI 路由表模型——建表并随备份迁移

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---

## Task 2: nginx 配置模板、渲染与 `SUI_NGINX_CONF`

**Files:**
- Modify: `config/config.go`（文件末尾追加函数）
- Create: `nginx/nginx.conf.tmpl`、`nginx/render.go`、`nginx/render_test.go`、`nginx/testdata/sni.conf.golden`

- [ ] **Step 1: 写失败的测试**

新建 `nginx/render_test.go`：

```go
package nginx

import (
	"os"
	"strings"
	"testing"
)

func goldenRoutes() []Route {
	return []Route{
		{ServerName: "www.bing.com", Target: "127.0.0.1:35004"},
		{ServerName: "chat.bing.com", Target: "127.0.0.1:35005"},
	}
}

// The file is nginx's input and the operator's reading material, so its
// exact shape is the contract: the golden is what ships in /app/nginx.conf.
func TestRenderGolden(t *testing.T) {
	got, err := Render(ConfData{ListenPort: 443, DefaultTarget: "127.0.0.1:0", Routes: goldenRoutes()})
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/sni.conf.golden")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimRight(got, "\n") != strings.TrimRight(string(want), "\n") {
		t.Errorf("rendered config differs from testdata/sni.conf.golden:\n%s", got)
	}
}

// Everything the settings form can change shows up in the file.
func TestRenderVariants(t *testing.T) {
	got, err := Render(ConfData{
		ListenPort:    8443,
		DefaultTarget: "127.0.0.1:9443",
		ProxyProtocol: true,
		Routes:        goldenRoutes(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"listen 8443;",
		"default          127.0.0.1:9443;",
		"proxy_protocol on;",
		"www.bing.com    127.0.0.1:35004;",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered config lacks %q:\n%s", want, got)
		}
	}

	empty, err := Render(ConfData{ListenPort: 443, DefaultTarget: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(empty, "bing.com") {
		t.Errorf("an empty route table still rendered routes:\n%s", empty)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./nginx/ -v`
Expected: 编译失败 `undefined: Route`、`undefined: ConfData`、`undefined: Render`（目录里还没有 Go 文件时是 `no Go files`）。

- [ ] **Step 3: 写模板**

新建 `nginx/nginx.conf.tmpl`（`{{-` 的位置决定空行，**逐字照抄**）：

```nginx
# Managed by s-ui: the SNI routes are edited on the panel's SNI page and this
# file is re-rendered on every change. Hand edits are overwritten.
stream {
    log_format sui_stream '$remote_addr [$time_local] $protocol $status '
                          '$bytes_sent $bytes_received $session_time '
                          '$ssl_preread_server_name -> $sui_backend';

    map $ssl_preread_server_name $sui_backend {
        default          {{ .DefaultTarget }};
{{- range .Routes }}
        {{ .ServerName }}    {{ .Target }};
{{- end }}
    }

    access_log /var/log/nginx/stream_access.log sui_stream;
    error_log stderr warn;

    server {
        listen {{ .ListenPort }};
        ssl_preread on;
        proxy_pass $sui_backend;
        proxy_protocol {{ if .ProxyProtocol }}on{{ else }}off{{ end }};
        proxy_connect_timeout 5s;
        proxy_timeout 300s;
        proxy_buffer_size 16k;
    }
}
```

- [ ] **Step 4: 写渲染代码**

新建 `nginx/render.go`：

```go
// Package nginx renders the stream config that routes TLS traffic by SNI
// and supervises the nginx process running it. The panel owns one file --
// config.GetNginxConfPath() -- renders it from the route table (Render),
// checks it with nginx -t and tells the running master to reload (Manager).
// An image without nginx reports unavailable and the panel goes on without
// SNI routing.
package nginx

import (
	"bytes"
	_ "embed"
	"text/template"
)

//go:embed nginx.conf.tmpl
var confTmpl string

var parsedTmpl = template.Must(template.New("sni").Parse(confTmpl))

// Route is one line of the map: the server name and where it goes.
type Route struct {
	ServerName string
	Target     string
}

// ConfData is everything the template needs. Routes must already be
// normalized -- lower-case names, host:port targets, valid rows only.
type ConfData struct {
	ListenPort    int
	DefaultTarget string
	ProxyProtocol bool
	Routes        []Route
}

// Render produces the stream block nginx's main config includes.
func Render(d ConfData) (string, error) {
	var buf bytes.Buffer
	if err := parsedTmpl.Execute(&buf, d); err != nil {
		return "", err
	}
	return buf.String(), nil
}
```

- [ ] **Step 5: 生成 golden 文件**

首次没有 golden，先把渲染结果落盘再人工核对：

```bash
mkdir -p nginx/testdata && cat > /tmp/gen_golden_test.go <<'EOF'
package nginx

import (
	"os"
	"testing"
)

func TestGenGolden(t *testing.T) {
	out, _ := Render(ConfData{ListenPort: 443, DefaultTarget: "127.0.0.1:0", Routes: goldenRoutes()})
	_ = os.WriteFile("testdata/sni.conf.golden", []byte(out), 0o644)
}
EOF
cp /tmp/gen_golden_test.go nginx/zz_gen_golden_test.go \
  && . ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./nginx/ -run TestGenGolden \
  && rm nginx/zz_gen_golden_test.go && cat nginx/testdata/sni.conf.golden
```

Expected 输出（map 块没有多余空行、路由按传入顺序逐行）：

```nginx
# Managed by s-ui: the SNI routes are edited on the panel's SNI page and this
# file is re-rendered on every change. Hand edits are overwritten.
stream {
    log_format sui_stream '$remote_addr [$time_local] $protocol $status '
                          '$bytes_sent $bytes_received $session_time '
                          '$ssl_preread_server_name -> $sui_backend';

    map $ssl_preread_server_name $sui_backend {
        default          127.0.0.1:0;
        www.bing.com    127.0.0.1:35004;
        chat.bing.com    127.0.0.1:35005;
    }

    access_log /var/log/nginx/stream_access.log sui_stream;
    error_log stderr warn;

    server {
        listen 443;
        ssl_preread on;
        proxy_pass $sui_backend;
        proxy_protocol off;
        proxy_connect_timeout 5s;
        proxy_timeout 300s;
        proxy_buffer_size 16k;
    }
}
```

- [ ] **Step 6: 跑测试确认通过**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./nginx/ -v`
Expected: `--- PASS: TestRenderGolden`、`--- PASS: TestRenderVariants`、`ok`。

- [ ] **Step 7: 加 `GetNginxConfPath`**

`config/config.go` 末尾（`GetFrpMirror()` 之后）追加：

```go

// GetNginxConfPath is the stream config the panel renders and nginx's main
// config includes. The Docker image uses the default; a host install points
// it at a file its distribution does not include by default (NGINX_INSTALL.md).
func GetNginxConfPath() string {
	p := os.Getenv("SUI_NGINX_CONF")
	if p == "" {
		p = "/app/nginx.conf"
	}
	return p
}
```

Run: `gofmt -l config/ nginx/ && go vet ./config/ ./nginx/`
Expected: 无输出。

- [ ] **Step 8: 提交**

```bash
git add config/config.go nginx/nginx.conf.tmpl nginx/render.go nginx/render_test.go nginx/testdata/sni.conf.golden
git commit -m "$(cat <<'EOF'
feat(sni): nginx stream 配置模板与渲染

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---
## Task 3: nginx 进程管理器（启动/重载/停止/状态）

Manager 的全部「进程行为」都通过信号与 `nginx` 二进制的两个调用点（`-t`、`-g "daemon off;"`）完成，所以用一个 shell 假 nginx 就能测全。假 nginx 放在 `internal/testnginx`，`nginx`、`service`、`api` 三个包的测试共用。

**Files:**
- Create: `internal/testnginx/fake.go`
- Create: `nginx/manager_test.go`
- Create: `nginx/manager.go`
- Create: `nginx/proc_unix.go`、`nginx/proc_windows.go`

- [ ] **Step 1: 写假 nginx 与失败的测试**

新建 `internal/testnginx/fake.go`：

```go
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
	// sleep stands in for a worker; it must not hold the script's stdout, or
	// Wait would sit on the pipe after the master is gone.
	Foreground = "trap '' HUP\ntrap 'exit 0' TERM\necho started\nsleep 30 >/dev/null 2>&1 &\nwait\n"
	// Stubborn ignores SIGTERM -- the case WaitDelay's kill exists for.
	Stubborn = "trap '' HUP\ntrap '' TERM\necho started\nsleep 30 >/dev/null 2>&1 &\nwait\n"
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
```

新建 `nginx/manager_test.go`：

```go
//go:build !windows

package nginx

import (
	"errors"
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

// waitUntil polls cond for two seconds and returns whether it held.
func waitUntil(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

func outputHas(m *Manager, line string) bool {
	for _, l := range m.LastOutput(50) {
		if l == line {
			return true
		}
	}
	return false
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
	if elapsed := time.Since(begin); elapsed < 4*time.Second || elapsed > 9*time.Second {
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
```

- [ ] **Step 2: 跑测试确认失败**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./nginx/ -v 2>&1 | head -5`
Expected: 编译失败 `undefined: Manager`、`undefined: NewManager`、`undefined: ErrNotRunning`。

- [ ] **Step 3: 写 Manager**

新建 `nginx/manager.go`（**不要** import `syscall`：Windows 没有 `SIGHUP`，平台相关调用都在 `proc_*.go`）：

```go
package nginx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
)

const (
	// exitWait is how long nginx gets between SIGTERM and SIGKILL. nginx
	// shuts down fast on SIGTERM -- it drops every stream session at once
	// -- so anything still alive after this is a hung master.
	exitWait = 5 * time.Second
	// stopWait bounds Stop when done has not closed by itself. exitWait
	// already covers the slow case, so this is a ceiling, not the norm.
	stopWait = 7 * time.Second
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

// ringBuffer keeps the tail of nginx's output. It is the io.Writer the
// process's stdout and stderr are pumped through, so Write may be called
// from two goroutines at once.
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
	// A process that logs without a newline forever must not grow this.
	if len(r.pending) > 4096 {
		r.pending = r.pending[len(r.pending)-1024:]
	}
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
	return len(p), nil
}

// Last returns up to n most recent lines, oldest first; never nil.
func (r *ringBuffer) Last(n int) []string {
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

// Manager runs one nginx master in the foreground as a child of this
// process and talks to it with signals: SIGHUP reloads, SIGTERM stops.
type Manager struct {
	binPath  string
	confPath string

	available         bool
	unavailableReason string

	mu            sync.Mutex // guards the fields below; no waiting while held
	cmd           *exec.Cmd
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{} // closed by the wait goroutine once it has recorded the exit
	running       bool
	stopping      bool // the exit in progress was asked for by Stop
	pid           int
	pgid          int
	startedAt     time.Time
	lastReloadAt  time.Time
	lastExitError string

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
// confPath among it, without binding a port or writing a pid file. The
// error carries nginx's stderr.
func (m *Manager) Test() error {
	if !m.available {
		return m.unavailableErr()
	}
	out, err := exec.Command(m.binPath, "-t").CombinedOutput()
	if err != nil {
		return fmt.Errorf("nginx -t: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Start runs nginx in the foreground. The master becomes its own process
// group so Stop can take the workers down with it.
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
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, m.binPath, "-g", "daemon off;")
	setProcessGroup(cmd)
	// SIGTERM is nginx's fast shutdown. SIGQUIT would be graceful: it waits
	// for live stream sessions, outlives exitWait, and the workers Go then
	// leaves behind go on holding the port.
	cmd.Cancel = func() error { return terminateCommand(cmd) }
	cmd.WaitDelay = exitWait
	cmd.Stdout = m.out
	cmd.Stderr = m.out
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	m.cmd, m.ctx, m.cancel = cmd, ctx, cancel
	m.done = make(chan struct{})
	m.running, m.stopping = true, false
	m.pid, m.pgid = cmd.Process.Pid, cmd.Process.Pid
	m.startedAt = time.Now()
	m.lastExitError = ""
	go m.wait(cmd, m.done)
	return nil
}

// wait reaps the master. It takes the lock only once Wait has returned, so
// a Stop waiting on done never waits on the lock.
func (m *Manager) wait(cmd *exec.Cmd, done chan struct{}) {
	err := cmd.Wait()
	m.mu.Lock()
	m.running = false
	m.lastExitError = m.exitErrorLocked(err)
	m.mu.Unlock()
	close(done)
}

// exitErrorLocked explains an exit for the status card. A stop this process
// asked for is not an error -- not even when Wait reports it as one, which
// it does: once Cancel has run, Wait returns the context's error even for
// an exit 0.
func (m *Manager) exitErrorLocked(err error) string {
	if err == nil {
		return ""
	}
	if m.stopping {
		// exitWait passed with nginx still alive, and it had to be killed.
		if killedBySigkill(err) || errors.Is(err, exec.ErrWaitDelay) {
			return fmt.Sprintf("nginx %s 内未退出，已强制结束", exitWait)
		}
		return ""
	}
	return "nginx exited: " + err.Error() + "; last output: " + m.out.LastLine()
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
	if err := reloadSignal(m.pid); err != nil {
		return err
	}
	m.lastReloadAt = time.Now()
	return nil
}

// Stop terminates nginx and waits until it is gone. It answers nil when
// nginx is not running, and concurrent callers are fine: the later ones
// either wait on the same done or find nothing running.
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
		killGroup(pgid)
		<-done
	}
	// exitWait kills the master only; its workers share its process group
	// and survive it, still holding the port. On the normal path the group
	// is already empty. pgid is the master's pid, which Wait has reaped: a
	// reused pid would have to be allocated within the microseconds since.
	killGroup(pgid)

	m.mu.Lock()
	if m.done == done {
		m.cmd, m.ctx, m.cancel, m.done = nil, nil, nil, nil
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

// LastOutput returns up to n recent lines of nginx output, oldest first.
func (m *Manager) LastOutput(n int) []string {
	return m.out.Last(n)
}

func unixSec(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
```

新建 `nginx/proc_unix.go`：

```go
//go:build !windows

package nginx

import (
	"errors"
	"os/exec"
	"syscall"
)

// setProcessGroup makes nginx its own process group, so the workers -- its
// children, in the same group -- can be killed together with it.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// terminateCommand is cmd.Cancel: nginx's fast shutdown.
func terminateCommand(cmd *exec.Cmd) error {
	return cmd.Process.Signal(syscall.SIGTERM)
}

// killGroup sends SIGKILL to a whole process group. A group that is
// already gone is not an error.
func killGroup(pgid int) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

// reloadSignal tells the master to re-read its configuration.
func reloadSignal(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
		if err == syscall.ESRCH {
			return ErrNotRunning
		}
		return err
	}
	return nil
}

// killedBySigkill reports whether Wait's error says the process died from
// SIGKILL -- what WaitDelay sends when a stop is taking too long.
func killedBySigkill(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}
```

新建 `nginx/proc_windows.go`（Windows 没有 nginx；只为 `GOOS=windows` 能编译）：

```go
//go:build windows

package nginx

import (
	"errors"
	"os/exec"
)

// Windows ships no nginx and cannot signal a process the unix way. The
// panel still builds, and reports nginx as unavailable when it is absent.

func setProcessGroup(cmd *exec.Cmd) {}

func terminateCommand(cmd *exec.Cmd) error { return cmd.Process.Kill() }

func killGroup(pgid int) {}

func reloadSignal(pid int) error {
	return errors.New("nginx reload is not supported on windows")
}

func killedBySigkill(err error) bool { return false }
```

- [ ] **Step 4: 跑测试确认通过**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./nginx/ -v`
Expected: 6 个 `--- PASS`（`TestManagerLifecycle` ~0.1s、`TestManagerStopKillsAStubbornMaster` ~5s、其余 <0.2s）、`ok`。若 `Stubborn` 用例偶发 `process group … survived Stop`，把 `waitUntil` 的轮询上限从 2s 提到 3s（CI 上 PID 1 回收孤儿略慢）。

- [ ] **Step 5: lint 与 Windows 交叉编译**

Run: `gofmt -l nginx/ internal/; go vet ./nginx/ ./internal/...; GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./nginx/ ./config/ && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./nginx/`
Expected: 全部无输出（Windows 构建能过 = `syscall` 隔离正确）。

- [ ] **Step 6: 提交**

```bash
git add internal/testnginx/fake.go nginx/manager.go nginx/proc_unix.go nginx/proc_windows.go nginx/manager_test.go
git commit -m "$(cat <<'EOF'
feat(sni): nginx 进程管理器——启动/重载/停止/状态

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---
## Task 4: SNI 设置项、目标/域名校验

**Files:**
- Create: `service/sni_validate.go`、`service/sni_validate_test.go`
- Modify: `service/setting.go:59-65`（`protectedSettings`）、`:90-102`（`defaultValueMap` 末尾）、`:745-747`（`SetMaintenance` 之后）

- [ ] **Step 1: 写失败的测试**

新建 `service/sni_validate_test.go`（`mustJSON` 用 `routing_test.go` 里现成的，同包不要再定义一份）：

```go
package service

import (
	"strings"
	"testing"
)

func TestNormalizeTarget(t *testing.T) {
	ok := map[string]string{
		"127.0.0.1:35004":   "127.0.0.1:35004",
		" 127.0.0.1:35004 ": "127.0.0.1:35004",
		":35004":            "127.0.0.1:35004",
		"10.0.0.2:9443":     "10.0.0.2:9443",
		"[::1]:443":         "[::1]:443",
		"[fd00::2]:8443":    "[fd00::2]:8443",
	}
	for in, want := range ok {
		got, err := normalizeTarget(in)
		if err != nil || got != want {
			t.Errorf("normalizeTarget(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := map[string]string{
		"":                    "empty",
		"35004":               "host:port",
		"127.0.0.1":           "host:port",
		"npm.example.com:443": "not an IP address",
		"127.0.0.1:0":         "1-65535",
		"127.0.0.1:70000":     "1-65535",
		"127.0.0.1:https":     "1-65535",
	}
	for in, want := range bad {
		got, err := normalizeTarget(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("normalizeTarget(%q) = %q, %v; want an error mentioning %q", in, got, err, want)
		}
	}
}

func TestValidServerName(t *testing.T) {
	for _, name := range []string{"www.bing.com", "a", "a-b.c9", "xn--bcher-kva.example"} {
		if err := validServerName(name); err != nil {
			t.Errorf("validServerName(%q): %v", name, err)
		}
	}
	bad := map[string]string{
		"":                              "empty",
		"*.bing.com":                    "may only contain",
		"www..bing.com":                 "empty or over-long",
		"-a.bing.com":                   "hyphen",
		"a-.bing.com":                   "hyphen",
		"a_b.bing.com":                  "may only contain",
		"WWW.BING.COM":                  "may only contain",
		strings.Repeat("a", 64):         "over-long",
		"a." + strings.Repeat("b", 253): "253",
	}
	for name, want := range bad {
		if err := validServerName(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("validServerName(%q) = %v; want an error mentioning %q", name, err, want)
		}
	}
}

func TestLoopbackPort(t *testing.T) {
	if port, ok := loopbackPort("127.0.0.1:35004"); !ok || port != 35004 {
		t.Errorf("loopbackPort(127.0.0.1:35004) = %d, %v", port, ok)
	}
	if port, ok := loopbackPort("[::1]:443"); !ok || port != 443 {
		t.Errorf("loopbackPort([::1]:443) = %d, %v", port, ok)
	}
	for _, target := range []string{"10.0.0.2:9443", "[fd00::2]:8443", "garbage", "127.0.0.1:x"} {
		if _, ok := loopbackPort(target); ok {
			t.Errorf("loopbackPort(%q) took a target that is neither loopback nor parsable", target)
		}
	}
}

// The SNI settings are the SNI page's to write: the settings form must
// neither show nor accept them, and they have defaults before any save.
func TestSniSettingsDefaultsAndProtection(t *testing.T) {
	db := settingTestDB(t)
	s := &SettingService{}
	all, err := s.GetAllSetting()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"sniEnabled", "sniListenPort", "sniDefaultTarget", "sniProxyProtocol", "sniSeeded"} {
		if _, shown := (*all)[key]; shown {
			t.Errorf("GetAllSetting hands %s to the settings form", key)
		}
		if !protectedSettings[key] {
			t.Errorf("%s is not protected from the settings form", key)
		}
	}
	// Save skips protected keys silently (setting_protected_test.go), so a
	// post from the settings form is accepted -- and changes nothing.
	if err := s.Save(db, mustJSON(t, map[string]string{"sniListenPort": "8443"})); err != nil {
		t.Fatalf("Save refused a protected key instead of skipping it: %v", err)
	}
	if v, err := s.GetSniListenPort(); err != nil || v != 443 {
		t.Errorf("the settings form changed sniListenPort: GetSniListenPort = %d, %v; want 443", v, err)
	}
	if v, err := s.GetSniEnabled(); err != nil || !v {
		t.Errorf("GetSniEnabled = %v, %v; want true", v, err)
	}
	if v, err := s.GetSniListenPort(); err != nil || v != 443 {
		t.Errorf("GetSniListenPort = %d, %v; want 443", v, err)
	}
	if v, err := s.GetSniDefaultTarget(); err != nil || v != "" {
		t.Errorf("GetSniDefaultTarget = %q, %v; want empty", v, err)
	}
	if v, err := s.GetSniProxyProtocol(); err != nil || v {
		t.Errorf("GetSniProxyProtocol = %v, %v; want false", v, err)
	}
	if seeded, err := s.getSniSeeded(); err != nil || seeded {
		t.Errorf("getSniSeeded = %v, %v; want false on a fresh database", seeded, err)
	}
}

func TestSetSniSettingsValidation(t *testing.T) {
	settingTestDB(t)
	s := &SettingService{}
	cases := []struct {
		name     string
		settings SniSettings
		want     string
	}{
		{"port zero", SniSettings{Enabled: true, ListenPort: 0}, "1-65535"},
		{"port too high", SniSettings{Enabled: true, ListenPort: 65536}, "1-65535"},
		{"the panel's port", SniSettings{Enabled: true, ListenPort: 2095}, "panel's own port"},
		{"the subscription port", SniSettings{Enabled: true, ListenPort: 2096}, "subscription server's port"},
		{"default target is a name", SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: "npm.example.com:443"}, "not an IP address"},
		{"default target lacks a port", SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: "127.0.0.1"}, "host:port"},
		{"default target is the listen port", SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: "127.0.0.1:8443"}, "listen port"},
	}
	for _, c := range cases {
		err := s.SetSniSettings(c.settings.Enabled, c.settings.ListenPort, c.settings.DefaultTarget, c.settings.ProxyProtocol)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: SetSniSettings = %v; want an error mentioning %q", c.name, err, c.want)
		}
	}
	// Refused writes leave the stored values alone.
	if v, err := s.GetSniListenPort(); err != nil || v != 443 {
		t.Errorf("a refused save changed the listen port to %d (%v)", v, err)
	}

	if err := s.SetSniSettings(false, 8443, "[::1]:9443", true); err != nil {
		t.Fatalf("SetSniSettings: %v", err)
	}
	if v, err := s.GetSniEnabled(); err != nil || v {
		t.Errorf("GetSniEnabled = %v, %v; want false", v, err)
	}
	if v, err := s.GetSniListenPort(); err != nil || v != 8443 {
		t.Errorf("GetSniListenPort = %d, %v; want 8443", v, err)
	}
	if v, err := s.GetSniDefaultTarget(); err != nil || v != "[::1]:9443" {
		t.Errorf("GetSniDefaultTarget = %q, %v; want [::1]:9443", v, err)
	}
	if v, err := s.GetSniProxyProtocol(); err != nil || !v {
		t.Errorf("GetSniProxyProtocol = %v, %v; want true", v, err)
	}
	// An empty default target means "reject unmatched names" and is fine.
	if err := s.SetSniSettings(true, 443, "", false); err != nil {
		t.Errorf("an empty default target was refused: %v", err)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./service/ -run 'NormalizeTarget|ValidServerName|LoopbackPort|SniSettings' -v 2>&1 | head -5`
Expected: 编译失败 `undefined: normalizeTarget`、`undefined: SniSettings`、`undefined: s.GetSniEnabled`。

- [ ] **Step 3: 写校验代码**

新建 `service/sni_validate.go`：

```go
package service

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// SniSettings is the SNI section of the settings table, as the page sees it.
type SniSettings struct {
	Enabled       bool   `json:"enabled"`
	ListenPort    int    `json:"listenPort"`
	DefaultTarget string `json:"defaultTarget"`
	ProxyProtocol bool   `json:"proxyProtocol"`
}

// normalizeTarget checks a route target and returns it the way nginx wants
// it written: host:port with the host an IP literal. An empty host means
// loopback, so ":35004" and "127.0.0.1:35004" are the same target.
func normalizeTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", fmt.Errorf("target is empty")
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "", fmt.Errorf("target must be written as host:port")
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if net.ParseIP(host) == nil {
		// A name would need a resolver in the stream block; v1 keeps to
		// literals.
		return "", fmt.Errorf("target host %q is not an IP address", host)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("target port %q is not in 1-65535", port)
	}
	return net.JoinHostPort(host, port), nil
}

// loopbackPort reports the port of a loopback target. Only a loopback
// target can be checked against the panel's own inbounds and listen port.
func loopbackPort(target string) (int, bool) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return 0, false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return 0, false
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return 0, false
	}
	return n, true
}

// validServerName checks an SNI value: a host name, no wildcard -- nginx's
// map matches the name exactly. Callers pass the name lower-cased.
func validServerName(name string) error {
	if name == "" {
		return fmt.Errorf("server name is empty")
	}
	if len(name) > 253 {
		return fmt.Errorf("server name is longer than 253 characters")
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 {
			return fmt.Errorf("server name has an empty or over-long label")
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("a server name label may not start or end with a hyphen")
		}
		for _, c := range label {
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return fmt.Errorf("server name may only contain a-z, 0-9, - and .")
			}
		}
	}
	return nil
}
```

- [ ] **Step 4: 加设置键**

`service/setting.go` 三处修改：

(a) `protectedSettings` 整块替换为：

```go
var protectedSettings = map[string]bool{
	"secret":          true,
	"config":          true,
	"version":         true,
	"globalResetLast": true,
	"maintenance":     true,
	// The SNI page writes these together, with validation of its own
	// (SetSniSettings); the settings form must not touch them singly.
	"sniEnabled":       true,
	"sniListenPort":    true,
	"sniDefaultTarget": true,
	"sniProxyProtocol": true,
	"sniSeeded":        true,
}
```

(b) `defaultValueMap` 末尾，`"config":             defaultConfig,` 之后加：

```go
	"sniEnabled":         "true",
	"sniListenPort":      "443",
	"sniDefaultTarget":   "",
	"sniProxyProtocol":   "false",
	"sniSeeded":          "false",
```

(c) `SetMaintenance` 之后、`fileExists` 之前加：

```go

func (s *SettingService) GetSniEnabled() (bool, error) {
	return s.getBool("sniEnabled")
}

func (s *SettingService) GetSniListenPort() (int, error) {
	return s.getInt("sniListenPort")
}

func (s *SettingService) GetSniDefaultTarget() (string, error) {
	return s.getString("sniDefaultTarget")
}

func (s *SettingService) GetSniProxyProtocol() (bool, error) {
	return s.getBool("sniProxyProtocol")
}

// SetSniSettings validates and stores the four SNI settings together: a
// port nginx cannot bind, or a target that cannot be written into the
// config, is refused before anything is written.
func (s *SettingService) SetSniSettings(enabled bool, listenPort int, defaultTarget string, proxyProtocol bool) error {
	if listenPort < 1 || listenPort > 65535 {
		return fmt.Errorf("sni listen port %d is not in 1-65535", listenPort)
	}
	if webPort, err := s.GetPort(); err == nil && listenPort == webPort {
		return fmt.Errorf("sni listen port %d is the panel's own port", listenPort)
	}
	if subPort, err := s.GetSubPort(); err == nil && listenPort == subPort {
		return fmt.Errorf("sni listen port %d is the subscription server's port", listenPort)
	}
	if defaultTarget = strings.TrimSpace(defaultTarget); defaultTarget != "" {
		target, err := normalizeTarget(defaultTarget)
		if err != nil {
			return fmt.Errorf("sni default target: %w", err)
		}
		if port, loop := loopbackPort(target); loop && port == listenPort {
			return fmt.Errorf("sni default target %s points back at the listen port %d", target, listenPort)
		}
		defaultTarget = target
	}
	for _, kv := range [][2]string{
		{"sniEnabled", strconv.FormatBool(enabled)},
		{"sniListenPort", strconv.Itoa(listenPort)},
		{"sniDefaultTarget", defaultTarget},
		{"sniProxyProtocol", strconv.FormatBool(proxyProtocol)},
	} {
		if err := s.setString(kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// getSniSeeded reports whether the routes the static nginx.conf shipped
// have been copied into the table (see SniService.seed).
func (s *SettingService) getSniSeeded() (bool, error) {
	return s.getBool("sniSeeded")
}

func (s *SettingService) markSniSeeded() error {
	return s.setString("sniSeeded", "true")
}
```

`setting.go` 的 import 已含 `fmt`、`strconv`、`strings`；若编译器报缺，补上。然后 `gofmt -w service/setting.go service/sni_validate.go`（会自动重排 map 字面量的对齐）。

- [ ] **Step 5: 跑测试确认通过**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./service/ -run 'NormalizeTarget|ValidServerName|LoopbackPort|SniSettings|Protected|Maintenance' -v`
Expected: 新增 5 个 `--- PASS`，既有 `setting_protected_test.go` 的用例不受影响。

- [ ] **Step 6: 提交**

```bash
git add service/setting.go service/sni_validate.go service/sni_validate_test.go
git commit -m "$(cat <<'EOF'
feat(sni): SNI 设置项与目标/域名校验

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---

## Task 5: SniService——读表、渲染、行校验、入站查询

**Files:**
- Create: `service/sni.go`、`service/sni_test.go`

- [ ] **Step 1: 写失败的测试**

新建 `service/sni_test.go`：

```go
package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/internal/testnginx"
	"github.com/alireza0/s-ui/nginx"
)

// sniService gives a service on a fake nginx and a fresh database, and
// stops nginx when the test ends. Shutdown arrives with sni_apply.go (the
// next task), which switches this cleanup to it.
func sniService(t *testing.T) (*SniService, string) {
	t.Helper()
	dir := testnginx.Install(t, testnginx.Foreground)
	settingTestDB(t)
	s := NewSniServiceWithManager(nginx.NewManager())
	t.Cleanup(func() { _ = s.manager.Stop() })
	return s, dir
}

func addRoute(t *testing.T, route model.SniRoute) model.SniRoute {
	t.Helper()
	route.Id = 0
	if err := database.GetDB().Create(&route).Error; err != nil {
		t.Fatal(err)
	}
	return route
}

// addInboundOnPort stores an enabled inbound listening on port.
func addInboundOnPort(t *testing.T, tag string, port int) {
	t.Helper()
	inbound := model.Inbound{
		Type: "vless", Tag: tag, Enable: true,
		Options: json.RawMessage(fmt.Sprintf(`{"listen_port":%d}`, port)),
		Addrs:   json.RawMessage(`[]`), OutJson: json.RawMessage(`{}`),
	}
	if err := database.GetDB().Create(&inbound).Error; err != nil {
		t.Fatal(err)
	}
}

func TestSniRenderSkipsDisabledAndInvalidRows(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	addRoute(t, model.SniRoute{Enable: true, ServerName: "chat.bing.com", Target: "127.0.0.1:35005"})
	off := addRoute(t, model.SniRoute{Enable: true, ServerName: "off.bing.com", Target: "127.0.0.1:35006"})
	if err := database.GetDB().Model(&model.SniRoute{}).Where("`id` = ?", off.Id).Update("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	bad := addRoute(t, model.SniRoute{Enable: true, ServerName: "bad name", Target: "127.0.0.1:35007"})

	conf, warnings, err := s.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"listen 443;",
		"default          127.0.0.1:0;",
		"chat.bing.com    127.0.0.1:35005;",
		"www.bing.com    127.0.0.1:35004;",
		"proxy_protocol off;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %q:\n%s", want, conf)
		}
	}
	for _, unwanted := range []string{"off.bing.com", "bad name"} {
		if strings.Contains(conf, unwanted) {
			t.Errorf("config renders %q:\n%s", unwanted, conf)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], fmt.Sprintf("#%d", bad.Id)) {
		t.Errorf("warnings = %v, want one about route #%d", warnings, bad.Id)
	}

	routes, err := s.Routes()
	if err != nil || len(routes) != 4 {
		t.Fatalf("Routes = %d rows, %v; want all 4", len(routes), err)
	}
	if routes[0].ServerName != "bad name" {
		t.Errorf("Routes is not ordered by name: %v", routes)
	}
}

func TestSniRenderFollowsSettings(t *testing.T) {
	s, _ := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	if err := s.SetSniSettings(true, 8443, "10.0.0.2:9443", true); err != nil {
		t.Fatal(err)
	}
	conf, _, err := s.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"listen 8443;", "default          10.0.0.2:9443;", "proxy_protocol on;"} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %q:\n%s", want, conf)
		}
	}
	settings, err := s.Settings()
	want := SniSettings{Enabled: true, ListenPort: 8443, DefaultTarget: "10.0.0.2:9443", ProxyProtocol: true}
	if err != nil || settings != want {
		t.Errorf("Settings = %+v, %v; want %+v", settings, err, want)
	}
}

func TestSniValidateRoute(t *testing.T) {
	s, _ := sniService(t)
	db := database.GetDB()
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})
	existing := addRoute(t, model.SniRoute{Enable: true, ServerName: "www.microsoft.com", Target: "127.0.0.1:35001"})
	addInboundOnPort(t, "vl", 35004)

	cases := []struct {
		name    string
		route   model.SniRoute
		wantErr string
		warned  bool
	}{
		{"normalizes name and target", model.SniRoute{ServerName: " Chat.Bing.com ", Target: ":35005"}, "", true},
		{"a port with an enabled inbound is not warned about", model.SniRoute{ServerName: "in.bing.com", Target: "127.0.0.1:35004"}, "", false},
		{"editing a row is not a duplicate of itself", model.SniRoute{Id: existing.Id, ServerName: "www.microsoft.com", Target: "127.0.0.1:35001"}, "", true},
		{"wildcard", model.SniRoute{ServerName: "*.bing.com", Target: "127.0.0.1:35004"}, "may only contain", false},
		{"empty name", model.SniRoute{ServerName: " ", Target: "127.0.0.1:35004"}, "empty", false},
		{"hostname target", model.SniRoute{ServerName: "a.bing.com", Target: "npm.example.com:443"}, "not an IP address", false},
		{"target without port", model.SniRoute{ServerName: "a.bing.com", Target: "127.0.0.1"}, "host:port", false},
		{"port out of range", model.SniRoute{ServerName: "a.bing.com", Target: "127.0.0.1:70000"}, "1-65535", false},
		{"duplicate name", model.SniRoute{ServerName: "www.bing.com", Target: "127.0.0.1:35005"}, "already has a route", false},
		{"loops back to the listen port", model.SniRoute{ServerName: "a.bing.com", Target: "[::1]:443"}, "listen port", false},
		{"remote target is never checked against inbounds", model.SniRoute{ServerName: "a.bing.com", Target: "10.0.0.2:9443"}, "", false},
	}
	for _, c := range cases {
		route := c.route
		warnings, err := validateRoute(db, &route, 443)
		if c.wantErr == "" && err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: %v, want an error mentioning %q", c.name, err, c.wantErr)
			continue
		}
		if warned := len(warnings) > 0; warned != c.warned {
			t.Errorf("%s: warnings = %v, warned = %v", c.name, warnings, c.warned)
		}
	}

	normalized := model.SniRoute{ServerName: " Chat.Bing.com ", Target: ":35005"}
	if _, err := validateRoute(db, &normalized, 443); err != nil {
		t.Fatal(err)
	}
	if normalized.ServerName != "chat.bing.com" || normalized.Target != "127.0.0.1:35005" {
		t.Errorf("validateRoute did not normalize in place: %+v", normalized)
	}
}

func TestInboundTagsOnPort(t *testing.T) {
	s, _ := sniService(t)
	db := database.GetDB()
	addInboundOnPort(t, "on-35004", 35004)
	addInboundOnPort(t, "on-35005", 35005)
	// The enable column defaults to true on Create; write the switch after.
	addInboundOnPort(t, "off-35004", 35004)
	if err := db.Model(&model.Inbound{}).Where("`tag` = ?", "off-35004").Update("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	broken := model.Inbound{Type: "mixed", Tag: "unparsable", Enable: true, Options: json.RawMessage(`{`), Addrs: json.RawMessage(`[]`), OutJson: json.RawMessage(`{}`)}
	if err := db.Create(&broken).Error; err != nil {
		t.Fatal(err)
	}

	tags, err := inboundTagsOnPort(db, 35004)
	if err != nil || len(tags) != 1 || tags[0] != "on-35004" {
		t.Errorf("inboundTagsOnPort(35004) = %v, %v; want [on-35004]", tags, err)
	}
	if !hasEnabledInboundOnPort(db, 35005) {
		t.Error("hasEnabledInboundOnPort(35005) = false")
	}
	if hasEnabledInboundOnPort(db, 443) {
		t.Error("hasEnabledInboundOnPort(443) = true; nothing listens there")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./service/ -run 'Sni|InboundTags' -v 2>&1 | head -5`
Expected: 编译失败 `undefined: SniService`、`undefined: NewSniServiceWithManager`、`undefined: validateRoute`。

- [ ] **Step 3: 写 SniService**

新建 `service/sni.go`：

```go
package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/nginx"

	"gorm.io/gorm"
)

// SniService keeps the SNI route table and the nginx process running it in
// step. Every write path ends in Apply (sni_apply.go): render the table,
// check the file with nginx -t, reload.
type SniService struct {
	SettingService
	manager *nginx.Manager
	state   *sniState
	// closed is set by Shutdown. RestartApp runs Stop and then Start in one
	// process, and the instance the old Start had must not bring nginx back
	// up after the new one took over. Guarded by state.applyMu.
	closed bool
}

// sniState is what every SniService shares. The panel runs two -- one for
// the API, one for the app's own start and stop -- and both must agree on
// whether the panel is stopping.
type sniState struct {
	applyMu       sync.Mutex // serializes Apply, Restart and Shutdown
	stopped       bool       // the panel is stopping: nothing may start nginx
	lastAppliedAt atomic.Int64
}

var (
	globalNginxManager *nginx.Manager
	globalSniState     = &sniState{}
)

func init() {
	globalNginxManager = nginx.NewManager()
}

// NewSniService returns the panel's service, on the global manager and state.
func NewSniService() *SniService {
	return newSniService(globalNginxManager, globalSniState)
}

// NewSniServiceWithManager returns a service on its own state, for tests.
func NewSniServiceWithManager(m *nginx.Manager) *SniService {
	return newSniService(m, &sniState{})
}

func newSniService(manager *nginx.Manager, state *sniState) *SniService {
	return &SniService{manager: manager, state: state}
}

func (s *SniService) Settings() (SniSettings, error) {
	settings := SniSettings{}
	var err error
	if settings.Enabled, err = s.GetSniEnabled(); err != nil {
		return settings, err
	}
	if settings.ListenPort, err = s.GetSniListenPort(); err != nil {
		return settings, err
	}
	if settings.DefaultTarget, err = s.GetSniDefaultTarget(); err != nil {
		return settings, err
	}
	settings.ProxyProtocol, err = s.GetSniProxyProtocol()
	return settings, err
}

// Routes is the whole table, lowest name first.
func (s *SniService) Routes() ([]model.SniRoute, error) {
	return listRoutes(false)
}

func listRoutes(enabledOnly bool) ([]model.SniRoute, error) {
	routes := make([]model.SniRoute, 0)
	query := database.GetDB().Model(&model.SniRoute{})
	if enabledOnly {
		query = query.Where("`enable` = ?", true)
	}
	err := query.Order("`server_name`").Find(&routes).Error
	return routes, err
}

// Render produces the config from the table as it is now. A row that only
// direct database editing could have left invalid is skipped with a
// warning, so one bad row never takes routing down.
func (s *SniService) Render() (string, []string, error) {
	routes, err := listRoutes(true)
	if err != nil {
		return "", nil, err
	}
	settings, err := s.Settings()
	if err != nil {
		return "", nil, err
	}
	data := nginx.ConfData{
		ListenPort:    settings.ListenPort,
		DefaultTarget: settings.DefaultTarget,
		ProxyProtocol: settings.ProxyProtocol,
	}
	if data.DefaultTarget == "" {
		// Nothing to send unmatched names to: port 0 is refused at connect
		// time, and nginx -t takes the address.
		data.DefaultTarget = "127.0.0.1:0"
	}
	var warnings []string
	for _, r := range routes {
		target, err := normalizeTarget(r.Target)
		if err == nil {
			err = validServerName(r.ServerName)
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("跳过无效路由 #%d (%s): %v", r.Id, r.ServerName, err))
			continue
		}
		data.Routes = append(data.Routes, nginx.Route{ServerName: r.ServerName, Target: target})
	}
	conf, err := nginx.Render(data)
	return conf, warnings, err
}

// validateRoute normalizes route in place and enforces what may not enter
// the table at all; what is merely suspicious comes back as a warning.
func validateRoute(tx *gorm.DB, route *model.SniRoute, listenPort int) ([]string, error) {
	name := strings.ToLower(strings.TrimSpace(route.ServerName))
	if err := validServerName(name); err != nil {
		return nil, err
	}
	target, err := normalizeTarget(route.Target)
	if err != nil {
		return nil, err
	}
	var warnings []string
	if port, loop := loopbackPort(target); loop {
		if port == listenPort {
			return nil, fmt.Errorf("target %s points back at the listen port %d", target, listenPort)
		}
		if !hasEnabledInboundOnPort(tx, port) {
			warnings = append(warnings, fmt.Sprintf("目标 %s 没有对应启用的入站（若目标为其他服务可忽略）", target))
		}
	}
	var dup int64
	if err := tx.Model(&model.SniRoute{}).Where("`server_name` = ? AND `id` <> ?", name, route.Id).Count(&dup).Error; err != nil {
		return nil, err
	}
	if dup > 0 {
		return nil, fmt.Errorf("server name %s already has a route", name)
	}
	route.ServerName, route.Target = name, target
	return warnings, nil
}

// inboundTagsOnPort names the enabled inbounds listening on port, by the
// listen_port in their options. One whose options do not parse is on no
// port as far as this can tell.
func inboundTagsOnPort(tx *gorm.DB, port int) ([]string, error) {
	var inbounds []model.Inbound
	if err := tx.Model(&model.Inbound{}).Where("`enable` = ?", true).Find(&inbounds).Error; err != nil {
		return nil, err
	}
	var tags []string
	for _, inbound := range inbounds {
		var options struct {
			ListenPort int `json:"listen_port"`
		}
		if json.Unmarshal(inbound.Options, &options) != nil {
			continue
		}
		if options.ListenPort == port {
			tags = append(tags, inbound.Tag)
		}
	}
	return tags, nil
}

func hasEnabledInboundOnPort(tx *gorm.DB, port int) bool {
	tags, err := inboundTagsOnPort(tx, port)
	return err == nil && len(tags) > 0
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./service/ -run 'Sni|InboundTags' -v`
Expected: `TestSniRenderSkipsDisabledAndInvalidRows`、`TestSniRenderFollowsSettings`、`TestSniValidateRoute`、`TestInboundTagsOnPort` 均 `--- PASS`。

- [ ] **Step 5: 提交**

```bash
git add service/sni.go service/sni_test.go
git commit -m "$(cat <<'EOF'
feat(sni): SniService——路由表读取、配置渲染与行校验

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---
## Task 6: 应用配置——写文件、`nginx -t`、热重载/回滚、生命周期

**Files:**
- Create: `service/sni_apply.go`、`service/sni_apply_test.go`
- Modify: `service/sni_test.go`（`sniService` 的清理从 `manager.Stop` 换成 `Shutdown`，一行）

- [ ] **Step 1: 写失败的测试**

新建 `service/sni_apply_test.go`：

```go
package service

import (
	"os"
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

// waitUntil polls cond for two seconds and returns whether it held.
func waitUntil(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

func TestSniApplyStartsReloadsAndKeepsTheRunningConfig(t *testing.T) {
	s, dir := sniService(t)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004"})

	result, err := s.Apply()
	if err != nil || !result.Applied || result.NginxError != "" || result.Warnings == nil {
		t.Fatalf("Apply = %+v, %v", result, err)
	}
	st, err := s.Status()
	if err != nil || !st.Running || st.Pid == 0 || !st.Enabled || st.ListenPort != 443 || st.LastAppliedAt == 0 || st.LastOutput == nil {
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
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "chat.bing.com") {
		t.Errorf("the reload did not follow the table:\n%s", conf)
	}

	// A file nginx refuses is not left on disk, and the master keeps the
	// configuration it had.
	testnginx.Reject(t, dir)
	addRoute(t, model.SniRoute{Enable: true, ServerName: "www.microsoft.com", Target: "127.0.0.1:35001"})
	result, err = s.Apply()
	if err == nil || result.Applied || !strings.Contains(result.NginxError, "nginx -t") {
		t.Fatalf("Apply with nginx -t failing = %+v, %v", result, err)
	}
	if conf := readConf(t, s.manager.ConfPath()); strings.Contains(conf, "www.microsoft.com") {
		t.Errorf("the rejected config stayed on disk:\n%s", conf)
	}
	if st3, _ := s.Status(); !st3.Running || st3.Pid != pid || st3.LastAppliedAt != st2.LastAppliedAt {
		t.Errorf("a failed apply took nginx down or counted as applied: %+v", st3)
	}
	testnginx.Accept(t, dir)
	if result, err = s.Apply(); err != nil || !result.Applied {
		t.Errorf("Apply after the config was accepted again = %+v, %v", result, err)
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

	// A crash is on the card until a restart succeeds.
	testnginx.SetBody(t, dir, "echo boom\nexit 3")
	if result, err := s.Restart(); err != nil || !result.Applied {
		t.Fatalf("Restart into a crashing nginx = %+v, %v", result, err)
	}
	if !waitUntil(func() bool { st := s.manager.Status(); return !st.Running && st.LastExitError != "" }) {
		t.Fatalf("the crash never reached the status: %+v", s.manager.Status())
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
```

- [ ] **Step 2: 跑测试确认失败**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./service/ -run 'SniApply|SniAfter|SniRestart|SniBootstrap' -v 2>&1 | head -5`
Expected: 编译失败 `undefined: ApplyResult`、`s.Apply undefined`、`s.Restart undefined`、`s.Bootstrap undefined`。

- [ ] **Step 3: 写 apply / 生命周期**

新建 `service/sni_apply.go`：

```go
package service

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/logger"
	"github.com/alireza0/s-ui/nginx"
)

// ApplyResult is what one apply did, for the page: whether nginx ended up
// running the table as it is now, what was suspicious about it, and what
// nginx said if it refused.
type ApplyResult struct {
	Applied    bool     `json:"applied"`
	Warnings   []string `json:"warnings"`
	NginxError string   `json:"nginxError"`
}

// SniStatus is the page's status card: the process, plus the settings that
// decide whether it should be running at all.
type SniStatus struct {
	nginx.Status
	Enabled       bool  `json:"enabled"`
	ListenPort    int   `json:"listenPort"`
	LastAppliedAt int64 `json:"lastAppliedAt"` // unix seconds, 0 never
}

// Apply brings nginx in line with the table: render, write, nginx -t, then
// reload the running master or start one. Nothing changes in the running
// nginx unless the new file passed nginx -t; a file nginx refuses is put
// back before the error is returned.
func (s *SniService) Apply() (ApplyResult, error) {
	s.state.applyMu.Lock()
	defer s.state.applyMu.Unlock()
	return s.applyLocked()
}

func (s *SniService) applyLocked() (ApplyResult, error) {
	result := ApplyResult{Warnings: []string{}}
	if s.state.stopped {
		return result, errors.New("panel is stopping")
	}
	conf, warnings, err := s.Render()
	result.Warnings = append([]string{}, warnings...)
	if err != nil {
		result.NginxError = err.Error()
		return result, err
	}
	settings, err := s.Settings()
	if err != nil {
		result.NginxError = err.Error()
		return result, err
	}
	if ok, reason := s.manager.Available(); !ok {
		result.NginxError = reason
		return result, fmt.Errorf("%w: %s", nginx.ErrUnavailable, reason)
	}
	if !settings.Enabled {
		// Routing is off: whatever is running must not keep the port.
		if err := s.manager.Stop(); err != nil {
			result.NginxError = err.Error()
			return result, err
		}
		s.state.lastAppliedAt.Store(time.Now().Unix())
		result.Applied = true
		return result, nil
	}

	path := s.manager.ConfPath()
	previous, hadPrevious := readConfFile(path)
	if err := writeFileAtomic(path, conf); err != nil {
		result.NginxError = err.Error()
		return result, err
	}
	if err := s.manager.Test(); err != nil {
		// nginx -t reads the file on disk: put back what it last accepted.
		result.NginxError = err.Error()
		if restoreErr := restoreConf(path, previous, hadPrevious); restoreErr != nil {
			return result, fmt.Errorf("%w (and restoring the previous config failed: %v)", err, restoreErr)
		}
		return result, err
	}

	if s.manager.Running() {
		err = s.manager.Reload()
		if errors.Is(err, nginx.ErrNotRunning) {
			// The master died between the check and the signal. Stop waits
			// for its exit to be recorded, then Start is clean.
			if err = s.manager.Stop(); err == nil {
				err = s.manager.Start()
			}
		}
	} else {
		err = s.manager.Start()
	}
	if err != nil {
		if errors.Is(err, nginx.ErrStopping) {
			err = errors.New("nginx is stopping")
		}
		result.NginxError = err.Error()
		return result, err
	}
	s.state.lastAppliedAt.Store(time.Now().Unix())
	result.Applied = true
	return result, nil
}

// Restart replaces the nginx process -- for when a reload is not enough, or
// the master crashed and the card shows its exit. The configuration is
// applied afresh, so a restart also picks up a row fixed since.
func (s *SniService) Restart() (ApplyResult, error) {
	s.state.applyMu.Lock()
	defer s.state.applyMu.Unlock()
	if s.state.stopped {
		return ApplyResult{Warnings: []string{}}, errors.New("panel is stopping")
	}
	// Stop answers nil when nothing runs. Unavailable is reported by
	// applyLocked, with the reason.
	_ = s.manager.Stop()
	return s.applyLocked()
}

func (s *SniService) Status() (SniStatus, error) {
	settings, err := s.Settings()
	if err != nil {
		return SniStatus{}, err
	}
	return SniStatus{
		Status:        s.manager.Status(),
		Enabled:       settings.Enabled,
		ListenPort:    settings.ListenPort,
		LastAppliedAt: s.state.lastAppliedAt.Load(),
	}, nil
}

// Bootstrap is the app's start hook: bring the table in from the static
// config once, then apply. It logs instead of returning -- nothing upstream
// would act on it, and the page shows the outcome.
func (s *SniService) Bootstrap() {
	s.state.applyMu.Lock()
	if s.closed {
		// Shutdown ran on this instance after Start was queued.
		s.state.applyMu.Unlock()
		return
	}
	s.state.stopped = false
	s.state.applyMu.Unlock()

	if err := s.seed(); err != nil {
		logger.Warning("sni: seeding routes: ", err)
	}
	result, err := s.Apply()
	for _, w := range result.Warnings {
		logger.Warning("sni: ", w)
	}
	if err != nil {
		logger.Warning("sni: configuration not applied: ", err)
	}
}

// seedRoutes are the routes the static nginx.conf shipped with, for an
// installation that upgrades to the panel-managed config.
var seedRoutes = []model.SniRoute{
	{Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35004", Remark: "migrated from static nginx.conf"},
	{Enable: true, ServerName: "chat.bing.com", Target: "127.0.0.1:35005", Remark: "migrated from static nginx.conf"},
	{Enable: true, ServerName: "www.microsoft.com", Target: "127.0.0.1:35001", Remark: "migrated from static nginx.conf"},
}

// seed copies seedRoutes into the table once per installation. A name that
// already has a route is left alone: the operator may have edited it.
func (s *SniService) seed() error {
	seeded, err := s.getSniSeeded()
	if err != nil {
		return err
	}
	if seeded {
		return nil
	}
	db := database.GetDB()
	for _, route := range seedRoutes {
		var count int64
		if err := db.Model(&model.SniRoute{}).Where("`server_name` = ?", route.ServerName).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		if err := db.Create(&route).Error; err != nil {
			return err
		}
	}
	return s.markSniSeeded()
}

// Shutdown is the app's stop hook. It marks the state stopped first, so an
// apply queued behind the lock -- a save the operator clicked as the panel
// went down -- is refused instead of starting nginx again.
func (s *SniService) Shutdown() {
	s.state.applyMu.Lock()
	defer s.state.applyMu.Unlock()
	s.state.stopped = true
	s.closed = true
	if err := s.manager.Stop(); err != nil && !errors.Is(err, nginx.ErrUnavailable) {
		logger.Warning("sni: stopping nginx: ", err)
	}
}

// writeFileAtomic writes content to path through a sibling temp file and a
// rename, so a reload never reads a half-written config.
func writeFileAtomic(path, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readConfFile returns the file nginx last accepted, for a rollback. A missing
// file is not an error: there was nothing to restore. (The test file has its
// own readConf(t, path); Go has no overloading, so the names differ.)
func readConfFile(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func restoreConf(path, content string, existed bool) error {
	if !existed {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return writeFileAtomic(path, content)
}
```

再把 `service/sni_test.go` 里 `sniService` 的清理 `t.Cleanup(func() { _ = s.manager.Stop() })` 换成 `t.Cleanup(s.Shutdown)`：现在关停要走 `Shutdown`（置 `stopped`/`closed`），而不只是停进程。

- [ ] **Step 4: 跑测试确认通过**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./service/ -run 'Sni' -v`
Expected: Task 5 的 4 个 + 本任务 6 个 `--- PASS`，`TestSniRestartReplacesTheProcess` 约 0.2s。

- [ ] **Step 5: 提交**

```bash
git add service/sni_apply.go service/sni_apply_test.go service/sni_test.go
git commit -m "$(cat <<'EOF'
feat(sni): 应用配置——写文件、nginx -t、热重载与回滚

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---

## Task 7: 保存路由/设置与审计日志

**Files:**
- Create: `service/sni_save.go`、`service/sni_save_test.go`
- Modify: `service/sni.go`（`validateRoute` 的 `var warnings []string` → `warnings := []string{}`）

- [ ] **Step 1: 写失败的测试**

新建 `service/sni_save_test.go`：

```go
package service

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/internal/testnginx"
)

// changes lists the SNI audit rows in the order they were written.
func changes(t *testing.T) []model.Changes {
	t.Helper()
	var rows []model.Changes
	if err := database.GetDB().Where("`key` = ?", "sni").Order("`id`").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestSniSaveRoute(t *testing.T) {
	s, _ := sniService(t)
	addInboundOnPort(t, "vl", 35004)

	// new ignores the id and timestamps the client sent.
	result, err := s.SaveRoute("admin", "new", mustJSON(t, model.SniRoute{Id: 42, Enable: true, ServerName: "Www.Bing.com", Target: ":35004", Remark: "r", CreatedAt: time.Unix(1, 0)}))
	if err != nil || !result.Applied || len(result.Warnings) != 0 {
		t.Fatalf("SaveRoute new = %+v, %v", result, err)
	}
	routes, _ := s.Routes()
	if len(routes) != 1 || routes[0].Id == 42 || routes[0].ServerName != "www.bing.com" || routes[0].Target != "127.0.0.1:35004" || routes[0].Remark != "r" {
		t.Fatalf("stored %v", routes)
	}
	if routes[0].CreatedAt.Unix() < time.Now().Add(-time.Minute).Unix() {
		t.Errorf("the client's CreatedAt was kept: %v", routes[0].CreatedAt)
	}
	saved := routes[0]

	// A route saved disabled stays disabled and is not rendered; a target
	// without an inbound is a warning, not a refusal.
	result, err = s.SaveRoute("admin", "new", mustJSON(t, model.SniRoute{Enable: false, ServerName: "off.bing.com", Target: "127.0.0.1:35006"}))
	if err != nil || !result.Applied || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "没有对应启用的入站") {
		t.Fatalf("SaveRoute new, disabled = %+v, %v", result, err)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "www.bing.com") || strings.Contains(conf, "off.bing.com") {
		t.Errorf("the config on disk is not the table:\n%s", conf)
	}

	// edit keeps CreatedAt and the row's identity.
	result, err = s.SaveRoute("admin", "edit", mustJSON(t, model.SniRoute{Id: saved.Id, Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:35005", Remark: "edited"}))
	if err != nil || !result.Applied {
		t.Fatalf("SaveRoute edit = %+v, %v", result, err)
	}
	var after model.SniRoute
	if err := database.GetDB().First(&after, saved.Id).Error; err != nil {
		t.Fatal(err)
	}
	if after.Target != "127.0.0.1:35005" || after.Remark != "edited" || !after.CreatedAt.Equal(saved.CreatedAt) {
		t.Errorf("edit = %+v; want CreatedAt %v kept", after, saved.CreatedAt)
	}

	// Hard refusals write nothing -- not the table, not the log.
	before := changes(t)
	for name, c := range map[string]struct {
		action string
		data   any
		want   string
	}{
		"edit into the listen port": {"edit", model.SniRoute{Id: saved.Id, Enable: true, ServerName: "www.bing.com", Target: "127.0.0.1:443"}, "listen port"},
		"duplicate name":            {"new", model.SniRoute{Enable: true, ServerName: "WWW.BING.COM", Target: "127.0.0.1:35005"}, "already has a route"},
		"missing id":                {"edit", model.SniRoute{Enable: true, ServerName: "a.bing.com", Target: "127.0.0.1:35005"}, "no id"},
		"missing row":               {"edit", model.SniRoute{Id: 999, Enable: true, ServerName: "a.bing.com", Target: "127.0.0.1:35005"}, "not found"},
		"wildcard":                  {"new", model.SniRoute{Enable: true, ServerName: "*.bing.com", Target: "127.0.0.1:35005"}, "may only contain"},
		"delete missing row":        {"del", map[string]any{"id": 999}, "not found"},
		"unknown action":            {"apply", map[string]any{}, "unknown action"},
	} {
		result, err := s.SaveRoute("admin", c.action, mustJSON(t, c.data))
		if err == nil || !strings.Contains(err.Error(), c.want) || result.Applied {
			t.Errorf("%s: SaveRoute = %+v, %v; want an error mentioning %q", name, result, err, c.want)
		}
	}
	if got := changes(t); len(got) != len(before) {
		t.Errorf("a refused save wrote an audit row: %d before, %d after", len(before), len(got))
	}
	var count int64
	if err := database.GetDB().Model(&model.SniRoute{}).Count(&count).Error; err != nil || count != 2 {
		t.Errorf("a refused save changed the table: %d rows (%v)", count, err)
	}

	// del removes the row and reloads.
	result, err = s.SaveRoute("admin", "del", mustJSON(t, map[string]uint{"id": saved.Id}))
	if err != nil || !result.Applied {
		t.Fatalf("SaveRoute del = %+v, %v", result, err)
	}
	if conf := readConf(t, s.manager.ConfPath()); strings.Contains(conf, "www.bing.com") {
		t.Errorf("the deleted route is still in the config:\n%s", conf)
	}

	rows := changes(t)
	var actions []string
	for _, r := range rows {
		actions = append(actions, r.Action)
		if r.Actor != "admin" || r.Key != "sni" {
			t.Errorf("audit row %+v has the wrong actor or key", r)
		}
	}
	sort.Strings(actions)
	if got := strings.Join(actions, ","); got != "del,edit,new,new" {
		t.Errorf("audit actions = %s", got)
	}
}

func TestSniSaveSettingsWarnsAboutInboundOnThePort(t *testing.T) {
	s, _ := sniService(t)
	addInboundOnPort(t, "vl", 8443)

	result, err := s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 8443, ProxyProtocol: true})
	if err != nil || !result.Applied || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "8443") || !strings.Contains(result.Warnings[0], "vl") {
		t.Fatalf("SaveSettings = %+v, %v", result, err)
	}
	if st, _ := s.Status(); st.ListenPort != 8443 || !st.Enabled {
		t.Errorf("Status = %+v", st)
	}
	if conf := readConf(t, s.manager.ConfPath()); !strings.Contains(conf, "listen 8443;") || !strings.Contains(conf, "proxy_protocol on;") {
		t.Errorf("the config on disk lacks the settings:\n%s", conf)
	}
	if rows := changes(t); len(rows) != 1 || rows[0].Action != "settings" || rows[0].Actor != "admin" {
		t.Errorf("audit rows = %+v", rows)
	}

	// A refused port changes nothing and logs nothing.
	if _, err := s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 2095}); err == nil || !strings.Contains(err.Error(), "panel's own port") {
		t.Errorf("the panel's port was accepted: %v", err)
	}
	if st, _ := s.Status(); st.ListenPort != 8443 {
		t.Errorf("a refused save changed the port: %+v", st)
	}
	if got := changes(t); len(got) != 1 {
		t.Errorf("a refused save wrote an audit row: %+v", got)
	}
}

// nginx refusing the config is not a failed save: the row (or the setting)
// stays, the error is nil, and nginx's message travels in NginxError for the
// page to show.
func TestSniSaveKeepsTheWriteWhenNginxRejectsTheConfig(t *testing.T) {
	s, dir := sniService(t)
	testnginx.Reject(t, dir)

	result, err := s.SaveRoute("admin", "new", mustJSON(t, model.SniRoute{Enable: true, ServerName: "test.bing.com", Target: "127.0.0.1:35009"}))
	if err != nil || result.Applied || !strings.Contains(result.NginxError, "nginx -t") {
		t.Errorf("SaveRoute with nginx refusing = %+v, %v", result, err)
	}
	result, err = s.SaveSettings("admin", SniSettings{Enabled: true, ListenPort: 8443})
	if err != nil || result.Applied || !strings.Contains(result.NginxError, "nginx -t") {
		t.Errorf("SaveSettings with nginx refusing = %+v, %v", result, err)
	}
	routes, err := s.Routes()
	if err != nil || len(routes) != 1 || routes[0].ServerName != "test.bing.com" {
		t.Fatalf("the row was not kept: %v, %v", routes, err)
	}
	if port, err := s.GetSniListenPort(); err != nil || port != 8443 {
		t.Errorf("the setting was not kept: listen port = %d, %v", port, err)
	}
	if rows := changes(t); len(rows) != 2 {
		t.Errorf("audit rows = %+v", rows)
	}
	if s.manager.Running() {
		t.Error("nginx was started although -t failed")
	}

	// Once nginx accepts again, the same row applies.
	testnginx.Accept(t, dir)
	saved := routes[0]
	saved.Target = "127.0.0.1:35010"
	result, err = s.SaveRoute("admin", "edit", mustJSON(t, saved))
	if err != nil || !result.Applied || result.NginxError != "" {
		t.Errorf("SaveRoute after nginx accepts again = %+v, %v", result, err)
	}
}

func TestSniRecordChange(t *testing.T) {
	s, _ := sniService(t)
	if err := s.RecordChange("admin", "reload", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordChange("admin", "restart", ApplyResult{Applied: true, Warnings: []string{}}); err != nil {
		t.Fatal(err)
	}
	rows := changes(t)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %+v", rows)
	}
	if string(rows[0].Obj) != "{}" || !strings.Contains(string(rows[1].Obj), `"applied":true`) {
		t.Errorf("audit objects = %s, %s", rows[0].Obj, rows[1].Obj)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./service/ -run 'SniSave|SniRecordChange' -v 2>&1 | head -5`
Expected: 编译失败 `s.SaveRoute undefined`、`s.SaveSettings undefined`、`s.RecordChange undefined`。

- [ ] **Step 3: 写保存路径**

新建 `service/sni_save.go`：

```go
package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"

	"gorm.io/gorm"
)

// SaveRoute is the page's write path: new, edit or del, in one transaction
// with its audit row, then Apply. The row is validated hard inside the
// transaction and soft on the way out: a warning does not stop the save, an
// error does and nothing is written.
//
// The error is for the write only. Once the row is committed a nginx
// problem is reported in NginxError with a nil error -- the save happened,
// and the page shows the nginx message next to the row it saved.
func (s *SniService) SaveRoute(actor, action string, data json.RawMessage) (ApplyResult, error) {
	listenPort, err := s.GetSniListenPort()
	if err != nil {
		return ApplyResult{}, err
	}
	warnings := []string{}
	err = database.GetDB().Transaction(func(tx *gorm.DB) error {
		switch action {
		case "new", "edit":
			var route model.SniRoute
			if err := json.Unmarshal(data, &route); err != nil {
				return fmt.Errorf("route data: %w", err)
			}
			if action == "new" {
				// A client that sends an id means "edit"; a new row gets
				// its own, and its own timestamps.
				route.Id = 0
				route.CreatedAt, route.UpdatedAt = time.Time{}, time.Time{}
			} else if route.Id == 0 {
				return errors.New("route has no id")
			}
			var err error
			if warnings, err = validateRoute(tx, &route, listenPort); err != nil {
				return err
			}
			if action == "new" {
				err = tx.Create(&route).Error
			} else {
				var cur model.SniRoute
				if err = tx.Where("`id` = ?", route.Id).First(&cur).Error; err != nil {
					if database.IsNotFound(err) {
						return fmt.Errorf("route not found: #%d", route.Id)
					}
					return err
				}
				cur.Enable, cur.ServerName, cur.Target, cur.Remark = route.Enable, route.ServerName, route.Target, route.Remark
				err = tx.Save(&cur).Error
			}
			if err != nil {
				return err
			}
		case "del":
			var payload struct {
				Id uint `json:"id"`
			}
			if err := json.Unmarshal(data, &payload); err != nil {
				return fmt.Errorf("route data: %w", err)
			}
			var stored model.SniRoute
			if err := tx.Where("`id` = ?", payload.Id).First(&stored).Error; err != nil {
				if database.IsNotFound(err) {
					return fmt.Errorf("route not found: #%d", payload.Id)
				}
				return err
			}
			if err := tx.Delete(&model.SniRoute{}, payload.Id).Error; err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown action: %s", action)
		}
		// The audit row is part of the transaction: a change without its
		// trail is worse than no change.
		return recordChanges(tx, model.Changes{DateTime: time.Now().Unix(), Actor: actor, Key: "sni", Action: action, Obj: data})
	})
	if err != nil {
		return ApplyResult{}, err
	}
	result, err := s.Apply()
	if err != nil && result.NginxError == "" {
		result.NginxError = err.Error()
	}
	result.Warnings = append(warnings, result.Warnings...)
	return result, nil
}

// SaveSettings stores the listen settings and applies them. The operator is
// warned, not stopped, when the listen port is one the core's inbounds
// already use: nginx would fail to bind, and the status card says so. As in
// SaveRoute, the error is for the write; nginx's answer is in NginxError.
func (s *SniService) SaveSettings(actor string, settings SniSettings) (ApplyResult, error) {
	if err := s.SetSniSettings(settings.Enabled, settings.ListenPort, settings.DefaultTarget, settings.ProxyProtocol); err != nil {
		return ApplyResult{}, err
	}
	warnings := []string{}
	if settings.Enabled {
		if tags, err := inboundTagsOnPort(database.GetDB(), settings.ListenPort); err == nil && len(tags) > 0 {
			warnings = append(warnings, fmt.Sprintf("端口 %d 已被入站 %s 使用", settings.ListenPort, strings.Join(tags, ", ")))
		}
	}
	obj, _ := json.Marshal(settings) // a plain struct: cannot fail
	if err := recordChanges(database.GetDB(), model.Changes{DateTime: time.Now().Unix(), Actor: actor, Key: "sni", Action: "settings", Obj: obj}); err != nil {
		return ApplyResult{}, err
	}
	result, err := s.Apply()
	if err != nil && result.NginxError == "" {
		result.NginxError = err.Error()
	}
	result.Warnings = append(warnings, result.Warnings...)
	return result, nil
}

// RecordChange writes an audit row for an action that changed no table: a
// reload or restart from the page.
func (s *SniService) RecordChange(actor, action string, obj any) error {
	if obj == nil {
		obj = map[string]any{}
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	return recordChanges(database.GetDB(), model.Changes{DateTime: time.Now().Unix(), Actor: actor, Key: "sni", Action: action, Obj: data})
}
```

再把 `service/sni.go` 里 `validateRoute` 的 `var warnings []string` 改成 `warnings := []string{}`：保存结果里的 `warnings` 始终是 JSON 数组，前端不用判空。

- [ ] **Step 4: 跑测试确认通过**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./service/ -run 'Sni' -v`
Expected: Task 5–7 共 14 个 `--- PASS`。

- [ ] **Step 5: 提交**

```bash
git add service/sni_save.go service/sni_save_test.go service/sni.go
git commit -m "$(cat <<'EOF'
feat(sni): 保存路由/设置与审计日志

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---
## Task 8: API 路由组与 app 装配

**Files:**
- Create: `api/sniHandler.go`、`api/sniHandler_test.go`
- Modify: `api/apiService.go:32`（`service.FrpService` 之后加一行）、`api/apiHandler.go:19-22`（`ApiService` 字面量）、`:61-63`（frp 组与通用路由之间）、`app/app.go:27-28`（字段）、`:56-58`（Init）、`:107-111`（Start）、`:129`（Stop）

- [ ] **Step 1: 写失败的测试**

新建 `api/sniHandler_test.go`：

```go
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alireza0/s-ui/database"
	"github.com/alireza0/s-ui/database/model"
	"github.com/alireza0/s-ui/internal/testnginx"
	"github.com/alireza0/s-ui/nginx"
	"github.com/alireza0/s-ui/service"

	"github.com/gin-gonic/gin"
)

// sniApi gives an ApiService whose SNI service runs a fake nginx, on a
// fresh database, plus the fake's directory (testnginx.Reject/Accept). The
// other services are zero values: the SNI handlers never reach them.
func sniApi(t *testing.T) (*ApiService, string) {
	t.Helper()
	dir := testnginx.Install(t, testnginx.Foreground)
	if err := database.InitDB(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			if sqlDB, err := db.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
	})
	svc := service.NewSniServiceWithManager(nginx.NewManager())
	t.Cleanup(svc.Shutdown)
	return &ApiService{SniService: *svc}, dir
}

// sniCall runs one SNI handler as the router would and decodes the reply.
func sniCall(t *testing.T, a *ApiService, method, path string, form url.Values) Msg {
	t.Helper()
	var body string
	if form != nil {
		body = form.Encode()
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	switch method + " " + path {
	case "GET /sni/routes":
		a.GetSniRoutes(c)
	case "GET /sni/settings":
		a.GetSniSettings(c)
	case "GET /sni/status":
		a.GetSniStatus(c)
	case "GET /sni/config":
		a.GetSniConfig(c)
	case "POST /sni/save":
		a.SaveSniRoute(c, "admin")
	case "POST /sni/settings":
		a.SaveSniSettings(c, "admin")
	case "POST /sni/reload":
		a.ReloadSni(c, "admin")
	case "POST /sni/restart":
		a.RestartSni(c, "admin")
	default:
		t.Fatalf("no handler for %s %s", method, path)
	}
	var m Msg
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("decoding %q: %v", w.Body.String(), err)
	}
	return m
}

// replyObj returns the reply's object as the map the handlers send.
func replyObj(t *testing.T, m Msg) map[string]any {
	t.Helper()
	o, ok := m.Obj.(map[string]any)
	if !ok {
		t.Fatalf("reply obj is %T, want an object: %+v", m.Obj, m)
	}
	return o
}

func TestSniHandlersSaveReloadAndRefuse(t *testing.T) {
	a, _ := sniApi(t)

	m := sniCall(t, a, "GET", "/sni/routes", nil)
	if !m.Success || len(m.Obj.([]any)) != 0 {
		t.Fatalf("routes on a fresh database = %+v", m)
	}

	m = sniCall(t, a, "POST", "/sni/save", url.Values{
		"action": {"new"},
		"data":   {`{"enable":true,"serverName":"test.bing.com","target":"127.0.0.1:35009"}`},
	})
	if o := replyObj(t, m); !m.Success || o["applied"] != true || m.Msg != "" {
		t.Fatalf("save new = %+v", m)
	}
	m = sniCall(t, a, "POST", "/sni/reload", url.Values{})
	if o := replyObj(t, m); !m.Success || o["applied"] != true {
		t.Fatalf("reload = %+v", m)
	}

	// A refusal is a reply with the reason in msg, not a transport error.
	m = sniCall(t, a, "POST", "/sni/save", url.Values{"action": {"del"}, "data": {`{"id":999}`}})
	if m.Success || !strings.Contains(m.Msg, "not found") {
		t.Errorf("delete a missing route = %+v", m)
	}
	m = sniCall(t, a, "POST", "/sni/settings", url.Values{"enabled": {"yes"}, "listenPort": {"8443"}})
	if m.Success || !strings.Contains(m.Msg, "enabled") {
		t.Errorf("settings with enabled=yes = %+v", m)
	}

	m = sniCall(t, a, "POST", "/sni/settings", url.Values{
		"enabled": {"true"}, "listenPort": {"8443"}, "defaultTarget": {""}, "proxyProtocol": {"true"},
	})
	if o := replyObj(t, m); !m.Success || o["applied"] != true {
		t.Fatalf("save settings = %+v", m)
	}
	m = sniCall(t, a, "GET", "/sni/status", nil)
	if o := replyObj(t, m); !m.Success || o["available"] != true || o["running"] != true || o["enabled"] != true || o["listenPort"] != float64(8443) {
		t.Errorf("status = %+v", m)
	}
	m = sniCall(t, a, "GET", "/sni/config", nil)
	conf, _ := replyObj(t, m)["config"].(string)
	for _, want := range []string{"listen 8443;", "test.bing.com", "proxy_protocol on;"} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %q:\n%s", want, conf)
		}
	}
	m = sniCall(t, a, "POST", "/sni/restart", url.Values{})
	if o := replyObj(t, m); !m.Success || o["applied"] != true {
		t.Fatalf("restart = %+v", m)
	}

	// Reload and restart are operator actions: they are logged too; the
	// refused calls above are not.
	var rows []model.Changes
	if err := database.GetDB().Where("`key` = ?", "sni").Order("`id`").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, r := range rows {
		actions = append(actions, r.Action)
	}
	sort.Strings(actions)
	if got := strings.Join(actions, ","); got != "new,reload,restart,settings" {
		t.Errorf("audit actions = %s", got)
	}
}

// A nginx refusal after a committed write is success with nginx's message in
// the object -- not "保存失败" for a row that was saved (spec §10). The page
// shows nginxError itself; msg stays empty so HttpUtils adds nothing.
func TestSniHandlersReportANginxRefusalWithoutFailingTheSave(t *testing.T) {
	a, dir := sniApi(t)
	testnginx.Reject(t, dir)

	m := sniCall(t, a, "POST", "/sni/save", url.Values{
		"action": {"new"},
		"data":   {`{"enable":true,"serverName":"test.bing.com","target":"127.0.0.1:35009"}`},
	})
	o := replyObj(t, m)
	nginxErr, _ := o["nginxError"].(string)
	if !m.Success || m.Msg != "" || o["applied"] != false || !strings.Contains(nginxErr, "nginx -t") {
		t.Errorf("save with nginx refusing = %+v", m)
	}
	m = sniCall(t, a, "POST", "/sni/settings", url.Values{
		"enabled": {"true"}, "listenPort": {"8443"}, "defaultTarget": {""}, "proxyProtocol": {"false"},
	})
	o = replyObj(t, m)
	nginxErr, _ = o["nginxError"].(string)
	if !m.Success || m.Msg != "" || o["applied"] != false || !strings.Contains(nginxErr, "nginx -t") {
		t.Errorf("settings with nginx refusing = %+v", m)
	}
	if routes, err := a.SniService.Routes(); err != nil || len(routes) != 1 {
		t.Errorf("routes = %v, %v", routes, err)
	}
}

// The group is wired on the real router, ahead of the generic /:getAction
// and /:postAction that would otherwise take "sni" for an action name. The
// panel's own service answers there, with no nginx around: reads still work.
func TestSniGroupIsWiredOnThePanelRouter(t *testing.T) {
	srv := httptest.NewServer(loginEngine(t))
	defer srv.Close()
	cookie := login(t, srv, "admin", "admin")

	status, body, _ := panelRequest(t, srv, http.MethodGet, "sni/routes", nil, cookie)
	if status != http.StatusOK || !strings.Contains(body, `"success":true`) || !strings.Contains(body, `"obj":[]`) {
		t.Errorf("GET /api/sni/routes = %d %s", status, body)
	}
	status, body, _ = panelRequest(t, srv, http.MethodGet, "sni/status", nil, cookie)
	if status != http.StatusOK || !strings.Contains(body, `"success":true`) || !strings.Contains(body, `"listenPort":443`) {
		t.Errorf("GET /api/sni/status = %d %s", status, body)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./api/ -run 'Sni' -v 2>&1 | head -5`
Expected: 编译失败 `undefined: GetSniRoutes`（`ApiService` 还没有 `SniService`）、`undefined: service.NewSniServiceWithManager` 之外的符号以编译器为准。

- [ ] **Step 3: 写处理器**

新建 `api/sniHandler.go`：

```go
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/alireza0/s-ui/logger"
	"github.com/alireza0/s-ui/service"

	"github.com/gin-gonic/gin"
)

// GetSniRoutes 列出全部 SNI 路由
func (a *ApiService) GetSniRoutes(c *gin.Context) {
	routes, err := a.SniService.Routes()
	if err != nil {
		jsonMsg(c, "读取路由失败", err)
		return
	}
	jsonObj(c, routes, nil)
}

// GetSniSettings 返回监听设置
func (a *ApiService) GetSniSettings(c *gin.Context) {
	settings, err := a.SniService.Settings()
	if err != nil {
		jsonMsg(c, "读取设置失败", err)
		return
	}
	jsonObj(c, settings, nil)
}

// GetSniStatus 返回 nginx 进程状态与监听设置
func (a *ApiService) GetSniStatus(c *gin.Context) {
	status, err := a.SniService.Status()
	if err != nil {
		jsonMsg(c, "读取状态失败", err)
		return
	}
	jsonObj(c, status, nil)
}

// GetSniConfig 返回路由表当前渲染出的配置，供页面查看
func (a *ApiService) GetSniConfig(c *gin.Context) {
	conf, warnings, err := a.SniService.Render()
	if err != nil {
		jsonMsg(c, "渲染配置失败", err)
		return
	}
	jsonObj(c, map[string]any{"config": conf, "warnings": append([]string{}, warnings...)}, nil)
}

// SaveSniRoute 新增/编辑/删除一条路由，并热重载 nginx。
// err 只在写库/校验失败时出现；nginx 的拒绝在 result.NginxError 里，
// 回复仍是 success——行已经保存了。
func (a *ApiService) SaveSniRoute(c *gin.Context, loginUser string) {
	action := c.Request.FormValue("action")
	data := c.Request.FormValue("data")
	result, err := a.SniService.SaveRoute(loginUser, action, json.RawMessage(data))
	if err != nil {
		jsonMsg(c, "保存失败", err)
		return
	}
	jsonObj(c, result, nil)
}

// SaveSniSettings 保存监听设置，并应用到 nginx
func (a *ApiService) SaveSniSettings(c *gin.Context, loginUser string) {
	enabled, err := strconv.ParseBool(c.Request.FormValue("enabled"))
	if err != nil {
		jsonMsg(c, "参数错误", fmt.Errorf("enabled: %w", err))
		return
	}
	listenPort, err := strconv.Atoi(c.Request.FormValue("listenPort"))
	if err != nil {
		jsonMsg(c, "参数错误", fmt.Errorf("listenPort: %w", err))
		return
	}
	proxyProtocol, err := strconv.ParseBool(c.Request.FormValue("proxyProtocol"))
	if err != nil {
		jsonMsg(c, "参数错误", fmt.Errorf("proxyProtocol: %w", err))
		return
	}
	settings := service.SniSettings{
		Enabled:       enabled,
		ListenPort:    listenPort,
		DefaultTarget: c.Request.FormValue("defaultTarget"),
		ProxyProtocol: proxyProtocol,
	}
	result, err := a.SniService.SaveSettings(loginUser, settings)
	if err != nil {
		jsonMsg(c, "保存设置失败", err)
		return
	}
	jsonObj(c, result, nil)
}

// ReloadSni 让 nginx 重新读取配置（路由表被直接改过库时用）
func (a *ApiService) ReloadSni(c *gin.Context, loginUser string) {
	result, err := a.SniService.Apply()
	a.sniResult(c, loginUser, "reload", result, err)
}

// RestartSni 重启 nginx 进程（崩溃后恢复）
func (a *ApiService) RestartSni(c *gin.Context, loginUser string) {
	result, err := a.SniService.Restart()
	a.sniResult(c, loginUser, "restart", result, err)
}

// sniResult answers with an apply result. nginx refusing is not a transport
// error: the page gets the reason in msg and the rest in obj, so it can
// show the warnings it did get.
func (a *ApiService) sniResult(c *gin.Context, loginUser, action string, result service.ApplyResult, err error) {
	if err != nil {
		result.Applied = false
		if result.NginxError == "" {
			result.NginxError = err.Error()
		}
	}
	// A reload that failed is still an operator action worth a trail.
	if logErr := a.SniService.RecordChange(loginUser, action, result); logErr != nil {
		logger.Warning("sni: audit log: ", logErr)
	}
	c.JSON(http.StatusOK, Msg{Success: result.Applied, Msg: result.NginxError, Obj: result})
}
```

- [ ] **Step 4: 挂到 ApiService 与路由**

`api/apiService.go`：`service.FrpService` 之后加一行：

```go
	service.SniService
```

`api/apiHandler.go`：`ApiService` 字面量改为

```go
		ApiService: ApiService{
			FrpService: *service.NewFrpService(),
			SniService: *service.NewSniService(),
		},
```

frp 组的 `}` 与 `// 通用路由` 之间加：

```go
	// SNI 路由组（专用路由，同样必须在通用路由之前）
	sni := g.Group("/sni")
	{
		// GET 路由
		sni.GET("/routes", a.ApiService.GetSniRoutes)
		sni.GET("/settings", a.ApiService.GetSniSettings)
		sni.GET("/status", a.ApiService.GetSniStatus)
		sni.GET("/config", a.ApiService.GetSniConfig)

		// POST 路由
		sni.POST("/save", func(c *gin.Context) {
			a.ApiService.SaveSniRoute(c, GetLoginUser(c))
		})
		sni.POST("/settings", func(c *gin.Context) {
			a.ApiService.SaveSniSettings(c, GetLoginUser(c))
		})
		sni.POST("/reload", func(c *gin.Context) {
			a.ApiService.ReloadSni(c, GetLoginUser(c))
		})
		sni.POST("/restart", func(c *gin.Context) {
			a.ApiService.RestartSni(c, GetLoginUser(c))
		})
	}
```

- [ ] **Step 5: 跑测试确认通过**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./api/ -run 'Sni' -v`
Expected: `--- PASS: TestSniHandlersSaveReloadAndRefuse`、`--- PASS: TestSniHandlersReportANginxRefusalWithoutFailingTheSave`、`--- PASS: TestSniGroupIsWiredOnThePanelRouter`。

- [ ] **Step 6: 装配进 app**

`app/app.go` 三处：

(a) 结构体字段，`frpManager` 之后：

```go
	sniService    *service.SniService
```

(b) `Start()`，StartCore 的 if/else 块之后、FRP 恢复之前：

```go
	// nginx 在核心之后起来：它转发的就是核心的入站。实例在每次 Start 新建，不放
	// Init：RestartApp 是 Stop 之后再 Start（app.go），不会重跑 Init，而上一个实例
	// 已被 Shutdown 关闭——复用它，nginx 就再也起不来，保存也只会答 "panel is stopping"。
	a.sniService = service.NewSniService()
	go a.sniService.Bootstrap()
```

这一条对应 `TestSniAfterShutdownNothingStarts` 的后半段（Task 6）：关停后的旧实例不能拉起 nginx，**同一个 state 上的新实例可以**。API 侧的实例（`apiHandler.go` 里的 `*service.NewSniService()`）与这里的实例共享 `globalSniState`，所以 RestartApp 之后页面上的保存/重载立即恢复可用，不需要重启进程。

(c) `Stop()`，`a.cronJob.Stop()` 之前：

```go
	// nginx 先于核心停止：它接进来的连接不该被转给一个正在退出的核心。
	if a.sniService != nil {
		a.sniService.Shutdown()
	}
```

`Stop()` 的 nil 判断留着：`Start()` 在走到 (b) 之前失败时 `Stop()` 也会被调用。spec §9 把它写在 `cronJob.Stop()` 之后；两者都在 webServer 停下之后，效果相同，这里按「nginx 先于核心」放在前面。

Run: `gofmt -l api/ app/; go vet ./api/ ./app/ && go build ./...`
Expected: 无输出。

- [ ] **Step 7: 提交**

```bash
git add api/sniHandler.go api/sniHandler_test.go api/apiService.go api/apiHandler.go app/app.go
git commit -m "$(cat <<'EOF'
feat(sni): SNI API 路由组与 app 装配

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---

## Task 9: Docker 镜像内置 nginx

镜像里的 nginx 由 sui 托管：主配置 `/etc/nginx/nginx.conf` 加载 stream 模块并 `include /app/nginx.conf`；后者是面板渲染的文件，镜像里先放一个只含注释的占位（`nginx -t` 能过），面板首次应用就会覆盖它。`entrypoint.sh` 不改。

**Files:**
- Modify: `Dockerfile:50-56`（最终阶段）、`nginx-main.conf`、`nginx.conf`（整文件替换）

- [ ] **Step 1: Dockerfile**

`apk add` 一行加包，`adduser` 之后加 `mkdir`，`COPY entrypoint.sh` 之后加两行 `COPY`：

```dockerfile
RUN set -ex && apk upgrade --no-cache --scripts=no apk-tools && \
    apk add --no-cache --upgrade bash ca-certificates nftables su-exec nginx nginx-mod-stream && \
    addgroup -S -g 10001 sui && \
    adduser -S -u 10001 -G sui -h /app -s /sbin/nologin sui && \
    mkdir -p /run/nginx /var/log/nginx
COPY --from=backend-builder /app/sui /app/libcronet.so /app/
COPY entrypoint.sh /app/
# nginx is the panel's: sui renders /app/nginx.conf from the SNI route table
# and runs the master as a child process (service/sni.go). The placeholder
# only has to parse until the first apply overwrites it.
COPY nginx-main.conf /etc/nginx/nginx.conf
COPY nginx.conf /app/nginx.conf
```

- [ ] **Step 2: nginx-main.conf**

整文件替换（`http {}` 块原样保留）：

```nginx
# Nginx主配置文件——由 s-ui 面板的「SNI 路由」页托管（见 NGINX_INSTALL.md）
# 加载stream模块（Alpine Linux使用nginx-mod-stream时需要）
load_module /usr/lib/nginx/modules/ngx_stream_module.so;

# 主进程的 pid 与错误输出：错误进 stderr 后由 sui 收集，显示在面板的状态卡片上
pid /run/nginx/nginx.pid;
error_log stderr warn;

# 基本事件配置
events {
    worker_connections 1024;
}

# HTTP配置（如果需要）
http {
    include       /etc/nginx/mime.types;
    default_type  application/octet-stream;
    
    # 日志格式
    log_format main '$remote_addr - $remote_user [$time_local] "$request" '
                    '$status $body_bytes_sent "$http_referer" '
                    '"$http_user_agent" "$http_x_forwarded_for"';
    
    access_log /var/log/nginx/access.log main;
    error_log /var/log/nginx/error.log warn;
    
    sendfile on;
    keepalive_timeout 65;
}

# Stream配置（基于SNI的443端口流量路由）
# 这个文件由面板从 SNI 路由表渲染，每次改动后热重载；手改会被覆盖。
include /app/nginx.conf;
```

- [ ] **Step 3: nginx.conf 占位文件**

整文件替换：

```nginx
# 这个文件由 s-ui 面板管理：「SNI 路由」页每次改动都会从路由表重新渲染它，
# 并对 nginx 热重载。手改会在下一次改动时被覆盖。
#
# 升级前写在这里的三条路由已迁移到路由表（面板「SNI 路由」页）：
#   www.bing.com       -> 127.0.0.1:35004
#   chat.bing.com      -> 127.0.0.1:35005
#   www.microsoft.com  -> 127.0.0.1:35001
#
# 这是镜像首次启动前的占位文件：只含注释，nginx -t 能通过；
# 面板起来后第一次应用就会把它替换成渲染结果。
```

- [ ] **Step 4: 快速校验主配置（可选，拉一次 nginx:alpine）**

Run: `docker run --rm -v "$PWD/nginx-main.conf:/etc/nginx/nginx.conf:ro" -v "$PWD/nginx.conf:/app/nginx.conf:ro" nginx:alpine sh -c 'apk add --no-cache -q nginx-mod-stream && mkdir -p /run/nginx && nginx -t'`
Expected: `nginx: the configuration file /etc/nginx/nginx.conf syntax is ok` / `nginx: configuration file /etc/nginx/nginx.conf test is successful`。完整镜像的验证在 Task 11。

- [ ] **Step 5: 提交**

```bash
git add Dockerfile nginx-main.conf nginx.conf
git commit -m "$(cat <<'EOF'
feat(docker): 镜像内置 nginx 并由 sui 托管

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---
## Task 10: 前端——「SNI 路由」页面

**Files:**
- Create: `frontend/src/types/sni.ts`
- Create: `frontend/src/layouts/modals/SniRoute.vue`
- Create: `frontend/src/views/SniRoutes.vue`
- Create: `frontend/src/views/SniRoutes.test.ts`
- Modify: `frontend/src/router/index.ts:53-57`（tls 路由之后加一条）
- Modify: `frontend/src/layouts/default/Drawer.vue:71`（tls 菜单项之后加一行）
- Modify: `frontend/src/locales/{en,zhcn,zhtw,ru,vi,fa}.ts`（每个文件两处：`pages.tls` 之后加 `sni`；文件末尾 `}` 之前追加 `sni: {...}` 块）

本任务所有命令在 `frontend/`（子模块）下执行。页面不依赖 `Data()`：它的数据来自专用接口 `api/sni/*`，自己轮询状态。模式沿用现有页面：弹窗用 Options API（同 `Token.vue`），页面用 `<script setup>`（同 `Tls.vue`），表格用 `v-data-table`（同 `Basics.vue`）。

spec §11 里有三样 v1 刻意不做、留到下一版：状态卡片上的「监听 :{端口}」（监听端口在设置面板里已有）、配置弹窗的复制按钮及 `sni.copy`/`sni.copied` 两条文案。不是遗漏。

- [ ] **Step 1: 加 i18n 文案（6 个文件，各两处）**

每个语言文件改两处。第一处，`pages` 块里 `    tls: "…",` 那行（**en/zhcn/zhtw/ru/vi/fa 都是第 65 行**）之后加 `    sni: "<译文>",`：

| 文件 | 加的行 |
|---|---|
| en | `    sni: "SNI Routes",` |
| zhcn | `    sni: "SNI 路由",` |
| zhtw | `    sni: "SNI 路由",` |
| ru | `    sni: "Маршруты SNI",` |
| vi | `    sni: "Tuyến SNI",` |
| fa | `    sni: "مسیرهای SNI",` |

第二处，文件末尾最后一个顶层块的收尾之后、最后一行 `}` 之前追加 `sni` 块。收尾行各文件不同：en/zhcn/zhtw/ru/vi 是 `  },`（en 是 `date` 块，其余是 `stats` 块）；**fa 是 `  }`，没有逗号——先把它补成 `  },` 再插**（fa 的 `sni` 块末尾的 `  },` 留着也无妨，对象字面量允许尾逗号）。ru 文件 `}` 后面还有 4 个空行，照样在 `}` 之前插。en：

```ts
  sni: {
    title: "SNI Routes",
    desc: "nginx routes each TLS handshake by server name. Every change is checked and hot-reloaded; nothing here needs a shell.",
    running: "nginx running",
    stopped: "nginx stopped",
    unavailable: "nginx unavailable",
    unavailableHint: "This image has no nginx, so SNI routing is off. The routes can still be edited.",
    exited: "nginx exited unexpectedly",
    reload: "Reload",
    restart: "Restart",
    viewConfig: "View config",
    viewLogs: "Logs",
    settings: "Listen settings",
    save: "Save settings",
    enable: "SNI routing",
    enableHint: "Listen on the port below and forward by server name. Off stops nginx.",
    listenPort: "Listen port",
    defaultTarget: "Default target",
    defaultTargetHint: "host:port for names not in the table. Empty drops the connection.",
    proxyProtocol: "PROXY protocol",
    proxyProtocolHint: "Send the client's address to the backend. Only for backends that expect it.",
    serverName: "Server name",
    serverNameHint: "The SNI the client asks for, e.g. www.bing.com",
    target: "Target",
    targetHint: "host:port with an IP host; an empty host means 127.0.0.1.",
    remark: "Remark",
    add: "Add route",
    edit: "Edit route",
    deleteConfirm: "Delete this route?",
    applied: "Configuration applied",
    config: "Rendered nginx config",
    logs: "nginx output",
    pid: "pid",
    rules: {
      serverName: "Letters, digits, hyphens and dots only",
      target: "host:port with an IP address, e.g. 127.0.0.1:35004",
    },
  },
```

zhcn：

```ts
  sni: {
    title: "SNI 路由",
    desc: "nginx 按握手里的 server name 转发 TLS 流量。每次修改都会校验并热重载，不用再进服务器改配置。",
    running: "nginx 运行中",
    stopped: "nginx 已停止",
    unavailable: "nginx 不可用",
    unavailableHint: "当前镜像没有 nginx，SNI 路由不生效；路由表仍可编辑。",
    exited: "nginx 异常退出",
    reload: "重载",
    restart: "重启",
    viewConfig: "查看配置",
    viewLogs: "日志",
    settings: "监听设置",
    save: "保存设置",
    enable: "SNI 路由",
    enableHint: "在下方端口监听并按 server name 转发；关闭会停止 nginx。",
    listenPort: "监听端口",
    defaultTarget: "默认目标",
    defaultTargetHint: "不在路由表里的 server name 转发到这里（host:port）；留空则断开连接。",
    proxyProtocol: "PROXY protocol",
    proxyProtocolHint: "把客户端地址传给后端；仅在后端能识别时开启。",
    serverName: "Server name",
    serverNameHint: "客户端握手时请求的 SNI，如 www.bing.com",
    target: "目标",
    targetHint: "host:port，host 为 IP；留空表示 127.0.0.1。",
    remark: "备注",
    add: "添加路由",
    edit: "编辑路由",
    deleteConfirm: "删除这条路由？",
    applied: "配置已生效",
    config: "渲染后的 nginx 配置",
    logs: "nginx 输出",
    pid: "pid",
    rules: {
      serverName: "只能包含字母、数字、连字符和点",
      target: "host:port，host 为 IP 地址，如 127.0.0.1:35004",
    },
  },
```

zhtw：

```ts
  sni: {
    title: "SNI 路由",
    desc: "nginx 依交握中的 server name 轉發 TLS 流量。每次修改都會校驗並熱重載，不必再進伺服器改設定。",
    running: "nginx 執行中",
    stopped: "nginx 已停止",
    unavailable: "nginx 無法使用",
    unavailableHint: "目前映像沒有 nginx，SNI 路由不生效；路由表仍可編輯。",
    exited: "nginx 異常結束",
    reload: "重新載入",
    restart: "重新啟動",
    viewConfig: "檢視設定",
    viewLogs: "日誌",
    settings: "監聽設定",
    save: "儲存設定",
    enable: "SNI 路由",
    enableHint: "在下方連接埠監聽並依 server name 轉發；關閉會停止 nginx。",
    listenPort: "監聽連接埠",
    defaultTarget: "預設目標",
    defaultTargetHint: "不在路由表中的 server name 轉發到此處（host:port）；留空則中斷連線。",
    proxyProtocol: "PROXY protocol",
    proxyProtocolHint: "把客戶端位址傳給後端；僅在後端能解析時開啟。",
    serverName: "Server name",
    serverNameHint: "客戶端交握時請求的 SNI，如 www.bing.com",
    target: "目標",
    targetHint: "host:port，host 為 IP；留空表示 127.0.0.1。",
    remark: "備註",
    add: "新增路由",
    edit: "編輯路由",
    deleteConfirm: "刪除這條路由？",
    applied: "設定已生效",
    config: "渲染後的 nginx 設定",
    logs: "nginx 輸出",
    pid: "pid",
    rules: {
      serverName: "只能包含字母、數字、連字號和點",
      target: "host:port，host 為 IP 位址，如 127.0.0.1:35004",
    },
  },
```

ru：

```ts
  sni: {
    title: "Маршруты SNI",
    desc: "nginx распределяет TLS-соединения по имени сервера из рукопожатия. Каждое изменение проверяется и применяется сразу — без входа на сервер.",
    running: "nginx работает",
    stopped: "nginx остановлен",
    unavailable: "nginx недоступен",
    unavailableHint: "В этом образе нет nginx, маршрутизация SNI не работает; таблицу маршрутов всё равно можно редактировать.",
    exited: "nginx завершился аварийно",
    reload: "Перезагрузить",
    restart: "Перезапустить",
    viewConfig: "Показать конфиг",
    viewLogs: "Журнал",
    settings: "Настройки прослушивания",
    save: "Сохранить настройки",
    enable: "Маршрутизация SNI",
    enableHint: "Слушать указанный порт и пересылать по имени сервера; при отключении nginx останавливается.",
    listenPort: "Порт прослушивания",
    defaultTarget: "Цель по умолчанию",
    defaultTargetHint: "host:port для имён, которых нет в таблице. Пусто — соединение сбрасывается.",
    proxyProtocol: "PROXY protocol",
    proxyProtocolHint: "Передавать бэкенду адрес клиента. Только если бэкенд его понимает.",
    serverName: "Имя сервера",
    serverNameHint: "SNI, который запрашивает клиент, например www.bing.com",
    target: "Цель",
    targetHint: "host:port, host — IP-адрес. Пустой host означает 127.0.0.1.",
    remark: "Примечание",
    add: "Добавить маршрут",
    edit: "Изменить маршрут",
    deleteConfirm: "Удалить этот маршрут?",
    applied: "Конфигурация применена",
    config: "Сгенерированный конфиг nginx",
    logs: "Вывод nginx",
    pid: "pid",
    rules: {
      serverName: "Только буквы, цифры, дефисы и точки",
      target: "host:port с IP-адресом, например 127.0.0.1:35004",
    },
  },
```

vi：

```ts
  sni: {
    title: "Tuyến SNI",
    desc: "nginx chuyển tiếp TLS theo tên máy chủ trong bắt tay. Mọi thay đổi đều được kiểm tra và nạp lại ngay, không cần vào máy chủ.",
    running: "nginx đang chạy",
    stopped: "nginx đã dừng",
    unavailable: "nginx không khả dụng",
    unavailableHint: "Ảnh này không có nginx nên tuyến SNI không hoạt động; vẫn có thể sửa bảng tuyến.",
    exited: "nginx đã thoát bất thường",
    reload: "Tải lại",
    restart: "Khởi động lại",
    viewConfig: "Xem cấu hình",
    viewLogs: "Nhật ký",
    settings: "Cài đặt lắng nghe",
    save: "Lưu cài đặt",
    enable: "Tuyến SNI",
    enableHint: "Lắng nghe cổng bên dưới và chuyển tiếp theo tên máy chủ; tắt sẽ dừng nginx.",
    listenPort: "Cổng lắng nghe",
    defaultTarget: "Đích mặc định",
    defaultTargetHint: "host:port cho tên không có trong bảng. Để trống sẽ ngắt kết nối.",
    proxyProtocol: "PROXY protocol",
    proxyProtocolHint: "Gửi địa chỉ khách tới backend; chỉ bật khi backend hiểu nó.",
    serverName: "Tên máy chủ",
    serverNameHint: "SNI khách yêu cầu khi bắt tay, ví dụ www.bing.com",
    target: "Đích",
    targetHint: "host:port, host là IP; để trống nghĩa là 127.0.0.1.",
    remark: "Ghi chú",
    add: "Thêm tuyến",
    edit: "Sửa tuyến",
    deleteConfirm: "Xóa tuyến này?",
    applied: "Đã áp dụng cấu hình",
    config: "Cấu hình nginx đã tạo",
    logs: "Đầu ra nginx",
    pid: "pid",
    rules: {
      serverName: "Chỉ chứa chữ cái, chữ số, gạch nối và dấu chấm",
      target: "host:port với địa chỉ IP, ví dụ 127.0.0.1:35004",
    },
  },
```

fa：

```ts
  sni: {
    title: "مسیرهای SNI",
    desc: "nginx اتصال‌های TLS را بر اساس نام سرور در دست‌دادن هدایت می‌کند. هر تغییر اعتبارسنجی و بلافاصله اعمال می‌شود؛ نیازی به ورود به سرور نیست.",
    running: "nginx در حال اجرا",
    stopped: "nginx متوقف شده",
    unavailable: "nginx در دسترس نیست",
    unavailableHint: "این ایمیج nginx ندارد، بنابراین مسیریابی SNI کار نمی‌کند؛ جدول مسیرها همچنان قابل ویرایش است.",
    exited: "nginx به‌طور غیرمنتظره خاموش شد",
    reload: "بارگذاری مجدد",
    restart: "راه‌اندازی مجدد",
    viewConfig: "مشاهده پیکربندی",
    viewLogs: "گزارش‌ها",
    settings: "تنظیمات شنود",
    save: "ذخیره تنظیمات",
    enable: "مسیریابی SNI",
    enableHint: "روی پورت زیر گوش بده و بر اساس نام سرور هدایت کن؛ خاموش کردن nginx را متوقف می‌کند.",
    listenPort: "پورت شنود",
    defaultTarget: "مقصد پیش‌فرض",
    defaultTargetHint: "host:port برای نام‌هایی که در جدول نیستند. خالی یعنی قطع اتصال.",
    proxyProtocol: "PROXY protocol",
    proxyProtocolHint: "آدرس کاربر را به بک‌اند بفرست؛ فقط وقتی بک‌اند آن را می‌فهمد.",
    serverName: "نام سرور",
    serverNameHint: "SNI درخواستی کاربر، مثلاً www.bing.com",
    target: "مقصد",
    targetHint: "host:port با میزبان IP؛ خالی یعنی 127.0.0.1.",
    remark: "یادداشت",
    add: "افزودن مسیر",
    edit: "ویرایش مسیر",
    deleteConfirm: "این مسیر حذف شود؟",
    applied: "پیکربندی اعمال شد",
    config: "پیکربندی nginx تولیدشده",
    logs: "خروجی nginx",
    pid: "pid",
    rules: {
      serverName: "فقط حروف، ارقام، خط تیره و نقطه",
      target: "host:port با آدرس IP، مثلاً 127.0.0.1:35004",
    },
  },
```

Run: `for l in en zhcn zhtw ru vi fa; do grep -c "sni" src/locales/$l.ts; done`
Expected: 每个文件至少 `3`（`pages.sni`、`sni:` 块、`rules` 等）。

- [ ] **Step 2: 写类型文件**

新建 `src/types/sni.ts`：

```ts
// One row of api/sni/routes, mirroring the backend's model.SniRoute.
export interface SniRoute {
  id: number
  enable: boolean
  serverName: string
  target: string
  remark: string
  createdAt?: string
  updatedAt?: string
}

// api/sni/settings, mirroring service.SniSettings.
export interface SniSettings {
  enabled: boolean
  listenPort: number
  defaultTarget: string
  proxyProtocol: boolean
}

// api/sni/status: the nginx process (nginx.Status) plus the panel's own
// fields (service.SniStatus). Times are unix seconds, 0 for never.
export interface SniStatus {
  available: boolean
  unavailableReason: string
  running: boolean
  pid: number
  startedAt: number
  lastReloadAt: number
  lastExitError: string
  lastOutput: string[]
  enabled: boolean
  listenPort: number
  lastAppliedAt: number
}

// What every write returns (service.ApplyResult): whether nginx took the
// new config, the soft validation warnings, and the nginx error when not.
export interface SniApplyResult {
  applied: boolean
  warnings: string[]
  nginxError: string
}
```

- [ ] **Step 3: 写失败的测试**

新建 `src/views/SniRoutes.test.ts`（模式同 `Rules.test.ts`；`HttpUtils` 整体 mock，所以它的失败 toast 不会出现，页面自己的 toast 才会）：

```ts
import { describe, it, expect, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createVuetify } from 'vuetify'
import * as components from 'vuetify/components'
import * as directives from 'vuetify/directives'
import { i18n } from '@/locales'
import HttpUtils, { type Msg } from '@/plugins/httputil'
import { push } from 'notivue'
import type { SniRoute, SniSettings, SniStatus } from '@/types/sni'
import SniRoutes from './SniRoutes.vue'

// Every request goes through get and post; none may leave the test. The
// real HttpUtils toasts failures itself, so only the page's own toasts
// are observable here.
vi.mock('@/plugins/httputil', () => ({ default: { get: vi.fn(), post: vi.fn() } }))
vi.mock('notivue', () => ({ push: { error: vi.fn(), success: vi.fn(), warning: vi.fn() } }))

const route: SniRoute = { id: 7, enable: true, serverName: 'www.bing.com', target: '127.0.0.1:35004', remark: '' }
const settings: SniSettings = { enabled: true, listenPort: 443, defaultTarget: '', proxyProtocol: false }
const status: SniStatus = {
  available: true, unavailableReason: '', running: true, pid: 1234, startedAt: 1, lastReloadAt: 2,
  lastExitError: '', lastOutput: [], enabled: true, listenPort: 443, lastAppliedAt: 2,
}
const applied = { applied: true, warnings: [] as string[], nginxError: '' }

const ok = <T>(obj: T): Msg<T> => ({ success: true, msg: '', obj })

const open = async () => {
  vi.mocked(HttpUtils.get).mockReset().mockImplementation(async (url: string) => {
    if (url == 'api/sni/routes') return ok([route])
    if (url == 'api/sni/settings') return ok(settings)
    if (url == 'api/sni/status') return ok(status)
    return { success: false, msg: 'unexpected ' + url, obj: null as never }
  })
  vi.mocked(HttpUtils.post).mockReset()
  vi.mocked(push.error).mockReset()
  vi.mocked(push.success).mockReset()
  vi.mocked(push.warning).mockReset()
  const page = mount(SniRoutes, { global: { plugins: [createVuetify({ components, directives }), i18n] } })
  await flushPromises()
  return page
}

type Page = Awaited<ReturnType<typeof open>>

const button = (page: Page, text: string) =>
  page.findAll('button').find(b => b.text().trim() == text)!

const statusReads = () => vi.mocked(HttpUtils.get).mock.calls.filter(c => c[0] == 'api/sni/status').length

describe('the SNI routes page', () => {
  it('lists the routes and shows the nginx status', async () => {
    const page = await open()
    expect(page.text()).toContain('www.bing.com')
    expect(page.text()).toContain('127.0.0.1:35004')
    expect(page.text()).toContain('nginx running')
    expect(page.text()).toContain('1234')
    page.unmount()
  })

  it('reloads nginx, toasts the soft warnings and re-reads the status', async () => {
    const page = await open()
    expect(statusReads()).toBe(1)
    vi.mocked(HttpUtils.post).mockResolvedValue(ok({ ...applied, warnings: ['目标 127.0.0.1:35004 没有对应启用的入站'] }))
    await button(page, 'Reload').trigger('click')
    await flushPromises()
    expect(HttpUtils.post).toHaveBeenCalledWith('api/sni/reload', {})
    expect(push.success).toHaveBeenCalledTimes(1)
    expect(push.warning).toHaveBeenCalledWith({ message: '目标 127.0.0.1:35004 没有对应启用的入站' })
    expect(statusReads()).toBe(2)
    page.unmount()
  })

  it('stays usable when nginx rejected the config', async () => {
    const page = await open()
    vi.mocked(HttpUtils.post).mockResolvedValue({ success: false, msg: 'nginx -t: invalid', obj: { ...applied, applied: false, nginxError: 'nginx -t: invalid' } })
    await button(page, 'Restart').trigger('click')
    await flushPromises()
    expect(HttpUtils.post).toHaveBeenCalledWith('api/sni/restart', {})
    expect(push.success).not.toHaveBeenCalled()
    // working is cleared on failure too: the next action must not be blocked
    expect(button(page, 'Reload').attributes('disabled')).toBeUndefined()
    page.unmount()
  })

  it("reports nginx's refusal on a row that was saved", async () => {
    const page = await open()
    // The row is committed, so success is true; nginx's message rides in the
    // object (a failed reload is the other shape: success:false, tested above).
    vi.mocked(HttpUtils.post).mockResolvedValue(ok({ ...applied, applied: false, nginxError: 'nginx -t: invalid' }))
    page.findAllComponents({ name: 'VSwitch' }).find(c => c.classes().includes('enable-switch'))!.vm.$emit('update:modelValue', false)
    await flushPromises()
    expect(HttpUtils.post).toHaveBeenCalledWith('api/sni/save', { action: 'edit', data: JSON.stringify({ ...route, enable: false }) })
    expect(push.error).toHaveBeenCalledWith({ message: 'nginx -t: invalid' })
    expect(push.success).not.toHaveBeenCalled()
    expect(statusReads()).toBe(2)
    page.unmount()
  })

  it('toggles a route by saving the whole row back', async () => {
    const page = await open()
    vi.mocked(HttpUtils.post).mockResolvedValue(ok(applied))
    const sw = page.findAllComponents({ name: 'VSwitch' }).find(c => c.classes().includes('enable-switch'))!
    sw.vm.$emit('update:modelValue', false)
    await flushPromises()
    expect(HttpUtils.post).toHaveBeenCalledWith('api/sni/save', { action: 'edit', data: JSON.stringify({ ...route, enable: false }) })
    page.unmount()
  })

  it('saves the listen settings as form fields', async () => {
    const page = await open()
    vi.mocked(HttpUtils.post).mockResolvedValue(ok(applied))
    await button(page, 'Save settings').trigger('click')
    await flushPromises()
    expect(HttpUtils.post).toHaveBeenCalledWith('api/sni/settings', { enabled: 'true', listenPort: '443', defaultTarget: '', proxyProtocol: 'false' })
    page.unmount()
  })
})
```

- [ ] **Step 4: 跑测试确认失败**

Run: `npm test -- SniRoutes`
Expected: 失败，`Error: Failed to resolve import "./SniRoutes.vue"`。

- [ ] **Step 5: 写路由弹窗**

新建 `src/layouts/modals/SniRoute.vue`（Options API，根是 `v-dialog` **不带 v-model**——父组件用 `v-model="modal.visible"`；校验规则只是提前拦一下，服务端才是权威）：

```vue
<template>
  <v-dialog
    transition="dialog-bottom-transition"
    width="600"
  >
    <v-card class="rounded-lg">
      <v-card-title>
        <v-row>
          <v-col>{{ id > 0 ? $t('sni.edit') : $t('sni.add') }}</v-col>
          <v-spacer />
          <v-col cols="auto">
            <v-icon
              :aria-label="$t('actions.close')"
              icon="mdi-close-box"
              @click="$emit('close')"
            />
          </v-col>
        </v-row>
      </v-card-title>
      <v-divider />
      <v-card-text>
        <v-form ref="form">
          <v-switch
            v-model="route.enable"
            color="success"
            inset
            hide-details
            :label="$t('enable')"
          />
          <v-text-field
            v-model="route.serverName"
            class="mt-4"
            :label="$t('sni.serverName')"
            :hint="$t('sni.serverNameHint')"
            persistent-hint
            :rules="rules.serverName"
          />
          <v-text-field
            v-model="route.target"
            :label="$t('sni.target')"
            :hint="$t('sni.targetHint')"
            persistent-hint
            :rules="rules.target"
          />
          <v-text-field
            v-model="route.remark"
            :label="$t('sni.remark')"
          />
        </v-form>
      </v-card-text>
      <v-card-actions>
        <v-spacer />
        <v-btn
          color="primary"
          variant="outlined"
          @click="$emit('close')"
        >
          {{ $t('actions.close') }}
        </v-btn>
        <v-btn
          color="primary"
          @click="submit"
        >
          {{ $t('actions.save') }}
        </v-btn>
      </v-card-actions>
    </v-card>
  </v-dialog>
</template>

<script lang="ts">
import { i18n } from '@/locales'
import type { SniRoute } from '@/types/sni'

// Loose copies of the server's rules: labels of letters, digits and
// hyphens; an IP host (or none) and a port. The server answers with the
// precise message, these only spare a round trip.
const namePattern = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$/i
const targetPattern = /^(\d{1,3}\.){3}\d{1,3}:\d{1,5}$|^\[[0-9a-f:]+\]:\d{1,5}$|^:\d{1,5}$/i

const emptyRoute = (): SniRoute => ({ id: 0, enable: true, serverName: '', target: '', remark: '' })

export default {
  props: {
    visible: { type: Boolean, required: true },
    id: { type: Number, required: true },
    data: { type: String, default: '{}' },
  },
  emits: ['close', 'save'],
  data() {
    return {
      route: emptyRoute(),
    }
  },
  computed: {
    rules() {
      return {
        serverName: [
          (v: string) => namePattern.test(v.trim()) || i18n.global.t('sni.rules.serverName'),
        ],
        target: [
          (v: string) => targetPattern.test(v.trim()) || i18n.global.t('sni.rules.target'),
        ],
      }
    },
  },
  watch: {
    visible(v) {
      if (v) this.reset()
    },
  },
  methods: {
    reset() {
      this.route = this.id > 0 ? { ...emptyRoute(), ...JSON.parse(this.data) } : emptyRoute()
    },
    async submit() {
      const form = this.$refs.form as { validate: () => Promise<{ valid: boolean }> } | undefined
      if (form && !(await form.validate()).valid) return
      const r = this.route
      this.$emit('save', { ...r, serverName: r.serverName.trim().toLowerCase(), target: r.target.trim(), remark: r.remark.trim() })
    },
  },
}
</script>
```

- [ ] **Step 6: 写页面**

新建 `src/views/SniRoutes.vue`：

```vue
<template>
  <SniRouteVue
    :id="modal.id"
    v-model="modal.visible"
    :visible="modal.visible"
    :data="modal.data"
    @close="closeModal"
    @save="saveModal"
  />
  <v-row class="ml-1">
    <v-col
      cols="12"
      sm="8"
    >
      <div class="text-h5">{{ $t('sni.title') }}</div>
      <div class="text-body-2 text-medium-emphasis">{{ $t('sni.desc') }}</div>
    </v-col>
    <v-col
      cols="12"
      sm="4"
      class="text-sm-right"
    >
      <v-chip
        v-if="!status.available"
        color="warning"
        variant="outlined"
        size="small"
        prepend-icon="mdi-alert"
      >
        {{ $t('sni.unavailable') }}
      </v-chip>
      <v-chip
        v-else-if="status.running"
        color="success"
        variant="outlined"
        size="small"
        prepend-icon="mdi-play"
      >
        {{ $t('sni.running') }}<template v-if="status.pid"> · {{ $t('sni.pid') }} {{ status.pid }}</template>
      </v-chip>
      <v-chip
        v-else-if="status.lastExitError"
        color="error"
        variant="outlined"
        size="small"
        prepend-icon="mdi-alert-circle"
      >
        {{ $t('sni.exited') }}
      </v-chip>
      <v-chip
        v-else
        variant="outlined"
        size="small"
        prepend-icon="mdi-stop"
      >
        {{ $t('sni.stopped') }}
      </v-chip>
    </v-col>
  </v-row>
  <v-alert
    v-if="!status.available && status.unavailableReason"
    type="warning"
    variant="outlined"
    density="compact"
    class="ml-2 mr-2"
  >
    {{ $t('sni.unavailableHint') }} ({{ status.unavailableReason }})
  </v-alert>
  <v-row class="ml-1">
    <v-btn
      color="primary"
      :disabled="working"
      @click="showModal(0)"
    >
      {{ $t('sni.add') }}
    </v-btn>
    <v-btn
      class="ml-2"
      variant="outlined"
      :disabled="working || !status.available"
      @click="reload"
    >
      {{ $t('sni.reload') }}
    </v-btn>
    <v-btn
      class="ml-2"
      variant="outlined"
      :disabled="working || !status.available"
      @click="restart"
    >
      {{ $t('sni.restart') }}
    </v-btn>
    <v-btn
      class="ml-2"
      variant="text"
      :disabled="!status.available"
      @click="viewConfig"
    >
      {{ $t('sni.viewConfig') }}
    </v-btn>
    <v-btn
      class="ml-2"
      variant="text"
      :disabled="!status.available"
      @click="showLogs = true"
    >
      {{ $t('sni.viewLogs') }}
    </v-btn>
  </v-row>
  <v-expansion-panels class="ma-2">
    <v-expansion-panel value="settings">
      <v-expansion-panel-title>{{ $t('sni.settings') }}</v-expansion-panel-title>
      <v-expansion-panel-text>
        <v-row>
          <v-col
            cols="12"
            sm="6"
            md="3"
          >
            <v-switch
              v-model="settings.enabled"
              color="primary"
              inset
              :label="$t('sni.enable')"
              :hint="$t('sni.enableHint')"
              persistent-hint
            />
          </v-col>
          <v-col
            cols="12"
            sm="6"
            md="3"
          >
            <v-text-field
              v-model.number="settings.listenPort"
              type="number"
              :label="$t('sni.listenPort')"
              hide-details
            />
          </v-col>
          <v-col
            cols="12"
            sm="6"
            md="3"
          >
            <v-text-field
              v-model="settings.defaultTarget"
              :label="$t('sni.defaultTarget')"
              :hint="$t('sni.defaultTargetHint')"
              persistent-hint
              placeholder="127.0.0.1:9443"
            />
          </v-col>
          <v-col
            cols="12"
            sm="6"
            md="3"
          >
            <v-switch
              v-model="settings.proxyProtocol"
              color="primary"
              inset
              :label="$t('sni.proxyProtocol')"
              :hint="$t('sni.proxyProtocolHint')"
              persistent-hint
            />
          </v-col>
        </v-row>
        <v-row>
          <v-col>
            <v-btn
              color="primary"
              variant="outlined"
              :disabled="working"
              @click="saveSettings"
            >
              {{ $t('sni.save') }}
            </v-btn>
          </v-col>
        </v-row>
      </v-expansion-panel-text>
    </v-expansion-panel>
  </v-expansion-panels>
  <v-data-table
    :headers="headers"
    :items="routes"
    :loading="loading"
    :no-data-text="$t('noData')"
    item-value="id"
    density="compact"
    hide-default-footer
    items-per-page="-1"
    class="elevation-3 rounded ma-2"
  >
    <template #item.enable="{ item }">
      <v-switch
        class="enable-switch"
        :model-value="item.enable"
        color="success"
        density="compact"
        hide-details
        :aria-label="$t('enable')"
        @update:model-value="(val:any) => toggleEnable(item, !!val)"
      />
    </template>
    <template #item.actions="{ item }">
      <v-btn
        :aria-label="$t('actions.edit')"
        icon="mdi-pencil"
        size="small"
        variant="text"
        @click="showModal(item.id)"
      >
        <v-icon />
        <v-tooltip
          activator="parent"
          location="top"
          :text="$t('sni.edit')"
        />
      </v-btn>
      <v-menu
        v-model="delOverlay[item.id]"
        :close-on-content-click="false"
        location="top"
      >
        <template #activator="{ props }">
          <v-btn
            v-bind="props"
            :aria-label="$t('actions.del')"
            icon="mdi-delete"
            size="small"
            variant="text"
            color="warning"
          />
        </template>
        <v-card
          :title="$t('sni.deleteConfirm')"
          max-width="400"
          rounded="lg"
        >
          <v-card-text>{{ item.serverName }} → {{ item.target }}</v-card-text>
          <v-card-actions>
            <v-btn
              color="error"
              variant="outlined"
              @click="delRoute(item.id)"
            >
              {{ $t('yes') }}
            </v-btn>
            <v-btn
              color="success"
              variant="outlined"
              @click="delOverlay[item.id] = false"
            >
              {{ $t('no') }}
            </v-btn>
          </v-card-actions>
        </v-card>
      </v-menu>
    </template>
  </v-data-table>
  <v-dialog
    v-model="showConfig"
    width="800"
  >
    <v-card class="rounded-lg">
      <v-card-title>
        <v-row>
          <v-col>{{ $t('sni.config') }}</v-col>
          <v-spacer />
          <v-col cols="auto">
            <v-icon
              :aria-label="$t('actions.close')"
              icon="mdi-close-box"
              @click="showConfig = false"
            />
          </v-col>
        </v-row>
      </v-card-title>
      <v-divider />
      <v-card-text>
        <div
          v-for="(w, i) in configWarnings"
          :key="i"
          class="text-warning"
        >
          {{ w }}
        </div>
        <pre class="sni-conf">{{ configText }}</pre>
      </v-card-text>
    </v-card>
  </v-dialog>
  <v-dialog
    v-model="showLogs"
    width="800"
  >
    <v-card class="rounded-lg">
      <v-card-title>
        <v-row>
          <v-col>{{ $t('sni.logs') }}</v-col>
          <v-spacer />
          <v-col cols="auto">
            <v-icon
              :aria-label="$t('actions.close')"
              icon="mdi-close-box"
              @click="showLogs = false"
            />
          </v-col>
        </v-row>
      </v-card-title>
      <v-divider />
      <v-card-text>
        <div
          v-if="status.lastExitError"
          class="text-error"
        >
          {{ status.lastExitError }}
        </div>
        <pre class="sni-conf">{{ status.lastOutput?.join('\n') || $t('noData') }}</pre>
      </v-card-text>
    </v-card>
  </v-dialog>
</template>

<script lang="ts" setup>
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { i18n } from '@/locales'
import HttpUtils, { type Msg } from '@/plugins/httputil'
import { push } from 'notivue'
import SniRouteVue from '@/layouts/modals/SniRoute.vue'
import type { SniApplyResult, SniRoute, SniSettings, SniStatus } from '@/types/sni'

const routes = ref<SniRoute[]>([])
const settings = ref<SniSettings>({ enabled: true, listenPort: 443, defaultTarget: '', proxyProtocol: false })
const status = ref<SniStatus>({
  available: false, unavailableReason: '', running: false, pid: 0, startedAt: 0, lastReloadAt: 0,
  lastExitError: '', lastOutput: [], enabled: false, listenPort: 0, lastAppliedAt: 0,
})
const loading = ref(false)
const working = ref(false)
const showConfig = ref(false)
const showLogs = ref(false)
const configText = ref('')
const configWarnings = ref<string[]>([])
const delOverlay = ref<Record<number, boolean>>({})

// The header chip is the operator's answer to "did it take?", so the status
// is polled; it is one cheap read.
let pollTimer: ReturnType<typeof setInterval> | undefined

const headers = computed(() => [
  { title: i18n.global.t('enable'), key: 'enable' },
  { title: i18n.global.t('sni.serverName'), key: 'serverName' },
  { title: i18n.global.t('sni.target'), key: 'target' },
  { title: i18n.global.t('sni.remark'), key: 'remark' },
  { title: i18n.global.t('actions.action'), key: 'actions', sortable: false },
])

const loadRoutes = async () => {
  const msg = await HttpUtils.get<SniRoute[]>('api/sni/routes')
  if (msg.success) routes.value = msg.obj ?? []
}

const loadSettings = async () => {
  const msg = await HttpUtils.get<SniSettings>('api/sni/settings')
  if (msg.success && msg.obj) settings.value = msg.obj
}

const loadStatus = async () => {
  const msg = await HttpUtils.get<SniStatus>('api/sni/status')
  if (msg.success && msg.obj) status.value = msg.obj
}

// Every write ends here. Two shapes of answer:
// - reload/restart failing comes back success:false with nginx's message in
//   msg -- HttpUtils has already toasted it.
// - a saved row the nginx refused comes back success:true with nginxError in
//   the object: the save happened, so the table re-reads, and nginx's message
//   is shown instead of "applied".
// Then the soft warnings, and a re-read, so the table and the header always
// show what is actually applied.
const afterWrite = async (msg: Msg<SniApplyResult>) => {
  working.value = false
  if (msg.success) {
    if (msg.obj?.nginxError) push.error({ message: msg.obj.nginxError })
    else push.success({ message: i18n.global.t('sni.applied') })
  }
  for (const w of msg.obj?.warnings ?? []) push.warning({ message: w })
  await Promise.all([loadRoutes(), loadStatus()])
}

const save = async (action: string, payload: unknown) => {
  working.value = true
  const msg = await HttpUtils.post<SniApplyResult>('api/sni/save', { action, data: JSON.stringify(payload) })
  await afterWrite(msg)
  return msg.success
}

const modal = ref({ visible: false, id: 0, data: '{}' })

const showModal = (id: number) => {
  modal.value.id = id
  modal.value.data = id == 0 ? '{}' : JSON.stringify(routes.value.find(r => r.id == id) ?? {})
  modal.value.visible = true
}
const closeModal = () => {
  modal.value.visible = false
}
const saveModal = async (route: SniRoute) => {
  if (await save(route.id > 0 ? 'edit' : 'new', route)) modal.value.visible = false
}

// The server patches a row from the posted one, so the toggle sends the
// whole row back with the flag flipped.
const toggleEnable = async (item: SniRoute, val: boolean) => {
  if (item.enable == val) return
  await save('edit', { ...item, enable: val })
}

const delRoute = async (id: number) => {
  await save('del', { id })
  delOverlay.value[id] = false
}

const reload = async () => {
  working.value = true
  await afterWrite(await HttpUtils.post<SniApplyResult>('api/sni/reload', {}))
}

const restart = async () => {
  working.value = true
  await afterWrite(await HttpUtils.post<SniApplyResult>('api/sni/restart', {}))
}

// The server reads the form the way every other handler does: FormValue,
// so everything is posted as strings.
const saveSettings = async () => {
  working.value = true
  const s = settings.value
  await afterWrite(await HttpUtils.post<SniApplyResult>('api/sni/settings', {
    enabled: String(s.enabled),
    listenPort: String(s.listenPort),
    defaultTarget: s.defaultTarget,
    proxyProtocol: String(s.proxyProtocol),
  }))
  await loadSettings()
}

const viewConfig = async () => {
  const msg = await HttpUtils.get<{ config: string; warnings: string[] }>('api/sni/config')
  if (!msg.success || !msg.obj) return
  configText.value = msg.obj.config
  configWarnings.value = msg.obj.warnings ?? []
  showConfig.value = true
}

onMounted(() => {
  loading.value = true
  void Promise.all([loadRoutes(), loadSettings(), loadStatus()]).then(() => { loading.value = false })
  pollTimer = setInterval(() => void loadStatus(), 10000)
})
onUnmounted(() => {
  if (pollTimer) clearInterval(pollTimer)
})
</script>

<style scoped>
.sni-conf {
  font-size: 12px;
  white-space: pre-wrap;
  word-break: break-all;
}
</style>
```

- [ ] **Step 7: 跑测试确认通过**

Run: `npm test -- SniRoutes`
Expected: 6 个 `✓`，`Test Files 1 passed`。

- [ ] **Step 8: 接入路由与菜单**

`src/router/index.ts`，在 tls 路由之后（`component: () => import('@/views/Tls.vue'),` 的 `},` 之后、`/basics` 之前）加：

```ts
      {
        path: '/sni',
        name: 'pages.sni',
        component: () => import('@/views/SniRoutes.vue'),
      },
```

`src/layouts/default/Drawer.vue`，在 `{ title: 'pages.tls', icon: 'mdi-certificate',  path: '/tls' },` 之后加：

```ts
  { title: 'pages.sni', icon: 'mdi-swap-horizontal',  path: '/sni' },
```

- [ ] **Step 9: 全量校验**

Run: `npm run build && npm run lint && npm test`
Expected: `vue-tsc` 无错误、vite 构建成功、ESLint 无 error（已有文件的 warning 不算）、全部测试通过。

Run: `git status --short`
Expected: 只有本任务的 12 个文件（4 新建 + 8 修改）。

- [ ] **Step 10: 提交（子模块 + 父仓库）**

```bash
cd /Users/mac/MyProgram/GoProgram/nursor/sui/frontend
git add src/types/sni.ts src/layouts/modals/SniRoute.vue src/views/SniRoutes.vue src/views/SniRoutes.test.ts src/router/index.ts src/layouts/default/Drawer.vue src/locales/en.ts src/locales/zhcn.ts src/locales/zhtw.ts src/locales/ru.ts src/locales/vi.ts src/locales/fa.ts
git commit -m "$(cat <<'EOF'
feat(sni): SNI 路由页面——表格、监听设置、热重载

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
git push origin feat/liang
cd ..
git add frontend
git commit -m "$(cat <<'EOF'
chore(frontend): 子模块指向 SNI 路由页面

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---
## Task 11: Docker 端到端验证

单元测试用的是假 nginx（`internal/testnginx`）。这一步用真镜像、真 nginx 把用户路径走一遍：起来 → 页面保存 → 热重载 → 杀掉 nginx → 面板发现 → 重启恢复。**不提交任何文件**，只验证；发现问题回到对应任务修。

**Files:** 无（只读验证）

- [ ] **Step 1: 构建镜像**

Run: `docker build -t sui-sni:local .`
Expected: 构建成功（首次约 5–10 分钟：Go 编译和前端构建都在 build 阶段里）。

- [ ] **Step 2: 起容器，确认 nginx 随面板起来、播种路由已迁移**

```bash
docker rm -f sui-sni 2>/dev/null
docker run -d --name sui-sni -p 2095:2095 sui-sni:local
sleep 8
docker exec sui-sni sh -c 'cd /app && ./sui healthcheck'
docker exec sui-sni cat /app/nginx.conf
docker exec sui-sni sh -c 'nginx -t && cat /run/nginx/nginx.pid'
docker logs sui-sni 2>&1 | grep -i 'sni:' || echo "(no sni warnings)"
```

Expected:
- `healthcheck: panel is listening on 127.0.0.1:2095`（或面板配置的地址）。
- `/app/nginx.conf` 已不是占位文件：首行 `# Managed by s-ui:`，`map` 里有 `www.bing.com`、`chat.bing.com`、`www.microsoft.com` 三条播种路由，`listen 443;`。
- `nginx -t` 输出 `configuration file /etc/nginx/nginx.conf test is successful`；pid 文件是一个数字。
- 最后一行是 `(no sni warnings)`——日志里没有 `sni: configuration not applied` / `sni: seeding routes`。

说明：macOS 的 Docker Desktop 不支持 `--network host`，所以只映射面板端口；nginx 在容器里监听 443，不需要映射到宿主机就能验证（宿主机的 443 也可能被占着）。

- [ ] **Step 3: 通过 API 加一条路由，确认是热重载而不是重启**

```bash
JAR=/tmp/sui-sni.jar; rm -f "$JAR"
H='X-Requested-With: XMLHttpRequest'
curl -s -c "$JAR" -H "$H" --data 'user=admin&pass=admin' http://127.0.0.1:2095/app/api/login; echo
PID1=$(docker exec sui-sni cat /run/nginx/nginx.pid); echo "master pid before: $PID1"
curl -s -b "$JAR" -H "$H" --data 'action=new' \
  --data-urlencode 'data={"enable":true,"serverName":"test.bing.com","target":"127.0.0.1:35009"}' \
  http://127.0.0.1:2095/app/api/sni/save; echo
PID2=$(docker exec sui-sni cat /run/nginx/nginx.pid); echo "master pid after: $PID2"
docker exec sui-sni grep -n 'bing.com' /app/nginx.conf
docker exec sui-sni nginx -t
```

Expected:
- 登录返回 `"success":true`。
- 保存返回 `"success":true` 且 `obj.applied` 为 `true`；`obj.warnings` 是 `[]` 或含一条「没有对应启用的入站」软提醒（新库里没有入站，这是预期的）。
- **两个 pid 相同**——是 SIGHUP 重载，不是重启。
- 配置里有 `test.bing.com    127.0.0.1:35009;`；`nginx -t` 仍 successful。

- [ ] **Step 4: 杀掉 nginx，确认面板发现并能重启恢复**

```bash
docker exec sui-sni pkill -9 -f 'nginx: master'
sleep 3
curl -s -b "$JAR" -H "$H" http://127.0.0.1:2095/app/api/sni/status; echo
curl -s -b "$JAR" -H "$H" -X POST http://127.0.0.1:2095/app/api/sni/restart; echo
sleep 2
curl -s -b "$JAR" -H "$H" http://127.0.0.1:2095/app/api/sni/status; echo
docker exec sui-sni nginx -t
```

Expected:
- 第一次 status：`"running":false`，`"lastExitError"` 以 `nginx exited: signal: killed` 开头（面板不会自己把 nginx 拉起来——不自动重启，等操作员点）。
- `restart` 返回 `"success":true`、`"applied":true`。
- 第二次 status：`"running":true`，pid 与 `PID1` 不同，`"lastExitError":""`。
- `nginx -t` successful。

- [ ] **Step 5: 清理**

Run: `docker rm -f sui-sni`
Expected: 容器已删。

- [ ] **Step 6: 回填**

把 Step 2–4 的实际结果（各一行）记下来，PR 描述的「验证」小节要用（最后一个任务后建 PR）。任何一条不符合预期，**不要改测试迁就**：回到 `nginx/manager.go` / `service/sni_apply.go` 修，重跑对应包的单元测试，再做一遍本任务。

---

## Task 12: NGINX_INSTALL.md——面板托管说明

**Files:**
- Modify: `NGINX_INSTALL.md`（两处：标题下加一段指引；`## 配置nginx` 之前插入一节）

- [ ] **Step 1: 标题下加指引**

在 `# Nginx Stream模块安装指南 (Alpine Linux)` 之后、`## 问题` 之前加：

```markdown
> **用 s-ui Docker 镜像的直接看下面的「面板托管」一节**：镜像已内置 nginx，由面板拉起、热重载和停止，不再需要单独的 nginx 容器，也不用进容器改配置。本节其余内容留给宿主机安装 nginx 的人。
```

- [ ] **Step 2: 插入「面板托管」一节**

在 `## 配置nginx` 之前插入：

```markdown
## 面板托管（s-ui 镜像内置 nginx）⭐⭐

s-ui 镜像里的 nginx（`nginx` + `nginx-mod-stream`）**由面板自己管理**：

- 路由表在面板菜单 **「SNI 路由」** 页：每条路由是 `server name → host:port`，另有监听端口、默认目标、PROXY protocol 开关。
- 每次保存：面板重新渲染 `/app/nginx.conf` → `nginx -t` 校验 → 失败就回滚文件并把 nginx 的报错显示在页面上 → 成功就对 nginx **热重载**（SIGHUP，不断连接）。
- 页面顶部的状态卡显示 nginx 是否在运行、pid；nginx 异常退出会变红，点「重启」即可。「查看配置」显示当前渲染结果，「日志」显示 nginx 的最近输出。
- 升级前写在 `nginx.conf` 里的三条路由（`www.bing.com` → `127.0.0.1:35004`、`chat.bing.com` → `127.0.0.1:35005`、`www.microsoft.com` → `127.0.0.1:35001`）在**首次启动时自动迁移**进路由表；之后 `/app/nginx.conf` 由面板接管，手改会被覆盖。

### 宿主机安装（不用 Docker 镜像）

面板在 `PATH` 里找 `nginx`，并管理它渲染的那一个文件；其余由你配好：

1. 安装带 stream 模块的 nginx（见下文方案 2 / 方案 3），确认主配置**顶层**有 `load_module /usr/lib/nginx/modules/ngx_stream_module.so;`。
2. 设环境变量 `SUI_NGINX_CONF` 指向一个**发行版不会自动 include** 的文件，例如 `/etc/nginx/s-ui/sni.conf`：
   ```bash
   mkdir -p /etc/nginx/s-ui
   # systemd 部署：systemctl edit s-ui，写入
   # [Service]
   # Environment="SUI_NGINX_CONF=/etc/nginx/s-ui/sni.conf"
   ```
3. 在主配置**顶层**（`http {}` 之外）手动 include 它：
   ```nginx
   include /etc/nginx/s-ui/sni.conf;
   ```

**不要**放进 `/etc/nginx/conf.d/`：Debian/Ubuntu 把 `conf.d/*.conf` include 在 `http {}` 里面，`stream` 块放在那里会让 `nginx -t` 报 `"stream" directive is not allowed here`，整台 nginx 起不来。

两种配错的表现：
- 主配置没加载 stream 模块 → 页面保存时报 `unknown "stream" directive`（来自 `nginx -t`），配置自动回滚，nginx 继续用旧配置跑。
- 主配置没有 include 这个文件 → `nginx -t` 通过、状态卡显示运行中，但 443 没人监听——面板发现不了，只能靠这段说明。

### 已知限制

- 用 `SUI_UID` 让面板降权运行时，nginx 子进程也是这个用户，**绑不了 1024 以下的端口**（默认的 443 不行）——`nginx -t` 能过，启动失败，错误显示在状态卡上。要监听 443 就保持默认 root 运行，或把监听端口改到 1024 以上再由外层转发。
- 没有 nginx 的镜像 / 主机：状态卡显示「nginx 不可用」，路由表仍可编辑，「查看配置」可用来手动部署。
- v1 不支持：通配符 SNI、域名形式的目标（只认 `IP:port`）、按路由的 PROXY protocol、多个监听端口。
```

- [ ] **Step 3: 核对与提交**

Run: `grep -n '^## \|^### ' NGINX_INSTALL.md`
Expected: 新的 `## 面板托管（s-ui 镜像内置 nginx）⭐⭐` 及其两个 `###` 小节位于 `## 验证安装` 之后、`## 配置nginx` 之前。

```bash
git add NGINX_INSTALL.md
git commit -m "$(cat <<'EOF'
docs(sni): NGINX_INSTALL 增加面板托管说明

Co-Authored-By: Claude Code <noreply@anthropic.com>
EOF
)"
```

---

## 收尾：全量校验（所有任务完成后）

- [ ] **Go 全量测试（CI 同款）**

Run: `. ./build-tags.sh && go test -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./...`
Expected: 所有包 `ok`，没有 `FAIL`。

- [ ] **Lint**

Run: `gofmt -l . | grep -v '^frontend/'; go vet ./...`
Expected: 两条命令都无输出。

- [ ] **Race**

Run: `. ./build-tags.sh && go test -race -short -tags "$(tags_for test)" -ldflags "$(ldflags_for test)" ./...`
Expected: 所有包 `ok`。

- [ ] **Windows 交叉编译**（`nginx/proc_windows.go` 必须能编）

Run: `GOOS=windows GOARCH=amd64 go vet ./nginx/ ./service/ ./api/ ./app/`
Expected: 无输出。

- [ ] **前端**

Run（在 `frontend/`）：`npm run build && npm run lint && npm test`
Expected: 全部通过。

- [ ] **仓库状态**

Run: `git status --short && git -C frontend status --short && git log --oneline main..feat/liang | head -20`
Expected: 两个仓库都干净（`.serena/` 仍是 `??`，未提交）；`feat/liang` 上有本计划的 12 个任务提交 + 本计划文档。

- [ ] **建 PR**（`feat/liang` → `main`）

PR 描述的「验证」小节写 Task 11 的实际结果；「与 spec 的偏差」小节照抄下面这几条（都是审查时确认可接受的，不是遗漏）：

- `/sni/save`、`/sni/settings`：写库成功但 nginx 拒绝 → `success:true` + `obj.nginxError`（spec §10 原文）；`/sni/reload`、`/sni/restart` 走 `sniResult`：`success = applied`、`msg = nginxError`。重载/重启的审计行记录的是 `ApplyResult`，不是空对象。
- `Shutdown()` 放在 `cronJob.Stop()` 之前（spec §9 写的是之后）：两者都在 webServer 停下之后，效果相同。
- 路由关闭时 `applyLocked` 也更新 `lastAppliedAt`（spec §8 说不要）：页面上没有用到这个字段的区别。
- `seed()` 某条插入失败时不写 `sniSeeded`（spec §9/§13 说无论成败都写）：下次启动会重试，每一步按 `server_name` 幂等；这是未在 spec 中写明、也没有单测的行为。
- 镜像里放了一个只含注释的 `/app/nginx.conf` 占位（spec §2.1 说不要复制）：让 `include` 目标总是存在、首次应用前 `nginx -t` 能过。
- golden 文件在 `nginx/testdata/`（spec §13 写的是 `service/testdata/`）。
- 刻意推迟到下一版：状态卡的「监听 :{端口}」、配置弹窗的复制按钮及 `sni.copy`/`sni.copied`。
- 没有单测的路径：`applyLocked` 里「Reload 碰上刚死掉的 master → Stop 再 Start」的回退（无法确定性复现），以及 `Manager.Stop()` 在 nginx 已崩溃时直接返回、不清理进程组（依赖 worker 随 master 退出，由 Task 11 Step 4 端到端覆盖）。spec §13 的集成步骤 5–9（`openssl s_client` 逐条 SNI、连接中 `docker stop` 的时长、关闭路由 → 停止）没有进 Task 11，PR 里按 spec 列一遍，有条件就补做。
