package cmd

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/config"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
	"github.com/abhigyan-chatterjee/aurora/internal/updates"
)

type outdatedRig struct {
	gotOpts updates.Options
	calls   int
}

// outdatedTestNow is the deterministic "now" for outdated text rendering:
// health warnings format the out-of-date age relative to it.
var outdatedTestNow = time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)

func setupOutdatedRig(t *testing.T, report updates.Report) *outdatedRig {
	t.Helper()
	rig := &outdatedRig{}
	origCollect := outdatedCollectFunc
	origNow := outdatedNowFunc
	origCfg := appConfig
	origFlags := struct{ aur, repos, devel, json, concise bool }{
		outdatedAUROnlyFlag, outdatedReposFlag, outdatedDevelFlag, jsonFlag, conciseFlag,
	}
	origDevelChanged := outdatedCmd.Flags().Lookup("devel").Changed
	origQuiet, origJSONMode := ui.Quiet, ui.JSONMode
	t.Cleanup(func() {
		outdatedCollectFunc = origCollect
		outdatedNowFunc = origNow
		appConfig = origCfg
		outdatedAUROnlyFlag, outdatedReposFlag, outdatedDevelFlag, jsonFlag, conciseFlag =
			origFlags.aur, origFlags.repos, origFlags.devel, origFlags.json, origFlags.concise
		outdatedCmd.Flags().Lookup("devel").Changed = origDevelChanged
		ui.Quiet, ui.JSONMode = origQuiet, origJSONMode
	})
	outdatedNowFunc = func() time.Time { return outdatedTestNow }
	outdatedAUROnlyFlag = false
	outdatedReposFlag = false
	outdatedDevelFlag = false
	outdatedCmd.Flags().Lookup("devel").Changed = false
	jsonFlag = false
	conciseFlag = false
	ui.Quiet = false
	ui.JSONMode = false
	appConfig = config.Default()
	appConfig.Parallelism = 4
	outdatedCollectFunc = func(opts updates.Options) updates.Report {
		rig.calls++
		rig.gotOpts = opts
		return report
	}
	return rig
}

func gitReport() updates.Report {
	return updates.Report{
		CheckupdatesAvailable: true,
		DevelBaselines:        []string{"bar-git"},
		Entries: []updates.Entry{{
			Name: "foo-git", Current: "git:aaaaaaa", Candidate: "git:bbbbbbb", Kind: updates.KindAUR,
			Maintainer: "alice",
		}},
	}
}

func TestOutdated_DevelFlagExists(t *testing.T) {
	f := outdatedCmd.Flags().Lookup("devel")
	if f == nil {
		t.Fatalf("expected --devel flag on outdated")
	}
	if !strings.Contains(f.Usage, "git") {
		t.Errorf("devel flag usage should mention git, got %q", f.Usage)
	}
	out := captureStdout(func() { _ = outdatedCmd.Help() })
	if !strings.Contains(out, "aurora outdated --devel") {
		t.Errorf("expected --devel example in long help, got: %s", out)
	}
}

func TestOutdated_DevelFlagWiring(t *testing.T) {
	rig := setupOutdatedRig(t, gitReport())
	if err := outdatedCmd.Flags().Set("devel", "true"); err != nil {
		t.Fatalf("setting --devel flag: %v", err)
	}
	var err error
	captureStdout(func() { err = outdated(outdatedCmd, nil) })
	_ = err
	if !rig.gotOpts.Devel {
		t.Errorf("--devel must pass Devel:true, got %+v", rig.gotOpts)
	}
}

func TestOutdated_DevelFalseOverridesConfig(t *testing.T) {
	rig := setupOutdatedRig(t, gitReport())
	appConfig.Devel = true
	if err := outdatedCmd.Flags().Set("devel", "false"); err != nil {
		t.Fatalf("setting --devel=false flag: %v", err)
	}
	var err error
	captureStdout(func() { err = outdated(outdatedCmd, nil) })
	_ = err
	if rig.gotOpts.Devel {
		t.Errorf("--devel=false must override appConfig.Devel=true, got %+v", rig.gotOpts)
	}
}

