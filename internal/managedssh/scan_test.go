package managedssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScanReturnsOneVerifiableKeyLine: a scan reports the algorithm and the key
// with no host name in front of it, because the host name is not what a person
// compares out of band.
func TestScanReturnsOneVerifiableKeyLine(t *testing.T) {
	m, fake, _ := testManager(t)
	p := Profile{Host: "box.example.invalid", Port: 2222}
	scanOut := strings.Join([]string{
		"# box.example.invalid:2222 SSH-2.0-OpenSSH_9.6",
		"[box.example.invalid]:2222 ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQ",
		"[box.example.invalid]:2222 ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTY",
		"[box.example.invalid]:2222 " + testHostKey,
		"",
	}, "\n")
	fake.handler = func(argv []string) (Process, error) { return newScriptProc(scanOut, nil), nil }

	got, err := m.Scan(context.Background(), p)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	// The strong key wins, and the line is the canonical algorithm + key.
	if got != testHostKey {
		t.Fatalf("scan = %q, want %q", got, testHostKey)
	}
	argv := fake.last()
	if argv[0] != defaultScanBinary {
		t.Fatalf("binary = %q", argv[0])
	}
	if !hasFlag(argv, "-p") || argv[indexOf(argv, "-p")+1] != "2222" {
		t.Fatalf("scan argv does not pin the port: %v", argv)
	}
	if argv[len(argv)-1] != "box.example.invalid" {
		t.Fatalf("scan target = %q", argv[len(argv)-1])
	}
	// A scan writes nothing: the managed known_hosts still does not exist and no
	// node was registered by it.
	if _, err := os.Stat(filepath.Join(m.Dir(), KnownHostsFile)); !os.IsNotExist(err) {
		t.Fatalf("a scan wrote the managed known_hosts: %v", err)
	}
	if len(m.Nodes()) != 0 {
		t.Fatalf("a scan registered a node: %v", m.Nodes())
	}
}

// TestScanReportsAChangedKeyOfARegisteredNode: once a host key is pinned,
// seeing another one is the answer worth stopping for.
func TestScanReportsAChangedKeyOfARegisteredNode(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	// The same key is not an error.
	fake.handler = func(argv []string) (Process, error) {
		return newScriptProc("box.example.invalid:2222 "+testHostKey+"\n", nil), nil
	}
	if got, err := m.Scan(context.Background(), p); err != nil || got != testHostKey {
		t.Fatalf("scan of the pinned key = %q (%v)", got, err)
	}
	// A different key is.
	fake.handler = func(argv []string) (Process, error) {
		return newScriptProc("box.example.invalid:2222 "+otherHostKey+"\n", nil), nil
	}
	if _, err := m.Scan(context.Background(), p); err == nil {
		t.Fatal("a changed host key was reported as the pinned one")
	} else if !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("error = %v", err)
	}
}

// TestScanRefusesWhenTheHostOffersNothingUsable: a host that answers with no key
// this package can pin, or with a key it cannot check, is not an answer.
func TestScanRefusesWhenTheHostOffersNothingUsable(t *testing.T) {
	m, fake, _ := testManager(t)
	p := Profile{Host: "box.example.invalid"}
	fake.handler = func(argv []string) (Process, error) {
		return newScriptProc("# nothing here\n", nil), nil
	}
	if _, err := m.Scan(context.Background(), p); err == nil {
		t.Fatal("a scan with no key was accepted")
	}
	fake.handler = func(argv []string) (Process, error) {
		return newScriptProc("box.example.invalid ssh-dss AAAAB3NzaC1kc3MAAACBAP\n", nil), nil
	}
	if _, err := m.Scan(context.Background(), p); err == nil {
		t.Fatal("a scan offering only an ssh-dss key was accepted")
	}
	fake.handler = func(argv []string) (Process, error) {
		return newScriptProc("", errors.New("exit status 1")), nil
	}
	if _, err := m.Scan(context.Background(), p); err == nil {
		t.Fatal("a failed scan was reported as success")
	}
}

// TestScanRefusesAHostItCannotPassToTheScanner: the host is an argv element of
// ssh-keyscan, so a host that reads as an option is refused before anything runs.
func TestScanRefusesAHostItCannotPassToTheScanner(t *testing.T) {
	m, fake, _ := testManager(t)
	for _, host := range []string{"-p 22 box", "box;rm -rf /", "*.example.invalid", "", "box example"} {
		if _, err := m.Scan(context.Background(), Profile{Host: host}); err == nil {
			t.Fatalf("host %q was scanned", host)
		}
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("a scan started a process for a refused host: %v", fake.calls())
	}
}
