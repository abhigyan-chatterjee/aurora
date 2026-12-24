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
	// LocalName is the explicit `name::` rename prefix from the PKGBUILD
	// source entry (e.g. "customdir" in `customdir::git+https://...`), i.e.
	// the directory makepkg clones into. Empty when the entry had no rename,
	// in which case the name is derived from the URL basename (sans .git).
	LocalName string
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

// LockTimeout bounds how long mutateState waits to acquire the devel state
// lock before giving up. It is a variable so tests can shrink it.
var LockTimeout = 2 * time.Second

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
// rather than lost. The lock is taken non-blocking with a short retry bounded
// by LockTimeout, so a wedged holder cannot hang the caller indefinitely. If
// the reload fails (corrupt or unreadable devel.json) the error is returned
// immediately and devel.json is left untouched. fn reports whether it changed
// the state; the state is only saved when it did.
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
	deadline := time.Now().Add(LockTimeout)
	for {
		err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("timed out after %s waiting for state lock %s: %w", LockTimeout, lockPath, err)
		}
		time.Sleep(25 * time.Millisecond)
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

		// Strip optional Arch rename prefix (name::url) only when "::" appears before "://",
		// preserving it as LocalName: makepkg clones into a directory named
		// after the rename, not after the URL basename.
		localName := ""
		if sep := strings.Index(entry, "::"); sep >= 0 {
			scheme := strings.Index(entry, "://")
			if scheme < 0 || sep < scheme {
				localName = strings.TrimSpace(entry[:sep])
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

		src := GitSource{URL: repoURL, Ref: ref, LocalName: localName}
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
	if content, err := loadLocalPKGBUILD(pkg); err == nil {
		return content, nil
	}
	return fetchPKGBUILDFunc(pkg)
}

// loadLocalPKGBUILD loads a package's PKGBUILD from only local sources: the
// build cache clone, then the saved baseline. It never touches the network.
// RecordInstalledWithFallback uses it so recording what was just built can
// never trigger an AUR fetch whose contents may have changed since the build.
func loadLocalPKGBUILD(pkg string) (string, error) {
	if cacheDir, err := aur.CacheDir(); err == nil {
		path := filepath.Join(cacheDir, pkg, "PKGBUILD")
		if data, err := os.ReadFile(path); err == nil {
			return string(data), nil
		}
	}
	if baseline, ok := aur.ReadBaseline(pkg); ok {
		return baseline, nil
	}
	return "", fmt.Errorf("no local PKGBUILD found for %s (checked build cache and saved baseline)", pkg)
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

	cand, err := builtSHACandidate(pkg, src)
	if err != nil {
		return "", fmt.Errorf("%s: %w", pkg, err)
	}
	mirrorDir := filepath.Join(pkgDir, cand)
	checkoutDir := filepath.Join(pkgDir, "src", cand)

	// Priority 1: the makepkg working checkout at <pkgDir>/src/<cand>. Its
	// HEAD is the exact commit makepkg built (makepkg checks out the
	// requested branch there), so it wins over the bare mirror. <pkgDir>
	// itself is never inspected: its .git, when present, is the AUR
	// packaging repository, not the upstream source.
	sha, checkoutErr := builtSHAFromCheckout(checkoutDir, mirrorDir, src)
	if checkoutErr == nil {
		return sha, nil
	}

	// Priority 2: the bare mirror at <pkgDir>/<cand> (a bare repo has a HEAD
	// file at its top level). Resolve the specific requested ref there, not
	// bare HEAD, so a #branch=... source reports that branch's commit.
	sha, mirrorErr := builtSHAFromBareMirror(mirrorDir, src)
	if mirrorErr == nil {
		return sha, nil
	}

	return "", fmt.Errorf("%s: could not resolve built SHA from local clone (working checkout: %v; bare mirror: %v)", pkg, checkoutErr, mirrorErr)
}

// builtSHACandidate determines the single directory name makepkg would have
// used for src: the explicit LocalName rename when present, otherwise a
// `name::git+...` rename for the same URL in the local PKGBUILD, otherwise the
// URL path basename stripped of a trailing .git. It never scans directories.
func builtSHACandidate(pkg string, src GitSource) (string, error) {
	if name := strings.TrimSpace(src.LocalName); name != "" {
		if err := validateBuiltCandidate(name); err != nil {
			return "", err
		}
		return name, nil
	}
	if pkgbuild, err := loadLocalPKGBUILD(pkg); err == nil {
		if name, ok := renameForURL(pkgbuild, src.URL); ok {
			if err := validateBuiltCandidate(name); err != nil {
				return "", err
			}
			return name, nil
		}
	}
	cand := deriveRepoDirName(src.URL)
	if err := validateBuiltCandidate(cand); err != nil {
		return "", fmt.Errorf("invalid built-SHA candidate derived from URL %q: %w", src.URL, err)
	}
	return cand, nil
}

func validateBuiltCandidate(cand string) error {
	if cand == "" || cand == "." || cand == ".." || cand == ".git" {
		return fmt.Errorf("invalid git clone directory name %q", cand)
	}
	if strings.Contains(cand, "/") || strings.Contains(cand, `\`) {
		return fmt.Errorf("invalid git clone directory name %q: must not contain a path separator", cand)
	}
	return nil
}

// deriveRepoDirName returns the URL path basename with any trailing .git
// stripped, e.g. https://example.com/owner/repo.git -> "repo".
func deriveRepoDirName(rawURL string) string {
	s := strings.TrimSpace(rawURL)
	if idx := strings.IndexAny(s, "#?"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimRight(s, "/")
	base := s
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		base = s[idx+1:]
	} else if idx := strings.LastIndex(s, ":"); idx >= 0 {
		base = s[idx+1:]
	}
	base = strings.TrimSpace(base)
	if len(base) >= 4 && strings.EqualFold(base[len(base)-4:], ".git") {
		base = base[:len(base)-4]
	}
	return base
}

// renameForURL returns the explicit `name::` prefix of the PKGBUILD git
// source whose repository URL matches targetURL (after variable expansion and
// ?signed stripping), if any.
func renameForURL(pkgbuild, targetURL string) (string, bool) {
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
		if scheme := strings.Index(raw, "://"); scheme >= 0 && sep > scheme {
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
		if normalizeRemoteURL(repoURL) == normalizeRemoteURL(targetURL) {
			return strings.TrimSpace(raw[:sep]), true
		}
	}
	return "", false
}

// builtSHAFromCheckout resolves HEAD in the makepkg working checkout after
// verifying it really is a checkout of src: it must have a .git entry and its
// remote.origin.url must identify the requested repository (directly, or via
// the local bare mirror makepkg clones from).
func builtSHAFromCheckout(checkoutDir, mirrorDir string, src GitSource) (string, error) {
	if _, err := os.Stat(filepath.Join(checkoutDir, ".git")); err != nil {
		return "", fmt.Errorf("working checkout %s has no .git: %w", checkoutDir, err)
	}
	if !verifyCheckoutIdentity(checkoutDir, mirrorDir, src.URL) {
		return "", fmt.Errorf("working checkout %s remote origin does not match %q", checkoutDir, src.URL)
	}
	out, err := run.OutputC(run.QueryTimeout, "git", "-C", checkoutDir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	sha := firstFieldLower(string(out))
	if !isValidSHA(sha) {
		return "", fmt.Errorf("git -C %s rev-parse HEAD returned invalid SHA %q", checkoutDir, sha)
	}
	return sha, nil
}

// builtSHAFromBareMirror resolves the specific requested ref in the bare
// mirror at mirrorDir after verifying the mirror exists (top-level HEAD file)
// and its remote.origin.url matches src.URL.
func builtSHAFromBareMirror(mirrorDir string, src GitSource) (string, error) {
	headPath := filepath.Join(mirrorDir, "HEAD")
	fi, err := os.Stat(headPath)
	if err != nil {
		return "", fmt.Errorf("bare mirror %s has no HEAD: %w", mirrorDir, err)
	}
	if fi.IsDir() {
		return "", fmt.Errorf("bare mirror %s HEAD is a directory", mirrorDir)
	}
	origin, err := gitRemoteOrigin(mirrorDir)
	if err != nil || normalizeRemoteURL(origin) != normalizeRemoteURL(src.URL) {
		return "", fmt.Errorf("bare mirror %s remote origin %q does not match %q", mirrorDir, strings.TrimSpace(origin), src.URL)
	}

	ref := strings.TrimSpace(src.Ref)
	if ref == "" {
		ref = "HEAD"
	}
	refs := []string{ref}
	if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok && branch != "" {
		refs = append(refs, "refs/remotes/origin/"+branch)
	}

	var lastErr error
	for _, r := range refs {
		if strings.HasPrefix(r, "-") || hasSpaceOrControl(r) || strings.Contains(r, "..") {
			lastErr = fmt.Errorf("invalid git ref %q", r)
			continue
		}
		out, err := run.OutputC(run.QueryTimeout, "git", "-C", mirrorDir, "rev-parse", "--verify", r)
		if err != nil {
			lastErr = err
			continue
		}
		sha := firstFieldLower(string(out))
		if isValidSHA(sha) {
			return sha, nil
		}
		lastErr = fmt.Errorf("git -C %s rev-parse --verify %s returned invalid SHA %q", mirrorDir, r, sha)
	}
	if lastErr != nil {
		return "", fmt.Errorf("could not resolve ref %q in bare mirror %s: %w", ref, mirrorDir, lastErr)
	}
	return "", fmt.Errorf("could not resolve ref %q in bare mirror %s", ref, mirrorDir)
}

func gitRemoteOrigin(dir string) (string, error) {
	out, err := run.OutputC(run.QueryTimeout, "git", "-C", dir, "config", "--get", "remote.origin.url")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// verifyCheckoutIdentity reports whether checkoutDir's origin identifies
// srcURL: either it matches srcURL directly, or it points at the local bare
// mirror whose own origin matches srcURL (makepkg clones the working checkout
// from the bare mirror, so the checkout's origin is the mirror path).
func verifyCheckoutIdentity(checkoutDir, mirrorDir, srcURL string) bool {
	origin, err := gitRemoteOrigin(checkoutDir)
	if err != nil || strings.TrimSpace(origin) == "" {
		return false
	}
	if normalizeRemoteURL(origin) == normalizeRemoteURL(srcURL) {
		return true
	}
	if sameLocalPath(origin, mirrorDir, checkoutDir) {
		mirrorOrigin, err := gitRemoteOrigin(mirrorDir)
		if err == nil && normalizeRemoteURL(mirrorOrigin) == normalizeRemoteURL(srcURL) {
			return true
		}
	}
	return false
}

// normalizeRemoteURL canonicalizes a remote URL or path for equality checks:
// surrounding whitespace and trailing slashes are dropped, as is a trailing
// .git suffix, so https://example.com/repo.git and .../repo compare equal.
func normalizeRemoteURL(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, "/")
	if len(s) >= 4 && strings.EqualFold(s[len(s)-4:], ".git") {
		s = s[:len(s)-4]
	}
	s = strings.TrimRight(s, "/")
	return s
}

// sameLocalPath reports whether origin identifies the local directory
// mirrorDir. Absolute paths, relative paths (resolved against checkoutDir,
// as git does), and file:// URLs naming an absolute path are recognised;
// network URLs are not local paths.
func sameLocalPath(origin, mirrorDir, checkoutDir string) bool {
	o := strings.TrimSpace(origin)
	if strings.HasPrefix(o, "file://") {
		o = strings.TrimPrefix(o, "file://")
	}
	if strings.Contains(o, "://") {
		return false
	}
	if idx := strings.Index(o, ":"); idx > 0 && !filepath.IsAbs(o) {
		// scp-like syntax (git@host:path) is a network remote, not a local
		// path, even though it contains no "://".
		if strings.Contains(o[:idx], "@") {
			return false
		}
	}
	candidate := o
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(checkoutDir, candidate)
	}
	candidate = filepath.Clean(candidate)
	if len(candidate) >= 4 && strings.EqualFold(candidate[len(candidate)-4:], ".git") {
		candidate = candidate[:len(candidate)-4]
	}
	return candidate == filepath.Clean(mirrorDir)
}

func firstFieldLower(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(fields[0])
}

func equalRepoState(a, b RepoState) bool {
	return a.RepoURL == b.RepoURL && a.Ref == b.Ref && strings.EqualFold(a.SHA, b.SHA) && a.UpdatedAt.Equal(b.UpdatedAt)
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

	// Snapshot the initial state before any ls-remote runs. Each package's
	// baseline decision below is made against this snapshot, and the persist
	// step re-checks that nobody else changed the entry in the meantime (see
	// mutateState below): a concurrent install that records a newer SHA for
	// the same package while this check is in flight must win over a stale
	// first-observation baseline computed from the old snapshot.
	initialState := make(State, len(state))
	for name, entry := range state {
		initialState[name] = entry
	}

	type pkgOutcome struct {
		upgrade   *Upgrade
		baseline  *RepoState
		prevState RepoState
		hadPrev   bool
		warning   error
	}

	outcomes := make([]pkgOutcome, len(gitPkgs))

	_ = run.Parallel(len(gitPkgs), parallelism, func(i int) error {
		pkg := gitPkgs[i]
		// Capture this package's initial snapshot BEFORE ls-remote, so the
		// upgrade/baseline decision and the later persist re-check both
		// compare against the state as of the initial LoadState.
		prevState, hadPrev := initialState[pkg]
		outcomes[i].prevState = prevState
		outcomes[i].hadPrev = hadPrev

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

		prev, hasPrev := prevState, hadPrev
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

	type pendingBaseline struct {
		baseline  RepoState
		prevState RepoState
		hadPrev   bool
	}
	pendingBaselines := make(map[string]pendingBaseline)
	for i, pkg := range gitPkgs {
		out := outcomes[i]
		if out.warning != nil {
			res.Warnings = append(res.Warnings, out.warning)
		}
		if out.upgrade != nil {
			res.Upgrades = append(res.Upgrades, *out.upgrade)
		}
		if out.baseline != nil {
			pendingBaselines[pkg] = pendingBaseline{
				baseline:  *out.baseline,
				prevState: out.prevState,
				hadPrev:   out.hadPrev,
			}
		}
	}

	sort.Slice(res.Upgrades, func(i, j int) bool {
		return res.Upgrades[i].Name < res.Upgrades[j].Name
	})

	if opts.PersistBaselines && !stateUnreadable && len(pendingBaselines) > 0 {
		var recorded []string
		err := mutateState(func(current State) (bool, error) {
			changed := false
			for pkg, pend := range pendingBaselines {
				// Same-package race guard: only write the pending baseline
				// if the entry is still exactly what this check observed
				// initially. If another process (e.g. an install recording
				// the built SHA) updated it while ls-remote was running,
				// preserve the newer entry and do not claim this package
				// as a recorded baseline.
				if !pend.hadPrev {
					if _, exists := current[pkg]; exists {
						continue
					}
				} else {
					cur, exists := current[pkg]
					if !exists || !equalRepoState(cur, pend.prevState) {
						continue
					}
				}
				current[pkg] = pend.baseline
				changed = true
				recorded = append(recorded, pkg)
			}
			return changed, nil
		})
		if err != nil {
			// Baselines were not persisted: report the failure and do not
			// claim any baseline was recorded.
			res.Warnings = append(res.Warnings, fmt.Errorf("could not save devel state: %w", err))
		} else {
			res.Baselines = recorded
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
// `aurora update --devel`). It uses only a local PKGBUILD (build cache or
// saved baseline) and never queries the remote upstream or fetches a fresh
// PKGBUILD after the build: if neither source yields a valid SHA it returns
// an error without touching devel.json. The write merges under the state lock
// and preserves a corrupt existing state file (returning its load error
// instead).
func RecordInstalledWithFallback(pkg string, fallbackSHA string) error {
	if !IsDevelPackage(pkg) {
		return nil
	}

	pkgbuild, err := loadLocalPKGBUILD(pkg)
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
