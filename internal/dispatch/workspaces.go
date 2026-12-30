package dispatch

import (
	"context"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// Workspaces 是节点侧工作树动作的入口：为一次尝试建立工作树，读它的残留改动。
//
// 它存在只有一个理由：远程节点的文件只能由那台机器上的进程去动。没有它的时候，
// 派发服务在本地直接调 gitops——单机部署里控制服务与节点是同一台机器，那就是同一
// 次调用。有了它，请求被送到节点上的一次性代理（internal/nodeagent）那里执行，
// 而控制服务这一侧一个文件都不碰：一个只存在于节点上的路径，在控制服务的机器上
// 可能指向别人的目录，也可能什么都不指向，把它交给本地的 git 就等于让一次远程操作
// 写到了本地。
//
// 两个方法都只传事实，不做判定：判定仍然在 gitops 里，节点侧调用的就是它，所以
// "越出 allowed_root"、"主副本被改动"、"分支已存在"这一类结论在两条路径上是同一
// 份代码给出的。实现方（中央的 SSH 对接层）负责把请求送过去并取回结论，把节点
// 报回的原因码还原成 gitops 的错误即可——同一条拒绝在本地与远程应当能被同一段
// 判断分类。
type Workspaces interface {
	// Prepare 在节点上为一次尝试建立工作树（节点侧的 gitops.PrepareWorktree），
	// 返回它准备好的那一份结论与它的证据行。拒绝时返回错误：能还原原因码的实现
	// 应当让它仍然满足 errors.Is(err, gitops.ErrPathRefused) 这类判断。
	Prepare(ctx context.Context, nodeID string, req gitops.PrepareRequest) (gitops.Prepared, []string, error)
	// Residual 读节点上那棵工作树的残留改动（节点侧的
	// gitops.CheckResidualWrites）。at 是观测时刻，原样标注在结论上。
	//
	// 一份没读成的状态（Checked 为假）永远不是"干净"：调用方不得把它当作没有残留。
	Residual(ctx context.Context, nodeID, path string, at time.Time) (gitops.WorktreeStatus, error)
	// Cleanup 在节点上安全清理一棵已结束尝试的工作树（节点侧的
	// gitops.CleanupWorktree）。拒绝时返回错误：脏工作树是
	// gitops.ErrWorktreeDirty，归属/回执不符是 gitops.ErrVerificationFailed，
	// 越界是 gitops.ErrPathRefused，调用方按 errors.Is 分类，现场一律保留。
	Cleanup(ctx context.Context, nodeID string, req gitops.CleanupRequest) (gitops.CleanupResult, []string, error)
}
