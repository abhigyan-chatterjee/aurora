// Package updates answers one question for the whole program: what can be
// upgraded right now.
//
// `aurora outdated`, `aurora list --upgradable` and `aurora update` all need the
// same answer. Before this package existed each command had its own copy of the
// version-check loop, which is how the third-party repository mislabelling and
// the unbounded vercmp process storm ended up duplicated too.
package updates

import (
	"sort"

	"github.com/abhigyan-chatterjee/aurora/internal/aur"
	"github.com/abhigyan-chatterjee/aurora/internal/devel"
	"github.com/abhigyan-chatterjee/aurora/internal/pacman"
	"github.com/abhigyan-chatterjee/aurora/internal/resolve"
	"github.com/abhigyan-chatterjee/aurora/internal/run"
)

// Injectable hooks so unit tests can exercise collection without real
// pacman, vercmp, or network access.
var (
	getForeignPackages = pacman.GetForeignPackages
	getAURInfoBatch    = aur.GetAURInfoBatch
	isNewerVersion     = pacman.IsNewerVersion
	checkDevel         = devel.CheckWithOptions
	checkUpdates       = pacman.CheckUpdates
	repoMap            = pacman.RepoMap
)

// Kind describes where an upgrade would come from.
type Kind int

const (
	// KindOfficial is a package from a repository maintained by Arch.
	KindOfficial Kind = iota
	// KindThirdParty is a package from a repository the machine subscribes to
	// that Arch does not maintain, such as chaotic-aur.
	KindThirdParty
	// KindAUR is a package that no sync database provides.
	KindAUR
)

// Label returns a short human label for the kind.
func (k Kind) Label() string {
	switch k {
	case KindOfficial:
		return "official"
	case KindThirdParty:
		return "third-party"
	case KindAUR:
		return "AUR"
	}
	return "unknown"
}

// Entry is one package with an available upgrade.
type Entry struct {
	Name      string `json:"name"`
	Current   string `json:"current_version"`
	Candidate string `json:"new_version"`
	Repo      string `json:"repo,omitempty"`
	Kind      Kind   `json:"-"`
	// HasAURMeta is true only when the AUR RPC returned a result for this
	// package (a vercmp upgrade, or a -git upgrade found on the AUR).
	HasAURMeta bool `json:"-"`
	// IsDevelUpgrade marks an upgrade detected from an upstream git SHA
	// change rather than a version-string change.
	IsDevelUpgrade bool `json:"-"`
	// DevelCandidateSHA is the pre-build upstream SHA observed for a devel
	// upgrade, for recording after a successful build.
	DevelCandidateSHA string `json:"-"`
	// OutOfDate marks an AUR package its maintainer flagged as stale.
	OutOfDate bool `json:"out_of_date,omitempty"`
	// Maintainer is the AUR maintainer, or empty when unknown/orphaned.
	Maintainer string `json:"maintainer,omitempty"`
	// OutOfDateSince is the Unix timestamp when the package was flagged
	// out-of-date on the AUR, or 0 when current.
	OutOfDateSince int64 `json:"out_of_date_since,omitempty"`
}

// SourceLabel is the label shown in listings.
func (e Entry) SourceLabel() string {
	if e.Kind == KindAUR {
		return "AUR"
	}
	if e.Repo != "" {
		return e.Repo
	}
	return e.Kind.Label()
}

// Report is the result of one check across both sources.
type Report struct {
	Entries []Entry

	// CheckupdatesAvailable is false when pacman-contrib is not installed, in
	// which case repository upgrades cannot be checked at all.
	CheckupdatesAvailable bool
	// AURCheckFailed records that the AUR could not be queried, so an empty
	// AUR list means "unknown" rather than "up to date".
	AURCheckFailed bool

	// DevelBaselines lists -git packages baselined on a first --devel run.
	DevelBaselines []string

	Warnings []error
}

// Options controls a collection run.
type Options struct {
	Parallelism int
	Devel       bool
	// DryRun suppresses persisting first-time devel baselines.
	DryRun bool
}

// AUR returns only the AUR entries, in build order-friendly alphabetical form.
func (r Report) AUR() []Entry { return r.filter(KindAUR) }

// Repositories returns official and third-party entries.
func (r Report) Repositories() []Entry {
	out := r.filter(KindOfficial)
	return append(out, r.filter(KindThirdParty)...)
}

