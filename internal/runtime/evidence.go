package runtime

import "time"

// 本文件定义核对所依赖的“可信独立证据”。
//
// 固定发行版 hc v0.1.23 没有业务 request_id 或 idempotency_key，因此启动请求与终端记录之间
// 不存在原生绑定。能用的证据只有：
//   - 唯一发送入口收到的确定回执（把这次请求绑定到具体地址与进程要素）；
//   - 节点自身给出的进程级事实（server.status 的 core pid / uptime 与 holder 进程）；
//   - 人工按受控核对流程写下的节点核查记录。
//
// 标签、live name 唯一、spawn_pending、argv/cwd 与时间窗都只是检索线索：
// 标签可被同一账户的客户端改写，argv 相同不代表同一次启动，时间窗只是统计近似。
// 它们可以用来提醒人工核对（升级为 await_operator），但绝不构成关联或结束的证明。
//
// 缺任何一项可信独立证据时，核对结论一律是 keep_unknown，并继续占用分工执行资格。

// NodeProcessIdentity 是节点侧 core 与 holder 的进程级身份证据。
//
// 字段语义按固定发行版 schema（L0 核对，见 docs/acceptance/15.md §2）：
//   - CoreID 取自 hello / server.status 的 CoreInfo.id，schema 原文是
//     “Permanent random id, reset only when state is wiped.”
//     它跨 core 进程重启保持不变，因此 **相同不代表同一个 core 进程**；
//     只有“变化”是可用的信息——它证明状态已被清空，旧记录与旧地址都不可信。
//   - CorePid 与 CoreUptimeMs 取自 server.status 的 pid 与 uptime_ms，
//     是这一次 core 进程的进程级事实。
//   - HolderInstance 与 HolderPid 取自 server.status 的 holder(s)（HolderInfo）。
//     HolderInfo.instance 在固定发行版 schema 里没有语义说明，因此这里只把它当作
//     “一致性要素”（不一致即 insufficient evidence），不当作任何证明。
type NodeProcessIdentity struct {
	CoreID         string
	CorePid        int
	CoreUptimeMs   int64
	HolderInstance string
	HolderPid      int
}

// Complete 报告证据要素是否齐全。缺任何一项都只能按 unknown 处理。
func (n NodeProcessIdentity) Complete() bool {
	return n.CoreID != "" && n.CorePid > 0 && n.HolderInstance != "" && n.HolderPid > 0
}

// CoreStartedAt 由观测时间与 uptime 推算 core 进程的启动时刻。
// uptime 未知或非正时返回零值，调用方必须按 unknown 处理。
func (n NodeProcessIdentity) CoreStartedAt(observedAt time.Time) time.Time {
	if n.CoreUptimeMs <= 0 || observedAt.IsZero() {
		return time.Time{}
	}
	return observedAt.Add(-time.Duration(n.CoreUptimeMs) * time.Millisecond)
}

// CoversSince 报告被观测的 core 进程是否从 t 起持续运行到现在。
// 只有 core 在 t 之前就已经启动，才能说“t 之后发生的事都是这一个 core 进程见证的”。
func (n NodeProcessIdentity) CoversSince(t, observedAt time.Time) bool {
	started := n.CoreStartedAt(observedAt)
	if started.IsZero() || t.IsZero() {
		return false
	}
	return !started.After(t)
}

// SameNodeProcess 报告两份证据是否指向同一对 core/holder 进程。
// 它要求 core.id、core pid、holder instance 与 holder pid 全部一致；
// core.id 相同本身不构成同一进程的证明，所以这里同时要求 pid 与 holder 一致。
func (n NodeProcessIdentity) SameNodeProcess(other NodeProcessIdentity) bool {
	if !n.Complete() || !other.Complete() {
		return false
	}
	return n.CoreID == other.CoreID && n.CorePid == other.CorePid &&
		n.HolderInstance == other.HolderInstance && n.HolderPid == other.HolderPid
}

