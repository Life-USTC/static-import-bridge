const decoder = new TextDecoder("utf-8", { ignoreBOM: true });

/** Keep retained documents compact; callers still see the exact JSON text. */
export function compactProfile<T extends { payloadJson: string }>(profile: T): T {
  if (profile.payloadJson.length < 4096) return profile;
  const compressed = Bun.zstdCompressSync(profile.payloadJson, { level: 1 });
  Object.defineProperty(profile, "payloadJson", {
    enumerable: true,
    configurable: true,
    get: () => decoder.decode(Bun.zstdDecompressSync(compressed)),
  });
  return profile;
}
