FROM golang:1.26.10-alpine AS build
RUN apk add --no-cache ca-certificates gcc musl-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY tests/fixtures ./tests/fixtures
ENV CGO_ENABLED=1 \
    CGO_CFLAGS="-O2 -g -DSQLITE_ENABLE_DBSTAT_VTAB" \
    GOFLAGS="-mod=readonly -tags=netgo,osusergo,sqlite_omit_load_extension"
# The same binary is extracted for host updates and run in the two containers.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go test ./... \
    && go build -trimpath -ldflags="-s -w -linkmode=external -extldflags=-static" \
       -o /out/static-import-bridge ./cmd/static-import-bridge \
    && mkdir -p /data /cache

# The pipeline driver runs against the exact release binary under the same
# container limits. Only CI extracts this stage and mounts it read-only.
FROM build AS test-build
COPY tests/integration ./tests/integration
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go test -c -trimpath -ldflags="-s -w -linkmode=external -extldflags=-static" \
      -o /out/pipeline.test ./tests/integration

FROM scratch AS pipeline
COPY --from=test-build /out/pipeline.test /integration/pipeline.test
COPY tests/fixtures /fixtures

FROM scratch AS release
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/static-import-bridge /usr/local/bin/static-import-bridge
COPY --from=build --chown=1000:1000 /data /data
COPY --from=build --chown=1000:1000 /cache /cache
COPY deploy/static-import/compose.yml deploy/static-import/*.service deploy/static-import/*.timer /usr/share/static-import/
ENV PATH=/usr/local/bin \
    GOMAXPROCS=1 \
    STATIC_IMPORT_QUEUE_DIR=/data \
    STATIC_SNAPSHOT_CACHE_DIR=/cache \
    STATIC_LOADER_DRY_RUN=false
USER 1000:1000
CMD ["static-import-bridge", "worker"]
