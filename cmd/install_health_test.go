package cmd

import (
	"bufio"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/aur"
	"github.com/abhigyan-chatterjee/aurora/internal/resolve"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
)

func resetHealthGlobals(t *testing.T) {
	t.Helper()
	origNow := installNowFunc
	origRecord := installRecordDevel
	origBatch := installAURInfoBatchFunc
	origRepo := installRepoMapFunc
	origOrder := installResolveOrderFunc
	t.Cleanup(func() {
		installNowFunc = origNow
		installRecordDevel = origRecord
		installAURInfoBatchFunc = origBatch
		installRepoMapFunc = origRepo
		installResolveOrderFunc = origOrder
		ui.Quiet = false
		ui.JSONMode = false
	})
	ui.Quiet = false
	ui.JSONMode = false
	installNowFunc = func() time.Time {
		return time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	}
	resetInstallGlobals(t)
	// resetInstallGlobals registers its own cleanup; re-apply after it.
	installNowFunc = func() time.Time {
		return time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	}
	ui.JSONMode = false
}

func TestPrintInstallPlan_ShowsHealthWarnings(t *testing.T) {
	resetHealthGlobals(t)
	meta := &resolve.AURResult{
		Name: "badpkg", Version: "1.0",
		Maintainer: "", NumVotes: 0, OutOfDate: time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC).Unix(),
	}
	out := captureStdout(func() {
		printInstallPlan(nil, []installPlanItem{{
			Name: "badpkg", Source: resolve.SourceAUR, Version: "1.0", AURMeta: meta,
		}})
	})
	if !strings.Contains(out, "badpkg") {
		t.Errorf("expected package name in plan, got: %s", out)
	}
	if !strings.Contains(out, "no maintainer (orphaned)") {
		t.Errorf("expected orphaned warning, got: %s", out)
	}
	if !strings.Contains(out, "flagged out-of-date") {
		t.Errorf("expected out-of-date warning, got: %s", out)
	}
	if !strings.Contains(out, "0 votes on the AUR") {
		t.Errorf("expected 0-votes warning, got: %s", out)
	}
	if !strings.Contains(out, "!") {
		t.Errorf("expected inline ! warnings, got: %s", out)
	}
}

func TestPrintInstallPlan_HealthyNoWarnings(t *testing.T) {
	resetHealthGlobals(t)
	meta := &resolve.AURResult{
		Name: "goodpkg", Version: "1.0",
		Maintainer: "alice", NumVotes: 42,
	}
	out := captureStdout(func() {
		printInstallPlan(nil, []installPlanItem{{
			Name: "goodpkg", Source: resolve.SourceAUR, Version: "1.0", AURMeta: meta,
		}})
	})
	if strings.Contains(out, "orphaned") || strings.Contains(out, "out-of-date") || strings.Contains(out, "0 votes") {
		t.Errorf("healthy package should produce no health warnings, got: %s", out)
	}
	if strings.Contains(out, "!") {
		t.Errorf("healthy package should produce no ! lines, got: %s", out)
	}
}

func TestPrintInstallPlan_OfficialNoHealthWarnings(t *testing.T) {
	resetHealthGlobals(t)
	// Even if an official item somehow carried metadata, official items
	// must never get AUR health checks. Here AURMeta is nil as in real plans.
	out := captureStdout(func() {
		printInstallPlan([]installPlanItem{{
			Name: "git", Source: resolve.SourceOfficial, Repo: "core", Version: "2.0",
		}}, nil)
	})
	if !strings.Contains(out, "git") {
		t.Errorf("expected official package in plan, got: %s", out)
	}
	if strings.Contains(out, "orphaned") || strings.Contains(out, "0 votes") || strings.Contains(out, "out-of-date") {
		t.Errorf("official items must not show AUR health warnings, got: %s", out)
	}
}

func TestPrintInstallPlan_NilMetaDepNoWarnings(t *testing.T) {
	resetHealthGlobals(t)
	out := captureStdout(func() {
		printInstallPlan(nil, []installPlanItem{{
			Name: "dep-pkg", Source: resolve.SourceAUR, IsDep: true, AURMeta: nil,
		}})
	})
	if !strings.Contains(out, "dep-pkg") {
		t.Errorf("expected dep in plan, got: %s", out)
	}
	if strings.Contains(out, "!") || strings.Contains(out, "orphaned") || strings.Contains(out, "0 votes") {
		t.Errorf("pulled-in dep with nil AURMeta must not emit warnings, got: %s", out)
	}
}

