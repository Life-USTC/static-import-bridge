import { createPrismaClient } from "../static-loader/prisma";
import { runManifestImport } from "../static-loader/manifest-import";
import { purgeImportGeneration } from "../static-loader/purge-import-generation";
import { sameSnapshotTime } from "../static-loader/validation";
import { Queue } from "./queue";

export async function worker(
  queue: Queue,
  manifestUrl: string,
  cacheDir: string,
) {
  const prisma = createPrismaClient();
  queue.recover();
  let reconcileAt = 0;
  for (;;) {
    const d = queue.claim();
    if (d || Date.now() >= reconcileAt) {
      const timeout = setTimeout(() => {
        if (d) queue.finish(d.id, "import_failed");
        process.exit(1);
      }, 45 * 60_000);
      try {
        const report = await runManifestImport({
          prisma,
          manifestUrl: d?.manifest_url ?? manifestUrl,
          cacheDir,
          cacheLimitBytes: 2 * 1024 ** 3,
          expectedSha256: d?.snapshot_sha256,
          expectedGeneratedAt: d?.generated_at,
          dryRun: false,
        });
        if (
          d &&
          (report.snapshot.sha256 !== d.snapshot_sha256 ||
            !report.snapshot.generatedAt ||
            !sameSnapshotTime(report.snapshot.generatedAt, d.generated_at))
        ) {
          queue.finish(d.id, "snapshot_identity_mismatch");
        } else {
          if ((await purgeImportGeneration(prisma, report)).failed)
            throw new Error("cache purge failed");
          if (d) queue.finish(d.id, "", report);
          console.log("static import:", report.outcome);
          // A long-lived worker can release the completed plan while idle.
          if (report.outcome === "committed") Bun.gc(true);
        }
      } catch (error) {
        console.error("static import failed:", error);
        if (d) queue.finish(d.id, "import_failed");
      } finally {
        clearTimeout(timeout);
        reconcileAt = Date.now() + 300_000;
      }
    }
    // Check once for a follow-up delivery before returning to the idle cadence.
    await Bun.sleep(d ? 500 : 5000);
  }
}
