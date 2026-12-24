package devel

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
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
	origResolve := resolveBuiltSHAFunc

	aur.CacheDirOverride = cacheDir
	fixedTime := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return fixedTime }
	resolveBuiltSHAFunc = func(string, GitSource) (string, error) {
		return "", errors.New("no local clone in test")
	}

	t.Cleanup(func() {
		aur.CacheDirOverride = origCache
		lsRemoteFunc = origLS
		fetchPKGBUILDFunc = origFetch
		nowFunc = origNow
		resolveBuiltSHAFunc = origResolve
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
		{URL: "https://github.com/example/renamed.git", Ref: "refs/heads/main", LocalName: "mytool"},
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
	_, cacheDir := setupTestEnv(t)
	writeLocalPKGBUILD(t, cacheDir, "tool-git", `source=("git+https://example.com/tool.git#branch=main")`)

	called := false
	fetchPKGBUILDFunc = func(pkg string) (string, error) {
		called = true
		return `source=("git+https://example.com/tool.git#branch=main")`, nil
	}
	// RecordInstalled must resolve the built SHA locally and must never
	// query the remote or fetch a PKGBUILD after the build.
	lsRemoteCalled := false
	lsRemoteFunc = func(repoURL, ref string) (string, error) {
		lsRemoteCalled = true
		return "", errors.New("ls-remote must not be called by RecordInstalled")
	}
	resolveBuiltSHAFunc = func(pkg string, src GitSource) (string, error) {
		if pkg != "tool-git" || src.URL != "https://example.com/tool.git" || src.Ref != "refs/heads/main" {
			t.Errorf("unexpected resolveBuiltSHA args: %q %+v", pkg, src)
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

	// Devel package records the locally built SHA from the local PKGBUILD.
	if err := RecordInstalled("tool-git"); err != nil {
		t.Fatalf("RecordInstalled(tool-git) failed: %v", err)
	}
	if called {
		t.Fatal("RecordInstalled fetched a PKGBUILD from the network; it must use only local sources")
	}
	if lsRemoteCalled {
		t.Fatal("RecordInstalled must not query the remote after the build")
	}
	state, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	got := state["tool-git"]
	if got.RepoURL != "https://example.com/tool.git" || got.Ref != "refs/heads/main" || got.SHA != testSHA1 {
		t.Fatalf("unexpected state for tool-git: %+v", got)
	}

	// Updating records the newly built SHA.
	resolveBuiltSHAFunc = func(string, GitSource) (string, error) { return testSHA2, nil }
	if err := RecordInstalled("tool-git"); err != nil {
		t.Fatalf("RecordInstalled update failed: %v", err)
	}
	if called {
		t.Fatal("RecordInstalled update fetched a PKGBUILD from the network")
	}
	state, err = LoadState()
	if err != nil {
		t.Fatalf("LoadState after update failed: %v", err)
	}
	if state["tool-git"].SHA != testSHA2 {
		t.Fatalf("expected updated SHA %q, got %q", testSHA2, state["tool-git"].SHA)
	}
}

func writeRawStateFile(t *testing.T, content string) string {
	t.Helper()
	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile state: %v", err)
	}
	return path
}

func TestValidateGitSource(t *testing.T) {
	valid := []GitSource{
		{URL: "https://github.com/example/repo.git", Ref: "HEAD"},
		{URL: "http://example.com/repo.git", Ref: "refs/heads/main"},
		{URL: "ssh://git@github.com/example/repo.git", Ref: "refs/heads/feature/branch"},
		{URL: "git://example.com/repo.git", Ref: "refs/heads/v1.0"},
		{URL: "HTTPS://example.com/repo.git", Ref: "HEAD"},
	}
	for _, src := range valid {
		if err := ValidateGitSource(src); err != nil {
			t.Errorf("ValidateGitSource(%+v) = %v, want nil", src, err)
		}
	}

	invalid := []GitSource{
		{URL: "", Ref: "HEAD"},
		{URL: "-evil", Ref: "HEAD"},
		{URL: "--upload-pack=touch /tmp/pwn", Ref: "HEAD"},
		{URL: "https://example.com/repo.git ", Ref: "HEAD"},
		{URL: "https://example.com/re po.git", Ref: "HEAD"},
		{URL: "https://example.com/repo.git\n", Ref: "HEAD"},
		{URL: "https://example.com/repo\x7f.git", Ref: "HEAD"},
		{URL: "file:///tmp/repo.git", Ref: "HEAD"},
		{URL: "ext::sh -c id", Ref: "HEAD"},
		{URL: "fd::17", Ref: "HEAD"},
		{URL: "/tmp/local-repo", Ref: "HEAD"},
		{URL: "repo.git", Ref: "HEAD"},
		{URL: "ftp://example.com/repo.git", Ref: "HEAD"},
		{URL: "https:///repo.git", Ref: "HEAD"},
		{URL: "https://example.com/repo.git", Ref: ""},
		{URL: "https://example.com/repo.git", Ref: "-main"},
		{URL: "https://example.com/repo.git", Ref: "--upload-pack=evil"},
		{URL: "https://example.com/repo.git", Ref: "refs/heads/"},
		{URL: "https://example.com/repo.git", Ref: "refs/heads/../evil"},
		{URL: "https://example.com/repo.git", Ref: "refs/heads/ma in"},
		{URL: "https://example.com/repo.git", Ref: "refs/heads/ma\tin"},
		{URL: "https://example.com/repo.git", Ref: "main"},
		{URL: "https://example.com/repo.git", Ref: "refs/tags/v1.0"},
	}
	for _, src := range invalid {
		if err := ValidateGitSource(src); err == nil {
			t.Errorf("ValidateGitSource(%+v) = nil, want error", src)
		}
	}
}

func TestExtractGitSources_SkipsInvalidAndHonoursUnquotedFragments(t *testing.T) {
	pkgbuild := `
pkgname=mixed-git
source=(
  git+https://example.com/repo.git#branch=main
  git+https://example.com/tagged.git#tag=v1.0
  git+file:///tmp/repo.git
  "git+ext::sh -c id"
  "git+https://example.com/evil.git#branch=../evil"
  "git+https://example.com/good.git"
)
`
	got := ExtractGitSources(pkgbuild)
	want := []GitSource{
		{URL: "https://example.com/repo.git", Ref: "refs/heads/main"},
		{URL: "https://example.com/good.git", Ref: "HEAD"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractGitSources = %+v, want %+v", got, want)
	}
}

func TestDefaultLSRemote_RejectsInvalidBeforeExec(t *testing.T) {
	cases := []struct{ url, ref string }{
		{"file:///tmp/repo.git", "HEAD"},
		{"ext::sh -c id", "HEAD"},
		{"-evil", "HEAD"},
		{"https://example.com/repo.git", "--upload-pack=evil"},
		{"https://example.com/repo.git", "refs/heads/../evil"},
		{"/tmp/local-repo", "HEAD"},
	}
	for _, tc := range cases {
		if _, err := defaultLSRemote(tc.url, tc.ref); err == nil {
			t.Errorf("defaultLSRemote(%q, %q) succeeded, want validation error", tc.url, tc.ref)
		}
	}
}

func TestMutateState_CorruptStatePreserved(t *testing.T) {
	setupTestEnv(t)
	path := writeRawStateFile(t, "{not json")

	called := false
	err := mutateState(func(state State) (bool, error) {
		called = true
		state["x-git"] = RepoState{SHA: testSHA1}
		return true, nil
	})
	if err == nil {
		t.Fatal("expected mutateState to return the load error for corrupt state")
	}
	if called {
		t.Fatal("mutateState must not run fn when the reload fails")
	}
	data, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatalf("reading state file: %v", rerr)
	}
	if string(data) != "{not json" {
		t.Errorf("corrupt state file was overwritten: %q", data)
	}
}

func TestCheck_CorruptStatePreservedAndNoBaselinesClaimed(t *testing.T) {
	setupTestEnv(t)
	path := writeRawStateFile(t, "{corrupt")

	fetchPKGBUILDFunc = func(string) (string, error) {
		return `source=("git+https://example.com/alpha.git")`, nil
	}
	lsRemoteFunc = func(string, string) (string, error) { return testSHA1, nil }

	res := Check(map[string]string{"alpha-git": "1.0"}, 2)
	if len(res.Baselines) != 0 {
		t.Errorf("Baselines = %v, want none claimed when state is unreadable", res.Baselines)
	}
	if len(res.Warnings) == 0 {
		t.Error("expected a warning about the unreadable state")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading state file: %v", err)
	}
	if string(data) != "{corrupt" {
		t.Errorf("corrupt state file was overwritten: %q", data)
	}
}

func TestCheck_PersistBaselinesFalseDoesNotWrite(t *testing.T) {
	setupTestEnv(t)

	fetchPKGBUILDFunc = func(string) (string, error) {
		return `source=("git+https://example.com/alpha.git")`, nil
	}
	remote := testSHA1
	lsRemoteFunc = func(string, string) (string, error) { return remote, nil }
	foreign := map[string]string{"alpha-git": "1.0"}

	// First observation with persistence off: nothing is written or claimed.
	res := CheckWithOptions(foreign, CheckOptions{Parallelism: 2, PersistBaselines: false})
	if len(res.Baselines) != 0 {
		t.Errorf("Baselines = %v, want empty when PersistBaselines is false", res.Baselines)
	}
	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dry-run check must not create %s (stat err = %v)", path, err)
	}

	// Seed a baseline directly, advance the remote, and confirm the upgrade
	// is detected without touching the file.
	seeded := State{"alpha-git": {
		RepoURL: "https://example.com/alpha.git", Ref: "HEAD", SHA: testSHA1,
		UpdatedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
	}}
	if err := SaveState(seeded); err != nil {
		t.Fatalf("SaveState seed: %v", err)
	}
	remote = testSHA3
	res = CheckWithOptions(foreign, CheckOptions{Parallelism: 2, PersistBaselines: false})
	if len(res.Upgrades) != 1 || res.Upgrades[0].CandidateSHA != testSHA3 {
		t.Fatalf("expected one upgrade to %s, got %+v", testSHA3, res.Upgrades)
	}
	if len(res.Baselines) != 0 {
		t.Errorf("Baselines = %v, want empty on a dry run", res.Baselines)
	}
	state, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if state["alpha-git"].SHA != testSHA1 {
		t.Errorf("dry run modified persisted SHA to %q, want unchanged %q", state["alpha-git"].SHA, testSHA1)
	}
}

func TestCheck_ConcurrentMergePreserved(t *testing.T) {
	setupTestEnv(t)

	fetchPKGBUILDFunc = func(string) (string, error) {
		return `source=("git+https://example.com/alpha.git")`, nil
	}
	// Simulate another process recording a different package after our
	// initial LoadState but before we persist baselines.
	wroteConcurrent := false
	lsRemoteFunc = func(string, string) (string, error) {
		if !wroteConcurrent {
			wroteConcurrent = true
			concurrent := State{"other-git": {
				RepoURL: "https://example.com/other.git", Ref: "HEAD", SHA: testSHA2,
				UpdatedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
			}}
			if err := SaveState(concurrent); err != nil {
				t.Errorf("concurrent SaveState: %v", err)
			}
		}
		return testSHA1, nil
	}

	res := CheckWithOptions(map[string]string{"alpha-git": "1.0"}, CheckOptions{Parallelism: 1, PersistBaselines: true})
	if !reflect.DeepEqual(res.Baselines, []string{"alpha-git"}) {
		t.Fatalf("Baselines = %v, want [alpha-git]", res.Baselines)
	}
	state, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if state["alpha-git"].SHA != testSHA1 {
		t.Errorf("alpha-git SHA = %q, want %q", state["alpha-git"].SHA, testSHA1)
	}
	if state["other-git"].SHA != testSHA2 {
		t.Errorf("concurrent other-git entry lost: %+v", state)
	}
}

func TestCheck_FailedPersistDoesNotReportBaselines(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directory does not block root")
	}
	stateDir, _ := setupTestEnv(t)

	if err := os.Chmod(stateDir, 0o555); err != nil {
		t.Fatalf("chmod state dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o755) })

	fetchPKGBUILDFunc = func(string) (string, error) {
		return `source=("git+https://example.com/alpha.git")`, nil
	}
	lsRemoteFunc = func(string, string) (string, error) { return testSHA1, nil }

	res := Check(map[string]string{"alpha-git": "1.0"}, 2)
	if len(res.Baselines) != 0 {
		t.Errorf("Baselines = %v, want empty when the save fails", res.Baselines)
	}
	foundSaveWarning := false
	for _, w := range res.Warnings {
		if strings.Contains(w.Error(), "could not save devel state") {
			foundSaveWarning = true
		}
	}
	if !foundSaveWarning {
		t.Errorf("warnings = %v, want a save-failure warning", res.Warnings)
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initGitRepoAt(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", dir, err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"config", "commit.gpgsign", "false"},
	} {
		gitOutput(t, dir, args...)
	}
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("content\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	gitOutput(t, dir, "add", ".")
	gitOutput(t, dir, "commit", "-qm", "init")
	return gitOutput(t, dir, "rev-parse", "HEAD")
}

func writeLocalPKGBUILD(t *testing.T, cacheDir, pkg, content string) {
	t.Helper()
	dir := filepath.Join(cacheDir, pkg)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll pkg dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "PKGBUILD"), []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile PKGBUILD: %v", err)
	}
}

func setRemoteOrigin(t *testing.T, dir, url string) {
	t.Helper()
	gitOutput(t, dir, "config", "remote.origin.url", url)
}

func runGit(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func cloneGitRepo(t *testing.T, src, dst string, extra ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("MkdirAll clone parent: %v", err)
	}
	args := append([]string{"clone", "-q"}, extra...)
	args = append(args, src, dst)
	runGit(t, args...)
}

// initPackagingRepo turns pkgDir itself into a git repository (the AUR
// packaging repo makepkg clones the PKGBUILD from) holding a commit distinct
// from any upstream commit, and returns its SHA. ResolveBuiltSHA must never
// return this SHA for an upstream source.
func initPackagingRepo(t *testing.T, pkgDir string) string {
	t.Helper()
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatalf("MkdirAll pkgDir: %v", err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"config", "commit.gpgsign", "false"},
	} {
		gitOutput(t, pkgDir, args...)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "packaging.txt"), []byte("packaging\n"), 0o644); err != nil {
		t.Fatalf("WriteFile packaging.txt: %v", err)
	}
	gitOutput(t, pkgDir, "add", "packaging.txt")
	gitOutput(t, pkgDir, "commit", "-qm", "packaging")
	return gitOutput(t, pkgDir, "rev-parse", "HEAD")
}

