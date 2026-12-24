package cmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/aur"
	"github.com/abhigyan-chatterjee/aurora/internal/resolve"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
	"github.com/abhigyan-chatterjee/aurora/internal/updates"
	"github.com/spf13/cobra"
)

// silentExitError asks Execute to exit with a specific status without printing
// an error. It carries meaning: "there is work to do", not "something broke".
type silentExitError struct {
	code int
}

func (e *silentExitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// ExitCode lets Execute unwrap the intended status.
func (e *silentExitError) ExitCode() int { return e.code }

var (
	outdatedAUROnlyFlag bool
	outdatedReposFlag   bool
	outdatedDevelFlag   bool
	outdatedCollectFunc = updates.CollectWithOptions
	outdatedNowFunc     = time.Now
)

type outdatedEntryJSON struct {
	listEntryJSON
	Maintainer     string `json:"maintainer,omitempty"`
	Orphaned       bool   `json:"orphaned,omitempty"`
	OutOfDate      bool   `json:"out_of_date,omitempty"`
	OutOfDateSince int64  `json:"out_of_date_since,omitempty"`
}

func outdated(cmd *cobra.Command, args []string) error {
	checkDevel := appConfig.Devel
	if cmd != nil && flagChanged(cmd, "devel") {
		checkDevel = outdatedDevelFlag
	} else if cmd == nil && outdatedDevelFlag {
		checkDevel = true
	}
	if outdatedReposFlag {
		checkDevel = false
	}

	report := outdatedCollectFunc(updates.Options{
		Parallelism: appConfig.Parallelism,
		Devel:       checkDevel,
	})
	for _, w := range report.Warnings {
		ui.Warn("%v", w)
	}
	if len(report.DevelBaselines) > 0 && !jsonFlag && !conciseFlag {
		ui.Out("Note: recorded initial git baseline for %s (future --devel runs will check for new commits).\n", strings.Join(report.DevelBaselines, ", "))
	}

	entries := report.Entries
	switch {
	case outdatedAUROnlyFlag:
		entries = report.AUR()
	case outdatedReposFlag:
		entries = report.Repositories()
	}

	if jsonFlag {
		list := make([]outdatedEntryJSON, 0, len(entries))
		for _, e := range entries {
			list = append(list, outdatedEntryJSON{
				listEntryJSON: listEntryJSON{
					Name:    e.Name,
					Version: e.Current,
					Source:  e.SourceLabel(),
					Detail:  e.Candidate,
				},
				Maintainer:     e.Maintainer,
				Orphaned:       e.Kind == updates.KindAUR && e.HasAURMeta && strings.TrimSpace(e.Maintainer) == "",
				OutOfDate:      e.OutOfDate,
				OutOfDateSince: e.OutOfDateSince,
			})
		}
		payload := struct {
			Updates               []outdatedEntryJSON `json:"updates"`
			Count                 int                 `json:"count"`
			AURCheckFailed        bool                `json:"aur_check_failed"`
			CheckupdatesAvailable bool                `json:"checkupdates_available"`
		}{
			Updates:               list,
			Count:                 len(entries),
			AURCheckFailed:        report.AURCheckFailed,
			CheckupdatesAvailable: report.CheckupdatesAvailable,
		}
		if err := ui.EmitJSON(payload); err != nil {
			return err
		}
		if len(entries) > 0 {
			return &silentExitError{code: 1}
		}
		return nil
	}

	if len(entries) == 0 {
		if report.AURCheckFailed {
			ui.Outln("No repository updates found, but the AUR could not be checked.")
			return fmt.Errorf("AUR update check failed")
		}
		ui.Outln("Everything is up to date.")
		return nil
	}

	ui.Out("\n%d update(s) available:\n", len(entries))
	for _, e := range entries {
		var note string
		if e.Kind == updates.KindAUR && e.HasAURMeta {
			// Surface the same health metadata the JSON output carries:
			// orphaned status and the out-of-date date with relative age.
			warnings := aur.CheckHealth(resolve.AURResult{
				Name:       e.Name,
				Maintainer: e.Maintainer,
				OutOfDate:  e.OutOfDateSince,
			}, outdatedNowFunc(), false)
			if len(warnings) > 0 {
				msgs := make([]string, 0, len(warnings))
				for _, w := range warnings {
					msgs = append(msgs, w.Message)
				}
				note = " (" + strings.Join(msgs, "; ") + ")"
			}
		} else if e.OutOfDate {
			note = " (flagged out of date)"
		}
		ui.Out("  %-30s %-18s -> %-18s [%s]%s\n", e.Name, e.Current, e.Candidate, e.SourceLabel(), note)
	}
	ui.Outln("\nRun 'aurora update' to apply them, or 'aurora update --dry-run' to preview.")

	return &silentExitError{code: 1}
}

var outdatedCmd = &cobra.Command{
	Use:   "outdated",
	Short: "List available updates without changing anything (read-only)",
	Long: `Outdated checks the AUR and the configured repositories for upgrades and prints
them. It changes nothing, needs no sudo, and exits 1 when updates are available so
it can be used from scripts and cron.

With --devel (or devel = true in the config), outdated also checks upstream git
commits for installed -git AUR packages. The first time a -git package is seen
on a --devel run, its current upstream commit is recorded as a baseline in
devel.json and no upgrade is reported for it on that first run; future runs
report an update only when upstream HEAD has moved past the recorded baseline.

Examples:
  aurora outdated
  aurora outdated --aur
  aurora outdated --devel
  aurora outdated --json`,
	RunE: outdated,
}

func init() {
	outdatedCmd.Flags().BoolVar(&outdatedAUROnlyFlag, "aur", false, "only report AUR packages")
	outdatedCmd.Flags().BoolVar(&outdatedReposFlag, "repos", false, "only report repository packages")
	outdatedCmd.Flags().BoolVar(&outdatedDevelFlag, "devel", false, "also check upstream git commits for installed -git AUR packages")
	rootCmd.AddCommand(outdatedCmd)
}
