import { Client } from "pg";
import { describe } from "vitest";
import { mutateUserSectionSubscriptionsInTransaction } from "@/features/subscriptions/server/subscription-write-model";
import { importPublication } from "../shared/bridge-publication";
import { createDeferred } from "../shared/deferred";
import type { TestPrismaClient } from "../shared/prisma";
import { staticImporterTest as it } from "../shared/static-importer-fixture";

async function waitForSignal(
  signal: Promise<void>,
  operation: Promise<unknown>,
  earlyCompletionMessage: string,
) {
  await Promise.race([
    signal,
    operation.then(() => {
      throw new Error(earlyCompletionMessage);
    }),
  ]);
}

async function settleOperations(
  ...operations: Array<Promise<unknown> | undefined>
) {
  await Promise.allSettled(
    operations.filter(
      (operation): operation is Promise<unknown> => operation !== undefined,
    ),
  );
}

async function waitForBackendLock(
  observer: TestPrismaClient,
  pid: number,
  failureMessage: string,
) {
  for (let attempt = 0; attempt < 100; attempt += 1) {
    const [activity] = await observer.$queryRaw<
      Array<{ waitEventType: string | null }>
    >`
      SELECT "wait_event_type" AS "waitEventType"
      FROM pg_stat_activity
      WHERE pid = ${pid}
    `;
    if (activity?.waitEventType === "Lock") return;
    if (attempt === 99) throw new Error(failureMessage);
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
}

async function waitForImporterLock(
  observer: TestPrismaClient,
  kind: "relation" | "advisory",
) {
  for (let attempt = 0; attempt < 200; attempt++) {
    const rows = await observer.$queryRaw`
      SELECT 1 FROM pg_locks l JOIN pg_stat_activity a USING (pid)
      WHERE a.datname = current_database() AND a.usename = 'life_ustc_importer'
        AND NOT l.granted AND l.locktype = ${kind}
        AND (l.locktype = 'advisory' OR l.relation = '"AuditLog"'::regclass)
    `;
    if (Array.isArray(rows) && rows.length) return;
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
  throw new Error("Bridge did not wait on the expected " + kind + " lock");
}

async function createFixture(
  fixturePrisma: TestPrismaClient,
  options: { subscribedToFirst: boolean },
) {
  const numericMarker = 2_120_000_010;
  const marker = `[integration-test] subscription-lock-${numericMarker}`;
  return fixturePrisma.$transaction(async (tx) => {
    const semester = await tx.semester.create({
      data: {
        jwId: 401,
        code: "202501",
        nameCn: marker,
      },
    });
    const course = await tx.course.create({
      data: {
        jwId: 201,
        code: "FIXTURE",
        nameCn: marker,
      },
    });
    const sections = [];
    for (const offset of [0, 1, 2])
      sections.push(
        await tx.section.create({
          data: {
            jwId: offset === 2 ? 101 : numericMarker + offset,
            code: `${marker}-${offset}`,
            courseId: course.id,
            semesterId: semester.id,
          },
        }),
      );
    const user = await tx.user.create({
      data: {
        email: `${numericMarker}@subscription-lock.integration`,
        name: marker,
        sectionSubscriptions: options.subscribedToFirst
          ? { create: { sectionId: sections[0].id } }
          : undefined,
      },
    });
    return { course, sections, semester, user };
  });
}

describe("Section subscription retirement linearization", () => {
  it("rejects newly retired candidates while preserving existing relations", {
    tags: ["@Subscription/Service"],
  }, async ({
    isolatedDatabase: {
      name,
      connections,
      owner: fixturePrisma,
      app: subscriberPrisma,
    },
    protocolRuntime,
    expect,
  }) => {
    await protocolRuntime.run(async () => {
      const fixture = await createFixture(fixturePrisma, {
        subscribedToFirst: true,
      });
      const audit = new Client({ connectionString: connections.owner });
      const subscriberPidReady = createDeferred();
      const retiredAt = new Date("2026-07-18T04:00:00.000Z");
      let subscriberPid = 0;
      let importer: ReturnType<typeof importPublication> | undefined;
      let subscriber:
        | Promise<
            Awaited<
              ReturnType<typeof mutateUserSectionSubscriptionsInTransaction>
            >
          >
        | undefined;

      await audit.connect();
      try {
        // Hold the audit insert after the real importer acquires the
        // lifecycle locks. The subscriber must wait for that transaction.
        await audit.query('BEGIN; LOCK TABLE "AuditLog" IN SHARE MODE');
        importer = importPublication(name, retiredAt);
        await waitForSignal(
          waitForImporterLock(fixturePrisma, "relation"),
          importer,
          "Retirement failed to reach the audit insert",
        );

        subscriber = subscriberPrisma.$transaction(async (tx) => {
          await tx.$executeRaw`SELECT set_config('app.user_id', ${fixture.user.id}, true)`;
          const [backend] = await tx.$queryRaw<Array<{ pid: number }>>`
          SELECT pg_backend_pid()::integer AS pid
        `;
          subscriberPid = backend.pid;
          subscriberPidReady.resolve();
          return mutateUserSectionSubscriptionsInTransaction(tx as never, {
            candidateSectionIds: [
              fixture.sections[0].id,
              fixture.sections[0].id,
              fixture.sections[1].id,
              fixture.sections[1].id,
            ],
            userId: fixture.user.id,
          });
        });
        await waitForSignal(
          subscriberPidReady.promise,
          subscriber,
          "Subscription transaction completed before exposing its backend PID",
        );
        await waitForBackendLock(
          fixturePrisma,
          subscriberPid,
          "Subscription mutation did not wait for the lifecycle advisory lock",
        );

        await audit.query("ROLLBACK");
        await importer;
        const result = await subscriber;

        expect(result).toEqual({
          activeCandidateSectionIds: [],
          addedSectionIds: [],
          unchangedSectionIds: [],
        });
        await expect(
          fixturePrisma.userSectionSubscription.findMany({
            where: { userId: fixture.user.id },
            orderBy: { sectionId: "asc" },
            select: {
              sectionId: true,
              section: { select: { retiredAt: true } },
            },
          }),
        ).resolves.toEqual([
          {
            sectionId: fixture.sections[0].id,
            section: { retiredAt },
          },
        ]);
      } finally {
        await audit.end();
        await settleOperations(importer, subscriber);
      }
    });
  });

  it("lets a subscriber that owns the advisory lock commit before retirement", {
    tags: ["@Subscription/Service"],
  }, async ({
    isolatedDatabase: { name, owner: fixturePrisma, app: subscriberPrisma },
    protocolRuntime,
    expect,
  }) => {
    await protocolRuntime.run(async () => {
      const fixture = await createFixture(fixturePrisma, {
        subscribedToFirst: false,
      });
      const subscriberMutated = createDeferred();
      const releaseSubscriber = createDeferred();
      const retiredAt = new Date("2026-07-18T05:00:00.000Z");
      let subscriber: Promise<void> | undefined;
      let importer: ReturnType<typeof importPublication> | undefined;

      try {
        let mutationResult:
          | Awaited<
              ReturnType<typeof mutateUserSectionSubscriptionsInTransaction>
            >
          | undefined;
        subscriber = subscriberPrisma.$transaction(async (tx) => {
          await tx.$executeRaw`SELECT set_config('app.user_id', ${fixture.user.id}, true)`;
          mutationResult = await mutateUserSectionSubscriptionsInTransaction(
            tx as never,
            {
              candidateSectionIds: [fixture.sections[0].id],
              userId: fixture.user.id,
            },
          );
          subscriberMutated.resolve();
          await releaseSubscriber.promise;
        });
        await waitForSignal(
          subscriberMutated.promise,
          subscriber,
          "Subscription transaction completed before acquiring its advisory lock",
        );

        importer = importPublication(name, retiredAt);
        await waitForSignal(
          waitForImporterLock(fixturePrisma, "advisory"),
          importer,
          "Retirement did not wait for the subscription advisory lock",
        );

        releaseSubscriber.resolve();
        await subscriber;
        await importer;

        expect(mutationResult).toEqual({
          activeCandidateSectionIds: [fixture.sections[0].id],
          addedSectionIds: [fixture.sections[0].id],
          unchangedSectionIds: [],
        });
        await expect(
          fixturePrisma.userSectionSubscription.findMany({
            where: { userId: fixture.user.id },
            orderBy: { sectionId: "asc" },
            select: {
              sectionId: true,
              section: { select: { retiredAt: true } },
            },
          }),
        ).resolves.toEqual([
          {
            sectionId: fixture.sections[0].id,
            section: { retiredAt },
          },
        ]);
      } finally {
        releaseSubscriber.resolve();
        await settleOperations(subscriber, importer);
      }
    });
  });
});
