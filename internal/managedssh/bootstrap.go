package managedssh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// maxPackageBytes bounds the node agent this package will read and ship. A
// staged file bigger than this is not a node agent.
const maxPackageBytes = 256 << 20

// Bootstrap installs the node agent the operator staged on this machine onto one
// managed node, at $HOME/.local/share/luwu/bin/luwu-node.
//
// What travels is only what the operator staged: DIR/packages/linux-<arch>/
// luwu-node together with its own .sha256 file. This package downloads nothing
// and installs nothing else — no git, no hc, no coding CLI — and it runs no
// installation script: the three commands it uses are fixed literals of this
// package.
//
// The landing is safe and atomic:
//
//  1. the payload is written to a private temporary file (0700, umask 077)
//     under the managed bin directory, and the node prints that file's digest;
//  2. the digest is compared with the digest the operator staged; a mismatch
//     removes the temporary file and changes nothing that is installed;
//  3. only then is the file moved into place with one rename, so a reader sees
//     either the previous agent or the new one.
//
// The temporary path is fixed, so two installations on one node must not overlap:
// Bootstrap holds that node's own lock for the whole exchange.
func (m *Manager) Bootstrap(ctx context.Context, p Profile) error {
	prof, err := m.resolve(p)
	if err != nil {
		return err
	}
	gate := m.gate(prof.NodeID)
	gate.Lock()
	defer gate.Unlock()

	platform, err := m.detectPlatform(ctx, prof)
	if err != nil {
		return err
	}
	payload, digest, err := m.readPackage(platform)
	if err != nil {
		return err
	}

	receive, err := m.argv(prof, cmdReceive)
	if err != nil {
		return err
	}
	out, err := m.runOne(ctx, receive, bytes.NewReader(payload), maxScanOutput)
	if err != nil {
		return fmt.Errorf("managedssh: 向节点 %s 传输 luwu-node 失败: %w", prof.NodeID, err)
	}
	remote, derr := parseDigest(string(out))
	if derr != nil {
		m.discard(ctx, prof)
		return fmt.Errorf("managedssh: 节点 %s 没有报告落地文件的摘要: %w", prof.NodeID, derr)
	}
	if remote != digest {
		m.discard(ctx, prof)
		return fmt.Errorf("managedssh: 节点 %s 上的摘要与暂存包不一致，未安装", prof.NodeID)
	}

	install, err := m.argv(prof, cmdInstall)
	if err != nil {
		return err
	}
	if _, err := m.runOne(ctx, install, nil, maxScanOutput); err != nil {
		m.discard(ctx, prof)
		return fmt.Errorf("managedssh: 在节点 %s 上原子落地 luwu-node 失败: %w", prof.NodeID, err)
	}
	return nil
}

// Platform reports which staged package one managed node needs. It reads the
// node's own kernel and machine with one fixed literal command and refuses
// anything this build ships no package for.
func (m *Manager) Platform(ctx context.Context, p Profile) (string, error) {
	prof, err := m.resolve(p)
	if err != nil {
		return "", err
	}
	return m.detectPlatform(ctx, prof)
}

func (m *Manager) detectPlatform(ctx context.Context, prof Profile) (string, error) {
	argv, err := m.argv(prof, cmdPlatform)
	if err != nil {
		return "", err
	}
	out, err := m.runOne(ctx, argv, nil, maxScanOutput)
	if err != nil {
		return "", fmt.Errorf("managedssh: 读取节点 %s 的平台失败: %w", prof.NodeID, err)
	}
	lines := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) != 2 {
		return "", fmt.Errorf("managedssh: 节点 %s 报告的平台不是「内核 + 机器」两行", prof.NodeID)
	}
	return platformOf(lines[0], lines[1])
}

