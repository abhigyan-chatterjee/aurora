package cmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/aur"
	"github.com/abhigyan-chatterjee/aurora/internal/config"
	"github.com/abhigyan-chatterjee/aurora/internal/news"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
	"github.com/abhigyan-chatterjee/aurora/internal/updates"
)

func captureBoth(f func()) (string, string) {
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, _ := os.Pipe()
	rErr, wErr, _ := os.Pipe()
	os.Stdout = wOut
	os.Stderr = wErr
	f()
	wOut.Close()
	wErr.Close()
	os.Stdout = oldOut
	os.Stderr = oldErr
	var bufOut, bufErr bytes.Buffer
	_, _ = io.Copy(&bufOut, rOut)
	_, _ = io.Copy(&bufErr, rErr)
	return bufOut.String(), bufErr.String()
}

type updateRig struct {
	gotOpts      updates.Options
	collectCalls int

	newsItems  []news.Item
	newsLatest time.Time
	newsErr    error
	newsCalled bool
	newsNow    time.Time

	writeCalled bool
	writeArg    time.Time
	writeNow    time.Time
	writeErr    error

	systemCalled bool
	systemErr    error

	pacnewBefore    []string
	pacnewBeforeErr error
	pacnewAfter     []string
	pacnewAfterErr  error
	pacnewCalls     int

	installNames    []string
	installOpts     []aur.BuildOptions
	recordNames     []string
	recordFallbacks []string
	events          []string

	buildDateFn    func(string) (string, error)
	buildDateCalls int
}

var fixedNow = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

func setupUpdateRig(t *testing.T, report updates.Report) *updateRig {
	t.Helper()
	rig := &updateRig{}
	orig := struct {
		collect    func(updates.Options) updates.Report
		checkNews  func(time.Time) ([]news.Item, time.Time, error)
		writeNews  func(time.Time, time.Time) error
		system     func(bool) error
		install    func(string, aur.BuildOptions) error
		findPacnew func() ([]string, error)
		record     func(string, string) error
		buildDate  func(string) (string, error)
		now        func() time.Time
		stdin      io.Reader
	}{
		collect: updateCollectFunc, checkNews: updateCheckNewsFunc, writeNews: updateWriteNewsFunc,
		system: updateSystemUpdateFunc, install: updateInstallAURFunc, findPacnew: updateFindPacnewFunc,
		record: updateRecordDevelFunc, buildDate: updateBuildDateFunc, now: updateNowFunc, stdin: updateStdin,
	}
	origCfg := appConfig
	origFlags := struct{ dry, diff, noDeps, noNews, devel, yes, concise bool }{
		updateDryRunFlag, updateDiffFlag, updateNoDepsFlag, updateNoNewsFlag, updateDevelFlag, yesFlag, conciseFlag,
	}
	origDevelChanged := updateCmd.Flags().Lookup("devel").Changed
	origQuiet, origJSON := ui.Quiet, ui.JSONMode
	t.Cleanup(func() {
		updateCollectFunc = orig.collect
		updateCheckNewsFunc = orig.checkNews
		updateWriteNewsFunc = orig.writeNews
		updateSystemUpdateFunc = orig.system
		updateInstallAURFunc = orig.install
		updateFindPacnewFunc = orig.findPacnew
		updateRecordDevelFunc = orig.record
		updateBuildDateFunc = orig.buildDate
		updateNowFunc = orig.now
		updateStdin = orig.stdin
		appConfig = origCfg
		updateDryRunFlag, updateDiffFlag, updateNoDepsFlag, updateNoNewsFlag, updateDevelFlag, yesFlag, conciseFlag =
			origFlags.dry, origFlags.diff, origFlags.noDeps, origFlags.noNews, origFlags.devel, origFlags.yes, origFlags.concise
		updateCmd.Flags().Lookup("devel").Changed = origDevelChanged
		ui.Quiet, ui.JSONMode = origQuiet, origJSON
	})

	updateDryRunFlag = false
	updateDiffFlag = false
	updateNoDepsFlag = true
	updateNoNewsFlag = false
	updateDevelFlag = false
	updateCmd.Flags().Lookup("devel").Changed = false
	yesFlag = false
	conciseFlag = false
	ui.Quiet = false
	ui.JSONMode = false
	appConfig = config.Default()
	appConfig.AURDeps = false
	appConfig.Parallelism = 4
	updateNowFunc = func() time.Time { return fixedNow }
	updateStdin = strings.NewReader("y\n")

	updateCollectFunc = func(opts updates.Options) updates.Report {
		rig.collectCalls++
		rig.gotOpts = opts
		return report
	}
	updateCheckNewsFunc = func(now time.Time) ([]news.Item, time.Time, error) {
		rig.newsCalled = true
		rig.newsNow = now
		return rig.newsItems, rig.newsLatest, rig.newsErr
	}
	updateWriteNewsFunc = func(tt, now time.Time) error {
		rig.writeCalled = true
		rig.writeArg = tt
		rig.writeNow = now
		return rig.writeErr
	}
	updateSystemUpdateFunc = func(interactive bool) error {
		rig.systemCalled = true
		rig.events = append(rig.events, "system")
		return rig.systemErr
	}
	updateInstallAURFunc = func(name string, opts aur.BuildOptions) error {
		rig.installNames = append(rig.installNames, name)
		rig.installOpts = append(rig.installOpts, opts)
		rig.events = append(rig.events, "aur:"+name)
		return nil
	}
	updateFindPacnewFunc = func() ([]string, error) {
		rig.pacnewCalls++
		if rig.pacnewCalls == 1 {
			rig.events = append(rig.events, "pacnew:before")
			return rig.pacnewBefore, rig.pacnewBeforeErr
		}
		rig.events = append(rig.events, "pacnew:after")
		return rig.pacnewAfter, rig.pacnewAfterErr
	}
	updateRecordDevelFunc = func(name, fallbackSHA string) error {
		rig.recordNames = append(rig.recordNames, name)
		rig.recordFallbacks = append(rig.recordFallbacks, fallbackSHA)
		return nil
	}
	updateBuildDateFunc = func(name string) (string, error) {
		rig.buildDateCalls++
		if rig.buildDateFn != nil {
			return rig.buildDateFn(name)
		}
		return "", nil
	}
	return rig
}

