// Package preflight assembles the context preview of one assignment and turns
// it into an immutable confirmation credential.
//
// It is deliberately free of IO: every input is passed in, so the HTTP entry,
// the dispatch transaction of a later ticket and the tests all build the same
// plan from the same facts. Nothing here starts a coding program, opens a
// connection or writes to the database.
package preflight

import (
	"errors"
	"strings"
)

// Path errors. They explain why a path was refused instead of quietly
// rewriting it.
var (
	// ErrNotAbsolute means the path is not rooted.
	ErrNotAbsolute = errors.New("preflight: path must be absolute")
	// ErrAmbiguousSegment means the path contains "." or ".." segments. The
	// control service cannot resolve them the way the node will, so the caller
	// must send the real place (§5.3).
	ErrAmbiguousSegment = errors.New("preflight: path contains a relative segment")
	// ErrEmptyPath means the path is empty.
	ErrEmptyPath = errors.New("preflight: empty path")
	// ErrPathByte means the path contains a NUL byte.
	ErrPathByte = errors.New("preflight: path contains a NUL byte")
)

// Canonical normalizes an absolute path into the stored form: forward slashes,
// no repeated separators, no trailing separator, no "." or ".." segment.
//
// Only lexical facts are decided here. Symlink resolution, permissions and the
// real repository ownership are checked on the node itself (§5.3); a string
// prefix comparison would accept `/srv/luwu-evil` as inside `/srv/luwu`.
func Canonical(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", ErrEmptyPath
	}
	if strings.ContainsRune(raw, 0) {
		return "", ErrPathByte
	}
	p := strings.ReplaceAll(raw, "\\", "/")
	prefix, rest, err := splitRoot(p)
	if err != nil {
		return "", err
	}
	segments := make([]string, 0, 8)
	for _, seg := range strings.Split(rest, "/") {
		switch seg {
		case "":
			// repeated or trailing separator
		case ".", "..":
			return "", ErrAmbiguousSegment
		default:
			segments = append(segments, seg)
		}
	}
	return prefix + strings.Join(segments, "/"), nil
}

// splitRoot separates the root (`/` or `C:/`) from the rest of the path.
func splitRoot(p string) (prefix, rest string, err error) {
	if strings.HasPrefix(p, "/") {
		return "/", strings.TrimPrefix(p, "/"), nil
	}
	if len(p) >= 2 && p[1] == ':' {
		drive := p[0]
		if (drive >= 'a' && drive <= 'z') || (drive >= 'A' && drive <= 'Z') {
			if len(p) == 2 {
				return "", "", ErrNotAbsolute
			}
			switch p[2] {
			case '/':
				return strings.ToUpper(string(drive)) + ":/", p[3:], nil
			case '\\':
				return strings.ToUpper(string(drive)) + ":/", p[4:], nil
			}
		}
	}
	return "", "", ErrNotAbsolute
}

// Key is the comparison key of a canonical path on a node. A case insensitive
// node folds the path, so two spellings of the same directory are one place and
// cannot be bound twice (§3.2 "path_key 按节点大小写规则").
func Key(canonical, nodeOS string) string {
	if FoldCase(nodeOS) {
		return strings.ToLower(canonical)
	}
	return canonical
}

// FoldCase reports whether paths on a node with this OS are compared without
// regard to case. An unknown OS is treated as case sensitive: assuming they are
// the same would accept two places that are actually different.
func FoldCase(nodeOS string) bool {
	switch strings.ToLower(strings.TrimSpace(nodeOS)) {
	case "darwin", "windows":
		return true
	default:
		return false
	}
}

// Within reports whether path is the same as root or lives inside it, comparing
// whole segments. `Within("/srv/luwu", "/srv/luwu-2")` is false even though the
// second string has the first as a prefix.
func Within(root, path, nodeOS string) bool {
	r := Key(root, nodeOS)
	p := Key(path, nodeOS)
	if r == p {
		return true
	}
	if !strings.HasSuffix(r, "/") {
		r += "/"
	}
	return strings.HasPrefix(p, r)
}

// Overlaps reports whether two paths share any part: one is the other, or one
// lives inside the other. A worktree that overlaps the main copy is refused in
// both directions, so neither can be mistaken for the other's content.
func Overlaps(a, b, nodeOS string) bool {
	return Within(a, b, nodeOS) || Within(b, a, nodeOS)
}
