package updates

import (
	"errors"
	"testing"

	"github.com/abhigyan-chatterjee/aurora/internal/devel"
	"github.com/abhigyan-chatterjee/aurora/internal/resolve"
)

func TestKindLabel(t *testing.T) {
	cases := map[Kind]string{
		KindOfficial:   "official",
		KindThirdParty: "third-party",
		KindAUR:        "AUR",
		Kind(99):       "unknown",
	}
	for kind, want := range cases {
		if got := kind.Label(); got != want {
			t.Errorf("Kind(%d).Label() = %q, want %q", kind, got, want)
		}
	}
}

func TestEntrySourceLabel(t *testing.T) {
	cases := []struct {
		entry Entry
		want  string
	}{
		{Entry{Kind: KindAUR}, "AUR"},
		{Entry{Kind: KindOfficial, Repo: "extra"}, "extra"},
		{Entry{Kind: KindThirdParty, Repo: "chaotic-aur"}, "chaotic-aur"},
		{Entry{Kind: KindOfficial}, "official"},
	}
	for _, tc := range cases {
		if got := tc.entry.SourceLabel(); got != tc.want {
			t.Errorf("SourceLabel() = %q, want %q", got, tc.want)
		}
	}
}

// The report splits by source so `outdated --aur` and `outdated --repos`
// cannot drift from what `outdated` shows in total.
func TestReportFiltering(t *testing.T) {
	report := Report{Entries: []Entry{
		{Name: "a", Kind: KindOfficial, Repo: "extra"},
		{Name: "b", Kind: KindAUR},
		{Name: "c", Kind: KindThirdParty, Repo: "chaotic-aur"},
		{Name: "d", Kind: KindAUR},
	}}

	aur := report.AUR()
	if len(aur) != 2 || aur[0].Name != "b" || aur[1].Name != "d" {
		t.Errorf("AUR() = %v, want b and d", names(aur))
	}

	repos := report.Repositories()
	if len(repos) != 2 {
		t.Fatalf("Repositories() = %v, want two entries", names(repos))
	}
	// Official entries must come before third-party ones.
	if repos[0].Kind != KindOfficial || repos[1].Kind != KindThirdParty {
		t.Errorf("Repositories() = %v, want official then third-party", names(repos))
	}

	if total := len(report.AUR()) + len(report.Repositories()); total != len(report.Entries) {
		t.Errorf("split covers %d of %d entries", total, len(report.Entries))
	}
}

func TestResolveAURNames(t *testing.T) {
	entries := []Entry{{Name: "one"}, {Name: "two"}}
	got := ResolveAURNames(entries)
	if len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Errorf("ResolveAURNames() = %v, want [one two]", got)
	}
	if empty := ResolveAURNames(nil); len(empty) != 0 {
		t.Errorf("expected no names for nil input, got %v", empty)
	}
}

func installTestHooks(t *testing.T) {
	t.Helper()
	origForeign := getForeignPackages
	origBatch := getAURInfoBatch
	origNewer := isNewerVersion
	origDevel := checkDevel
	origCheck := checkUpdates
	origRepoMap := repoMap
	t.Cleanup(func() {
		getForeignPackages = origForeign
		getAURInfoBatch = origBatch
		isNewerVersion = origNewer
		checkDevel = origDevel
		checkUpdates = origCheck
		repoMap = origRepoMap
	})
	checkUpdates = func() (map[string][2]string, bool, error) { return nil, true, nil }
	repoMap = func() (map[string]string, error) { return map[string]string{}, nil }
}

