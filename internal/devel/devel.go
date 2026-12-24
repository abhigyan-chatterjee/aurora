// Package devel tracks upstream commit SHAs for -git AUR packages so Aurora
// can detect new commits even when the PKGBUILD version string has not changed.
package devel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/abhigyan-chatterjee/aurora/internal/aur"
	"github.com/abhigyan-chatterjee/aurora/internal/run"
)

const (
	develSuffix = "-git"
	shaLength   = 40
	shortSHALen = 7
)

// RepoState records the last observed or installed upstream commit for a -git package.
type RepoState struct {
	RepoURL   string    `json:"repo_url"`
	Ref       string    `json:"ref"`
	SHA       string    `json:"sha"`
	UpdatedAt time.Time `json:"updated_at"`
}

// State maps package names to their recorded upstream repository state.
type State map[string]RepoState

// GitSource describes a floating git source extracted from a PKGBUILD.
type GitSource struct {
	URL string
	Ref string
}

// Upgrade describes an available upstream commit update for a -git package.
type Upgrade struct {
	Name         string
	CurrentSHA   string
	CandidateSHA string
	RepoURL      string
	Ref          string
}

// CheckResult holds the outcome of checking installed -git packages.
type CheckResult struct {
	Upgrades  []Upgrade
	Baselines []string
	Warnings  []error
}

// MaxLSRemoteBytes bounds `git ls-remote` stdout. It is a variable so tests
// can shrink it.
var MaxLSRemoteBytes int64 = 1 << 20 // 1 MiB

// Package-level hooks for unit tests.
var (
	lsRemoteFunc        = defaultLSRemote
	fetchPKGBUILDFunc   = aur.FetchPKGBUILD
	nowFunc             = func() time.Time { return time.Now().UTC() }
	resolveBuiltSHAFunc = defaultResolveBuiltSHA
)

// CheckOptions controls a devel check.
type CheckOptions struct {
	Parallelism int
	// PersistBaselines records first-time observations in devel.json. When
	// false (e.g. a dry run) the state file is never touched and no
	// baselines are reported as recorded.
	PersistBaselines bool
}

// IsDevelPackage reports whether name is a -git development package.
func IsDevelPackage(name string) bool {
	return len(name) > len(develSuffix) && strings.HasSuffix(name, develSuffix)
}

// ShortSHA returns the first 7 characters of sha, or sha itself if shorter.
func ShortSHA(sha string) string {
	if len(sha) > shortSHALen {
		return sha[:shortSHALen]
	}
	return sha
}

// StatePath returns the path to devel.json, honouring XDG_STATE_HOME.
func StatePath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); dir != "" {
		return filepath.Join(dir, "aurora", "devel.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("could not determine home directory: %w", err)
	}
	return filepath.Join(home, ".local", "state", "aurora", "devel.json"), nil
}

// LoadState reads devel.json. A missing file returns an empty non-nil State.
func LoadState() (State, error) {
	path, err := StatePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return State{}, nil
		}
		return nil, fmt.Errorf("could not read %s: %w", path, err)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("could not parse %s: %w", path, err)
	}
	if s == nil {
		return State{}, nil
	}
	return s, nil
}