// makeUpstreamTwoBranches creates a local upstream repo whose main branch and
// dev branch point at different commits, returning (dir, mainSHA, devSHA).
// HEAD is left on main, so a bare clone's HEAD resolves to mainSHA.
func makeUpstreamTwoBranches(t *testing.T, cacheDir string) (string, string, string) {
	t.Helper()
	upstream := filepath.Join(cacheDir, "upstream-two-branch")
	initGitRepoAt(t, upstream)
	if branch := gitOutput(t, upstream, "rev-parse", "--abbrev-ref", "HEAD"); branch != "main" {
		gitOutput(t, upstream, "branch", "-m", "main")
	}
	mainSHA := gitOutput(t, upstream, "rev-parse", "HEAD")
	gitOutput(t, upstream, "checkout", "-q", "-b", "dev")
	if err := os.WriteFile(filepath.Join(upstream, "dev.txt"), []byte("dev\n"), 0o644); err != nil {
		t.Fatalf("WriteFile dev.txt: %v", err)
	}
	gitOutput(t, upstream, "add", "dev.txt")
	gitOutput(t, upstream, "commit", "-qm", "dev")
	devSHA := gitOutput(t, upstream, "rev-parse", "HEAD")
	gitOutput(t, upstream, "checkout", "-q", "main")
	if mainSHA == devSHA {
		t.Fatalf("test setup: main and dev SHAs must differ, both %q", mainSHA)
	}
	return upstream, mainSHA, devSHA
}

