# syntax=docker/dockerfile:1.7
#
# ITSM Frontend — multi-stage Next.js build
#
# Stages:
#   deps       — install dependencies (cached)
#   builder    — next build (standalone output)
#   production — minimal runtime server (non-root)
#   runner     — dev server with hot reload (local only)
#
# Optimizations:
#   - Pinned node:22-alpine
#   - Reproducible npm ci install using the committed package-lock.json
#   - production stage runs as the built-in "node" user (no root)
#   - production stage ships ONLY the standalone bundle + static + public
#     (devDependencies never reach the final image)

# ============================================================
# Stage 1: Dependencies
# ============================================================
FROM node:22-alpine AS deps

WORKDIR /app

# Keep the install contract aligned with local development and CI.
ENV NPM_CONFIG_LEGACY_PEER_DEPS=true \
    NPM_CONFIG_REPLACE_REGISTRY_HOST=always

ARG NPM_REGISTRY
RUN npm config set registry ${NPM_REGISTRY:-https://registry.npmjs.org} \
    && npm config set fund false \
    && npm config set audit false

COPY package.json package-lock.json ./

RUN --mount=type=cache,target=/root/.npm \
    npm ci --include=dev --ignore-scripts

# ============================================================
# Stage 2: Build
# ============================================================
FROM node:22-alpine AS builder

WORKDIR /app

ARG ITSM_BACKEND_URL=http://itsm-backend:8090
ARG NEXT_PUBLIC_ENABLE_AI=true
# 允许宿主/CI 通过 --build-arg NODE_OPTIONS 调整 next build 的 Node 堆上限；
# 默认空值，不改变既有构建行为。仅在 builder 阶段生效，不进入生产 runtime。
ARG NODE_OPTIONS=
# NEXT_PUBLIC_* vars are baked at build time by Next.js. Declaring them as ARG
# (and re-exporting them as ENV) is the only way to make them visible to the
# inlined bundle. Default to empty so production traffic routes through nginx
# (browser → nginx:80 → backend:8090) instead of hitting the backend container
# directly. See Fix #5: audit log Docker IP leak.
ARG NEXT_PUBLIC_API_URL=
ARG NEXT_PUBLIC_API_VERSION=v1
ARG NEXT_PUBLIC_API_TIMEOUT=30000
# SaaS demo one-click login. Empty by default => the feature is OFF for the
# open-source build. The SaaS build injects these at build time so no demo
# credential is ever hardcoded in the shipped bundle or committed. The demo account is a
# read-only audit_admin, so exposing its credential in the public JS bundle is
# harmless. See src/lib/demo/demo-login.ts.
ARG NEXT_PUBLIC_DEMO_ENABLED=false
ARG NEXT_PUBLIC_DEMO_USER=
ARG NEXT_PUBLIC_DEMO_PASSWORD=
ARG NEXT_PUBLIC_DEMO_TENANT=default

ENV NODE_ENV=production \
    NEXT_TELEMETRY_DISABLED=1 \
    NODE_OPTIONS=${NODE_OPTIONS} \
    ITSM_BACKEND_URL=${ITSM_BACKEND_URL} \
    NEXT_PUBLIC_ENABLE_AI=${NEXT_PUBLIC_ENABLE_AI} \
    NEXT_PUBLIC_API_URL=${NEXT_PUBLIC_API_URL} \
    NEXT_PUBLIC_API_VERSION=${NEXT_PUBLIC_API_VERSION} \
    NEXT_PUBLIC_API_TIMEOUT=${NEXT_PUBLIC_API_TIMEOUT} \
    NEXT_PUBLIC_DEMO_ENABLED=${NEXT_PUBLIC_DEMO_ENABLED} \
    NEXT_PUBLIC_DEMO_USER=${NEXT_PUBLIC_DEMO_USER} \
    NEXT_PUBLIC_DEMO_PASSWORD=${NEXT_PUBLIC_DEMO_PASSWORD} \
    NEXT_PUBLIC_DEMO_TENANT=${NEXT_PUBLIC_DEMO_TENANT}

COPY --from=deps /app/node_modules ./node_modules
COPY . .

RUN NEXT_DISABLE_TURBOPACK=1 ./node_modules/.bin/next build \
    && test -f .next/standalone/server.js

# ============================================================
# Stage 3a: Production runtime
# ============================================================
FROM node:22-alpine AS production

WORKDIR /app

ENV NODE_ENV=production \
    PORT=3000 \
    HOSTNAME="0.0.0.0" \
    ITSM_BACKEND_URL=http://itsm-backend:8090 \
    NEXT_TELEMETRY_DISABLED=1

# OCI 镜像注解：让「运行中的镜像对应哪次源码提交」可被机器核实。
# 生产验收要求核对「镜像 OCI revision 与源码 SHA 一致」，没有这些 label 时
# 只能靠 tag 里的手工字符串，无法自动比对（镜像 Config.Labels 为 null）。
# GIT_SHA 由构建方显式传入（值必须是产出该镜像的 git commit）。
ARG GIT_SHA=unknown
ARG GIT_REF=unknown
LABEL org.opencontainers.image.title="CloudMesh ITSM Frontend" \
      org.opencontainers.image.source="https://github.com/heidsoft/itsm" \
      org.opencontainers.image.revision="${GIT_SHA}" \
      org.opencontainers.image.version="${GIT_REF}" \
      org.opencontainers.image.licenses="Apache-2.0"

# Standalone bundle embeds only the modules it needs; no node_modules copied.
COPY --from=builder --chown=node:node /app/public ./public
COPY --from=builder --chown=node:node /app/.next/standalone ./
COPY --from=builder --chown=node:node /app/.next/static ./.next/static

# Next writes a small on-disk cache at runtime; make it writable by "node".
RUN mkdir -p .next/cache && chown -R node:node .next

USER node

EXPOSE 3000

CMD ["node", "server.js"]

# ============================================================
# Stage 3b: Development runtime (hot reload)
# ============================================================
FROM node:22-alpine AS runner

WORKDIR /app

# Keep the locked install outside /app, which Compose bind mounts at runtime.
COPY --from=deps /app/node_modules /opt/deps/node_modules
COPY --from=deps /app/package.json /app/package-lock.json /opt/deps/

# Host-mounted source code goes at /app (docker-compose.dev.yml)
COPY . .

ENV NODE_ENV=development \
    PORT=3000 \
    HOSTNAME="0.0.0.0" \
    ITSM_BACKEND_URL=http://host.docker.internal:8090

EXPOSE 3000

RUN cat <<'SH' > /entrypoint-next.sh
#!/bin/sh
set -eu
# Only mark a complete copy as reusable. An interrupted copy must retry.
cd /app
for manifest in package.json package-lock.json; do
  if ! cmp -s "$manifest" "/opt/deps/$manifest"; then
    echo "Dependency manifest changed. Rebuild with make dev-start-docker." >&2
    exit 1
  fi
done
stamp=node_modules/.itsm-deps
fingerprint=$(sha256sum package.json package-lock.json)
if [ ! -f "$stamp" ] || [ "$(cat "$stamp")" != "$fingerprint" ] || [ ! -f node_modules/next/dist/bin/next ]; then
  echo "[entrypoint-next] Preparing development dependencies..." >&2
  mkdir -p node_modules
  rm -f "$stamp"
  cp -a /opt/deps/node_modules/. node_modules/
  printf '%s\n' "$fingerprint" > "$stamp"
fi
export PATH="/app/node_modules/.bin:$PATH"
# NEXT_DEV_TURBOPACK=1 时 dev server 使用 Turbopack：webpack 冷编译在 Docker VM 中
# 极慢（/login 3759 modules 实测 89.5s），Turbopack 可大幅缩短。构建（next build）
# 不受此开关影响（build 走 NEXT_DISABLE_TURBOPACK=1 的独立路径）。
TURBO_FLAG=""
if [ "${NEXT_DEV_TURBOPACK:-0}" = "1" ]; then
  TURBO_FLAG="--turbopack"
  echo "[entrypoint-next] Turbopack enabled for dev server" >&2
fi
exec node node_modules/next/dist/bin/next dev -H 0.0.0.0 $TURBO_FLAG
SH
RUN chmod +x /entrypoint-next.sh
CMD ["/entrypoint-next.sh"]