func TestCollectWithOptions_NoDevelDoesNotCallCheck(t *testing.T) {
	installTestHooks(t)
	called := false
	getForeignPackages = func() (map[string]string, error) {
		return map[string]string{"foo-git": "1.0"}, nil
	}
	getAURInfoBatch = func(names []string) ([]resolve.AURResult, error) {
		return []resolve.AURResult{{Name: "foo-git", Version: "1.0", Maintainer: "alice"}}, nil
	}
	isNewerVersion = func(current, candidate string) bool { return false }
	checkDevel = func(foreign map[string]string, opts devel.CheckOptions) devel.CheckResult {
		called = true
		return devel.CheckResult{}
	}

	report := CollectWithOptions(Options{Parallelism: 2, Devel: false})
	if called {
		t.Errorf("checkDevel called with Devel=false")
	}
	if len(report.Entries) != 0 {
		t.Errorf("expected no entries, got %v", report.Entries)
	}
}

func TestCollectWithOptions_DevelMergesGitUpgrades(t *testing.T) {
	installTestHooks(t)
	getForeignPackages = func() (map[string]string, error) {
		return map[string]string{"foo-git": "1.0"}, nil
	}
	getAURInfoBatch = func(names []string) ([]resolve.AURResult, error) {
		return []resolve.AURResult{{
			Name: "foo-git", Version: "1.0", Maintainer: "alice", OutOfDate: 1700000000,
		}}, nil
	}
	isNewerVersion = func(current, candidate string) bool { return false }
	checkDevel = func(foreign map[string]string, opts devel.CheckOptions) devel.CheckResult {
		return devel.CheckResult{
			Upgrades: []devel.Upgrade{{
				Name:         "foo-git",
				CurrentSHA:   "aaaaaaa1111111111111111111111111111111",
				CandidateSHA: "bbbbbbb2222222222222222222222222222222",
			}},
			Baselines: []string{"bar-git"},
			Warnings:  []error{errors.New("boom")},
		}
	}

	report := CollectWithOptions(Options{Parallelism: 2, Devel: true})
	if len(report.Entries) != 1 {
		t.Fatalf("expected 1 entry, got %+v", report.Entries)
	}
	e := report.Entries[0]
	if e.Name != "foo-git" || e.Kind != KindAUR {
		t.Errorf("entry = %+v, want foo-git AUR", e)
	}
	if e.Current != "git:aaaaaaa" || e.Candidate != "git:bbbbbbb" {
		t.Errorf("entry versions = %q -> %q, want git:aaaaaaa -> git:bbbbbbb", e.Current, e.Candidate)
	}
	if e.Maintainer != "alice" {
		t.Errorf("Maintainer = %q, want alice", e.Maintainer)
	}
	if e.OutOfDateSince != 1700000000 || !e.OutOfDate {
		t.Errorf("OutOfDateSince=%d OutOfDate=%v, want 1700000000 true", e.OutOfDateSince, e.OutOfDate)
	}
	if !e.HasAURMeta {
		t.Errorf("HasAURMeta = false, want true when the AUR RPC returned this package")
	}
	if !e.IsDevelUpgrade {
		t.Errorf("IsDevelUpgrade = false, want true for a git SHA upgrade")
	}
	if e.DevelCandidateSHA != "bbbbbbb2222222222222222222222222222222" {
		t.Errorf("DevelCandidateSHA = %q, want the observed candidate SHA", e.DevelCandidateSHA)
	}
	if len(report.DevelBaselines) != 1 || report.DevelBaselines[0] != "bar-git" {
		t.Errorf("DevelBaselines = %v, want [bar-git]", report.DevelBaselines)
	}
	if len(report.Warnings) != 1 || report.Warnings[0].Error() != "boom" {
		t.Errorf("Warnings = %v, want [boom]", report.Warnings)
	}
}

