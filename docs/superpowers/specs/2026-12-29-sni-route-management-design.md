# SNI 路由管理：面板可编辑 + 热重载

> 状态：设计已与需求方逐节确认；v3 通过 spec 审查（三轮：停止信号、Manager 锁交接与进程组清理、ErrStopping/代际校验、启停竞态、宿主机路径、前端通知与请求编码、Windows 桩），审查后按非阻塞建议做了最后润色
> 日期：2026-12-29
> 分支：`feat/liang`（nursor/s-ui，alireza0/s-ui 的 fork）

## 1. 背景与目标

### 1.1 现状（已核实）

- **SNI 路由是纯静态文件。** 仓库根目录 `nginx.conf` 用 `stream` + `ssl_preread` 在 :443 按 `$ssl_preread_server_name` 分流：`www.bing.com → 35004`、`chat.bing.com → 35005`、`www.microsoft.com → 35001`、`default → 0`（即拒绝）。`nginx-main.conf` 加载 `ngx_stream_module.so` 并 `include /app/nginx.conf;`。改一条路由必须进容器改文件再 `nginx -s reload`，面板对此一无所知。
- **当前分支的 `Dockerfile` 没有 nginx。** 合并 upstream v1.7.1（`93f5be6`）后，`Dockerfile` 已是 upstream 版本：最终阶段 `alpine:3` 只装 `bash ca-certificates nftables su-exec`，不装 `nginx`/`nginx-mod-stream`，也不拷贝任何 nginx 配置（`git log -- Dockerfile` 最近 6 条全是 upstream 提交）。fork 的 nginx 构建只残留在 `Dockerfile.backup`/`Dockerfile.dev`；ghcr 上 `1.0.9`/`latest` 是旧 Dockerfile 构建的，所以镜像里有 nginx（已拉取验证：`/usr/sbin/nginx`、stream 模块、`nginx -t` 通过）。**下次打 tag 构建出的镜像会丢掉 nginx。** 本设计把 nginx 构建加回 `Dockerfile`。
- **`entrypoint.sh` 已是 upstream 版本**：`set -e` → 有库则 `./sui migrate` → 可选 `SUI_UID` 降权 → `exec ./sui`。没有 nginx/crond 启动行，信号转发已由 `exec` 保证。本设计**不改** `entrypoint.sh`。
- **前端在子模块里。** Dockerfile 用 `COPY frontend/ ./` 构建 `frontend/`（git submodule，`liangsqrt/s-ui-frontend`，检出在分支 `feat/liang`，v1.7.1 之后有 4 个 fork 提交 + 1 个 merge）。`frontend-src/` 是仓库内的陈旧副本（159 个文件），**不参与构建，不修改**。`npm run build` = `vue-tsc --noEmit && vite build`（类型错误打断构建）；`npm run lint` = eslint；`npm test` = vitest。
- **后端已有可直接复用的模式**：
  - 独立路由组：`api/apiHandler.go:40-61` 的 `frp := g.Group("/frp")` 注册在通用 `/:postAction`、`/:getAction` 之前；写处理器签名 `(c *gin.Context, loginUser string)`；表单字段用 `c.Request.FormValue("action"/"data")`（`api/frpHandler.go:40-42`）；
  - 服务注入：`api/apiService.go:33` 嵌入 `service.FrpService`；
  - **进程状态跨实例共享**：`service/frp.go:20-36` 用包级 `globalFrpManager`（`init()` 创建），`NewFrpService()` 只是包一层——`apiHandler.go` 与 `app/app.go` 各自 `NewFrpService()` 却操作同一个管理器；
  - **子进程优雅停止**：`frp/main.go:86-96` 用 `exec.CommandContext` + `cmd.Cancel = SIGTERM` + `cmd.WaitDelay = 5s`；
  - 模型注册：`database/schema.go` 的 `schema()` 一处同时决定 AutoMigrate 与备份导出；
  - 设置：`service/setting.go` 的 `defaultValueMap`/`protectedSettings`；`ConfigService` 内嵌 `SettingService`，通过导出方法 `GetMaintenance/SetMaintenance` 访问；
  - 启停顺序：`app/app.go` `Start()` 在 `configService.StartCore()`（:101）之后 `go a.frpService.RestoreRunningServers()`（:110）；`Stop()`（:116）顺序为 `subServer.Stop` → `webServer.Stop` → `cronJob.Stop` → `configService.StopCore`（:130）→ `frpManager.Shutdown`；`main.go:43-56` 收到 SIGHUP 走 `Stop()` 再 `Start()`（面板「重启应用」）；
  - 响应：`jsonMsg(c, msg, err)` / `jsonObj(c, obj, err)` → `Msg{Success, Msg, Obj}`；审计：`model.Changes{DateTime, Actor, Key, Action, Obj}`；
  - 前端 HTTP：`frontend/src/plugins/httputil.ts` 的 `HttpUtils.get/post`（POST 默认 `application/x-www-form-urlencoded`，自带 401 → 登出）；`_handleMsg`（:40-62）在 `success && msg.msg` 时自动弹 `push.success("success: actions.<msg>")`，失败时 `push.error(msg)`；通知统一用 **notivue** `push.success/error/warning`（项目里没有 `v-snackbar`）。
- **平台约束**：`.github/workflows/release.yml` 还在构建 Windows 二进制；`syscall.SysProcAttr{Setpgid}`、`syscall.Kill` 在 Windows 不存在，进程/信号操作必须隔离到 `//go:build !windows` 文件。

### 1.2 目标

1. 面板新增「SNI 路由」页：增删改查路由表（SNI → `host:port`）、总开关、监听端口、默认目标、PROXY protocol；保存后**热重载** nginx，不进容器。
2. sui 进程**托管** nginx 生命周期（启动/重载/停止/状态/日志）；Docker 内不再由 entrypoint 另起 nginx。
3. 数据库是唯一事实来源；nginx 配置文件是渲染产物。
4. 首次启动把现有 3 条静态路由播种进表，现有部署行为不变。
5. 把 nginx 构建加回 `Dockerfile`，修复合并导致的回归。

