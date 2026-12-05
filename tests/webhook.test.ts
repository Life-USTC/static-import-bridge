import { expect, test } from "bun:test";
import { createHmac } from "node:crypto";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Queue } from "../src/runtime/queue";
import { webhook } from "../src/runtime/webhook";

test("signed deliveries deduplicate, conflict and exhaust their retry budget", async () => {
  const dir = mkdtempSync(join(tmpdir(), "bridge-queue-"));
  const queue = new Queue(dir);
  try {
    const handle = webhook(queue, "secret", "static.example");
    const id = "delivery-123456789";
    async function send(
      sha: string,
      key = "secret",
      host = "static.example",
      seconds = Math.floor(Date.now() / 1000),
    ) {
      const stamp = String(seconds);
      const body = JSON.stringify({
        manifestUrl: `https://${host}/snapshot-manifest.json`,
        sha256: sha.repeat(64),
        generatedAt: "2026-01-01T00:00:00Z",
      });
      return handle(
        new Request("http://localhost/api/static-import", {
          method: "POST",
          body,
          headers: {
            "Content-Length": String(body.length),
            "X-Static-Import-Timestamp": stamp,
            "X-Static-Import-Delivery": id,
            "X-Static-Import-Signature": createHmac("sha256", key)
              .update(stamp + "." + id + "." + body)
              .digest("hex"),
          },
        }),
      );
    }
    expect((await send("a", "secret", "static.example", 100)).status).toBe(400);
    expect((await send("a", "secret", "other.example")).status).toBe(400);
    expect((await send("a", "other")).status).toBe(401);
    expect(await (await send("a")).json()).toEqual({
      status: "queued",
      deliveryId: id,
    });
    expect(await (await send("a")).json()).toEqual({
      status: "duplicate",
      deliveryId: id,
    });
    expect((await send("b")).status).toBe(409);
    for (let attempt = 1; attempt <= 5; attempt++) {
      expect(queue.claim()?.id).toBe(id);
      expect(queue.claim()).toBeNull();
      queue.finish(id, "import_failed");
      expect(queue.claim()).toBeNull();
      queue.db.exec("UPDATE deliveries SET next_attempt_at=0");
    }
    expect(queue.claim()).toBeNull();
  } finally {
    queue.db.close();
    rmSync(dir, { recursive: true, force: true });
  }
});
