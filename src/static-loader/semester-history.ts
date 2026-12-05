import type {
  SectionBuild,
  ScheduleGroupBuild,
  SectionTeacherPair,
  TeacherAssignmentBuild,
  AdminClassSectionPair,
  ExamBuild,
} from "./mappers";

export type History = {
  sections: SectionBuild[];
  scheduleGroups: ScheduleGroupBuild[];
  sectionTeacherPairs: SectionTeacherPair[];
  teacherAssignments: TeacherAssignmentBuild[];
  adminClassSectionPairs: AdminClassSectionPair[];
  exams: ExamBuild[];
};

/** Only compact immutable source plans survive a committed job. PostgreSQL IDs
 * and schedule documents always belong to the current transaction. */
export class SemesterHistory {
  private readonly plans = new Map<number, Uint8Array>();
  readonly termsBySection: ReadonlyMap<number, number>;

  constructor(history: History) {
    this.termsBySection = new Map(
      history.sections.map((row) => [row.jwId, row.semesterCode]),
    );
    const terms = new Map<number, History>();
    for (const section of history.sections) {
      let plan = terms.get(section.semesterCode);
      if (!plan) {
        plan = {
          sections: [],
          scheduleGroups: [],
          sectionTeacherPairs: [],
          teacherAssignments: [],
          adminClassSectionPairs: [],
          exams: [],
        };
        terms.set(section.semesterCode, plan);
      }
      plan.sections.push(section);
    }
    for (const key of [
      "scheduleGroups",
      "sectionTeacherPairs",
      "teacherAssignments",
      "adminClassSectionPairs",
      "exams",
    ] as const) {
      for (const row of history[key]) {
        const id = "lessonJwId" in row ? row.lessonJwId : row.sectionJwId;
        const plan = terms.get(this.termsBySection.get(id)!);
        if (!plan) throw new Error("History references an unmapped section");
        (plan[key] as unknown[]).push(row);
      }
    }
    for (const [term, plan] of terms) {
      this.plans.set(
        term,
        Bun.zstdCompressSync(JSON.stringify(plan), { level: 1 }),
      );
    }
  }

  read(term: number): History {
    const data = this.plans.get(term);
    if (!data) throw new Error(`No committed history for semester ${term}`);
    const history = JSON.parse(
      new TextDecoder().decode(Bun.zstdDecompressSync(data)),
    ) as History;
    for (const exam of history.exams) {
      if (exam.examDate !== undefined) exam.examDate = new Date(exam.examDate);
    }
    return history;
  }
}
