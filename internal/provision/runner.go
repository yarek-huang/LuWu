package provision

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// bindingPending is the state a distribution leaves its binding in. A job
// never confirms it: a binding is confirmed by a person reading what the node
// actually holds.
const bindingPending = "pending"

// stepOutcomeUnknown is a step conclusion, not a stored state: the step sent a
// write to the node and no answer came back, so whether it landed cannot be
// known from here.
//
// It is kept out of the step table on purpose. A step has no `unknown` state,
// and the honest thing to write is that the step started and never concluded —
// the row stays `running` with the reason beside it, while the job itself goes
// to `unknown` and keeps the node locked. Nothing here is allowed to turn a
// lost connection into a failure: a failed job releases the node for the next
// writer, and a node that may or may not have received half an install is
// exactly the one that must not be written to again by the machine.
const stepOutcomeUnknown = "unknown"

// jobRun is one execution of one recorded job. Everything it knows comes from
// the job record and from the node; nothing is remembered between runs, so a
// retry re-reads the record and re-observes the node.
type jobRun struct {
	svc  *Service
	job  *sqlite.ProvisionJob
	node *sqlite.Node

	profile  Profile
	haveProf bool

	// From the inventory step: the platform the install steps pick a package
	// for. It is what the node reported, not what this machine is.
	osName string
	arch   string

	// From the distribution steps.
	root          string
	remote        string
	oid           string
	bundlePath    string
	bundleSHA     string
	sentSize      int64
	canonicalPath string
	sentHead      string
	sentDirty     bool
	bindingID     string
}

// runJob executes one queued job and records how it ended.
//
// The job is claimed first with a conditional update, so two workers can never
// run the same job. It then walks the steps the record already holds, in order:
// each step is marked running before it starts and marked final with what it
// saw. A failure ends the flow at that step; the steps behind it are recorded
// as skipped rather than left pending, so a person reading the record sees
// exactly how far the service got.
func (s *Service) runJob(ctx context.Context, jobID string) {
	if !s.Enabled() {
		return
	}
	job, err := s.startJob(ctx, jobID)
	if err != nil {
		s.log.Warn("provision: 作业未能开始", "job_id", jobID, "error", err)
		return
	}
	if job == nil {
		// The job was taken by another worker, was cancelled before it began,
		// or no longer exists: nothing to do and nothing to write.
		return
	}
	run := &jobRun{svc: s, job: job}
	outcome, errorText := run.execute(ctx)
	run.finish(outcome, errorText)
}

// startJob claims a queued job. It returns nil when there is nothing to claim.
func (s *Service) startJob(ctx context.Context, jobID string) (*sqlite.ProvisionJob, error) {
	now := s.nowMS()
	var claimed *sqlite.ProvisionJob
	err := s.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		job, err := s.store.ProvisionJob(ctx, tx, jobID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return nil
			}
			return err
		}
		if job.State != sqlite.ProvQueued {
			return nil
		}
		ok, err := s.store.StartProvisionJob(ctx, tx, jobID, now)
		if err != nil || !ok {
			return err
		}
		job.State, job.StartedAt = sqlite.ProvRunning, &now
		claimed = job
		return s.audit(ctx, tx, auditRecord{
			objectID: jobID, actorID: actorOf(job), action: AuditJob, result: auditOK,
			summary: "开始执行" + kindLabel(job.Kind) + "作业",
		})
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// execute walks the recorded step plan. It returns the job's final state and,
// for a failure, the sentence a person reads.
func (r *jobRun) execute(ctx context.Context) (string, string) {
	steps, err := r.svc.store.ProvisionJobSteps(ctx, r.svc.store.Read(), r.job.ID)
	if err != nil {
		return sqlite.ProvFailed, "读取作业步骤失败，未执行任何步骤"
	}
	if len(steps) == 0 {
		return sqlite.ProvFailed, "作业没有记录任何步骤，未执行任何动作"
	}
	node, err := r.svc.store.Node(ctx, r.svc.store.Read(), r.job.NodeID)
	if err != nil {
		r.skipFrom(ctx, steps, 0, "节点记录读取失败，未执行")
		return sqlite.ProvFailed, "节点记录读取失败"
	}
	r.node = node
	defer r.cleanup()

	for i, step := range steps {
		if ctx.Err() != nil {
			r.skipFrom(ctx, steps, i, "作业已取消，未执行")
			return sqlite.ProvCancelled, ""
		}
		if step.State != sqlite.StepPending {
			continue
		}
		if err := r.setStep(ctx, step.Ordinal, sqlite.StepRunning, ""); err != nil {
			r.skipFrom(ctx, steps, i+1, "前一步骤的状态未能写入，未执行")
			return sqlite.ProvFailed, "步骤状态未能写入，作业停止"
		}
		detail, state := r.execStep(ctx, step.Name)
		if ctx.Err() != nil && state == sqlite.StepFailed && !isWriteStep(step.Name) {
			// A read step interrupted by a cancel is not a failure of the node:
			// it simply did not happen, and the job stops where it stood. A
			// write step is never turned into a cancel here — the step itself
			// reports an unknown outcome when it may have written something.
			state, detail = sqlite.StepCancelled, "作业被取消，该步骤未完成"
		}
		detail = redactDetail(detail)
		if state == stepOutcomeUnknown {
			// The write went out and no answer came back. The step stays
			// `running` with the reason beside it — it started and never
			// concluded — and the job becomes `unknown`, which keeps the node
			// locked until a person has looked at the node and resolved it.
			if err := r.setStep(ctx, step.Ordinal, sqlite.StepRunning, detail); err != nil {
				r.svc.log.Warn("provision: 结果未知的步骤未能写上下载说明",
					"job_id", r.job.ID, "step", step.Name, "error", err)
			}
			r.skipFrom(ctx, steps, i+1, "前一步骤结果未知，未执行")
			return sqlite.ProvUnknown, detail
		}
		if err := r.setStep(ctx, step.Ordinal, state, detail); err != nil {
			r.svc.log.Warn("provision: 步骤结果未能落库", "job_id", r.job.ID, "step", step.Name, "error", err)
			return sqlite.ProvFailed, detail
		}
		switch state {
		case sqlite.StepFailed:
			r.skipFrom(ctx, steps, i+1, "前一步骤失败，未执行")
			return sqlite.ProvFailed, detail
		case sqlite.StepCancelled:
			r.skipFrom(ctx, steps, i+1, "作业已取消，未执行")
			return sqlite.ProvCancelled, ""
		}
	}
	return sqlite.ProvSucceeded, ""
}