// ReceiptIdentity 是唯一发送入口收到的确定回执绑定的终端身份。
// 回执没有到达时它必须是 nil：此时没有任何要素能把这次启动绑定到具体终端记录。
type ReceiptIdentity struct {
	Address   TerminalAddress
	CreatedMs int64
	Pid       int
}

// Complete 报告回执身份是否足以绑定一个具体进程。
func (r ReceiptIdentity) Complete() bool {
	return r.Address != "" && r.CreatedMs > 0 && r.Pid > 0
}

// Matches 报告一条终端记录是否就是回执绑定的那个进程。
// 记录要素缺失或不一致都不算匹配。
func (r ReceiptIdentity) Matches(rec TerminalRecord) bool {
	if !r.Complete() || rec.Address != r.Address {
		return false
	}
	if rec.CreatedMs != r.CreatedMs {
		return false
	}
	if rec.Pid == nil || *rec.Pid != r.Pid {
		return false
	}
	return true
}

// AttestationKind 是一条受控节点核查记录能证明的内容。
type AttestationKind string

const (
	// AttestRunBoundToTerminal 表示核查者确认某个终端地址就是这次 Run 的现场。
	AttestRunBoundToTerminal AttestationKind = "run_bound_to_terminal"
	// AttestProgramEnded 表示核查者确认这次 Run 绑定的程序已经结束。
	AttestProgramEnded AttestationKind = "program_ended"
)

// Attestation 是一次人工受控核查记录：由人在节点上观察后写下，并附核对时间。
// 它是回执丢失时唯一的关联依据，因此必须指名节点、进程要素与地址；
// 任何一项缺失都不能用于关联或结束。
type Attestation struct {
	Kind   AttestationKind
	Node   NodeID
	RunID  string
	RunKey string
	// Identity 是核查时的节点进程身份证据，必须与本次观测一致。
	Identity NodeProcessIdentity
	// Address、CreatedMs、Pid 是核查者看到的那条终端记录的身份要素。
	Address    TerminalAddress
	CreatedMs  int64
	Pid        int
	VerifiedAt time.Time
	VerifiedBy string
	Note       string
}

// Complete 报告核查记录是否具备可用于关联或结束的全部要素。
// 调用方必须先自行判断 *Attestation 是否为 nil。
func (a Attestation) Complete() bool {
	if a.Kind != AttestRunBoundToTerminal && a.Kind != AttestProgramEnded {
		return false
	}
	if a.Node == "" || a.RunID == "" || a.VerifiedAt.IsZero() {
		return false
	}
	if a.Address == "" || a.CreatedMs <= 0 || a.Pid <= 0 {
		return false
	}
	return a.Identity.Complete()
}

// ResidualWrites 是一次对残余写入的核对结果：工作树或工作目录里是否还留着这次执行写下的东西。
// 未核对（nil）不等于没有残余；确认有残余时不能解除占用。
type ResidualWrites struct {
	Checked    bool
	Dirty      bool
	Paths      []string
	ObservedAt time.Time
}

// Clean 报告残余写入已核对且确实没有残余。
func (r *ResidualWrites) Clean() bool {
	return r != nil && r.Checked && !r.Dirty
}

// EvidenceSource 是一条核对结论所依赖的证据来源。
type EvidenceSource string

const (
	// EvidenceNone 表示没有可信独立证据。keep_unknown 时它总是这一项。
	EvidenceNone EvidenceSource = "none"
	// EvidenceLocalSenderInvariant 表示“未越过 send claim”的本地发送器不变量。
	EvidenceLocalSenderInvariant EvidenceSource = "local_sender_invariant"
	// EvidenceSendReceipt 表示唯一发送入口收到的确定回执。
	EvidenceSendReceipt EvidenceSource = "send_receipt"
	// EvidenceAttestation 表示人工受控节点核查记录。
	EvidenceAttestation EvidenceSource = "operator_attestation"
)
