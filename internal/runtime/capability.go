package runtime

import (
	"slices"
	"strings"
)

// 首站固定的运行时发行版。这些常量是 L0 对照结果，用于核对远端实际握手；
// 版本号相同不能替代 generation、methods、features 和实际 schema 的核对。
const (
	// PinnedGeneration 是首站唯一接受的协议代际。代际变化须由上游明确决定。
	PinnedGeneration uint32 = 1
	// PinnedVersion 是首站核对过的发行版本。
	PinnedVersion = "0.1.23"
	// PinnedUpstreamCommit 是 v0.1.23 标签指向的提交。
	PinnedUpstreamCommit = "d21484342a1431b018f41e753b328ad049983649"
	// PinnedSchemaDigest 是上述提交 schema/hc.openrpc.json 按
	// json.dumps(sort_keys=True, separators=(",",":"), ensure_ascii=False) 规范化的 SHA-256。
	// 它只用于与同规范化方式导出的定义比较，不是安装二进制身份证明。
	PinnedSchemaDigest = "64dc830148d567e07cf2504a17b13606c581aab9d9a7ed679e8ced203c4ac95f"
	// PinnedMethodCount 是 v0.1.23 的方法总数。
	PinnedMethodCount = 36
)

// KnownFeatures 是首站已核对语义的 hello feature。
// 未列出的 feature 一律按“存在未核对扩展”记录，不因此获得任何新权限。
var KnownFeatures = []string{"automatic_input", "resize_notifications"}

// RequiredMethods 是首站核心派发、核对与恢复路径必须存在的上游方法。
// 缺任一方法时该节点被拒绝；扩展方法不自动赋予新权限。
var RequiredMethods = []string{
	"hello",
	"rpc.discover",
	"terminal.run",
	"terminal.list",
	"terminal.get",
	"terminal.attach",
	"terminal.send",
	"terminal.interrupt",
	"terminal.kill",
	"terminal.wait",
	"terminal.read",
	"terminal.keep",
	"events.subscribe",
}

// Compatibility 是握手核对的结论。
type Compatibility string

const (
	// Compatible 表示代际一致、必需方法齐全、所需 feature 均被确认。
	Compatible Compatibility = "compatible"
	// Degraded 表示可用但存在明确限制，必须在能力快照中记录降级项。
	Degraded Compatibility = "degraded"
	// Rejected 表示不得用于首站派发。
	Rejected Compatibility = "rejected"
)

// HelloExpectation 是控制服务对一次握手的期望。
type HelloExpectation struct {
	// Generation 是调用方声明并唯一接受的代际。
	Generation uint32
	// Version 是本方核对过的发行版本；不同则记降级，不阻止同一代际的连接。
	Version string
	// RequireFramed 表示后续需要 framed 模式（附加流、上传方法）。
	RequireFramed bool
	// RequiredMethods 是必须存在的方法。
	RequiredMethods []string
}

// DefaultHelloExpectation 返回首站的握手期望。
func DefaultHelloExpectation() HelloExpectation {
	return HelloExpectation{
		Generation:      PinnedGeneration,
		Version:         PinnedVersion,
		RequireFramed:   true,
		RequiredMethods: slices.Clone(RequiredMethods),
	}
}

// CapabilityReport 是一次握手核对的完整结论与依据。
type CapabilityReport struct {
	Decision Compatibility
	// Reasons 说明拒绝的理由，人可读。
	Reasons []string
	// Degradations 说明已明确的降级项。降级不是通过，必须随能力快照保存并展示。
	Degradations []string
	// MissingMethods 是缺失的必需方法。
	MissingMethods []string
	// UnknownFeatures 是合并双方声明后仍未核对的 feature。
	UnknownFeatures []string
	// ExtensionMethods 是超出首站必需集合的上游方法，只作记录。
	ExtensionMethods []string
	// VersionVerified 表示远端版本与本方核对过的发行版本一致。
	VersionVerified bool
}

