package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// bundleHead 是 bundle 里声明的一个头：一个完整提交对象与它在这个 bundle 里的名字。
type bundleHead struct {
	OID string
	Ref string
}

// distribute 把一个 git bundle 落成 allowed_root 下的一个仓库目录。
//
// 这个动作只有一种能够被核对的成功：目标目录里有一个由这次分发建立起来的仓库，
// HEAD 正好是请求固定的 OID，工作区干净，而且这个仓库的 git 目录就在这个目录里
// （它是自己的仓库，不是别人的工作树，也不是某个更大仓库的一部分）。
//
// 顺序：
//
//  1. 路径与 OID 的写法先验：非绝对路径、点段、符号链接、越出 allowed_root 的目标
//     一律拒绝。授权用的是 gitops 的规则（AllowedDirPath），不是这里另写一套前缀
//     比较；
//  2. 负载落到一个私有临时文件，边收边算 sha256；请求给了摘要就核对，不符什么都不做；
//  3. `git bundle list-heads` 必须在建任何目录之前找到指向该 OID 的分支头：一个
//     不含固定提交的 bundle 不是这次分发该用的东西；
//  4. 目标目录不存在或是空的就装；已经是一个仓库就核对（幂等，changed=false），
//     既不是仓库又不空（脏目录）就拒绝；仓库在但 HEAD 不是这个 OID、或有未提交内容、
//     或不是它自己的，都拒绝，绝不覆盖也绝不清理；
//  5. 装的时候不联网、不加 remote：bundle 里的对象直接放进新仓库，然后建分支、
//     指 HEAD、检出。落成之后再独立核实一遍（同样是第 4 步那三项），核实不过则
//     保留现场并失败。
func (n *Node) distribute(ctx context.Context, req Request, payload io.Reader, resp *Response) {
	evidence := make([]string, 0, 16)
	defer func() { resp.Evidence = evidence }()

	if _, err := checkAbsPath("allowed_root", req.Root); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	// 允许根还不存在是允许的（一台新节点上它往往还没建），但它存在时必须是个
	// 目录，而且要按解析后的真实路径比较。建根这件事推迟到目标目录已经确认在它
	// 里面之后再做：授权不通过就一个目录都不建。
	root := req.Root
	rootExists, exErr := exists(req.Root)
	if exErr != nil {
		fail(resp, CodeAgentFailed, "读不了允许根 %q: %v", req.Root, exErr)
		return
	}
	rootLink := false
	if rootExists {
		resolved, link, err := checkDir("allowed_root", req.Root)
		if err != nil {
			fail(resp, CodeBadRequest, "%v", err)
			return
		}
		root, rootLink = resolved, link
	} else {
		evidence = append(evidence, "allowed_root_missing=true")
	}
	if rootLink {
		evidence = append(evidence, "allowed_root_is_symlink=true")
	}
	if _, err := checkAbsPath("path", req.Path); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	oid := strings.ToLower(strings.TrimSpace(req.OID))
	if !validOID(oid) {
		fail(resp, CodeBadRequest, "%q 不是完整的提交对象 id", req.OID)
		return
	}
	evidence = append(evidence, "allowed_root="+root, "path="+req.Path, "oid="+oid)

	digest := strings.ToLower(strings.TrimSpace(req.SHA256))
	if digest != "" && !parseDigest(digest) {
		fail(resp, CodeDigestMissing, "%q 不是 64 位小写十六进制摘要", req.SHA256)
		return
	}

	// 负载先落到私有临时目录：这里的字节在核对完成之前不代表任何东西。
	work, err := os.MkdirTemp("", "luwu-distribute-*")
	if err != nil {
		fail(resp, CodeAgentFailed, "建不了临时目录: %v", err)
		return
	}
	defer os.RemoveAll(work)
	bundlePath := filepath.Join(work, "incoming.bundle")
	bundleFile, err := os.OpenFile(bundlePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fail(resp, CodeAgentFailed, "建不了临时文件: %v", err)
		return
	}
	size, got, copyErr := streamPayload(payload, bundleFile)
	closeErr := bundleFile.Close()
	switch {
	case errors.Is(copyErr, errEmptyPayload):
		fail(resp, CodePayloadMissing, "没有收到 bundle 的内容")
		return
	case errors.Is(copyErr, errPayloadTooLarge):
		fail(resp, CodePayloadTooLarge, "%v", copyErr)
		return
	case copyErr != nil:
		fail(resp, CodeAgentFailed, "收不了 bundle: %v", copyErr)
		return
	case closeErr != nil:
		fail(resp, CodeAgentFailed, "写不了 bundle: %v", closeErr)
		return
	}
	evidence = append(evidence, "bundle_bytes="+strconv.Itoa(int(size)))
	if digest != "" {
		evidence = append(evidence, "bundle_sha256="+got)
		if got != digest {
			fail(resp, CodeDigestMismatch, "bundle 摘要 %s 与请求给出的 %s 不符", got, digest)
			return
		}
	}

	r := n.runner(worktreeTimeout)

	// bundle 里必须有指向固定 OID 的分支头。
	heads, err := listBundleHeads(ctx, r, bundlePath)
	if err != nil {
		// 两类失败要分开报：git 起不来是这台机器的问题（git-unavailable），
		// git 起来了但说这些字节不是 bundle 是这次负载的问题（bundle-invalid）。
		// 一个坏 bundle 报成 git 不可用，会把操作员引去补装 git。
		code := CodeBundleInvalid
		if errors.Is(err, gitops.ErrGitUnavailable) {
			code = CodeGitUnavailable
		}
		fail(resp, code, "读不了 bundle: %v", err)
		return
	}
	branch, ok := branchAtOID(heads, oid)
	if !ok {
		fail(resp, CodeBundleInvalid,
			"bundle 里没有指向 %s 的分支头（只有 %s）", oid, describeHeads(heads))
		return
	}
	evidence = append(evidence, "bundle_head=refs/heads/"+branch)

	// 目标目录：授权走 gitops 的规则，之后由这里看它现在有什么。
	canonical, _, perr := gitops.AllowedDirPath(nodeOS(), root, req.Path)
	if perr != nil {
		// gitops 的路径规则给的是它自己的原因码（outside-allowed-root、
		// allowed-root-itself、parent-unresolved ……），直接沿用，不另编一套。
		fail(resp, CodePathCode(perr, CodePathRefused), "%v", perr)
		return
	}
	evidence = append(evidence, "canonical_path="+canonical)
	if link, lerr := isSymlink(canonical); lerr != nil {
		fail(resp, CodeAgentFailed, "读不了目标 %q: %v", canonical, lerr)
		return
	} else if link {
		// 目标位置上是一个符号链接：它不是"一个空目录"，而是一个指向别处的名字。
		fail(resp, CodePathRefused, "目标 %q 是符号链接，拒绝把它解引用", canonical)
		return
	}
	occupied, err := dirOccupied(canonical)
	if err != nil {
		fail(resp, CodeAgentFailed, "%v", err)
		return
	}

	if occupied {
		// 已经有一个目录在那里：只接受"就是这一次分发的结果"这一种情形。
		dist, verr := verifyDistribution(ctx, r, canonical, oid)
		if verr != nil {
			fail(resp, dist.code, "%v", verr)
			return
		}
		evidence = append(evidence, dist.evidence...)
		resp.Head, resp.Branch, resp.Dirty = oid, dist.branch, false
		resp.Distributed = &Distribution{
			Path: canonical, Branch: dist.branch, Head: oid, Changed: false, Verified: true,
		}
		evidence = append(evidence, "distribute=unchanged")
		return
	}

	// 目标目录不存在或是空的：先确认它不在别人的仓库里面，再建。
	if inside, top, ierr := insideWorkTree(ctx, r, deepestExisting(canonical)); ierr != nil {
		fail(resp, CodeGitUnavailable, "%v", ierr)
		return
	} else if inside {
		fail(resp, CodePathRefused, "目标 %q 在另一个仓库 %q 的工作树里", canonical, top)
		return
	}

	// 目标确认在授权范围内之后，才轮到建目录：先建允许根（如果它还不在），
	// 再建目标的父链。两件事都只建自己这一支，且只建不覆盖。
	if !rootExists {
		if err := os.MkdirAll(root, 0o755); err != nil {
			fail(resp, CodeAgentFailed, "建不了允许根 %q: %v", root, err)
			return
		}
		resolved, link, cerr := checkDir("allowed_root", root)
		if cerr != nil {
			fail(resp, CodeBadRequest, "建出来的允许根不可用: %v", cerr)
			return
		}
		root, rootLink = resolved, link
		evidence = append(evidence, "allowed_root_created="+root,
			"allowed_root_is_symlink="+boolText(rootLink))
		// 根现在是真实目录了，目标的规范路径以它为准重新算一次。
		again, _, perr2 := gitops.AllowedDirPath(nodeOS(), root, req.Path)
		if perr2 != nil {
			fail(resp, CodePathCode(perr2, CodePathRefused), "%v", perr2)
			return
		}
		canonical = again
		evidence = append(evidence, "canonical_path="+canonical)
	}
	parent := filepath.Dir(canonical)
	if err := ensureDirChain(parent); err != nil {
		fail(resp, CodePathRefused, "%v", err)
		return
	}

	// 在同父目录下新建一个私有暂存目录，仓库先在它里面长出来：
	// 目标的那个位置在整个过程中不会被写、不会被 reset、也不会被清理。
	// 只有核实通过之后，一次改名把它放到位置上。
	staging, err := os.MkdirTemp(parent, "."+filepath.Base(canonical)+".staging-*")
	if err != nil {
		fail(resp, CodeAgentFailed, "建不了暂存目录: %v", err)
		return
	}
	// 暂存目录的权限要交出去：MkdirTemp 给的是 0700，而它会变成使用者要用的仓库。
	if err := os.Chmod(staging, 0o755); err != nil {
		_ = os.Remove(staging)
		fail(resp, CodeAgentFailed, "设不了暂存目录的权限: %v", err)
		return
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(staging)
		}
	}()
	evidence = append(evidence, "staging="+staging)

	if err := initFromBundle(ctx, r, staging, bundlePath, branch, oid); err != nil {
		code := CodeAgentFailed
		if errors.Is(err, gitops.ErrGitUnavailable) {
			code = CodeGitUnavailable
		}
		// 这个目录是代理自己刚建的暂存区，不是谁的工作现场：它由上面的 defer
		// 删掉，失败不会在目标的父目录里留下半个仓库。
		fail(resp, code, "%v", err)
		return
	}
	// 先核实再发布：没核实过的目录不放到目标的那个位置上。
	staged, verr := verifyDistribution(ctx, r, staging, oid)
	if verr != nil {
		evidence = append(evidence, staged.evidence...)
		fail(resp, staged.code, "%v", verr)
		return
	}
	if err := os.Rename(staging, canonical); err != nil {
		// 改名失败最常见的原因是目标位置上已经有东西了（并发里的另一次分发，
		// 或者使用者在那之后放进了文件）。仍然只有"就是这一次分发的结果"才接受。
		if occupied, oerr := dirOccupied(canonical); oerr == nil && occupied {
			dist, rerr := verifyDistribution(ctx, r, canonical, oid)
			if rerr == nil {
				evidence = append(evidence, dist.evidence...)
				resp.Head, resp.Branch, resp.Dirty = oid, dist.branch, false
				resp.Distributed = &Distribution{
					Path: canonical, Branch: dist.branch, Head: oid, Changed: false, Verified: true,
				}
				evidence = append(evidence, "distribute=unchanged_after_race")
				return
			}
		}
		fail(resp, CodeAgentFailed, "发布不了 %q: %v", canonical, err)
		return
	}
	published = true

	// 发布之后再核实一次：位置变了，核实的对象也该是最终那个。
	dist, verr := verifyDistribution(ctx, r, canonical, oid)
	if verr != nil {
		// 现场保留：一个没核实通过的目录不删，留给使用者判断。
		evidence = append(evidence, dist.evidence...)
		fail(resp, dist.code, "%v", verr)
		return
	}
	evidence = append(evidence, staged.evidence...)
	evidence = append(evidence, dist.evidence...)
	resp.Head, resp.Branch, resp.Dirty = oid, dist.branch, false
	resp.Distributed = &Distribution{
		Path: canonical, Branch: dist.branch, Head: oid, Changed: true, Verified: true,
	}
	evidence = append(evidence, "distribute=created")
}

