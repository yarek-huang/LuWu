package provision

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// The packages a blank node is assembled with. The catalogue is deliberately
// short and fixed: an operator stages these files under
// <Dir>/packages/linux-{amd64,arm64}/ and the control service installs exactly
// what is there, at the version written beside it. Nothing is downloaded.
const (
	// PackageHC is the pinned runtime. Its version is fixed by this release: a
	// different hc in the package directory is refused rather than installed.
	PackageHC = nodeagent.PackageHC
	// PackageGit is Git itself, for a node that has none. It travels as a tar
	// toolchain, the two programs travel as single files.
	PackageGit = nodeagent.PackageGit
	// PackageCodex is a coding CLI.
	PackageCodex = nodeagent.PackageCodex

	// HCPinnedVersion is the only hc this release installs; the node agent
	// refuses any other, so the two ends pin the same version.
	HCPinnedVersion = nodeagent.PinnedHCVersion
)

// SupportedPackageNames is the installable set, in the order a job installs it.
var SupportedPackageNames = []string{PackageHC, PackageGit, PackageCodex}

// SupportedArches is the set the package directory is staged for.
var SupportedArches = []string{"amd64", "arm64"}

// Where a staged package came from. A package fetched over HTTPS carries a
// .source.json beside it and reads as remote; one an operator copied in by
// hand has no sidecar and reads as manual. An unusable package has neither.
const (
	PackageSourceManual = "manual"
	PackageSourceRemote = "remote"
)

// Package is one staged package file: what it is, which version it holds and
// the checksum the node verifies before it installs anything.
type Package struct {
	Name      string `json:"name"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Version   string `json:"version"`
	SHA256    string `json:"sha256"`
	Path      string `json:"path,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
	// Source is "manual" for a package staged by hand and "remote" for one
	// fetched from a URL; empty when the package is not usable.
	Source    string `json:"source,omitempty"`
	SourceURL string `json:"source_url,omitempty"`
	FetchedAt int64  `json:"fetched_at,omitempty"`
}

// packageSource is the sidecar written beside a package fetched from a URL:
// where it came from and when. It carries no credential — a fetch URL never
// has userinfo.
type packageSource struct {
	Source    string `json:"source"`
	SourceURL string `json:"source_url"`
	FetchedAt int64  `json:"fetched_at"`
}

// readPackageSource reads <name>.source.json when it exists. A sidecar that
// cannot be parsed still marks the package as remote (the file was written by
// a fetch); only the details are then unknown. It never decides whether the
// package is usable — the digest does.
func readPackageSource(path string) (packageSource, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return packageSource{}, false
	}
	var src packageSource
	if err := json.Unmarshal(raw, &src); err != nil {
		return packageSource{Source: PackageSourceRemote}, true
	}
	src.Source = PackageSourceRemote
	return src, true
}

// PackageError classifies why a staged package cannot be used. Every case is a
// refusal, never a fallback: an unverified binary is never sent to a node.
var PackageError = errors.New("provision: package unusable")

// Packages reads the staged package directory. It never fails: a missing or
// unusable file is reported as an entry with Available=false and the reason, so
// a person sees what is missing instead of a request that fails for no stated
// cause.
func Packages(dir string) []Package {
	out := make([]Package, 0, len(SupportedArches)*len(SupportedPackageNames))
	if strings.TrimSpace(dir) == "" {
		for _, arch := range SupportedArches {
			for _, name := range SupportedPackageNames {
				out = append(out, Package{
					Name: name, OS: "linux", Arch: arch,
					Detail: "未配置受管节点连接层，无法读取预置包目录",
				})
			}
		}
		return out
	}
	for _, arch := range SupportedArches {
		for _, name := range SupportedPackageNames {
			out = append(out, readPackage(dir, name, arch))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Arch != out[j].Arch {
			return out[i].Arch < out[j].Arch
		}
		return packageOrder(out[i].Name) < packageOrder(out[j].Name)
	})
	return out
}

func packageOrder(name string) int {
	for i, candidate := range SupportedPackageNames {
		if candidate == name {
			return i
		}
	}
	return len(SupportedPackageNames)
}

// PackageFor resolves one package for one node OS and architecture.
func PackageFor(dir, name, osName, arch string) (Package, error) {
	if strings.ToLower(strings.TrimSpace(osName)) != "linux" {
		return Package{}, fmt.Errorf("%w: 只支持 linux 节点，收到 %q", PackageError, osName)
	}
	if !containsString(SupportedPackageNames, name) {
		return Package{}, fmt.Errorf("%w: 不支持的包 %q", PackageError, name)
	}
	if !containsString(SupportedArches, arch) {
		return Package{}, fmt.Errorf("%w: 不支持的架构 %q", PackageError, arch)
	}
	pkg := readPackage(dir, name, arch)
	if !pkg.Available {
		return pkg, fmt.Errorf("%w: %s/%s %s", PackageError, pkg.OS, arch, pkg.Detail)
	}
	return pkg, nil
}

