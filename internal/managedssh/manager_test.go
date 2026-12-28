package managedssh

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRegisterWritesTheManagedKnownHosts: the host key an operator verified is
// the only one ssh is told about, in the package's own known_hosts, and the
// entry carries the port when it is not 22.
func TestRegisterWritesTheManagedKnownHosts(t *testing.T) {
	m, _, dir := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, KnownHostsFile))
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	want := "[box.example.invalid]:2222 " + testHostKey + "\n"
	if string(body) != want {
		t.Fatalf("known_hosts = %q, want %q", body, want)
	}
	info, err := os.Stat(filepath.Join(dir, KnownHostsFile))
	if err != nil {
		t.Fatalf("stat known_hosts: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("known_hosts is readable by others: %#o", perm)
	}

	// A node on the default port is pinned without a port.
	p2 := testProfile("node-b", "managed:node-b", "other.example.invalid")
	p2.Port = 0
	if err := m.Register(p2); err != nil {
		t.Fatalf("register second: %v", err)
	}
	body, _ = os.ReadFile(filepath.Join(dir, KnownHostsFile))
	if !strings.Contains(string(body), "other.example.invalid "+testHostKey+"\n") {
		t.Fatalf("known_hosts = %q", body)
	}
}

// TestRegisterIsTheHotPath: a registration made after the manager was built is
// reachable at once, and a node nobody registered is not reachable at all.
func TestRegisterIsTheHotPath(t *testing.T) {
	m, _, _ := testManager(t)
	if _, ok := m.Ref("node-a"); ok {
		t.Fatal("an unregistered node has a reference")
	}
	if _, err := m.resolve(Profile{NodeID: "node-a"}); err == nil {
		t.Fatal("an unregistered node was resolved")
	} else if !strings.Contains(err.Error(), "还没有登记") {
		t.Fatalf("error = %v", err)
	}

	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	ref, ok := m.Ref("node-a")
	if !ok || ref != "managed:node-a" {
		t.Fatalf("ref = %q (%v)", ref, ok)
	}
	if nodes := m.Nodes(); len(nodes) != 1 || nodes[0] != "node-a" {
		t.Fatalf("nodes = %v", nodes)
	}
	if _, ok := m.ProfileByRef("managed:node-a"); !ok {
		t.Fatal("the reference was not registered")
	}
}

// TestRegisterDoesNotRebindOnItsOwn: a node's trust anchor is what an operator
// pinned. Registering the same node with another host, port, user, host key or
// connection reference is refused rather than quietly applied.
func TestRegisterDoesNotRebindOnItsOwn(t *testing.T) {
	m, _, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}

	cases := []struct {
		name string
		edit func(*Profile)
	}{
		{"another host", func(q *Profile) { q.Host = "evil.example.invalid" }},
		{"another port", func(q *Profile) { q.Port = 22 }},
		{"another user", func(q *Profile) { q.User = "root" }},
		{"another host key", func(q *Profile) { q.HostKey = otherHostKey }},
		{"another reference", func(q *Profile) { q.ConnectionRef = "managed:other" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := p
			tc.edit(&q)
			if err := m.Register(q); err == nil {
				t.Fatalf("a rebind to %s was accepted", tc.name)
			} else if !strings.Contains(err.Error(), "改绑") {
				t.Fatalf("error = %v", err)
			}
			stored, ok := m.Profile("node-a")
			if !ok || stored != p {
				t.Fatalf("the registration changed: %+v", stored)
			}
		})
	}
}

// TestRegisterAcceptsARotatedCredentialOrRoot: rotating a key or correcting the
// allowed root is an update, not a rebind, so the same trust anchor registers
// again and only those fields move.
func TestRegisterAcceptsARotatedCredentialOrRoot(t *testing.T) {
	m, _, dir := testManager(t)
	writeKey(t, dir, "deploy", 0o600)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	next := p
	next.CredentialRef = "deploy"
	next.Root = "/srv/other"
	if err := m.Register(next); err != nil {
		t.Fatalf("re-register: %v", err)
	}
	stored, _ := m.Profile("node-a")
	if stored.CredentialRef != "deploy" || stored.Root != "/srv/other" {
		t.Fatalf("stored = %+v", stored)
	}
	if stored.HostKey != p.HostKey {
		t.Fatalf("the host key changed: %+v", stored)
	}
}

