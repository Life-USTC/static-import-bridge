import { Queue } from "./queue";
function required(name: string) {
  const value = process.env[name];
  if (!value) throw new Error(name + " required");
  return value;
}
switch (process.argv[2]) {
  case "healthcheck":
    process.exit(
      (
        await fetch("http://127.0.0.1:8787/healthz", {
          signal: AbortSignal.timeout(3000),
        })
      ).ok
        ? 0
        : 1,
    );
    break;
  case "webhook": {
    const { webhook } = await import("./webhook");
    const queue = new Queue(process.env.STATIC_IMPORT_QUEUE_DIR ?? "/data");
    Bun.serve({
      port: 8787,
      maxRequestBodySize: 16384,
      fetch: webhook(
        queue,
        required("STATIC_IMPORT_WEBHOOK_SECRET"),
        process.env.STATIC_IMPORT_ALLOWED_HOST ??
          "static.life-ustc.tiankaima.dev",
      ),
    });
    break;
  }
  case "worker": {
    const { worker } = await import("./worker");
    await worker(
      new Queue(process.env.STATIC_IMPORT_QUEUE_DIR ?? "/data"),
      required("STATIC_SNAPSHOT_MANIFEST_URL"),
      process.env.STATIC_SNAPSHOT_CACHE_DIR ?? "/cache",
    );
    break;
  }
  default:
    throw new Error("expected webhook, worker or healthcheck");
}
