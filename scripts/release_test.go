package scripts_test

// The release helpers that GitHub Actions runs: the pull request title rule and the release notes taken from
// CHANGELOG.md. Both are plain bash, run here for real.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPullRequestTitleFollowsConventionalCommitsAndPicksTheLabels(t *testing.T) {
	for title, want := range map[string]string{
		"feat(android): add screen sizes to New device": "enhancement",
		"fix: keep the caret off read-only text":        "bug",
		"revert: undo the pool change":                  "bug",
		"perf(ios): reuse the build cache":              "performance",
		"docs: explain releases":                        "documentation",
		"test(panel): cover the engine switch":          "test",
		"ci(deps): bump actions/checkout from 7.0.1":    "ci",
		"chore: tidy the scripts":                       "chore",
		"feat(mcp)!: rename session_open's pool option": "enhancement breaking-change",
	} {
		cmd := exec.Command("bash", "pr-title.sh")
		cmd.Env = append(os.Environ(), "TITLE="+title)
		out, err := cmd.Output()
		if err != nil || strings.Join(strings.Fields(string(out)), " ") != want {
			t.Errorf("%q: labels %q, err %v; want %q", title, out, err, want)
		}
	}
	for _, title := range []string{"", "Add screen sizes", "feat add sizes", "feat: x", "Feat: add sizes", "feat(Panel): add", "feature: add sizes", "feat:  double space"} {
		cmd := exec.Command("bash", "pr-title.sh")
		cmd.Env = append(os.Environ(), "TITLE="+title)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		if out, err := cmd.Output(); err == nil || len(out) != 0 || !strings.Contains(stderr.String(), "Conventional Commits") {
			t.Errorf("%q was accepted (labels %q) or gave no help", title, out)
		}
	}
}

func TestReleaseNotesComeFromTheVersionsChangelogSection(t *testing.T) {
	changelog := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(changelog, []byte(`# Changelog

## [Unreleased]

- Not released yet.

## [1.2.0] - 2027-01-10

### Added

- Android screen sizes.

## [1.1.0] - 2026-12-12

- Older.
`), 0o600); err != nil {
		t.Fatal(err)
	}
	notes := func(version string) (string, error) {
		out, err := exec.Command("bash", "release-notes.sh", version, changelog).Output()
		return string(out), err
	}
	got, err := notes("v1.2.0")
	if err != nil || got != "### Added\n\n- Android screen sizes.\n" {
		t.Fatalf("1.2.0 notes %q, %v", got, err)
	}
	if got, err := notes("1.1.0"); err != nil || got != "- Older.\n" {
		t.Fatalf("the last section runs to the end of the file: %q, %v", got, err)
	}
	if _, err := notes("v1.3.0"); err == nil {
		t.Fatal("a stable version without a CHANGELOG section was released with empty notes")
	}
	if got, err := notes("v1.3.0-rc.1"); err != nil || got != "Release candidate. Changes since the last release, from CHANGELOG.md:\n\n- Not released yet.\n" {
		t.Fatalf("a pre-release without a section takes the Unreleased notes: %q, %v", got, err)
	}
	empty := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(empty, []byte("# Changelog\n\n## [Unreleased]\n\n## [1.2.0] - 2027-01-10\n\n- Old.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "release-notes.sh", "v1.3.0-rc.1", empty).Output(); err != nil || len(out) != 0 {
		t.Fatalf("a pre-release with an empty Unreleased section: %q, %v", out, err)
	}
	if _, err := notes("1.2.0;rm"); err == nil {
		t.Fatal("a version with shell characters was accepted")
	}
	// 1.2 must not match the 1.2.0 section by prefix
	if _, err := notes("1.2"); err == nil {
		t.Fatal("version 1.2 matched the section of 1.2.0")
	}
}

// The CI summary that is posted on pull requests: every check's outcome, the test counts, the failing tests by name
// and the coverage by package.
func TestCISummaryNamesOutcomesFailuresAndCoverage(t *testing.T) {
	dir := t.TempDir()
	goEvents := `{"Action":"run","Package":"github.com/graftdeck/graftdeck/internal/panel","Test":"TestOK"}
{"Action":"pass","Package":"github.com/graftdeck/graftdeck/internal/panel","Test":"TestOK"}
{"Action":"pass","Package":"github.com/graftdeck/graftdeck/internal/panel","Test":"TestOK/sub"}
{"Action":"output","Package":"github.com/graftdeck/graftdeck/internal/panel","Test":"TestBroken","Output":"    panel_test.go:9: want 2, got 3\n"}
{"Action":"fail","Package":"github.com/graftdeck/graftdeck/internal/panel","Test":"TestBroken"}
{"Action":"skip","Package":"github.com/graftdeck/graftdeck/internal/panel","Test":"TestSkipped"}
{"Action":"output","Package":"github.com/graftdeck/graftdeck/internal/panel","Output":"coverage: 76.7% of statements\n"}
{"Action":"fail","Package":"github.com/graftdeck/graftdeck/internal/panel"}
`
	tap := "TAP version 13\nok 1 - setup strip\nnot ok 2 - engine cards\n# pass 1\n# fail 1\n"
	for name, body := range map[string]string{"go-test.json": goEvents, "node.tap": tap} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script, _ := filepath.Abs("ci-summary.py")
	cmd := exec.Command("python3", "-I", script, "summary.md")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "OUTCOME_FMT=success", "OUTCOME_VET=success", "OUTCOME_GOTEST=failure", "OUTCOME_JSSYNTAX=success",
		"OUTCOME_JSTEST=failure", "OUTCOME_SHELLCHECK=success", "OUTCOME_BUILD=skipped", "GITHUB_SHA=0123456789abcdef", "RUN_URL=https://ci.example/run/1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ci-summary: %v %s", err, out)
	}
	summary, _ := os.ReadFile(filepath.Join(dir, "summary.md"))
	for _, want := range []string{
		"<!-- graftdeck-ci-summary -->", "### Graftdeck checks: failed",
		"| Go tests | failure · 1 passed, 1 failed, 1 skipped |", "| Panel JavaScript tests | failure · 1 passed, 1 failed |",
		"| Builds for every release target | skipped |", "- `internal/panel: TestBroken`", "- `engine cards`",
		"| `internal/panel` | 76.7% |", "Commit 0123456 · [Run details](https://ci.example/run/1)",
	} {
		if !strings.Contains(string(summary), want) {
			t.Errorf("summary lacks %q:\n%s", want, summary)
		}
	}
	// the CI log shows what a failed test printed
	cmd = exec.Command("python3", "-I", script, "--go-failures", "go-test.json")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), "--- FAIL internal/panel TestBroken\n    panel_test.go:9: want 2, got 3") {
		t.Fatalf("failure output %q, %v", out, err)
	}
}