// SaveState writes s as formatted JSON to StatePath atomically.
func SaveState(s State) error {
	path, err := StatePath()
	if err != nil {
		return err
	}
	if s == nil {
		s = State{}
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("could not marshal devel state: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("could not create state directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "devel-*.json.tmp")
	if err != nil {
		return fmt.Errorf("could not create temporary state file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("could not write temporary state file: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("could not set permissions on temporary state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("could not close temporary state file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("could not replace state file %s: %w", path, err)
	}
	cleanup = false
	return nil
}

// mutateState runs fn against the current devel state under an exclusive
// cross-process file lock (syscall.Flock on devel.json.lock), reloading the
// state inside the lock so concurrent updates to other packages are merged
// rather than lost. If the reload fails (corrupt or unreadable devel.json)
// the error is returned immediately and devel.json is left untouched. fn
// reports whether it changed the state; the state is only saved when it did.
func mutateState(fn func(State) (bool, error)) error {
	path, err := StatePath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("could not create state directory %s: %w", dir, err)
	}

	lockPath := filepath.Join(dir, "devel.json.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("could not open state lock file %s: %w", lockPath, err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("could not lock state file %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) }()

	state, err := LoadState()
	if err != nil {
		return err
	}
	if state == nil {
		state = State{}
	}
	changed, err := fn(state)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	return SaveState(state)
}

// ValidateGitSource reports whether src is safe to hand to `git ls-remote`:
// a network URL (https/http/ssh/git with a host) that cannot be mistaken for
// a command-line option or a local/ext transport, and a ref that is HEAD or
// a fully-qualified branch ref.
func ValidateGitSource(src GitSource) error {
	rawURL := src.URL
	if rawURL == "" {
		return errors.New("empty git URL")
	}
	if strings.HasPrefix(rawURL, "-") {
		return fmt.Errorf("invalid git URL %q: must not start with '-'", rawURL)
	}
	if hasSpaceOrControl(rawURL) {
		return fmt.Errorf("invalid git URL %q: must not contain whitespace or control characters", rawURL)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid git URL %q: %w", rawURL, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "http", "ssh", "git":
	default:
		return fmt.Errorf("invalid git URL %q: unsupported scheme %q", rawURL, u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("invalid git URL %q: missing host", rawURL)
	}

	ref := src.Ref
	if ref == "" {
		return errors.New("empty git ref")
	}
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("invalid git ref %q: must not start with '-'", ref)
	}
	if hasSpaceOrControl(ref) {
		return fmt.Errorf("invalid git ref %q: must not contain whitespace or control characters", ref)
	}
	if strings.Contains(ref, "..") {
		return fmt.Errorf("invalid git ref %q: must not contain '..'", ref)
	}
	if ref == "HEAD" {
		return nil
	}
	if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		if strings.TrimSpace(branch) == "" {
			return fmt.Errorf("invalid git ref %q: empty branch name", ref)
		}
		return nil
	}
	return fmt.Errorf("invalid git ref %q: must be HEAD or refs/heads/<branch>", ref)
}

func hasSpaceOrControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// ExtractGitSources extracts deduplicated floating git sources from a PKGBUILD.
// Pinned sources such as #tag=... and #commit=... and non-git entries are skipped.
func ExtractGitSources(pkgbuild string) []GitSource {
	info := aur.ParsePKGBUILD(pkgbuild)
	if len(info.Sources) == 0 {
		return nil
	}

	vars := make(map[string]string, 3)
	if info.PackageName != "" {
		vars["pkgname"] = info.PackageName
	}
	if info.URL != "" {
		vars["url"] = info.URL
	}
	if base := extractTopLevelScalar(pkgbuild, "_pkgname"); base != "" {
		vars["_pkgname"] = base
	}

	seen := make(map[GitSource]struct{}, len(info.Sources))
	var out []GitSource

	for _, raw := range info.Sources {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if len(vars) > 0 {
			entry = expandVars(entry, vars)
		}

		// Strip optional Arch rename prefix (name::url) only when "::" appears before "://".
		if sep := strings.Index(entry, "::"); sep >= 0 {
			scheme := strings.Index(entry, "://")
			if scheme < 0 || sep < scheme {
				entry = entry[sep+2:]
			}
		}

		if len(entry) < 4 || !strings.EqualFold(entry[:4], "git+") {
			continue
		}
		rawURL := entry[4:]

		repoURL, fragment, hasFragment := strings.Cut(rawURL, "#")
		repoURL = strings.TrimSpace(stripSigned(repoURL))
		if repoURL == "" {
			continue
		}

		ref := "HEAD"
		if hasFragment {
			fragment = strings.TrimSpace(stripSigned(fragment))
			if fragment != "" {
				branch, ok := strings.CutPrefix(fragment, "branch=")
				if !ok || branch == "" {
					// Pinned (#tag=, #commit=, #revision=, etc.) or unsupported fragment.
					continue
				}
				ref = "refs/heads/" + branch
			}
		}

		src := GitSource{URL: repoURL, Ref: ref}
		if err := ValidateGitSource(src); err != nil {
			continue
		}
		if _, exists := seen[src]; exists {
			continue
		}
		seen[src] = struct{}{}
		out = append(out, src)
	}

	return out
}