// cleanup removes the bundle this job wrote. The bundle is a transfer file, not
// a record: what the job carried is written down instead.
func (r *jobRun) cleanup() {
	if r.bundlePath == "" {
		return
	}
	if err := os.Remove(r.bundlePath); err != nil && !os.IsNotExist(err) {
		r.svc.log.Warn("provision: bundle 未能删除", "job_id", r.job.ID, "error", err)
	}
}

// setStep writes the state and the detail of one step.
//
// The write is not bound to the job's cancellation: a step that ended because
// the job was cancelled still has to be recorded, or the record would keep a
// step in flight that is not.
func (r *jobRun) setStep(ctx context.Context, ordinal int, state, detail string) error {
	now := r.svc.nowMS()
	return r.svc.store.WriteTx(context.WithoutCancel(ctx), func(ctx context.Context, tx *sql.Tx) error {
		return r.svc.store.UpdateProvisionStep(ctx, tx, r.job.ID, ordinal, state, detail, now)
	})
}

// skipFrom records every step from index `from` on as skipped. A step that was
// already written is left alone: a record never loses what it already said.
func (r *jobRun) skipFrom(ctx context.Context, steps []sqlite.ProvisionStep, from int, detail string) {
	if from >= len(steps) {
		return
	}
	now := r.svc.nowMS()
	err := r.svc.store.WriteTx(context.WithoutCancel(ctx), func(ctx context.Context, tx *sql.Tx) error {
		for _, step := range steps[from:] {
			if step.State != sqlite.StepPending {
				continue
			}
			if err := r.svc.store.UpdateProvisionStep(ctx, tx, r.job.ID, step.Ordinal,
				sqlite.StepSkipped, detail, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.svc.log.Warn("provision: 未执行的步骤未能写上状态", "job_id", r.job.ID, "error", err)
	}
}

// finish moves the job to its final state, audits it and announces it.
//
// The transition is conditional on the job still running: a cancel that reached
// the record first is final, and a job that already ended is left untouched, so
// a late worker never overwrites another outcome.
//
// An unknown outcome is not a failure: it keeps the node locked and says what
// is not known, so the next writer has to wait for a person.
func (r *jobRun) finish(outcome, errorText string) {
	ctx := context.WithoutCancel(context.Background())
	now := r.svc.nowMS()
	errorText = redactDetail(errorText)
	err := r.svc.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var (
			ok  bool
			err error
		)
		if outcome == sqlite.ProvUnknown {
			ok, err = r.svc.store.MarkProvisionJobUnknown(ctx, tx, r.job.ID, sqlite.ProvRunning, errorText, now)
		} else {
			ok, err = r.svc.store.FinishProvisionJob(ctx, tx, r.job.ID, sqlite.ProvRunning, outcome, errorText, now)
		}
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		result, event := auditOK, EventJobFinished
		if outcome != sqlite.ProvSucceeded {
			result = auditFailed
		}
		switch outcome {
		case sqlite.ProvCancelled:
			event = EventJobCancelled
		case sqlite.ProvUnknown:
			event = EventJobUnknown
		}
		summary := kindLabel(r.job.Kind) + "作业" + stateLabel(outcome)
		if errorText != "" {
			summary += "：" + errorText
		}
		if err := r.svc.audit(ctx, tx, auditRecord{
			objectID: r.job.ID, actorID: actorOf(r.job), action: AuditJob,
			result: result, summary: summary,
		}); err != nil {
			return err
		}
		_, err = r.svc.store.AppendBusinessEvent(ctx, tx, event, r.job.ID, map[string]any{
			"job_id": r.job.ID, "node_id": r.job.NodeID, "kind": r.job.Kind, "state": outcome,
		}, now)
		return err
	})
	if err != nil {
		r.svc.log.Error("provision: 作业结果未能落库", "job_id", r.job.ID, "state", outcome, "error", err)
	}
}

// note appends one sanitized line to the audit trail of this job. It is used
// for the refusals a step makes on its own (a host key that changed, a node
// that has no registration) so a refusal is readable even when the job record
// is later superseded by a retry.
func (r *jobRun) note(ctx context.Context, result, summary string) {
	err := r.svc.store.WriteTx(context.WithoutCancel(ctx), func(ctx context.Context, tx *sql.Tx) error {
		return r.svc.audit(ctx, tx, auditRecord{
			objectID: r.job.ID, actorID: actorOf(r.job), action: AuditJob,
			result: result, summary: summary,
		})
	})
	if err != nil {
		r.svc.log.Warn("provision: 审计记录未能写入", "job_id", r.job.ID, "error", err)
	}
}

// execStep runs one named step. The name is the plan's, never a command: only
// the steps listed here exist, and anything else is a refusal.
func (r *jobRun) execStep(ctx context.Context, name string) (string, string) {
	switch name {
	case StepVerifyHostKey:
		return r.stepVerifyHostKey(ctx)
	case StepBootstrap:
		return r.stepBootstrap(ctx)
	case StepInventory:
		return r.stepInventory(ctx)
	case StepProbe:
		return r.stepProbe(ctx)
	case StepResolveSource:
		return r.stepResolveSource(ctx)
	case StepFetchBundle:
		return r.stepFetchBundle(ctx)
	case StepDistribute:
		return r.stepDistribute(ctx)
	case StepBinding:
		return r.stepBinding(ctx)
	}
	if rest, ok := strings.CutPrefix(name, StepInstallPrefix); ok {
		return r.stepInstall(ctx, rest)
	}
	return "步骤 " + name + " 不在支持的步骤之内，未执行", sqlite.StepFailed
}

// ---------------------------------------------------------------------------
// Node assembly
// ---------------------------------------------------------------------------

// stepVerifyHostKey re-establishes the one connection this job may use.
//
// It reads the registration a person made, hands it to the connection layer and
// asks the node for the host key it presents right now. What comes back has to
// be the key that was pinned: a node answering with another key is refused
// before anything is written, and the refusal is audited as a denial. Nothing
// is adopted on first use and nothing is written to a known_hosts here.
func (r *jobRun) stepVerifyHostKey(ctx context.Context) (string, string) {
	prof, err := r.svc.store.ProvisionProfile(ctx, r.svc.store.Read(), r.job.NodeID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			r.note(ctx, auditDenied, "节点没有登记受管连接，拒绝连接")
			return "该节点没有登记受管连接：需要先由人核对主机指纹并显式登记，作业不会自动建立连接", sqlite.StepFailed
		}
		return "读取受管连接记录失败", sqlite.StepFailed
	}
	if strings.TrimSpace(prof.HostKey) == "" {
		r.note(ctx, auditDenied, "受管连接没有固定主机公钥，拒绝连接")
		return "登记的受管连接没有固定主机公钥，拒绝连接", sqlite.StepFailed
	}
	pinned, err := NormalizeHostKey(prof.HostKey)
	if err != nil {
		r.note(ctx, auditDenied, "受管连接登记的主机公钥不可读，拒绝连接")
		return "登记的受管连接主机公钥不可读，拒绝连接", sqlite.StepFailed
	}
	if err := r.svc.conn.Register(profileOf(*prof)); err != nil {
		return "登记受管连接失败：" + err.Error(), sqlite.StepFailed
	}
	r.profile, r.haveProf = profileOf(*prof), true

	observed, err := r.svc.conn.Scan(ctx, r.profile)
	if err != nil {
		return "读取节点主机公钥失败：" + err.Error(), sqlite.StepFailed
	}
	if !HostKeyMatches(pinned, observed) {
		wantFP, _ := Fingerprint(pinned)
		gotFP, _ := Fingerprint(observed)
		r.note(ctx, auditDenied, "主机指纹不匹配，拒绝继续：登记 "+wantFP+"，实际 "+gotFP)
		return "主机指纹不匹配：登记 " + wantFP + "，实际 " + gotFP + "；拒绝继续，请人工核对", sqlite.StepFailed
	}
	fingerprint, _ := Fingerprint(pinned)

	if r.job.Kind == sqlite.ProvKindNodeProvision {
		// Re-installing the toolchain under an execution that is still reading
		// it changes the scene out from under a live agent.
		active, err := r.svc.store.ActiveRunCountForNode(ctx, r.svc.store.Read(), r.job.NodeID)
		if err != nil {
			return "读取节点活动执行失败", sqlite.StepFailed
		}
		if active > 0 {
			r.note(ctx, auditDenied, fmt.Sprintf("节点有 %d 个活动 Run，拒绝重装", active))
			return fmt.Sprintf("该节点有 %d 个活动 Run，拒绝重装：先结束或停止这些 Run", active), sqlite.StepFailed
		}
	}
	return "host_key=" + fingerprint + " 已核对（与登记的固定公钥一致）", sqlite.StepSucceeded
}

