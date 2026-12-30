package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// prepare 用这台机器自己的 gitops 规则建立一次尝试的工作树。
//
// 判定全部留给 gitops.PrepareWorktree：成功就成功，失败就失败，这里不重做它的
// 判断，也不用更宽松的条件替它收下。Worktree 落在哪、有没有越出 allowed_root、
// 分支是不是新的、主副本有没有被改动，都由那一个函数一起给出结论与证据行。
//
// 在这里、在调用 gitops 之前必须先做的只有几件事：把路径写法本身看一遍，
// 把请求自己带的根看懂，并且确认主副本（连同它的 .git 元数据）在这台机器上的
// 真实位置就落在允许根里。这几件都是"在问 git 之前就能回答、也只有在这里才回答
// 得了"的事：gitops 的判定只处理工作树落在哪，它不知道这次请求是从哪个根送来的，
// 也不知道一个仓库的主副本原本该待在授权范围里。
func (n *Node) prepare(ctx context.Context, req Request, resp *Response) {
	evidence := make([]string, 0, 8)
	defer func() { resp.Evidence = evidence }()

	plan := req.Prepare
	// 允许根：写法合法，而且真的在这台机器上（它不存在就没有"授权范围"可言）。
	if _, err := checkAbsPath("allowed_root", plan.AllowedRoot); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	root, rootLink, err := checkDir("allowed_root", plan.AllowedRoot)
	if err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	// 请求上的根：中央（manager）总会把它登记的那个根填进来，直接调用代理的
	// 旧请求可以留空。给了就必须与这份计划里的允许根是同一个——一次请求不能带
	// 着两个根，一个用来授权、一个用来干活。
	if req.Root != "" {
		if _, err := checkAbsPath("root", req.Root); err != nil {
			fail(resp, CodeBadRequest, "%v", err)
			return
		}
		if req.Root != plan.AllowedRoot {
			fail(resp, CodeBadRequest, "请求的根目录 %q 与 prepare 的允许根 %q 不是同一个",
				req.Root, plan.AllowedRoot)
			return
		}
		evidence = append(evidence, "request_root="+req.Root)
	}
	// 主副本：写法合法，真的是一个目录，而且解析链接之后的真实路径仍在允许根里。
	if _, err := checkAbsPath("main_path", plan.MainPath); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	main, mainLink, err := checkDir("main_path", plan.MainPath)
	if err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	if _, _, perr := gitops.AllowedDirPath(nodeOS(), root, main); perr != nil {
		evidence = append(evidence, "main_path_refused="+main)
		fail(resp, CodePathCode(perr, CodePathRefused),
			"主副本 %q 的真实路径 %q 不在允许根 %q 之内：%v", plan.MainPath, main, root, perr)
		return
	}
	// 主副本的 git 元数据也要在允许根里：.git 可能是指到别处的链接，也可能是一个
	// 写着 "gitdir: …" 的文件，两者都会把整棵仓库的元数据放到没人授权的目录里。
	meta, gerr := mainGitMetadata(main)
	if gerr != nil {
		if errors.Is(gerr, gitops.ErrNotARepository) {
			evidence = append(evidence, "main_git_metadata=absent")
			fail(resp, CodePathCode(gerr, "not-a-repository"), "主副本 %q 上面没有 .git", plan.MainPath)
			return
		}
		fail(resp, CodePathRefused, "%v", gerr)
		return
	}
	if _, _, perr := gitops.AllowedDirPath(nodeOS(), root, meta); perr != nil {
		evidence = append(evidence, "main_git_metadata="+meta)
		fail(resp, CodePathCode(perr, CodePathRefused),
			"主副本 %q 的 git 元数据 %q 不在允许根 %q 之内", plan.MainPath, meta, root)
		return
	}
	// 工作树目录：写法合法（它现在还不必存在）。
	if _, err := checkAbsPath("worktree_path", plan.WorktreePath); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	evidence = append(evidence, "allowed_root="+root, "main_path="+main,
		"worktree_path="+plan.WorktreePath,
		"allowed_root_is_symlink="+boolText(rootLink),
		"main_path_is_symlink="+boolText(mainLink),
		"main_git_metadata="+meta)

	// 节点自己的 OS 决定路径大小写规则；中央没写就用这台机器的真实值。
	if plan.NodeOS == "" {
		plan.NodeOS = nodeOS()
		evidence = append(evidence, "node_os="+plan.NodeOS)
	}
	if plan.NodeOS != nodeOS() {
		// 不拒绝：中央的记录可能和这台机器不同，而这里只报事实，判定不外推。
		evidence = append(evidence, "node_os_disagrees="+nodeOS())
	}

	prepared, gitEvidence, perr := gitops.PrepareWorktree(ctx, n.runner(worktreeTimeout), plan)
	resp.Prepared = prepared
	evidence = append(evidence, gitEvidence...)
	if perr != nil {
		code := CodePathCode(perr, CodeAgentFailed)
		switch {
		case errors.Is(perr, gitops.ErrGitUnavailable):
			code = CodeGitUnavailable
		case errors.Is(perr, gitops.ErrPathRefused):
			code = CodePathCode(perr, CodePathRefused)
		case errors.Is(perr, gitops.ErrBranchTaken):
			code = CodePathCode(perr, "branch-taken")
		case errors.Is(perr, gitops.ErrBaselineMissing):
			code = CodePathCode(perr, "baseline-missing")
		case errors.Is(perr, gitops.ErrNotARepository):
			code = CodePathCode(perr, "not-a-repository")
		}
		fail(resp, code, "%v", perr)
		return
	}
	resp.Head = prepared.HeadOID
	resp.Branch = prepared.Branch
	evidence = append(evidence, "prepared_path="+prepared.CanonicalPath)
}