### 1.3 已确认的决策

| 决策点 | 选择 |
|---|---|
| 路由目标形态 | `host:port` 任意目标（不限于本机 Reality 入站） |
| 范围 | v1 只管路由表；不自动生成入站，只做软校验提示 |
| UI 形态 | 独立菜单页 `/sni` |
| 托管方式 | 方案 B：sui 作为 nginx 父进程托管生命周期 |

## 2. 架构总览

```
┌────────────┐  api/sni/*    ┌───────────────┐   CRUD     ┌─────────────────┐
│ SniRoutes  │ ───────────▶ │ api/sniHandler │ ─────────▶ │ sui_sni_routes  │
│ .vue       │              │ (ApiService)   │  settings  │ sui_settings    │
└────────────┘              └──────┬────────┘            └────────┬────────┘
                                   │ embed                        │ read
                                   ▼                              ▼
                            service/sni.go ── Apply() ──▶ render(nginx.conf.tmpl)
                                   │                              │
                                   │  -t / reload / start         ▼
                                   ▼                         /app/nginx.conf
                            nginx/manager.go ── child ──▶ nginx (stream, :443)
```

- `service.SniService`：校验、渲染、Apply、播种、状态聚合。包级 `globalNginxManager`（仿 `globalFrpManager`），`NewSniService()` 返回包裹同一管理器的实例；`apiHandler.go` 与 `app.go` 各持一个实例但共享进程状态。`NewSniServiceWithManager(m *nginx.Manager)` 供测试注入。
- `nginx.Manager`：只管进程与文件（启动/重载/停止/输出缓冲/配置测试），不认识数据库。
- `nginx/nginx.conf.tmpl`：`//go:embed` 进二进制。

### 2.1 文件清单

**后端（本仓库）**

| 操作 | 路径 | 说明 |
|---|---|---|
| 新增 | `nginx/manager.go` | `Manager`：进程生命周期、输出环形缓冲、配置测试（平台无关部分） |
| 新增 | `nginx/proc_unix.go` | `//go:build !windows`：`setProcessGroup(cmd)`、`signalGroup(cmd, pgid, sig)`（按进程组 `kill(-pgid, sig)`，忽略 `cmd`）、`reloadSignal(pid)` |
| 新增 | `nginx/proc_windows.go` | `//go:build windows`：同名桩函数——`setProcessGroup` 无操作；`signalGroup(cmd, pgid, sig)` 在 `cmd.ProcessState == nil` 时退化为 `cmd.Process.Kill()`，否则无操作；`reloadSignal` 返回「不支持」错误 |
| 新增 | `nginx/nginx.conf.tmpl` | stream 配置模板（`//go:embed`） |
| 新增 | `nginx/manager_test.go` | `//go:build !windows`；用假 nginx 脚本测启停/重载/异常退出/无孤儿 |
| 新增 | `database/model/sni.go` | `SniRoute` 模型 |
| 新增 | `service/sni.go` | `SniService`：校验/渲染/Apply/播种/状态 |
| 新增 | `service/sni_test.go` + `service/testdata/sni.conf.golden` | 校验表驱动、模板 golden、Apply 回滚、CRUD、播种 |
| 新增 | `api/sniHandler.go` | `api/sni` 组的处理器 |
| 修改 | `database/schema.go` | `schema()` 追加 `{"sni_routes", &model.SniRoute{}, copyRows[model.SniRoute]}` |
| 修改 | `api/apiService.go` | 嵌入 `service.SniService` |
| 修改 | `api/apiHandler.go` | `ApiService{SniService: *service.NewSniService()}`；`sni := g.Group("/sni")` 与 `frp` 组并列，注册在通用路由之前 |
| 修改 | `app/app.go` | 字段 `sniService *service.SniService`，`Init` 创建；`Start` 在 `RestoreRunningServers` 后 `go a.sniService.Bootstrap()`；`Stop` **紧接 `a.cronJob.Stop()` 之后、`a.configService.StopCore()` 之前**调 `a.sniService.Shutdown()` |
| 修改 | `service/setting.go` | `defaultValueMap` +5 键；`protectedSettings` +5；新增导出 getter/setter（仿 `GetMaintenance/SetMaintenance`） |
| 修改 | `config/config.go` | 新增 `GetNginxConfPath()`：读 `SUI_NGINX_CONF`，默认 `/app/nginx.conf` |
| 修改 | `Dockerfile` | 最终阶段 `apk add nginx nginx-mod-stream`；`COPY nginx-main.conf /etc/nginx/nginx.conf`；**不**拷贝 `nginx.conf` |
| 修改 | `nginx-main.conf` | 顶层加 `error_log stderr warn;`（启动期错误——bind/open 失败——走 main 级 error_log，否则进文件、面板看不到） |
| 修改 | `nginx.conf` | 顶部加一行注释：已废弃，运行时由 S-UI 生成，见 `nginx/nginx.conf.tmpl` |

**前端（`frontend/` 子模块，独立仓库 `liangsqrt/s-ui-frontend`，分支 `feat/liang`）**

| 操作 | 路径 |
|---|---|
| 新增 | `src/views/SniRoutes.vue` |
| 新增 | `src/layouts/modals/SniRoute.vue` |
| 修改 | `src/router/index.ts`（路由 `/sni`） |
| 修改 | `src/layouts/default/Drawer.vue`（菜单数组 :64-77） |
| 修改 | `src/locales/{en,fa,vi,zhcn,zhtw,ru}.ts`（`pages.sni` + `sni.*`） |

> 前端改动先在子模块内提交并推送到 `origin/feat/liang`，再在本仓库提交更新后的 gitlink。注意 `.gitmodules` 写的是 `branch = main`，与实际检出的 `feat/liang` 不一致——**不要**用 `git submodule update --remote`，会拉错分支。

## 3. 数据模型

