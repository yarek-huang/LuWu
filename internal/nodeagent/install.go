package nodeagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MaxPayload 是一个安装包或 bundle 的大小上限。超过它的负载不是受管工具包，也不是
// 一个仓库的分发，读到上限即停：代理不会为一段不知多长的输入一直写下去。
const MaxPayload = 512 << 20

// markerName 是解出来的工具链根上的记录文件，写明这一棵树是哪个版本、哪个摘要。
// 它在解包时写入并随目录一起改名，于是"这棵树是不是那个摘要"能在不解整个包的情况
// 下回答；包本身不许带这个名字。
const markerName = ".luwu-package.json"

var (
	errEmptyPayload     = errors.New("负载是空的")
	errPayloadTooLarge  = fmt.Errorf("负载超过上限 %d 字节", int64(MaxPayload))
	errPackageUnusable  = errors.New("包内容不可用")
	errNothingToInstall = errors.New("没有可安装的内容")
)

// install 校验并安装一个受管工具包。
//
// 顺序是刻意定死的，而且在任何写入之前完成全部便宜又能拒绝的检查：
//
//  1. 包名、版本、摘要、形态合法（hc 固定 0.1.23；安装必须带摘要，没有摘要就没有
//     可验证的离线包）；
//  2. 负载字节边收边算 sha256，摘要不符就一个字节都不落地；
//  3. 同一版本同一摘要已经装好，就什么都不写，报 changed=false（幂等）；同一版本
//     另一个摘要则拒绝，绝不覆盖（版本与内容绑死）；
//  4. 解包只接受普通文件与目录，条目不许带绝对路径、点段或反斜杠；git 这类工具链
//     解进 toolchains/<package>/<version>/，bin/<package> 指向它；
//  5. 装完再问一次工具的版本，问不到就说明这个包在这台机器上跑不起来，此时原地
//     删除刚解出来的东西并失败——这与"失败保留现场"不冲突：刚写下的半成品不是现场。
func (n *Node) install(ctx context.Context, req Request, payload io.Reader, resp *Response) {
	evidence := make([]string, 0, 16)
	defer func() { resp.Evidence = evidence }()

	pkg := strings.TrimSpace(req.Package)
	pinned, known := managedPackages[pkg]
	if !known {
		fail(resp, CodeUnknownPackage, "不认识的受管包 %q", req.Package)
		return
	}
	version := strings.TrimSpace(req.Version)
	if !parseVersion(version) {
		fail(resp, CodeVersionRefused, "%q 不是可写的版本号（只允许字母数字与 . _ + -）", req.Version)
		return
	}
	if pinned != "" && version != pinned {
		fail(resp, CodeVersionRefused, "包 %s 的版本固定为 %s，不接受 %s", pkg, pinned, version)
		return
	}
	digest := strings.ToLower(strings.TrimSpace(req.SHA256))
	if digest == "" {
		fail(resp, CodeDigestMissing, "安装必须有 sha256 摘要：没有摘要就没有可验证的离线包")
		return
	}
	if !parseDigest(digest) {
		fail(resp, CodeDigestMissing, "%q 不是 64 位小写十六进制摘要", req.SHA256)
		return
	}
	format, ferr := installFormat(req.Format, pkg)
	if ferr != nil {
		fail(resp, CodeFormatRefused, "%v", ferr)
		return
	}
	evidence = append(evidence, "package="+pkg, "version="+version, "format="+format,
		"sha256="+digest)

	home, err := n.home()
	if err != nil {
		fail(resp, CodeAgentFailed, "%v", err)
		return
	}
	root, err := ensureDirUnder(home, filepath.Join(".local", "share", "luwu"))
	if err != nil {
		fail(resp, CodePathRefused, "%v", err)
		return
	}
	binDir, err := ensureDirUnder(root, "bin")
	if err != nil {
		fail(resp, CodePathRefused, "%v", err)
		return
	}
	stateDir, err := ensureDirUnder(root, "state")
	if err != nil {
		fail(resp, CodePathRefused, "%v", err)
		return
	}
	entryPath := filepath.Join(binDir, pkg)
	evidence = append(evidence, "entry="+entryPath)

	// 负载落到哪儿：文件包就在 bin 里的临时名（同一文件系统，改名是原子的），
	// 工具链包在它自己的 toolchains/<package>/ 下。
	incomingDir := binDir
	pkgToolsDir := ""
	if format == FormatTar {
		toolchainsDir, terr := ensureDirUnder(root, "toolchains")
		if terr != nil {
			fail(resp, CodePathRefused, "%v", terr)
			return
		}
		pkgToolsDir, terr = ensureDirUnder(toolchainsDir, pkg)
		if terr != nil {
			fail(resp, CodePathRefused, "%v", terr)
			return
		}
		incomingDir = pkgToolsDir
	}
	tmp, err := os.CreateTemp(incomingDir, "."+pkg+".incoming-*")
	if err != nil {
		fail(resp, CodeAgentFailed, "建不了临时文件: %v", err)
		return
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()

	size, got, err := streamPayload(payload, tmp)
	closeErr := tmp.Close()
	switch {
	case errors.Is(err, errEmptyPayload):
		fail(resp, CodePayloadMissing, "没有收到包的内容")
		return
	case errors.Is(err, errPayloadTooLarge):
		fail(resp, CodePayloadTooLarge, "%v", err)
		return
	case err != nil:
		fail(resp, CodeAgentFailed, "收不了包的内容: %v", err)
		return
	case closeErr != nil:
		fail(resp, CodeAgentFailed, "写不了包的内容: %v", closeErr)
		return
	}
	evidence = append(evidence, "payload_bytes="+strconv.Itoa(int(size)), "payload_sha256="+got)
	if got != digest {
		fail(resp, CodeDigestMismatch, "负载摘要 %s 与请求给出的 %s 不符，什么都没装", got, digest)
		return
	}

	// 幂等：同一版本、同一摘要、同一形态，且入口真的还在，就到此为止。
	if rec, ok := readInstallRecord(home, pkg); ok {
		evidence = append(evidence, "record_version="+rec.Version, "record_sha256="+rec.SHA256)
		if rec.Version == version && rec.SHA256 != digest {
			fail(resp, CodeVersionConflict,
				"版本 %s 已经以摘要 %s 装过，不接受另一个摘要 %s", version, rec.SHA256, digest)
			return
		}
		if rec.Version == version && rec.SHA256 == digest && rec.Format == format &&
			entryMatches(home, pkg, version, format, digest) {
			resp.Install = &Installation{
				Package: pkg, Version: version, Path: entryPath, SHA256: digest,
				Format: format, Changed: false, Verified: true,
			}
			n.probeInto(ctx, home, resp, &evidence)
			evidence = append(evidence, "install=unchanged install_path="+root)
			return
		}
	}

	var changed bool
	switch format {
	case FormatTar:
		changed, err = n.installTar(ctx, home, pkg, version, digest, tmpPath, pkgToolsDir, binDir, &evidence)
	default:
		changed, err = n.installFile(ctx, home, pkg, tmpPath, entryPath)
	}
	if err != nil {
		// 失败分两类：本机环境出错是 agent-failed，包本身不可用是 package-invalid。
		// 两类都不留下半成品：lambda 里已经把自己刚写下的东西清掉。
		code := CodeAgentFailed
		if errors.Is(err, errPackageUnusable) {
			code = CodePackageInvalid
		}
		fail(resp, code, "%v", err)
		return
	}
	// 文件包：临时文件已经改名成了入口，不能再由 defer 删掉。
	// 工具链包：临时文件就是那份 tar，装完之后它没有任何用处，交给 defer 删掉
	// （留在 toolchains/<package>/ 里会是一份没人再看的整包副本）。
	if format == FormatFile {
		keep = true
	}

	rec := installRecord{
		Package: pkg, Version: version, SHA256: digest, Format: format,
		Path: entryPath, InstalledAt: n.now().Format("2006-01-02T15:04:05Z07:00"),
	}
	if err := writeInstallRecord(stateDir, pkg, rec); err != nil {
		fail(resp, CodeAgentFailed, "写不了安装记录: %v", err)
		return
	}
	resp.Install = &Installation{
		Package: pkg, Version: version, Path: entryPath, SHA256: digest,
		Format: format, Changed: changed, Verified: true,
	}
	n.probeInto(ctx, home, resp, &evidence)
	evidence = append(evidence, "install_path="+root+" install_changed="+boolText(changed))
}

// installFormat 决定负载形态：请求里写了就按它，没写则 git 是工具链 tar，
// 其余是单个可执行文件。
func installFormat(raw, pkg string) (string, error) {
	switch f := strings.ToLower(strings.TrimSpace(raw)); f {
	case "":
		if pkg == PackageGit {
			return FormatTar, nil
		}
		return FormatFile, nil
	case FormatFile, FormatTar:
		return f, nil
	default:
		return "", fmt.Errorf("不认识的 format %q（只有 %s / %s）", raw, FormatFile, FormatTar)
	}
}

// streamPayload 把负载写进 w，边写边算 sha256。
//
// 读到上限就停：limit+1 那个字节被读到即说明负载超过上限，此时不再继续读下去。
// 一个字节都没有也是错误——"没收到包"和"收到一个空包"都不是可以继续的情形。
func streamPayload(r io.Reader, w io.Writer) (size int64, digest string, err error) {
	h := sha256.New()
	src := io.TeeReader(io.LimitReader(r, int64(MaxPayload)+1), h)
	n, cerr := io.Copy(w, src)
	if cerr != nil {
		return n, "", cerr
	}
	if n == 0 {
		return 0, "", errEmptyPayload
	}
	if n > int64(MaxPayload) {
		return n, "", errPayloadTooLarge
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// installFile 把已核对摘要的负载装成 bin/<package>：权限给 0755，改名是原子的，
// 于是入口要么是旧的、要么是新的，不会出现半个文件。
//
// 提交之前先跑一次 --version：一个在这台机器上跑不起来的二进制（架构不对、
// 起不来）不该被报告成装好了。
func (n *Node) installFile(ctx context.Context, home, pkg, tmpPath, entryPath string) (bool, error) {
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return false, err
	}
	if err := smokeCheck(ctx, home, pkg, tmpPath); err != nil {
		return false, err
	}
	if err := os.Rename(tmpPath, entryPath); err != nil {
		return false, fmt.Errorf("装不了 %s: %w", entryPath, err)
	}
	return true, nil
}

// installTar 把工具链包解进 toolchains/<package>/<version>/，再让 bin/<package>
// 指向其中的 bin/<package>。
//
// 解包先进 staging 目录（同父目录下的临时名），一切核完才改名到 <version>；
// 中途失败只删 staging，那个版本号的位置仍然是空的，下次重试不会撞上半个工具链。
func (n *Node) installTar(ctx context.Context, home, pkg, version, digest, tmpPath, pkgToolsDir, binDir string,
	evidence *[]string) (bool, error) {
	final := filepath.Join(pkgToolsDir, version)
	if free, err := exists(final); err != nil {
		return false, err
	} else if free {
		// 目录已经在：只有它带着同一个摘要的记录时才可以接着用（上一次在改名前
		// 或建链接前失败）。摘要不同就是这个版本被换过内容，拒绝，不覆盖。
		if rec, ok := readMarker(filepath.Join(final, markerName)); !ok || rec.SHA256 != digest {
			return false, fmt.Errorf("工具链目录 %q 已存在，且不是这个摘要装的", final)
		}
		*evidence = append(*evidence, "toolchain=reused path="+final)
		if err := n.linkEntry(pkg, version, binDir); err != nil {
			return false, err
		}
		return true, nil
	}

	staging, err := os.MkdirTemp(pkgToolsDir, ".staging-*")
	if err != nil {
		return false, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(staging)
		}
	}()
	count, err := extractTar(tmpPath, staging)
	if err != nil {
		return false, fmt.Errorf("%w: %v", errPackageUnusable, err)
	}
	entry := filepath.Join(staging, "bin", pkg)
	if !isExecutable(entry) {
		return false, fmt.Errorf("%w: 包里没有可执行的 bin/%s", errPackageUnusable, pkg)
	}
	if err := smokeCheck(ctx, home, pkg, entry); err != nil {
		return false, err
	}
	marker, _ := json.Marshal(installRecord{
		Package: pkg, Version: version, SHA256: digest, Format: FormatTar,
		Path: filepath.Join("bin", pkg), InstalledAt: n.now().Format("2006-01-02T15:04:05Z07:00"),
	})
	if err := os.WriteFile(filepath.Join(staging, markerName), marker, 0o644); err != nil {
		return false, err
	}
	*evidence = append(*evidence, "toolchain_entries="+strconv.Itoa(count), "toolchain="+final)
	if err := os.Rename(staging, final); err != nil {
		return false, fmt.Errorf("解不了工具链到 %q: %w", final, err)
	}
	committed = true
	if err := n.linkEntry(pkg, version, binDir); err != nil {
		// 链接没建成：把刚解出来的目录删掉，不留一个没人指向的工具链。
		_ = os.RemoveAll(final)
		return false, err
	}
	return true, nil
}

// linkEntry 让 bin/<package> 指向工具链里的入口：一个相对链接，先建成临时名再改名，
// 于是入口不会短暂地不存在。
func (n *Node) linkEntry(pkg, version, binDir string) error {
	target := filepath.Join("..", "toolchains", pkg, version, "bin", pkg)
	link := filepath.Join(binDir, pkg)
	tmp, err := os.CreateTemp(binDir, "."+pkg+".link-*")
	if err != nil {
		return err
	}
	tmpLink := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(tmpLink)
	if err := os.Symlink(target, tmpLink); err != nil {
		return fmt.Errorf("建不了入口链接: %w", err)
	}
	if err := os.Rename(tmpLink, link); err != nil {
		_ = os.Remove(tmpLink)
		return fmt.Errorf("装不了入口 %s: %w", link, err)
	}
	return nil
}

// smokeCheck 在提交之前问一次工具的版本：跑不起来就说明这个包在这台机器上用不了。
//
// 只问 git 与 codex——它们有公认的 --version。hc 首站只用它自己的 connect 子命令，
// luwu-node 则是这个代理自己，两者都不在这里猜一个命令行。
func smokeCheck(ctx context.Context, home, pkg, path string) error {
	if pkg != PackageGit && pkg != PackageCodex {
		return nil
	}
	if _, ok := askVersion(ctx, home, path, pkg); !ok {
		return fmt.Errorf("%w: %s 在这台机器上跑不起来（%s --version 失败）", errPackageUnusable, pkg, filepath.Base(path))
	}
	return nil
}

// entryMatches 报告 bin/<package> 现在是不是这个版本、这个摘要、这个形态装出来的。
//
// 文件包直接核内容摘要：装好之后被人换掉的文件不该继续被当作"已装好"。
// 工具链包核目录上的记录与链接目标：这是"解出来的那棵树还是那棵树"的凭据。
func entryMatches(home, pkg, version, format, digest string) bool {
	entry := filepath.Join(BinDir(home), pkg)
	if format == FormatTar {
		info, err := os.Lstat(entry)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return false
		}
		target, terr := os.Readlink(entry)
		if terr != nil {
			return false
		}
		if filepath.Clean(target) != filepath.Join("..", "toolchains", pkg, version, "bin", pkg) {
			return false
		}
		toolchain := filepath.Join(filepath.Dir(entry), "..", "toolchains", pkg, version)
		rec, ok := readMarker(filepath.Join(toolchain, markerName))
		return ok && rec.SHA256 == digest && rec.Version == version && isExecutable(entry)
	}
	info, err := os.Lstat(entry)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if info.Mode().Perm()&0o111 == 0 {
		return false
	}
	got, herr := fileSHA256(entry)
	return herr == nil && got == digest
}

// readMarker 读工具链目录上的记录。
func readMarker(path string) (installRecord, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return installRecord{}, false
	}
	var rec installRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return installRecord{}, false
	}
	return rec, true
}

// fileSHA256 算一个文件的内容摘要。
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, int64(MaxPayload)+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeInstallRecord 记下这次安装。先写临时名再改名，于是记录不会出现半个。
func writeInstallRecord(stateDir, pkg string, rec installRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(stateDir, "."+pkg+".record-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, recordPath(stateDir, pkg)); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