// stepBootstrap puts the node side agent in place from the staged package.
//
// Bootstrap has no answer channel of its own, so a failure here cannot be
// called a failure: the transfer may have been cut after the node received
// part of it. The step therefore reports an unknown outcome, the job keeps the
// node locked, and a person resolves it after looking at the node.
func (r *jobRun) stepBootstrap(ctx context.Context) (string, string) {
	if !r.haveProf {
		return "主机公钥未核对，不建立连接", sqlite.StepFailed
	}
	if err := r.svc.conn.Bootstrap(ctx, r.profile); err != nil {
		return "结果未知：安装节点侧代理时没有得到可确认的回执（" + err.Error() +
			"），节点是否已收到无法从控制服务判断；节点保持锁定，请先核对节点现状", stepOutcomeUnknown
	}
	return "节点侧代理已就位", sqlite.StepSucceeded
}

// stepInventory asks the node what it is. What it answers decides which
// package the install steps pick; nothing is assumed about the platform.
func (r *jobRun) stepInventory(ctx context.Context) (string, string) {
	if !r.haveProf {
		return "主机公钥未核对，不读取节点清单", sqlite.StepFailed
	}
	resp, err := r.svc.conn.Call(ctx, r.profile, Request{
		Action: ActionInventory, Root: r.profile.Root,
	}, nil)
	if err != nil {
		return "读取节点清单失败：" + err.Error(), sqlite.StepFailed
	}
	osName := strings.ToLower(strings.TrimSpace(resp.OS))
	arch := strings.ToLower(strings.TrimSpace(resp.Arch))
	if osName != "linux" {
		return fmt.Sprintf("节点报告的操作系统是 %q，只支持 linux", osName), sqlite.StepFailed
	}
	if !containsString(SupportedArches, arch) {
		return fmt.Sprintf("节点报告的架构是 %q，不在支持范围（%s）内", arch, strings.Join(SupportedArches, "、")), sqlite.StepFailed
	}
	r.osName, r.arch = osName, arch
	return "os=" + osName + " arch=" + arch + toolsLine(resp.Tools), sqlite.StepSucceeded
}