```go
// database/model/sni.go
type SniRoute struct {
	Id         uint      `json:"id" gorm:"primaryKey;autoIncrement"`
	Enable     bool      `json:"enable" gorm:"index"`                    // false → 不渲染进配置
	ServerName string    `json:"serverName" gorm:"size:255;uniqueIndex"` // SNI，精确匹配，存小写
	Target     string    `json:"target" gorm:"size:255"`                 // host:port；host 可空 = 127.0.0.1
	Remark     string    `json:"remark" gorm:"size:255"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

func (SniRoute) TableName() string { return "sui_sni_routes" }
```

- `ServerName` 唯一索引是 DB 层兜底；校验层先查重给出友好错误。
- 注册到 `database/schema.go` 的 `schema()`：`{"sni_routes", &model.SniRoute{}, copyRows[model.SniRoute]}`——AutoMigrate 与备份导出同时生效。

## 4. 设置键

| 键 | 默认值 | 含义 |
|---|---|---|
| `sniEnabled` | `true` | 总开关；false 时不渲染、不启动、已运行则停止 |
| `sniListenPort` | `443` | nginx stream 监听端口 |
| `sniDefaultTarget` | `""` | 未匹配 SNI 的目标；空 = 拒绝 |
| `sniProxyProtocol` | `false` | nginx 是否向目标发送 PROXY v1 头 |
| `sniSeeded` | `false` | 首次播种已完成标记 |

- 五个键加入 `defaultValueMap`（`GetAllSetting` 自动补默认值）和 `protectedSettings`（通用 `/settings` 端点既不暴露也不覆盖；只在 SNI 页编辑）。
- `SettingService` 新增导出方法（仿 `GetMaintenance/SetMaintenance`，走 `getBool/getString/getInt` 直读 DB）：
  - `GetSniEnabled() (bool, error)`、`GetSniListenPort() (int, error)`、`GetSniDefaultTarget() (string, error)`、`GetSniProxyProtocol() (bool, error)`
  - `SetSniSettings(enabled bool, listenPort int, defaultTarget string, proxyProtocol bool) error`——内做硬校验：端口 1–65535 且 ≠ `webPort`/`subPort`；`defaultTarget` 为空或合法 `Target`。
  - 包内 `getSniSeeded()` / `markSniSeeded()`。

## 5. nginx 进程管理器（`nginx/manager.go`）

```go
type Manager struct {
	binPath           string // exec.LookPath("nginx")
	confPath          string // config.GetNginxConfPath()
	available         bool
	unavailableReason string

	mu            sync.Mutex // 保护以下字段；任何持锁段都不得等待
	cmd           *exec.Cmd
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{} // Start 时创建；Wait 协程退出前 close
	running       bool
	stopping      bool // 本次退出由 Stop 发起
	pid           int
	pgid          int
	startedAt     time.Time
	lastReloadAt  time.Time
	lastExitError string
	out           *ringBuffer // 最近 200 行，自带锁
}

