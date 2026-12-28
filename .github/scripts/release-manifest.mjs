// 发布矩阵：一处定义。构建、打包与汇总校验都从这里读，工作流里的 matrix 只是它的影子
// （静态校验 internal/ci 会逐条核对两边一致）。
//
// runner 只用 GitHub 公开的标准运行器：ubuntu-24.04 / windows-2025 / macos-26-intel——不用
// 大包自托管运行器，也不用预览版镜像。两个架构共用一个运行器，非本地架构交叉打包：
//   - macOS x64：在 Intel（x64）的 macos-26-intel 上原生打包；
//   - macOS arm64：在同一个 macos-26-intel 上交叉打包，electron-builder 自己去取 arm64 的
//     Electron；
//   - Linux arm64：在 x64 的 ubuntu-24.04 上打包，Go 交叉编译 + electron-builder 交叉组装。
//
// os 同时就是 electron-builder 的平台开关（--mac / --win / --linux）。

export const RELEASE_TARGETS = [
  { runner: 'macos-26-intel', os: 'mac', arch: 'arm64', goos: 'darwin', goarch: 'arm64', installers: ['dmg', 'zip'] },
  { runner: 'macos-26-intel', os: 'mac', arch: 'x64', goos: 'darwin', goarch: 'amd64', installers: ['dmg', 'zip'] },
  { runner: 'windows-2025', os: 'win', arch: 'x64', goos: 'windows', goarch: 'amd64', installers: ['nsis', 'zip'] },
  { runner: 'ubuntu-24.04', os: 'linux', arch: 'x64', goos: 'linux', goarch: 'amd64', installers: ['AppImage', 'deb'] },
  { runner: 'ubuntu-24.04', os: 'linux', arch: 'arm64', goos: 'linux', goarch: 'arm64', installers: ['AppImage', 'deb'] },
];

// electron-builder 各安装器目标的产物后缀。
export const INSTALLER_EXTENSIONS = {
  dmg: 'dmg',
  zip: 'zip',
  nsis: 'exe',
  AppImage: 'AppImage',
  deb: 'deb',
};

// 汇总产物的文件名。校验脚本按它精确比对：多一个、少一个都算失败。
export const CHECKSUM_FILE = 'SHA256SUMS';

export function findTarget(os, arch) {
  const target = RELEASE_TARGETS.find((candidate) => candidate.os === os && candidate.arch === arch);
  if (!target) {
    const known = RELEASE_TARGETS.map((candidate) => `${candidate.os}-${candidate.arch}`).join('、');
    throw new Error(`不支持的平台组合 ${os}-${arch}；只支持 ${known}`);
  }
  return target;
}

// 平台组合来自命令行 --os/--arch，或环境变量 TARGET_OS/TARGET_ARCH。
// 工作流一律走环境变量：三种运行器的 shell 展开环境变量的写法各不相同，能不用命令行
// 参数就不用，脚本本身也就没有引号问题。
export function requestedTarget(argv, env) {
  const options = {};
  for (let index = 0; index < argv.length; index += 2) {
    const key = argv[index];
    const value = argv[index + 1];
    if (key !== '--os' && key !== '--arch') {
      throw new Error(`未知参数 ${key}；只接受 --os 与 --arch`);
    }
    if (value === undefined) {
      throw new Error(`参数 ${key} 缺少取值`);
    }
    options[key.slice(2)] = value;
  }
  return findTarget(options.os ?? env.TARGET_OS ?? '', options.arch ?? env.TARGET_ARCH ?? '');
}

// 独立 Web 服务的产物名用 Go 的 os/arch 三元组，与桌面端的 electron 叫法区分开。
export function serverArchiveName(target, version) {
  const extension = target.goos === 'windows' ? 'zip' : 'tar.gz';
  return `luwu-${version}-${target.goos}-${target.goarch}.${extension}`;
}

export function serverBinaryName(target) {
  return target.goos === 'windows' ? 'luwu.exe' : 'luwu';
}