func TestResolveBuiltSHA_RealGitRepos(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	_, cacheDir := setupTestEnv(t)
	resolveBuiltSHAFunc = defaultResolveBuiltSHA

	// Working checkout at <pkg>/src/<repo> (basename stripped of .git) with a
	// matching remote origin.
	writeLocalPKGBUILD(t, cacheDir, "tool-git", `source=("git+https://example.com/tool.git")`)
	toolDir := filepath.Join(cacheDir, "tool-git", "src", "tool")
	wantTool := initGitRepoAt(t, toolDir)
	setRemoteOrigin(t, toolDir, "https://example.com/tool.git")
	if got, err := ResolveBuiltSHA("tool-git", GitSource{URL: "https://example.com/tool.git", Ref: "HEAD"}); err != nil || got != wantTool {
		t.Errorf("src/tool: got (%q, %v), want (%q, nil)", got, err, wantTool)
	}

	// Bare mirror at <pkg>/<repo> (Priority 2), no working checkout.
	writeLocalPKGBUILD(t, cacheDir, "suffix-git", `source=("git+https://example.com/suffix.git")`)
	upstreamSuffix := filepath.Join(cacheDir, "upstream-suffix")
	wantSuffix := initGitRepoAt(t, upstreamSuffix)
	bareSuffix := filepath.Join(cacheDir, "suffix-git", "suffix")
	cloneGitRepo(t, upstreamSuffix, bareSuffix, "--bare")
	setRemoteOrigin(t, bareSuffix, "https://example.com/suffix.git")
	if got, err := ResolveBuiltSHA("suffix-git", GitSource{URL: "https://example.com/suffix.git", Ref: "HEAD"}); err != nil || got != wantSuffix {
		t.Errorf("bare mirror suffix: got (%q, %v), want (%q, nil)", got, err, wantSuffix)
	}

	// Explicit rename prefix (LocalName): clone lives under the rename, not
	// the basename.
	writeLocalPKGBUILD(t, cacheDir, "renamed-git", `source=("customname::git+https://example.com/orig.git")`)
	renamedDir := filepath.Join(cacheDir, "renamed-git", "src", "customname")
	wantRenamed := initGitRepoAt(t, renamedDir)
	setRemoteOrigin(t, renamedDir, "https://example.com/orig.git")
	if got, err := ResolveBuiltSHA("renamed-git", GitSource{URL: "https://example.com/orig.git", Ref: "HEAD", LocalName: "customname"}); err != nil || got != wantRenamed {
		t.Errorf("rename customname: got (%q, %v), want (%q, nil)", got, err, wantRenamed)
	}

	// Rename derivation from the local PKGBUILD when the caller did not carry
	// LocalName (e.g. a hand-built GitSource).
	writeLocalPKGBUILD(t, cacheDir, "renamed2-git", `source=("othername::git+https://example.com/orig2.git")`)
	otherDir := filepath.Join(cacheDir, "renamed2-git", "src", "othername")
	wantOther := initGitRepoAt(t, otherDir)
	setRemoteOrigin(t, otherDir, "https://example.com/orig2.git")
	if got, err := ResolveBuiltSHA("renamed2-git", GitSource{URL: "https://example.com/orig2.git", Ref: "HEAD"}); err != nil || got != wantOther {
		t.Errorf("derived rename othername: got (%q, %v), want (%q, nil)", got, err, wantOther)
	}

	// Bare mirror at <pkg>/<repo> cloned from the tool working tree.
	writeLocalPKGBUILD(t, cacheDir, "bare-git", `source=("git+https://example.com/bare.git")`)
	bareDir := filepath.Join(cacheDir, "bare-git", "bare")
	cloneGitRepo(t, toolDir, bareDir, "--bare")
	setRemoteOrigin(t, bareDir, "https://example.com/bare.git")
	if got, err := ResolveBuiltSHA("bare-git", GitSource{URL: "https://example.com/bare.git", Ref: "HEAD"}); err != nil || got != wantTool {
		t.Errorf("bare mirror: got (%q, %v), want (%q, nil)", got, err, wantTool)
	}

	// No clone at all: a clear error, not a guessed SHA.
	writeLocalPKGBUILD(t, cacheDir, "missing-git", `source=("git+https://example.com/missing.git")`)
	if _, err := ResolveBuiltSHA("missing-git", GitSource{URL: "https://example.com/missing.git", Ref: "HEAD"}); err == nil {
		t.Error("expected an error when no local clone exists")
	}
}

