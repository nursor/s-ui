# Nginx Stream模块安装指南 (Alpine Linux)

> **用 s-ui Docker 镜像的直接看下面的「面板托管」一节**：镜像已内置 nginx，由面板拉起、热重载和停止，不再需要单独的 nginx 容器，也不用进容器改配置。本节其余内容留给宿主机安装 nginx 的人。

## 问题
Alpine Linux默认的nginx包不包含stream模块，导致出现错误：
```
nginx: [emerg] unknown directive "stream" in /etc/nginx/nginx.conf:10
```

## 解决方案

### 方案1: 使用Docker运行nginx（推荐）⭐

这是最简单可靠的方法，官方nginx镜像已包含stream模块：

```bash
# 运行nginx容器
docker run -d \
  --name nginx \
  --restart=unless-stopped \
  -p 443:443 \
  -v /path/to/nginx.conf:/etc/nginx/nginx.conf:ro \
  nginx:alpine

# 测试配置
docker exec nginx nginx -t

# 重载配置
docker exec nginx nginx -s reload
```

### 方案2: 在Alpine系统上安装nginx-mod-stream

```bash
# 更新包索引
apk update

# 安装nginx和stream模块
apk add nginx nginx-mod-stream

# 如果nginx-mod-stream不可用，尝试从edge仓库安装
apk add nginx nginx-mod-stream --repository=http://dl-cdn.alpinelinux.org/alpine/edge/main

# 在主配置文件中加载stream模块
# 编辑 /etc/nginx/nginx.conf，在文件开头添加：
# load_module /usr/lib/nginx/modules/ngx_stream_module.so;
```

### 方案3: 从源码编译nginx

如果以上方法都不可用，可以从源码编译：

```bash
# 安装编译依赖
apk add --no-cache \
    gcc \
    make \
    musl-dev \
    pcre-dev \
    zlib-dev \
    openssl-dev \
    linux-headers

# 下载nginx源码
cd /tmp
NGINX_VERSION=1.25.3
wget http://nginx.org/download/nginx-${NGINX_VERSION}.tar.gz
tar -xzf nginx-${NGINX_VERSION}.tar.gz
cd nginx-${NGINX_VERSION}

# 配置编译（包含stream模块）
./configure \
    --prefix=/etc/nginx \
    --sbin-path=/usr/sbin/nginx \
    --modules-path=/usr/lib/nginx/modules \
    --conf-path=/etc/nginx/nginx.conf \
    --error-log-path=/var/log/nginx/error.log \
    --http-log-path=/var/log/nginx/access.log \
    --pid-path=/var/run/nginx.pid \
    --lock-path=/var/run/nginx.lock \
    --http-client-body-temp-path=/var/cache/nginx/client_temp \
    --http-proxy-temp-path=/var/cache/nginx/proxy_temp \
    --http-fastcgi-temp-path=/var/cache/nginx/fastcgi_temp \
    --http-uwsgi-temp-path=/var/cache/nginx/uwsgi_temp \
    --http-scgi-temp-path=/var/cache/nginx/scgi_temp \
    --with-perl_modules_path=/usr/lib/perl5/vendor_perl \
    --user=nginx \
    --group=nginx \
    --with-compat \
    --with-file-aio \
    --with-threads \
    --with-http_addition_module \
    --with-http_auth_request_module \
    --with-http_dav_module \
    --with-http_flv_module \
    --with-http_gunzip_module \
    --with-http_gzip_static_module \
    --with-http_mp4_module \
    --with-http_random_index_module \
    --with-http_realip_module \
    --with-http_secure_link_module \
    --with-http_slice_module \
    --with-http_ssl_module \
    --with-http_stub_status_module \
    --with-http_sub_module \
    --with-http_v2_module \
    --with-mail \
    --with-mail_ssl_module \
    --with-stream \
    --with-stream_ssl_module \
    --with-stream_ssl_preread_module \
    --with-stream_realip_module \
    --with-stream_geoip_module \
    --with-stream_geoip_module=dynamic

# 编译和安装
make
make install

# 创建nginx用户
addgroup -g 101 -S nginx 2>/dev/null || true
adduser -S -D -H -u 101 -h /var/cache/nginx -s /sbin/nologin -G nginx -g nginx nginx 2>/dev/null || true
```