// distributionCheck 是一次核实的结果：通过了就是结论，没通过就是原因码与说明。
type distributionCheck struct {
	branch   string
	evidence []string
	code     string
}

// verifyDistribution 核实那个目录里的仓库正是这次分发的结果：归属、固定 OID、干净。
//
// 三项分开报，因为它们是三件事：仓库是不是它自己的、HEAD 是不是那个提交、工作区
// 有没有没提交的东西。任何一项不过都返回它自己的原因码，判定由调用方给出。
func verifyDistribution(ctx context.Context, r gitops.Runner, path, oid string) (distributionCheck, error) {
	out := distributionCheck{code: CodeAgentFailed}
	state, err := gitops.InspectMain(ctx, r, path)
	if err != nil {
		if errors.Is(err, gitops.ErrNotARepository) {
			out.code = CodePathNotEmpty
			return out, fmt.Errorf("目录 %q 已存在且非空，但它不是 git 仓库", path)
		}
		if errors.Is(err, gitops.ErrGitUnavailable) {
			out.code = CodeGitUnavailable
		}
		return out, err
	}
	out.branch = state.Branch
	out.evidence = append(out.evidence,
		"observed_head="+state.HeadOID, "observed_branch="+state.Branch,
		"observed_dirty="+boolText(state.Dirty), "observed_common_dir="+state.CommonDir,
		"observed_entries="+strconv.Itoa(len(state.DirtyEntries)))

	// 归属：仓库的 git 目录必须就在这个目录里。工作树（git 目录在别处）是别人的
	// 仓库的一部分，在这里落下过一次分发之后它就不再是"我们的目录"了。
	wantCommon := filepath.Join(path, ".git")
	if state.CommonDir != wantCommon {
		out.code = CodeOwnership
		return out, fmt.Errorf("%q 里的仓库不属于这个目录（git 目录在 %q，应为 %q）",
			path, state.CommonDir, wantCommon)
	}
	if state.HeadOID != oid {
		out.code = CodeHeadMismatch
		return out, fmt.Errorf("%q 的 HEAD 是 %s，不是请求固定的 %s", path, state.HeadOID, oid)
	}
	if state.Dirty {
		out.code = CodeDirDirty
		return out, fmt.Errorf("%q 的工作区不干净（%d 条未提交或未跟踪），不覆盖也不清理",
			path, len(state.DirtyEntries))
	}
	return out, nil
}

