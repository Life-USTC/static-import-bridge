import { createHash, randomUUID } from "node:crypto";
import { createReadStream, createWriteStream, existsSync } from "node:fs";
import { mkdir, readdir, rename, rm, stat, unlink } from "node:fs/promises";
import { join } from "node:path";
import { Readable, Transform } from "node:stream";
import { pipeline } from "node:stream/promises";
import { createGunzip } from "node:zlib";
import type { PrismaClient } from "../generated/prisma-node/client";
import { acquireStaticImportLock } from "./import-lock";
import {
  assertStaticImportStateAllowsSnapshot,
  STATIC_IMPORT_TRANSFORM_REVISION,
} from "./import-state";
import type { ImportReport } from "./import-types";
import {
  readStaticSnapshotManifest,
  type SnapshotFetch,
  type StaticSnapshotManifest,
  snapshotArtifactUrl,
} from "./manifest";
import { parseSnapshotGeneratedAt, sameSnapshotTime } from "./validation";

const artifactChunkBytes = 256 * 1024;

async function sha256File(path: string) {
  const hash = createHash("sha256");
  for await (const chunk of createReadStream(path, {
    highWaterMark: artifactChunkBytes,
  }))
    hash.update(chunk);
  return hash.digest("hex");
}

function verifyArtifact(expected: { size: number; sha256: string }) {
  const digest = createHash("sha256");
  let size = 0;
  return new Transform({
    transform(chunk: Buffer, _encoding, callback) {
      size += chunk.length;
      if (size > expected.size) {
        callback(new Error("Snapshot exceeds declared size"));
        return;
      }
      digest.update(chunk);
      callback(null, chunk);
    },
    flush(callback) {
      if (size !== expected.size || digest.digest("hex") !== expected.sha256) {
        callback(new Error("Snapshot digest or size does not match manifest"));
        return;
      }
      callback();
    },
  });
}

async function validArtifact(path: string, sha256: string, size: number) {
  if (!existsSync(path)) return false;
  const info = await stat(path);
  return info.size === size && (await sha256File(path)) === sha256;
}

const cachedArtifact =
  /^[a-f0-9]{64}\.sqlite(?:\.gz|\.[a-f0-9-]{36}\.partial)?$/;

// The worker owns one cache. Reserve the validated incoming generation before
// downloading it so the previous full snapshot cannot double the disk budget.
async function reserveSnapshotSpace(
  dir: string,
  manifest: StaticSnapshotManifest,
  limit: number,
) {
  const raw = manifest.snapshot.sha256 + ".sqlite";
  const compressed = manifest.compressedSnapshot.sha256 + ".sqlite.gz";
  const files = [];
  let remaining = limit - manifest.snapshot.size;
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    if (
      !entry.isFile() ||
      entry.name === raw ||
      !cachedArtifact.test(entry.name)
    )
      continue;
    const path = join(dir, entry.name);
    if (entry.name.endsWith(".partial")) {
      await unlink(path);
      continue;
    }
    const { size, mtimeMs } = await stat(path);
    // Keep the current compressed artifact available for a verified retry.
    if (entry.name === compressed) remaining -= size;
    else files.push({ path, size, mtimeMs });
  }
  files.sort((a, b) => b.mtimeMs - a.mtimeMs);
  for (const { path, size } of files) {
    if (size <= remaining) remaining -= size;
    else await unlink(path);
  }
}