## 验证安装

安装完成后，验证nginx是否支持stream模块：

```bash
# 检查nginx版本和编译选项
nginx -V 2>&1 | grep -i stream

# 应该看到类似输出：
# --with-stream
# --with-stream_ssl_preread_module
```

## 面板托管（s-ui 镜像内置 nginx）⭐⭐

s-ui 镜像里的 nginx（`nginx` + `nginx-mod-stream`）**由面板自己管理**：

- 路由表在面板菜单 **「SNI 路由」** 页：每条路由是 `server name → host:port`，另有监听端口、默认目标、PROXY protocol 开关。
- 每次保存：面板重新渲染 `/app/nginx.conf` → `nginx -t` 校验 → 失败就回滚文件并把 nginx 的报错显示在页面上 → 成功就对 nginx **热重载**（SIGHUP，不断连接；nginx 没在运行时则直接启动）。启动 nginx 之前、以及把监听端口**改成别的端口**再热重载之前，面板都会先探测那个端口——被别的进程占着就不启动/不重载，页面直接提示 `listen port <端口> is taken by another process: …`，nginx 继续用原来的端口跑（`nginx -t` 容忍被占的端口，不探的话 nginx 会静默保留旧配置）。
- 页面顶部的状态卡显示 nginx 是否在运行、pid；nginx 异常退出会变红，点「重启」即可。「查看配置」显示当前渲染结果，「日志」显示当前 nginx 进程的最近输出（重启后从新进程的输出开始）。
- 升级前写在 `nginx.conf` 里的三条路由（`www.bing.com` → `127.0.0.1:35004`、`chat.bing.com` → `127.0.0.1:35005`、`www.microsoft.com` → `127.0.0.1:35001`）在**首次启动时自动迁移**进路由表；之后 `/app/nginx.conf` 由面板接管，手改会被覆盖。
- 升级到这版镜像后的首次启动：面板会把上面三条路由写进路由表，并在 443 上拉起 nginx（`sniEnabled=true`、`sniListenPort=443` 是默认值）。用 `--network host` 且宿主机上已有 nginx 占着 443 时，面板在启动 nginx 前会先探测监听端口，发现被占就**不启动**：状态卡显示「已停止」、面板日志里有 `sni: configuration not applied: listen port 443 is taken by another process: …`，面板本身照常运行；之后在页面上保存或点「重启」会直接提示 `listen port 443 is taken by another process: …`（不会先提示已应用、再变红）——改掉监听端口，或只保留一个 nginx。

### 宿主机安装（不用 Docker 镜像）

面板在 `PATH` 里找 `nginx`，并管理它渲染的那一个文件；其余由你配好：

1. 发行版自带的 nginx 服务必须停掉并禁用（`systemctl disable --now nginx`，或系统的等价命令）：面板自己以子进程方式运行 nginx（`nginx -g "daemon off;"`，读的是主配置 `include` 进来的那个文件，即下面的 `SUI_NGINX_CONF`）。否则两个 master 会读同一份 include：谁先绑到 443 谁赢——面板会先探测端口，发现被占就不启动自己的 nginx，状态卡显示「已停止」，面板日志与页面提示都是 `listen port 443 is taken by another process: …`；而且系统那个 nginx 永远收不到面板的 SIGHUP。
2. 安装带 stream 模块的 nginx（见上文方案 2 / 方案 3），确认主配置**顶层**有 `load_module /usr/lib/nginx/modules/ngx_stream_module.so;`。
3. 设环境变量 `SUI_NGINX_CONF` 指向一个**发行版不会自动 include** 的文件，例如 `/etc/nginx/s-ui/sni.conf`：
   ```bash
   mkdir -p /etc/nginx/s-ui
   # systemd 部署：systemctl edit s-ui，写入
   # [Service]
   # Environment="SUI_NGINX_CONF=/etc/nginx/s-ui/sni.conf"
   ```