// initFromBundle 在一个空目录里建出这个 bundle 的仓库：没有 remote、不联网。
//
// 命令全部是写死的 argv，没有一条经过 shell：
//
//	git init --quiet --template=     不带模板，于是不会多出 sample 钩子
//	git bundle unbundle <file>       把 bundle 里的对象放进这个新仓库
//	git cat-file -t <oid>            必须是 commit
//	git update-ref refs/heads/<b> <oid>
//	git symbolic-ref HEAD refs/heads/<b>
//	git reset --hard <oid>           把索引与工作区落到那个提交
//
// 之所以不用 clone：clone 会把 origin 指向那个临时 bundle 文件，那个路径一会儿就
// 不存在了，留下的 remote 是个假的东西。
func initFromBundle(ctx context.Context, r gitops.Runner, dir, bundlePath, branch, oid string) error {
	if _, err := runGit(ctx, r, dir, "init", "--quiet", "--template="); err != nil {
		return err
	}
	if _, err := runGit(ctx, r, dir, "bundle", "unbundle", bundlePath); err != nil {
		return err
	}
	kind, err := runGit(ctx, r, dir, "cat-file", "-t", oid)
	if err != nil {
		return err
	}
	if strings.TrimSpace(kind.Stdout) != "commit" {
		return fmt.Errorf("bundle 里的 %s 是 %q 而不是 commit",
			oid, strings.TrimSpace(kind.Stdout))
	}
	ref := "refs/heads/" + branch
	if _, err := runGit(ctx, r, dir, "update-ref", ref, oid); err != nil {
		return err
	}
	if _, err := runGit(ctx, r, dir, "symbolic-ref", "HEAD", ref); err != nil {
		return err
	}
	if _, err := runGit(ctx, r, dir, "reset", "--hard", oid); err != nil {
		return err
	}
	return nil
}

