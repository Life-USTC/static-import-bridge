import { acquireStaticImportLock } from "@/static-loader/import-lock";
import { staticImporterTest as it } from "../shared/static-importer-fixture";

it("coordinates Prisma imports and workers that still use the advisory lock", async ({
  importer,
  expect,
}) => {
  const tryLegacyLock = async (tx: Pick<typeof importer, "$queryRaw">) => {
    const [result] = await tx.$queryRaw<{ acquired: boolean }[]>`
      SELECT pg_try_advisory_xact_lock(
        hashtext('life-ustc'), hashtext('static-loader')
      ) AS acquired
    `;
    return result.acquired;
  };

  await importer.$transaction(async (legacy) => {
    expect(await tryLegacyLock(legacy)).toBe(true);
    await expect(importer.$transaction(acquireStaticImportLock)).rejects.toThrow(
      "Another static import is already running",
    );
  });
  await importer.$transaction(async (current) => {
    await acquireStaticImportLock(current);
    expect(await tryLegacyLock(importer)).toBe(false);
    await expect(importer.$transaction(acquireStaticImportLock)).rejects.toThrow(
      "Another static import is already running",
    );
  });
  expect(await tryLegacyLock(importer)).toBe(true);
});