// EvaluateHello 核对一次握手。它只做判断，不修补结论：
// 代际不一致或缺少必需方法必须拒绝；其余差异记为降级或扩展，不得悄悄放宽。
func EvaluateHello(hello HelloInfo, want HelloExpectation) CapabilityReport {
	var rep CapabilityReport

	if hello.Generation != want.Generation {
		rep.Decision = Rejected
		rep.Reasons = append(rep.Reasons, "unexpected_generation")
		return rep
	}

	for _, m := range want.RequiredMethods {
		if !hello.HasMethod(m) {
			rep.MissingMethods = append(rep.MissingMethods, m)
		}
	}
	if len(rep.MissingMethods) > 0 {
		slices.Sort(rep.MissingMethods)
		rep.Decision = Rejected
		rep.Reasons = append(rep.Reasons, "missing_required_methods")
		return rep
	}

	if want.RequireFramed && !hello.Framed {
		// 没有 framed 模式就无法建立附加流，等同于不可用。
		rep.Decision = Rejected
		rep.Reasons = append(rep.Reasons, "framed_unavailable")
		return rep
	}

	rep.VersionVerified = hello.Version == want.Version
	if !rep.VersionVerified {
		rep.Degradations = append(rep.Degradations, "version_not_pinned:"+hello.Version)
	}

	for _, f := range hello.Features {
		if !slices.Contains(KnownFeatures, f) {
			rep.UnknownFeatures = append(rep.UnknownFeatures, f)
		}
	}
	slices.Sort(rep.UnknownFeatures)
	if len(rep.UnknownFeatures) > 0 {
		// 未核对的 feature 可能改变已用路径的行为，因此记降级并要求显式核对。
		rep.Degradations = append(rep.Degradations, "unknown_features:"+strings.Join(rep.UnknownFeatures, ","))
	}

	for _, m := range hello.sortedMethods() {
		if !slices.Contains(want.RequiredMethods, m) {
			rep.ExtensionMethods = append(rep.ExtensionMethods, m)
		}
	}

	// 路径 feature 的缺失是降级而不是拒绝：首站允许退回 legacy DATA 路径。
	if !hello.HasFeature("automatic_input") {
		rep.Degradations = append(rep.Degradations, "automatic_input_unconfirmed")
	}
	if !hello.HasFeature("resize_notifications") {
		rep.Degradations = append(rep.Degradations, "resize_notifications_unconfirmed")
	}
	if hello.KeepsRunningAfterLogout == nil {
		// unknown/null 不能当作通过；Linux 注销存活能力必须显式核对。
		rep.Degradations = append(rep.Degradations, "keeps_running_after_logout_unknown")
	} else if !*hello.KeepsRunningAfterLogout {
		rep.Degradations = append(rep.Degradations, "keeps_running_after_logout_false")
	}

	if len(rep.Degradations) > 0 {
		rep.Decision = Degraded
		return rep
	}
	rep.Decision = Compatible
	return rep
}

// CapabilitySnapshot 把一个节点、一条连接的能力核对结果固定下来。
// 跨 core relay 的端到端 feature 仍须由 attach 结果再次确认。
type CapabilitySnapshot struct {
	Node   NodeID
	Hello  HelloInfo
	Report CapabilityReport
	// SchemaDigest 是 rpc.discover 返回定义的规范化摘要，可为空（未核对）。
	SchemaDigest string
	// SchemaDigestMatches 表示摘要与固定发行版一致；不一致或未核对时为 false，
	// 表示该节点只按代际与必需方法放行，不能声称 schema 一致。
	SchemaDigestMatches bool
}

// AllowsDispatch 报告该能力快照是否允许对该节点发起新的派发。
// 降级是允许的，但必须已经记录；拒绝必须阻断相关节点。
func (s CapabilitySnapshot) AllowsDispatch() bool {
	return s.Report.Decision != Rejected
}

// AutomaticInputConfirmed 报告是否可以在附加流上使用 AUTOMATIC_INPUT。
// hello 与 attach 两端都确认才能使用；只有一端确认时必须回退 legacy DATA。
func (s CapabilitySnapshot) AutomaticInputConfirmed() bool {
	return s.Hello.HasFeature("automatic_input")
}

// ResizeNotificationsConfirmed 报告只读附加是否可以依赖 core 发来的 RESIZE。
func (s CapabilitySnapshot) ResizeNotificationsConfirmed() bool {
	return s.Hello.HasFeature("resize_notifications")
}