func TestBuildInstallPlan_AttachesAURMeta(t *testing.T) {
	resetHealthGlobals(t)
	appConfig.PreferBin = "never"
	meta := &resolve.AURResult{Name: "foo", Version: "1.0", Maintainer: "alice", NumVotes: 5}
	resolved := []*resolve.ResolvedPackage{
		{Query: "foo", ChosenSource: resolve.SourceAUR, AURResult: meta},
	}
	reader := bufio.NewReader(strings.NewReader(""))
	_, aurPlan, errs := buildInstallPlan(resolved, reader, filterAny)
	if len(errs) != 0 {
		t.Fatalf("errs: %v", errs)
	}
	if len(aurPlan) != 1 {
		t.Fatalf("aurPlan = %+v, want 1 item", aurPlan)
	}
	if aurPlan[0].AURMeta == nil {
		t.Fatalf("AURMeta is nil, want attached metadata")
	}
	if aurPlan[0].AURMeta.Name != "foo" || aurPlan[0].AURMeta.Maintainer != "alice" {
		t.Errorf("AURMeta = %+v, want foo/alice", aurPlan[0].AURMeta)
	}
}

func TestBuildInstallPlan_BinUpdatesAURMeta(t *testing.T) {
	resetHealthGlobals(t)
	srv, _ := mockAURBinServer(t, "foo-bin", "9.9", true)
	orig := aur.SetRPCBaseURL(srv.URL)
	defer func() { aur.SetRPCBaseURL(orig) }()

	resolved := []*resolve.ResolvedPackage{
		{Query: "foo", ChosenSource: resolve.SourceAUR, AURResult: &resolve.AURResult{Name: "foo", Version: "1.0", Maintainer: "alice"}},
	}
	reader := bufio.NewReader(strings.NewReader("\n"))
	_, aurPlan, errs := buildInstallPlan(resolved, reader, filterAny)
	if len(errs) != 0 {
		t.Fatalf("errs: %v", errs)
	}
	if len(aurPlan) != 1 || aurPlan[0].Name != "foo-bin" {
		t.Fatalf("aurPlan = %+v, want foo-bin", aurPlan)
	}
	if aurPlan[0].AURMeta == nil {
		t.Fatalf("AURMeta is nil after -bin choice")
	}
	if aurPlan[0].AURMeta.Name != "foo-bin" || aurPlan[0].AURMeta.Version != "9.9" {
		t.Errorf("AURMeta = %+v, want foo-bin 9.9", aurPlan[0].AURMeta)
	}
}

func TestOrderAURInstallPlan_DepHealthChecks(t *testing.T) {
	t.Run("attaches metadata and warns for orphaned dep", func(t *testing.T) {
		resetHealthGlobals(t)
		installRepoMapFunc = func() (map[string]string, error) { return map[string]string{}, nil }
		installResolveOrderFunc = func(requested []string, isOfficial func(string) bool, workers int) ([]string, []error) {
			return []string{"orphan-dep", "app"}, nil
		}
		var fetched []string
		installAURInfoBatchFunc = func(names []string) ([]resolve.AURResult, error) {
			fetched = append([]string{}, names...)
			return []resolve.AURResult{{Name: "orphan-dep", Version: "1.0", Maintainer: "", NumVotes: 3}}, nil
		}

		plan := []installPlanItem{{
			Name:    "app",
			Source:  resolve.SourceAUR,
			Version: "2.0",
			AURMeta: &resolve.AURResult{Name: "app", Version: "2.0", Maintainer: "alice", NumVotes: 10},
		}}
		ordered := orderAURInstallPlan(plan)
		if len(fetched) != 1 || fetched[0] != "orphan-dep" {
			t.Fatalf("expected metadata fetch for [orphan-dep], got %v", fetched)
		}
		if len(ordered) != 2 || !ordered[0].IsDep || ordered[0].AURMeta == nil {
			t.Fatalf("expected dep with attached AURMeta first, got %+v", ordered)
		}
		out := captureStdout(func() { printInstallPlan(nil, ordered) })
		if !strings.Contains(out, "orphan-dep") || !strings.Contains(out, "no maintainer (orphaned)") {
			t.Errorf("expected orphan warning for pulled-in dep, got: %s", out)
		}
	})

	t.Run("lookup failure leaves dep silent", func(t *testing.T) {
		resetHealthGlobals(t)
		installRepoMapFunc = func() (map[string]string, error) { return map[string]string{}, nil }
		installResolveOrderFunc = func(requested []string, isOfficial func(string) bool, workers int) ([]string, []error) {
			return []string{"mystery-dep", "app"}, nil
		}
		installAURInfoBatchFunc = func(names []string) ([]resolve.AURResult, error) {
			return nil, errors.New("rpc down")
		}

		plan := []installPlanItem{{
			Name:    "app",
			Source:  resolve.SourceAUR,
			Version: "2.0",
			AURMeta: &resolve.AURResult{Name: "app", Version: "2.0", Maintainer: "alice", NumVotes: 10},
		}}
		ordered := orderAURInstallPlan(plan)
		if len(ordered) != 2 || ordered[0].AURMeta != nil {
			t.Fatalf("expected nil AURMeta on lookup failure, got %+v", ordered)
		}
		out := captureStdout(func() { printInstallPlan(nil, ordered) })
		if strings.Contains(out, "orphaned") || strings.Contains(out, "0 votes") {
			t.Errorf("dep with failed lookup must stay silent, got: %s", out)
		}
	})
}
