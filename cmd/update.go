package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/aur"
	"github.com/abhigyan-chatterjee/aurora/internal/devel"
	"github.com/abhigyan-chatterjee/aurora/internal/news"
	"github.com/abhigyan-chatterjee/aurora/internal/pacman"
	"github.com/abhigyan-chatterjee/aurora/internal/resolve"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
	"github.com/abhigyan-chatterjee/aurora/internal/updates"

	"github.com/spf13/cobra"
)

var (
	updateDryRunFlag bool
	updateDiffFlag   bool
	updateNoDepsFlag bool
	updateNoNewsFlag bool
	updateDevelFlag  bool
)

// Injectable hooks so unit tests can run update() end-to-end without real
// pacman, network, or stdin blocking.
var (
	updateCollectFunc      = updates.CollectWithOptions
	updateCheckNewsFunc    = news.CheckUnread
	updateWriteNewsFunc    = news.WriteLastSeen
	updateSystemUpdateFunc = pacman.SystemUpdate
	updateInstallAURFunc   = aur.InstallAUR
	updateFindPacnewFunc   = pacman.FindPacnewFiles
	updateRecordDevelFunc  = devel.RecordInstalled
	updateNowFunc          = time.Now
	updateStdin            io.Reader
)

func update(cmd *cobra.Command, args []string) error {
	in := updateStdin
	if in == nil {
		in = os.Stdin
	}
	reader := bufio.NewReader(in)

	checkNews := appConfig.CheckNews && !updateNoNewsFlag
	checkDevel := updateDevelFlag || appConfig.Devel
	now := updateNowFunc()

	ui.Outln("Checking for updates...")

	var report updates.Report
	var unreadNews []news.Item
	var latestNews time.Time
	var newsErr error

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		report = updateCollectFunc(updates.Options{
			Parallelism: appConfig.Parallelism,
			Devel:       checkDevel,
		})
	}()
	if checkNews {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unreadNews, latestNews, newsErr = updateCheckNewsFunc(now)
		}()
	}
	wg.Wait()

	for _, w := range report.Warnings {
		ui.Warn("%v", w)
	}
	if checkNews && newsErr != nil {
		ui.Warn("could not check Arch Linux news: %v", newsErr)
	}
	if len(report.DevelBaselines) > 0 {
		ui.Out("Note: recorded initial git baseline for %s (future --devel runs will check for new commits).\n", strings.Join(report.DevelBaselines, ", "))
	}

	repoEntries := report.Repositories()
	aurEntries := report.AUR()

	// Resolve AUR build order before showing the plan so the order the user
	// approves is the order that will run.
	aurPlan := make([]installPlanItem, 0, len(aurEntries))
	for _, e := range aurEntries {
		meta := resolve.AURResult{
			Name:       e.Name,
			Maintainer: e.Maintainer,
			OutOfDate:  e.OutOfDateSince,
		}
		aurPlan = append(aurPlan, installPlanItem{
			Name:    e.Name,
			Source:  resolve.SourceAUR,
			Version: e.Candidate,
			AURMeta: &meta,
		})
	}
	if len(aurPlan) > 0 && !updateNoDepsFlag && appConfig.AURDeps {
		aurPlan = orderAURInstallPlan(aurPlan)
	}

	ui.Preview("\nAurora update plan:\n")
	ui.Preview("  Step 1 - System upgrade: refresh package databases and upgrade repository packages\n")
	if len(repoEntries) > 0 {
		ui.Preview("           %d repository package(s) will be upgraded\n", len(repoEntries))
	}

	switch {
	case len(aurPlan) > 0:
		ui.Preview("  Step 2 - AUR packages to rebuild (%d):\n", len(aurPlan))
		for _, item := range aurPlan {
			label := item.Version
			if item.IsDep {
				label += ", dependency"
			}
			ui.Preview("    - %s (%s)\n", item.Name, label)
			if item.AURMeta != nil {
				for _, w := range aur.CheckHealth(*item.AURMeta, now, false) {
					ui.Preview("      ! %s\n", w.Message)
				}
			}
		}
	case report.AURCheckFailed:
		ui.Preview("  Step 2 - AUR packages: could not check for updates (see the warning above)\n")
	default:
		ui.Preview("  Step 2 - AUR packages: all up to date\n")
	}

	if len(unreadNews) > 0 {
		ui.Preview("\n=== Arch Linux News (%d unread) ===\n", len(unreadNews))
		for _, item := range unreadNews {
			ui.Preview("  [%s] %s\n", item.PubDate.UTC().Format("2006-01-02"), item.Title)
			ui.Preview("    %s\n", item.Link)
		}
	}

	if !report.CheckupdatesAvailable {
		ui.Outln("\nNote: install pacman-contrib to have repository upgrades listed in this plan.")
	}

	if updateDryRunFlag {
		ui.Outln("\nDry run: nothing was upgraded.")
		return nil
	}

	if !ui.ConfirmAction(reader, "\nProceed with update?", yesFlag) {
		ui.Outln("Update cancelled.")
		return nil
	}

	// Snapshot pacnew/pacsave files before the upgrade so files created by
	// this upgrade can be highlighted afterwards.
	beforePacnew, pacnewBeforeErr := updateFindPacnewFunc()

	// The system upgrade runs first so AUR packages are rebuilt against the
	// newest libraries. Building first risks linking against a library the
	// upgrade replaces moments later.
	ui.Outln("\n--- Upgrading System Packages ---")
	if err := updateSystemUpdateFunc(appConfig.InteractivePacman); err != nil {
		ui.Outln("Skipping AUR rebuilds: re-run 'aurora update' once the system upgrade succeeds.")
		return fmt.Errorf("system upgrade failed: %w", err)
	}
	ui.Outln("System upgrade complete.")

	// Only now has the user acted on the news, so it is safe to advance the
	// last-seen marker. WriteLastSeen(time.Time{}) defaults to now.
	if checkNews && newsErr == nil {
		if err := updateWriteNewsFunc(latestNews); err != nil {
			ui.Warn("could not write last-seen news state: %v", err)
		}
	}

	afterPacnew, pacnewAfterErr := updateFindPacnewFunc()
	if pacnewAfterErr != nil {
		ui.Warn("could not check for .pacnew/.pacsave files: %v", pacnewAfterErr)
	} else if len(afterPacnew) > 0 {
		var newlyCreated []string
		if pacnewBeforeErr == nil {
			newlyCreated = pacman.DiffNewPacnewFiles(beforePacnew, afterPacnew)
		}
		newSet := make(map[string]struct{}, len(newlyCreated))
		for _, p := range newlyCreated {
			newSet[p] = struct{}{}
		}
		ui.Out("\n%d .pacnew/.pacsave file(s) need review:\n", len(afterPacnew))
		for _, p := range afterPacnew {
			if _, isNew := newSet[p]; isNew {
				ui.Out("  [new] %s\n", p)
			} else {
				ui.Out("  %s\n", p)
			}
		}
		ui.Out("Review them with 'pacdiff' or diff against the active config.\n")
	}

	if len(aurPlan) == 0 {
		return nil
	}

	ui.Outln("\n--- Upgrading AUR Packages ---")
	var buildErrs []error
	for _, item := range aurPlan {
		ui.Out("\nUpdating %s...\n", item.Name)
		err := updateInstallAURFunc(item.Name, aur.BuildOptions{
			Diff: updateDiffFlag || appConfig.PKGBUILDDiff,
		})
		if err != nil {
			buildErrs = append(buildErrs, fmt.Errorf("updating %s: %w", item.Name, err))
			continue
		}
		if devel.IsDevelPackage(item.Name) {
			if derr := updateRecordDevelFunc(item.Name); derr != nil {
				ui.Warn("could not record -git revision for %s: %v", item.Name, derr)
			}
		}
	}
	return errors.Join(buildErrs...)
}

