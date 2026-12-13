import { Database } from "bun:sqlite";
import { mkdirSync } from "node:fs";
import { join } from "node:path";

export type Delivery = {
  id: string;
  manifest_url: string;
  snapshot_sha256: string;
  generated_at: string;
};
export class Queue {
  readonly db: Database;
  constructor(directory: string) {
    mkdirSync(directory, { recursive: true, mode: 0o750 });
    this.db = new Database(join(directory, "queue.sqlite"), { create: true });
    this.db.exec(`PRAGMA busy_timeout=30000; PRAGMA journal_mode=WAL;
      CREATE TABLE IF NOT EXISTS deliveries (
        id TEXT PRIMARY KEY, manifest_url TEXT NOT NULL, snapshot_sha256 TEXT NOT NULL,
        generated_at TEXT NOT NULL, status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
        next_attempt_at REAL NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
        report_json TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL, updated_at REAL NOT NULL)`);
  }

  enqueue(d: Delivery) {
    const now = Date.now() / 1000;
    const inserted = this.db
      .query(
        `INSERT INTO deliveries
      (id,manifest_url,snapshot_sha256,generated_at,status,created_at,updated_at)
      VALUES (?,?,?,?,'pending',?,?) ON CONFLICT(id) DO NOTHING`,
      )
      .run(d.id, d.manifest_url, d.snapshot_sha256, d.generated_at, now, now);
    if (inserted.changes) return "queued";
    const old = this.db
      .query<Delivery, [string]>("SELECT * FROM deliveries WHERE id=?")
      .get(d.id);
    return old?.manifest_url === d.manifest_url &&
      old.snapshot_sha256 === d.snapshot_sha256 &&
      old.generated_at === d.generated_at
      ? "duplicate"
      : "conflict";
  }

  recover() {
    this.db.exec(
      "UPDATE deliveries SET status='pending',next_attempt_at=0 WHERE status='running'",
    );
  }

  claim() {
    const now = Date.now() / 1000;
    return this.db
      .query<Delivery, [number, number]>(
        `UPDATE deliveries SET status='running',
      attempts=attempts+1,updated_at=? WHERE id=(SELECT id FROM deliveries WHERE
      status='pending' AND next_attempt_at<=? ORDER BY created_at,id LIMIT 1)
      RETURNING id,manifest_url,snapshot_sha256,generated_at`,
      )
      .get(now, now);
  }

  finish(id: string, failure: string, report: unknown = {}) {
    const now = Date.now() / 1000;
    this.db
      .query(
        `UPDATE deliveries SET status=CASE WHEN ?='' THEN 'succeeded'
      WHEN attempts<5 THEN 'pending' ELSE 'failed' END, last_error=?,report_json=?,
      next_attempt_at=?+CASE WHEN ?!='' AND attempts<5 THEN min(900,(1 << attempts)*30) ELSE 0 END,
      updated_at=? WHERE id=? AND status='running'`,
      )
      .run(failure, failure, JSON.stringify(report), now, failure, now, id);
  }
}