func TestResolveBuiltSHA_WorkingCheckoutBeatsBareMirrorAndPackagingRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	_, cacheDir := setupTestEnv(t)
	resolveBuiltSHAFunc = defaultResolveBuiltSHA

	upstream, mainSHA, devSHA := makeUpstreamTwoBranches(t, cacheDir)

	const pkg = "beat-git"
	const repoURL = "https://example.com/repo.git"
	pkgDir := filepath.Join(cacheDir, pkg)
	writeLocalPKGBUILD(t, cacheDir, pkg, `source=("git+https://example.com/repo.git#branch=dev")`)

	// Bare mirror at <pkg>/repo whose HEAD points at main (aaa...).
	bareDir := filepath.Join(pkgDir, "repo")
	cloneGitRepo(t, upstream, bareDir, "--bare")
	setRemoteOrigin(t, bareDir, repoURL)

	// Working checkout at <pkg>/src/repo on #branch=dev (bbb...), cloned from
	// the bare mirror exactly as makepkg does, so its origin is the mirror
	// path and the mirror's origin is the https URL.
	checkoutDir := filepath.Join(pkgDir, "src", "repo")
	cloneGitRepo(t, bareDir, checkoutDir, "--branch", "dev")

	// The packaging repo at <pkgDir>/.git holds a third, unrelated commit.
	packagingSHA := initPackagingRepo(t, pkgDir)

	got, err := ResolveBuiltSHA(pkg, GitSource{URL: repoURL, Ref: "refs/heads/dev"})
	if err != nil {
		t.Fatalf("ResolveBuiltSHA: %v", err)
	}
	if got != devSHA {
		t.Errorf("ResolveBuiltSHA = %q, want working-checkout dev SHA %q (bare HEAD/main = %q, packaging = %q)", got, devSHA, mainSHA, packagingSHA)
	}
	if got == mainSHA {
		t.Error("ResolveBuiltSHA returned the bare mirror HEAD (main) instead of the checked-out dev commit")
	}
	if got == packagingSHA {
		t.Error("ResolveBuiltSHA returned the AUR packaging repository SHA")
	}
}