// stepInstall installs one package.
//
// The package is resolved for the platform the node reported, verified against
// its own checksum right before it is sent, and installed with the version and
// the digest the node itself checks again. The node's answer is what the step
// reports: an install the node did not verify is a failed step, not a success
// this service inferred.
func (r *jobRun) stepInstall(ctx context.Context, name string) (string, string) {
	if !r.haveProf {
		return "主机公钥未核对，不安装任何包", sqlite.StepFailed
	}
	if !containsString(SupportedPackageNames, name) {
		return "包 " + name + " 不在受支持的清单之内", sqlite.StepFailed
	}
	if r.osName == "" || r.arch == "" {
		return "尚未读到节点平台，不能确定安装哪个预置包", sqlite.StepFailed
	}
	pkg, err := PackageFor(r.svc.ConnectorDir(), name, r.osName, r.arch)
	if err != nil {
		return err.Error(), sqlite.StepFailed
	}
	payload, err := OpenVerifiedPackage(pkg)
	if err != nil {
		return err.Error(), sqlite.StepFailed
	}
	defer payload.Close()

	format := FormatFile
	if name == PackageGit {
		// Git travels as a toolchain tar: a single binary is not what makes a
		// node able to run git.
		format = FormatTar
	}
	resp, err := r.svc.conn.Call(ctx, r.profile, Request{
		Action: ActionInstall, Root: r.profile.Root,
		Package: name, Version: pkg.Version, SHA256: pkg.SHA256, Format: format,
	}, payload)
	if err != nil {
		if nodeRefused(resp) {
			// The node answered and said no: that is a definite failure, and
			// the node's own answer is what ends the job.
			return "安装 " + name + " 被节点拒绝：" + nodeAnswer(resp, err), sqlite.StepFailed
		}
		// No answer came back: the package may or may not have landed.
		return "结果未知：安装 " + name + " 的请求没有得到节点回执（" + err.Error() +
			"），节点保持锁定，请先核对节点现状", stepOutcomeUnknown
	}
	inst := resp.Install
	if inst == nil {
		return "节点没有报告 " + name + " 的安装结论", sqlite.StepFailed
	}
	if inst.Package != name || inst.Version != pkg.Version {
		return fmt.Sprintf("节点报告的安装结论是 %s@%s，与请求的 %s@%s 不一致",
			inst.Package, inst.Version, name, pkg.Version), sqlite.StepFailed
	}
	if !inst.Verified || (inst.SHA256 != "" && inst.SHA256 != pkg.SHA256) {
		return "节点报告 " + name + " 未通过摘要核对，不能算装上", sqlite.StepFailed
	}
	return fmt.Sprintf("package=%s version=%s format=%s changed=%t verified=%t sha256=%s",
		name, inst.Version, format, inst.Changed, inst.Verified, shortDigest(pkg.SHA256)), sqlite.StepSucceeded
}

