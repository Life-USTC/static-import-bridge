# Static Import Bridge

Bridge imports SQLite snapshots from [Static](https://github.com/Life-USTC/static)
into the PostgreSQL database owned by [Server](https://github.com/Life-USTC/server).
One statically linked Go binary runs the webhook, worker, one-shot imports and
host image updater. The webhook and worker run in separate containers with
different credentials. They share a durable SQLite queue. **Run one worker
per queue.**

## How a publication reaches Server

1. The webhook checks a signed notification and stores its delivery ID,
   manifest URL, generation time and SHA-256. HTTP 202 confirms enqueue or an
   identical repeat. A conflicting use of the same ID returns HTTP 409.
2. The worker compares the signed identity with the manifest. A matching
   completed generation can skip the download. Otherwise the worker checks
   both artifact sizes and SHA-256 digests, expands the gzip stream and
   syncs each verified file before atomically publishing it into the cache.
   On supported Linux systems, the worker asks the kernel to start writing
   each complete 32 MiB range early. If that hint is unavailable, the same
   final sync still runs.
3. The importer validates source coverage before applying changes. PostgreSQL
   holds the import advisory lock while the restricted importer checks the
   generation again, reconciles data and writes the revision, group digests
   and audit entries in one transaction. Explicitly unavailable semesters
   retain their previous data. A stale or undated Young observation cannot
   replace a newer one.
4. After commit the worker calls Server's authenticated catalog purge endpoint.
   Server invalidates both the CDN and Workers entrypoint caches. Bridge
   records the receipt against that generation before marking the job complete.
   A failed purge leaves the committed generation available for retry.

On Linux the worker can check the queue as soon as the SQLite write-ahead
log changes. Only a committed, eligible queue entry can start a delivery.
If file notifications are unavailable or missed, the worker still checks
500 ms after each delivery and every five seconds while idle.
It reconciles the configured manifest every five minutes while idle. A
successful signed delivery starts a new interval. A failed signed delivery
keeps the existing deadline. When a failed delivery is the first action at
startup, the initial fallback waits for the usual interval.

A failed delivery retries with backoff for up to five attempts. Each attempt
has a 45-minute deadline. An interrupted transaction rolls back when the
connection closes. On restart the worker recovers running claims.

## Configuration and resource limits

| Process | Required configuration |
| --- | --- |
| `webhook` | `STATIC_IMPORT_WEBHOOK_SECRET` and an allowed publisher host in `STATIC_IMPORT_ALLOWED_HOST` |
| `worker` | Restricted importer `DATABASE_URL`, `STATIC_SNAPSHOT_MANIFEST_URL`, `APP_PUBLIC_ORIGIN` and `EDGE_CACHE_PURGE_SECRET` |
| `load` | Restricted importer and purge settings plus `STATIC_SNAPSHOT_PATH` |
| `load-manifest` | Restricted importer and purge settings plus `STATIC_SNAPSHOT_MANIFEST_URL` |

[Compose](deploy/static-import/compose.yml) supplies the publisher settings
and paths, mounts the queue at `/data` and the worker's cache at `/cache`.
The image runs as UID and GID 1000. The worker gets one CPU and 2500 MiB
with no swap. Its Go heap has a soft limit of 896 MiB by default, leaving
room for SQLite, native allocations and file caching. An explicit
`GOMEMLIMIT` overrides the soft limit.

During an import, course and section profiles each share a temporary
compression dictionary. The database and digests use the original JSON.
When the two section catalogs match one to one, the importer combines
each pair in primary source order before compression. Older schemas,
missing partners, duplicate IDs and conflicting profiles use the full
two-pass comparison and its original conflict rules. That comparison can
reuse conversions from the same scan, but still checks every source row.
After committing a new publication, the worker returns unused heap space
to the operating system before waiting for the next delivery.

The worker reserves space for the incoming SQLite file and compressed copy
within a 2 GiB cache budget. It evicts older snapshots and removes interrupted
writes. On a cold fetch where only the SQLite file fits, the worker expands
directly into a temporary file and verifies both sizes and SHA-256 digests
before publishing the SQLite file. A retry can reuse the verified SQLite file
or an existing compressed copy. An interrupted stream before publication
must download again. Existing active cache entries take precedence over the
budget. One-shot imports leave other generations in place.

A long-running worker keeps a bounded set of reference rows and digests from
its last commit. SQLite table fingerprints, source scope and database state
must agree before reuse. After restart or whenever the page inventory is
unavailable the importer can rebuild the plan. For study plans it retains
only two counts and a digest. The worker verifies each published row count
and rechecks the digest under the import lock before skipping those documents.

For a complete Young snapshot the worker retains the validated activity count,
source clock, generation and table digests. It can skip mapping activities only
when every Young table and fetch receipt still matches, the source clock is
identical and the locked database still has that generation and clock.
Missing history tables, partial snapshots or a competing import restore full
validation. The cache never retains activity details or raw observations.

When every section has an unambiguous official profile, the importer binds
up to 250 sections and their documents by column. It resolves returned IDs
by school ID and looks up the batch when unchanged rows were skipped.
Partial or conflicting profile sets still use independent reconciliation.

The worker reconciles schedules in batches of up to 500 sections. It inserts
up to 1,000 new slots at a time, then uses their returned IDs to write up
to 1,500 teacher links per insert. Existing slots keep their IDs and have
their complete teacher lists checked for additions, updates and removals.
The fresh-target check runs in the same locked transaction as the writes.
A partially populated target always uses reconciliation.

## Local validation

Use Go 1.26, a C compiler and CGO for SQLite. The release enables SQLite's
`dbstat` virtual table. A normal local build also works without it.

```sh
go mod verify
go vet ./...
go test -race -count=1 ./cmd/... ./internal/...
CGO_CFLAGS="-O2 -g -DSQLITE_ENABLE_DBSTAT_VTAB" go build -o ./static-import-bridge ./cmd/static-import-bridge
```

The Go database tests skip without a disposable PostgreSQL instance. For the
complete suite, provision a fresh database with the migrations and grants in
[server-contract.env](server-contract.env) following the
[database contract workflow](.github/workflows/database-contract.yml). Set
`BRIDGE_TEST_DATABASE_URL` to its `life_ustc_importer` connection and
`BRIDGE_TEST_OWNER_DATABASE_URL` to the fixture owner. Use a new database for
each run. Owner access is confined to test setup and verification.
The production binary only reads `DATABASE_URL`.

For a local rehearsal, use a disposable database and invoke
`STATIC_LOADER_DRY_RUN=true ./static-import-bridge load` with the settings
above. Dry runs roll back and skip cache invalidation. Only the one-shot
commands accept `ALLOW_SKIPPING_POST_IMPORT_CACHE_PURGE=true` for a local
test without purge credentials. They print a JSON report and can also write
it to `STATIC_LOADER_STATS_FILE`.

## Review possible room changes

Save each publication's manifest and SQLite archive before it is replaced.
Expand each archive into a separate local SQLite file and keep the files
unchanged during the review. Provide one JW section ID.

```sh
static-import-bridge review-rooms -section 101 \
  -before before/life-ustc-static.sqlite -before-manifest before/snapshot-manifest.json \
  -after after/life-ustc-static.sqlite -after-manifest after/snapshot-manifest.json
```

The command reads the files and prints JSON. It verifies the raw SQLite sizes,
hashes, generations and completeness evidence. The review uses local files
alone. It needs no connection to Server or account credentials.

- `compared` gives the room candidates in the earlier-to-later direction.
  Review their group, date, time and room IDs against the school timetable.
  Ambiguous and other differences have separate counts. A one-sided slot
  contributes to other differences.
- `unchanged` means the verified, mapped section schedules match. `replay`
  means both inputs have the same verified snapshot.
- `skipped` means the inputs provide insufficient comparable coverage.
  The report includes coverage for each publication, including unavailable,
  retained and missing sections.

An apparent room change requires one dated slot on each side of the full
non-room key, matching fields and teacher participation, and two known rooms
in the semester. An explicit custom place takes precedence over the room.
The comparison uses JW room IDs. Review room-directory name and code changes
separately. Use the school timetable to confirm the underlying change.

## Cross-repository checks

| Check | What it verifies |
| --- | --- |
| Static | Collection, partial-source retention, SQLite completeness, manifest and signed publication |
| [Bridge database contract](.github/workflows/database-contract.yml) | Go race tests, restricted writes and the real CLI against Server fixtures, grants, public serializers and concurrent subscriptions |
| [Release pipeline](.github/workflows/static-import.yml) | Packaged updater, Compose and units, plus the exact release binary against a separate fresh PostgreSQL database with the production roles |
| Server | Schema migrations, application behavior and both cache layers behind the purge endpoint |

The [Go pipeline driver](tests/integration/pipeline_test.go) runs read-only
inside the candidate image under the worker's CPU, memory and swap limits.
It compares [synthetic source facts](tests/fixtures/static-loader-source.json)
with the SQLite projection and the committed rows, interrupts a transaction,
retries a failed purge and verifies later generations and replay. Keep source
fixtures independent of the production mappers. Test paths in
[acceptance criteria](contract/specs) are relative to `contract/`.

Server owns migrations, schema and roles. CI uses Bun and Node for Server's
migration tools and application test harness. The released image contains
neither toolchain. Pull requests use the pinned Server schema, section reader
and response schemas together. The daily database job and the manual
**Test against Server main** option use these files from Server main.
`SERVER_TEST_HARNESS_REF` keeps the older Vitest fixtures available.
Update the schema pin after a compatible Server migration is deployed.
Preserve a rollback window for the previous writer. For a new snapshot
format, release a reader compatible with both formats before switching Static.

## Following a publication

The production worker reconciles the [latest GitHub Release manifest](https://github.com/Life-USTC/static/releases/latest/download/manifest.json)
between signed notifications. Existing installations can still have the retired
`https://static.life-ustc.tiankaima.dev/snapshot-manifest.json` URL in Compose
because the image updater keeps that file. The worker maps that exact URL to
the latest Release for periodic reconciliation. Update the installed Compose
setting to match the bundled file and check for an `unchanged` or `committed`
worker log entry when the queue is idle.

Look up the publisher's delivery ID in the `deliveries` table in
`queue.sqlite`. The webhook's `/healthz` reports queue counts. Worker logs
give a redacted failure category and reconciliation outcome. If the manifest
has advanced, the older delivery may fail while a newer delivery or periodic
reconciliation imports the current publication.

The queue retains the latest failure category in `last_error`.
`manifest_identity_mismatch` means the published manifest differs from the
signed delivery's SHA-256 or generation before the worker downloads the
artifact or starts a database transaction. `stale_publication` means the
database already holds a newer generation. Other recognized pre-commit
failures use `deadline_exceeded`, `import_lease_busy` or
`incompatible_publication`. Use the process logs for the timing of earlier
attempts. Existing `import_failed` entries and unclassified errors remain
generic.

Compare the generation and raw SHA-256 in the queue row's `report_json`
with the `global` row of Server's `StaticImportState`. The outcome
`committed` means the worker wrote the generation. An `unchanged` outcome
means it found that generation already applied. After a database confirmation,
a cache acknowledgment error sets `last_error` to `cache_acknowledgment_failed`
and retains `report_json`. The status still follows the normal retry and
failure rules. A later failure can leave the earlier database report in place.

Use `status='succeeded'` for a completed queue delivery. To verify cache
invalidation for the applied generation, check a matching `purge:catalog:`
receipt against the global row's update time. An interrupted purge can be
retried safely.

## Release and rollback

A push to `main` runs the database contract and release pipeline. CI pushes
the tested image to `ghcr.io/life-ustc/static-import-bridge` under its commit
SHA. It moves the `main` tag only if the tested commit is still current. The
host updater pulls every five minutes, preserves the existing queue and cache
volumes, and removes unused Bridge images after a healthy update. It retains
images referenced by containers or tagged for other repositories.

For a first installation or a change to Compose, the host updater or systemd
units, keep a backup of the active configuration and record the last healthy
image SHA. Stop the update timer, let any ongoing update and import finish,
then stop the service using its installed units. The installer extracts the
new Compose file, units and updater from the same image. It preserves existing
credential files. Supply `STATIC_IMPORT_IMAGE` to install a pinned release.

```sh
sudo sh deploy/static-import/install.sh
# Configure webhook.env and importer.env before starting a new installation.
sudo systemctl start static-import.service
curl --fail http://127.0.0.1:8787/healthz
sudo docker compose -f /etc/life-ustc-static-import/compose.yml logs --tail=50 worker
```

After checking one publication and its cache receipt, start
`static-import-update.timer`. The timer updates container images only.

To roll back a container release, set
`STATIC_IMPORT_IMAGE=ghcr.io/life-ustc/static-import-bridge:<known-good-sha>`
in `/etc/life-ustc-static-import/image.env` and start
`static-import-update.service`. Use a compatible writer with the same
transform revision. The previous Bun release at `cf21b3e` also uses revision
11 and the same queue schema. Keep the queue, cache and database state
intact. Check recovery, generation and cache receipt before removing the
pin to resume tracking `main`. If host files changed, restore their matching
backup as part of rollback.
