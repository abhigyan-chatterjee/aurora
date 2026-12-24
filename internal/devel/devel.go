// Package devel tracks upstream commit SHAs for -git AUR packages so Aurora
// can detect new commits even when the PKGBUILD version string has not changed.
package devel

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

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

// Package-level hooks for unit tests.
var (
	lsRemoteFunc      = defaultLSRemote
	fetchPKGBUILDFunc = aur.FetchPKGBUILD
	nowFunc           = func() time.Time { return time.Now().UTC() }
)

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
	out, err := run.Output(run.QueryTimeout, "git", "ls-remote", repoURL, ref)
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

// Check inspects installed -git packages in foreign for new upstream commits.
// First-time observations (or changed repo URL/ref) are recorded as baselines.
// Errors are collected in Warnings without aborting other packages.
func Check(foreign map[string]string, parallelism int) CheckResult {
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
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Errorf("could not load devel state: %w", err))
		state = State{}
	}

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

	for i, pkg := range gitPkgs {
		out := outcomes[i]
		if out.warning != nil {
			res.Warnings = append(res.Warnings, out.warning)
		}
		if out.upgrade != nil {
			res.Upgrades = append(res.Upgrades, *out.upgrade)
		}
		if out.baseline != nil {
			state[pkg] = *out.baseline
			res.Baselines = append(res.Baselines, pkg)
		}
	}

	sort.Slice(res.Upgrades, func(i, j int) bool {
		return res.Upgrades[i].Name < res.Upgrades[j].Name
	})
	sort.Strings(res.Baselines)

	if len(res.Baselines) > 0 {
		if err := SaveState(state); err != nil {
			res.Warnings = append(res.Warnings, fmt.Errorf("could not save devel state: %w", err))
		}
	}

	return res
}

// RecordInstalled queries the current upstream SHA for a -git package and saves
// it in devel.json. It is a no-op for non-devel packages.
func RecordInstalled(pkg string) error {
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

	sha, err := lsRemoteFunc(src.URL, src.Ref)
	if err != nil {
		return fmt.Errorf("%s: git ls-remote %s (%s) failed: %w", pkg, src.URL, src.Ref, err)
	}

	state, err := LoadState()
	if err != nil {
		return err
	}
	state[pkg] = RepoState{
		RepoURL:   src.URL,
		Ref:       src.Ref,
		SHA:       sha,
		UpdatedAt: nowFunc(),
	}
	return SaveState(state)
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
			return line[:i]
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