// ---------------------------------------------------------------------------
// Repository distribution
// ---------------------------------------------------------------------------

// stepResolveSource fixes the two things a distribution must not move: the
// source and the commit.
//
// The source has to be one a person confirmed for this repository in this
// project — the request's remote is what somebody typed, and a repository that
// was never confirmed to live there is refused. The commit is resolved once and
// pinned in the record; from then on it is the only commit the bundle may carry
// and the only HEAD the node may end on.
func (r *jobRun) stepResolveSource(ctx context.Context) (string, string) {
	if r.job.ProjectID == nil || r.job.RepoID == nil {
		return "分发作业缺少项目或仓库", sqlite.StepFailed
	}
	if !r.haveProf {
		return "主机公钥未核对，不解析来源", sqlite.StepFailed
	}
	remote, err := r.svc.ValidateRemote(r.job.Remote)
	if err != nil {
		return err.Error(), sqlite.StepFailed
	}
	trusted, err := r.svc.store.TrustedRemotesForRepo(ctx, r.svc.store.Read(), *r.job.ProjectID, *r.job.RepoID)
	if err != nil {
		return "读取仓库已确认的来源失败", sqlite.StepFailed
	}
	if !trustedRemote(trusted, remote, r.svc.gitHTTPAllowHosts) {
		r.note(ctx, auditDenied, "分发来源 "+redactRemote(remote)+" 不是该仓库已确认的可信来源，拒绝拉取")
		return "来源 " + redactRemote(remote) + " 不是该仓库已确认的可信来源，拒绝拉取", sqlite.StepFailed
	}
	r.remote = remote
	plaintext := IsPlaintextHTTP(remote)
	if plaintext {
		r.note(ctx, auditOK, "分发来源 "+redactRemote(remote)+" 是"+PlaintextHTTPNote)
	}

	root, err := preflight.Canonical(r.profile.Root)
	if err != nil {
		return "受管连接登记的授权根目录不可用：" + err.Error(), sqlite.StepFailed
	}
	target, err := preflight.Canonical(r.job.Path)
	if err != nil {
		return "目标路径不可用：" + err.Error(), sqlite.StepFailed
	}
	if !preflight.Within(root, target, r.node.OS) {
		r.note(ctx, auditDenied, "目标路径不在节点的授权根目录内，拒绝分发")
		return "目标路径不在节点授权根目录内，拒绝分发", sqlite.StepFailed
	}
	r.root, r.canonicalPath = root, target

	if pinned := strings.ToLower(strings.TrimSpace(r.job.OID)); pinned != "" {
		if !IsFullOID(pinned) {
			return "作业记录里固定的提交不是完整对象 ID", sqlite.StepFailed
		}
		r.oid = pinned
	} else {
		oid, err := r.svc.git.Resolve(ctx, FetchInput{
			Remote: r.remote, Ref: r.job.Ref, CredentialRef: r.job.CredentialRef,
		})
		if err != nil {
			return "无法把引用固定到一个提交：" + err.Error(), sqlite.StepFailed
		}
		if !IsFullOID(oid) {
			return "引用没有解析到一个完整的提交对象 ID", sqlite.StepFailed
		}
		now := r.svc.nowMS()
		err = r.svc.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return r.svc.store.PinProvisionOID(ctx, tx, r.job.ID, oid, now)
		})
		if err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return "作业已经固定了另一个提交，拒绝重新解析", sqlite.StepFailed
			}
			return "固定提交失败", sqlite.StepFailed
		}
		r.oid = oid
	}
	detail := "source=" + redactRemote(r.remote) + " ref=" + r.job.Ref + " oid=" + shortOID(r.oid)
	if plaintext {
		detail += "（" + PlaintextHTTPNote + "）"
	}
	return detail, sqlite.StepSucceeded
}

