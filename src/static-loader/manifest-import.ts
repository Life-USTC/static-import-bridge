import { createHash, randomUUID } from "node:crypto";
import { createReadStream, createWriteStream, existsSync } from "node:fs";
import { mkdir, rename, rm, stat } from "node:fs/promises";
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

async function writeVerifiedArtifact(
  source: Readable,
  path: string,
  expected: { size: number; sha256: string },
  gzip = false,
) {
  const temporary = `${path}.${randomUUID()}.partial`;
  const digest = createHash("sha256");
  let size = 0;
  const verify = new Transform({
    transform(chunk: Buffer, _encoding, callback) {
      size += chunk.length;
      if (size > expected.size) {
        callback(new Error("Snapshot exceeds declared size"));
        return;
      }
      digest.update(chunk);
      callback(null, chunk);
    },
  });
  try {
    const output = createWriteStream(temporary, {
      highWaterMark: artifactChunkBytes,
    });
    if (gzip) {
      await pipeline(
        source,
        createGunzip({ chunkSize: artifactChunkBytes }),
        verify,
        output,
      );
    } else {
      await pipeline(source, verify, output);
    }
    if (size !== expected.size || digest.digest("hex") !== expected.sha256) {
      throw new Error("Snapshot digest or size does not match manifest");
    }
    await rename(temporary, path);
  } finally {
    await rm(temporary, { force: true });
  }
}

async function validArtifact(path: string, sha256: string, size: number) {
  if (!existsSync(path)) return false;
  const info = await stat(path);
  return info.size === size && (await sha256File(path)) === sha256;
}

export async function materializeManifestSnapshot(input: {
  manifest: StaticSnapshotManifest;
  manifestUrl: string;
  cacheDir: string;
  fetchImpl?: SnapshotFetch;
}) {
  const { manifest, cacheDir } = input;
  const fetchImpl = input.fetchImpl ?? fetch;
  await mkdir(cacheDir, { recursive: true });
  const raw = `${cacheDir}/${manifest.snapshot.sha256}.sqlite`;
  if (
    await validArtifact(raw, manifest.snapshot.sha256, manifest.snapshot.size)
  ) {
    return raw;
  }
  await rm(raw, { force: true });
  const compressed = `${cacheDir}/${manifest.compressedSnapshot.sha256}.sqlite.gz`;
  if (
    !(await validArtifact(
      compressed,
      manifest.compressedSnapshot.sha256,
      manifest.compressedSnapshot.size,
    ))
  ) {
    await rm(compressed, { force: true });
    const response = await fetchImpl(
      snapshotArtifactUrl(input.manifestUrl, manifest.compressedSnapshot.url),
    );
    if (!response.ok || !response.body) {
      throw new Error(`Snapshot download failed (HTTP ${response.status})`);
    }
    await writeVerifiedArtifact(
      Readable.fromWeb(
        response.body as unknown as import("node:stream/web").ReadableStream,
      ),
      compressed,
      manifest.compressedSnapshot,
    );
  }
  await writeVerifiedArtifact(
    createReadStream(compressed, { highWaterMark: artifactChunkBytes }),
    raw,
    manifest.snapshot,
    true,
  );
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
    fetchImpl: input.fetchImpl,
  });
  const { runImport } = await import("./import");
  let reuse = academicReuse.get(input.prisma);
  if (!reuse && !input.dryRun) {
    reuse = {
      async matches(path, sha256) {
        try {
          return (await sha256File(path)) === sha256;
        } catch {
          return false;
        } // A pruned cache is a normal cold start.
      },
    };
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
