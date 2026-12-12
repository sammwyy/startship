export const runtimeLogBytes = 256 * 1024;
export const runtimeLogLines = 2_000;

export function boundRuntimeLog(log: string): string {
  let bytes = 0;
  let lines = log.endsWith("\n") ? 0 : 1;
  let start = log.length;
  for (let i = start - 1; i >= 0;) {
    const unit = log.charCodeAt(i);
    if (unit === 10 && ++lines > runtimeLogLines) break;
    const pair =
      unit >= 0xdc00 &&
      unit <= 0xdfff &&
      log.charCodeAt(i - 1) >= 0xd800 &&
      log.charCodeAt(i - 1) <= 0xdbff;
    bytes += pair ? 4 : unit < 0x80 ? 1 : unit < 0x800 ? 2 : 3;
    if (bytes > runtimeLogBytes) break;
    start = i - (pair ? 1 : 0);
    i = start - 1;
  }
  return log.slice(start);
}