// stepFetchBundle has the central service fetch exactly the pinned commit and
// write it as one bundle.
//
// What travels to the node is a bundle file, never a repository URL and never a
// credential: the node has no way out and no key to give it one.
func (r *jobRun) stepFetchBundle(ctx context.Context) (string, string) {
	if r.oid == "" || r.remote == "" {
		return "来源或提交未固定，不生成 bundle", sqlite.StepFailed
	}
	bundle, err := r.svc.git.Bundle(ctx, FetchInput{
		Remote: r.remote, Ref: r.job.Ref, CredentialRef: r.job.CredentialRef,
	}, r.oid)
	if err != nil {
		return "无法生成 bundle：" + err.Error(), sqlite.StepFailed
	}
	r.bundlePath = bundle.Path
	sum, size, err := hashFile(bundle.Path)
	if err != nil {
		return "无法核对 bundle：" + err.Error(), sqlite.StepFailed
	}
	if bundle.Size > 0 && size != bundle.Size {
		return "bundle 文件大小与生成时不一致，不发出去", sqlite.StepFailed
	}
	r.bundleSHA, r.sentSize = sum, size
	detail := fmt.Sprintf("oid=%s bundle=%d 字节 sha256=%s", shortOID(bundle.OID), size, shortDigest(sum))
	if IsPlaintextHTTP(r.remote) {
		detail += "（" + PlaintextHTTPNote + "）"
	}
	return detail, sqlite.StepSucceeded
}

// stepDistribute hands the bundle to the node for one path at one pinned commit.
//
// The node checks the path against its own root, checks the bundle carries that
// commit, checks the HEAD it ends on and refuses a directory that is not empty
// unless it is exactly this repository at exactly this commit. None of that is
// re-derived here: what the step records is what the node reported, and a
// distribution the node did not verify is a failed step.
func (r *jobRun) stepDistribute(ctx context.Context) (string, string) {
	if r.bundlePath == "" || r.oid == "" || r.canonicalPath == "" {
		return "没有可发送的 bundle 或目标路径，不执行分发", sqlite.StepFailed
	}
	f, err := os.Open(r.bundlePath)
	if err != nil {
		return "bundle 文件已不可读", sqlite.StepFailed
	}
	defer f.Close()

	resp, err := r.svc.conn.Call(ctx, r.profile, Request{
		Action: ActionDistribute, Root: r.profile.Root,
		Path: r.canonicalPath, OID: r.oid, SHA256: r.bundleSHA,
	}, f)
	if err != nil {
		if nodeRefused(resp) {
			// The node answered and said no (an occupied path, a bundle it did
			// not accept, a path outside its root): a definite failure.
			return "分发被节点拒绝：" + nodeAnswer(resp, err), sqlite.StepFailed
		}
		// No answer came back: the directory may be half there, and whether it
		// is can only be found out on the node.
		return "结果未知：分发请求没有得到节点回执（" + err.Error() +
			"），节点保持锁定，请先核对节点上的目录再决定重试或取消", stepOutcomeUnknown
	}
	dist := resp.Distributed
	if dist == nil {
		return "节点没有报告分发结论", sqlite.StepFailed
	}
	head := strings.ToLower(strings.TrimSpace(dist.Head))
	if head == "" {
		head = strings.ToLower(strings.TrimSpace(resp.Head))
	}
	if head != r.oid {
		return fmt.Sprintf("节点报告的 HEAD 是 %s，与固定的提交 %s 不一致",
			shortOID(head), shortOID(r.oid)), sqlite.StepFailed
	}
	if !dist.Verified {
		return "节点报告分发未通过核实（固定提交、工作区干净、归属本目录）", sqlite.StepFailed
	}
	landed, err := preflight.Canonical(dist.Path)
	if err != nil {
		return "节点报告的仓库路径不可用：" + err.Error(), sqlite.StepFailed
	}
	if !preflight.Within(r.root, landed, r.node.OS) {
		return "节点报告的仓库路径不在授权根目录内", sqlite.StepFailed
	}
	if preflight.Key(landed, r.node.OS) != preflight.Key(r.canonicalPath, r.node.OS) {
		return "节点报告的仓库路径与请求的路径不一致", sqlite.StepFailed
	}

	r.sentHead, r.sentDirty, r.canonicalPath = head, resp.Dirty, landed
	now := r.svc.nowMS()
	err = r.svc.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return r.svc.store.RecordProvisionObservation(ctx, tx, r.job.ID, &r.sentHead, &r.sentDirty, nil, now)
	})
	if err != nil {
		return "记录节点报告的分发结果失败", sqlite.StepFailed
	}
	return fmt.Sprintf("path=%s branch=%s head=%s changed=%t dirty=%t verified=%t",
		landed, dist.Branch, shortOID(head), dist.Changed, resp.Dirty, dist.Verified), sqlite.StepSucceeded
}