// readPackage reads the *metadata* of one staged file: that the file is there,
// and what its .version and .sha256 say. It deliberately does not hash the
// package: this is what a browser polls, and a poll must not read hundreds of
// megabytes off the disk. The digest is checked when the package is actually
// sent, in VerifyPackage, so an unverified file is still never installed.
func readPackage(dir, name, arch string) Package {
	pkg := Package{Name: name, OS: "linux", Arch: arch}
	path := filepath.Join(dir, "packages", "linux-"+arch, name)
	pkg.Path = path

	// A .source.json beside the file is the mark of a package fetched over
	// HTTPS: where it came from and when. Its absence on a usable package means
	// an operator staged it by hand.
	if src, ok := readPackageSource(path + ".source.json"); ok {
		pkg.Source = PackageSourceRemote
		pkg.SourceURL = src.SourceURL
		pkg.FetchedAt = src.FetchedAt
	}

	info, err := os.Stat(path)
	if err != nil {
		pkg.Detail = "预置包文件不存在"
		return pkg
	}
	if !info.Mode().IsRegular() {
		pkg.Detail = "预置包应当是普通文件"
		return pkg
	}
	if info.Size() <= 0 {
		pkg.Detail = "预置包是空文件"
		return pkg
	}
	if info.Size() > MaxPackageBytes {
		pkg.Detail = "预置包超过大小上限"
		return pkg
	}
	pkg.Size = info.Size()

	version, err := readSidecar(path + ".version")
	if err != nil {
		pkg.Detail = "缺少 .version"
		return pkg
	}
	pkg.Version = version
	if name == PackageHC && version != HCPinnedVersion {
		// The runtime is pinned by this release: installing another hc would
		// change the protocol the whole preflight depends on.
		pkg.Detail = "hc 版本被固定为 " + HCPinnedVersion + "，目录里是 " + version
		return pkg
	}
	if !validVersion(version) {
		pkg.Detail = ".version 不是可用的版本号"
		return pkg
	}

	want, err := readSidecar(path + ".sha256")
	if err != nil {
		pkg.Detail = "缺少 .sha256"
		return pkg
	}
	// A checksum file may name the file it belongs to (sha256sum output); only
	// the digest itself is used, and it must be a complete one.
	digest, err := parseDigestField(want)
	if err != nil {
		pkg.Detail = ".sha256 不是完整的 SHA-256 摘要"
		return pkg
	}
	pkg.SHA256 = digest

	pkg.Available = true
	if pkg.Source == "" {
		pkg.Source = PackageSourceManual
	}
	pkg.Detail = "就绪（发送前核对摘要）"
	return pkg
}

// OpenVerifiedPackage opens one staged package and checks, by reading it once,
// that its bytes really are the digest written beside it.
//
// The check runs at execution time, right before the payload is handed to the
// node: a staged file that changed after the listing is refused, and nothing is
// sent. What comes back is the same open file rewound to the start, so the
// bytes that were hashed are the bytes that are sent — a file swapped between
// the two passes cannot be what reaches the node.
//
// The reader is streamed rather than read into memory: a package may be
// hundreds of megabytes and the control service keeps only one copy of it.
func OpenVerifiedPackage(pkg Package) (io.ReadCloser, error) {
	if !pkg.Available {
		return nil, fmt.Errorf("%w: %s %s", PackageError, pkg.Name, pkg.Detail)
	}
	f, err := os.Open(pkg.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: 读不到预置包 %s", PackageError, pkg.Path)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: 读不到预置包 %s", PackageError, pkg.Path)
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%w: 预置包应当是普通文件", PackageError)
	}
	if info.Size() <= 0 || info.Size() > MaxPackageBytes {
		f.Close()
		return nil, fmt.Errorf("%w: 预置包大小不在可用范围内", PackageError)
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(f, MaxPackageBytes+1))
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: 读不了预置包 %s", PackageError, pkg.Path)
	}
	if n > MaxPackageBytes {
		f.Close()
		return nil, fmt.Errorf("%w: 预置包超过大小上限", PackageError)
	}
	got := hex.EncodeToString(sum.Sum(nil))
	if got != pkg.SHA256 {
		// A file that does not match its own checksum is never sent anywhere.
		f.Close()
		return nil, fmt.Errorf("%w: 预置包 %s 的内容与 .sha256 不一致", PackageError, pkg.Name)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: 预置包无法回读", PackageError)
	}
	return &verifiedPackage{f: f, remaining: n}, nil
}

// verifiedPackage hands out exactly the bytes that were hashed: it stops at the
// size the digest was computed over, so a file that grew in the meantime cannot
// send one byte more than what was verified.
type verifiedPackage struct {
	f         *os.File
	remaining int64
}

func (r *verifiedPackage) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.f.Read(p)
	r.remaining -= int64(n)
	if errors.Is(err, io.EOF) && r.remaining > 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (r *verifiedPackage) Close() error { return r.f.Close() }

