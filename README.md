# Static Import Bridge

Imports the SQLite snapshots published by [Life-USTC/static](https://github.com/Life-USTC/static) into the PostgreSQL database used by [Life-USTC/server](https://github.com/Life-USTC/server).

On `jp-2`, the webhook verifies signed publication notifications and queues them. The worker fetches and verifies the manifest and snapshot, writes through the restricted importer role, and reconciles the current manifest periodically.

The Go executable owns the HTTP webhook, durable SQLite queue, worker lifecycle and image updater. Queue access uses GORM's official SQLite driver; existing queue files are opened without rewriting their schema. Only the worker recovers interrupted deliveries, and deployments must run one worker per queue. Import logs stream immediately, and stopping the worker kills its entire import process group so PostgreSQL can roll back unfinished transactions.

The TypeScript/Bun importer remains the data-plane implementation during the Go migration. Run `go test -race ./...` for queue, signed-delivery, cancellation and image-retention invariants. The image build also runs these tests; CI then exercises the real importer against restricted PostgreSQL grants.

Server owns the PostgreSQL schema, migrations and roles. [server-contract.env](server-contract.env) pins the Server revision used to generate the importer client and test against the real schema and grants. Update the pin when a Server change affects the import contract. CI builds the image, imports a demo SQLite database, and queries PostgreSQL to verify the committed result.

The importer runs Bun in its low-memory mode, releases cached row graphs between phases, and retains large official-profile JSON documents in compressed form until they are read for merging, hashing or writing. This preserves the original JSON text and import digests while reducing the memory needed for full snapshots.

The worker is limited to 2500 MiB of memory with no swap, matching the full-snapshot validation environment. Extra swap can otherwise retain discarded import allocations and cause sustained host-wide paging on small machines.

## Testing and releasing across repositories

| Change | Where it is exercised | Evidence |
| --- | --- | --- |
| Collection, partial-source retention and assembly | Static | Offline collectors, SQLite completeness, manifest and signed notification tests |
| Mapping, generation checks and durable queue | Bridge | Go race tests and offline Bun cases against the image |
| SQLite to PostgreSQL and cache acknowledgement | Bridge | Run that image against the pinned Server migrations and restricted grants; assert committed data, replay and an HTTP purge receipt |
| Server schema or grant changes | Server | Run the pinned released Bridge image against the candidate Server schema and verify imported rows; Server owns the actual cache endpoint and its tests |
| Host packaging | Bridge | Extract Compose and units from the tested image and resolve both services against the candidate image |

For a schema addition, first verify the released importer against the candidate
Server migrations and deploy the compatible schema. Then advance
`server-contract.env` in Bridge, release the importer, and update Server's
compatibility image pin. A breaking change needs a compatibility window that
allows the previous importer to run during deployment and rollback. For a new
snapshot format, deploy a reader compatible with both generations before
switching the Static publisher. After rollout, follow one delivery through the
queue, database and cache receipt below.

## Following a publication

Use the publisher run's delivery ID to find the row in the queue volume's
`queue.sqlite` (table `deliveries`). HTTP 202 acknowledges durable enqueue.
The worker checks the signed SHA and generation against the manifest before
opening a database transaction. A mismatch retries with backoff up to five
attempts. If Pages has moved on, the newer delivery or periodic reconciliation
imports the current manifest. The old delivery can finish as failed.

A successful delivery records the raw SHA, generation and outcome in
`report_json`. `committed` wrote the generation; `unchanged` found it already
applied. In production both require successful cache invalidation or an existing
purge receipt. If the database committed but the purge failed, retrying the
generation completes invalidation. Compare the raw SHA to the Server database's
`StaticImportState` row with ID `global`. The webhook's `/healthz` shows queue
counts; use worker logs for the failure reason and reconciliation results.

## Image releases and jp-2 deployment

A push to `main` runs the same closed-loop test as a pull request, then pushes the tested image to `ghcr.io/life-ustc/static-import-bridge` under its commit SHA and the `main` tag. The first GHCR publication is private by default. Set the package to public before the initial pull on jp-2 so the host can pull it without a registry credential.

On jp-2, pull the image before the handoff. Keep a backup of the active systemd units and the current image for rollback. Stop `static-import-update.timer`, let any running update and import finish, then stop `static-import.service` using the old units. From the new Bridge checkout, install and start the replacement units. The installer extracts Compose, systemd units and the statically linked host updater from the same pulled image. An explicit image pin is persisted for both systemd services. Run the installer again for changes to these host files; the periodic updater replaces container images only. For releases predating bundled deployment files use their matching installer; no Go or Python installation is required on the host. For a pinned installation, pass `STATIC_IMPORT_IMAGE` to the installer as well.

```sh
sudo docker pull ghcr.io/life-ustc/static-import-bridge:main
# After stopping the old timer and service:
sudo sh deploy/static-import/install.sh
sudo systemctl start static-import.service
curl --fail http://127.0.0.1:8787/healthz
sudo docker compose -f /etc/life-ustc-static-import/compose.yml logs --tail=50 worker
```

Confirm the worker reconciles the current manifest and processes a publication, then start `static-import-update.timer`. The timer pulls every five minutes. Compose replaces containers when their image changes and preserves the existing queue and snapshot cache. The existing PostgreSQL network and env files are used for both the initial handoff and subsequent updates.

After a healthy update, the host updater removes older unused local images with the Bridge source label. It retains the deployed image, images referenced by running or stopped containers, and images tagged for other repositories. Each successful update checks for old images, including when the deployed version has stayed the same. Commit-SHA tags in GHCR provide rollback releases.

During the initial handoff, restore the backed-up units and image if the new service fails. After the handoff, pin a known-good release by setting `STATIC_IMPORT_IMAGE=ghcr.io/life-ustc/static-import-bridge:<sha>` in `/etc/life-ustc-static-import/image.env` and running `sudo systemctl start static-import-update.service`. Remove the pin to resume tracking `main`.
