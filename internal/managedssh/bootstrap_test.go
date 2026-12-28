package managedssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bootstrapTransport answers the three commands a bootstrap runs, and reports
// what each one received.
type bootstrapTransport struct {
	fake *fakeSSH
	// platform is what `uname -s; uname -m` prints.
	platform string
	// receiveDigest is what the node prints after staging the payload; empty
	// means "the digest of what was actually received".
	receiveDigest string
	// installed is the payload the receive step was given.
	installed []byte
	// remote is the remote text the receive step was actually run with.
	receiveArgv []string
}

func installBootstrapTransport(t *testing.T, fake *fakeSSH, bt *bootstrapTransport) {
	t.Helper()
	fake.handler = func(argv []string) (Process, error) {
		remote := argv[len(argv)-1]
		switch remote {
		case cmdPlatform:
			return newScriptProc(bt.platform+"\n", nil), nil
		case cmdReceive:
			// The payload arrives on stdin, so the digest this fake prints is
			// the digest of what it actually received — unless the test says
			// otherwise, to reproduce a node that got something else.
			bt.receiveArgv = argv
			return newScriptAfterEOF(func(input string) string {
				bt.installed = []byte(input)
				if bt.receiveDigest != "" {
					return bt.receiveDigest + "  .incoming\n"
				}
				return digestOf(bt.installed) + "  .incoming\n"
			}), nil
		case cmdInstall, cmdDiscard:
			return newScriptProc("", nil), nil
		}
		return nil, errors.New("fake: 没安排这条命令: " + remote)
	}
}

// TestBootstrapShipsTheStagedPackageAndLandsItAtomically: what travels is the
// operator's own staged file, its digest is compared on the node, and only then
// is it moved into place.
func TestBootstrapShipsTheStagedPackageAndLandsItAtomically(t *testing.T) {
	m, fake, dir := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	body := []byte("#!/bin/sh\n# luwu-node\n")
	digest := writePackage(t, dir, PlatformLinuxAMD64, body)
	bt := &bootstrapTransport{platform: "Linux\nx86_64"}
	installBootstrapTransport(t, fake, bt)

	if err := m.Bootstrap(context.Background(), p); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	remotes := fake.remotes()
	if len(remotes) != 3 {
		t.Fatalf("remotes = %q, want the platform read, the receive and the install", remotes)
	}
	if remotes[0] != cmdPlatform || remotes[1] != cmdReceive || remotes[2] != cmdInstall {
		t.Fatalf("remotes = %q", remotes)
	}
	if string(bt.installed) != string(body) {
		t.Fatalf("the node received %d bytes, want %d", len(bt.installed), len(body))
	}
	// The receive step was run with a fixed argv: the profile's host, user and
	// port, and the one literal command — nothing else.
	if !hasFlag(bt.receiveArgv, "-p") || bt.receiveArgv[indexOf(bt.receiveArgv, "-p")+1] != "2222" {
		t.Fatalf("receive argv = %v", bt.receiveArgv)
	}
	if !strings.Contains(bt.receiveArgv[len(bt.receiveArgv)-2], "box.example.invalid") &&
		bt.receiveArgv[len(bt.receiveArgv)-2] != "box.example.invalid" {
		t.Fatalf("receive host = %q", bt.receiveArgv[len(bt.receiveArgv)-2])
	}
	_ = digest
}

// TestBootstrapRefusesADigestTheNodeDidNotGet: the node prints the digest of what
// it actually staged. A mismatch removes the staged file and installs nothing.
func TestBootstrapRefusesADigestTheNodeDidNotGet(t *testing.T) {
	m, fake, dir := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	writePackage(t, dir, PlatformLinuxAMD64, []byte("#!/bin/sh\n"))
	bt := &bootstrapTransport{platform: "Linux\nx86_64", receiveDigest: strings.Repeat("0", 64)}
	installBootstrapTransport(t, fake, bt)

	err := m.Bootstrap(context.Background(), p)
	if err == nil {
		t.Fatal("a payload whose digest did not match was installed")
	}
	if !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("error = %v", err)
	}
	remotes := fake.remotes()
	if len(remotes) != 3 || remotes[2] != cmdDiscard {
		t.Fatalf("remotes = %q, want the staged file discarded and nothing installed", remotes)
	}
	for _, remote := range remotes {
		if remote == cmdInstall {
			t.Fatal("the file was moved into place after a digest mismatch")
		}
	}
}