// platformOf maps what uname prints onto one staged package directory. Only
// linux-amd64 and linux-arm64 are shipped; everything else is refused rather
// than mapped onto a nearby package that would not run.
func platformOf(kernel, machine string) (string, error) {
	if !strings.EqualFold(kernel, "Linux") {
		return "", fmt.Errorf("managedssh: 节点内核 %q 不在受支持的平台之内（只支持 Linux）", kernel)
	}
	switch strings.ToLower(machine) {
	case "x86_64", "amd64":
		return PlatformLinuxAMD64, nil
	case "aarch64", "arm64":
		return PlatformLinuxARM64, nil
	}
	return "", fmt.Errorf("managedssh: 节点架构 %q 不在受支持的平台之内（只支持 amd64 与 arm64）", machine)
}

// readPackage reads the staged node agent and its own digest file, and checks
// that the two agree. A staged file that does not match its own checksum is
// never shipped: the operator's staging is what this trusts, and a half-written
// staging is not it.
func (m *Manager) readPackage(platform string) (payload []byte, digest string, err error) {
	dir := filepath.Join(m.dir, PackagesDir, platform)
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, "", fmt.Errorf("managedssh: 暂存目录 %s 不可用: %w", dir, err)
	}
	binPath := filepath.Join(realDir, NodeAgentName)
	sumPath := binPath + CheckSuffix

	// Lstat, and then the same containment rule the credentials get: a staging
	// name that resolves outside its own package directory is not the operator's
	// package, whatever it points at.
	info, err := os.Lstat(binPath)
	if err != nil {
		return nil, "", fmt.Errorf("managedssh: 读不到暂存的节点代理 %s: %w", binPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, lerr := filepath.EvalSymlinks(binPath)
		if lerr != nil {
			return nil, "", fmt.Errorf("managedssh: 暂存的节点代理 %s 是断开的符号链接: %w", binPath, lerr)
		}
		if !within(realDir, resolved) {
			return nil, "", fmt.Errorf("managedssh: 暂存的节点代理 %s 指向 %s 之外，拒绝", binPath, realDir)
		}
		if info, err = os.Stat(resolved); err != nil {
			return nil, "", fmt.Errorf("managedssh: 读不到暂存的节点代理 %s: %w", binPath, err)
		}
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("managedssh: 暂存的节点代理 %s 不是普通文件", binPath)
	}
	if info.Size() > maxPackageBytes {
		return nil, "", fmt.Errorf("managedssh: 暂存的节点代理 %s 超过 %d 字节上限", binPath, maxPackageBytes)
	}
	sumBytes, err := os.ReadFile(sumPath)
	if err != nil {
		return nil, "", fmt.Errorf("managedssh: 读不到节点代理的校验文件 %s: %w", sumPath, err)
	}
	want, derr := parseDigest(string(sumBytes))
	if derr != nil {
		return nil, "", fmt.Errorf("managedssh: 校验文件 %s 不是一份 sha256: %w", sumPath, derr)
	}
	payload, err = os.ReadFile(binPath)
	if err != nil {
		return nil, "", fmt.Errorf("managedssh: 读不到暂存的节点代理 %s: %w", binPath, err)
	}
	sum := sha256.Sum256(payload)
	if got := hex.EncodeToString(sum[:]); got != want {
		return nil, "", fmt.Errorf("managedssh: 暂存的节点代理 %s 与 %s 不一致（%s）", binPath, sumPath, got)
	}
	return payload, want, nil
}

// discard removes a staged file that will not be installed. A failure to clean
// up is not reported: the install already failed and the node is unchanged.
func (m *Manager) discard(ctx context.Context, prof Profile) {
	argv, err := m.argv(prof, cmdDiscard)
	if err != nil {
		return
	}
	_, _ = m.runOne(ctx, argv, nil, maxScanOutput)
}

// parseDigest finds the one sha256 in a tool's output. Both `sha256sum` and
// `shasum -a 256` print the hex digest first, and the operator's .sha256 file
// carries it the same way.
func parseDigest(text string) (string, error) {
	for _, field := range strings.Fields(text) {
		candidate := strings.ToLower(strings.TrimSpace(field))
		if len(candidate) != 64 {
			continue
		}
		if _, err := hex.DecodeString(candidate); err != nil {
			continue
		}
		return candidate, nil
	}
	return "", errors.New("没有找到 64 位的 sha256 摘要")
}
