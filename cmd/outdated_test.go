package cmd

import (
	"strings"
	"testing"

	"github.com/abhigyan-chatterjee/aurora/internal/config"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
	"github.com/abhigyan-chatterjee/aurora/internal/updates"
)

type outdatedRig struct {
	gotOpts updates.Options
	calls   int
}

func setupOutdatedRig(t *testing.T, report updates.Report) *outdatedRig {
	t.Helper()
	rig := &outdatedRig{}
	origCollect := outdatedCollectFunc
	origCfg := appConfig
	origFlags := struct{ aur, repos, devel, json bool }{
		outdatedAUROnlyFlag, outdatedReposFlag, outdatedDevelFlag, jsonFlag,
	}
	origQuiet, origJSONMode := ui.Quiet, ui.JSONMode
	t.Cleanup(func() {
		outdatedCollectFunc = origCollect
		appConfig = origCfg
		outdatedAUROnlyFlag, outdatedReposFlag, outdatedDevelFlag, jsonFlag =
			origFlags.aur, origFlags.repos, origFlags.devel, origFlags.json
		ui.Quiet, ui.JSONMode = origQuiet, origJSONMode
	})
	outdatedAUROnlyFlag = false
	outdatedReposFlag = false
	outdatedDevelFlag = false
	jsonFlag = false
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
	outdatedDevelFlag = true
	var err error
	captureStdout(func() { err = outdated(outdatedCmd, nil) })
	_ = err
	if !rig.gotOpts.Devel {
		t.Errorf("--devel must pass Devel:true, got %+v", rig.gotOpts)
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