func TestResolveBuiltSHA_OnlyPackagingGitErrors(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	_, cacheDir := setupTestEnv(t)
	resolveBuiltSHAFunc = defaultResolveBuiltSHA

	const pkg = "lonely-git"
	pkgDir := filepath.Join(cacheDir, pkg)
	writeLocalPKGBUILD(t, cacheDir, pkg, `source=("git+https://example.com/repo.git")`)
	// Only <pkgDir>/.git (the packaging repo) exists: no src checkout, no
	// bare mirror. The packaging SHA must never be guessed as upstream.
	initPackagingRepo(t, pkgDir)

	if got, err := ResolveBuiltSHA(pkg, GitSource{URL: "https://example.com/repo.git", Ref: "HEAD"}); err == nil {
		t.Errorf("expected an error with only the packaging .git present, got SHA %q", got)
	}
}

func TestResolveBuiltSHA_BareMirrorBranchAndOriginChecks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	_, cacheDir := setupTestEnv(t)
	resolveBuiltSHAFunc = defaultResolveBuiltSHA

	upstream, mainSHA, devSHA := makeUpstreamTwoBranches(t, cacheDir)

	const pkg = "barebranch-git"
	const repoURL = "https://example.com/repo.git"
	pkgDir := filepath.Join(cacheDir, pkg)
	writeLocalPKGBUILD(t, cacheDir, pkg, `source=("git+https://example.com/repo.git#branch=dev")`)
	bareDir := filepath.Join(pkgDir, "repo")
	cloneGitRepo(t, upstream, bareDir, "--bare")
	setRemoteOrigin(t, bareDir, repoURL)

	// Bare fallback resolves the requested branch, NOT bare HEAD (main).
	if got, err := ResolveBuiltSHA(pkg, GitSource{URL: repoURL, Ref: "refs/heads/dev"}); err != nil || got != devSHA {
		t.Errorf("bare refs/heads/dev: got (%q, %v), want (%q, nil)", got, err, devSHA)
	}
	if got, err := ResolveBuiltSHA(pkg, GitSource{URL: repoURL, Ref: "HEAD"}); err != nil || got != mainSHA {
		t.Errorf("bare HEAD: got (%q, %v), want (%q, nil)", got, err, mainSHA)
	}

	// A mismatched remote.origin.url in the bare mirror is rejected.
	setRemoteOrigin(t, bareDir, "https://example.com/wrong.git")
	if got, err := ResolveBuiltSHA(pkg, GitSource{URL: repoURL, Ref: "refs/heads/dev"}); err == nil {
		t.Errorf("expected an error for mismatched bare origin, got SHA %q", got)
	}

	// A working checkout whose origin does not identify the requested repo
	// is likewise rejected (and there is no bare mirror to fall back to).
	const mismatchPkg = "mismatch-git"
	writeLocalPKGBUILD(t, cacheDir, mismatchPkg, `source=("git+https://example.com/repo.git")`)
	mismatchDir := filepath.Join(cacheDir, mismatchPkg, "src", "repo")
	initGitRepoAt(t, mismatchDir)
	setRemoteOrigin(t, mismatchDir, "https://example.com/someone-else.git")
	if got, err := ResolveBuiltSHA(mismatchPkg, GitSource{URL: repoURL, Ref: "HEAD"}); err == nil {
		t.Errorf("expected an error for mismatched checkout origin, got SHA %q", got)
	}
}