// A pull request that changes code must change a test too, unless its description says why not or a maintainer
// labelled it no-tests-needed; documentation and workflow changes need no test.
func TestPullRequestCodeChangesComeWithTests(t *testing.T) {
	run := func(files, body, labels string) (string, error) {
		cmd := exec.Command("bash", "pr-tests.sh")
		cmd.Stdin = strings.NewReader(files)
		cmd.Env = append(os.Environ(), "BODY="+body, "LABELS="+labels)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, tc := range []struct {
		name, files, body, labels string
		pass                      bool
		want                      string
	}{
		{"docs only", "README.md\ndocs/INSTALL.md\n.github/workflows/ci.yml\ndocs/screens/a.png\n", "", "", true, "No code changed"},
		{"code with a Go test", "internal/panel/oauth.go\ninternal/panel/oauth_ip_test.go\n", "", "", true, "Code and tests changed together"},
		{"panel script with a JS test", "internal/panel/web/js/engines.js\ninternal/panel/web_test.cjs\n", "", "", true, "Code and tests changed together"},
		{"code without a test", "internal/panel/oauth.go\nREADME.md\n", "Fixes a thing.", "", false, "internal/panel/oauth.go"},
		{"installer without a test", "scripts/install.sh\n", "", "", false, "scripts/install.sh"},
		{"a reason in the description", "internal/logx/logx.go\n", "Fixes the wording.\r\nTests: none (log text only)\r\n", "", true, "log text only"},
		{"an empty reason is not one", "internal/logx/logx.go\n", "Tests: none ()", "", false, "Tests: none (the reason)"},
		{"the maintainer's label", "internal/logx/logx.go\n", "", "area: docs,no-tests-needed", true, "no-tests-needed"},
		{"a similar label is not it", "internal/logx/logx.go\n", "", "no-tests-needed-later", false, "changes code but no test"},
	} {
		out, err := run(tc.files, tc.body, tc.labels)
		if (err == nil) != tc.pass || !strings.Contains(out, tc.want) {
			t.Errorf("%s: pass=%v (want %v), output %q", tc.name, err == nil, tc.pass, out)
		}
	}
}

// CI fails when the Go statement coverage drops below the floor in .github/coverage-floor.
func TestCoverageFloorFailsBelowTheFloor(t *testing.T) {
	dir := t.TempDir()
	// a one-package profile: 3 of 4 statements covered (75%)
	profile := "mode: set\n" +
		"github.com/graftdeck/graftdeck/internal/logx/logx.go:10.1,12.2 2 1\n" +
		"github.com/graftdeck/graftdeck/internal/logx/logx.go:14.1,15.2 1 1\n" +
		"github.com/graftdeck/graftdeck/internal/logx/logx.go:17.1,18.2 1 0\n"
	cover := filepath.Join(dir, "cover.out")
	floor := filepath.Join(dir, "floor")
	if err := os.WriteFile(cover, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	script, _ := filepath.Abs("ci-summary.py")
	check := func(f string) (string, error) {
		if err := os.WriteFile(floor, []byte(f+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("python3", "-I", script, "--coverage-floor", cover, floor)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := check("74.0"); err != nil || !strings.Contains(out, "75.0% (floor 74.0%)") {
		t.Fatalf("75%% against a 74%% floor: %v %s", err, out)
	}
	if out, err := check("80.0"); err == nil || !strings.Contains(out, "below the floor 80.0%") {
		t.Fatalf("75%% against an 80%% floor passed: %s", out)
	}
}