export async function materializeManifestSnapshot(input: {
  manifest: StaticSnapshotManifest;
  manifestUrl: string;
  cacheDir: string;
  cacheLimitBytes?: number;
  fetchImpl?: SnapshotFetch;
}) {
  const { manifest, cacheDir } = input;
  const fetchImpl = input.fetchImpl ?? fetch;
  await mkdir(cacheDir, { recursive: true });
  if (input.cacheLimitBytes !== undefined) {
    await reserveSnapshotSpace(cacheDir, manifest, input.cacheLimitBytes);
  }
  const raw = `${cacheDir}/${manifest.snapshot.sha256}.sqlite`;
  if (
    await validArtifact(raw, manifest.snapshot.sha256, manifest.snapshot.size)
  ) {
    return raw;
  }
  await rm(raw, { force: true });
  const compressed = `${cacheDir}/${manifest.compressedSnapshot.sha256}.sqlite.gz`;
  let source: Readable;
  // Older workers left a compressed cache. Verify it while decompressing,
  // so a retry can still use it without a separate validation pass.
  const haveCompressed = existsSync(compressed);
  if (haveCompressed) {
    source = createReadStream(compressed, {
      highWaterMark: artifactChunkBytes,
    });
  } else {
    const response = await fetchImpl(
      snapshotArtifactUrl(input.manifestUrl, manifest.compressedSnapshot.url),
    );
    if (!response.ok || !response.body) {
      throw new Error(`Snapshot download failed (HTTP ${response.status})`);
    }
    source = Readable.fromWeb(
      response.body as unknown as import("node:stream/web").ReadableStream,
    );
  }

  const temporary = `${raw}.${randomUUID()}.partial`;
  try {
    await pipeline(
      source,
      verifyArtifact(manifest.compressedSnapshot),
      createGunzip({ chunkSize: artifactChunkBytes }),
      verifyArtifact(manifest.snapshot),
      createWriteStream(temporary, { highWaterMark: artifactChunkBytes }),
    );
    await rename(temporary, raw);
  } catch (error) {
    if (haveCompressed) {
      await rm(temporary, { force: true });
      await rm(compressed, { force: true });
      return materializeManifestSnapshot(input);
    }
    throw error;
  } finally {
    await rm(temporary, { force: true });
  }
  return raw;
}

async function alreadyApplied(
  prisma: PrismaClient,
  manifest: StaticSnapshotManifest,
): Promise<ImportReport | null> {
  const applied = await prisma.$transaction(
    async (tx) => {
      await acquireStaticImportLock(tx);
      return assertStaticImportStateAllowsSnapshot(tx, {
        observedAt: parseSnapshotGeneratedAt(manifest.generatedAt),
        snapshotSha256: manifest.snapshot.sha256,
        transformRevision: STATIC_IMPORT_TRANSFORM_REVISION,
      });
    },
    { maxWait: 60_000, timeout: 60_000 },
  );
  if (!applied) return null;
  return {
    mode: "apply",
    outcome: "unchanged",
    snapshot: {
      sha256: manifest.snapshot.sha256,
      schemaVersion: manifest.snapshotSchemaVersion,
      generatedAt: manifest.generatedAt,
    },
    sourceAvailability: manifest.sourceAvailability,
    plannedRecordCounts: null,
    databaseRecordCounts: null,
    reconciliation: { sectionPresence: { status: "already-applied" } },
  };
}

// Each worker remembers only the most recent committed reference plan.
const academicReuse = new WeakMap<
  PrismaClient,
  import("./import").AcademicReuse
>();

export async function runManifestImport(input: {
  prisma: PrismaClient;
  manifestUrl: string;
  cacheDir: string;
  cacheLimitBytes?: number;
  dryRun: boolean;
  expectedSha256?: string;
  expectedGeneratedAt?: string;
  fetchImpl?: SnapshotFetch;
}) {
  const manifest = await readStaticSnapshotManifest(
    input.manifestUrl,
    input.fetchImpl,
  );
  if (input.expectedSha256 || input.expectedGeneratedAt) {
    if (
      manifest.snapshot.sha256 !== input.expectedSha256 ||
      !input.expectedGeneratedAt ||
      !sameSnapshotTime(manifest.generatedAt, input.expectedGeneratedAt)
    ) {
      throw new Error("Published manifest differs from the queued delivery");
    }
  }
  if (manifest.snapshotSchemaVersion !== "6") {
    throw new Error(
      `Unsupported snapshot schema version: ${manifest.snapshotSchemaVersion}`,
    );
  }
  console.log(
    `Snapshot manifest: ${manifest.generatedAt} ${manifest.snapshot.sha256} (${manifest.health})`,
  );
  if (!input.dryRun) {
    const report = await alreadyApplied(input.prisma, manifest);
    if (report) return report;
  }
  const snapshotPath = await materializeManifestSnapshot({
    manifest,
    manifestUrl: input.manifestUrl,
    cacheDir: input.cacheDir,
    cacheLimitBytes: input.cacheLimitBytes,
    fetchImpl: input.fetchImpl,
  });
  const { runImport } = await import("./import");
  let reuse = academicReuse.get(input.prisma);
  if (!reuse && !input.dryRun) {
    reuse = {};
    academicReuse.set(input.prisma, reuse);
  }
  return runImport(
    input.prisma,
    {
      snapshotPath,
      manifestGeneratedAt: manifest.generatedAt,
      snapshotSha256: manifest.snapshot.sha256,
      dryRun: input.dryRun,
    },
    input.dryRun ? undefined : reuse,
  );
}
