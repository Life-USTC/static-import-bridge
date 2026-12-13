import { describe, expect, it, vi } from "vitest";
import { reconcileSectionPresence } from "@/static-loader/section-lifecycle";

const OBSERVED_AT = new Date("2026-07-18T03:00:00.000Z");

describe("static Section presence", () => {
  it("returns an explicit applied result for an empty scope", async () => {
    const tx = { $queryRawUnsafe: vi.fn(), auditLog: { createMany: vi.fn() } };

    await expect(
      reconcileSectionPresence(tx, {
        observedAt: OBSERVED_AT,
        scopedSemesterIds: [],
        seenSectionJwIds: [],
        snapshotSha256: "snapshot-sha",
      }),
    ).resolves.toEqual({
      status: "applied",
      scopeSemesterCount: 0,
      seenSectionCount: 0,
      missingSectionCount: 0,
      deactivatedCount: 0,
      reactivatedCount: 0,
      before: { active: 0, retired: 0, total: 0 },
      after: { active: 0, retired: 0, total: 0 },
    });
    expect(tx.$queryRawUnsafe).not.toHaveBeenCalled();
  });

  it("fails closed when a non-empty scope has no source Sections", async () => {
    const tx = { $queryRawUnsafe: vi.fn(), auditLog: { createMany: vi.fn() } };

    await expect(
      reconcileSectionPresence(tx, {
        observedAt: OBSERVED_AT,
        scopedSemesterIds: [41],
        seenSectionJwIds: [],
        snapshotSha256: "snapshot-sha",
      }),
    ).rejects.toThrow("validated source set is empty");
    expect(tx.$queryRawUnsafe).not.toHaveBeenCalled();
  });

});
