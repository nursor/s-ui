# SNI 路由管理：面板可编辑 + 热重载

> 状态：设计已与需求方逐节确认，待 spec 审查
> 日期：2026-12-29
> 分支：`feat/liang`（nursor/s-ui，alireza0/s-ui 的 fork）

## 1. 背景与目标

### 1.1 现状（已核实）

- **SNI 路由是纯静态文件。** 仓库根目录 `nginx.conf` 用 `stream` + `ssl_preread` 在 :443 按 `$ssl_preread_server_name` 分流：`www.bing.com → 35004`、`chat.bing.com → 35005`、`www.microsoft.com → 35001`、`default → 0`（即拒绝）。`nginx-main.conf` 加载 `ngx_stream_module.so` 并 `include /app/nginx.conf;`。改一条路由必须进容器改文件再 `nginx -s reload`，面板对此一无所知。
- **当前分支的 `Dockerfile` 没有 nginx。** 合并 upstream v1.7.1（`93f5be6`）后，`Dockerfile` 已是 upstream 版本：最终阶段 `alpine:3` 只装 `bash ca-certificates nftables su-exec`，不装 `nginx`/`nginx-mod-stream`，也不拷贝任何 nginx 配置（`git log -- Dockerfile` 最近 6 条全是 upstream 提交）。fork 的 nginx 构建只残留在 `Dockerfile.backup`/`Dockerfile.dev`；ghcr 上 `1.0.9`/`latest` 是旧 Dockerfile 构建的，所以镜像里有 nginx（已拉取验证：`/usr/sbin/nginx`、stream 模块、`nginx -t` 通过）。**下次打 tag 构建出的镜像会丢掉 nginx。** 本设计把 nginx 构建加回 `Dockerfile`。
- **`entrypoint.sh` 已是 upstream 版本**：`set -e` → 有库则 `./sui migrate` → 可选 `SUI_UID` 降权 → `exec ./sui`。没有 nginx/crond 启动行，信号转发已由 `exec` 保证。本设计**不改** `entrypoint.sh`。
- **前端在子模块里。** Dockerfile 用 `COPY frontend/ ./` 构建 `frontend/`（git submodule，`liangsqrt/s-ui-frontend`，分支 `feat/liang`，比 v1.7.1 多 6 个 fork 提交）。`frontend-src/` 是仓库内的陈旧副本（159 个文件），**不参与构建，不修改**。`npm run build` = `vue-tsc --noEmit && vite build`（类型错误打断构建）；`npm run lint` = eslint；`npm test` = vitest。
- **后端已有可直接复用的模式**：
  - 独立路由组：`api/apiHandler.go:40-61` 的 `frp := g.Group("/frp")` 注册在通用 `/:postAction`、`/:getAction` 之前；
  - 服务注入：`api/apiService.go:33` 嵌入 `service.FrpService`；
  - **进程状态跨实例共享**：`service/frp.go:20-36` 用包级 `globalFrpManager`（`init()` 创建），`NewFrpService()` 只是包一层——`apiHandler.go` 与 `app/app.go` 各自 `NewFrpService()` 却操作同一个管理器；
  - 模型注册：`database/schema.go` 的 `schema()` 一处同时决定 AutoMigrate 与备份导出；
  - 设置：`service/setting.go` 的 `defaultValueMap`/`protectedSettings`；`ConfigService` 内嵌 `SettingService`，通过导出方法 `GetMaintenance/SetMaintenance` 访问；
  - 启停顺序：`app/app.go` `Start()` 在 `configService.StartCore()`（:101）之后 `go a.frpService.RestoreRunningServers()`（:110）；`Stop()` 调 `configService.StopCore()`（:130）；
  - 响应：`jsonMsg(c, msg, err)` / `jsonObj(c, obj, err)` → `Msg{Success, Msg, Obj}`；审计：`model.Changes{DateTime, Actor, Key, Action, Obj}`。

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
┌────────────┐  /api/sni/*   ┌───────────────┐   CRUD     ┌─────────────────┐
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
| 新增 | `nginx/manager.go` | `Manager`：进程生命周期、输出环形缓冲、配置测试 |
| 新增 | `nginx/nginx.conf.tmpl` | stream 配置模板（`//go:embed`） |
| 新增 | `nginx/manager_test.go` | 用假 nginx 脚本测启停/重载/异常退出 |
| 新增 | `database/model/sni.go` | `SniRoute` 模型 |
| 新增 | `service/sni.go` | `SniService`：校验/渲染/Apply/播种/状态 |
| 新增 | `service/sni_test.go` + `service/testdata/sni.conf.golden` | 校验表驱动、模板 golden、Apply 回滚、CRUD、播种 |
| 新增 | `api/sniHandler.go` | `/api/sni` 组的处理器 |
| 修改 | `database/schema.go` | `schema()` 追加 `{"sni_routes", &model.SniRoute{}, copyRows[model.SniRoute]}` |
| 修改 | `api/apiService.go` | 嵌入 `service.SniService` |
| 修改 | `api/apiHandler.go` | `ApiService{SniService: *service.NewSniService()}`；`sni := g.Group("/sni")` 与 `frp` 组并列，注册在通用路由之前 |
| 修改 | `app/app.go` | 字段 `sniService *service.SniService`，`Init` 创建；`Start` 在 `RestoreRunningServers` 后 `go a.sniService.Bootstrap()`；`Stop` 在 `configService.StopCore()` **之前** `a.sniService.Shutdown()` |
| 修改 | `service/setting.go` | `defaultValueMap` +5 键；`protectedSettings` +5；新增导出 getter/setter（仿 `GetMaintenance/SetMaintenance`） |
| 修改 | `config/config.go` | 新增 `GetNginxConfPath()`：读 `SUI_NGINX_CONF`，默认 `/app/nginx.conf` |
| 修改 | `Dockerfile` | 最终阶段 `apk add nginx nginx-mod-stream`；`COPY nginx-main.conf /etc/nginx/nginx.conf`；**不**拷贝 `nginx.conf` |
| 修改 | `nginx.conf` | 顶部加一行注释：已废弃，运行时由 S-UI 生成，见 `nginx/nginx.conf.tmpl` |

**前端（`frontend/` 子模块，独立仓库 `liangsqrt/s-ui-frontend`，分支 `feat/liang`）**

| 操作 | 路径 |
|---|---|
| 新增 | `src/views/SniRoutes.vue` |
| 新增 | `src/layouts/modals/SniRoute.vue` |
| 修改 | `src/router/index.ts`（路由 `/sni`） |
| 修改 | `src/layouts/default/Drawer.vue`（菜单数组 :65-76） |
| 修改 | `src/locales/{en,fa,vi,zhcn,zhtw,ru}.ts`（`pages.sni` + `sni.*`） |

> 前端改动先在子模块内提交并推送，再在本仓库提交更新后的 gitlink。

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
	mu                sync.Mutex
	cmd               *exec.Cmd
	running           bool
	pid               int
	startedAt         time.Time
	lastReloadAt      time.Time
	lastExitError     string
	out               *ringBuffer // 最近 200 行
}

func NewManager() *Manager
func (m *Manager) Available() (bool, string)
func (m *Manager) Test() error     // nginx -t；失败时错误含 stderr
func (m *Manager) Start() error    // nginx -g "daemon off;"
func (m *Manager) Reload() error   // SIGHUP → master
func (m *Manager) Stop() error     // SIGQUIT，5s 后 SIGKILL
func (m *Manager) Running() bool
func (m *Manager) Status() Status  // 见 §10
```

- **可用性**：`exec.LookPath("nginx")` 失败 → `available=false, reason="nginx not found in PATH"`；`confPath` 父目录不存在 → `reason="config dir does not exist: ..."`。不可用时除 `Status()`/`Available()` 外所有方法返回错误。
- **Start**：`exec.CommandContext(ctx, binPath, "-g", "daemon off;")`，不指定 `-c`，用 Alpine 默认 `/etc/nginx/nginx.conf`（Dockerfile 拷入的 `nginx-main.conf`）。`cmd.Stdout/Stderr` → `ringBuffer`；`cmd.Cancel = SIGQUIT`，`cmd.WaitDelay = 5s`（与 `frp/main.go` 相同的优雅停止方式）。`Start()` 后记 `pid`、`startedAt`；goroutine 等 `cmd.Wait()`，返回后置 `running=false`，`err != nil` 时记 `lastExitError = err.Error()`。**不自动重启**。
- **Reload**：`syscall.Kill(pid, SIGHUP)`。要求 `running`，否则返回错误（调用方 `Apply` 决定改走 `Start`）。
- **Stop**：`cancel()` 触发 `cmd.Cancel`(SIGQUIT)，等 `Wait` 返回；超 5s 由 `WaitDelay` 自动 `SIGKILL`。清理 `running/pid/startedAt`。
- **并发**：所有方法经 `mu` 串行化。
- **日志落点**：模板里 `error_log stderr warn;`（进环形缓冲、面板可见、`docker logs` 可见）；`access_log /var/log/nginx/stream_access.log`（保持现状，不刷屏）。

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
- **写入路径** `config.GetNginxConfPath()`：环境变量 `SUI_NGINX_CONF`，默认 `/app/nginx.conf`。宿主机安装可指向 `/etc/nginx/conf.d/sni.conf`（此时 `nginx -t` 校验的是宿主机主配置，运维自行确保 include 且已加载 stream 模块）。
- `nginx-main.conf` 保持静态，由 Dockerfile 拷到 `/etc/nginx/nginx.conf`（含 `load_module ... ngx_stream_module.so` 与 `include /app/nginx.conf;`；http 块无 `listen`，不占 :80）。
- `SniService.Render() (string, error)`：只渲染不写盘，供 `GET /api/sni/config` 使用（不可用时也能看）。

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

- 回环目标的 `port` 在 `inbounds` 表中没有 `Enable=true` 且 `Options.listen_port == port` 的入站（解析 `Inbound.Options` JSON）→ `"目标 127.0.0.1:35004 没有对应启用的入站"`。
- `sniListenPort` 与某个 `Enable=true` 入站的 `listen_port` 相同 → `"端口 443 已被入站 <tag> 使用"`（nginx 会 bind 失败）。
- 目标主机非回环 → 不检查。

`validateRoute(tx *gorm.DB, r *model.SniRoute, listenPort int) (warnings []string, err error)`。

## 8. Apply 流程（`SniService.Apply(actor, action string)`）

单个 `sync.Mutex` 串行化。返回 `ApplyResult{Applied bool, Warnings []string, NginxError string}` 与 `error`；`error` 只在**不可恢复**（DB 读失败）时非空，其余情况通过 `NginxError` 表达。

1. 读启用路由 + 设置 → `Render()`。单条路由硬校验失败（只可能来自直接改库）→ **跳过并追加 warning** `"跳过无效路由 #<id> (<sn>): <reason>"`，不阻断。
2. 不可用（`Available()==false`）→ `Applied=false`，`NginxError=reason`，返回。
3. `sniEnabled==false` → 若 nginx 运行中则 `Stop()`；`Applied=true`（无需配置）；返回。
4. 读当前 `confPath` 内容为 `prev`（不存在则 `prev=nil`）。
5. 原子写：写 `confPath+".tmp"` → `os.Rename` 到 `confPath`。
6. `manager.Test()`；**失败** → 原子恢复 `prev`（`prev==nil` 则删除文件）→ `Applied=false`，`NginxError=<nginx stderr>`，返回。
7. `manager.Running()` ? `Reload()` : `Start()`；`Start` 失败 → `Applied=false`，`NginxError=err`（文件保留，用户可「查看配置」排错）。
8. 记 `lastAppliedAt=now`，`Applied=true`。
9. 审计：`model.Changes{DateTime, Actor, Key:"sni", Action, Obj}`——`Action` ∈ `new|edit|del|settings|reload|restart`，`Obj` 为触发本次 Apply 的请求体（reload/restart 为空）。

> `Reload()` 后 nginx 异步重读配置；若新配置运行期出错（`-t` 已过，极少见），错误出现在 `lastOutput`/`lastExitError`，由状态卡展示。

## 9. 生命周期

**启动**（`app.go` `Start()` 末尾）：`go a.sniService.Bootstrap()`——
1. `getSniSeeded()==false`：若表空 → 插入 3 条播种行（`enable=true`，`remark="migrated from static nginx.conf"`）：

   | ServerName | Target |
   |---|---|
   | `www.bing.com` | `127.0.0.1:35004` |
   | `chat.bing.com` | `127.0.0.1:35005` |
   | `www.microsoft.com` | `127.0.0.1:35001` |

   无论是否插入，`markSniSeeded()`。
2. `Apply("system", "bootstrap")`。任何错误只记日志 + 存入状态，**绝不阻塞面板启动**。

**停止**（`app.go` `Stop()`）：在 `configService.StopCore()` 之前调用 `a.sniService.Shutdown()` = `manager.Stop()`（先断流量再停入站，避免 nginx 把连接转到已关闭的端口）。

**容器退出**：`sui` 是 PID 1（`exec ./sui`），收到 SIGTERM → `Stop()` → nginx 优雅退出 → sui 退出，整体 < 2s（`WaitDelay` 5s 上限）。

**Dockerfile 变更**（最终阶段）：

```dockerfile
RUN set -ex && apk upgrade --no-cache --scripts=no apk-tools && \
    apk add --no-cache --upgrade bash ca-certificates nftables su-exec nginx nginx-mod-stream && \
    addgroup -S -g 10001 sui && \
    adduser -S -u 10001 -G sui -h /app -s /sbin/nologin sui
COPY nginx-main.conf /etc/nginx/nginx.conf
```

- 不拷贝 `nginx.conf`——首次 `Bootstrap()` 生成 `/app/nginx.conf`。
- HEALTHCHECK 维持 `./sui healthcheck`（nginx 挂掉不该让容器被编排系统杀掉；面板状态卡会显示）。
- **权限约束**：nginx 绑定 :443 需要 root（或 `CAP_NET_BIND_SERVICE`）。设置 `SUI_UID` 降权运行时 SNI 功能不可用——nginx 启动失败原因会显示在状态卡；文档注明。

## 10. API

路由组 `sni := g.Group("/sni")`，与 `frp` 组并列，注册在通用路由之前。登录态由现有中间件保证（`checkLogin`）。响应统一 `Msg{Success, Msg, Obj}`。

| 方法 | 路径 | 处理器 | 入参 | `Obj` |
|---|---|---|---|---|
| GET | `/routes` | `GetSniRoutes` | — | `[]SniRoute` |
| GET | `/settings` | `GetSniSettings` | — | `{enabled, listenPort, defaultTarget, proxyProtocol}` |
| GET | `/status` | `GetSniStatus` | — | `Status`（下） |
| GET | `/config` | `GetSniConfig` | — | `{config: string}`（内存渲染，不写盘） |
| POST | `/save` | `SaveSniRoute(c, loginUser)` | `action=new|edit|del`，`data=<json SniRoute>`（del 只需 `id`） | `ApplyResult` |
| POST | `/settings` | `SaveSniSettings(c, loginUser)` | `{enabled, listenPort, defaultTarget, proxyProtocol}` | `ApplyResult` |
| POST | `/reload` | `ReloadSni(c, loginUser)` | — | `ApplyResult` |
| POST | `/restart` | `RestartSni(c, loginUser)` | — | `ApplyResult` |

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

- `SaveSniRoute`：`new`/`edit` 先硬校验（含查重），写 DB，再 `Apply()`；软校验 warnings 进 `ApplyResult.Warnings`。`del` 直接删（不存在返回错误），再 `Apply()`。**`Success=true` 即使 `NginxError` 非空**（DB 已保存；nginx 问题通过 `Obj.nginxError` 呈现）；只有 DB/校验失败才 `Success=false`。
- `SaveSniSettings`：`SetSniSettings` 硬校验并保存，再 `Apply()`；软校验（端口被入站占用）warnings 进结果。
- `ReloadSni`：等价 `Apply()`（总是从 DB 重新渲染 → 写 → `-t` → reload/start）。
- `RestartSni`：`Stop()` 再 `Apply()`；未运行时直接 `Apply()`。
- 不可用时：`/reload`、`/restart` 返回 `Success=false, msg=reason`；`/save`、`/settings` 仍写 DB（`Applied=false`）。
- 审计：写操作记录 `model.Changes{Actor: loginUser, Key:"sni", Action: <action>}`。

## 11. 前端

**页面** `src/views/SniRoutes.vue`（路由 `/sni`，菜单 `pages.sni`，图标 `mdi-swap-horizontal`，插在「TLS 设置」之后）。自包含，不接入全局 `Data()` 轮询；页面自建 `setInterval` 10s 拉 `GET /api/sni/status`，`onUnmounted` 清除。API 调用沿用 `src/plugins/api.ts`（axios baseURL `./`）。

布局（自上而下）：

1. **状态卡** `v-card`
   - 不可用：`v-alert type="warning"` 显示 `unavailableReason` + 文案「可查看配置手动部署」；隐藏重载/重启按钮。
   - 运行中：🟢「运行中 · PID {pid} · 监听 :{listenPort}」。
   - 已停止：⚪「已停止」。
   - 异常退出：🔴 `lastExitError`。
   - 按钮：「重载配置」(`POST /reload`)、「重启」(`POST /restart`)、「查看配置」(dialog 展示 `GET /config`，带复制)、「最近日志」(展开显示 `lastOutput`，等宽字体)。
   - `Success` 但 `nginxError` 非空 → `v-alert type="error"`。
2. **设置** `v-expansion-panel`：启用（switch）、监听端口（number）、默认目标（text，placeholder「留空 = 拒绝未匹配的 SNI」）、PROXY protocol（switch，hint「开启后目标入站需设置 accept_proxy_protocol」）、「保存」→ `POST /settings`。
3. **路由表** `v-data-table`：列 启用(switch，切换即 `action=edit`) / SNI / 目标 / 备注 / 操作(编辑、删除)。表头「添加」→ `modals/SniRoute.vue`；删除前 `v-dialog` 确认。
4. 写操作完成后：有 `warnings` → `v-snackbar` 逐条展示（warning 色，5s）；`nginxError` → error 色 snackbar。

**弹窗** `src/layouts/modals/SniRoute.vue`（仿 `layouts/modals/Tls.vue` 的 modal 模式）：`v-text-field` SNI、目标、备注；`v-switch` 启用；确定时 `POST /save`（`action` 由 `route.id` 是否存在决定）。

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
- 宿主机安装：`SUI_NGINX_CONF=/etc/nginx/conf.d/sni.conf`，需自行保证主配置 include 该文件且已加载 stream 模块。

**明确不做（v1）**
通配符 SNI（`*.bing.com`）；域名目标 + `resolver`；按路由的 PROXY protocol；多个监听端口；一键创建对应入站；nginx 自动重启；ACME/certbot（当前 Dockerfile 已无 certbot，本设计不加回；证书由 NPM 或独立容器负责）；清理 `Dockerfile.backup`/`Dockerfile.dev`/`frontend-src/` 等陈旧文件；修改 `entrypoint.sh`。

## 13. 测试

**Go 单元测试**（沿用现有模式：`gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")))`）

| 文件 | 用例 |
|---|---|
| `service/sni_test.go` | 模板 golden：给定路由+设置，渲染结果与 `testdata/sni.conf.golden` 一致（含 `DefaultTarget` 为空时 `127.0.0.1:0`、PROXY on/off、无路由时只有 default） |
| | 校验表驱动：合法/非法 SNI（空、大写归一、`*`、超长、非法字符、重复）；合法/非法 Target（空 host、域名拒绝、端口 0/65536、IPv6、自环） |
| | 软校验：有/无匹配入站；监听端口被入站占用 |
| | Apply 回滚：临时目录 + 假 `nginx` 脚本（PATH 注入；`-t` 返回 1 并输出 stderr）→ 文件恢复为 prev、`Applied=false`、`NginxError` 含 stderr |
| | Apply 成功：假 `nginx` `-t` 返回 0 → 文件更新、`lastAppliedAt` 更新 |
| | 跳过无效路由：直接改库塞一条非法 Target → Apply 成功且 warnings 含「跳过无效路由」 |
| | CRUD：new/edit/del + 查重 + `Changes` 写入 |
| | 播种：空表 + `sniSeeded=false` → 3 行；再跑不变 |
| `nginx/manager_test.go` | 用一个 trap 信号、打印一行后 sleep 的 shell 脚本当假 nginx：Start 后 `Running=true`、`pid>0`、`LastOutput` 含那行；Reload 返回 nil；Stop 后 `Running=false` 且进程已退出（`syscall.Kill(pid, 0)` 报 ESRCH）；脚本自行 `exit 3` → `lastExitError` 非空 |

**前端**：`npm run build`（`vue-tsc` 类型检查通过）、`npm run lint`。

**集成验证（本地 Docker，步骤与结果记录在 PR 描述）**
1. `docker build` 新 Dockerfile → 镜像内 `nginx -t` 通过、`/etc/nginx/nginx.conf` 为 `nginx-main.conf`。
2. `--network host` 启动；面板添加 `www.bing.com → 127.0.0.1:35004`，创建 Reality 入站（35004，`handshake.server: www.bing.com:443`）。
3. `openssl s_client -connect 127.0.0.1:443 -servername www.bing.com` 拿到 bing 证书链。
4. `-servername www.google.com` → 连接被拒（default 空）。
5. 设置 `defaultTarget=127.0.0.1:8443`（宿主机 NPM）→ google SNI 到达 NPM。
6. `docker stop` → 容器 < 2s 退出；宿主机 `ss -ltnp | grep :443` 为空。
7. 关闭「启用」→ nginx 停止、443 释放。