// TestBootstrapRefusesAPackageItsOwnChecksumDisagreesWith: the staged digest is
// the operator's statement of what the file is. A file that does not match it is
// never shipped, and nothing is started at all.
func TestBootstrapRefusesAPackageItsOwnChecksumDisagreesWith(t *testing.T) {
	m, fake, dir := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	writePackage(t, dir, PlatformLinuxAMD64, []byte("#!/bin/sh\n"))
	// Replace the checksum file with a different digest.
	sumPath := filepath.Join(dir, PackagesDir, PlatformLinuxAMD64, NodeAgentName+CheckSuffix)
	if err := os.WriteFile(sumPath, []byte(strings.Repeat("b", 64)+"\n"), 0o600); err != nil {
		t.Fatalf("write checksum: %v", err)
	}
	if err := m.Bootstrap(context.Background(), p); err == nil {
		t.Fatal("a package that disagrees with its own checksum was shipped")
	}
	// Reading the node's platform is a read and costs nothing; nothing may be
	// shipped or installed for a package that does not hold up.
	for _, remote := range fake.remotes() {
		if remote != cmdPlatform {
			t.Fatalf("something was shipped for an unusable package: %q", remote)
		}
	}

	// A missing package, and a missing checksum file, are the same refusal.
	empty := testProfile("node-b", "managed:node-b", "b.example.invalid")
	if err := m.Register(empty); err != nil {
		t.Fatalf("register second: %v", err)
	}
	if err := os.Remove(sumPath); err != nil {
		t.Fatalf("remove checksum: %v", err)
	}
	before := len(fake.calls())
	if err := m.Bootstrap(context.Background(), empty); err == nil {
		t.Fatal("a package without a checksum was shipped")
	}
	for _, remote := range fake.remotes()[before:] {
		if remote != cmdPlatform {
			t.Fatalf("something was shipped for an unusable package: %q", remote)
		}
	}
}

// TestBootstrapRefusesAPlatformNoPackageIsStagedFor: only the two packages the
// operator staged exist. Another kernel or architecture is refused rather than
// mapped onto a neighbouring package that would not run.
func TestBootstrapRefusesAPlatformNoPackageIsStagedFor(t *testing.T) {
	for _, tc := range []struct{ name, out string }{
		{"darwin", "Darwin\narm64\n"},
		{"riscv", "Linux\nriscv64\n"},
		{"one line", "Linux\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, fake, dir := testManager(t)
			p := testProfile("node-a", "managed:node-a", "box.example.invalid")
			if err := m.Register(p); err != nil {
				t.Fatalf("register: %v", err)
			}
			writePackage(t, dir, PlatformLinuxAMD64, []byte("#!/bin/sh\n"))
			bt := &bootstrapTransport{platform: tc.out}
			installBootstrapTransport(t, fake, bt)
			if err := m.Bootstrap(context.Background(), p); err == nil {
				t.Fatal("a node with no staged package was assembled")
			}
			for _, remote := range fake.remotes() {
				if remote != cmdPlatform {
					t.Fatalf("something was run after the platform was refused: %q", remote)
				}
			}
		})
	}
}

// TestBootstrapPicksTheArchPackage: an arm64 node gets the arm64 package.
func TestBootstrapPicksTheArchPackage(t *testing.T) {
	m, fake, dir := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	amd := writePackage(t, dir, PlatformLinuxAMD64, []byte("amd64 body"))
	arm := writePackage(t, dir, PlatformLinuxARM64, []byte("arm64 body"))
	if amd == arm {
		t.Fatal("the two staged packages are the same bytes; the test would prove nothing")
	}
	bt := &bootstrapTransport{platform: "Linux\naarch64\n"}
	installBootstrapTransport(t, fake, bt)
	if err := m.Bootstrap(context.Background(), p); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if string(bt.installed) != "arm64 body" {
		t.Fatalf("the node received %q, want the arm64 package", bt.installed)
	}
}

// TestBootstrapRefusesAnUnregisteredProfile: nothing is shipped to a node this
// service never registered.
func TestBootstrapRefusesAnUnregisteredProfile(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Bootstrap(context.Background(), p); err == nil {
		t.Fatal("an unregistered node was assembled")
	} else if !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("error = %v", err)
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("a process was started for an unregistered node: %v", fake.remotes())
	}
}
