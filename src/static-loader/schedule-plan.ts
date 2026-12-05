import type { ScheduleBuild } from "./mappers";

/** Keep historical schedules compressed by section until its semester needs writing. */
export class SchedulePlan {
  private readonly sections = new Map<number, Uint8Array>();
  private readonly counts = new Map<number, number>();
  private readonly decoder = new TextDecoder();
  private page = Buffer.alloc(0);
  private used = 0;
  count = 0;

  addSection(id: number, rows: ReadonlyMap<string, ScheduleBuild>) {
    const lines = Array.from(rows.values(), (row) => JSON.stringify(row));
    const bytes = Bun.zstdCompressSync(lines.join("\n"), { level: 1 });
    if (this.page.length - this.used < bytes.length) {
      this.page = Buffer.allocUnsafe(Math.max(256 * 1024, bytes.length));
      this.used = 0;
    }
    const packed = this.page.subarray(this.used, this.used + bytes.length);
    packed.set(bytes);
    this.used += bytes.length;
    this.sections.set(id, packed);
    this.count += lines.length;
    this.counts.set(id, lines.length);
    // A section is already compacted. Release discarded source rows and
    // schedule keys periodically during multi-million-row imports.
    if (this.sections.size % 4096 === 0) Bun.gc(true);
  }

  sectionCount(id: number): number {
    return this.counts.get(id) ?? 0;
  }

  keepSections(ids: ReadonlySet<number>): void {
    for (const id of this.sections.keys()) {
      if (!ids.has(id)) {
        this.sections.delete(id);
        this.counts.delete(id);
      }
    }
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
    this.counts.delete(id);
    return lines.map((line) => {
      const row = JSON.parse(line);
      if (row.date !== undefined) row.date = new Date(row.date);
      return row as ScheduleBuild;
    });
  }
}