func TestCheck_SamePackageConcurrentInstallWins(t *testing.T) {
	t.Run("no prior baseline", func(t *testing.T) {
		setupTestEnv(t)
		fetchPKGBUILDFunc = func(string) (string, error) {
			return `source=("git+https://example.com/alpha.git")`, nil
		}
		// While Check is mid-flight (inside ls-remote), an install records
		// the actually-built SHA 222... for the same package.
		lsRemoteFunc = func(string, string) (string, error) {
			concurrent := State{"alpha-git": {
				RepoURL: "https://example.com/alpha.git", Ref: "HEAD", SHA: testSHA2,
				UpdatedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
			}}
			if err := SaveState(concurrent); err != nil {
				t.Errorf("concurrent SaveState: %v", err)
			}
			return testSHA1, nil
		}

		res := CheckWithOptions(map[string]string{"alpha-git": "1.0"}, CheckOptions{Parallelism: 1, PersistBaselines: true})
		if len(res.Baselines) != 0 {
			t.Errorf("Baselines = %v, want none claimed when a concurrent install already recorded the package", res.Baselines)
		}
		state, err := LoadState()
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		if state["alpha-git"].SHA != testSHA2 {
			t.Errorf("alpha-git SHA = %q, want concurrent install SHA %q preserved over stale baseline %q", state["alpha-git"].SHA, testSHA2, testSHA1)
		}
	})

	t.Run("prior baseline superseded", func(t *testing.T) {
		setupTestEnv(t)
		seeded := State{"alpha-git": {
			RepoURL: "https://example.com/old.git", Ref: "HEAD", SHA: testSHA3,
			UpdatedAt: time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC),
		}}
		if err := SaveState(seeded); err != nil {
			t.Fatalf("SaveState seed: %v", err)
		}
		fetchPKGBUILDFunc = func(string) (string, error) {
			return `source=("git+https://example.com/alpha.git")`, nil
		}
		// The recorded prevState (old.git/testSHA3) no longer matches the
		// current state (alpha.git/testSHA2 written by an install) when the
		// pending baseline (testSHA1) is persisted, so it must be dropped.
		lsRemoteFunc = func(string, string) (string, error) {
			concurrent := State{"alpha-git": {
				RepoURL: "https://example.com/alpha.git", Ref: "HEAD", SHA: testSHA2,
				UpdatedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
			}}
			if err := SaveState(concurrent); err != nil {
				t.Errorf("concurrent SaveState: %v", err)
			}
			return testSHA1, nil
		}

		res := CheckWithOptions(map[string]string{"alpha-git": "1.0"}, CheckOptions{Parallelism: 1, PersistBaselines: true})
		if len(res.Baselines) != 0 {
			t.Errorf("Baselines = %v, want none claimed when the entry changed under us", res.Baselines)
		}
		state, err := LoadState()
		if err != nil {
			t.Fatalf("LoadState: %v", err)
		}
		if state["alpha-git"].SHA != testSHA2 {
			t.Errorf("alpha-git SHA = %q, want concurrent install SHA %q preserved over stale baseline %q", state["alpha-git"].SHA, testSHA2, testSHA1)
		}
	})
}