// buildDateSequence returns a build-date mock yielding seq in order, then
// repeating the last value.
func buildDateSequence(seq ...string) func(string) (string, error) {
	idx := 0
	return func(string) (string, error) {
		d := seq[idx]
		if idx < len(seq)-1 {
			idx++
		}
		return d, nil
	}
}

func sampleNews() ([]news.Item, time.Time) {
	latest := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)
	return []news.Item{{
		Title:   "Test Announcement",
		Link:    "https://archlinux.org/news/test-announcement/",
		PubDate: latest,
	}}, latest
}

func baseReport() updates.Report {
	return updates.Report{CheckupdatesAvailable: true}
}

func TestUpdate_Help(t *testing.T) {
	out := captureStdout(func() {
		_ = updateCmd.Help()
	})

	if !strings.Contains(out, "The system upgrade runs FIRST, then outdated AUR packages are rebuilt") {
		t.Errorf("expected update help to explain execution order, got: %s", out)
	}

	if !strings.Contains(out, "-Syu") {
		t.Errorf("expected -Syu in update help, got: %s", out)
	}

	if !strings.Contains(out, "--noconfirm") {
		t.Errorf("expected --noconfirm in update help, got: %s", out)
	}
}

func TestUpdate_NewsRendersAboveProceed(t *testing.T) {
	rig := setupUpdateRig(t, baseReport())
	rig.newsItems, rig.newsLatest = sampleNews()
	updateStdin = strings.NewReader("n\n")

	var err error
	out, errOut := captureBoth(func() { err = update(updateCmd, nil) })
	combined := out + errOut
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	newsIdx := strings.Index(combined, "Arch Linux News")
	proceedIdx := strings.Index(combined, "Proceed with update?")
	if newsIdx < 0 {
		t.Fatalf("expected Arch Linux News block, got: %s", combined)
	}
	if proceedIdx < 0 {
		t.Fatalf("expected Proceed prompt, got: %s", combined)
	}
	if newsIdx > proceedIdx {
		t.Errorf("news block at %d should be above Proceed at %d", newsIdx, proceedIdx)
	}
	if !strings.Contains(combined, "2026-01-10") || !strings.Contains(combined, "Test Announcement") || !strings.Contains(combined, "https://archlinux.org/news/test-announcement/") {
		t.Errorf("expected date/title/link in news block, got: %s", combined)
	}
}