func TestCollectWithOptions_DevelDeduplicatesVercmp(t *testing.T) {
	installTestHooks(t)
	getForeignPackages = func() (map[string]string, error) {
		return map[string]string{"foo-git": "1.0"}, nil
	}
	getAURInfoBatch = func(names []string) ([]resolve.AURResult, error) {
		return []resolve.AURResult{{
			Name: "foo-git", Version: "2.0", Maintainer: "alice",
		}}, nil
	}
	isNewerVersion = func(current, candidate string) bool { return true }
	checkDevel = func(foreign map[string]string, opts devel.CheckOptions) devel.CheckResult {
		return devel.CheckResult{
			Upgrades: []devel.Upgrade{{
				Name:         "foo-git",
				CurrentSHA:   "aaaaaaa1111111111111111111111111111111",
				CandidateSHA: "bbbbbbb2222222222222222222222222222222",
			}},
		}
	}

	report := CollectWithOptions(Options{Parallelism: 2, Devel: true})
	count := 0
	for _, e := range report.Entries {
		if e.Name == "foo-git" {
			count++
			if e.Candidate != "2.0" {
				t.Errorf("expected vercmp entry kept (Candidate 2.0), got %q", e.Candidate)
			}
			if !e.HasAURMeta {
				t.Errorf("vercmp entry HasAURMeta = false, want true (AUR RPC returned it)")
			}
			if e.IsDevelUpgrade {
				t.Errorf("vercmp entry IsDevelUpgrade = true, want false (kept entry is the vercmp upgrade)")
			}
		}
	}
	if count != 1 {
		t.Errorf("foo-git appears %d times, want 1; entries=%+v", count, report.Entries)
	}
}

func TestCollectWithOptions_DevelExcludesForeignOnlyGitPackage(t *testing.T) {
	installTestHooks(t)
	getForeignPackages = func() (map[string]string, error) {
		return map[string]string{"foo-git": "1.0", "bar-git": "1.0"}, nil
	}
	// Only foo-git exists on the AUR RPC; bar-git is foreign-only (e.g. a
	// local-file install). It must NOT be promoted to a KindAUR devel upgrade.
	getAURInfoBatch = func(names []string) ([]resolve.AURResult, error) {
		return []resolve.AURResult{{Name: "foo-git", Version: "1.0", Maintainer: "alice"}}, nil
	}
	isNewerVersion = func(current, candidate string) bool { return false }
	var gotForeign map[string]string
	checkDevel = func(foreign map[string]string, opts devel.CheckOptions) devel.CheckResult {
		gotForeign = foreign
		// Even if a devel check were to report the foreign-only package
		// (as the old unfiltered call would have allowed), Collect must
		// not surface it as KindAUR.
		return devel.CheckResult{Upgrades: []devel.Upgrade{
			{Name: "foo-git", CurrentSHA: "aaaaaaa1111111111111111111111111111111", CandidateSHA: "bbbbbbb2222222222222222222222222222222"},
			{Name: "bar-git", CurrentSHA: "ccccccc3333333333333333333333333333333", CandidateSHA: "ddddddd4444444444444444444444444444444"},
		}}
	}

	report := CollectWithOptions(Options{Parallelism: 2, Devel: true})
	if len(report.Entries) != 1 {
		t.Fatalf("expected 1 entry (foo-git only), got %+v", report.Entries)
	}
	if _, ok := gotForeign["bar-git"]; ok {
		t.Errorf("checkDevel received foreign-only bar-git in %v, want only AUR-confirmed packages", gotForeign)
	}
	if _, ok := gotForeign["foo-git"]; !ok {
		t.Errorf("checkDevel did not receive AUR-confirmed foo-git: %v", gotForeign)
	}
	foo := report.Entries[0]
	if foo.Name != "foo-git" || foo.Kind != KindAUR {
		t.Fatalf("entry = %+v, want foo-git KindAUR", foo)
	}
	if !foo.HasAURMeta || !foo.IsDevelUpgrade || foo.DevelCandidateSHA != "bbbbbbb2222222222222222222222222222222" {
		t.Errorf("foo-git entry = %+v, want HasAURMeta/IsDevelUpgrade true with candidate SHA", foo)
	}
	for _, e := range report.Entries {
		if e.Name == "bar-git" {
			t.Errorf("foreign-only bar-git became an entry: %+v", e)
		}
	}
}

