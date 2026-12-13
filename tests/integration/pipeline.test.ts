import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { gzipSync } from "node:zlib";
import { Pool } from "pg";
import source from "../fixtures/static-loader-source.json";
import { checkImportedFacts, checkSnapshotFacts } from "./source-facts";

// CI supplies a migrated database with the real restricted importer role.
// Exercise the shipped worker, manifest verification, transaction and durable
// queue together, including recovery when a transaction or its cache purge is interrupted.
test("worker imports a published snapshot and consumes its durable delivery", async () => {
  const root = await mkdtemp(join(tmpdir(), "bridge-pipeline-"));
  let worker: ReturnType<typeof Bun.spawn> | undefined;
  let server: ReturnType<typeof Bun.serve> | undefined;
  let queue: Database | undefined;
  const pool = new Pool({ connectionString: process.env.OWNER_DATABASE_URL });
  try {
    const snapshotPath = join(root, "snapshot.sqlite");
    const snapshot = new Database(snapshotPath, { create: true });
    const sourceTime = new Date(Date.now() - 60 * 60 * 1000);
    const expiredTime = new Date(Date.now() - 31 * 24 * 60 * 60 * 1000);
    const endpoint = "https://young.ustc.edu.cn/login/wisdom-group-learning-bg";
    snapshot.exec(
      await readFile(
        new URL("../fixtures/static-loader-snapshot.sql", import.meta.url),
        "utf8",
      ),
    );
    snapshot.exec(`
      INSERT INTO metadata VALUES('young_events_mode','full');
      INSERT INTO metadata VALUES('young_events_synced_at','${sourceTime.toISOString()}');
      ALTER TABLE upstream_fetches ADD COLUMN url TEXT;
      ALTER TABLE upstream_fetches ADD COLUMN fetched_at TEXT;
      INSERT INTO upstream_fetches (id, source, ok, url, fetched_at) VALUES
        (5,'young_mobile_item_enrolment_list',1,'${endpoint}/mobile/item/enrolmentList?pageNo=1','${sourceTime.toISOString()}'),
        (6,'young_mobile_item_end_list',1,'${endpoint}/mobile/item/endList?pageNo=1','${sourceTime.toISOString()}'),
        (7,'young_student_series_items',1,'${endpoint}/item/scItem/selectSignChirdItem?pid=fixture-young','${sourceTime.toISOString()}'),
        (8,'young_student_title_history',1,'${endpoint}/mobile/item/endList?itemName=%25','${sourceTime.toISOString()}'),
        (9,'young_student_series_items',1,'${endpoint}/item/scItem/selectSignChirdItem?pid=fixture-young','${expiredTime.toISOString()}');
      CREATE TABLE young_mobile_item_enrolment_list_result_records
        (store_id INTEGER, fetch_id INTEGER, id TEXT, itemLimitNum TEXT, module TEXT, module_dictText TEXT);
      CREATE TABLE young_mobile_item_end_list_result_records
        (store_id INTEGER, fetch_id INTEGER, id TEXT, module TEXT, module_dictText TEXT);
      CREATE TABLE young_event_payloads (fetch_id INTEGER, young_id TEXT, payload_json TEXT);
      INSERT INTO young_mobile_item_enrolment_list_result_records VALUES(1,5,'fixture-young','8','d','德');
      INSERT INTO young_mobile_item_end_list_result_records VALUES(2,6,'fixture-young','l','劳');
      INSERT INTO young_event_payloads VALUES(5,'fixture-young',
        '{"id":"fixture-young","module":"d","module_dictText":"德","canSubmitWork":false,"itemLimitNum":8,"nested":{"values":[]},"bigIdentifier":1296303965593841666}'),
        (6,'fixture-young','{"id":"fixture-young","module":"l","module_dictText":"劳","itemName":"From ended list"}');
      CREATE TABLE young_student_series_items
        (parent_id TEXT, young_id TEXT, payload_json TEXT, observed_at TEXT, fetch_id INTEGER);
      INSERT INTO young_student_series_items VALUES
        ('fixture-young','fixture-expired','{"id":"fixture-expired","pid":"fixture-young"}','${expiredTime.toISOString()}',9);
      INSERT INTO jw_ws_schedule_table_datum_result_scheduleList
        VALUES(42,401,101,701,301,301,'Fixture teacher','2025-09-08',1,945,945,2,0);
      CREATE TABLE young_student_title_history (young_id TEXT, payload_json TEXT, fetch_id INTEGER);
      INSERT INTO young_student_title_history VALUES('fixture-title-history',
        '{"id":"fixture-title-history","itemName":"Title search only","itemStatus":34,"applyStatus":28,"module":"z"}',8);
    `);
    snapshot
      .query("INSERT INTO young_student_series_items VALUES(?,?,?,?,7)")
      .run(
        source.session.pid,
        source.session.id,
        JSON.stringify(source.session),
        sourceTime.toISOString(),
      );
    checkSnapshotFacts(snapshot);
    // Exercise real mapped rows and change their values on each generation.
    snapshot.exec(`UPDATE metadata SET value='10000' WHERE key='jw_schedule_chunk_size';
        CREATE TEMP TABLE seq AS WITH RECURSIVE numbers(n) AS
        (VALUES(1000) UNION ALL SELECT n+1 FROM numbers WHERE n<8999) SELECT n FROM numbers;
        INSERT INTO catalog_teach_lesson_list_for_teach SELECT n,n,401,'S'||n,2,32 FROM seq;
        INSERT INTO catalog_teach_lesson_list_for_teach_course SELECT n,n,'C'||n,printf('%08192d',n) FROM seq;
        INSERT INTO jw_ws_schedule_table_datum_result_lessonList SELECT n,n,401,27,32,20,30 FROM seq;`);
    snapshot.close();
    const digest = (data: Buffer) =>
      createHash("sha256").update(data).digest("hex");
    async function generation(day: number) {
      const generatedAt = new Date(
        sourceTime.getTime() + day * 1000,
      ).toISOString();
      const db = new Database(snapshotPath);
      db.query("UPDATE metadata SET value=? WHERE key='generated_at'").run(
        generatedAt,
      );
      db.query(
        "UPDATE catalog_teach_lesson_list_for_teach SET credits=? WHERE id>=1000",
      ).run(day);
      db.close();
      const raw = await readFile(snapshotPath);
      const compressed = gzipSync(raw);
      return {
        compressed,
        manifest: {
          manifestVersion: 1,
          snapshotSchemaVersion: "6",
          generatedAt,
          health: "complete",
          sourceAvailability: {
            unavailableCurriculumSemesterJwIds: [],
            unavailableExamSemesterJwIds: [],
          },
          snapshot: { sha256: digest(raw), size: raw.length },
          compressedSnapshot: {
            url: "snapshot.sqlite.gz",
            sha256: digest(compressed),
            size: compressed.length,
          },
        },
      };
    }
    let { compressed, manifest } = await generation(1);
    let rejectPurge = true;
    let purges = 0;
    server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        if (new URL(request.url).pathname === "/_internal/edge-cache/purge") {
          if (
            request.method !== "POST" ||
            request.headers.get("X-Edge-Cache-Purge-Secret") !== "fixture"
          ) {
            return new Response(null, { status: 403 });
          }
          if (rejectPurge) return new Response(null, { status: 503 });
          purges++;
          return Response.json({ purged: ["catalog"] });
        }
        return new URL(request.url).pathname === "/snapshot-manifest.json"
          ? Response.json(manifest)
          : new Response(compressed);
      },
    });
    const fixtureOrigin = server.url.origin;
    const manifestURL = new URL("snapshot-manifest.json", fixtureOrigin).href;
    // The original Python table is deliberately retained to verify rollout.
    queue = new Database(join(root, "queue.sqlite"), { create: true });
    queue.exec(`CREATE TABLE deliveries (
        id TEXT PRIMARY KEY, manifest_url TEXT NOT NULL, snapshot_sha256 TEXT NOT NULL,
        generated_at TEXT NOT NULL, status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
        next_attempt_at REAL NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
        report_json TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL, updated_at REAL NOT NULL
      )`);
    const id = "pipeline-delivery-123456789";
    const insertDelivery = queue.query(
      `INSERT INTO deliveries (id,manifest_url,snapshot_sha256,generated_at,status,created_at,updated_at)
       VALUES (?,?,?,?,'pending',1,1)`,
    );
    function enqueue(id: string) {
      insertDelivery.run(
        id,
        manifestURL,
        manifest.snapshot.sha256,
        manifest.generatedAt,
      );
    }
    enqueue(id);
    const blocker = await pool.connect();
    await blocker.query("BEGIN");
    await blocker.query('LOCK TABLE "Section" IN ACCESS EXCLUSIVE MODE');
    const startWorker = () =>
      Bun.spawn(["static-import-bridge", "worker"], {
        env: {
          ...process.env,
          DATABASE_URL: process.env.IMPORTER_DATABASE_URL!,
          STATIC_IMPORT_QUEUE_DIR: root,
          STATIC_SNAPSHOT_CACHE_DIR: join(root, "cache"),
          STATIC_SNAPSHOT_MANIFEST_URL: manifestURL,
          APP_PUBLIC_ORIGIN: fixtureOrigin,
          EDGE_CACHE_PURGE_SECRET: "fixture",
        },
        stdout: "inherit",
        stderr: "inherit",
      });
    worker = startWorker();
    try {
      const deadline = Date.now() + 120000;
      for (;;) {
        const wait = await pool.query(
          "SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND usename='life_ustc_importer' AND wait_event_type='Lock'",
        );
        if (wait.rowCount) break;
        if (Date.now() > deadline || worker.exitCode !== null)
          throw Error("worker did not reach locked transaction");
        await Bun.sleep(100);
      }
      // A second writer cannot acquire the lease while this transaction
      // waits for Section. The retry below must acquire it after rollback.
      await expect(
        pool.query(
          'INSERT INTO "StaticImportLease" (id) VALUES (1) ON CONFLICT DO NOTHING',
        ),
      ).rejects.toMatchObject({ code: "55P03" });
      worker.kill("SIGKILL");
      await worker.exited;
    } finally {
      await blocker.query("ROLLBACK");
      blocker.release();
    }
    expect(
      (await pool.query('SELECT count(*)::int AS n FROM "Course"')).rows[0].n,
    ).toBe(0);
    worker = startWorker();
    const deadline = Date.now() + 120000;
    while (
      !queue
        .query(
          "SELECT 1 FROM deliveries WHERE id=? AND last_error='import_failed'",
        )
        .get(id)
    ) {
      if (Date.now() > deadline || worker.exitCode !== null)
        throw Error("missing failed purge");
      await Bun.sleep(100);
    }
    expect(
      (
        await pool.query(
          'SELECT "snapshotSha256" FROM "StaticImportState" WHERE id=$1',
          ["global"],
        )
      ).rows[0].snapshotSha256,
    ).toBe(manifest.snapshot.sha256);
    rejectPurge = false;
    queue.query("UPDATE deliveries SET next_attempt_at=0 WHERE id=?").run(id);
    const readDelivery = queue.query<
      {
        status: string;
        attempts: number;
        report_json: string;
        last_error: string;
      },
      [string]
    >(
      "SELECT status,attempts,report_json,last_error FROM deliveries WHERE id=?",
    );
    async function completed(deliveryId: string, attempts = 1) {
      const deadline = Date.now() + 120_000;
      let row = readDelivery.get(deliveryId);
      while (
        row?.status !== "succeeded" &&
        worker?.exitCode === null &&
        Date.now() < deadline
      ) {
        await Bun.sleep(100);
        row = readDelivery.get(deliveryId);
      }
      if (!row) throw new Error(`Missing delivery ${deliveryId}`);
      expect(row.last_error).toBe("");
      expect(row.status).toBe("succeeded");
      expect(row.attempts).toBe(attempts);
      const report = JSON.parse(row.report_json);
      expect(report.snapshot.sha256).toBe(manifest.snapshot.sha256);
      return report;
    }
    expect((await completed(id, 3)).outcome).toBe("unchanged");
    await checkImportedFacts(pool);
    const readScheduleLinks = () =>
      pool.query(`
        SELECT s.id, s.periods, p."B" AS teacher, p.periods AS participation
        FROM "Schedule" s LEFT JOIN "_ScheduleTeachers" p ON p."A"=s.id
        ORDER BY s.date
      `);
    const original = (await readScheduleLinks()).rows;
    expect(original.map((row) => row.participation)).toEqual(
      source.schedules.map((row) => row.periods),
    );
    // A changed semester must correct both values without replacing the schedule.
    await pool.query('UPDATE "Schedule" SET periods=99 WHERE id=$1', [
      original[0].id,
    ]);
    await pool.query('UPDATE "_ScheduleTeachers" SET periods=99 WHERE "A"=$1', [
      original[0].id,
    ]);
    // Seed a stale slot in a later batch whose other sections have no
    // schedules. The next import must remove it and preserve the active IDs.
    const stale = await pool.query(`
      WITH extra AS (
        INSERT INTO "ScheduleGroup" ("jwId", no, "limitCount", "stdCount", "actualPeriods", "isDefault", "sectionId")
        SELECT 99999, 1, 30, 20, 32, true, id FROM "Section" WHERE "jwId"=8999
        RETURNING id, "sectionId"
      )
      INSERT INTO "Schedule" (periods, weekday, "startTime", "endTime", "weekIndex",
                              "startUnit", "endUnit", "sectionId", "scheduleGroupId")
      SELECT 2, 1, 750, 925, 1, 1, 2, "sectionId", id FROM extra
    `);
    expect(stale.rowCount).toBe(1);
    for (const day of [2, 3, 4]) {
      ({ compressed, manifest } = await generation(day));
      const id = "pipeline-generation-" + day;
      enqueue(id);
      expect((await completed(id)).outcome).toBe("committed");
      expect((await readScheduleLinks()).rows).toEqual(original);
      const status = await readFile("/proc/" + worker.pid + "/status", "utf8");
      const peakKiB = Number(/^VmHWM:\s+(\d+)/m.exec(status)?.[1]);
      const rssKiB = Number(/^VmRSS:\s+(\d+)/m.exec(status)?.[1]);
      console.log(
        "generation",
        day,
        "snapshot bytes",
        manifest.snapshot.size,
        "worker RSS KiB",
        rssKiB,
        "worker peak KiB",
        peakKiB,
      );
      expect(peakKiB).toBeGreaterThan(0);
      expect(peakKiB).toBeLessThan(2500 * 1024);
    }
    expect(purges).toBe(4);
    await checkImportedFacts(pool);
    const rawEvent = await pool.query(`
      SELECT "isActive", "limitNum", "rawJson"->'canSubmitWork' AS "canSubmitWork",
             "moduleCode", module, "rawJson"->>'module_dictText' AS "rawModuleLabel",
             "rawJson"->'itemLimitNum' AS "rawLimit",
             "rawJson"->'nested' AS nested,
             "rawJson"->>'bigIdentifier' AS "bigIdentifier"
      FROM "YoungEvent" WHERE "youngId"='fixture-young'
    `);
    expect(rawEvent.rows).toEqual([
      {
        isActive: true,
        moduleCode: "d",
        module: "德育",
        rawModuleLabel: "德",
        limitNum: 8,
        canSubmitWork: false,
        rawLimit: 8,
        nested: { values: [] },
        bigIdentifier: "1296303965593841666",
      },
    ]);
    const titleHistory = await pool.query(`
      SELECT name, "isActive", "moduleCode", module FROM "YoungEvent"
      WHERE "youngId"='fixture-title-history'
    `);
    expect(titleHistory.rows).toEqual([
      {
        name: "Title search only",
        isActive: false,
        moduleCode: "z",
        module: "智育",
      },
    ]);
    const readObservations = () =>
      pool.query(`
      SELECT observation.source, event."youngId", observation."sourceEndpoint",
             observation."observedAt", observation.payload->>'bigIdentifier' AS "bigIdentifier",
             observation.payload->>'module' AS "sourceModule"
      FROM "YoungEventObservation" observation JOIN "YoungEvent" event ON event.id=observation."eventId"
      ORDER BY observation.source
    `);
    const observations = [
      {
        source: "active",
        youngId: "fixture-young",
        sourceEndpoint: `${endpoint}/mobile/item/enrolmentList`,
        observedAt: sourceTime,
        bigIdentifier: "1296303965593841666",
        sourceModule: "d",
      },
      {
        source: "ended",
        sourceModule: "l",
        youngId: "fixture-young",
        sourceEndpoint: `${endpoint}/mobile/item/endList`,
        observedAt: sourceTime,
        bigIdentifier: null,
      },
      {
        source: "series",
        sourceModule: source.session.module,
        youngId: "fixture-session",
        sourceEndpoint: `${endpoint}/item/scItem/selectSignChirdItem`,
        observedAt: sourceTime,
        bigIdentifier: null,
      },
      {
        source: "title-search",
        sourceModule: "z",
        youngId: "fixture-title-history",
        sourceEndpoint: `${endpoint}/mobile/item/endList`,
        observedAt: sourceTime,
        bigIdentifier: null,
      },
    ];
    expect((await readObservations()).rows).toEqual(observations);

    // Replay the last publication with revision 10 state and a newer source row.
    const newer = new Date(sourceTime.getTime() + 1000);
    await pool.query(
      "DELETE FROM \"YoungEventObservation\" WHERE source <> 'active'",
    );
    await pool.query(
      'UPDATE "YoungEventObservation" SET "observedAt"=$1 WHERE source = \'active\'',
      [newer],
    );
    await pool.query(
      'UPDATE "StaticImportState" SET "transformRevision"=10 WHERE id=\'global\'',
    );
    const replayId = "pipeline-observation-backfill";
    enqueue(replayId);
    expect((await completed(replayId)).outcome).toBe("committed");
    await checkImportedFacts(pool);
    expect((await readObservations()).rows).toEqual([
      { ...observations[0], observedAt: newer },
      ...observations.slice(1),
    ]);

    const revised = new Date(sourceTime.getTime() + 2000);
    const next = new Database(snapshotPath);
    next
      .query("UPDATE metadata SET value=? WHERE key='young_events_synced_at'")
      .run(revised.toISOString());
    next
      .query("UPDATE upstream_fetches SET fetched_at=? WHERE id=5")
      .run(revised.toISOString());
    next.run(`UPDATE young_event_payloads
      SET payload_json=json_set(payload_json,'$.bigIdentifier',1296303965593841668)
      WHERE young_id='fixture-young' AND fetch_id=5`);
    next.close();
    ({ compressed, manifest } = await generation(5));
    const revisionId = "pipeline-observation-upstream-revision";
    enqueue(revisionId);
    expect((await completed(revisionId)).outcome).toBe("committed");
    expect((await readObservations()).rows).toEqual([
      {
        ...observations[0],
        observedAt: revised,
        bigIdentifier: "1296303965593841668",
      },
      ...observations.slice(1),
    ]);
  } finally {
    worker?.kill("SIGTERM");
    if (worker) await worker.exited;
    server?.stop(true);
    queue?.close();
    await pool.end();
    await rm(root, { recursive: true, force: true });
  }
}, 420_000);