// mainGitMetadata 找出主副本的 git 元数据在这台机器上的真实目录。
//
// git 的元数据不止一种写法：通常就是主副本下的 .git 目录；它也可能是一个指向
// 别处的符号链接，或一个写着 "gitdir: <路径>" 的文件（工作树与子模块就是这样）。
// 三种都解到真实目录，再由调用方判定它还在不在允许根里：一个指到根外的 .git 会
// 把整棵仓库的元数据放到没人授权的目录里，接下来的 `git worktree add` 会在那里写。
//
// 从主副本往上找第一个 .git，于是"绑定命名的是仓库里的一个子目录"这种情形也成立
// （元数据在仓库自己那一层）。一层都没有就说明这不是一个仓库。
func mainGitMetadata(main string) (string, error) {
	for dir := main; ; {
		meta, found, err := gitEntry(filepath.Join(dir, ".git"))
		if err != nil {
			return "", err
		}
		if found {
			return meta, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", gitops.ErrNotARepository
		}
		dir = parent
	}
}

// gitEntry 把一个 .git 条目解成它指到的真实目录；found 为假表示这里没有 .git。
func gitEntry(entry string) (real string, found bool, err error) {
	info, lerr := os.Lstat(entry)
	switch {
	case os.IsNotExist(lerr):
		return "", false, nil
	case lerr != nil:
		return "", false, fmt.Errorf("%s 读不了: %w", entry, lerr)
	case info.Mode()&os.ModeSymlink == 0 && info.IsDir():
		return entry, true, nil
	}
	// 一个链接：它指到哪儿，元数据就在哪儿。
	resolved, rerr := filepath.EvalSymlinks(entry)
	if rerr != nil {
		return "", true, fmt.Errorf("%s 解析不了: %w", entry, rerr)
	}
	st, serr := os.Stat(resolved)
	if serr != nil {
		return "", true, fmt.Errorf("%s 不可用: %w", resolved, serr)
	}
	if st.IsDir() {
		return resolved, true, nil
	}
	if !st.Mode().IsRegular() {
		return "", true, fmt.Errorf("%s 既不是目录也不是文件", resolved)
	}
	// 一个文件：工作树与子模块的 .git 就是"gitdir: <路径>"这样一行。
	raw, ferr := os.ReadFile(resolved)
	if ferr != nil {
		return "", true, fmt.Errorf("%s 读不了: %w", resolved, ferr)
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	target, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if !ok {
		return "", true, fmt.Errorf("%s 里没有 gitdir 指向", resolved)
	}
	target = strings.TrimSpace(target)
	if target == "" || strings.ContainsRune(target, 0) {
		return "", true, fmt.Errorf("%s 的 gitdir 没有指向任何目录", resolved)
	}
	if !filepath.IsAbs(target) {
		// 相对写法相对的是这个 .git 文件所在的目录，与 git 自己的读法一致。
		target = filepath.Join(filepath.Dir(resolved), target)
	}
	dir, derr := filepath.EvalSymlinks(target)
	if derr != nil {
		return "", true, fmt.Errorf("%s 的 gitdir %q 解析不了: %w", resolved, target, derr)
	}
	dst, oerr := os.Stat(dir)
	if oerr != nil || !dst.IsDir() {
		return "", true, fmt.Errorf("%s 的 gitdir %q 不是一个目录", resolved, target)
	}
	return dir, true, nil
}

// residual 读一次尝试工作树的残留改动：调用的是同一个 gitops 判定。
//
// 它是只读的：git status 跑在 GIT_OPTIONAL_LOCKS=0 下，于是连索引都不刷新，
// 那棵工作树在检查前后是同一棵树。
//
// 请求给了 allowed_root 时先说清"这个目录在不在授权范围内"：一棵被换到别处的
// 工作树不该被当成这次尝试的现场来读。授权用的是 gitops.AllowedDirPath 同一套
// 规则（解析父目录的链接、精确组件比较、不许是根自己）。
func (n *Node) residual(ctx context.Context, req Request, resp *Response) {
	evidence := make([]string, 0, 6)
	defer func() { resp.Evidence = evidence }()

	if _, err := checkAbsPath("path", req.Path); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	if req.Root != "" {
		if _, err := checkAbsPath("allowed_root", req.Root); err != nil {
			fail(resp, CodeBadRequest, "%v", err)
			return
		}
		root, rootLink, err := checkDir("allowed_root", req.Root)
		if err != nil {
			fail(resp, CodeBadRequest, "%v", err)
			return
		}
		evidence = append(evidence, "allowed_root="+root,
			"allowed_root_is_symlink="+boolText(rootLink))
		if _, _, perr := gitops.AllowedDirPath(nodeOS(), root, req.Path); perr != nil {
			fail(resp, CodePathCode(perr, CodePathRefused), "%v", perr)
			return
		}
	}
	path, link, err := checkDir("path", req.Path)
	if err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	if link {
		// 工作树目录本身是个链接：读它就等于读它指到的地方，那不是这次尝试的树。
		fail(resp, CodePathRefused, "工作树 %q 是符号链接，拒绝在它上面读状态", req.Path)
		return
	}
	evidence = append(evidence, "residual_path="+path)

	at := req.At
	if at.IsZero() {
		at = n.now()
	}
	status, serr := gitops.CheckResidualWrites(ctx, n.runner(readTimeout), path, at.UTC())
	resp.Status = status
	resp.Head = status.HeadOID
	resp.Branch = status.Branch
	resp.Dirty = status.Dirty
	if serr != nil {
		code := CodePathCode(serr, CodeAgentFailed)
		if errors.Is(serr, gitops.ErrGitUnavailable) {
			code = CodeGitUnavailable
		}
		fail(resp, code, "%v", serr)
		return
	}
	if !status.Checked {
		// 没有读成的状态永远不是"干净"。
		fail(resp, CodeAgentFailed, "工作树 %q 的状态没有读成", path)
		return
	}
	evidence = append(evidence, "residual_checked=true", "residual_dirty="+boolText(status.Dirty),
		"residual_entries="+fmt.Sprint(len(status.Entries)),
		"observed_at="+status.ObservedAt.UTC().Format(time.RFC3339))
}

// cleanup 清理一次尝试的工作树：在删除任何东西之前，先用与 prepare 同一套边界规则
// 看清这次请求说的是哪个根、哪个主副本，再交给 gitops.CleanupWorktree 判定。
//
// 这里回答的是"请求本身是不是这台机器上被授权的那一处"：allowed_root 的写法与
// 真实位置、req.Root 与它的允许根是否同一个、主副本（连同它的 .git 元数据）在不在
// 允许根里。目录该不该删、干净不干净、属于哪个仓库、在不在 .luwu 工作树容器里，
// 都由 gitops 一起给出结论：这里不重做它的判断，也不用更宽松的条件替它收下。
func (n *Node) cleanup(ctx context.Context, req Request, resp *Response) {
	evidence := make([]string, 0, 8)
	defer func() { resp.Evidence = evidence }()

	plan := req.Cleanup
	// 允许根：写法合法，而且真的在这台机器上（它不存在就没有"授权范围"可言）。
	if _, err := checkAbsPath("allowed_root", plan.AllowedRoot); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	root, rootLink, err := checkDir("allowed_root", plan.AllowedRoot)
	if err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	// 请求上的根：与 prepare 一样，给了就必须与计划里的允许根是同一个。
	if req.Root != "" {
		if _, err := checkAbsPath("root", req.Root); err != nil {
			fail(resp, CodeBadRequest, "%v", err)
			return
		}
		if req.Root != plan.AllowedRoot {
			fail(resp, CodeBadRequest, "请求的根目录 %q 与 cleanup 的允许根 %q 不是同一个",
				req.Root, plan.AllowedRoot)
			return
		}
		evidence = append(evidence, "request_root="+req.Root)
	}
	// 主副本：写法合法，真的是一个目录，解析链接之后的真实路径仍在允许根里。
	if _, err := checkAbsPath("main_path", plan.MainPath); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	main, mainLink, err := checkDir("main_path", plan.MainPath)
	if err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	if _, _, perr := gitops.AllowedDirPath(nodeOS(), root, main); perr != nil {
		evidence = append(evidence, "main_path_refused="+main)
		fail(resp, CodePathCode(perr, CodePathRefused),
			"主副本 %q 的真实路径 %q 不在允许根 %q 之内：%v", plan.MainPath, main, root, perr)
		return
	}
	// 主副本的 git 元数据也要在允许根里：.git 可能是指到别处的链接或 gitdir 文件。
	meta, gerr := mainGitMetadata(main)
	if gerr != nil {
		if errors.Is(gerr, gitops.ErrNotARepository) {
			evidence = append(evidence, "main_git_metadata=absent")
			fail(resp, CodePathCode(gerr, "not-a-repository"), "主副本 %q 上面没有 .git", plan.MainPath)
			return
		}
		fail(resp, CodePathRefused, "%v", gerr)
		return
	}
	if _, _, perr := gitops.AllowedDirPath(nodeOS(), root, meta); perr != nil {
		evidence = append(evidence, "main_git_metadata="+meta)
		fail(resp, CodePathCode(perr, CodePathRefused),
			"主副本 %q 的 git 元数据 %q 不在允许根 %q 之内", plan.MainPath, meta, root)
		return
	}
	// 工作树目录：写法合法（它现在不必存在，不存在是幂等的"已经不在"）。
	if _, err := checkAbsPath("worktree_path", plan.WorktreePath); err != nil {
		fail(resp, CodeBadRequest, "%v", err)
		return
	}
	evidence = append(evidence, "allowed_root="+root, "main_path="+main,
		"worktree_path="+plan.WorktreePath,
		"allowed_root_is_symlink="+boolText(rootLink),
		"main_path_is_symlink="+boolText(mainLink),
		"main_git_metadata="+meta)

	// 节点自己的 OS 决定路径大小写规则；中央没写就用这台机器的真实值。
	if plan.NodeOS == "" {
		plan.NodeOS = nodeOS()
		evidence = append(evidence, "node_os="+plan.NodeOS)
	}
	if plan.NodeOS != nodeOS() {
		evidence = append(evidence, "node_os_disagrees="+nodeOS())
	}

	cleaned, gitEvidence, cerr := gitops.CleanupWorktree(ctx, n.runner(worktreeTimeout), plan)
	resp.Cleaned = cleaned
	evidence = append(evidence, gitEvidence...)
	if cerr != nil {
		code := CodePathCode(cerr, CodeAgentFailed)
		switch {
		case errors.Is(cerr, gitops.ErrWorktreeDirty):
			code = CodeWorktreeDirty
		case errors.Is(cerr, gitops.ErrVerificationFailed):
			code = CodeOwnership
		case errors.Is(cerr, gitops.ErrPathRefused):
			code = CodePathCode(cerr, CodePathRefused)
		case errors.Is(cerr, gitops.ErrNotARepository):
			code = CodePathCode(cerr, "not-a-repository")
		case errors.Is(cerr, gitops.ErrGitUnavailable):
			code = CodeGitUnavailable
		}
		fail(resp, code, "%v", cerr)
		return
	}
	resp.Head = cleaned.HeadOID
	resp.Branch = cleaned.Branch
	evidence = append(evidence, "cleaned_path="+cleaned.CanonicalPath)
}
