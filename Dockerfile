# syntax=docker/dockerfile:1
ARG NODE_IMAGE=node:24.20.0-bookworm-slim@sha256:ba849c60be29959425b8734d57b8b4b7d56f98edd9504c9af091d5281095a71e
FROM ${NODE_IMAGE} AS build
WORKDIR /app
RUN sed -i 's|deb.debian.org|mirrors.cloud.tencent.com|g' /etc/apt/sources.list /etc/apt/sources.list.d/*.sources /etc/apt/sources.list.d/*.list 2>/dev/null; \
    apt-get update && apt-get install -y --no-install-recommends python3 make g++ ca-certificates && rm -rf /var/lib/apt/lists/*
COPY package.json package-lock.json tsconfig.json ./
COPY apps/admin/package.json ./apps/admin/package.json
COPY apps/site/package.json ./apps/site/package.json
COPY apps/server/package.json ./apps/server/package.json
COPY packages/contracts/package.json ./packages/contracts/package.json
COPY packages/render/package.json ./packages/render/package.json
COPY packages/publisher/package.json ./packages/publisher/package.json
COPY packages/theme-sdk/package.json ./packages/theme-sdk/package.json
COPY packages/theme-tools/package.json ./packages/theme-tools/package.json
# tsx, Astro, Pagefind and renderer tooling are needed by the running publishing worker.
RUN npm ci --include=dev --no-audit --no-fund --registry=https://mirrors.cloud.tencent.com/npm/
COPY apps/admin/src ./apps/admin/src
COPY apps/admin/index.html apps/admin/tsconfig.json apps/admin/vite.config.ts ./apps/admin/
COPY apps/site/src ./apps/site/src
COPY apps/site/public ./apps/site/public
COPY apps/site/scripts ./apps/site/scripts
COPY apps/site/astro.config.mjs apps/site/tsconfig.json ./apps/site/
COPY apps/server/src ./apps/server/src
COPY packages/contracts/src ./packages/contracts/src
COPY packages/render/src ./packages/render/src
COPY packages/publisher/src ./packages/publisher/src
COPY packages/theme-sdk ./packages/theme-sdk
COPY packages/theme-tools ./packages/theme-tools
COPY themes ./themes
# The runtime tools set is an explicit allowlist, not a partial copy. Audited
# 2026-09-27: theme-runner-entry.ts is what runtimeDigest() and the theme build
# profiles hash, theme-runner.ts and manage/import-halo/recover-account.ts are
# what the backup archiver preserves and the operator commands in
# docs/operations.md invoke. None of them imports another tools/ file, and
# nothing else under tools/ is reachable from apps/server at runtime, so a full
# `COPY tools/` would only add installer, migration, preflight and release
# tooling (and tools/preflight's own node_modules) to a production image.
COPY tools/theme-runner-entry.ts tools/theme-runner.ts ./tools/
COPY Dockerfile.theme-builder ./Dockerfile.theme-builder
COPY tools/manage.ts tools/import-halo.ts tools/recover-account.ts ./tools/
RUN npm run build -w @sedge/admin

FROM ${NODE_IMAGE} AS runtime
ENV NODE_ENV=production HOST=0.0.0.0 PORT=3000 SEDGE_DB=/data/blog.sqlite SEDGE_DATA_DIR=/data SEDGE_ADMIN_DIR=/app/apps/admin/dist
WORKDIR /app
RUN sed -i 's|deb.debian.org|mirrors.cloud.tencent.com|g' /etc/apt/sources.list /etc/apt/sources.list.d/*.sources /etc/apt/sources.list.d/*.list 2>/dev/null; \
    apt-get update && apt-get install -y --no-install-recommends ffmpeg clamav util-linux ca-certificates && rm -rf /var/lib/apt/lists/*
ENV SEDGE_ASSET_FFPROBE=/usr/bin/ffprobe SEDGE_ASSET_CLAMSCAN=/usr/bin/clamscan SEDGE_ASSET_SCAN_DATABASE=/var/lib/clamav
COPY --from=build /app /app
# The runtime UID/GID is stated numerically so it cannot drift from the explicit
# `user: '1000:1000'` in compose.yaml; the numeric ids are the node account.
RUN mkdir -p /data /storage-secrets && chown 1000:1000 /data /storage-secrets
USER 1000:1000
EXPOSE 3000
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["node", "-e", "fetch('http://127.0.0.1:3000/health',{signal:AbortSignal.timeout(4000)}).then(r=>{if(!r.ok)process.exit(1)}).catch(()=>process.exit(1))"]
CMD ["node", "--import", "tsx", "apps/server/src/index.ts"]
