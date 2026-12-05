FROM golang:1.26.10-alpine AS runtime-build
RUN apk add --no-cache gcc musl-dev
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go test -race ./... \
    && go build -trimpath -ldflags='-s -w -linkmode external -extldflags "-static"' \
       -o /out/static-import-bridge ./cmd/static-import-bridge

FROM oven/bun:1.4.4-debian AS build
WORKDIR /app
COPY package.json bun.lock ./
RUN --mount=type=cache,target=/var/cache/bun,sharing=locked \
    bun install --frozen-lockfile --production --cache-dir=/var/cache/bun
COPY --from=server-contract /prisma/schema.prisma ./prisma/schema.prisma
RUN bunx prisma generate --schema prisma/schema.prisma --generator toolClient

FROM oven/bun:1.4.4-debian
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY package.json ./
COPY --from=build /app/node_modules ./node_modules
COPY --from=build /app/src/generated ./src/generated
ENV PATH="/app/bin:${PATH}"
COPY deploy/bin /app/bin
COPY src/runtime ./src/runtime
COPY src/static-loader ./src/static-loader
COPY --from=server-contract /src/features/young/server/young-organizer-normalization.ts ./src/features/young/server/young-organizer-normalization.ts
COPY --from=server-contract /src/lib/catalog-edge-cache-tag.ts ./src/lib/catalog-edge-cache-tag.ts
COPY --from=server-contract /src/lib/cloudflare/public-ssr-cache-purge-contract.ts ./src/lib/cloudflare/public-ssr-cache-purge-contract.ts
COPY --from=server-contract /src/lib/db/section-lifecycle-lock.ts ./src/lib/db/section-lifecycle-lock.ts
COPY --from=server-contract /src/lib/db/node-pg-pool-config.ts ./src/lib/db/node-pg-pool-config.ts
COPY --from=runtime-build /out/static-import-bridge /usr/local/bin/static-import-bridge
RUN mkdir -p /data /cache && chown -R bun:bun /data /cache
ENV STATIC_IMPORT_QUEUE_DIR=/data \
    STATIC_SNAPSHOT_CACHE_DIR=/cache \
    STATIC_LOADER_DRY_RUN=false
COPY deploy/static-import/compose.yml deploy/static-import/*.service deploy/static-import/*.timer /usr/share/static-import/
USER bun
CMD ["static-import-bridge", "worker"]
