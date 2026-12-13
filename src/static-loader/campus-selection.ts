import type { CampusBuild } from "./mappers";

export type CampusOccurrence = {
  semesterCode: number;
  source: "building" | "catalog";
  campus: CampusBuild;
};

export function selectCampuses(
  occurrences: readonly CampusOccurrence[],
): CampusBuild[] {
  const byJwId = new Map<number, Map<string, CampusOccurrence>>();
  for (const occurrence of occurrences) {
    const group =
      byJwId.get(occurrence.campus.jwId) ?? new Map<string, CampusOccurrence>();
    const key = occurrence.semesterCode + ":" + occurrence.source;
    const existing = group.get(key);
    if (
      existing &&
      JSON.stringify(existing.campus) !== JSON.stringify(occurrence.campus)
    ) {
      throw new Error(
        `Campus jwId ${occurrence.campus.jwId} has conflicting ${occurrence.source} metadata in semester ${occurrence.semesterCode}`,
      );
    }
    group.set(key, occurrence);
    byJwId.set(occurrence.campus.jwId, group);
  }
  return [...byJwId]
    .sort(([left], [right]) => left - right)
    .map(([jwId, group]) => {
      const sorted = [...group.values()].sort(
        (left, right) =>
          right.semesterCode - left.semesterCode ||
          sourcePriority(right.source) - sourcePriority(left.source) ||
          JSON.stringify(right.campus).localeCompare(
            JSON.stringify(left.campus),
          ),
      );
      return {
        jwId,
        nameCn: sorted[0].campus.nameCn,
        nameEn: sorted.find(({ campus }) => campus.nameEn)?.campus.nameEn,
        code: sorted.find(({ campus }) => campus.code)?.campus.code,
      };
    });
}

function sourcePriority(source: CampusOccurrence["source"]): number {
  return source === "catalog" ? 1 : 0;
}