// 托管节点的独立节点工具归档：只有 Linux（amd64 / arm64）有——托管节点只支持这两个平台，
// 节点工具 cmd/luwu-node 也只按这两个目标发布。名字里的平台架构用 Go 的 os/arch 三元组，
// 与服务包同一个叫法；前缀 luwu-node- 让它在清单里一眼可分（服务包是 luwu-<版本>-…）。
export const NODE_ARCHIVE_PREFIX = 'luwu-node-';

// 节点工具归档里的可执行文件名（与 DIR/packages/linux-<arch>/luwu-node 同名）。
export const NODE_BINARY_NAME = 'luwu-node';

export function hasNodeArchive(target) {
  return target.goos === 'linux';
}

export function nodeArchiveName(target, version) {
  if (!hasNodeArchive(target)) {
    throw new Error(`${target.os}-${target.arch} 不发布节点工具归档：只有 Linux amd64 / arm64 有`);
  }
  return `${NODE_ARCHIVE_PREFIX}${version}-${target.goos}-${target.goarch}.tar.gz`;
}

export function isNodeArchive(name) {
  return name.startsWith(NODE_ARCHIVE_PREFIX) && name.endsWith('.tar.gz');
}

// 离线说明文档包的名字。五个平台的内容完全相同（同版本、同提交的 docs/），所以名字里只有
// 版本号，不带平台与架构：每个平台的 artifact 都带一份同名包，汇总时按内容核对后只留一份。
export const GUIDE_PREFIX = 'luwu-guide-';

export function guideArchiveName(version) {
  return `${GUIDE_PREFIX}${version}.tar.gz`;
}

export function isGuideArchive(name) {
  return name.startsWith(GUIDE_PREFIX) && name.endsWith('.tar.gz');
}

// 每个平台上传的 artifact 名字（build.yml 里的 `name: luwu-${{ matrix.os }}-${{ matrix.arch }}`）。
export function platformArtifactName(target) {
  return `luwu-${target.os}-${target.arch}`;
}

// electron-builder 的 artifactName 模板。
//
// 版本号、平台、架构全部在这里写死成字面量，只留 ${ext} 给 electron-builder 填：
// 它的默认命名对 x64 会省略 -x64（macOS 上就成了 LuWu-0.1.0.dmg 与
// LuWu-0.1.0-arm64.dmg 并存），既分不清架构，也可能让两个架构抢同一个文件名。
export function desktopArtifactPattern(target, version) {
  return `LuWu-${version}-${target.os}-${target.arch}.\${ext}`;
}

export function desktopArtifactNames(target, version) {
  return target.installers.map((installer) => {
    const extension = INSTALLER_EXTENSIONS[installer];
    if (!extension) {
      throw new Error(`安装器目标 ${installer} 没有登记扩展名`);
    }
    return `LuWu-${version}-${target.os}-${target.arch}.${extension}`;
  });
}

// 单个平台应当产出的全部文件（服务包 + 桌面安装器 + Linux 上的节点工具归档），按名字排序。
export function platformFileNames(target, version) {
  const names = [serverArchiveName(target, version), ...desktopArtifactNames(target, version)];
  if (hasNodeArchive(target)) {
    names.push(nodeArchiveName(target, version));
  }
  return names.sort();
}

// 一次发布应当齐套的全部产物（不含 SHA256SUMS），按名字排序。
//
// 17 件平台产物（mac 2 个平台 × 3 件、win 1 个平台 × 3 件、linux 2 个平台 × 4 件——Linux
// 多一件节点工具归档）+ 1 件通用离线说明包：说明包里只有 docs/，五个平台内容一致，
// 所以只在汇总后的发布里留一份。
export function releaseFileNames(version) {
  const names = [];
  for (const target of RELEASE_TARGETS) {
    names.push(...platformFileNames(target, version));
  }
  names.push(guideArchiveName(version));
  return names.sort();
}
