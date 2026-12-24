package cmd

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/resolve"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
)

func setupInfoMocks(t *testing.T) {
	t.Helper()
	origResolve, origNow := infoResolveFunc, infoNowFunc
	origFrom, origOfficial, origAUR := infoFromFlag, infoOfficialFlag, infoAURFlag
	origJSON, origConcise, origQuiet := jsonFlag, conciseFlag, quietFlag
	origUIQuiet, origUIJSON := ui.Quiet, ui.JSONMode
	t.Cleanup(func() {
		infoResolveFunc = origResolve
		infoNowFunc = origNow
		infoFromFlag, infoOfficialFlag, infoAURFlag = origFrom, origOfficial, origAUR
		jsonFlag, conciseFlag, quietFlag = origJSON, origConcise, origQuiet
		ui.Quiet, ui.JSONMode = origUIQuiet, origUIJSON
	})
	infoFromFlag, infoOfficialFlag, infoAURFlag = "any", false, false
	jsonFlag, conciseFlag, quietFlag = false, false, false
	ui.Quiet, ui.JSONMode = false, false
	infoNowFunc = func() time.Time { return time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC) }
}

func TestInfo_OrphanedAndOutOfDateAUR(t *testing.T) {
	flagged := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	resolved := []*resolve.ResolvedPackage{
		{
			Query:        "stale-pkg",
			ChosenSource: resolve.SourceAUR,
			AURResult: &resolve.AURResult{
				Name:        "stale-pkg",
				Version:     "1.0.0-1",
				Description: "An unmaintained package",
				URL:         "https://example.com/stale",
				NumVotes:    3,
				Maintainer:  "   ",
				OutOfDate:   flagged.Unix(),
			},
		},
	}

	t.Run("text", func(t *testing.T) {
		setupInfoMocks(t)
		infoResolveFunc = func([]string, sourceFilter) []*resolve.ResolvedPackage { return resolved }

		var err error
		out := captureStdout(func() { err = info(infoCmd, []string{"stale-pkg"}) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, want := range []string{
			"Maintainer  : None (orphaned)",
			"Status      : flagged out-of-date since 2026-01-15 (2 months ago)",
			"Source      : AUR",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("expected %q in text output, got:\n%s", want, out)
			}
		}
	})

	t.Run("json", func(t *testing.T) {
		setupInfoMocks(t)
		jsonFlag = true
		ui.JSONMode = true
		infoResolveFunc = func([]string, sourceFilter) []*resolve.ResolvedPackage { return resolved }

		var err error
		out := captureStdout(func() { err = info(infoCmd, []string{"stale-pkg"}) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var got []packageInfoJSON
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("invalid JSON %q: %v", out, err)
		}
		if len(got) != 1 {
			t.Fatalf("len(got) = %d, want 1", len(got))
		}
		entry := got[0]
		if !entry.Orphaned {
			t.Errorf("expected orphaned=true, got %+v", entry)
		}
		if entry.Maintainer != "" {
			t.Errorf("expected empty maintainer, got %q", entry.Maintainer)
		}
		if !entry.OutOfDate {
			t.Errorf("expected out_of_date=true, got %+v", entry)
		}
		if entry.OutOfDateDate != "2026-01-15" {
			t.Errorf("out_of_date_date = %q, want %q", entry.OutOfDateDate, "2026-01-15")
		}
		if strings.Contains(out, `"maintainer"`) {
			t.Errorf("expected maintainer to be omitted when empty, got:\n%s", out)
		}
	})
}

func TestInfo_HealthyMaintainedAUR(t *testing.T) {
	resolved := []*resolve.ResolvedPackage{
		{
			Query:        "good-pkg",
			ChosenSource: resolve.SourceAUR,
			AURResult: &resolve.AURResult{
				Name:        "good-pkg",
				Version:     "2.0.0-1",
				Description: "A healthy package",
				URL:         "https://example.com/good",
				NumVotes:    42,
				Maintainer:  "alice",
				OutOfDate:   0,
			},
		},
	}

	t.Run("text", func(t *testing.T) {
		setupInfoMocks(t)
		infoResolveFunc = func([]string, sourceFilter) []*resolve.ResolvedPackage { return resolved }

		var err error
		out := captureStdout(func() { err = info(infoCmd, []string{"good-pkg"}) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(out, "Maintainer  : alice") {
			t.Errorf("expected maintainer line, got:\n%s", out)
		}
		if strings.Contains(out, "orphaned") {
			t.Errorf("did not expect orphaned marker, got:\n%s", out)
		}
		if strings.Contains(out, "Status      :") {
			t.Errorf("did not expect out-of-date status line, got:\n%s", out)
		}
	})

	t.Run("json", func(t *testing.T) {
		setupInfoMocks(t)
		jsonFlag = true
		ui.JSONMode = true
		infoResolveFunc = func([]string, sourceFilter) []*resolve.ResolvedPackage { return resolved }

		var err error
		out := captureStdout(func() { err = info(infoCmd, []string{"good-pkg"}) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var got []packageInfoJSON
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("invalid JSON %q: %v", out, err)
		}
		if len(got) != 1 {
			t.Fatalf("len(got) = %d, want 1", len(got))
		}
		entry := got[0]
		if entry.Maintainer != "alice" {
			t.Errorf("maintainer = %q, want %q", entry.Maintainer, "alice")
		}
		if entry.Orphaned || entry.OutOfDate || entry.OutOfDateDate != "" {
			t.Errorf("unexpected health flags on healthy package: %+v", entry)
		}
		for _, omitted := range []string{`"orphaned"`, `"out_of_date"`, `"out_of_date_date"`} {
			if strings.Contains(out, omitted) {
				t.Errorf("expected %s to be omitted in JSON, got:\n%s", omitted, out)
			}
		}
	})
}

func TestInfo_OfficialPackageNoAURHealthFields(t *testing.T) {
	resolved := []*resolve.ResolvedPackage{
		{
			Query:        "neovim",
			ChosenSource: resolve.SourceOfficial,
			PacmanResult: &resolve.PacmanResult{
				Name:        "neovim",
				Version:     "0.11.0-1",
				Description: "Fork of Vim aiming to improve user experience",
				Repository:  "extra",
			},
		},
	}

	t.Run("text", func(t *testing.T) {
		setupInfoMocks(t)
		infoResolveFunc = func([]string, sourceFilter) []*resolve.ResolvedPackage { return resolved }

		var err error
		out := captureStdout(func() { err = info(infoCmd, []string{"neovim"}) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(out, "Repository  : extra") {
			t.Errorf("expected Repository line, got:\n%s", out)
		}
		for _, unexpected := range []string{"Maintainer", "orphaned", "out-of-date"} {
			if strings.Contains(out, unexpected) {
				t.Errorf("did not expect %q for official package, got:\n%s", unexpected, out)
			}
		}
	})

	t.Run("json", func(t *testing.T) {
		setupInfoMocks(t)
		jsonFlag = true
		ui.JSONMode = true
		infoResolveFunc = func([]string, sourceFilter) []*resolve.ResolvedPackage { return resolved }

		var err error
		out := captureStdout(func() { err = info(infoCmd, []string{"neovim"}) })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, omitted := range []string{`"maintainer"`, `"orphaned"`, `"out_of_date"`, `"out_of_date_date"`} {
			if strings.Contains(out, omitted) {
				t.Errorf("expected %s to be omitted for official package, got:\n%s", omitted, out)
			}
		}
		var got []packageInfoJSON
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("invalid JSON %q: %v", out, err)
		}
		if len(got) != 1 || !got[0].Found || got[0].Source != "official" || got[0].Repo != "extra" {
			t.Errorf("unexpected JSON payload: %+v", got)
		}
	})
}
