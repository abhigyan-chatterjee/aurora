package devel

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/aur"
)

const (
	testSHA1 = "1111111111111111111111111111111111111111"
	testSHA2 = "2222222222222222222222222222222222222222"
	testSHA3 = "abcdef0123456789abcdef0123456789abcdef01"
)

func setupTestEnv(t *testing.T) (stateDir, cacheDir string) {
	t.Helper()
	stateDir = t.TempDir()
	cacheDir = t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)

	origCache := aur.CacheDirOverride
	origLS := lsRemoteFunc
	origFetch := fetchPKGBUILDFunc
	origNow := nowFunc

	aur.CacheDirOverride = cacheDir
	fixedTime := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return fixedTime }

	t.Cleanup(func() {
		aur.CacheDirOverride = origCache
		lsRemoteFunc = origLS
		fetchPKGBUILDFunc = origFetch
		nowFunc = origNow
	})
	return stateDir, cacheDir
}

func TestIsDevelPackageAndShortSHA(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"yay-git", true},
		{"foo-bar-git", true},
		{"-git", false},
		{"git", false},
		{"yay", false},
		{"yay-bin", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsDevelPackage(tc.name); got != tc.want {
			t.Errorf("IsDevelPackage(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}

	if got := ShortSHA(testSHA3); got != "abcdef0" {
		t.Errorf("ShortSHA(%q) = %q, want %q", testSHA3, got, "abcdef0")
	}
	if got := ShortSHA("abc"); got != "abc" {
		t.Errorf("ShortSHA(%q) = %q, want %q", "abc", got, "abc")
	}
	if got := ShortSHA(""); got != "" {
		t.Errorf("ShortSHA(%q) = %q, want %q", "", got, "")
	}
}

func TestExtractGitSources(t *testing.T) {
	pkgbuild := `
pkgname=mytool-git
_pkgname=mytool
url=https://github.com/example/mytool
source=(
  "git+https://github.com/example/plain.git"
  "mytool::git+https://github.com/example/renamed.git#branch=main"
  "git+ssh://git@github.com/example/sshrepo.git"
  "git+https://github.com/example/signed1.git?signed#branch=dev"
  "git+https://github.com/example/signed2.git#branch=next?signed"
  "git+https://github.com/example/signed3.git?signed"
  "git+https://github.com/example/plain.git"
  "git+https://github.com/example/pinned-tag.git#tag=v1.0.0"
  "git+https://github.com/example/pinned-commit.git#commit=1234567890abcdef1234567890abcdef12345678"
  "git+https://github.com/example/pinned-rev.git#revision=foo"
  "git+https://github.com/example/empty-branch.git#branch="
  "https://github.com/example/release-v1.0.tar.gz"
  "tarball.tgz::https://github.com/example/v2.0.tar.gz"
  "fix-build.patch"
  "git+$url.git"
  "git+https://github.com/example/${pkgname}.git"
  "git+https://github.com/example/${_pkgname}-extra.git"
  "GIT+http://example.com/upper.git"
)
`
	got := ExtractGitSources(pkgbuild)
	want := []GitSource{
		{URL: "https://github.com/example/plain.git", Ref: "HEAD"},
		{URL: "https://github.com/example/renamed.git", Ref: "refs/heads/main"},
		{URL: "ssh://git@github.com/example/sshrepo.git", Ref: "HEAD"},
		{URL: "https://github.com/example/signed1.git", Ref: "refs/heads/dev"},
		{URL: "https://github.com/example/signed2.git", Ref: "refs/heads/next"},
		{URL: "https://github.com/example/signed3.git", Ref: "HEAD"},
		{URL: "https://github.com/example/mytool.git", Ref: "HEAD"},
		{URL: "https://github.com/example/mytool-git.git", Ref: "HEAD"},
		{URL: "https://github.com/example/mytool-extra.git", Ref: "HEAD"},
		{URL: "http://example.com/upper.git", Ref: "HEAD"},
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractGitSources mismatch:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestExtractGitSources_RenameOnlyBeforeScheme(t *testing.T) {
	pkgbuild := `
source=(
  "git+https://example.com/ns::repo.git"
)
`
	got := ExtractGitSources(pkgbuild)
	want := []GitSource{{URL: "https://example.com/ns::repo.git", Ref: "HEAD"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestParseLSRemote(t *testing.T) {
	upperSHA := strings.ToUpper(testSHA3)
	sample := upperSHA + "\tHEAD\n" +
		testSHA1 + "\trefs/heads/main\n" +
		testSHA2 + "   refs/heads/dev\n"

	tests := []struct {
		name    string
		output  string
		ref     string
		want    string
		wantErr bool
	}{
		{name: "HEAD lowercased", output: sample, ref: "HEAD", want: testSHA3},
		{name: "branch full ref", output: sample, ref: "refs/heads/main", want: testSHA1},
		{name: "branch short ref", output: sample, ref: "main", want: testSHA1},
		{name: "whitespace separated", output: sample, ref: "dev", want: testSHA2},
		{name: "missing ref", output: sample, ref: "refs/heads/missing", wantErr: true},
		{name: "empty output", output: "", ref: "HEAD", wantErr: true},
		{name: "empty ref", output: sample, ref: "", wantErr: true},
		{name: "too short sha", output: "deadbeef\tHEAD\n", ref: "HEAD", wantErr: true},
		{name: "non-hex sha", output: strings.Repeat("z", 40) + "\tHEAD\n", ref: "HEAD", wantErr: true},
		{name: "too long sha", output: testSHA1 + "0\tHEAD\n", ref: "HEAD", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseLSRemote(tc.output, tc.ref)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadSaveStateRoundTrip(t *testing.T) {
	stateDir, _ := setupTestEnv(t)

	// Missing file yields empty non-nil state.
	empty, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState missing file returned error: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected empty non-nil State, got %#v", empty)
	}

	want := State{
		"foo-git": {
			RepoURL:   "https://github.com/example/foo.git",
			Ref:       "HEAD",
			SHA:       testSHA1,
			UpdatedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
		},
	}
	if err := SaveState(want); err != nil {
		t.Fatalf("SaveState failed: %v", err)
	}

	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath failed: %v", err)
	}
	expectedPath := filepath.Join(stateDir, "aurora", "devel.json")
	if path != expectedPath {
		t.Fatalf("StatePath = %q, want %q", path, expectedPath)
	}

	got, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round-trip mismatch:\n got: %+v\nwant: %+v", got, want)
	}

	// Malformed JSON must return an error.
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if _, err := LoadState(); err == nil {
		t.Fatal("expected error for malformed JSON, got nil")
	}
}

func TestLoadPKGBUILDPrecedence(t *testing.T) {
	_, cacheDir := setupTestEnv(t)

	const pkg = "demo-git"
	const fetched = `source=("git+https://example.com/fetched.git")`
	const baseline = `source=("git+https://example.com/baseline.git")`
	const cached = `source=("git+https://example.com/cached.git")`

	fetchPKGBUILDFunc = func(name string) (string, error) {
		if name != pkg {
			return "", errors.New("unexpected package")
		}
		return fetched, nil
	}

	got, err := LoadPKGBUILD(pkg)
	if err != nil || got != fetched {
		t.Fatalf("fallback fetch: got (%q, %v), want (%q, nil)", got, err, fetched)
	}

	baselinePath := filepath.Join(cacheDir, "pkgbuilds", pkg+".PKGBUILD")
	if err := os.MkdirAll(filepath.Dir(baselinePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(baselinePath, []byte(baseline), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = LoadPKGBUILD(pkg)
	if err != nil || got != baseline {
		t.Fatalf("baseline: got (%q, %v), want (%q, nil)", got, err, baseline)
	}

	cachedPath := filepath.Join(cacheDir, pkg, "PKGBUILD")
	if err := os.MkdirAll(filepath.Dir(cachedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachedPath, []byte(cached), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = LoadPKGBUILD(pkg)
	if err != nil || got != cached {
		t.Fatalf("cached: got (%q, %v), want (%q, nil)", got, err, cached)
	}
}

func TestCheckSemantics(t *testing.T) {
	setupTestEnv(t)

	pkgbuilds := map[string]string{
		"alpha-git":  `source=("git+https://example.com/alpha.git")`,
		"beta-git":   `source=("git+https://example.com/beta.git#branch=main")`,
		"broken-git": `source=("git+https://example.com/broken.git")`,
		"pinned-git": `source=("git+https://example.com/pinned.git#tag=v1.0")`,
		"regular":    `source=("https://example.com/regular-1.0.tar.gz")`,
	}
	fetchPKGBUILDFunc = func(pkg string) (string, error) {
		if content, ok := pkgbuilds[pkg]; ok {
			return content, nil
		}
		return "", aur.ErrPackageNotFound
	}

	var mu sync.Mutex
	remotes := map[string]string{
		"https://example.com/alpha.git": testSHA1,
		"https://example.com/beta.git":  testSHA2,
	}
	lsRemoteFunc = func(repoURL, ref string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if repoURL == "https://example.com/broken.git" {
			return "", errors.New("network timeout")
		}
		if sha, ok := remotes[repoURL]; ok {
			return sha, nil
		}
		return "", errors.New("unexpected repo")
	}

	foreign := map[string]string{
		"alpha-git":  "1.0.r1-1",
		"beta-git":   "2.0.r1-1",
		"broken-git": "0.1.r1-1",
		"pinned-git": "1.0-1",
		"regular":    "1.0-1",
	}

	// 1. First run: baselines alpha-git and beta-git, warns on broken-git, skips pinned-git & regular.
	res1 := Check(foreign, 4)
	if len(res1.Upgrades) != 0 {
		t.Fatalf("first run expected 0 upgrades, got %+v", res1.Upgrades)
	}
	if want := []string{"alpha-git", "beta-git"}; !reflect.DeepEqual(res1.Baselines, want) {
		t.Fatalf("first run baselines = %v, want %v", res1.Baselines, want)
	}
	if len(res1.Warnings) != 1 || !strings.Contains(res1.Warnings[0].Error(), "broken-git") {
		t.Fatalf("first run warnings = %v, want 1 warning mentioning broken-git", res1.Warnings)
	}

	// Verify state was persisted.
	state, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState after first Check: %v", err)
	}
	if state["alpha-git"].SHA != testSHA1 || state["beta-git"].SHA != testSHA2 {
		t.Fatalf("unexpected persisted state: %+v", state)
	}

	// 2. Unchanged SHAs: 0 upgrades, 0 baselines, broken-git still warns fail-open.
	res2 := Check(foreign, 2)
	if len(res2.Upgrades) != 0 || len(res2.Baselines) != 0 {
		t.Fatalf("unchanged run expected no upgrades/baselines, got %+v", res2)
	}
	if len(res2.Warnings) != 1 {
		t.Fatalf("unchanged run expected 1 warning, got %v", res2.Warnings)
	}

	// 3. alpha-git advances; beta-git stays unchanged; broken-git still fails.
	mu.Lock()
	remotes["https://example.com/alpha.git"] = testSHA3
	mu.Unlock()

	res3 := Check(foreign, 2)
	wantUpgrades := []Upgrade{
		{
			Name:         "alpha-git",
			CurrentSHA:   testSHA1,
			CandidateSHA: testSHA3,
			RepoURL:      "https://example.com/alpha.git",
			Ref:          "HEAD",
		},
	}
	if !reflect.DeepEqual(res3.Upgrades, wantUpgrades) {
		t.Fatalf("changed run upgrades:\n got: %+v\nwant: %+v", res3.Upgrades, wantUpgrades)
	}
	if len(res3.Baselines) != 0 {
		t.Fatalf("changed run expected 0 baselines, got %v", res3.Baselines)
	}
	if len(res3.Warnings) != 1 {
		t.Fatalf("changed run expected 1 warning, got %v", res3.Warnings)
	}
}

func TestRecordInstalled(t *testing.T) {
	setupTestEnv(t)

	called := false
	fetchPKGBUILDFunc = func(pkg string) (string, error) {
		called = true
		return `source=("git+https://example.com/tool.git#branch=main")`, nil
	}
	lsRemoteFunc = func(repoURL, ref string) (string, error) {
		if repoURL != "https://example.com/tool.git" || ref != "refs/heads/main" {
			t.Errorf("unexpected ls-remote args: %q %q", repoURL, ref)
		}
		return testSHA1, nil
	}

	// Non-devel package is a no-op.
	if err := RecordInstalled("regular-pkg"); err != nil {
		t.Fatalf("RecordInstalled(regular-pkg) returned error: %v", err)
	}
	if called {
		t.Fatal("RecordInstalled should not fetch PKGBUILD for non-devel package")
	}

	// Devel package records state.
	if err := RecordInstalled("tool-git"); err != nil {
		t.Fatalf("RecordInstalled(tool-git) failed: %v", err)
	}
	state, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	got := state["tool-git"]
	if got.RepoURL != "https://example.com/tool.git" || got.Ref != "refs/heads/main" || got.SHA != testSHA1 {
		t.Fatalf("unexpected state for tool-git: %+v", got)
	}

	// Updating records new SHA.
	lsRemoteFunc = func(repoURL, ref string) (string, error) {
		return testSHA2, nil
	}
	if err := RecordInstalled("tool-git"); err != nil {
		t.Fatalf("RecordInstalled update failed: %v", err)
	}
	state, err = LoadState()
	if err != nil {
		t.Fatalf("LoadState after update failed: %v", err)
	}
	if state["tool-git"].SHA != testSHA2 {
		t.Fatalf("expected updated SHA %q, got %q", testSHA2, state["tool-git"].SHA)
	}
}