var updateCmd = &cobra.Command{
	Use:     "update",
	Aliases: []string{"upgrade"},
	Short:   "Checks for updates and performs a full system upgrade",
	Long: `Checks the AUR and the configured repositories for upgrades, then performs a
full system upgrade with 'sudo pacman -Syu'.

The system upgrade runs FIRST, then outdated AUR packages are rebuilt, so AUR
builds link against the newest system libraries (paru-style behaviour).

Examples:
  aurora update              # upgrade everything
  aurora update --dry-run    # show the plan and stop
  aurora update --diff       # show PKGBUILD changes before each AUR rebuild
  aurora update --no-news    # skip checking Arch Linux news before upgrading
  aurora update --devel      # also check upstream git commits for -git packages`,
	RunE: update,
}

func init() {
	updateCmd.Flags().BoolVar(&updateDryRunFlag, "dry-run", false, "show the update plan without changing anything")
	updateCmd.Flags().BoolVar(&updateDiffFlag, "diff", false, "show PKGBUILD changes before each AUR rebuild")
	updateCmd.Flags().BoolVar(&updateNoDepsFlag, "no-deps", false, "do not resolve or reorder AUR dependencies")
	updateCmd.Flags().BoolVar(&updateNoNewsFlag, "no-news", false, "skip checking Arch Linux news before upgrading")
	updateCmd.Flags().BoolVar(&updateDevelFlag, "devel", false, "also check upstream git commits for installed -git AUR packages")
	rootCmd.AddCommand(updateCmd)
}
