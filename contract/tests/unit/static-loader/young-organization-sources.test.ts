import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Prisma } from "@/generated/prisma-node/client";
import { syncYoungOrganizationSources } from "@/static-loader/young-organization-sources";
import type { YoungEventBuild } from "@/static-loader/young-plan";

const events = { findMany: vi.fn() };
const sources = {
  findMany: vi.fn(),
  createMany: vi.fn(),
  updateMany: vi.fn(),
  deleteMany: vi.fn(),
};
const tx = {
  youngEvent: events,
  youngEventOrganizationSource: sources,
} as unknown as Prisma.TransactionClient;
const at = new Date("2030-01-02T00:00:00Z");
const build = (
  organizationSources?: YoungEventBuild["organizationSources"],
): YoungEventBuild => ({
  youngId: "008",
  name: "Source event",
  rawJson: "{}",
  isActive: true,
  organizationSources,
});
beforeEach(() => {
  vi.resetAllMocks();
  events.findMany.mockResolvedValue([{ id: 93, youngId: "008" }]);
  sources.findMany.mockResolvedValue([
    {
      eventId: 93,
      role: "sponsor",
      sourceId: "old",
      sourceObservedAt: new Date("2029-01-01Z"),
    },
    {
      eventId: 93,
      role: "organizer",
      sourceId: "old",
      sourceObservedAt: new Date("2029-01-01Z"),
    },
  ]);
});

describe("event-local Young organization source writes", () => {
  it("keeps opaque array IDs and roles separate using the event's actual integer key", async () => {
    await syncYoungOrganizationSources(
      tx,
      [
        build({
          sponsor: { ids: ["shared", "shared"], complete: true },
          organizer: { ids: ["shared", "a,b", "Ａ", "A"], complete: true },
        }),
      ],
      { sourceObservedAt: at, complete: true },
    );
    const { data, skipDuplicates } = sources.createMany.mock.calls[0][0];
    expect(skipDuplicates).toBe(true);
    expect(data).toEqual([
      {
        eventId: 93,
        role: "sponsor",
        sourceId: "shared",
        sourceObservedAt: at,
      },
      ...["shared", "a,b", "Ａ", "A"].map((sourceId) => ({
        eventId: 93,
        role: "organizer",
        sourceId,
        sourceObservedAt: at,
      })),
    ]);
    expect(sources.deleteMany).toHaveBeenCalledWith({
      where: {
        OR: [
          { eventId: 93, role: "sponsor", sourceId: "old" },
          { eventId: 93, role: "organizer", sourceId: "old" },
        ],
      },
    });
  });

  it("does not delete for a partial snapshot or an incomplete role", async () => {
    await syncYoungOrganizationSources(
      tx,
      [build({ organizer: { ids: ["a"], complete: true } })],
      { sourceObservedAt: at, complete: false },
    );
    await syncYoungOrganizationSources(
      tx,
      [build({ organizer: { ids: ["b"], complete: false } })],
      { sourceObservedAt: at, complete: true },
    );
    expect(sources.createMany).toHaveBeenCalledTimes(2);
    expect(sources.updateMany).not.toHaveBeenCalled();
    expect(sources.deleteMany).not.toHaveBeenCalled();
  });

  it("distinguishes an explicit complete empty role from an unknown role", async () => {
    await syncYoungOrganizationSources(tx, [build()], {
      sourceObservedAt: at,
      complete: true,
    });
    expect(events.findMany).not.toHaveBeenCalled();
    await syncYoungOrganizationSources(
      tx,
      [build({ sponsor: { ids: [], complete: true } })],
      { sourceObservedAt: at, complete: true },
    );
    expect(sources.createMany).not.toHaveBeenCalled();
    expect(sources.deleteMany).toHaveBeenCalledWith({
      where: { OR: [{ eventId: 93, role: "sponsor", sourceId: "old" }] },
    });
  });

  it("refuses a missing event or an invalid source time instead of fabricating identity or time", async () => {
    events.findMany.mockResolvedValue([]);
    await expect(
      syncYoungOrganizationSources(
        tx,
        [build({ sponsor: { ids: ["id"], complete: true } })],
        { sourceObservedAt: at, complete: true },
      ),
    ).rejects.toThrow("Missing imported Young event");
    await expect(
      syncYoungOrganizationSources(tx, [], {
        sourceObservedAt: new Date("invalid"),
        complete: true,
      }),
    ).rejects.toThrow("valid source timestamp");
    expect(sources.createMany).not.toHaveBeenCalled();
  });
});
