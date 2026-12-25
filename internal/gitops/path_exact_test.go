package gitops

import "testing"

// 授权与冲突是两件事，两个比较也是两个：
//
//	允许根包含（授权）→ withinExact：规范路径逐组件、区分大小写
//	重叠与同一处（冲突）→ withinFolded / sameKey：按节点 OS 折大小写，宁拒勿放
//
// 这个文件把两条规则各自的答案直接钉住，因为它们的输入不是真实目录，而是一对
// 字符串：合成 golden 的 path/* 用例走的是完整的 checkWorktreePath，这里问的是
// 比较本身。

// TestWithinExactComparesComponentsWithCaseToldApart 授权不折大小写。
//
// 节点的文件系统折大小写，不等于两个写法是同一个地方：Mac 与 Windows 都可能区分
// 大小写，/Users/x/Root 与 /Users/x/root 可以是两个真实目录。折了就等于凭猜测把
// 允许根扩大一层，把一个没人授权的目录交出去——所以授权只认规范路径的精确组件。
func TestWithinExactComparesComponentsWithCaseToldApart(t *testing.T) {
	cases := []struct {
		name, root, path string
		want             bool
	}{
		{"inside", "/Users/x/root", "/Users/x/root/worktrees/run-1", true},
		{"itself", "/Users/x/root", "/Users/x/root", true},
		{"root-with-trailing-separator", "/Users/x/root/", "/Users/x/root/worktrees", true},
		{"doubled-separator-is-still-inside", "/Users/x/root", "/Users/x/root//worktrees", true},
		{"filesystem-root-contains-everything", "/", "/Users/x/root", true},
		{"ancestor-is-not-inside", "/Users/x/root", "/Users/x", false},
		{"case-differs-in-root", "/Users/x/Root", "/Users/x/root/worktrees/run-1", false},
		{"case-differs-in-path", "/Users/x/root", "/Users/x/Root/worktrees/run-1", false},
		{"case-differs-in-a-middle-root-component", "/Users/x/Root/Backend", "/Users/x/root/Backend/run-1", false},
		// 大小写不同的只是根下面的部分：授权只要求根本身精确，根里面的写法归节点的
		// 大小写规则管，这里照旧收下。
		{"case-differs-below-the-root", "/Users/x/Root", "/Users/x/Root/Worktrees/run-1", true},
		{"prefix-is-not-a-component", "/Users/x/root", "/Users/x/root-2/run-1", false},
		{"climbing-out-is-never-inside", "/Users/x/root", "/Users/x/root/../other/run-1", false},
		// Windows 形状的路径在两种宿主上给出同一个答案：驱动器名的写法也算组件，
		// 大小写不同就不是同一个驱动器。至于 "C:\ROOT" 与 "C:\ROOT\w" 的包含关系，
		// 在 POSIX 宿主上它是一整段字符串（不包含），在 Windows 上才是两段（包含），
		// 那是宿主的 filepath 决定的，不在这里钉。
		{"drive-letter-case-differs", `C:\ROOT`, `c:\ROOT\w`, false},
		{"longer-path-does-not-contain-root", `C:\ROOT\w`, `C:\ROOT`, false},
	}
	for _, c := range cases {
		if got := withinExact(c.root, c.path); got != c.want {
			t.Errorf("%s: withinExact(%q, %q) = %v，期望 %v", c.name, c.root, c.path, got, c.want)
		}
	}
}

// TestOverlapStaysConservative 冲突判定保持保守：折了大小写算重叠就拒绝。
//
// 授权与冲突的方向相反。授权宁可拒（把两个真的不同的地方当成一个，会放出没人
// 授权的目录），冲突也宁可拒（把两个其实是一个地方当成两个，会让工作树和主副本
// 互相嵌套）。所以重叠判定照旧按节点大小写规则折：在折大小写的节点上，
// /Users/x/Root 与 /Users/x/root 算同一处。
func TestOverlapStaysConservative(t *testing.T) {
	cases := []struct {
		name, a, b, nodeOS string
		want               bool
	}{
		{"same-place-folded-on-darwin", "/Users/x/Root", "/Users/x/root", "darwin", true},
		{"same-place-folded-on-windows", "/Users/x/ROOT", "/Users/x/root/w", "windows", true},
		{"two-places-on-linux", "/Users/x/Root", "/Users/x/root/w", "linux", false},
		{"unknown-os-is-not-folded", "/Users/x/Root", "/Users/x/root/w", "plan9", false},
		{"nested-both-directions", "/Users/x/root/backend", "/Users/x/root/backend/sub", "linux", true},
		{"siblings-do-not-overlap", "/Users/x/root/backend", "/Users/x/root/worktrees/run-1", "linux", false},
		{"prefix-is-not-an-overlap", "/Users/x/root/backend", "/Users/x/root/backend-2/run-1", "linux", false},
	}
	for _, c := range cases {
		if got := overlaps(c.a, c.b, c.nodeOS); got != c.want {
			t.Errorf("%s: overlaps(%q, %q, %q) = %v，期望 %v", c.name, c.a, c.b, c.nodeOS, got, c.want)
		}
	}
}

// TestPathComponentsKeepsTheVolume 组件拆分把驱动器名留作自己的组件，空段与 "."
// 丢掉，".." 原样留着——留着它，向上爬的路径就不会被判成在根内。
func TestPathComponentsKeepsTheVolume(t *testing.T) {
	cases := []struct {
		path string
		want []string
	}{
		{"/Users/x/root", []string{"Users", "x", "root"}},
		{"/Users/x/root/", []string{"Users", "x", "root"}},
		{"/Users//x/./root", []string{"Users", "x", "root"}},
		{"/", []string{}},
		{"/Users/x/root/../other", []string{"Users", "x", "root", "..", "other"}},
	}
	for _, c := range cases {
		got := pathComponents(c.path)
		if len(got) != len(c.want) {
			t.Errorf("pathComponents(%q) = %q，期望 %q", c.path, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("pathComponents(%q) = %q，期望 %q", c.path, got, c.want)
				break
			}
		}
	}
}
