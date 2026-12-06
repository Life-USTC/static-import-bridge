import type { Prisma } from "../generated/prisma-node/client";

/** The database trigger acquires the shared lock before duplicate handling. */
export async function acquireStaticImportLock(
  tx: Prisma.TransactionClient,
): Promise<void> {
  await tx.staticImportLease.createMany({
    data: [{ id: 1 }],
    skipDuplicates: true,
  });
}
