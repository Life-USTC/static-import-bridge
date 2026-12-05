import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { gzipSync } from "node:zlib";
import { Pool } from "pg";

// CI supplies a migrated database with the real restricted importer role.
// Exercise the shipped worker, manifest verification, transaction and durable
// queue together. Fast protocol/claim/cancellation tests live in Go.
test.skipIf(!process.env.IMPORTER_DATABASE_URL)(
  "worker imports a published snapshot and consumes its durable delivery",
  async () => {
    const root = await mkdtemp(join(tmpdir(), "bridge-pipeline-"));
    let worker: ReturnType<typeof Bun.spawn> | undefined;
    let server: ReturnType<typeof Bun.serve> | undefined;
    let queue: Database | undefined;
    const pool = new Pool({ connectionString: process.env.OWNER_DATABASE_URL });
    try {
      const snapshotPath = join(root, "snapshot.sqlite");
      const snapshot = new Database(snapshotPath, { create: true });
      snapshot.exec(await readFile(new URL("fixtures/static-loader-snapshot.sql", import.meta.url), "utf8"));
      snapshot.close();
      const raw = await readFile(snapshotPath);
      const compressed = gzipSync(raw);
      const digest = (data: Buffer) => createHash("sha256").update(data).digest("hex");
      const generatedAt = "2026-01-01T00:00:00Z";
      const manifest = {
        manifestVersion: 1,
        snapshotSchemaVersion: "6",
        generatedAt,
        health: "complete",
        sourceAvailability: { unavailableCurriculumSemesterJwIds: [], unavailableExamSemesterJwIds: [] },
        snapshot: { sha256: digest(raw), size: raw.length },
        compressedSnapshot: { url: "snapshot.sqlite.gz", sha256: digest(compressed), size: compressed.length },
      };
      let purges = 0;
      server = Bun.serve({
        hostname: "127.0.0.1", port: 0,
        fetch(request) {
          if (new URL(request.url).pathname === "/_internal/edge-cache/purge") {
            if (request.method !== "POST" || request.headers.get("X-Edge-Cache-Purge-Secret") !== "fixture") {
              return new Response(null, { status: 403 });
            }
            purges++;
            return Response.json({ purged: ["catalog"] });
          }
          return new URL(request.url).pathname === "/snapshot-manifest.json"
            ? Response.json(manifest) : new Response(compressed);
        },
      });
      const manifestURL = new URL("snapshot-manifest.json", server.url).href;
      // The original Python table is deliberately retained to verify rollout.
      queue = new Database(join(root, "queue.sqlite"), { create: true });
      queue.exec(`CREATE TABLE deliveries (
        id TEXT PRIMARY KEY, manifest_url TEXT NOT NULL, snapshot_sha256 TEXT NOT NULL,
        generated_at TEXT NOT NULL, status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
        next_attempt_at REAL NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
        report_json TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL, updated_at REAL NOT NULL
      )`);
      const id = "pipeline-delivery-123456789";
      queue.query(`INSERT INTO deliveries (id,manifest_url,snapshot_sha256,generated_at,status,created_at,updated_at)
        VALUES (?,?,?,?,'pending',1,1)`).run(id, manifestURL, digest(raw), generatedAt);
      worker = Bun.spawn(["static-import-bridge", "worker"], {
        env: {
          ...process.env,
          DATABASE_URL: process.env.IMPORTER_DATABASE_URL!,
          STATIC_IMPORT_QUEUE_DIR: root,
          STATIC_SNAPSHOT_CACHE_DIR: join(root, "cache"),
          STATIC_SNAPSHOT_MANIFEST_URL: manifestURL,
          APP_PUBLIC_ORIGIN: server.url.origin,
          EDGE_CACHE_PURGE_SECRET: "fixture",
        },
        stdout: "inherit", stderr: "inherit",
      });
      async function completed(deliveryId: string) {
        const deadline = Date.now() + 60_000;
        let row: { status: string; attempts: number; report_json: string; last_error: string } | null = null;
        while (Date.now() < deadline) {
          row = queue!.query("SELECT status,attempts,report_json,last_error FROM deliveries WHERE id=?").get(deliveryId) as typeof row;
          if (row?.status === "succeeded" || row?.last_error || worker!.exitCode !== null) break;
          await Bun.sleep(100);
        }
        expect(row?.last_error).toBe("");
        expect(row?.status).toBe("succeeded");
        expect(row?.attempts).toBe(1);
        const report = JSON.parse(row!.report_json);
        expect(report.snapshot.sha256).toBe(digest(raw));
        return report;
      }
      expect((await completed(id)).outcome).toBe("committed");
      const replayId = "pipeline-replay-123456789";
      queue.query(`INSERT INTO deliveries (id,manifest_url,snapshot_sha256,generated_at,status,created_at,updated_at)
        VALUES (?,?,?,?,'pending',2,2)`).run(replayId, manifestURL, digest(raw), generatedAt);
      expect((await completed(replayId)).outcome).toBe("unchanged");
      expect(purges).toBe(1);
      const result = await pool.query(`SELECT section.code, course."nameCn", semester.code AS semester
        FROM "Section" section JOIN "Course" course ON course.id=section."courseId"
        JOIN "Semester" semester ON semester.id=section."semesterId" WHERE section."jwId"=101`);
      expect(result.rows).toEqual([{ code: "FIXTURE.01", nameCn: "Fixture course", semester: "202501" }]);
    } finally {
      worker?.kill("SIGTERM");
      if (worker) await worker.exited;
      server?.stop(true);
      queue?.close();
      await pool.end();
      await rm(root, { recursive: true, force: true });
    }
  },
  70_000,
);
