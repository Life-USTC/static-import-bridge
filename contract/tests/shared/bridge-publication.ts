import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { promisify } from "node:util";
import { staticImporterConnection } from "./static-importer-connection";

const run = promisify(execFile);

export async function importPublication(
  databaseName: string,
  generatedAt: Date,
  configure?: (snapshot: DatabaseSync) => void,
) {
  const binary = process.env.BRIDGE_TEST_WORKER_PATH;
  const fixture = process.env.BRIDGE_TEST_SNAPSHOT_SQL;
  if (!binary || !fixture) throw new Error("Missing Bridge contract fixture");
  const dir = await mkdtemp(join(tmpdir(), "bridge-contract-"));
  try {
    const path = join(dir, "snapshot.sqlite");
    const snapshot = new DatabaseSync(path);
    try {
      snapshot.exec(await readFile(fixture, "utf8"));
      snapshot
        .prepare("UPDATE metadata SET value=? WHERE key='generated_at'")
        .run(generatedAt.toISOString());
      configure?.(snapshot);
    } finally {
      snapshot.close();
    }
    // This is an isolated Server fixture. The child has no owner, application
    // or external service credentials. Cache verification runs in TestWorker.
    const { stdout } = await run(binary, ["load"], {
      timeout: 20_000,
      env: {
        STATIC_SNAPSHOT_PATH: path,
        DATABASE_URL: staticImporterConnection(databaseName),
        ALLOW_SKIPPING_POST_IMPORT_CACHE_PURGE: "true",
      },
    });
    const report = JSON.parse(stdout) as {
      outcome: string;
      sourceAvailability: Record<string, number[]>;
      snapshot: { sha256: string };
      reconciliation: {
        sectionPresence: Record<string, unknown>;
        officialProfiles?: Record<string, number>;
      };
    };
    const expected = createHash("sha256")
      .update(await readFile(path))
      .digest("hex");
    if (report.snapshot.sha256 !== expected)
      throw new Error("Worker reported a different snapshot");
    return report;
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

export type SchoolActivity = Record<string, string | number | string[] | null>;

export function importActivities(
  database: string,
  published: Date,
  records: SchoolActivity[],
  observed: Date | null = published,
  names: { sourceId: string; name: string; observedAt: Date }[] = [],
) {
  return importPublication(database, published, (snapshot) => {
    const active = "young_mobile_item_enrolment_list_result_records";
    const ended = "young_mobile_item_end_list_result_records";
    const fields = [...new Set(["id", ...records.flatMap(Object.keys)])];
    if (fields.some((field) => !/^[a-zA-Z_][a-zA-Z0-9_]*$/.test(field))) {
      throw new Error("Unexpected fixture field");
    }
    snapshot.exec(`
      INSERT INTO metadata VALUES('young_events_mode','full');
      CREATE TABLE ${active}(store_id INTEGER, ${fields.map((f) => `"${f}"`).join(",")});
      CREATE TABLE ${ended}(id TEXT);
    `);
    if (observed) {
      snapshot
        .prepare("INSERT INTO metadata VALUES('young_events_synced_at', ?)")
        .run(observed.toISOString());
    }
    if (names.length) {
      snapshot.exec(
        "CREATE TABLE young_referenced_organization_names(id, title, fetch_id)",
      );
      const receipt = snapshot.prepare(
        "INSERT INTO upstream_fetches VALUES(?, 'young_referenced_organization_names', ?, 1)",
      );
      const insert = snapshot.prepare(
        "INSERT INTO young_referenced_organization_names VALUES(?, ?, ?)",
      );
      names.forEach(({ sourceId, name, observedAt }, index) => {
        // Node binds a JS number as REAL in the untyped archive columns.
        const fetchId = BigInt(100 + index);
        const context = new URLSearchParams({
          observed_at: observedAt.toISOString(),
          response_sha256: "a".repeat(64),
        });
        receipt.run(fetchId, context.toString());
        insert.run(sourceId, name, fetchId);
      });
    }
    const insert = snapshot.prepare(
      `INSERT INTO ${active} VALUES(?,${fields.map(() => "?").join(",")})`,
    );
    records.forEach((row, index) => {
      const store = index + 1;
      const values = fields.map((field) => {
        const value = row[field];
        if (!Array.isArray(value)) return value ?? null;
        if (value.length === 0) return "";
        const child = active + "_" + field;
        snapshot.exec(
          `CREATE TABLE IF NOT EXISTS ${child}(parent_store_id INTEGER, position INTEGER, value TEXT)`,
        );
        const append = snapshot.prepare(`INSERT INTO ${child} VALUES(?,?,?)`);
        value.forEach((member, position) => {
          append.run(store, position, member);
        });
        return null;
      });
      insert.run(store, ...values);
    });
  });
}
