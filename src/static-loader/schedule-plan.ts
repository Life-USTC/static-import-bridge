import type { ScheduleBuild } from "./mappers";

/** Keep historical schedules compressed by section until its semester needs writing. */
export class SchedulePlan {
  private readonly sections = new Map<number, Uint8Array>();
  private readonly decoder = new TextDecoder();
  count = 0;

  addSection(id: number, rows: ReadonlyMap<string, ScheduleBuild>) {
    const lines = Array.from(rows.values(), (row) => JSON.stringify(row));
    this.sections.set(id, Bun.zstdCompressSync(lines.join("\n"), { level: 1 }));
    this.count += lines.length;
    // A section is already compacted. Release discarded source rows and
    // schedule keys periodically during multi-million-row imports.
    if (this.sections.size % 4096 === 0) Bun.gc(true);
  }

  lines(id: number): string[] {
    const bytes = this.sections.get(id);
    return bytes
      ? this.decoder.decode(Bun.zstdDecompressSync(bytes)).split("\n")
      : [];
  }

  takeRows(id: number): ScheduleBuild[] {
    const lines = this.lines(id);
    this.sections.delete(id);
    return lines.map((line) => {
      const row = JSON.parse(line);
      if (row.date !== undefined) row.date = new Date(row.date);
      return row as ScheduleBuild;
    });
  }
}