// listBundleHeads 读 bundle 里声明的头。它不建立任何目录，也没有副作用。
func listBundleHeads(ctx context.Context, r gitops.Runner, bundlePath string) ([]bundleHead, error) {
	res, err := runGit(ctx, r, filepath.Dir(bundlePath), "bundle", "list-heads", bundlePath)
	if err != nil {
		return nil, err
	}
	var heads []bundleHead
	for _, line := range strings.Split(res.Stdout, "\n") {
		fields := strings.Fields(strings.TrimRight(line, "\r"))
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || !validOID(strings.ToLower(fields[0])) {
			return nil, fmt.Errorf("bundle 的头 %q 读不懂", oneLine(line))
		}
		heads = append(heads, bundleHead{OID: strings.ToLower(fields[0]), Ref: fields[1]})
	}
	return heads, nil
}

// BaselineRef 是中央随 bundle 一起送来的基线分支名（refs/heads/luwu-baseline）。
//
// 中央分发的是一个固定提交，不是某个项目的分支：这个仓库在节点上只是那份提交的
// 一份检出，分支名属于分发协议，不属于被分发的项目。于是同一个 bundle 里同时带着
// 别的分支时，用它来回答"这个提交在这份分发里叫什么名字"。
const BaselineRef = "refs/heads/luwu-baseline"

