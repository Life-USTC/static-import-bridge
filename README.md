# Static Import Bridge

Imports the SQLite snapshots published by [Life-USTC/static](https://github.com/Life-USTC/static) into the PostgreSQL database used by [Life-USTC/server](https://github.com/Life-USTC/server).

On `jp-2`, the webhook verifies signed publication notifications and queues them. The worker fetches and verifies the manifest and snapshot, writes through the restricted importer role, and reconciles the current manifest periodically.

Server owns the PostgreSQL schema, migrations and roles. [server-contract.env](server-contract.env) pins the Server revision used to generate the importer client and test against the real schema and grants. Update the pin when a Server change affects the import contract. CI builds the image, imports a demo SQLite database, and queries PostgreSQL to verify the committed result.

## Move the existing service on jp-2

Clone this repository alongside the current importer checkout. From the new checkout, build a candidate without replacing the serving image.

```sh
STATIC_IMPORT_IMAGE=life-ustc-static-import:bridge-candidate \
  docker compose --env-file server-contract.env -f deploy/static-import/compose.yml build worker
```

On `jp-2`, stop `static-import-update.timer` and let any active update and import finish. Record the running image ID and keep the old checkout. Stop `static-import.service` before installing the units from the new checkout.

```sh
sudo sh deploy/static-import/install.sh
docker tag life-ustc-static-import:bridge-candidate life-ustc-static-import:local
sudo systemctl start static-import.service
curl --fail http://127.0.0.1:8787/healthz
docker compose --env-file server-contract.env -f deploy/static-import/compose.yml logs --tail=50 worker
```

Confirm the worker reconciles the current manifest and processes a publication before restarting `static-import-update.timer`. The Compose project name keeps the existing queue and snapshot cache, and the service uses the existing env files and PostgreSQL network. If the handoff fails, stop the new service, install the units from the old checkout, restore the previous image tag and start the old service. Keep the volumes throughout the handoff.