// stepBinding leaves a pending binding behind.
//
// A job never confirms a binding: what the node reported is recorded, and a
// person still compares it with what the node holds. An existing binding is
// never rewritten or replaced — the same repository at the same path is
// reported as it is, and any other combination is a conflict for a person to
// resolve.
//
// A binding this project, repository and node had before and that was archived
// is revived in place, exactly as the HTTP create-binding call revives one:
// UNIQUE(project_id, repo_id, node_id) still covers the archived row, so a
// second row could never be inserted, and the slot is the same one the person
// archived. The revival moves the binding to the path this distribution wrote
// and leaves it pending for a person to confirm.
func (r *jobRun) stepBinding(ctx context.Context) (string, string) {
	if r.job.ProjectID == nil || r.job.RepoID == nil {
		return "分发作业缺少项目或仓库", sqlite.StepFailed
	}
	if r.sentHead == "" || r.canonicalPath == "" {
		return "没有分发后的现场，不能建立绑定", sqlite.StepFailed
	}
	projectID, repoID := *r.job.ProjectID, *r.job.RepoID
	pathKey := preflight.Key(r.canonicalPath, r.node.OS)
	now := r.svc.nowMS()
	head, dirty := r.sentHead, r.sentDirty
	var bindingID string
	var reused, revived bool

	err := r.svc.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		bindings, err := r.svc.store.ListBindingsByNode(ctx, tx, r.job.NodeID)
		if err != nil {
			return err
		}
		for _, b := range bindings {
			switch {
			case b.RepoID == repoID && b.ProjectID == projectID && b.PathKey == pathKey:
				// The same repository is already bound here: report it as it
				// is and leave its state alone.
				bindingID, reused = b.ID, true
				return r.svc.store.RecordProvisionObservation(ctx, tx, r.job.ID, &head, &dirty, &b.ID, now)
			case b.RepoID == repoID && b.ProjectID == projectID:
				return fmt.Errorf("%w: 该仓库在这台节点上已绑定在另一个路径 %s", sqlite.ErrConflict, b.CanonicalPath)
			case b.PathKey == pathKey:
				return fmt.Errorf("%w: 该路径在这台节点上已绑定到另一个仓库", sqlite.ErrConflict)
			}
		}
		// Nothing live occupies this slot or this path. An archived binding of
		// the same project, repository and node is the row to bring back: its
		// path edit clears the archive mark, so no second row is inserted into
		// a slot UNIQUE(project_id, repo_id, node_id) still covers.
		all, err := r.svc.store.ListBindingsByNodeAll(ctx, tx, r.job.NodeID, true)
		if err != nil {
			return err
		}
		for i := range all {
			b := all[i]
			if b.ArchivedAt == nil || b.ProjectID != projectID || b.RepoID != repoID {
				continue
			}
			updated, err := r.svc.store.UpdateBindingPath(ctx, tx, b.ID, r.canonicalPath, pathKey, b.Revision, now)
			if err != nil {
				if errors.Is(err, sqlite.ErrConflict) {
					return fmt.Errorf("%w: 该路径在这台节点上已绑定到另一个仓库，已归档的绑定不能在这里复活", sqlite.ErrConflict)
				}
				return err
			}
			bindingID, revived = updated.ID, true
			return r.svc.store.RecordProvisionObservation(ctx, tx, r.job.ID, &head, &dirty, &updated.ID, now)
		}
		id := uuid.NewString()
		if err := r.svc.store.InsertBinding(ctx, tx, sqlite.Binding{
			ID: id, ProjectID: projectID, RepoID: repoID, NodeID: r.job.NodeID,
			CanonicalPath: r.canonicalPath, PathKey: pathKey, State: bindingPending,
			ObservedHead: &head, ObservedDirty: &dirty, ObservedAt: &now,
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		bindingID = id
		return r.svc.store.RecordProvisionObservation(ctx, tx, r.job.ID, &head, &dirty, &id, now)
	})
	if err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			r.note(ctx, auditDenied, "未建立绑定："+err.Error())
			return "未建立绑定：" + err.Error(), sqlite.StepFailed
		}
		return "建立待确认绑定失败：" + err.Error(), sqlite.StepFailed
	}
	r.bindingID = bindingID
	if revived {
		return "重新启用已归档的绑定 " + bindingID + " 到 " + r.canonicalPath +
			"：head=" + shortOID(head) + "，仍需人工确认", sqlite.StepSucceeded
	}
	if reused {
		return "该仓库在这台节点上已有绑定 " + bindingID + "，未新建也未确认（仍需人工确认）", sqlite.StepSucceeded
	}
	return "建立待确认绑定 " + bindingID + "：head=" + shortOID(head) + "，仍需人工确认", sqlite.StepSucceeded
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