// branchAtOID 挑出 bundle 里指向固定 OID 的那个分支。
//
// 只认 refs/heads/*：分发的产物是一棵可派发的工作树，它要在一个分支上；tag 或
// HEAD 这样的名字不是分支。同一个 OID 上有多个分支时按名字排序取第一个，于是同一个
// bundle 每次得到同一个结果。分支名还要过 git 自己的 ref 规则。
func branchAtOID(heads []bundleHead, oid string) (string, bool) {
	var names []string
	for _, head := range heads {
		if head.OID != oid {
			continue
		}
		if !strings.HasPrefix(head.Ref, "refs/heads/") {
			continue
		}
		name := strings.TrimPrefix(head.Ref, "refs/heads/")
		if !gitops.ValidBranch(name) {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return "", false
	}
	sort.Strings(names)
	// 中央的 bundle 用固定的 refs/heads/luwu-baseline：它在，就用它，而不是按
	// 字典序挑一个恰好排在前面、语义却是别人的项目分支。
	baseline := strings.TrimPrefix(BaselineRef, "refs/heads/")
	for _, name := range names {
		if name == baseline {
			return name, true
		}
	}
	return names[0], true
}

// describeHeads 把一个 bundle 声明的头写成一行，用于说明为什么拒绝。
func describeHeads(heads []bundleHead) string {
	if len(heads) == 0 {
		return "没有任何头"
	}
	names := make([]string, 0, len(heads))
	for _, head := range heads {
		names = append(names, head.Ref+"="+head.OID)
	}
	return strings.Join(names, ", ")
}

// dirOccupied 报告一个已存在的目录里有没有东西。路径不存在算"没占用"。
func dirOccupied(path string) (bool, error) {
	info, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("读不了 %q: %w", path, err)
	case !info.IsDir():
		return false, fmt.Errorf("%q 已存在且不是目录", path)
	}
	entries, rerr := os.ReadDir(path)
	if rerr != nil {
		return false, fmt.Errorf("读不了目录 %q: %w", path, rerr)
	}
	return len(entries) > 0, nil
}

// deepestExisting 找到路径上最深的那个已经存在的祖先：要问"这里在不在别人的
// 仓库里"，得从一个真实存在的目录问起。
func deepestExisting(path string) string {
	cur := path
	for {
		if _, err := os.Lstat(cur); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur
		}
		cur = parent
	}
}

// insideWorkTree 问 git 这个目录是不是落在某个工作树里。它返回那个工作树的根。
func insideWorkTree(ctx context.Context, r gitops.Runner, dir string) (bool, string, error) {
	res, err := r.Run(ctx, dir, []string{"rev-parse", "--is-inside-work-tree"})
	if err != nil {
		return false, "", err
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "true" {
		return false, "", nil
	}
	top, terr := r.Run(ctx, dir, []string{"rev-parse", "--path-format=absolute", "--show-toplevel"})
	if terr != nil {
		return true, "", nil
	}
	return true, strings.TrimSpace(top.Stdout), nil
}

// runGit 跑一条 git 命令并要求它退出 0。非零退出码是结论，不是错误：失败时把
// 那一条命令与它的 stderr 一起说出来，判定由调用方给出。
func runGit(ctx context.Context, r gitops.Runner, dir string, argv ...string) (gitops.Result, error) {
	res, err := r.Run(ctx, dir, argv)
	if err != nil {
		return res, err
	}
	if res.ExitCode != 0 {
		return res, fmt.Errorf("git %s 退出 %d: %s",
			strings.Join(argv, " "), res.ExitCode, oneLine(res.Stderr))
	}
	return res, nil
}

// oneLine 把一段输出压成一行，用于说明。
func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// validOID 检查一个完整提交对象 id：sha1 是 40 位、sha256 是 64 位小写十六进制。
func validOID(oid string) bool {
	if len(oid) != 40 && len(oid) != 64 {
		return false
	}
	for _, r := range oid {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return true
}