func TestMutateState_LockTimeout(t *testing.T) {
	_, _ = setupTestEnv(t)

	original := LockTimeout
	LockTimeout = 120 * time.Millisecond
	t.Cleanup(func() { LockTimeout = original })

	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	held, err := os.OpenFile(filepath.Join(dir, "devel.json.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("holding lock: %v", err)
	}

	start := time.Now()
	err = mutateState(func(state State) (bool, error) {
		state["x-git"] = RepoState{SHA: testSHA1}
		return true, nil
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected a lock timeout error while the state lock is held")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("error = %q, want a lock timeout error", err.Error())
	}
	if elapsed > 2*time.Second {
		t.Errorf("mutateState blocked for %s; lock wait must be bounded by LockTimeout", elapsed)
	}

	_ = syscall.Flock(int(held.Fd()), syscall.LOCK_UN)
	_ = held.Close()

	// After release, mutation succeeds again.
	if err := mutateState(func(state State) (bool, error) {
		state["x-git"] = RepoState{RepoURL: "https://example.com/x.git", Ref: "HEAD", SHA: testSHA1}
		return true, nil
	}); err != nil {
		t.Fatalf("mutateState after unlock: %v", err)
	}
}

func TestRecordInstalledWithFallback(t *testing.T) {
	_, cacheDir := setupTestEnv(t)
	writeLocalPKGBUILD(t, cacheDir, "tool-git", `source=("git+https://example.com/tool.git#branch=main")`)

	fetchCalled := false
	fetchPKGBUILDFunc = func(string) (string, error) {
		fetchCalled = true
		return `source=("git+https://example.com/tool.git#branch=main")`, nil
	}
	lsRemoteCalled := false
	lsRemoteFunc = func(string, string) (string, error) {
		lsRemoteCalled = true
		return "", errors.New("remote must never be queried after a build")
	}

	// Locally built SHA wins over the pre-build fallback.
	resolveBuiltSHAFunc = func(string, GitSource) (string, error) { return testSHA2, nil }
	if err := RecordInstalledWithFallback("tool-git", testSHA1); err != nil {
		t.Fatalf("local resolution: %v", err)
	}
	if fetchCalled {
		t.Fatal("RecordInstalledWithFallback fetched a PKGBUILD from the network")
	}
	state, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if state["tool-git"].SHA != testSHA2 {
		t.Errorf("SHA = %q, want locally built %q", state["tool-git"].SHA, testSHA2)
	}

	// Fallback is used (lowercased) when local resolution fails.
	resolveBuiltSHAFunc = func(string, GitSource) (string, error) { return "", errors.New("no clone") }
	if err := RecordInstalledWithFallback("tool-git", strings.ToUpper(testSHA1)); err != nil {
		t.Fatalf("fallback resolution: %v", err)
	}
	state, _ = LoadState()
	if state["tool-git"].SHA != testSHA1 {
		t.Errorf("SHA = %q, want lowercased fallback %q", state["tool-git"].SHA, testSHA1)
	}

	// Neither available: error, no remote query, existing state untouched.
	seeded := State{"other-git": {
		RepoURL: "https://example.com/other.git", Ref: "HEAD", SHA: testSHA3,
		UpdatedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
	}}
	if err := SaveState(seeded); err != nil {
		t.Fatalf("SaveState seed: %v", err)
	}
	if err := RecordInstalledWithFallback("tool-git", ""); err == nil {
		t.Fatal("expected an error when neither local nor fallback SHA is available")
	}
	if fetchCalled {
		t.Fatal("RecordInstalledWithFallback fetched a PKGBUILD from the network")
	}
	if lsRemoteCalled {
		t.Fatal("RecordInstalledWithFallback queried the remote after the build")
	}
	state, _ = LoadState()
	if _, present := state["tool-git"]; present {
		t.Errorf("state gained tool-git on failure: %+v", state)
	}
	if state["other-git"].SHA != testSHA3 {
		t.Errorf("existing state was damaged on failure: %+v", state)
	}

	// Non-devel packages stay a no-op even with a fallback.
	resolveCalled := false
	resolveBuiltSHAFunc = func(string, GitSource) (string, error) { resolveCalled = true; return testSHA1, nil }
	if err := RecordInstalledWithFallback("regular-pkg", testSHA1); err != nil {
		t.Fatalf("non-devel: %v", err)
	}
	if resolveCalled {
		t.Error("resolver must not run for non-devel packages")
	}
	if fetchCalled {
		t.Fatal("RecordInstalledWithFallback fetched a PKGBUILD for a non-devel package")
	}
}

func TestRecordInstalledWithFallback_NeverFetchesPKGBUILD(t *testing.T) {
	_, cacheDir := setupTestEnv(t)

	fetchCalled := false
	fetchPKGBUILDFunc = func(string) (string, error) {
		fetchCalled = true
		return `source=("git+https://example.com/tool.git")`, nil
	}
	resolveBuiltSHAFunc = func(string, GitSource) (string, error) { return testSHA1, nil }

	// No local PKGBUILD (neither cache clone nor baseline) and no fallback:
	// recording must fail locally without any network fetch.
	if err := RecordInstalledWithFallback("tool-git", ""); err == nil {
		t.Fatal("expected an error when no local PKGBUILD exists")
	}
	if fetchCalled {
		t.Fatal("RecordInstalledWithFallback invoked fetchPKGBUILDFunc; it must be local-only")
	}

	// A saved baseline counts as a local source and needs no fetch either.
	baselinePath := filepath.Join(cacheDir, "pkgbuilds", "tool-git.PKGBUILD")
	if err := os.MkdirAll(filepath.Dir(baselinePath), 0o755); err != nil {
		t.Fatalf("MkdirAll baseline dir: %v", err)
	}
	if err := os.WriteFile(baselinePath, []byte(`source=("git+https://example.com/tool.git")`), 0o644); err != nil {
		t.Fatalf("WriteFile baseline: %v", err)
	}
	if err := RecordInstalledWithFallback("tool-git", ""); err != nil {
		t.Fatalf("RecordInstalledWithFallback from baseline: %v", err)
	}
	if fetchCalled {
		t.Fatal("RecordInstalledWithFallback invoked fetchPKGBUILDFunc for the baseline path")
	}
	state, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if state["tool-git"].SHA != testSHA1 {
		t.Errorf("SHA = %q, want %q recorded from the baseline PKGBUILD", state["tool-git"].SHA, testSHA1)
	}
}

func TestRecordInstalledWithFallback_CorruptStatePreserved(t *testing.T) {
	_, cacheDir := setupTestEnv(t)
	writeLocalPKGBUILD(t, cacheDir, "tool-git", `source=("git+https://example.com/tool.git")`)
	path := writeRawStateFile(t, "{corrupt")

	fetchCalled := false
	fetchPKGBUILDFunc = func(string) (string, error) {
		fetchCalled = true
		return `source=("git+https://example.com/tool.git")`, nil
	}
	resolveBuiltSHAFunc = func(string, GitSource) (string, error) { return testSHA1, nil }

	if err := RecordInstalledWithFallback("tool-git", ""); err == nil {
		t.Fatal("expected the corrupt-state load error to propagate")
	}
	if fetchCalled {
		t.Fatal("RecordInstalledWithFallback fetched a PKGBUILD from the network")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading state file: %v", err)
	}
	if string(data) != "{corrupt" {
		t.Errorf("corrupt state file was overwritten: %q", data)
	}
}
