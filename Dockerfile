# 使用完整镜像名，允许 Podman 直接复用本机镜像，无需额外的构建上下文。
ARG NODE_IMAGE=docker.io/library/node:24-bookworm-slim
ARG GO_IMAGE=docker.io/library/golang:1.26.1-bookworm
FROM ${NODE_IMAGE} AS frontend-build
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
# 子路径部署：默认根路径；经地址后缀（如 /rulehub/）发布时由构建参数注入。
ARG RULEHUB_BASE=/
ENV RULEHUB_BASE=${RULEHUB_BASE}
RUN npm run build

FROM ${GO_IMAGE} AS go-build
WORKDIR /src
# 可经 --build-arg 覆盖以适配内网/镜像源
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
COPY go.mod go.sum ./
RUN go mod download
# 加工的 sql 步骤内嵌 DuckDB（cgo，静态链接 DuckDB 库），运行时需要 libstdc++。
COPY docs/ ./docs/
COPY cmd/ ./cmd/
COPY internal/ ./internal/
ARG RULEHUB_ENABLE_TEST_LOGIN=0
RUN case "$RULEHUB_ENABLE_TEST_LOGIN" in \
        0) set -- ;; \
        1) set -- -tags rulehub_testlogin ;; \
        *) echo 'RULEHUB_ENABLE_TEST_LOGIN must be 0 or 1' >&2; exit 1 ;; \
    esac \
    && CGO_ENABLED=1 go build -trimpath "$@" -o /out/rulehub ./cmd/rulehub

FROM docker.io/library/debian:12.14-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl libstdc++6 \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 1000 rulehub \
    && useradd --uid 1000 --gid rulehub --home-dir /var/lib/rulehub --no-create-home --shell /usr/sbin/nologin rulehub \
    && install -d -m 0700 -o rulehub -g rulehub /var/lib/rulehub
COPY --from=go-build /out/rulehub /usr/local/bin/rulehub
COPY --from=frontend-build /src/frontend/dist /opt/rulehub/frontend
ENV RULEHUB_FRONTEND_DIST=/opt/rulehub/frontend
USER rulehub
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/rulehub"]