func TestCollectWithOptions_DevelSkippedWhenAURCheckFailed(t *testing.T) {
	installTestHooks(t)
	called := false
	getForeignPackages = func() (map[string]string, error) {
		return map[string]string{"foo-git": "1.0"}, nil
	}
	getAURInfoBatch = func(names []string) ([]resolve.AURResult, error) {
		return nil, errors.New("AUR RPC unavailable")
	}
	isNewerVersion = func(current, candidate string) bool { return false }
	checkDevel = func(foreign map[string]string, opts devel.CheckOptions) devel.CheckResult {
		called = true
		return devel.CheckResult{Upgrades: []devel.Upgrade{
			{Name: "foo-git", CurrentSHA: "aaaaaaa1111111111111111111111111111111", CandidateSHA: "bbbbbbb2222222222222222222222222222222"},
		}}
	}

	report := CollectWithOptions(Options{Parallelism: 2, Devel: true})
	if !report.AURCheckFailed {
		t.Error("AURCheckFailed = false, want true when the AUR batch query fails")
	}
	if called {
		t.Error("checkDevel called despite AURCheckFailed; unconfirmed foreign packages must not be promoted")
	}
	for _, e := range report.Entries {
		if e.Name == "foo-git" && e.Kind == KindAUR {
			t.Errorf("foo-git promoted to KindAUR despite failed AUR check: %+v", e)
		}
	}
}

func TestCollectWithOptions_DryRunPassesPersistBaselinesFalse(t *testing.T) {
	installTestHooks(t)
	getForeignPackages = func() (map[string]string, error) {
		return map[string]string{"foo-git": "1.0"}, nil
	}
	getAURInfoBatch = func(names []string) ([]resolve.AURResult, error) {
		return []resolve.AURResult{{Name: "foo-git", Version: "1.0"}}, nil
	}
	isNewerVersion = func(current, candidate string) bool { return false }

	var gotOpts []devel.CheckOptions
	checkDevel = func(foreign map[string]string, opts devel.CheckOptions) devel.CheckResult {
		gotOpts = append(gotOpts, opts)
		return devel.CheckResult{}
	}

	CollectWithOptions(Options{Parallelism: 3, Devel: true, DryRun: true})
	CollectWithOptions(Options{Parallelism: 5, Devel: true, DryRun: false})

	if len(gotOpts) != 2 {
		t.Fatalf("checkDevel called %d times, want 2", len(gotOpts))
	}
	if gotOpts[0].Parallelism != 3 || gotOpts[0].PersistBaselines {
		t.Errorf("dry-run opts = %+v, want Parallelism 3 and PersistBaselines false", gotOpts[0])
	}
	if gotOpts[1].Parallelism != 5 || !gotOpts[1].PersistBaselines {
		t.Errorf("normal opts = %+v, want Parallelism 5 and PersistBaselines true", gotOpts[1])
	}
}

func TestCollectWithOptions_VercmpHasAURMeta(t *testing.T) {
	installTestHooks(t)
	getForeignPackages = func() (map[string]string, error) {
		return map[string]string{"foo": "1.0"}, nil
	}
	getAURInfoBatch = func(names []string) ([]resolve.AURResult, error) {
		return []resolve.AURResult{{Name: "foo", Version: "2.0", Maintainer: "alice"}}, nil
	}
	isNewerVersion = func(current, candidate string) bool { return true }

	report := CollectWithOptions(Options{Parallelism: 2, Devel: false})
	if len(report.Entries) != 1 {
		t.Fatalf("expected 1 entry, got %+v", report.Entries)
	}
	e := report.Entries[0]
	if !e.HasAURMeta {
		t.Errorf("HasAURMeta = false, want true for a vercmp upgrade from AUR RPC data")
	}
	if e.IsDevelUpgrade || e.DevelCandidateSHA != "" {
		t.Errorf("entry = %+v, want no devel-upgrade marking for a plain vercmp upgrade", e)
	}
}

func names(entries []Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name)
	}
	return out
}