func TestOutdated_ReposFlagSkipsDevel(t *testing.T) {
	rig := setupOutdatedRig(t, gitReport())
	appConfig.Devel = true
	outdatedReposFlag = true
	var err error
	captureStdout(func() { err = outdated(outdatedCmd, nil) })
	_ = err
	if rig.gotOpts.Devel {
		t.Errorf("--repos must pass Devel:false so devel.json is untouched, got %+v", rig.gotOpts)
	}
}

func TestOutdated_DevelConfigWiring(t *testing.T) {
	rig := setupOutdatedRig(t, gitReport())
	appConfig.Devel = true
	var err error
	captureStdout(func() { err = outdated(outdatedCmd, nil) })
	_ = err
	if !rig.gotOpts.Devel {
		t.Errorf("appConfig.Devel=true must pass Devel:true, got %+v", rig.gotOpts)
	}
}

func TestOutdated_TextWithGitEntry(t *testing.T) {
	setupOutdatedRig(t, gitReport())
	var err error
	out := captureStdout(func() { err = outdated(outdatedCmd, nil) })
	if err == nil {
		t.Fatalf("expected silentExitError (code 1) when updates exist")
	}
	if !strings.Contains(out, "foo-git") || !strings.Contains(out, "git:aaaaaaa") || !strings.Contains(out, "git:bbbbbbb") {
		t.Errorf("expected -git entry in text output, got: %s", out)
	}
	if !strings.Contains(out, "bar-git") {
		t.Errorf("expected devel baseline note in text output, got: %s", out)
	}
}

func TestOutdated_JSONWithGitEntry(t *testing.T) {
	setupOutdatedRig(t, gitReport())
	jsonFlag = true
	var err error
	out := captureStdout(func() { err = outdated(outdatedCmd, nil) })
	_ = err
	if !strings.Contains(out, "foo-git") || !strings.Contains(out, "git:aaaaaaa") || !strings.Contains(out, "git:bbbbbbb") {
		t.Errorf("expected -git entry in JSON output, got: %s", out)
	}
	if strings.Contains(out, "recorded initial git baseline") {
		t.Errorf("baseline note must not appear in JSON output, got: %s", out)
	}
}

func TestOutdated_JSONHealthMetadata(t *testing.T) {
	report := updates.Report{
		CheckupdatesAvailable: true,
		Entries: []updates.Entry{
			{
				Name: "orphan-aur", Current: "1.0", Candidate: "2.0", Kind: updates.KindAUR,
				HasAURMeta: true, Maintainer: "", OutOfDate: true, OutOfDateSince: 1700000000,
			},
			{
				Name: "healthy-aur", Current: "1.0", Candidate: "1.1", Kind: updates.KindAUR,
				HasAURMeta: true, Maintainer: "alice",
			},
			{
				Name: "local-git", Current: "git:aaaaaaa", Candidate: "git:bbbbbbb", Kind: updates.KindAUR,
				HasAURMeta: false, Maintainer: "",
			},
		},
	}
	setupOutdatedRig(t, report)
	jsonFlag = true
	var err error
	out := captureStdout(func() { err = outdated(outdatedCmd, nil) })
	_ = err

	var payload struct {
		Updates []outdatedEntryJSON `json:"updates"`
	}
	if jerr := json.Unmarshal([]byte(out), &payload); jerr != nil {
		t.Fatalf("invalid JSON %q: %v", out, jerr)
	}
	if len(payload.Updates) != 3 {
		t.Fatalf("got %d updates, want 3", len(payload.Updates))
	}
	byName := make(map[string]outdatedEntryJSON, 3)
	for _, u := range payload.Updates {
		byName[u.Name] = u
	}

	orphan := byName["orphan-aur"]
	if !orphan.Orphaned || !orphan.OutOfDate || orphan.OutOfDateSince != 1700000000 {
		t.Errorf("orphan-aur metadata = %+v, want orphaned=true out_of_date=true since=1700000000", orphan)
	}
	healthy := byName["healthy-aur"]
	if healthy.Orphaned || healthy.Maintainer != "alice" || healthy.OutOfDate {
		t.Errorf("healthy-aur metadata = %+v, want orphaned=false maintainer=alice out_of_date=false", healthy)
	}
	local := byName["local-git"]
	if local.Orphaned {
		t.Errorf("local-git with HasAURMeta=false must not be marked orphaned, got %+v", local)
	}
}