// VerifyPackage reads one staged package into memory after checking its digest.
// It is the same check as OpenVerifiedPackage for a caller that wants the bytes
// in hand; the job runner sends the stream instead.
func VerifyPackage(pkg Package) ([]byte, error) {
	rc, err := OpenVerifiedPackage(pkg)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	payload, err := io.ReadAll(io.LimitReader(rc, MaxPackageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: 读不了预置包 %s", PackageError, pkg.Path)
	}
	if int64(len(payload)) > MaxPackageBytes {
		return nil, fmt.Errorf("%w: 预置包超过大小上限", PackageError)
	}
	return payload, nil
}

// MaxPackageBytes bounds one staged package. It matches the node agent's own
// payload ceiling, so a file this service would refuse to send is refused here
// and not after it has been streamed across the network.
const MaxPackageBytes = 256 << 20

// validVersion accepts the version strings the node agent accepts: letters,
// digits and . _ + - in a bounded, non-traversing form.
func validVersion(v string) bool {
	if v == "" || len(v) > 32 || strings.Contains(v, "..") {
		return false
	}
	for i, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '+' || r == '-'):
		default:
			return false
		}
	}
	return true
}

// parseDigestField finds the one complete sha256 in a checksum file.
func parseDigestField(text string) (string, error) {
	for _, field := range strings.Fields(text) {
		candidate := strings.ToLower(strings.TrimSpace(field))
		if len(candidate) != 64 {
			continue
		}
		if _, err := hex.DecodeString(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", errors.New("no sha256 in checksum file")
}

func readSidecar(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return "", errors.New("empty sidecar")
	}
	return value, nil
}

// ValidatePackageNames normalizes and checks the package list of a request.
// The result is in install order, duplicates are refused rather than merged,
// and an unknown name is a refusal.
func ValidatePackageNames(names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, errors.New("packages 不能为空")
	}
	seen := map[string]bool{}
	for _, raw := range names {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			return nil, errors.New("packages 里有空的名字")
		}
		if !containsString(SupportedPackageNames, name) {
			return nil, fmt.Errorf("不支持的包 %q", raw)
		}
		if seen[name] {
			return nil, fmt.Errorf("包 %q 重复", name)
		}
		seen[name] = true
	}
	out := make([]string, 0, len(seen))
	for _, name := range SupportedPackageNames {
		if seen[name] {
			out = append(out, name)
		}
	}
	return out, nil
}

func containsString(list []string, want string) bool {
	for _, candidate := range list {
		if candidate == want {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Host keys
// ---------------------------------------------------------------------------

// HostKeyError means a host key line could not be read. A host key that cannot
// be read is refused, never accepted.
var HostKeyError = errors.New("provision: unreadable host key")

// NormalizeHostKey reduces a host key line to "<algorithm> <base64 key>": the
// trailing comment becomes irrelevant, so what is compared is the key itself.
func NormalizeHostKey(value string) (string, error) {
	fields := strings.Fields(strings.TrimSpace(value))
	if len(fields) < 2 {
		return "", fmt.Errorf("%w: 主机公钥应当是「算法 base64」两段", HostKeyError)
	}
	algo, key := fields[0], fields[1]
	if !strings.HasPrefix(algo, "ssh-") && !strings.HasPrefix(algo, "ecdsa-") &&
		!strings.HasPrefix(algo, "sk-") && !strings.HasPrefix(algo, "rsa-") {
		return "", fmt.Errorf("%w: 不支持的算法 %q", HostKeyError, algo)
	}
	if _, err := base64.StdEncoding.DecodeString(key); err != nil {
		return "", fmt.Errorf("%w: 公钥不是合法的 base64", HostKeyError)
	}
	return algo + " " + key, nil
}

// Fingerprint is the OpenSSH style SHA-256 fingerprint of a host key line. It
// is what a person reads out loud when they verify a machine by hand, so it is
// computed here from the same bytes ssh-keygen would hash.
func Fingerprint(hostKey string) (string, error) {
	normalized, err := NormalizeHostKey(hostKey)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(normalized)
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", fmt.Errorf("%w: 公钥不是合法的 base64", HostKeyError)
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// HostKeyMatches reports whether what a node presented is what a person pinned.
// The pinned value may be the whole host key or its fingerprint; anything else
// is a mismatch, and a mismatch stops the job.
func HostKeyMatches(pinned, observed string) bool {
	pinnedNorm, pinnedErr := NormalizeHostKey(pinned)
	observedNorm, observedErr := NormalizeHostKey(observed)
	if pinnedErr == nil && observedErr == nil {
		return pinnedNorm == observedNorm
	}
	// A pinned fingerprint is accepted as well: it is the shorter thing a
	// person can read out of ssh-keygen.
	if strings.HasPrefix(strings.TrimSpace(pinned), "SHA256:") {
		got, err := Fingerprint(observed)
		if err != nil {
			return false
		}
		return strings.TrimSpace(pinned) == got
	}
	return false
}