func TestUpdate_DryRunDoesNotWriteNews(t *testing.T) {
	rig := setupUpdateRig(t, baseReport())
	rig.newsItems, rig.newsLatest = sampleNews()
	updateDryRunFlag = true

	var err error
	captureBoth(func() { err = update(updateCmd, nil) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rig.writeCalled {
		t.Errorf("dry-run must not call updateWriteNewsFunc")
	}
	if rig.systemCalled {
		t.Errorf("dry-run must not run system update")
	}
}

func TestUpdate_DeclinedDoesNotWriteNews(t *testing.T) {
	rig := setupUpdateRig(t, baseReport())
	rig.newsItems, rig.newsLatest = sampleNews()
	updateStdin = strings.NewReader("n\n")

	var err error
	captureBoth(func() { err = update(updateCmd, nil) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rig.writeCalled {
		t.Errorf("declined confirmation must not call updateWriteNewsFunc")
	}
	if rig.systemCalled {
		t.Errorf("declined confirmation must not run system update")
	}
}

func TestUpdate_FailedSystemDoesNotWriteNews(t *testing.T) {
	rig := setupUpdateRig(t, baseReport())
	rig.newsItems, rig.newsLatest = sampleNews()
	rig.systemErr = errors.New("pacman failed")
	updateStdin = strings.NewReader("y\n")

	var err error
	captureBoth(func() { err = update(updateCmd, nil) })
	if err == nil {
		t.Fatalf("expected error from failed system update")
	}
	if rig.writeCalled {
		t.Errorf("failed system update must not call updateWriteNewsFunc")
	}
}

func TestUpdate_SuccessfulSystemWritesNews(t *testing.T) {
	rig := setupUpdateRig(t, baseReport())
	rig.newsItems, rig.newsLatest = sampleNews()
	updateStdin = strings.NewReader("y\n")

	var err error
	captureBoth(func() { err = update(updateCmd, nil) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rig.writeCalled {
		t.Fatalf("successful update must call updateWriteNewsFunc")
	}
	if !rig.writeArg.Equal(rig.newsLatest) {
		t.Errorf("writeNews arg = %v, want latestNews %v", rig.writeArg, rig.newsLatest)
	}
	if !rig.writeNow.Equal(fixedNow) {
		t.Errorf("writeNews now = %v, want fixedNow %v", rig.writeNow, fixedNow)
	}
}

func TestUpdate_NewsErrorFailsOpen(t *testing.T) {
	rig := setupUpdateRig(t, baseReport())
	rig.newsErr = errors.New("feed down")
	updateStdin = strings.NewReader("y\n")

	var err error
	out, errOut := captureBoth(func() { err = update(updateCmd, nil) })
	combined := out + errOut
	if err != nil {
		t.Fatalf("news error must fail open, got error: %v", err)
	}
	if !strings.Contains(combined, "could not check Arch Linux news") {
		t.Errorf("expected news warning, got stdout=%q stderr=%q", out, errOut)
	}
	if !rig.systemCalled {
		t.Errorf("update should still proceed to system update")
	}
	if rig.writeCalled {
		t.Errorf("must not advance last-seen when news check failed")
	}
}

func TestUpdate_NoNewsSkipsCheck(t *testing.T) {
	t.Run("flag", func(t *testing.T) {
		rig := setupUpdateRig(t, baseReport())
		rig.newsItems, rig.newsLatest = sampleNews()
		updateNoNewsFlag = true
		updateStdin = strings.NewReader("y\n")
		var err error
		captureBoth(func() { err = update(updateCmd, nil) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rig.newsCalled {
			t.Errorf("--no-news must skip news check")
		}
		if rig.writeCalled {
			t.Errorf("--no-news must not write news state")
		}
	})
	t.Run("config", func(t *testing.T) {
		rig := setupUpdateRig(t, baseReport())
		rig.newsItems, rig.newsLatest = sampleNews()
		appConfig.CheckNews = false
		updateStdin = strings.NewReader("y\n")
		var err error
		captureBoth(func() { err = update(updateCmd, nil) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rig.newsCalled {
			t.Errorf("check_news=false must skip news check")
		}
		if rig.writeCalled {
			t.Errorf("check_news=false must not write news state")
		}
	})
}

func TestUpdate_Step2HealthWarningsNoLowVotes(t *testing.T) {
	report := baseReport()
	report.Entries = []updates.Entry{{
		Name: "badpkg", Current: "1.0", Candidate: "2.0", Kind: updates.KindAUR,
		HasAURMeta: true, Maintainer: "", OutOfDate: true, OutOfDateSince: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC).Unix(),
	}}
	rig := setupUpdateRig(t, report)
	_ = rig
	updateDryRunFlag = true

	var err error
	out, errOut := captureBoth(func() { err = update(updateCmd, nil) })
	combined := out + errOut
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(combined, "no maintainer (orphaned)") {
		t.Errorf("expected orphaned warning in Step 2, got: %s", combined)
	}
	if !strings.Contains(combined, "flagged out-of-date") {
		t.Errorf("expected out-of-date warning in Step 2, got: %s", combined)
	}
	if strings.Contains(combined, "0 votes") {
		t.Errorf("update must NOT show 0-votes warning, got: %s", combined)
	}
}

func TestUpdate_NoMetaEntryNoFalseOrphanWarning(t *testing.T) {
	report := baseReport()
	report.Entries = []updates.Entry{{
		Name: "local-git", Current: "git:aaaaaaa", Candidate: "git:bbbbbbb", Kind: updates.KindAUR,
		HasAURMeta: false, Maintainer: "",
	}}
	setupUpdateRig(t, report)
	updateDryRunFlag = true

	var err error
	out, errOut := captureBoth(func() { err = update(updateCmd, nil) })
	combined := out + errOut
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(combined, "orphaned") || strings.Contains(combined, "no maintainer") {
		t.Errorf("entry with HasAURMeta=false must not produce false orphan warning, got: %s", combined)
	}
}

func TestUpdate_PacnewNoticeHighlightsNew(t *testing.T) {
	rig := setupUpdateRig(t, baseReport())
	rig.pacnewBefore = []string{"/etc/old.pacnew"}
	rig.pacnewAfter = []string{"/etc/new.pacnew", "/etc/old.pacnew"}
	updateStdin = strings.NewReader("y\n")

	var err error
	out, errOut := captureBoth(func() { err = update(updateCmd, nil) })
	combined := out + errOut
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(combined, "/etc/new.pacnew") {
		t.Errorf("expected new pacnew path, got: %s", combined)
	}
	if !strings.Contains(combined, "[new]") {
		t.Errorf("expected [new] highlight, got: %s", combined)
	}
	if !strings.Contains(combined, "pacdiff") {
		t.Errorf("expected pacdiff suggestion, got: %s", combined)
	}
}

func TestUpdate_DevelWiring(t *testing.T) {
	t.Run("flag", func(t *testing.T) {
		report := baseReport()
		report.Entries = []updates.Entry{{
			Name: "foo-git", Current: "git:aaaaaaa", Candidate: "git:bbbbbbb", Kind: updates.KindAUR,
			IsDevelUpgrade: true, DevelCandidateSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		}}
		report.DevelBaselines = []string{"bar-git"}
		rig := setupUpdateRig(t, report)
		if err := updateCmd.Flags().Set("devel", "true"); err != nil {
			t.Fatalf("setting --devel flag: %v", err)
		}
		updateStdin = strings.NewReader("y\n")

		var err error
		out, errOut := captureBoth(func() { err = update(updateCmd, nil) })
		combined := out + errOut
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !rig.gotOpts.Devel {
			t.Errorf("--devel must pass Devel:true to CollectWithOptions, got %+v", rig.gotOpts)
		}
		if len(rig.installOpts) != 1 || !rig.installOpts[0].ForceReinstall {
			t.Errorf("IsDevelUpgrade must pass ForceReinstall:true, got %+v", rig.installOpts)
		}
		if len(rig.recordNames) != 1 || rig.recordNames[0] != "foo-git" {
			t.Errorf("expected RecordInstalledWithFallback for foo-git, got %v", rig.recordNames)
		}
		if len(rig.recordFallbacks) != 1 || rig.recordFallbacks[0] != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
			t.Errorf("expected candidate SHA fallback, got %v", rig.recordFallbacks)
		}
		if !strings.Contains(combined, "bar-git") {
			t.Errorf("expected baseline note mentioning bar-git, got: %s", combined)
		}
	})
	t.Run("config", func(t *testing.T) {
		report := baseReport()
		report.Entries = []updates.Entry{{
			Name: "foo-git", Current: "git:aaaaaaa", Candidate: "git:bbbbbbb", Kind: updates.KindAUR,
			IsDevelUpgrade: true, DevelCandidateSHA: "cccccccccccccccccccccccccccccccccccccccc",
		}}
		rig := setupUpdateRig(t, report)
		appConfig.Devel = true
		updateStdin = strings.NewReader("y\n")

		var err error
		captureBoth(func() { err = update(updateCmd, nil) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !rig.gotOpts.Devel {
			t.Errorf("appConfig.Devel=true must pass Devel:true, got %+v", rig.gotOpts)
		}
		if len(rig.recordNames) != 1 || rig.recordNames[0] != "foo-git" {
			t.Errorf("expected RecordInstalledWithFallback for foo-git, got %v", rig.recordNames)
		}
	})
	t.Run("explicit false overrides config", func(t *testing.T) {
		rig := setupUpdateRig(t, baseReport())
		appConfig.Devel = true
		if err := updateCmd.Flags().Set("devel", "false"); err != nil {
			t.Fatalf("setting --devel=false: %v", err)
		}
		updateDryRunFlag = true

		var err error
		captureBoth(func() { err = update(updateCmd, nil) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rig.gotOpts.Devel {
			t.Errorf("--devel=false must override appConfig.Devel=true, got %+v", rig.gotOpts)
		}
	})
}

func TestUpdate_DryRunPassesDryRunOption(t *testing.T) {
	rig := setupUpdateRig(t, baseReport())
	updateDryRunFlag = true

	var err error
	captureBoth(func() { err = update(updateCmd, nil) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rig.gotOpts.DryRun {
		t.Errorf("--dry-run must pass DryRun:true in updates.Options, got %+v", rig.gotOpts)
	}
}

func TestUpdate_PacnewRunsAfterAURAndSurvivesQuiet(t *testing.T) {
	report := baseReport()
	report.Entries = []updates.Entry{{
		Name: "aur-pkg", Current: "1.0", Candidate: "2.0", Kind: updates.KindAUR, HasAURMeta: true, Maintainer: "alice",
	}}
	rig := setupUpdateRig(t, report)
	rig.pacnewBefore = []string{"/etc/old.pacnew"}
	rig.pacnewAfter = []string{"/etc/old.pacnew", "/etc/aur.pacnew"}
	ui.Quiet = true
	updateStdin = strings.NewReader("y\n")

	var err error
	_, errOut := captureBoth(func() { err = update(updateCmd, nil) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	pacnewIdx, aurIdx := -1, -1
	for i, ev := range rig.events {
		if ev == "aur:aur-pkg" {
			aurIdx = i
		}
		if ev == "pacnew:after" {
			pacnewIdx = i
		}
	}
	if aurIdx < 0 || pacnewIdx < 0 || pacnewIdx < aurIdx {
		t.Fatalf("expected pacnew:after after aur:aur-pkg, got events: %v", rig.events)
	}
	if !strings.Contains(errOut, "/etc/aur.pacnew") || !strings.Contains(errOut, "[new]") {
		t.Errorf("expected pacnew notice on stderr under --quiet, got stderr=%q", errOut)
	}
}

func TestUpdate_ConciseSuppressesDevelBaselineNote(t *testing.T) {
	report := baseReport()
	report.DevelBaselines = []string{"bar-git"}
	setupUpdateRig(t, report)
	conciseFlag = true
	updateDryRunFlag = true

	var err error
	out, errOut := captureBoth(func() { err = update(updateCmd, nil) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(out+errOut, "recorded initial git baseline") {
		t.Errorf("--concise must suppress devel baseline note, got: %s", out+errOut)
	}
}

func TestUpdate_DevelGateCheckDevelFalseNeverRecords(t *testing.T) {
	t.Run("devel upgrade without --devel", func(t *testing.T) {
		report := baseReport()
		report.Entries = []updates.Entry{{
			Name: "foo-git", Current: "git:aaaaaaa", Candidate: "git:bbbbbbb", Kind: updates.KindAUR,
			IsDevelUpgrade: true, DevelCandidateSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		}}
		rig := setupUpdateRig(t, report)
		// appConfig.Devel defaults false and --devel is not passed.
		updateStdin = strings.NewReader("y\n")

		var err error
		captureBoth(func() { err = update(updateCmd, nil) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(rig.recordNames) != 0 {
			t.Errorf("checkDevel=false: updateRecordDevelFunc must never be called, got %v", rig.recordNames)
		}
		if rig.buildDateCalls != 0 {
			t.Errorf("checkDevel=false: zero devel work expected, build date probed %d times", rig.buildDateCalls)
		}
		// ForceReinstall still reflects the devel-upgrade kind of rebuild.
		if len(rig.installOpts) != 1 || !rig.installOpts[0].ForceReinstall {
			t.Errorf("IsDevelUpgrade must still pass ForceReinstall:true, got %+v", rig.installOpts)
		}
	})
	t.Run("vercmp upgrade without --devel", func(t *testing.T) {
		report := baseReport()
		report.Entries = []updates.Entry{{
			Name: "foo-git", Current: "1.0", Candidate: "1.1", Kind: updates.KindAUR,
		}}
		rig := setupUpdateRig(t, report)
		rig.buildDateFn = buildDateSequence("", "2026-01-15")
		updateStdin = strings.NewReader("y\n")

		var err error
		captureBoth(func() { err = update(updateCmd, nil) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(rig.recordNames) != 0 {
			t.Errorf("checkDevel=false: updateRecordDevelFunc must never be called, got %v", rig.recordNames)
		}
		if rig.buildDateCalls != 0 {
			t.Errorf("checkDevel=false: zero devel work expected, build date probed %d times", rig.buildDateCalls)
		}
	})
}

func TestUpdate_DevelUpgradeForcesReinstallAndRecords(t *testing.T) {
	report := baseReport()
	report.Entries = []updates.Entry{{
		Name: "foo-git", Current: "git:aaaaaaa", Candidate: "git:bbbbbbb", Kind: updates.KindAUR,
		IsDevelUpgrade: true, DevelCandidateSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}}
	rig := setupUpdateRig(t, report)
	appConfig.Devel = true
	updateStdin = strings.NewReader("y\n")

	var err error
	captureBoth(func() { err = update(updateCmd, nil) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rig.installOpts) != 1 || !rig.installOpts[0].ForceReinstall {
		t.Errorf("checkDevel=true + IsDevelUpgrade must pass ForceReinstall:true, got %+v", rig.installOpts)
	}
	if len(rig.recordNames) != 1 || rig.recordNames[0] != "foo-git" {
		t.Errorf("expected updateRecordDevelFunc for foo-git, got %v", rig.recordNames)
	}
	if len(rig.recordFallbacks) != 1 || rig.recordFallbacks[0] != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("expected candidate SHA fallback, got %v", rig.recordFallbacks)
	}
	// makepkg --force guarantees the reinstall, so no build-date gate.
	if rig.buildDateCalls != 0 {
		t.Errorf("devel upgrade must record directly without build-date probes, got %d calls", rig.buildDateCalls)
	}
}

func TestUpdate_VercmpGitUpgradeBuildDateGate(t *testing.T) {
	t.Run("build date unchanged does not record", func(t *testing.T) {
		report := baseReport()
		report.Entries = []updates.Entry{{
			Name: "foo-git", Current: "1.0", Candidate: "1.1", Kind: updates.KindAUR,
		}}
		rig := setupUpdateRig(t, report)
		appConfig.Devel = true
		rig.buildDateFn = buildDateSequence("2026-01-01", "2026-01-01")
		updateStdin = strings.NewReader("y\n")

		var err error
		captureBoth(func() { err = update(updateCmd, nil) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(rig.installOpts) != 1 || rig.installOpts[0].ForceReinstall {
			t.Errorf("vercmp upgrade must not force reinstall, got %+v", rig.installOpts)
		}
		if len(rig.recordNames) != 0 {
			t.Errorf("unchanged build date (--needed skipped): must not record, got %v", rig.recordNames)
		}
	})
	t.Run("build date changed records", func(t *testing.T) {
		report := baseReport()
		report.Entries = []updates.Entry{{
			Name: "foo-git", Current: "1.0", Candidate: "1.1", Kind: updates.KindAUR,
		}}
		rig := setupUpdateRig(t, report)
		appConfig.Devel = true
		rig.buildDateFn = buildDateSequence("2026-01-01", "2026-01-15")
		updateStdin = strings.NewReader("y\n")

		var err error
		captureBoth(func() { err = update(updateCmd, nil) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(rig.recordNames) != 1 || rig.recordNames[0] != "foo-git" {
			t.Errorf("changed build date: expected one record for foo-git, got %v", rig.recordNames)
		}
	})
}
