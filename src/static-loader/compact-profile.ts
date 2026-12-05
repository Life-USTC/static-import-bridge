import {
  closeSync,
  mkdtempSync,
  openSync,
  readSync,
  rmdirSync,
  unlinkSync,
  writeSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const decoder = new TextDecoder("utf-8", { ignoreBOM: true });

/** Spill large documents to a private file. Only offsets survive in the plan.
 * The open file is unlinked immediately, so process interruption also cleans it up. */
export class ProfileStore {
  private readonly fd: number;
  private end = 0;

  constructor() {
    const directory = mkdtempSync(
      join(process.env.SQLITE_TMPDIR ?? tmpdir(), "bridge-profiles-"),
    );
    const path = join(directory, "payloads");
    try {
      this.fd = openSync(path, "wx+");
      unlinkSync(path);
    } finally {
      rmdirSync(directory);
    }
  }

  close(): void {
    closeSync(this.fd);
  }

  retain<T extends { payloadJson: string }>(profile: T): T {
    if (profile.payloadJson.length < 128) return profile;
    const bytes = Buffer.from(profile.payloadJson, "utf8");
    const offset = this.end;
    let written = 0;
    while (written < bytes.length) {
      const size = writeSync(
        this.fd,
        bytes,
        written,
        bytes.length - written,
        offset + written,
      );
      if (!size) throw new Error("Unable to spill profile document");
      written += size;
    }
    this.end += bytes.length;
    const length = bytes.length;
    Object.defineProperty(profile, "payloadJson", {
      enumerable: true,
      configurable: true,
      get: () => {
        const data = Buffer.allocUnsafe(length);
        let loaded = 0;
        while (loaded < length) {
          const size = readSync(
            this.fd,
            data,
            loaded,
            length - loaded,
            offset + loaded,
          );
          if (!size) throw new Error("Incomplete profile document");
          loaded += size;
        }
        return decoder.decode(data);
      },
    });
    return profile;
  }
}