func TestOutdated_ConciseSuppressesBaselineNote(t *testing.T) {
	setupOutdatedRig(t, gitReport())
	conciseFlag = true
	var err error
	out := captureStdout(func() { err = outdated(outdatedCmd, nil) })
	_ = err
	if strings.Contains(out, "recorded initial git baseline") {
		t.Errorf("--concise must suppress baseline note, got: %s", out)
	}
}

func TestOutdated_LongMentionsDevelBaselines(t *testing.T) {
	out := captureStdout(func() { _ = outdatedCmd.Help() })
	for _, want := range []string{"devel.json", "baseline"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in long help, got: %s", want, out)
		}
	}
}

func TestOutdated_TextHealthWarnings(t *testing.T) {
	t.Run("orphaned and out-of-date with month age", func(t *testing.T) {
		report := updates.Report{
			CheckupdatesAvailable: true,
			Entries: []updates.Entry{{
				Name: "orphan-aur", Current: "1.0", Candidate: "2.0", Kind: updates.KindAUR,
				HasAURMeta: true, Maintainer: "", OutOfDate: true,
				OutOfDateSince: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC).Unix(),
			}},
		}
		setupOutdatedRig(t, report)
		var err error
		out := captureStdout(func() { err = outdated(outdatedCmd, nil) })
		if err == nil {
			t.Fatal("expected silentExitError (code 1) when updates exist")
		}
		if !strings.Contains(out, "no maintainer (orphaned)") {
			t.Errorf("expected orphaned health label in text output, got: %s", out)
		}
		// 2025-12-01 is 45 days before the fixed now (2026-01-15): 1 month ago.
		if !strings.Contains(out, "flagged out-of-date since 2025-12-01 (1 month ago)") {
			t.Errorf("expected out-of-date date/age in text output, got: %s", out)
		}
	})
	t.Run("out-of-date with day age", func(t *testing.T) {
		report := updates.Report{
			CheckupdatesAvailable: true,
			Entries: []updates.Entry{{
				Name: "stale-aur", Current: "1.0", Candidate: "1.1", Kind: updates.KindAUR,
				HasAURMeta: true, Maintainer: "alice", OutOfDate: true,
				OutOfDateSince: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC).Unix(),
			}},
		}
		setupOutdatedRig(t, report)
		var err error
		out := captureStdout(func() { err = outdated(outdatedCmd, nil) })
		_ = err
		if !strings.Contains(out, "flagged out-of-date since 2026-01-05 (10 days ago)") {
			t.Errorf("expected out-of-date date/day-age in text output, got: %s", out)
		}
		if strings.Contains(out, "orphaned") {
			t.Errorf("maintained package must not be labelled orphaned, got: %s", out)
		}
	})
	t.Run("no AUR metadata falls back to plain label", func(t *testing.T) {
		report := updates.Report{
			CheckupdatesAvailable: true,
			Entries: []updates.Entry{{
				Name: "local-git", Current: "git:aaaaaaa", Candidate: "git:bbbbbbb", Kind: updates.KindAUR,
				HasAURMeta: false, Maintainer: "", OutOfDate: true,
				OutOfDateSince: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC).Unix(),
			}},
		}
		setupOutdatedRig(t, report)
		var err error
		out := captureStdout(func() { err = outdated(outdatedCmd, nil) })
		_ = err
		if !strings.Contains(out, "(flagged out of date)") {
			t.Errorf("expected plain fallback label, got: %s", out)
		}
		if strings.Contains(out, "flagged out-of-date since") || strings.Contains(out, "orphaned") {
			t.Errorf("entry without AUR metadata must not get health labels, got: %s", out)
		}
	})
}