func NewManager() *Manager
func (m *Manager) Available() (bool, string)
func (m *Manager) Test() error     // nginx -t；失败时错误含 stderr
func (m *Manager) Start() error    // nginx -g "daemon off;"；停止中返回 ErrStopping
func (m *Manager) Reload() error   // SIGHUP → master；未运行返回 ErrNotRunning；停止中返回 ErrStopping
func (m *Manager) Stop() error     // SIGTERM → WaitDelay 5s 杀 master → 总是再按进程组 SIGKILL 清理
func (m *Manager) Running() bool
func (m *Manager) Status() Status  // 见 §10
```

- **可用性**：`exec.LookPath("nginx")` 失败 → `available=false, reason="nginx not found in PATH"`；`confPath` 父目录不存在 → `reason="config dir does not exist: ..."`。不可用时除 `Status()`/`Available()` 外所有方法返回错误。
- **Start**（持锁）：`running==true` → `ErrAlreadyRunning`；`stopping==true` → `ErrStopping`（Stop 收尾期间不得启动新进程，否则其记账会被 Stop 步骤 4 清空而变成无人管理的孤儿）。然后：
  - `ctx, cancel := context.WithCancel(context.Background())`；`cmd := exec.CommandContext(ctx, binPath, "-g", "daemon off;")`，不指定 `-c`，用 Alpine 默认 `/etc/nginx/nginx.conf`（Dockerfile 拷入的 `nginx-main.conf`）。
  - `setProcessGroup(cmd)`（`Setpgid: true`，nginx 自成进程组，`pgid = pid`）。
  - `cmd.Cancel` = **`SIGTERM`**（nginx 快速关闭：master 立即向所有 worker 转发 TERM、断开全部会话并退出；实测 ~0.5s）。**不用 SIGQUIT**——那是优雅关闭，会等活跃 stream 会话（受 `proxy_timeout 300s` 保护）结束，5s 后 Go 只 SIGKILL master，worker 被重挂到 PID 1 继续占着 :443。
  - `cmd.WaitDelay = 5s`；`cmd.Stdout/Stderr` → `out`。
  - `cmd.Start()` 失败 → `cancel()`（避免 `go vet lostcancel`）后返回错误；成功后记 `pid/pgid/startedAt/running=true`、`lastExitError=""`（重启后状态卡不残留上一次崩溃的 🔴），创建 `done`，启动 Wait 协程。
- **Wait 协程**：`err := cmd.Wait()` → 持锁：`running=false`，按规则写 `lastExitError`（见下）→ 解锁 → `close(done)`。
- **`lastExitError` 规则**（Go 1.27：`Cancel` 调用后即使子进程 `exit 0`，`Wait` 也返回 `context.Canceled`；必须区分）：
  - `stopping==true`（本进程发起）：正常退出 → `lastExitError=""`；若 `err` 为 `*exec.ExitError` 且 `WaitStatus.Signaled()==true && Signal()==SIGKILL`（实测 `signal: killed`）或 `errors.Is(err, exec.ErrWaitDelay)` → `"nginx 5s 内未退出，已强制结束"`；其余 → `""`。
  - `stopping==false`（自行退出）：`lastExitError = "nginx exited: " + err.Error() + "; last output: " + out.LastLine()`。
- **Reload**（持锁）：`stopping==true` → `ErrStopping`；`!running` → 返回 `ErrNotRunning`（调用方改走 Start）；`reloadSignal(pid)`（`SIGHUP`）返回 ESRCH → 同样返回 `ErrNotRunning`；成功记 `lastReloadAt`。
- **Stop**：
  1. 持锁：`!running` → 解锁返回 nil；`stopping=true`；`cancel()`（→ `Cancel` 发 SIGTERM）；记下 `done₀`、`pgid`；**解锁**。
  2. `select { case <-done₀: case <-time.After(7s): signalGroup(cmd, pgid, SIGKILL); <-done₀ }`——正常路径 nginx 快速关闭 ~0.5s 内 `done₀` 闭合；master 不响应 TERM 时 `WaitDelay` 5s 让 Go 对 **master** 发 SIGKILL、`Wait()` 返回、`done₀` ~5s 闭合；7s 分支只是防御上界（实际不可达），走到时组杀后仍等 `done₀` 闭合，保证步骤 4 清理时 Wait 协程已结束。
  3. **所有路径无条件** `signalGroup(cmd, pgid, SIGKILL)`（忽略 ESRCH）：Go 的 WaitDelay 只杀 master，worker 是它的子进程、同属 `pgid`，master 被 SIGKILL 后会存活（实测仍占 :443），这里统一清掉；正常路径进程组已空，杀的是空组。`pgid == master pid`，此时 master 已被 `Wait` 回收，理论上存在 pid 复用竞态——Linux 顺序分配 pid，窗口为微秒级，接受并注明。
  4. 持锁：`if m.done == done₀` 才清理 `cmd/ctx/cancel/done/running/pid/pgid/startedAt/stopping`（代际校验，防御性）；解锁。
  - 持锁段从不等待 `done₀`，Wait 协程取锁时 Stop 必然已解锁——无死锁；`Status()`/`Running()` 只被短持锁段阻塞，10s 轮询不会卡住。`stopping` 从步骤 1 到步骤 4 为 true，期间 `Start()`/`Reload()` 返回 `ErrStopping`，不会出现「Wait 协程已置 `running=false`、Stop 尚未收尾、新 `Start()` 的记账被步骤 4 清空」的交错。
  - Manager 层允许 `Stop()` 重入：两个并发 `Stop()` 要么共同等 `done₀`（只有先到者通过代际校验做清理），要么后到者见 `!running` 直接返回 nil（此刻前者的进程组清理可能尚未执行，微秒级窗口）。`SniService` 用 `applyMu` 串行化后不会出现并发 `Stop()`；此语义只作为注释写明。
- **日志落点**：模板里 `error_log stderr warn;`（stream 级）+ `nginx-main.conf` 顶层 `error_log stderr warn;`（main 级，覆盖启动期 bind/open 失败）→ 全部进 `out`、面板可见、`docker logs` 可见；`access_log /var/log/nginx/stream_access.log`（保持现状，不刷屏）。非 root 启动时 stderr 第一行会是 `[alert] could not open error log file … /var/lib/nginx/logs/error.log`（nginx 探测编译期默认路径），无害；容器内以 root 运行不出现。
- **平台**：`setProcessGroup`/`signalGroup`/`reloadSignal` 在 `proc_unix.go` 实现；`proc_windows.go` 为桩（`setProcessGroup` 无操作、`signalGroup(cmd, pgid, sig)` 在 `cmd.ProcessState == nil` 时 `cmd.Process.Kill()` 否则无操作、`reloadSignal` 返回 `errors.New("unsupported on windows")`）。Windows 运行时 `Process.Signal(SIGTERM)` 返回 not supported，`Wait` 返回 Cancel 的错误 → 按上述规则 `lastExitError=""`，行为可接受（Windows 本就不带 nginx，仅保证 `GOOS=windows` 编译通过；`syscall.Kill`/`Setpgid` 在 Windows 不存在，故隔离）。

## 6. 配置渲染

**模板** `nginx/nginx.conf.tmpl`（`//go:embed`，`text/template`）：

