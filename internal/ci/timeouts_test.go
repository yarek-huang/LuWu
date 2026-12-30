// Static checks for job timeouts (#93).
//
// A GitHub-hosted runner job without `timeout-minutes` may hang for hours —
// the default is 360 minutes — and one stuck job (a wedged hdiutil, a network
// wait with no deadline) holds the whole pipeline. Every job that runs on a
// runner must state its own timeout. A reusable-workflow caller job
// (`uses: ./.github/workflows/...`) must NOT: GitHub rejects `timeout-minutes`
// on it, so the rule is checked in both directions.
package ci

import (
	"strconv"
	"strings"
	"testing"
)

// expectedJobTimeouts is the timeout every runner job is expected to declare,
// per workflow. A job that is added or renamed must be added here too: the
// test fails when the table and the workflow disagree in either direction.
var expectedJobTimeouts = map[string]map[string]int{
	"ci": {
		"web":     15,
		"desktop": 15,
		"go":      15,
	},
	"build": {
		"prepare":       10,
		"build":         45,
		"aggregate":     15,
		"docker":        30,
		"docker_bundle": 15,
	},
	"release": {
		"verify":  10,
		"release": 20,
	},
	"publish-image": {
		"verify":  15,
		"publish": 20,
	},
}

// jobIDs lists the job ids under `jobs:` in order. Jobs are the only lines at
// exactly two-space indentation that end with a colon.
func jobIDs(content string) []string {
	var ids []string
	inJobs := false
	for _, line := range strings.Split(content, "\n") {
		if line == "jobs:" {
			inJobs = true
			continue
		}
		if !inJobs {
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") {
			break
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(trimmed, ":") {
			ids = append(ids, strings.TrimSuffix(trimmed, ":"))
		}
	}
	return ids
}

// jobProperty reads a job-level key: a line at exactly four spaces of
// indentation. Step-level keys (six or more spaces) never match.
func jobProperty(job, key string) (string, bool) {
	prefix := "    " + key + ":"
	for _, line := range strings.Split(job, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix)), true
		}
	}
	return "", false
}

func TestEveryRunnerJobDeclaresATimeout(t *testing.T) {
	for _, name := range allWorkflows {
		content := workflow(t, name)
		ids := jobIDs(content)
		if len(ids) == 0 {
			t.Fatalf("%s.yml 里没有解析到任何作业", name)
		}
		want := expectedJobTimeouts[name]
		for id := range want {
			found := false
			for _, got := range ids {
				if got == id {
					found = true
				}
			}
			if !found {
				t.Errorf("%s.yml 里没有预期表里的作业 %q（预期表与工作流不一致）", name, id)
			}
		}
		for _, id := range ids {
			job := jobSection(content, id)
			uses, isCaller := jobProperty(job, "uses")
			_, hasRunsOn := jobProperty(job, "runs-on")
			timeoutText, hasTimeout := jobProperty(job, "timeout-minutes")

			if isCaller {
				// 可复用工作流的调用作业不支持 timeout-minutes：加上去整个工作流直接无效。
				if !strings.HasPrefix(uses, "./.github/workflows/") {
					t.Errorf("%s.yml 的 %s 作业 uses 不是本仓库的工作流：%q", name, id, uses)
				}
				if hasTimeout {
					t.Errorf("%s.yml 的 %s 作业是可复用工作流调用作业，不能写 timeout-minutes", name, id)
				}
				if _, listed := want[id]; listed {
					t.Errorf("预期表把调用作业 %s.yml/%s 当成了普通作业", name, id)
				}
				continue
			}
			if !hasRunsOn {
				t.Errorf("%s.yml 的 %s 作业既没有 runs-on 也没有 uses", name, id)
				continue
			}
			if !hasTimeout {
				t.Errorf("%s.yml 的 %s 作业缺少 timeout-minutes（默认 360 分钟太长）", name, id)
				continue
			}
			minutes, err := strconv.Atoi(timeoutText)
			if err != nil || minutes <= 0 || minutes > 120 {
				t.Errorf("%s.yml 的 %s 作业 timeout-minutes=%q 不合理（应为 1–120 的整数）", name, id, timeoutText)
				continue
			}
			expected, listed := want[id]
			if !listed {
				t.Errorf("%s.yml 的 %s 作业没有登记在预期超时表里", name, id)
				continue
			}
			if minutes != expected {
				t.Errorf("%s.yml 的 %s 作业 timeout-minutes 是 %d，应为 %d", name, id, minutes, expected)
			}
		}
	}
}

// The reusable-workflow callers are named explicitly: they are the two jobs
// that must not carry a timeout, and the test above proves no other job is
// missing one.
func TestReusableWorkflowCallersCarryNoTimeout(t *testing.T) {
	build := workflow(t, "build")
	if uses, ok := jobProperty(jobSection(build, "ci"), "uses"); !ok || uses != "./.github/workflows/ci.yml" {
		t.Errorf("build.yml 的 ci 作业应是可复用工作流调用作业，uses=%q ok=%v", uses, ok)
	}
	if _, ok := jobProperty(jobSection(build, "ci"), "timeout-minutes"); ok {
		t.Error("build.yml 的 ci 作业不能写 timeout-minutes")
	}

	release := workflow(t, "release")
	if uses, ok := jobProperty(jobSection(release, "build"), "uses"); !ok || uses != "./.github/workflows/build.yml" {
		t.Errorf("release.yml 的 build 作业应是可复用工作流调用作业，uses=%q ok=%v", uses, ok)
	}
	if _, ok := jobProperty(jobSection(release, "build"), "timeout-minutes"); ok {
		t.Error("release.yml 的 build 作业不能写 timeout-minutes")
	}
}