// ParseLSRemote parses `git ls-remote` output and returns the lowercase 40-char
// hex SHA matching ref. When ref is neither "HEAD" nor prefixed with "refs/",
// "refs/heads/"+ref is also accepted.
func ParseLSRemote(output string, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("empty git ref")
	}

	var branchFallback string
	if ref != "HEAD" && !strings.HasPrefix(ref, "refs/") {
		branchFallback = "refs/heads/" + ref
	}

	var fallbackSHA string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		sha, name := fields[0], fields[1]
		switch {
		case name == ref:
			if !isValidSHA(sha) {
				return "", fmt.Errorf("invalid SHA %q for ref %q", sha, ref)
			}
			return strings.ToLower(sha), nil
		case branchFallback != "" && name == branchFallback:
			if !isValidSHA(sha) {
				return "", fmt.Errorf("invalid SHA %q for ref %q", sha, ref)
			}
			fallbackSHA = strings.ToLower(sha)
		}
	}

	if fallbackSHA != "" {
		return fallbackSHA, nil
	}
	return "", fmt.Errorf("ref %q not found in git ls-remote output", ref)
}

func defaultLSRemote(repoURL, ref string) (string, error) {
	if err := ValidateGitSource(GitSource{URL: repoURL, Ref: ref}); err != nil {
		return "", err
	}
	out, err := run.OutputLimited(run.QueryTimeout, MaxLSRemoteBytes, []string{"GIT_ALLOW_PROTOCOL=http:https:ssh:git"}, "git", "ls-remote", "--", repoURL, ref)
	if err != nil {
		return "", err
	}
	return ParseLSRemote(string(out), ref)
}

// LoadPKGBUILD loads a package's PKGBUILD from the local build cache, then the
// saved baseline, and finally falls back to fetching it from the AUR.
func LoadPKGBUILD(pkg string) (string, error) {
	if cacheDir, err := aur.CacheDir(); err == nil {
		path := filepath.Join(cacheDir, pkg, "PKGBUILD")
		if data, err := os.ReadFile(path); err == nil {
			return string(data), nil
		}
	}
	if baseline, ok := aur.ReadBaseline(pkg); ok {
		return baseline, nil
	}
	return fetchPKGBUILDFunc(pkg)
}

// ResolveBuiltSHA returns the exact upstream SHA that makepkg built for pkg,
// read from the local clone makepkg created in the build cache (no network).
// It is a thin wrapper over the injectable resolveBuiltSHAFunc hook.
func ResolveBuiltSHA(pkg string, src GitSource) (string, error) {
	if resolveBuiltSHAFunc == nil {
		return defaultResolveBuiltSHA(pkg, src)
	}
	return resolveBuiltSHAFunc(pkg, src)
}

func defaultResolveBuiltSHA(pkg string, src GitSource) (string, error) {
	cacheDir, err := aur.CacheDir()
	if err != nil {
		return "", err
	}
	pkgDir := filepath.Join(cacheDir, pkg)

	var candidates []string
	seenCand := make(map[string]struct{})
	addCand := func(dir string) {
		if dir == "" {
			return
		}
		if _, ok := seenCand[dir]; ok {
			return
		}
		seenCand[dir] = struct{}{}
		candidates = append(candidates, dir)
	}

	// Derived names first: explicit rename prefixes from the PKGBUILD (best
	// effort; the scan below covers cases derivation cannot resolve), then
	// the repo basename with and without a trailing .git.
	for _, name := range builtSHACandidateNames(pkg, src) {
		addCand(filepath.Join(pkgDir, name))
		addCand(filepath.Join(pkgDir, "src", name))
	}

	// Fallback scan: every immediate subdirectory of the build dir and its
	// src/ dir that is a git working tree or bare repo. This finds clones
	// under an explicit `name::git+...` rename as well as plain basenames.
	for _, base := range []string{pkgDir, filepath.Join(pkgDir, "src")} {
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			addCand(filepath.Join(base, name))
		}
	}

	var lastErr error
	for _, dir := range candidates {
		sha, err := builtSHAInDir(dir)
		if err == nil {
			return sha, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return "", fmt.Errorf("%s: could not resolve built SHA from local clone: %w", pkg, lastErr)
	}
	return "", fmt.Errorf("%s: could not resolve built SHA from local clone", pkg)
}

