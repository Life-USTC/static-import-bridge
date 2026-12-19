import { findSectionDetailByJwId } from "@/features/catalog/server/course-section-read-queries";
import { importPublication } from "../shared/bridge-publication";
import { staticImporterTest as it } from "../shared/static-importer-fixture";

const observed = new Date("2026-07-18T04:00:00Z");
const service = { tags: ["@StaticImport/Service"] };

async function readSection(locale: "zh-cn" | "en-us") {
  const section = await findSectionDetailByJwId(101, locale);
  if (!section) throw new Error("Missing imported section");
  return section;
}

it(
  "section.source-planning-metadata",
  service,
  async ({ isolatedDatabase: { name }, protocolRuntime, expect }) => {
    await protocolRuntime.run(async () => {
      await importPublication(name, observed, (source) => {
        source.exec(`
        ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_requiredPeriodInfo ADD COLUMN weeks;
        INSERT INTO jw_ws_schedule_table_datum_result_lessonList_requiredPeriodInfo VALUES (22,21,401,18);
        ALTER TABLE catalog_teach_lesson_list_for_teach_adminClasses ADD COLUMN cn;
        INSERT INTO catalog_teach_lesson_list_for_teach_adminClasses VALUES (12,11,401,'源行政班');
      `);
      });
      const dto = await protocolRuntime.request(() => readSection("zh-cn"));
      expect(dto.requiredWeeks).toBe(18);
      expect(dto.catalogAdminClasses).toEqual([
        { nameCn: "源行政班", nameEn: null },
      ]);
      expect(dto.adminClasses).toEqual([]);
    });
  },
);

it(
  "exam.source-audience-and-monitors",
  service,
  async ({ isolatedDatabase: { name, owner }, protocolRuntime, expect }) => {
    await protocolRuntime.run(async () => {
      const examJwId = 772120261206561;
      const setExamId = `UPDATE catalog_teach_exam_list SET id=${examJwId};`;
      const monitors = `
      ${setExamId}
      ALTER TABLE catalog_teach_exam_list ADD COLUMN grades;
      ALTER TABLE catalog_teach_exam_list ADD COLUMN adminclasseNames;
      UPDATE catalog_teach_exam_list SET grades='2025,2026', adminclasseNames='Source class';
      ALTER TABLE catalog_teach_exam_list_monitors ADD COLUMN id;
      ALTER TABLE catalog_teach_exam_list_monitors ADD COLUMN cn;
      ALTER TABLE catalog_teach_exam_list_monitors ADD COLUMN en;
      ALTER TABLE catalog_teach_exam_list_monitors ADD COLUMN email;
      ALTER TABLE catalog_teach_exam_list_monitors ADD COLUMN userId;
      INSERT INTO catalog_teach_exam_list_monitors VALUES
        (1,71,401,123,'Same name','Monitor','private@example.test','must-not-link'),
        (2,71,401,456,'Same name',NULL,NULL,NULL),
        (3,71,401,789,NULL,NULL,NULL,NULL);
    `;
      await expect(
        importPublication(name, observed, (source) => {
          source.exec(
            monitors +
              "UPDATE catalog_teach_exam_list_monitors SET id=NULL WHERE id=123",
          );
        }),
      ).rejects.toThrow();
      expect(await owner.staticImportState.count()).toBe(0);

      await importPublication(name, observed, (source) =>
        source.exec(monitors),
      );
      const stored = await owner.exam.findUniqueOrThrow({
        where: { jwId: BigInt(examJwId) },
      });
      for (const locale of ["zh-cn", "en-us"] as const) {
        const section = await protocolRuntime.request(() =>
          readSection(locale),
        );
        const exam = section.exams[0];
        expect(exam.jwId).toBe(examJwId);
        expect(exam.id).toBe(stored.id);
        expect(exam.grades).toBe("2025,2026");
        expect(exam.adminClassNames).toBe("Source class");
        expect(exam.monitors).toEqual([
          { jwId: 123, nameCn: "Same name", nameEn: "Monitor" },
          { jwId: 456, nameCn: "Same name", nameEn: null },
          { jwId: 789, nameCn: null, nameEn: null },
        ]);
      }
      expect(
        await owner.teacher.count({ where: { nameCn: "Same name" } }),
      ).toBe(0);
      await importPublication(
        name,
        new Date(observed.getTime() + 1000),
        (source) => source.exec(setExamId),
      );
      const updated = await protocolRuntime.request(() => readSection("zh-cn"));
      expect(updated.exams[0]).toMatchObject({
        id: stored.id,
        jwId: examJwId,
        grades: null,
        adminClassNames: null,
        monitors: [],
      });
    });
  },
);
