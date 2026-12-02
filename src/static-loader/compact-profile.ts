import { deflateSync, inflateSync } from "node:zlib";

/** Keep retained documents compact; callers still see the exact JSON text. */
export function compactProfile<T extends { payloadJson: string }>(profile: T): T {
  if (profile.payloadJson.length < 4096) return profile;
  const compressed = deflateSync(profile.payloadJson, { level: 1 });
  Object.defineProperty(profile, "payloadJson", {
    enumerable: true,
    configurable: true,
    get: () => inflateSync(compressed).toString("utf8"),
  });
  return profile;
}
