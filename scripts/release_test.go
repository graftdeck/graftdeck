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

// GitHub blocks pull_request_target on public repositories (2 December 2026): the required checks PR title and PR tests
// used it, never started, and held every pull request.
func TestWorkflowsStayOffTheBlockedPullRequestEvent(t *testing.T) {
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatal("no workflows found", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "\n  pull_request_target:") {
			t.Errorf("%s runs on pull_request_target, which never starts here", f)
		}
	}
}

func TestReleaseNotesComeFromTheVersionsChangelogSection(t *testing.T) {
	changelog := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(changelog, []byte(`# Changelog

## [Unreleased]

Headline: Candidate headline

- Not released yet.

## [1.2.0] - 2027-01-10

Headline: Android screen sizes and faster pools

### Added

- Android screen sizes.

## [1.1.0] - 2026-12-12

- Older.

[Unreleased]: https://example.com/compare/v1.2.0...main
[1.2.0]: https://example.com/releases/tag/v1.2.0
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
	// a wrapped paragraph and a wrapped list item become one line each (GitHub keeps line breaks in release notes)
	wrapped := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(wrapped, []byte("## [2.0.0] - 2027-02-01\n\nHeadline: H\n\nA summary that\nwraps.\n\n### Added\n\n- **One.** First\n  line.\n- Two.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "release-notes.sh", "2.0.0", wrapped).Output(); err != nil ||
		string(out) != "A summary that wraps.\n\n### Added\n\n- **One.** First line.\n- Two.\n" {
		t.Fatalf("unwrapped notes %q, %v", out, err)
	}
	if got, err := notes("1.1.0"); err != nil || got != "- Older.\n" {
		t.Fatalf("the last section ends before the version links: %q, %v", got, err)
	}
	if _, err := notes("v1.3.0"); err == nil {
		t.Fatal("a stable version without a CHANGELOG section was released with empty notes")
	}
	if got, err := notes("v1.3.0-rc.1"); err != nil || got != "- Not released yet.\n" {
		t.Fatalf("a pre-release without a section takes the Unreleased notes: %q, %v", got, err)
	}
	title := func(version string) string {
		out, err := exec.Command("bash", "release-notes.sh", "--title", version, changelog).Output()
		if err != nil {
			t.Fatalf("title %s: %v", version, err)
		}
		return string(out)
	}
	// the Headline line is the title and stays out of the notes
	if got := title("v1.2.0"); got != "v1.2.0 - Android screen sizes and faster pools\n" {
		t.Fatalf("title %q", got)
	}
	if got, _ := notes("1.2.0"); strings.Contains(got, "Headline") {
		t.Fatalf("the headline is in the notes: %q", got)
	}
	if got := title("v1.1.0"); got != "Graftdeck v1.1.0\n" {
		t.Fatalf("a section without a headline: %q", got)
	}
	if got := title("v1.3.0-rc.2"); got != "v1.3.0-rc.2 - Candidate headline\n" {
		t.Fatalf("a candidate takes the Unreleased headline: %q", got)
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

// A release's installers install that release from its repository: install.sh and install.ps1 downloaded from
// v1.2.3-rc.1 need neither --repo nor --version (latest would skip a release candidate).
func TestReleaseInstallersDefaultToTheirOwnRepositoryAndVersion(t *testing.T) {
	out := t.TempDir()
	cmd := exec.Command("bash", "release.sh", "1.2.3-rc.1", out)
	cmd.Env = append(os.Environ(), "RELEASE_SKIP_BUILD=1", "REPO=example/graftdeck")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release.sh: %v %s", err, b)
	}
	sh, _ := os.ReadFile(filepath.Join(out, "install.sh"))
	ps, _ := os.ReadFile(filepath.Join(out, "install.ps1"))
	for _, want := range []string{`REPO="${GRAFTDECK_REPO:-example/graftdeck}" VERSION="${GRAFTDECK_VERSION:-v1.2.3-rc.1}"`} {
		if !strings.Contains(string(sh), want) {
			t.Errorf("install.sh lacks %s", want)
		}
	}
	for _, want := range []string{`[string]$Repo = "example/graftdeck"`, `[string]$Version = "v1.2.3-rc.1"`} {
		if !strings.Contains(string(ps), want) {
			t.Errorf("install.ps1 lacks %s", want)
		}
	}
	sums, _ := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	if !strings.Contains(string(sums), "  install.sh\n") || !strings.Contains(string(sums), "  install.ps1\n") {
		t.Errorf("SHA256SUMS does not cover the installers:\n%s", sums)
	}
	if v, _ := os.ReadFile(filepath.Join(out, "VERSION")); string(v) != "1.2.3-rc.1\n" {
		t.Errorf("VERSION %q", v)
	}
}
