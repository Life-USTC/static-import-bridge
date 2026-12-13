import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  mkdtemp,
  readFile,
  readdir,
  rm,
  utimes,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { gzipSync } from "node:zlib";
import type { PrismaClient } from "../src/generated/prisma-node/client";
import { materializeManifestSnapshot, runManifestImport } from "../src/static-loader/manifest-import";
import { sameSnapshotTime } from "../src/static-loader/validation";

const raw = Buffer.from("fixture snapshot");
const compressed = gzipSync(raw);
const artifact = (bytes: Buffer) => ({
  size: bytes.length,
  sha256: createHash("sha256").update(bytes).digest("hex"),
});
const manifest: import("../src/static-loader/manifest").StaticSnapshotManifest = {
  manifestVersion: 1,
  snapshotSchemaVersion: "6",
  generatedAt: "2026-01-01T00:00:00.123456Z",
  health: "complete",
  sourceAvailability: { unavailableCurriculumSemesterJwIds: [], unavailableExamSemesterJwIds: [] },
  snapshot: artifact(raw),
  compressedSnapshot: { ...artifact(compressed), url: "snapshot.gz" },
};
const manifestUrl = "https://static.example/snapshot-manifest.json";

test("a different delivery is rejected before the database or artifact is touched", async () => {
  for (const expected of [
    { expectedSha256: "0".repeat(64), expectedGeneratedAt: manifest.generatedAt },
    { expectedSha256: manifest.snapshot.sha256, expectedGeneratedAt: "2026-01-01T00:00:00.123457Z" },
  ]) {
    await expect(runManifestImport({
      prisma: {} as PrismaClient, cacheDir: "", cacheLimitBytes: 0,
      dryRun: false, manifestUrl, ...expected,
      fetchImpl: async () => Response.json(manifest),
    })).rejects.toThrow("differs from the queued delivery");
  }
  expect(sameSnapshotTime(manifest.generatedAt, "2026-01-01T08:00:00.1234560+08:00")).toBe(true);
});

test("rejected artifacts never become cache hits or leave partial files", async () => {
  for (const invalid of [
    { compressedSnapshot: { ...manifest.compressedSnapshot, size: 1 } },
    { snapshot: { ...manifest.snapshot, size: 1 } },
    { snapshot: { ...manifest.snapshot, sha256: "0".repeat(64) } },
  ]) {
    const cacheDir = await mkdtemp(join(tmpdir(), "bridge-cache-"));
    try {
      await expect(materializeManifestSnapshot({
        manifest: { ...manifest, ...invalid },
        manifestUrl, cacheDir,
        fetchImpl: async () => new Response(compressed),
      })).rejects.toThrow(/declared size|does not match/);
      expect((await readdir(cacheDir)).filter(name => !name.endsWith(".sqlite.gz"))).toEqual([]);
    } finally {
      await rm(cacheDir, { recursive: true, force: true });
    }
  }
});

test("worker reserves incoming space while protecting retries and unrelated files", async () => {
  const cacheDir = await mkdtemp(join(tmpdir(), "bridge-cache-"));
  try {
    const incoming = manifest.snapshot.sha256 + ".sqlite";
    const previous = "1".repeat(64) + ".sqlite";
    const older = "2".repeat(64) + ".sqlite";
    const partial = incoming + ".00000000-0000-4000-8000-000000000000.partial";
    const unrelated = "notes.sqlite";
    for (const name of [previous, older, partial, unrelated])
      await writeFile(join(cacheDir, name), raw);
    await utimes(join(cacheDir, older), 1, 1);
    const options = {
      manifest,
      manifestUrl,
      cacheDir,
      fetchImpl: async () => new Response(compressed),
    };
    // An unbudgeted CLI import shares no ownership of other downloads.
    await materializeManifestSnapshot(options);
    expect((await readdir(cacheDir)).sort()).toEqual(
      [incoming, previous, older, partial, unrelated].sort(),
    );
    await rm(join(cacheDir, incoming));
    await materializeManifestSnapshot({
      ...options,
      cacheLimitBytes: raw.length * 2,
    });
    expect((await readdir(cacheDir)).sort()).toEqual(
      [incoming, previous, unrelated].sort(),
    );
    // A retry can use the protected current copy regardless of its timestamp.
    await utimes(join(cacheDir, incoming), 1, 1);
    const offline = async () => {
      throw new Error("unexpected download");
    };
    await materializeManifestSnapshot({
      ...options,
      cacheLimitBytes: raw.length,
      fetchImpl: offline,
    });
    expect((await readdir(cacheDir)).sort()).toEqual(
      [incoming, unrelated].sort(),
    );

    await rm(join(cacheDir, incoming));
    await writeFile(
      join(cacheDir, manifest.compressedSnapshot.sha256 + ".sqlite.gz"),
      compressed,
    );
    const path = await materializeManifestSnapshot({
      ...options,
      cacheLimitBytes: raw.length,
      fetchImpl: offline,
    });
    expect(await readFile(path)).toEqual(raw);
  } finally {
    await rm(cacheDir, { recursive: true, force: true });
  }
});