func (r Report) filter(kind Kind) []Entry {
	var out []Entry
	for _, e := range r.Entries {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// Collect checks both sources. It never returns an error: a failed source is
// reported in Warnings plus the matching flag, because a partial answer is
// still useful and the caller decides how loud to be.
func Collect(parallelism int) Report {
	return CollectWithOptions(Options{Parallelism: parallelism, Devel: false})
}

// CollectWithOptions checks both sources, optionally including upstream git
// commits for installed -git AUR packages.
func CollectWithOptions(opts Options) Report {
	var report Report
	parallelism := opts.Parallelism
	if parallelism < 1 {
		parallelism = 1
	}

	aurEntries, foreign, aurResults, aurOK := collectAUR(&report, parallelism)
	report.Entries = append(report.Entries, aurEntries...)

	// Devel upgrades are only for confirmed AUR packages. Foreign packages
	// are everything no sync database provides (AUR builds plus local-file
	// installs and third-party builds), so handing the whole foreign map to
	// the devel check would promote a foreign-only -git package that the AUR
	// RPC never returned into a KindAUR upgrade. Filter down to packages the
	// RPC confirmed, and skip the devel check entirely when the AUR query
	// failed (an empty confirmed set then means "unknown", not "up to date").
	if opts.Devel && aurOK && !report.AURCheckFailed && len(foreign) > 0 {
		aurForeign := make(map[string]string)
		for name, ver := range foreign {
			if _, ok := aurResults[name]; ok {
				aurForeign[name] = ver
			}
		}
		if len(aurForeign) > 0 {
			develRes := checkDevel(aurForeign, devel.CheckOptions{Parallelism: parallelism, PersistBaselines: !opts.DryRun})
			report.Warnings = append(report.Warnings, develRes.Warnings...)
			report.DevelBaselines = develRes.Baselines

			seen := make(map[string]struct{}, len(aurEntries))
			for _, e := range aurEntries {
				seen[e.Name] = struct{}{}
			}
			for _, u := range develRes.Upgrades {
				if _, ok := aurResults[u.Name]; !ok {
					// Defensive: never promote an unconfirmed foreign
					// package into KindAUR even if a devel check returns
					// one for a package outside its filtered input.
					continue
				}
				if _, dup := seen[u.Name]; dup {
					continue
				}
				seen[u.Name] = struct{}{}
				entry := Entry{
					Name:              u.Name,
					Current:           "git:" + devel.ShortSHA(u.CurrentSHA),
					Candidate:         "git:" + devel.ShortSHA(u.CandidateSHA),
					Kind:              KindAUR,
					IsDevelUpgrade:    true,
					DevelCandidateSHA: u.CandidateSHA,
				}
				if r, ok := aurResults[u.Name]; ok {
					entry.HasAURMeta = true
					entry.Maintainer = r.Maintainer
					entry.OutOfDate = r.IsOutOfDate()
					entry.OutOfDateSince = r.OutOfDate
				}
				report.Entries = append(report.Entries, entry)
			}
		}
	}

	report.Entries = append(report.Entries, collectRepositories(&report)...)

	sort.SliceStable(report.Entries, func(i, j int) bool {
		if report.Entries[i].Kind != report.Entries[j].Kind {
			return report.Entries[i].Kind < report.Entries[j].Kind
		}
		return report.Entries[i].Name < report.Entries[j].Name
	})

	return report
}

func collectAUR(report *Report, parallelism int) ([]Entry, map[string]string, map[string]resolve.AURResult, bool) {
	foreign, err := getForeignPackages()
	if err != nil {
		report.AURCheckFailed = true
		report.Warnings = append(report.Warnings, err)
		return nil, nil, nil, false
	}
	if len(foreign) == 0 {
		return nil, foreign, nil, true
	}

	names := make([]string, 0, len(foreign))
	for name := range foreign {
		names = append(names, name)
	}
	sort.Strings(names)

	results, err := getAURInfoBatch(names)
	if err != nil {
		report.AURCheckFailed = true
		report.Warnings = append(report.Warnings, err)
	}
	aurResults := make(map[string]resolve.AURResult, len(results))
	for _, r := range results {
		aurResults[r.Name] = r
	}
	if len(results) == 0 {
		return nil, foreign, aurResults, true
	}

	// One vercmp per package, bounded. A goroutine per package spawned a
	// process per package, which is a fork storm on a large foreign set.
	newer := make([]bool, len(results))
	_ = run.Parallel(len(results), parallelism, func(i int) error {
		newer[i] = isNewerVersion(foreign[results[i].Name], results[i].Version)
		return nil
	})

	out := make([]Entry, 0, len(results))
	for i, r := range results {
		if !newer[i] {
			continue
		}
		out = append(out, Entry{
			Name:           r.Name,
			Current:        foreign[r.Name],
			Candidate:      r.Version,
			Kind:           KindAUR,
			HasAURMeta:     true,
			OutOfDate:      r.IsOutOfDate(),
			Maintainer:     r.Maintainer,
			OutOfDateSince: r.OutOfDate,
		})
	}
	return out, foreign, aurResults, true
}

func collectRepositories(report *Report) []Entry {
	available, hasCheckupdates, err := checkUpdates()
	if err != nil {
		report.Warnings = append(report.Warnings, err)
	}
	report.CheckupdatesAvailable = hasCheckupdates
	if len(available) == 0 {
		return nil
	}

	// Attribution comes from one `pacman -Sl` call rather than a probe per
	// package, and it names third-party repositories instead of calling
	// everything outside the AUR "official".
	repos, err := repoMap()
	if err != nil {
		report.Warnings = append(report.Warnings, err)
	}

	out := make([]Entry, 0, len(available))
	for name, pair := range available {
		repo := repos[name]
		kind := KindOfficial
		if repo != "" && !pacman.IsOfficialRepo(repo) {
			kind = KindThirdParty
		}
		out = append(out, Entry{
			Name:      name,
			Current:   pair[0],
			Candidate: pair[1],
			Repo:      repo,
			Kind:      kind,
		})
	}
	return out
}

// ResolveAURNames is a small helper for callers that only need names.
func ResolveAURNames(entries []Entry) []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	return names
}

// compile-time assertion that the report shape stays compatible with
// resolve.AURResult usage elsewhere.
var _ = resolve.AURResult{}
