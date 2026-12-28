package nodeagent

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// errArchive 是一条不可接受的归档条目：越界、不是普通文件、或写不进去。
var errArchive = errors.New("归档条目不可用")

// maxArchiveEntries 与 maxArchiveBytes：一个工具链归档不会有无穷多条目。
const (
	maxArchiveEntries = 100_000
	maxArchiveBytes   = 4 << 30
)

// extractTar 把一个 tar 工具链解进 dest（dest 是一个新建的空目录）。
//
// 这里不直接用 tar 的路径拼文件系统路径：归档内容是中央送来的字节，条目名里
// 可以有任何东西——绝对路径、`..`、指向 /etc 的符号链接、一个设备节点。规则是
// 只放行两类条目，其余全部拒绝（拒绝整个归档，不是跳过那一条）：
//
//   - 目录：解到 dest 之下的同名目录；
//   - 普通文件：解到 dest 之下的同名文件，权限只保留 0755/0644 这一层
//     （去掉组与其他人的写位，setuid/setgid 位不存在）。
//
// 条目名必须是相对路径，逐段非空、非 `.`、非 `..`，不许带反斜杠（换到 Windows 上
// 它就是路径分隔符，而这里的判断是按 POSIX 写的），不许以 `/` 开头或结尾。符号
// 链接、硬链接、设备、FIFO 一律拒绝：工具链里没有必要出现它们，而它们每一种都能
// 把写入引到 dest 之外。
//
// dest 是刚建的空目录，所以"之前解出的条目"不会被别的条目借道：唯一能写到 dest
// 之外的方式是条目名里有 `..` 或绝对路径，两者在写入前就被拒绝了。
func extractTar(archive, dest string) (int, error) {
	f, err := os.Open(archive)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	tr := tar.NewReader(f)
	seen := map[string]bool{}
	entries := 0
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return entries, fmt.Errorf("%w: 归档读不了: %v", errArchive, err)
		}
		entries++
		if entries > maxArchiveEntries {
			return entries, fmt.Errorf("%w: 条目多于 %d", errArchive, maxArchiveEntries)
		}
		name, nerr := archiveEntryName(hdr.Name)
		if nerr != nil {
			return entries, nerr
		}
		if seen[name] {
			// 同名条目出现两次时，后一条会改写前一条：一个包里不该有两份同名的
			// 东西，直接拒绝而不是猜以哪一份为准。
			return entries, fmt.Errorf("%w: 条目 %q 出现了两次", errArchive, hdr.Name)
		}
		seen[name] = true
		if name == markerName {
			// 这个位置留给代理自己的记录，包不许占用。
			return entries, fmt.Errorf("%w: 条目 %q 是保留名", errArchive, hdr.Name)
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if !insideDest(dest, target) {
			return entries, fmt.Errorf("%w: 条目 %q 落在解包目录之外", errArchive, hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return entries, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 {
				return entries, fmt.Errorf("%w: 条目 %q 的大小是负的", errArchive, hdr.Name)
			}
			total += hdr.Size
			if total > maxArchiveBytes {
				return entries, fmt.Errorf("%w: 解开后超过 %d 字节", errArchive, int64(maxArchiveBytes))
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return entries, err
			}
			if err := writeArchiveFile(target, tr, hdr); err != nil {
				return entries, err
			}
		default:
			return entries, fmt.Errorf("%w: 条目 %q 的类型 %q 不被接受（只收普通文件与目录）",
				errArchive, hdr.Name, string(hdr.Typeflag))
		}
	}
	return entries, nil
}

// writeArchiveFile 写一个普通文件条目。写之前先以 O_EXCL 建文件：同名文件不该
// 存在（上面的重复检查已经挡过一遍），而 O_EXCL 让"存在就覆盖"这种可能在这里
// 也没有。
func writeArchiveFile(target string, tr io.Reader, hdr *tar.Header) error {
	mode := os.FileMode(hdr.Mode) & 0o777
	mode &^= 0o022 // 去掉组与其他人的写位
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	written, cerr := io.Copy(file, io.LimitReader(tr, hdr.Size))
	if cerr == nil && written != hdr.Size {
		cerr = fmt.Errorf("条目 %q 实际 %d 字节，声称 %d 字节", hdr.Name, written, hdr.Size)
	}
	if cerr == nil {
		cerr = file.Chmod(mode)
	}
	if closeErr := file.Close(); cerr == nil {
		cerr = closeErr
	}
	if cerr != nil {
		_ = os.Remove(target)
		return cerr
	}
	return nil
}

// archiveEntryName 检查并规范化一个条目名。它返回的是干净的、以 `/` 分隔的相对
// 路径；任何需要"修好"的名字都直接拒绝——把 `a/../b` 规范化成 `b` 就等于放行一个
// 写着越界的条目，下一次它可能就是 `../../etc/x`。
func archiveEntryName(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("%w: 条目名为空", errArchive)
	}
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: 条目名里有 NUL", errArchive)
	}
	if strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("%w: 条目 %q 带反斜杠", errArchive, raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("%w: 条目 %q 是绝对路径", errArchive, raw)
	}
	trimmed := strings.TrimSuffix(raw, "/")
	if trimmed == "" {
		return "", fmt.Errorf("%w: 条目名 %q 只有分隔符", errArchive, raw)
	}
	for _, part := range strings.Split(trimmed, "/") {
		switch {
		case part == "":
			return "", fmt.Errorf("%w: 条目 %q 有空段", errArchive, raw)
		case part == ".", part == "..":
			return "", fmt.Errorf("%w: 条目 %q 带 %q 段", errArchive, raw, part)
		case len(part) > 255:
			return "", fmt.Errorf("%w: 条目 %q 的段过长", errArchive, raw)
		}
	}
	return trimmed, nil
}

// insideDest 复核一次：合出来的路径必须真的在 dest 之下（dest 已是绝对路径）。
// 条目名的规则已经保证了这一点，这里是第二道核对：路径规则太容易在改动中漏掉
// 一条，而这两行代价可以忽略。
func insideDest(dest, target string) bool {
	rel, err := filepath.Rel(dest, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == "" || filepath.IsAbs(rel) {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
