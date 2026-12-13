import { createHmac, timingSafeEqual } from "node:crypto";
import { z } from "zod";
import { Queue } from "./queue";

const metadata = z.object({
  manifestUrl: z.string().url(),
  sha256: z.string().regex(/^[a-f0-9]{64}$/),
  generatedAt: z.string().datetime({ offset: true }),
});
const json = (status: number, body: unknown) =>
  Response.json(body, {
    status,
    headers: { "X-Content-Type-Options": "nosniff" },
  });
export function webhook(queue: Queue, secret: string, host: string) {
  return async (req: Request) => {
    const path = new URL(req.url).pathname;
    try {
      if (req.method === "GET" && path === "/healthz") {
        const rows = queue.db
          .query<{ status: string; n: number }, []>(
            "SELECT status,count(*) AS n FROM deliveries GROUP BY status",
          )
          .all();
        return json(200, {
          status: "ok",
          deliveries: Object.fromEntries(rows.map((r) => [r.status, r.n])),
        });
      }
      if (req.method !== "POST" || path !== "/api/static-import")
        return json(404, { error: "not_found" });
      const stamp = req.headers.get("X-Static-Import-Timestamp") ?? "",
        id = req.headers.get("X-Static-Import-Delivery") ?? "";
      if (
        !/^\d+$/.test(stamp) ||
        Math.abs(Math.floor(Date.now() / 1000) - Number(stamp)) > 300 ||
        !/^[-a-zA-Z0-9]{16,80}$/.test(id)
      )
        return json(400, { error: "invalid_delivery" });
      const length = Number(req.headers.get("Content-Length"));
      if (length <= 0 || length > 16384)
        return json(413, { error: "invalid_content_length" });
      const body = Buffer.from(await req.arrayBuffer());
      const expected = createHmac("sha256", secret)
        .update(stamp + "." + id + ".")
        .update(body)
        .digest("hex");
      const sig = Buffer.from(
        req.headers.get("X-Static-Import-Signature") ?? "",
      );
      if (sig.length !== 64 || !timingSafeEqual(sig, Buffer.from(expected)))
        return json(401, { error: "invalid_signature" });
      let data;
      try {
        data = metadata.parse(JSON.parse(body.toString()));
      } catch {
        return json(400, { error: "invalid_delivery" });
      }
      const url = new URL(data.manifestUrl);
      if (
        url.protocol !== "https:" ||
        url.hostname !== host ||
        url.username ||
        url.password ||
        !url.pathname.endsWith("/snapshot-manifest.json")
      )
        return json(400, { error: "invalid_delivery" });
      const status = queue.enqueue({
        id,
        manifest_url: data.manifestUrl,
        snapshot_sha256: data.sha256,
        generated_at: data.generatedAt,
      });
      return status === "conflict"
        ? json(409, { error: "delivery_conflict" })
        : json(202, { status, deliveryId: id });
    } catch {
      return json(503, { error: "queue_unavailable" });
    }
  };
}
