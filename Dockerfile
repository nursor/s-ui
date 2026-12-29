FROM --platform=$BUILDPLATFORM node:26-alpine AS front-builder
WORKDIR /app
COPY frontend/ ./
RUN npm ci && npm run build

FROM golang:1.27-alpine AS backend-builder
WORKDIR /app
ARG TARGETARCH
ARG TARGETVARIANT
ENV CGO_ENABLED=1
ENV CGO_CFLAGS="-D_LARGEFILE64_SOURCE"
ENV GOARCH=$TARGETARCH

RUN apk upgrade --no-cache --scripts=no apk-tools && \
    apk add --no-cache \
    gcc \
    musl-dev \
    libc-dev \
    make \
    git \
    wget \
    unzip \
    bash \
    curl

ENV CC=gcc

# Modules in their own layer, so a source-only change keeps them cached.
COPY go.mod go.sum ./
RUN go mod download

# libcronet ships inside the cronet-go lib module pinned in go.mod, so
# copy it out of the module cache: the library is exactly the go.mod
# version and go.sum has already verified it. (It used to be fetched
# from releases/latest with no verification at all.)
RUN CRONET_DIR=$(go list -m -f '{{.Dir}}' github.com/sagernet/cronet-go/lib/linux_${TARGETARCH}) && \
    cp "$CRONET_DIR/libcronet.so" ./libcronet.so && \
    chmod 755 ./libcronet.so

COPY . .
COPY --from=front-builder /app/dist/ /app/web/html/

RUN if [ "$TARGETARCH" = "arm" ]; then export GOARM=7; [ "$TARGETVARIANT" = "v6" ] && export GOARM=6; fi; \
    . ./build-tags.sh && \
    TAGS=$(tags_for docker) && \
    LDFLAGS=$(ldflags_for docker) && \
    go build -ldflags="$LDFLAGS" -tags "$TAGS" -o sui main.go

FROM alpine:3
LABEL org.opencontainers.image.authors="alireza7@gmail.com"
ENV TZ=Asia/Tehran
WORKDIR /app
# nginx's pid and log dirs: sui owns them so the master it runs can write
# them unprivileged (entrypoint.sh hands them over for other SUI_UIDs).
# /var/lib/nginx ships 0750 nginx:nginx, but nginx opens its compiled-in
# default error log there before reading the config, and as any other user
# that alert would be the first line on the panel's status card. Traverse
# is enough: Alpine's /var/lib/nginx/logs symlinks into /var/log/nginx,
# which this RUN hands to sui.
RUN set -ex && apk upgrade --no-cache --scripts=no apk-tools && \
    apk add --no-cache --upgrade bash ca-certificates nftables su-exec nginx nginx-mod-stream && \
    addgroup -S -g 10001 sui && \
    adduser -S -u 10001 -G sui -h /app -s /sbin/nologin sui && \
    mkdir -p /run/nginx /var/log/nginx && \
    chown sui:sui /run/nginx /var/log/nginx && \
    chmod o+x /var/lib/nginx
COPY --from=backend-builder /app/sui /app/libcronet.so /app/
COPY entrypoint.sh /app/
# nginx is the panel's: sui renders /app/nginx.conf from the SNI route table
# and runs the master as a child process (nginx/manager.go). The placeholder
# only has to parse until the first apply overwrites it.
COPY nginx-main.conf /etc/nginx/nginx.conf
COPY nginx.conf /app/nginx.conf

# Asks the binary, which reads the port the operator actually configured. A
# check with the port written in here goes red the moment they change it in the
# panel, and an orchestrator then kills a container that was working.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["./sui", "healthcheck"]

# The container still starts as root by default: a TUN inbound needs
# CAP_NET_ADMIN in the process's permitted set, and a panel port below 1024
# needs CAP_NET_BIND_SERVICE. Flipping the default would break both, silently,
# on every existing deployment. Set SUI_UID (and optionally SUI_GID) to have
# entrypoint.sh hand over to an unprivileged user instead -- see entrypoint.sh.
ENTRYPOINT [ "./entrypoint.sh" ]
