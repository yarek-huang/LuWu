package managedssh

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// maxScanOutput bounds what one key scan may print: a handful of lines, never
// more. A host that answers with a stream is not a host to keep reading.
const maxScanOutput = 64 << 10

// Scan reads the host public key a managed node presents and returns one line
// for a person to compare out of band:
//
//	ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI...
//
// The host name is left out on purpose: what a person compares is the algorithm
// and the key, and a line with a host name in front of it can be pasted into any
// known_hosts file for any host. Register takes exactly this form.
//
// Scan trusts nothing. It does not write the managed known_hosts, does not
// accept the key it saw and does not let a later connection use it: the only
// thing that pins a host key is Register with a HostKey the operator verified by
// another channel. Scanning a node that is already registered and getting a
// different key is an error rather than a new answer.
//
// Only Host and Port are used from the profile; a profile that has not been
// completed yet (no credential, no host key, no root) can still be scanned.
func (m *Manager) Scan(ctx context.Context, p Profile) (string, error) {
	if m == nil {
		return "", ErrClosed
	}
	host, port, err := p.scanTarget()
	if err != nil {
		return "", err
	}
	// A registered node has a pinned key: seeing another one is the one answer
	// worth stopping for.
	if pinned, ok := m.pinnedForKeyScan(p); ok {
		key, scanErr := m.scanHost(ctx, host, port)
		if scanErr != nil {
			return "", scanErr
		}
		if key != pinned.HostKey {
			return "", fmt.Errorf("managedssh: %s:%d 出示的主机公钥与节点 %q 登记的不一致",
				host, port, pinned.NodeID)
		}
		return key, nil
	}
	return m.scanHost(ctx, host, port)
}

// scanHost runs the key scan and picks one line out of what the host offered.
func (m *Manager) scanHost(ctx context.Context, host string, port int) (string, error) {
	_, keyscan := m.bins()
	argv := []string{
		keyscan,
		"-T", "5",
		"-p", strconv.Itoa(port),
		// Only the algorithms this package can pin: an ssh-dss key is not an
		// answer, it is an old node, and asking for it would only hide that.
		"-t", "ed25519,ecdsa,rsa",
		host,
	}
	out, err := m.runOne(ctx, argv, nil, maxScanOutput)
	if err != nil {
		return "", fmt.Errorf("managedssh: 读取 %s:%d 的主机公钥失败: %w", host, port, err)
	}
	found := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			// ssh-keyscan prints a comment per host; it is not a key.
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		key, perr := ParseHostKey(fields[1] + " " + fields[2])
		if perr != nil {
			continue
		}
		found[strings.Fields(key)[0]] = key
	}
	for _, algo := range preferredHostKeyOrder {
		if key, ok := found[algo]; ok {
			return key, nil
		}
	}
	return "", fmt.Errorf("managedssh: %s:%d 没有出示可核对的主机公钥", host, port)
}

// pinnedForKeyScan returns the registration a scan is about, if the profile
// names one. It is only used to notice a changed key; it authorises nothing.
func (m *Manager) pinnedForKeyScan(p Profile) (Profile, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.ConnectionRef != "" {
		if prof, ok := m.byRef[p.ConnectionRef]; ok {
			return prof, true
		}
	}
	if p.NodeID != "" {
		if prof, ok := m.byNode[p.NodeID]; ok {
			return prof, true
		}
	}
	return Profile{}, false
}