// isWriteStep reports whether a step can change something on the node. Only
// these steps can end in an unknown outcome: a read step that did not finish
// changed nothing, and cancelling it is exact.
func isWriteStep(name string) bool {
	switch name {
	case StepBootstrap, StepDistribute:
		return true
	}
	_, install := strings.CutPrefix(name, StepInstallPrefix)
	return install
}

// nodeRefused reports whether a failed call carried the node's own answer. The
// node agent writes every refusal into the response (Error and Code), so a
// response that says something is a refusal the node made, and a call that
// failed without one never reached a conclusion: the outcome is unknown, and
// the node stays locked.
func nodeRefused(resp Response) bool {
	return resp.Error != "" || resp.Code != ""
}

// nodeAnswer is what the node said, falling back to the transport error.
func nodeAnswer(resp Response, err error) string {
	if resp.Error != "" {
		return resp.Error
	}
	if err != nil {
		return err.Error()
	}
	return "节点拒绝了请求"
}

// trustedRemote reports whether one validated remote is among the remotes a
// person confirmed for the repository. Both sides are validated the same way —
// including the plaintext HTTP allow list — so the comparison is on the canon
// the connection layer would actually use.
func trustedRemote(trusted []string, remote string, allowHosts []string) bool {
	for _, candidate := range trusted {
		validated, err := ValidateRemoteWithHTTPAllowHosts(candidate, allowHosts)
		if err != nil {
			continue
		}
		if validated == remote {
			return true
		}
	}
	return false
}

// toolsLine summarizes the tools a node reported, bounded: a node answer is
// evidence, not something to paste whole into a record.
func toolsLine(tools []Tool) string {
	if len(tools) == 0 {
		return " tools=(none)"
	}
	parts := make([]string, 0, len(tools))
	for _, t := range tools {
		if len(parts) >= 8 {
			parts = append(parts, "…")
			break
		}
		state := "未安装"
		if t.Available {
			state = "可用"
		}
		version := t.Version
		if version == "" {
			version = "-"
		}
		parts = append(parts, t.Name+"@"+version+":"+state)
	}
	return " tools=" + strings.Join(parts, ",")
}

// hashFile is the digest and the size of one transfer file.
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, errors.New("文件不可读")
	}
	defer f.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	if err != nil {
		return "", 0, errors.New("文件读取失败")
	}
	return hex.EncodeToString(sum.Sum(nil)), n, nil
}

// shortDigest is the first 12 hex digits of a digest, for a detail line.
func shortDigest(digest string) string {
	if len(digest) <= 12 {
		return digest
	}
	return digest[:12]
}

func actorOf(job *sqlite.ProvisionJob) string {
	if job.CreatedBy == nil {
		return ""
	}
	return *job.CreatedBy
}

func kindLabel(kind string) string {
	switch kind {
	case sqlite.ProvKindNodeProvision:
		return "节点装配"
	case sqlite.ProvKindRepoDistribution:
		return "仓库分发"
	}
	return kind
}

func stateLabel(state string) string {
	switch state {
	case sqlite.ProvSucceeded:
		return "成功"
	case sqlite.ProvFailed:
		return "失败"
	case sqlite.ProvCancelled:
		return "已取消"
	case sqlite.ProvUnknown:
		return "结果未知"
	}
	return state
}