// TestRegisterRefusesOneHostAndPortForTwoNodes: one place is one node. Two
// registrations for the same host and port would share one known_hosts entry and
// one per node lock, so the second is refused whatever user it names.
func TestRegisterRefusesOneHostAndPortForTwoNodes(t *testing.T) {
	m, _, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	same := testProfile("node-b", "managed:node-b", "box.example.invalid")
	if err := m.Register(same); err == nil {
		t.Fatal("a second node on the same host and port was accepted")
	} else if !strings.Contains(err.Error(), "一个主机端口只有一个节点") {
		t.Fatalf("error = %v", err)
	}
	// The same host on another port is another node, and is fine.
	other := testProfile("node-c", "managed:node-c", "box.example.invalid")
	other.Port = 2200
	if err := m.Register(other); err != nil {
		t.Fatalf("another port on the same host: %v", err)
	}
}

// TestRegisterRefusesAReferenceThatIsTaken: one reference names one node.
func TestRegisterRefusesAReferenceThatIsTaken(t *testing.T) {
	m, _, _ := testManager(t)
	if err := m.Register(testProfile("node-a", "managed:shared", "a.example.invalid")); err != nil {
		t.Fatalf("register: %v", err)
	}
	err := m.Register(testProfile("node-b", "managed:shared", "b.example.invalid"))
	if err == nil {
		t.Fatal("one connection reference was registered for two nodes")
	} else if !strings.Contains(err.Error(), "已经登记给节点") {
		t.Fatalf("error = %v", err)
	}
}

// TestReserveKeepsTheStaticConfigurationItsEntryPoints: a node or a reference
// the operator's own runtime configuration binds is not available to a managed
// registration.
func TestReserveKeepsTheStaticConfigurationItsEntryPoints(t *testing.T) {
	m, _, _ := testManager(t)
	if err := m.Reserve([]string{"node-a"}, []string{"ssh:box"}); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := m.Register(testProfile("node-a", "managed:node-a", "box.example.invalid")); err == nil {
		t.Fatal("a statically bound node was registered as managed")
	} else if !strings.Contains(err.Error(), "静态运行时配置") {
		t.Fatalf("error = %v", err)
	}
	if err := m.Register(testProfile("node-b", "ssh:box", "box.example.invalid")); err == nil {
		t.Fatal("a statically bound reference was registered as managed")
	}

	// The other order is refused too: a registration that is already there
	// cannot be reserved by a static configuration afterwards.
	if err := m.Register(testProfile("node-c", "managed:node-c", "c.example.invalid")); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := m.Reserve([]string{"node-c"}, nil); err == nil {
		t.Fatal("a managed node was handed to the static configuration")
	}
	if err := m.Reserve(nil, []string{"managed:node-c"}); err == nil {
		t.Fatal("a managed reference was handed to the static configuration")
	}
}

// TestRegisterRollsBackWhenThePinCannotBeWritten: a registration whose host key
// never reached the known_hosts file would look authorised and fail every
// connection. Nothing is left registered.
func TestRegisterRollsBackWhenThePinCannotBeWritten(t *testing.T) {
	m, _, dir := testManager(t)
	// A non-empty directory where the file belongs: the rename cannot land.
	pin := filepath.Join(dir, KnownHostsFile)
	if err := os.MkdirAll(filepath.Join(pin, "occupied"), 0o700); err != nil {
		t.Fatalf("block the pin file: %v", err)
	}
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err == nil {
		t.Fatal("a registration whose pin could not be written was accepted")
	}
	if _, ok := m.Profile("node-a"); ok {
		t.Fatal("the node is registered although its pin was not written")
	}
	if _, ok := m.ProfileByRef("managed:node-a"); ok {
		t.Fatal("the reference is registered although its pin was not written")
	}
	if len(m.Nodes()) != 0 {
		t.Fatalf("nodes = %v", m.Nodes())
	}
	if _, ok := m.Ref("node-a"); ok {
		t.Fatal("the rolled back node still answers with a reference")
	}
	// The node is not half-registered: a second registration with a different
	// anchor is treated as a fresh one, not as a rebind.
	next := testProfile("node-a", "managed:node-a", "other.example.invalid")
	if err := m.Register(next); err == nil {
		t.Fatal("the pin is still blocked, so this must still fail")
	}
	if err := os.RemoveAll(pin); err != nil {
		t.Fatalf("unblock the pin file: %v", err)
	}
	if err := m.Register(next); err != nil {
		t.Fatalf("register after the pin became writable: %v", err)
	}
}