// builtSHAInDir runs `git -C dir rev-parse HEAD` when dir looks like a git
// repository (a .git entry in a working tree, or a HEAD file in a bare repo)
// and returns the lowercase SHA it reports.
func builtSHAInDir(dir string) (string, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	if !isGitRepoDir(dir) {
		return "", fmt.Errorf("%s is not a git repository", dir)
	}
	out, err := run.OutputC(run.QueryTimeout, "git", "-C", dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.ToLower(strings.TrimSpace(string(out)))
	if !isValidSHA(sha) {
		return "", fmt.Errorf("git -C %s rev-parse HEAD returned invalid SHA %q", dir, sha)
	}
	return sha, nil
}

func isGitRepoDir(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return true
	}
	if fi, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil && !fi.IsDir() {
		return true
	}
	return false
}

// builtSHACandidateNames derives the directory names makepkg would have
// cloned a git source into: explicit `name::git+...` rename prefixes found
// in the package's PKGBUILD, then the repo basename with and without .git.
func builtSHACandidateNames(pkg string, src GitSource) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || strings.Contains(name, "/") || strings.Contains(name, `\`) {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}

	if pkgbuild, err := LoadPKGBUILD(pkg); err == nil {
		info := aur.ParsePKGBUILD(pkgbuild)
		vars := make(map[string]string, 3)
		if info.PackageName != "" {
			vars["pkgname"] = info.PackageName
		}
		if info.URL != "" {
			vars["url"] = info.URL
		}
		if base := extractTopLevelScalar(pkgbuild, "_pkgname"); base != "" {
			vars["_pkgname"] = base
		}
		for _, raw0 := range info.Sources {
			raw := raw0
			if len(vars) > 0 {
				raw = expandVars(raw, vars)
			}
			sep := strings.Index(raw, "::")
			if sep <= 0 {
				continue
			}
			rest := raw[sep+2:]
			lowerRest := strings.ToLower(rest)
			gitIdx := strings.Index(lowerRest, "git+")
			if gitIdx < 0 {
				continue
			}
			rawURL := rest[gitIdx+4:]
			repoURL, _, _ := strings.Cut(rawURL, "#")
			repoURL = strings.TrimSpace(stripSigned(repoURL))
			if src.URL == "" || repoURL == src.URL {
				add(raw[:sep])
			}
		}
	}

	for _, name := range repoBaseNames(src.URL) {
		add(name)
	}
	return out
}

func repoBaseNames(rawURL string) []string {
	s := strings.TrimSpace(rawURL)
	if idx := strings.IndexAny(s, "#?"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimRight(s, "/")
	base := s
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		base = s[idx+1:]
	} else if idx := strings.LastIndex(s, ":"); idx >= 0 {
		// scp-like syntax git@host:owner/repo.git (already handled above
		// when a slash follows the colon, kept for completeness).
		base = s[idx+1:]
	}
	if base == "" {
		return nil
	}
	names := []string{base}
	if trimmed := strings.TrimSuffix(base, ".git"); trimmed != base && trimmed != "" {
		names = []string{trimmed, base}
	}
	return names
}

// Check inspects installed -git packages in foreign for new upstream commits.
// First-time observations (or changed repo URL/ref) are recorded as baselines
// (see CheckWithOptions with PersistBaselines true).
func Check(foreign map[string]string, parallelism int) CheckResult {
	return CheckWithOptions(foreign, CheckOptions{Parallelism: parallelism, PersistBaselines: true})
}

// CheckWithOptions is Check with explicit control over baseline persistence.
// Errors are collected in Warnings without aborting other packages. Baselines
// are only reported in the result after they have actually been persisted
// under the state lock; when persistence is disabled or the existing state
// is unreadable, devel.json is left untouched and Baselines stays empty.
func CheckWithOptions(foreign map[string]string, opts CheckOptions) CheckResult {
	var res CheckResult

	var gitPkgs []string
	for name := range foreign {
		if IsDevelPackage(name) {
			gitPkgs = append(gitPkgs, name)
		}
	}
	if len(gitPkgs) == 0 {
		return res
	}
	sort.Strings(gitPkgs)

	state, err := LoadState()
	stateUnreadable := false
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Errorf("could not load devel state: %w", err))
		state = State{}
		stateUnreadable = true
	}
	parallelism := opts.Parallelism

	type pkgOutcome struct {
		upgrade  *Upgrade
		baseline *RepoState
		warning  error
	}

	outcomes := make([]pkgOutcome, len(gitPkgs))

	_ = run.Parallel(len(gitPkgs), parallelism, func(i int) error {
		pkg := gitPkgs[i]

		pkgbuild, err := LoadPKGBUILD(pkg)
		if err != nil {
			outcomes[i].warning = fmt.Errorf("%s: failed to load PKGBUILD: %w", pkg, err)
			return nil
		}

		sources := ExtractGitSources(pkgbuild)
		if len(sources) == 0 {
			return nil
		}
		src := sources[0]

		remoteSHA, err := lsRemoteFunc(src.URL, src.Ref)
		if err != nil {
			outcomes[i].warning = fmt.Errorf("%s: git ls-remote %s (%s) failed: %w", pkg, src.URL, src.Ref, err)
			return nil
		}

		prev, hasPrev := state[pkg]
		if hasPrev && prev.SHA != "" && prev.RepoURL == src.URL && prev.Ref == src.Ref {
			if !strings.EqualFold(remoteSHA, prev.SHA) {
				outcomes[i].upgrade = &Upgrade{
					Name:         pkg,
					CurrentSHA:   prev.SHA,
					CandidateSHA: remoteSHA,
					RepoURL:      src.URL,
					Ref:          src.Ref,
				}
			}
			return nil
		}

		outcomes[i].baseline = &RepoState{
			RepoURL:   src.URL,
			Ref:       src.Ref,
			SHA:       remoteSHA,
			UpdatedAt: nowFunc(),
		}
		return nil
	})

	pendingBaselines := make(map[string]RepoState)
	for i, pkg := range gitPkgs {
		out := outcomes[i]
		if out.warning != nil {
			res.Warnings = append(res.Warnings, out.warning)
		}
		if out.upgrade != nil {
			res.Upgrades = append(res.Upgrades, *out.upgrade)
		}
		if out.baseline != nil {
			pendingBaselines[pkg] = *out.baseline
		}
	}

	sort.Slice(res.Upgrades, func(i, j int) bool {
		return res.Upgrades[i].Name < res.Upgrades[j].Name
	})

	if opts.PersistBaselines && !stateUnreadable && len(pendingBaselines) > 0 {
		err := mutateState(func(current State) (bool, error) {
			changed := false
			for pkg, baseline := range pendingBaselines {
				if existing, ok := current[pkg]; ok &&
					existing.RepoURL == baseline.RepoURL &&
					existing.Ref == baseline.Ref &&
					strings.EqualFold(existing.SHA, baseline.SHA) {
					continue
				}
				current[pkg] = baseline
				changed = true
			}
			return changed, nil
		})
		if err != nil {
			// Baselines were not persisted: report the failure and do not
			// claim any baseline was recorded.
			res.Warnings = append(res.Warnings, fmt.Errorf("could not save devel state: %w", err))
		} else {
			for pkg := range pendingBaselines {
				res.Baselines = append(res.Baselines, pkg)
			}
			sort.Strings(res.Baselines)
		}
	}

	return res
}

// RecordInstalled records the SHA that was actually built for a -git package
// in devel.json, resolving it from the local makepkg clone. It is a no-op
// for non-devel packages. Callers that observed a candidate SHA before the
// build should prefer RecordInstalledWithFallback with that SHA.
func RecordInstalled(pkg string) error {
	return RecordInstalledWithFallback(pkg, "")
}

// RecordInstalledWithFallback records the built SHA for pkg, preferring the
// exact commit resolved from the local clone makepkg built and falling back
// to fallbackSHA (the candidate observed before the build, e.g. during
// `aurora update --devel`). It never queries the remote upstream after the
// build: if neither source yields a valid SHA it returns an error without
// touching devel.json. The write merges under the state lock and preserves
// a corrupt existing state file (returning its load error instead).
func RecordInstalledWithFallback(pkg string, fallbackSHA string) error {
	if !IsDevelPackage(pkg) {
		return nil
	}

	pkgbuild, err := LoadPKGBUILD(pkg)
	if err != nil {
		return fmt.Errorf("%s: failed to load PKGBUILD: %w", pkg, err)
	}

	sources := ExtractGitSources(pkgbuild)
	if len(sources) == 0 {
		return fmt.Errorf("%s: no floating git source found", pkg)
	}
	src := sources[0]

	sha, resolveErr := "", error(nil)
	if resolveBuiltSHAFunc != nil {
		sha, resolveErr = resolveBuiltSHAFunc(pkg, src)
	} else {
		sha, resolveErr = defaultResolveBuiltSHA(pkg, src)
	}
	if !isValidSHA(sha) {
		if isValidSHA(fallbackSHA) {
			sha = strings.ToLower(fallbackSHA)
		} else if resolveErr != nil {
			return fmt.Errorf("%s: could not determine built SHA: %w", pkg, resolveErr)
		} else {
			return fmt.Errorf("%s: could not determine built SHA: resolver returned invalid SHA %q", pkg, sha)
		}
	} else {
		sha = strings.ToLower(sha)
	}

	return mutateState(func(state State) (bool, error) {
		next := RepoState{
			RepoURL:   src.URL,
			Ref:       src.Ref,
			SHA:       sha,
			UpdatedAt: nowFunc(),
		}
		if existing, ok := state[pkg]; ok &&
			existing.RepoURL == next.RepoURL &&
			existing.Ref == next.Ref &&
			strings.EqualFold(existing.SHA, next.SHA) {
			return false, nil
		}
		state[pkg] = next
		return true, nil
	})
}

func isValidSHA(s string) bool {
	if len(s) != shaLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func stripSigned(s string) string {
	base, query, ok := strings.Cut(s, "?")
	if !ok {
		return s
	}
	parts := strings.Split(query, "&")
	kept := parts[:0]
	for _, p := range parts {
		if p == "signed" || p == "" {
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		return base
	}
	return base + "?" + strings.Join(kept, "&")
}

func expandVars(s string, vars map[string]string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		if s[i+1] == '{' {
			end := strings.IndexByte(s[i+2:], '}')
			if end >= 0 {
				name := s[i+2 : i+2+end]
				if val, ok := vars[name]; ok {
					b.WriteString(val)
				} else {
					b.WriteString(s[i : i+2+end+1])
				}
				i += end + 2
				continue
			}
		}
		j := i + 1
		for j < len(s) && isIdentChar(s[j], j == i+1) {
			j++
		}
		if j > i+1 {
			name := s[i+1 : j]
			if val, ok := vars[name]; ok {
				b.WriteString(val)
			} else {
				b.WriteString(s[i:j])
			}
			i = j - 1
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isIdentChar(ch byte, first bool) bool {
	if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
		return true
	}
	return !first && ch >= '0' && ch <= '9'
}

func extractTopLevelScalar(pkgbuild, key string) string {
	braceDepth := 0
	for _, line := range strings.Split(pkgbuild, "\n") {
		stripped := stripComment(line)
		trimmed := strings.TrimSpace(stripped)

		atTopLevel := braceDepth == 0
		braceDepth += countBraces(stripped)
		if braceDepth < 0 {
			braceDepth = 0
		}
		if !atTopLevel || trimmed == "" {
			continue
		}

		name, rest, ok := strings.Cut(trimmed, "=")
		if !ok || strings.TrimSpace(name) != key {
			continue
		}
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(rest, "(") {
			continue
		}
		if len(rest) >= 1 && (rest[0] == '\'' || rest[0] == '"') {
			if idx := strings.IndexByte(rest[1:], rest[0]); idx >= 0 {
				return rest[1 : 1+idx]
			}
			return rest[1:]
		}
		if idx := strings.IndexAny(rest, " \t"); idx >= 0 {
			return rest[:idx]
		}
		return rest
	}
	return ""
}

func stripComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '#':
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i]
			}
		}
	}
	return line
}

func countBraces(line string) int {
	delta := 0
	var quote byte
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '{':
			delta++
		case '}':
			delta--
		}
	}
	return delta
}