```nginx
# 由 S-UI 自动生成 —— 手动修改会在下次保存/重启时被覆盖
stream {
    map $ssl_preread_server_name $sui_backend {
        default          {{ .DefaultTarget }};
        {{- range .Routes }}
        {{ .ServerName }}    {{ .Target }};
        {{- end }}
    }
    log_format sui_stream '$remote_addr [$time_local] $protocol $status $bytes_sent '
                          '$bytes_received $session_time $ssl_preread_server_name -> $sui_backend';
    access_log /var/log/nginx/stream_access.log sui_stream;
    error_log  stderr warn;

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

- 渲染数据：`.Routes` = 所有 `Enable=true` 且通过硬校验的路由，按 `ServerName` 升序；`.DefaultTarget` = `sniDefaultTarget` 非空则用之，为空则 `127.0.0.1:0`（与现状一致，`nginx -t` 通过，运行时连接被拒）。
- **写入路径** `config.GetNginxConfPath()`：环境变量 `SUI_NGINX_CONF`，默认 `/app/nginx.conf`。
- **宿主机安装**：指向一个**不会被发行版默认 include 的路径**，如 `/etc/nginx/s-ui/sni.conf`，并在主配置**顶层**（`http {}` 之外）手动 `include /etc/nginx/s-ui/sni.conf;`、确认已 `load_module ngx_stream_module.so`。**不要**放 `/etc/nginx/conf.d/`——Debian/Ubuntu 把 `conf.d/*.conf` include 在 `http {}` 内，`nginx -t` 会报 `"stream" directive is not allowed here`，整台 nginx 不可用。两种失败模式：主配置没加载 stream 模块 → `-t` 报 `unknown "stream" directive`，由 `NginxError` 呈现；主配置**没有 include 该文件** → `-t` 通过、`Running=true`，但 :443 无人监听——`Test()`/`Available()` 发现不了，只能靠文档约束。
- `nginx-main.conf` 保持静态（Docker 路径），由 Dockerfile 拷到 `/etc/nginx/nginx.conf`（含 `load_module ... ngx_stream_module.so`、顶层 `error_log stderr warn;` 与 `include /app/nginx.conf;`；http 块无 listen，不占 :80）。
- `SniService.Render() (string, error)`：只渲染不写盘，供 `GET api/sni/config` 使用（不可用时也能看）。

## 7. 校验规则

**硬校验（阻断保存）**

| 对象 | 规则 |
|---|---|
| `ServerName` | 非空；`strings.ToLower` + `TrimSpace`；合法主机名（字母数字、`-`、`.`；标签 ≤63、总长 ≤253、标签不以 `-` 开头/结尾）；不含 `*`；全表唯一（edit 时排除自身 id） |
| `Target` | 形如 `host:port`；`host` 可空 → `127.0.0.1`；**v1 只接受 IPv4/IPv6 字面量**（`net.ParseIP`），不接受域名（stream 变量 `proxy_pass` 走域名需 `resolver`，见 §12）；IPv6 用 `[::1]:443`；`port` 1–65535 |
| 回环目标 | `host` 为 `127.0.0.1`/`::1` 时，`port` ≠ `sniListenPort`（自环） |
| `sniListenPort` | 1–65535；≠ `webPort`、`subPort` |
| `sniDefaultTarget` | 空或合法 `Target` |

`normalizeTarget(s string) (string, error)`：归一化并返回渲染用字符串（空 host 补 `127.0.0.1`）。

**软校验（返回 warnings，不阻断）**

- 回环目标的 `port` 在 `inbounds` 表中没有 `Enable=true` 且 `Options.listen_port == port` 的入站（解析 `Inbound.Options` JSON）→ `"目标 127.0.0.1:8443 没有对应启用的入站（若目标为其他服务可忽略）"`。
- `sniListenPort` 与某个 `Enable=true` 入站的 `listen_port` 相同 → `"端口 443 已被入站 <tag> 使用"`（nginx 会 bind 失败）。
- 目标主机非回环 → 不检查。

`validateRoute(tx *gorm.DB, r *model.SniRoute, listenPort int) (warnings []string, err error)`。

## 8. Apply 流程（`SniService.Apply() (ApplyResult, error)`）

`SniService` 持一把 `applyMu sync.Mutex` 串行化 `Apply()`、`Restart()` 与 `Shutdown()`，并持锁到底——`manager.Stop()` 只在 `Restart()`、`Shutdown()` 和 `Apply()` 步骤 4 这三处、且都在锁内调用，没有其他并发 Stop 来源。另有 `stopped bool` 与 `closed bool`。返回 `ApplyResult{Applied bool, Warnings []string, NginxError string}` 与 `error`；`error` 只在**不可恢复**（DB 读失败）时非空，此时 `NginxError = err.Error()`（保证前端总有可提示的文本），其余情况只通过 `NginxError` 表达。**Apply 幂等**（重复执行无害），**不写审计**（审计由 API 处理器负责，见 §10）。

1. 持 `applyMu`；`stopped==true` → `Applied=false`，`NginxError="panel is stopping"`，返回。
2. 读启用路由 + 设置 → `Render()`。单条路由硬校验失败（只可能来自直接改库）→ **跳过并追加 warning** `"跳过无效路由 #<id> (<sn>): <reason>"`，不阻断。
3. 不可用（`Available()==false`）→ `Applied=false`，`NginxError=reason`，返回。
4. `sniEnabled==false` → 若 nginx 运行中则 `Stop()`；`Applied=true`（无需配置）；返回。**步骤 3/4 不更新 `lastAppliedAt`**（只有完整走完配置写入才算一次应用）。
5. 读当前 `confPath` 内容为 `prev`（不存在则 `prev=nil`）。
6. 原子写：写 `confPath+".tmp"` → `os.Rename` 到 `confPath`。
7. `manager.Test()`；**失败** → 原子恢复 `prev`（`prev==nil` 则删除文件）→ `Applied=false`，`NginxError=<nginx stderr>`，返回。
8. `manager.Running()` ? `Reload()` : `Start()`；`Reload()` 返回 `ErrNotRunning`（进程恰好退出）→ 改走 `Start()`；任一返回 `ErrStopping` → `Applied=false`，`NginxError="nginx is stopping"`（Stop 收尾期间，稍后重试即可）；其他失败 → `Applied=false`，`NginxError=err`（文件保留，用户可「查看配置」排错）。
9. 记 `lastAppliedAt=now`，`Applied=true`。

**`Restart()`**：持 `applyMu`；`stopped==true` → 同步骤 1；`manager.Stop()`（`!running` 时返回 nil）；随后执行步骤 2–9。

> `Reload()` 后 nginx 异步重读配置；若新配置运行期出错（`-t` 已过，极少见），错误出现在 `lastOutput`/`lastExitError`，由状态卡展示。

## 9. 生命周期

**启动**（`app.go` `Start()` 末尾）：`go a.sniService.Bootstrap()`——
1. 持 `applyMu`：`closed==true` → 解锁并直接返回（本实例已被 `Shutdown()` 关闭：协程尚未被调度就收到 SIGHUP 的调度级窗口；`RestartApp()` 走 `Stop()`→`Init()`→`Start()`，`Init()` 新建 `SniService` 实例并共享 `globalNginxManager`，旧实例不得再拉起 nginx）；否则置 `stopped=false`（允许再次 Apply）；解锁。
2. `getSniSeeded()==false`：逐条 `FirstOrCreate`（按 `ServerName`）插入播种行（`enable=true`，`remark="migrated from static nginx.conf"`），任何一条出错只记日志；**无论成败** `markSniSeeded()`，避免半批插入后永久缺一条且每次启动重试。

   | ServerName | Target |
   |---|---|
   | `www.bing.com` | `127.0.0.1:35004` |
   | `chat.bing.com` | `127.0.0.1:35005` |
   | `www.microsoft.com` | `127.0.0.1:35001` |

   导入 **SNI 功能之前**的备份会重新播种这 3 条（`importDB` 整文件替换 + AutoMigrate 建空表 + `sniSeeded` 缺省 false），属预期行为，文档注明。
3. `Apply()`。任何错误只记日志 + 存入状态，**绝不阻塞面板启动**。不写审计。

**停止**（`app.go` `Stop()`，紧接 `a.cronJob.Stop()` 之后、`a.configService.StopCore()` 之前）：`a.sniService.Shutdown()`——持 `applyMu` 置 `stopped=true`、`closed=true`，`manager.Stop()`，解锁（持锁到 `Stop()` 返回；`app.Stop()` 同步执行，Manager 不会回调 SniService，无死锁）。效果：先断流量再停入站（避免 nginx 把连接转到已关闭的端口）；位置在 `webServer.Stop()` 之后，面板排空在途请求期间 SNI 页仍可重载，且 `stopped` 标志保证 Bootstrap/在途 Apply 不会在 `Shutdown` 之后再拉起 nginx（孤儿占 :443）。

**容器退出**：`sui` 是 PID 1（`exec ./sui`），收到 SIGTERM → `Stop()` → nginx 快速关闭 → sui 退出。空闲或有活跃会话皆 ~0.5s（SIGTERM）；master 不响应时 `WaitDelay` 5s 杀 master、随后进程组 SIGKILL 清残留，Stop 上界 7s，在 docker 默认 10s 宽限内。

**Dockerfile 变更**（最终阶段）：

```dockerfile
RUN set -ex && apk upgrade --no-cache --scripts=no apk-tools && \
    apk add --no-cache --upgrade bash ca-certificates nftables su-exec nginx nginx-mod-stream && \
    addgroup -S -g 10001 sui && \
    adduser -S -u 10001 -G sui -h /app -s /sbin/nologin sui
COPY nginx-main.conf /etc/nginx/nginx.conf
```

- 不拷贝 `nginx.conf`——首次 `Bootstrap()` 生成 `/app/nginx.conf`。镜像构建期**不要**跑 `nginx -t`（`nginx-main.conf` include 的文件此刻不存在，必失败）。
- HEALTHCHECK 维持 `./sui healthcheck`（nginx 挂掉不该让容器被编排系统杀掉；面板状态卡会显示）。
- 端口发布：`--network host` 无需额外配置；非 host 网络需 `-p 443:443`（现有 `docker-compose.yml`/`run-docker.sh` 只发布了 2095/2096）。
- **权限约束**：nginx 绑定 :443 需要 root（或 `CAP_NET_BIND_SERVICE`）。设置 `SUI_UID` 降权运行时 SNI 功能不可用——`bind()` 失败走 main 级 `error_log stderr`，面板状态卡显示「异常退出」+ nginx 输出；文档注明。

## 10. API

路由组 `sni := g.Group("/sni")`，与 `frp` 组并列，注册在通用路由之前。登录态由现有中间件保证（`checkLogin`，`g.Use` 先于分组注册）。前端面板挂在 `webPath=/app/` 下，前端用相对路径 `api/sni/...` 经 `HttpUtils` 调用。

**请求编码**：POST 一律 `application/x-www-form-urlencoded`（`HttpUtils.post` 默认），处理器用 `c.Request.FormValue(...)`——与 `api/frpHandler.go:40-42` 及 `Data().saveFrpServer`（`{action, data: JSON.stringify(...)}`）一致。响应统一 `Msg{Success, Msg, Obj}`。

| 方法 | 路径 | 处理器 | 入参（表单字段） | `Obj` |
|---|---|---|---|---|
| GET | `/routes` | `GetSniRoutes` | — | `[]SniRoute` |
| GET | `/settings` | `GetSniSettings` | — | `{enabled, listenPort, defaultTarget, proxyProtocol}` |
| GET | `/status` | `GetSniStatus` | — | `Status`（下） |
| GET | `/config` | `GetSniConfig` | — | `{config: string}`（内存渲染，不写盘） |
| POST | `/save` | `SaveSniRoute(c, loginUser)` | `action=new|edit|del`，`data=<SniRoute 的 JSON 字符串>`（del 只需 `id`） | `ApplyResult` |
| POST | `/settings` | `SaveSniSettings(c, loginUser)` | `enabled=true|false`，`listenPort`，`defaultTarget`，`proxyProtocol=true|false` | `ApplyResult` |
| POST | `/reload` | `ReloadSni(c, loginUser)` | — | `ApplyResult` |
| POST | `/restart` | `RestartSni(c, loginUser)` | — | `ApplyResult`（经 `SniService.Restart()`） |

**`Status`**（JSON camelCase）：

```go
type Status struct {
	Available         bool     `json:"available"`
	UnavailableReason string   `json:"unavailableReason"`
	Enabled           bool     `json:"enabled"`
	Running           bool     `json:"running"`
	Pid               int      `json:"pid"`
	ListenPort        int      `json:"listenPort"`
	StartedAt         int64    `json:"startedAt"`   // unix 秒，0 = 未运行
	LastReloadAt      int64    `json:"lastReloadAt"`
	LastAppliedAt     int64    `json:"lastAppliedAt"`
	LastExitError     string   `json:"lastExitError"`
	LastOutput        []string `json:"lastOutput"`  // 最近 20 行
}
```

**语义细节**

- **成功响应 `Msg.Msg` 为空**（`jsonObj(c, obj, nil)`）：`HttpUtils._handleMsg` 遇到 `success && msg` 会自动弹 `actions.<msg>`，SNI 的所有提示由页面自己用 notivue 展示（§11）。失败响应 `Msg.Msg` 为错误文本，`HttpUtils` 自动 `push.error`。
- `SaveSniRoute`：`new`/`edit` 先硬校验（含查重），写 DB，写审计，再 `Apply()`；软校验 warnings 进 `ApplyResult.Warnings`。`del` 直接删（不存在返回错误），写审计，再 `Apply()`。**`Success=true` 即使 `NginxError` 非空**（DB 已保存；nginx 问题——含 `Apply()` 的 DB 读失败——通过 `Obj.nginxError` 呈现）；只有路由本身的 DB 写/校验失败才 `Success=false`。
- `SaveSniSettings`：`SetSniSettings` 硬校验并保存，写审计，再 `Apply()`；软校验（端口被入站占用）warnings 进结果。
- `ReloadSni`：`Apply()`；`RestartSni`：`SniService.Restart()`（§8）。两者响应直接构造 `Msg{Success: result.Applied, Msg: result.NginxError, Obj: result}` 并 `c.JSON`——**不走** `jsonMsg`/`jsonMsgObj`（`err==nil` 时 `jsonMsg` 会给出 `Success=true`，`errors.New("")` 会拼出 `"<nginxError>: "`）。失败时 `HttpUtils` 自动 `push.error(NginxError)`，页面不再额外提示。
- 不可用时：`/reload`、`/restart` 返回 `Success=false, msg=reason`；`/save`、`/settings` 仍写 DB（`Applied=false`）。
- **审计**：处理器在 DB 写成功后记录 `model.Changes{DateTime, Actor: loginUser, Key:"sni", Action, Obj}`——`Action` ∈ `new|edit|del|settings|reload|restart`，`Obj` 为请求体（reload/restart 为空）。`Apply()`/`Bootstrap()` 不写审计。

## 11. 前端

**页面** `src/views/SniRoutes.vue`（路由 `/sni`，菜单 `pages.sni`，图标 `mdi-swap-horizontal`，插在「TLS 设置」之后）。自包含，不接入全局 `Data()` 轮询；页面自建 `setInterval` 10s 拉 `HttpUtils.get('api/sni/status')`，`onUnmounted` 清除。所有请求经 `HttpUtils`（`src/plugins/httputil.ts`，相对路径 `api/sni/...`，POST 表单编码），通知用 notivue `push.success/error/warning`（项目里没有 `v-snackbar`）。

布局（自上而下）：

1. **状态卡** `v-card`
   - 不可用：`v-alert type="warning"` 显示 `unavailableReason` + `sni.unavailableHint`；隐藏重载/重启按钮。
   - 运行中：🟢「运行中 · PID {pid} · 监听 :{listenPort}」。
   - 已停止：⚪「已停止」。
   - 异常退出：🔴 `lastExitError`。
   - 按钮：「重载配置」(`POST api/sni/reload`)、「重启」(`POST api/sni/restart`)、「查看配置」(dialog 展示 `GET api/sni/config`，带复制)、「最近日志」(展开显示 `lastOutput`，等宽字体)。
2. **设置** `v-expansion-panel`：启用（switch）、监听端口（number）、默认目标（text，placeholder `sni.defaultTargetHint`）、PROXY protocol（switch，hint `sni.proxyProtocolHint`）、「保存」→ `POST api/sni/settings`。
3. **路由表** `v-data-table`（`Basics.vue`/`Clients.vue` 已有先例）：列 启用(switch，切换即 `action=edit`) / SNI / 目标 / 备注 / 操作(编辑、删除)。表头「添加」→ 打开 `modals/SniRoute.vue`；删除前 `v-dialog` 确认。
4. **写操作完成后的反馈**（统一逻辑）：`success=false` → `HttpUtils` 已弹 error；`success=true` 且 `nginxError` 非空 → `push.error(nginxError)`；否则 `push.success(t('sni.applied'))`；每条 `warning` → `push.warning(w)`。

**弹窗** `src/layouts/modals/SniRoute.vue`：**沿用 `layouts/modals/Tls.vue` 的模式**——props `visible/data/id`，只 `$emit('save', route)` / `$emit('close')`，**不自己发请求**；`SniRoutes.vue` 收到 `save` 后按 `route.id` 是否存在决定 `action=new|edit`，调 `HttpUtils.post('api/sni/save', {action, data: JSON.stringify(route)})`。字段：`v-text-field` SNI、目标、备注；`v-switch` 启用。

**i18n**（6 个 locale 文件都加，key 一致，**都给译文**，不留英文占位）：

| key | zhcn | en |
|---|---|---|
| `pages.sni` | SNI 路由 | SNI Routes |
| `sni.title` | SNI 路由 | SNI Routes |
| `sni.desc` | 基于 TLS SNI 的四层分流（nginx stream） | L4 routing by TLS SNI (nginx stream) |
| `sni.running` | 运行中 | Running |
| `sni.stopped` | 已停止 | Stopped |
| `sni.unavailable` | 不可用 | Unavailable |
| `sni.unavailableHint` | 可「查看配置」后手动部署 | Use "View config" to deploy manually |
| `sni.exited` | 异常退出 | Exited abnormally |
| `sni.reload` | 重载配置 | Reload |
| `sni.restart` | 重启 | Restart |
| `sni.viewConfig` | 查看配置 | View config |
| `sni.viewLogs` | 最近日志 | Recent logs |
| `sni.settings` | 设置 | Settings |
| `sni.save` | 保存 | Save |
| `sni.enable` | 启用 SNI 路由 | Enable SNI routing |
| `sni.listenPort` | 监听端口 | Listen port |
| `sni.defaultTarget` | 默认目标 | Default target |
| `sni.defaultTargetHint` | 留空 = 拒绝未匹配的 SNI | Empty = reject unmatched SNI |
| `sni.proxyProtocol` | PROXY protocol | PROXY protocol |
| `sni.proxyProtocolHint` | 开启后目标入站需设置 accept_proxy_protocol | Targets must accept PROXY protocol |
| `sni.serverName` | SNI | SNI |
| `sni.target` | 目标 | Target |
| `sni.remark` | 备注 | Remark |
| `sni.add` | 添加路由 | Add route |
| `sni.edit` | 编辑路由 | Edit route |
| `sni.deleteConfirm` | 确定删除该路由？ | Delete this route? |
| `sni.applied` | 配置已生效 | Config applied |
| `sni.copy` | 复制 | Copy |
| `sni.copied` | 已复制 | Copied |

fa/vi/zhtw/ru 给出对应译文。实施后跑 `npm run build`（`vue-tsc` 必须通过）与 `npm run lint`。

## 12. 降级、边界与明确不做

**降级**
- 无 nginx 二进制 / 配置目录不存在：页面仍可编辑、查看配置，用于手动部署。
- `nginx -t` 失败：自动回滚文件，面板显示 nginx stderr。
- nginx 异常退出：不自动重启；状态卡红色提示，用户点「重启」。

**边界**
- `SUI_UID` 降权运行 + :443：不支持（需要 root）。
- 宿主机安装：见 §6 的路径与 include 要求；主配置未 include 时无法自动发现。

**明确不做（v1）**
通配符 SNI（`*.bing.com`）；域名目标 + `resolver`；按路由的 PROXY protocol；多个监听端口；一键创建对应入站；nginx 自动重启；ACME/certbot（当前 Dockerfile 已无 certbot，本设计不加回；证书由 NPM 或独立容器负责）；清理 `Dockerfile.backup`/`Dockerfile.dev`/`frontend-src/` 等陈旧文件；修改 `entrypoint.sh`；修正 `.gitmodules` 的 `branch`。

## 13. 测试

**Go 单元测试**（沿用现有模式：`gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")))`）

| 文件 | 用例 |
|---|---|
| `service/sni_test.go` | 模板 golden：给定路由+设置，渲染结果与 `testdata/sni.conf.golden` 一致（含 `DefaultTarget` 为空时 `127.0.0.1:0`、PROXY on/off、无路由时只有 default） |
| | 校验表驱动：合法/非法 SNI（空、大写归一、`*`、超长、非法字符、重复）；合法/非法 Target（空 host、域名拒绝、端口 0/65536、IPv6、自环） |
| | 软校验：有/无匹配入站；监听端口被入站占用 |
| | Apply 回滚：临时目录 + 假 `nginx` 脚本（PATH 注入；`-t` 返回 1 并输出 stderr）→ 文件恢复为 prev、`Applied=false`、`NginxError` 含 stderr |
| | Apply 成功：假 `nginx` `-t` 返回 0 → 文件更新、`lastAppliedAt` 更新 |
| | Apply 回退：Manager 运行中但 `Reload` 返回 `ErrNotRunning` → 走 `Start`，`Applied=true` |
| | `stopped` 标志：`Shutdown()` 后 `Apply()` 返回 `Applied=false` 且不启动进程；`Bootstrap()` 重置后可再次 Apply |
| | 跳过无效路由：直接改库塞一条非法 Target → Apply 成功且 warnings 含「跳过无效路由」 |
| | CRUD：new/edit/del + 查重 + 处理器层写入 `Changes` |
| | 播种：空表 + `sniSeeded=false` → 3 行；再跑不变；表非空 → 不插入但 `sniSeeded=true`；某条插入失败 → 仍 `sniSeeded=true` |
| `nginx/manager_test.go`（`//go:build !windows`，用到 `syscall.Kill`） | 假 nginx 脚本两种形态——A（优雅）：`trap 'exit 0' TERM; echo started; sleep 30 & wait`（前台 `sleep` 不会响应 trap，`sleep & wait` 才能测优雅路径）；B（顽固）：`trap '' TERM; echo started; sleep 30 & wait`。用例：Start 后 `Running=true`、`pid>0`、`LastOutput` 含 `started`；Reload 返回 nil；**形态 A** Stop ≤1s 返回、`Running=false`、`syscall.Kill(pid, 0)` 报 ESRCH、`lastExitError==""`（正常停止不得记为异常）、进程组为空（`kill(-pgid, 0)` 报 ESRCH；被重挂到 PID 1 的后台 `sleep` 先成僵尸、约 20ms 后才被回收，**用 ≤1s 轮询断言**，不能立即断言）；**形态 B** Stop 耗时 ≈ WaitDelay（断言 4.5–7s）、`lastExitError` 含「已强制结束」、进程组为空（同样轮询 ≤1s）；脚本自行 `exit 3` → `lastExitError` 含 `exit status 3`；Stop 进行中并发 `Status()` 立即返回不阻塞；`stopping` 期间调用 `Start()` 返回 `ErrStopping` |

**前端**：`npm run build`（`vue-tsc` 类型检查通过）、`npm run lint`。

**集成验证（本地 Docker，步骤与结果记录在 PR 描述）**
1. `docker build` 新 Dockerfile → 镜像内有 `/usr/sbin/nginx` 与 `ngx_stream_module.so`，`/etc/nginx/nginx.conf` 为 `nginx-main.conf`（构建期不跑 `nginx -t`）。
2. `--network host` 启动；等待 Bootstrap 完成；`docker exec … nginx -t` 通过；面板「SNI 路由」页显示 🟢 运行中、3 条播种路由。
3. 面板添加 `www.bing.com → 127.0.0.1:35004`（或编辑播种行），创建 Reality 入站（35004，`handshake.server: www.bing.com:443`）；保存后状态卡无错误。
4. `openssl s_client -connect 127.0.0.1:443 -servername www.bing.com` 拿到 bing 证书链。
5. `-servername www.google.com` → 连接被拒（default 空）。
6. 设置 `defaultTarget=127.0.0.1:8443`（宿主机 NPM）→ google SNI 到达 NPM；页面出现「没有对应启用的入站」warning 属预期。
7. 保持一条活跃连接（`openssl s_client` 挂着）时 `docker stop` → 容器 < 2s 退出；宿主机 `ss -ltnp | grep :443` 为空、`pgrep nginx` 为空（无孤儿）。
8. 关闭「启用」→ nginx 停止、443 释放，状态卡 ⚪「已停止」（不是 🔴）。
9. 非 host 网络 `-p 443:443` 启动一次，确认外部可达。