// TestForgetRemovesTheRegistrationAndItsPin: the pin follows the registry, so a
// forgotten node is not still trusted by ssh.
func TestForgetRemovesTheRegistrationAndItsPin(t *testing.T) {
	m, _, dir := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := m.Forget("node-a"); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if _, ok := m.Profile("node-a"); ok {
		t.Fatal("a forgotten node is still registered")
	}
	body, err := os.ReadFile(filepath.Join(dir, KnownHostsFile))
	if err != nil {
		t.Fatalf("read known_hosts: %v", err)
	}
	if len(body) != 0 {
		t.Fatalf("known_hosts still pins a forgotten node: %q", body)
	}
	if err := m.Forget("node-a"); err == nil {
		t.Fatal("forgetting twice was accepted")
	}
	// After a forget the node may be registered with another anchor: that is
	// the one explicit way an operator changes it.
	next := p
	next.Host = "moved.example.invalid"
	if err := m.Register(next); err != nil {
		t.Fatalf("register after forget: %v", err)
	}
}

// TestResolveRefusesAProfileThatDisagreesWithTheRegistration: the registry is
// authoritative, so a caller cannot widen what an operator authorised.
func TestResolveRefusesAProfileThatDisagreesWithTheRegistration(t *testing.T) {
	m, _, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	// A profile that names only the reference is filled in from the registry.
	got, err := m.resolve(Profile{ConnectionRef: "managed:node-a"})
	if err != nil {
		t.Fatalf("resolve by reference: %v", err)
	}
	if got != p {
		t.Fatalf("resolved = %+v, want %+v", got, p)
	}
	got, err = m.resolve(Profile{NodeID: "node-a"})
	if err != nil || got != p {
		t.Fatalf("resolve by node = %+v (%v)", got, err)
	}

	mismatches := []Profile{
		{ConnectionRef: "managed:node-a", NodeID: "node-b"},
		{ConnectionRef: "managed:node-a", Host: "evil.example.invalid"},
		{ConnectionRef: "managed:node-a", Port: 22},
		{ConnectionRef: "managed:node-a", User: "root"},
		{ConnectionRef: "managed:node-a", HostKey: otherHostKey},
		{},
	}
	for _, q := range mismatches {
		if _, err := m.resolve(q); err == nil {
			t.Errorf("%+v was resolved", q)
		}
	}
}

// TestNewRefusesAnUnusableManagedDirectory: a service that cannot tell where its
// credentials and its known_hosts live must not start as if it could.
func TestNewRefusesAnUnusableManagedDirectory(t *testing.T) {
	if _, err := New(""); err == nil {
		t.Fatal("an empty managed directory was accepted")
	}
	if _, err := New(" /tmp/luwu-managed"); err == nil {
		t.Fatal("a managed directory with surrounding space was accepted")
	}
	if _, err := New("/tmp/luwu \"managed\""); err == nil {
		t.Fatal("a managed directory that cannot be quoted into an ssh option was accepted")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := New(file); err == nil {
		t.Fatal("a file was accepted as a managed directory")
	}
	// A directory that is not there yet is created, and is what Dir reports.
	fresh := filepath.Join(dir, "managed")
	m, err := New(fresh)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if m.Dir() != fresh {
		t.Fatalf("Dir() = %q, want %q", m.Dir(), fresh)
	}
	if info, err := os.Stat(fresh); err != nil || !info.IsDir() {
		t.Fatalf("the managed directory was not created: %v", err)
	}
}

// TestClosedManagerRefusesEverything: a closed manager registers and resolves
// nothing.
func TestClosedManagerRefusesEverything(t *testing.T) {
	m, _, _ := testManager(t)
	if err := m.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := m.Register(testProfile("node-a", "managed:node-a", "box.example.invalid")); err == nil {
		t.Fatal("a closed manager registered a node")
	}
	if _, err := m.resolve(Profile{NodeID: "node-a"}); err == nil {
		t.Fatal("a closed manager resolved a node")
	}
}
