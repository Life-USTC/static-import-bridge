const decoder = new TextDecoder("utf-8", { ignoreBOM: true });

/** Pack small compressed documents together instead of retaining one native
 * allocation (and its backing capacity) per course and section. */
export class ProfileStore {
  private page = Buffer.alloc(0);
  private used = 0;

  retain<T extends { payloadJson: string }>(profile: T): T {
    if (profile.payloadJson.length < 128) return profile;
    const bytes = Bun.zstdCompressSync(profile.payloadJson, { level: 1 });
    if (this.page.length - this.used < bytes.length) {
      this.page = Buffer.allocUnsafe(Math.max(256 * 1024, bytes.length));
      this.used = 0;
    }
    const packed = this.page.subarray(this.used, this.used + bytes.length);
    packed.set(bytes);
    this.used += bytes.length;
    Object.defineProperty(profile, "payloadJson", {
      enumerable: true,
      configurable: true,
      get: () => decoder.decode(Bun.zstdDecompressSync(packed)),
    });
    return profile;
  }
}
