# ontoagents/backend —— 主平台（含前端静态托管）
# 构建上下文=仓库根（go.work 工作区 + 共享 pkg + web 前端源码）：
#   docker build -f services/backend/Dockerfile -t ontoagents/backend .
# stage1: 前端构建（npmmirror 镜像见 web/.npmrc）
FROM node:20-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json web/.npmrc ./
# postinstall 钩子（prepare-vendor，d91a2a5c 起）在 npm ci 即执行——scripts 目录须先于依赖安装进上下文
COPY web/scripts/ ./scripts/
RUN npm ci
COPY web/ ./
# 跨界单源：web 以 ?raw 编译期内联仓库根 seeds/ 的内容资产（REQ-505/109/590）——
# 解析路径在 /web 之外（/seeds/...），须一并拷入构建上下文
COPY seeds/ /seeds/
RUN npm run build

# stage2: 后端编译（modernc.org/sqlite 纯 Go，CGO_ENABLED=0）
FROM golang:1.25-alpine AS build
ARG GOPROXY=https://mirrors.aliyun.com/goproxy/,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.work go.work.sum ./
COPY pkg/ ./pkg/
COPY services/backend/ ./backend/
COPY services/ontology-service/ ./ontology-service/
COPY services/runtime-manager/ ./runtime-manager/
# go.work 注册了桌面启动器模块（deploy/macos/launcher、deploy/windows/*，REQ-321/324 起）——
# workspace 解析需这些 go.mod 在 /src/deploy/ 就位，缺了 go build 直接报 cannot load module
COPY deploy/ ./deploy/
RUN cd backend && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/backend ./cmd/backend

# stage3: 运行时
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=build /out/backend ./backend
COPY --from=web /web/dist ./web/dist
# REQ-534/M341：镜像默认回环（compose/helm 编排显式 ADDR 覆盖）。REQ-556/M363 顺修：行内注移独立行——\ 后同行注释不构成续行，docker build 解析报错（107 号 §7.2 实测）
ENV ADDR=127.0.0.1:8080 \
    WEB_DIST=/app/web/dist \
    DB_PATH=/app/data/platform.db \
    SECRET_KEY_FILE=/app/data/.secret \
    FILES_ROOT=/app/data/projects
VOLUME ["/app/data"]
EXPOSE 8080
ENTRYPOINT ["/app/backend"]