4. 在主配置**顶层**（`http {}` 之外）手动 include 它：
   ```nginx
   include /etc/nginx/s-ui/sni.conf;
   ```

**不要**放进 `/etc/nginx/conf.d/`：Debian/Ubuntu 把 `conf.d/*.conf` include 在 `http {}` 里面，`stream` 块放在那里会让 `nginx -t` 报 `"stream" directive is not allowed here`，整台 nginx 起不来。

两种配错的表现：
- 主配置没加载 stream 模块 → 页面保存时报 `unknown directive "stream"`（来自 `nginx -t`），配置自动回滚，nginx 继续用旧配置跑。
- 主配置没有 include 这个文件 → `nginx -t` 通过、状态卡显示运行中，但 443 没人监听——面板发现不了，只能靠这段说明。

### 已知限制

- 用 `SUI_UID`（或 `docker run -u 10001`）让面板降权运行时，nginx 子进程也是这个用户：镜像已把 `/app`、`/run/nginx`、`/var/log/nginx` 交给它，`nginx -t` 和启动都正常。Docker 默认把 `net.ipv4.ip_unprivileged_port_start` 设成 0，容器里绑 443 没问题；但在没有这个 sysctl 的环境（Kubernetes 默认的 pod、以非 root 用户直接跑在宿主机上），非 root 用户绑不了 1024 以下的端口：`nginx -t` 就报 `bind() to 0.0.0.0:443 failed (13: Permission denied)`——面板启动时配置回滚、nginx 不启动、状态卡显示「已停止」、原因在面板日志；页面上保存时同样回滚并直接提示这行错误。补救：把监听端口改到 1024 以上再由外层转发；或让非 root 用户能绑低端口——宿主机上 `setcap 'cap_net_bind_service=+ep' /usr/sbin/nginx`，容器里设置 `net.ipv4.ip_unprivileged_port_start=0`（Kubernetes 用 Pod 的 `securityContext.sysctls`）。`docker run -u <其他 uid>` 不行：入口脚本只在容器以 root 运行时整理目录属主，数据库目录也会写不了。
- 没有 nginx 的镜像 / 主机：状态卡显示「nginx 不可用」，路由表仍可编辑，「查看配置」可用来手动部署。
- v1 不支持：通配符 SNI、域名形式的目标（只认 `IP:port`）、按路由的 PROXY protocol、多个监听端口。
- 没有匹配任何路由的 SNI 会被拒绝（默认目标留空时转给 `127.0.0.1:0`）：日志里的 error 级 `connect() failed (111: Connection refused) while connecting to upstream`（访问日志记 500）就是这次拒绝，不是故障。配置出错时的 `[emerg]` 在 `/var/log/nginx/error.log` 里还会多一份带时间戳的副本，可以忽略。

## 配置nginx

本节是手动维护 nginx 的旧流程；用面板托管（镜像内置或宿主机安装，见上文「面板托管」）时不要按这里启动 systemd 的 nginx——面板自己以子进程运行它。

1. 确保主配置文件 `/etc/nginx/nginx.conf` 包含stream模块加载（如果需要）：
```nginx
load_module /usr/lib/nginx/modules/ngx_stream_module.so;

events {
    worker_connections 1024;
}

# 包含你的stream配置
include /path/to/nginx.conf;  # 或者直接在这里添加stream块
```

2. 测试配置：
```bash
nginx -t
```

3. 启动/重载nginx：
```bash
# 启动
nginx

# 或使用systemd
systemctl start nginx
systemctl enable nginx

# 重载配置（不中断服务）
nginx -s reload
# 或
systemctl reload nginx
```

## 快速检查脚本

运行以下命令检查当前nginx是否支持stream：

```bash
nginx -V 2>&1 | grep -q "stream" && echo "✓ nginx支持stream模块" || echo "✗ nginx不支持stream模块"
```

