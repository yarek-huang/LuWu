// 版本号校验：发布标签与版本号共用同一套严格规则。
//
// 只接受「v + 严格的语义化版本」，且不允许 build metadata：版本号会直接进产物文件名，
// 而 `+` 在文件名里既难辨认又容易在各平台出岔子。预发布后缀（-rc.1）允许。

// 语义化版本 2.0.0 的官方正则，去掉 build metadata 一段。
const SEMVER = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*)?$/;

export function assertSemver(value, what) {
  const text = String(value ?? '');
  if (!SEMVER.test(text)) {
    throw new Error(
      `${what} 不是严格的语义化版本：${JSON.stringify(text)}；` +
        '要求形如 0.1.0 或 0.2.0-rc.1（不带 v 前缀、不带前导零、不带 + 构建元数据）',
    );
  }
  return text;
}

// 版本标签必须以 v 开头：refs/tags/v0.1.0 → 0.1.0。
export function parseReleaseTag(tag) {
  const text = String(tag ?? '');
  if (!text.startsWith('v') || text.length < 2) {
    throw new Error(`发布标签必须以 v 开头：${JSON.stringify(text)}`);
  }
  return assertSemver(text.slice(1), `标签 ${text} 去掉 v 之后的部分`);
}
