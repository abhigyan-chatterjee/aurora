package aur

import (
	"testing"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/resolve"
)

func TestCheckHealth_Orphaned(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		maintainer string
	}{
		{name: "empty", maintainer: ""},
		{name: "whitespace", maintainer: "   \t  "},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkg := resolve.AURResult{
				Name:       "demo",
				Maintainer: tc.maintainer,
				NumVotes:   10,
			}
			got := CheckHealth(pkg, now, true)
			if len(got) != 1 {
				t.Fatalf("expected 1 warning, got %d: %+v", len(got), got)
			}
			if got[0].Kind != HealthOrphaned {
				t.Errorf("kind = %q, want %q", got[0].Kind, HealthOrphaned)
			}
			if got[0].Message != "no maintainer (orphaned)" {
				t.Errorf("message = %q, want %q", got[0].Message, "no maintainer (orphaned)")
			}
		})
	}
}

func TestFormatOutOfDateDate(t *testing.T) {
	if got := FormatOutOfDateDate(0); got != "" {
		t.Errorf("FormatOutOfDateDate(0) = %q, want empty", got)
	}
	if got := FormatOutOfDateDate(-10); got != "" {
		t.Errorf("FormatOutOfDateDate(-10) = %q, want empty", got)
	}

	ts := time.Date(2026, 3, 14, 15, 9, 26, 0, time.UTC).Unix()
	if got := FormatOutOfDateDate(ts); got != "2026-03-14" {
		t.Errorf("FormatOutOfDateDate(%d) = %q, want %q", ts, got, "2026-03-14")
	}
}

func TestFormatOutOfDateWarning(t *testing.T) {
	flagged := time.Date(2026, 1, 10, 8, 0, 0, 0, time.UTC)
	ts := flagged.Unix()

	cases := []struct {
		name string
		now  time.Time
		want string
	}{
		{
			name: "zero hours",
			now:  flagged,
			want: "flagged out-of-date since 2026-01-10 (0 days ago)",
		},
		{
			name: "under 24h",
			now:  flagged.Add(23 * time.Hour),
			want: "flagged out-of-date since 2026-01-10 (0 days ago)",
		},
		{
			name: "1 day",
			now:  flagged.Add(24 * time.Hour),
			want: "flagged out-of-date since 2026-01-10 (1 day ago)",
		},
		{
			name: "15 days",
			now:  flagged.Add(15 * 24 * time.Hour),
			want: "flagged out-of-date since 2026-01-10 (15 days ago)",
		},
		{
			name: "29 days",
			now:  flagged.Add(29 * 24 * time.Hour),
			want: "flagged out-of-date since 2026-01-10 (29 days ago)",
		},
		{
			name: "30 days is 1 month",
			now:  flagged.Add(30 * 24 * time.Hour),
			want: "flagged out-of-date since 2026-01-10 (1 month ago)",
		},
		{
			name: "95 days is 3 months",
			now:  flagged.Add(95 * 24 * time.Hour),
			want: "flagged out-of-date since 2026-01-10 (3 months ago)",
		},
		{
			name: "future timestamp clamped to 0 days",
			now:  flagged.Add(-48 * time.Hour),
			want: "flagged out-of-date since 2026-01-10 (0 days ago)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatOutOfDateWarning(ts, tc.now); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}

	if got := FormatOutOfDateWarning(0, flagged); got != "" {
		t.Errorf("FormatOutOfDateWarning(0) = %q, want empty", got)
	}
}

func TestCheckHealth_LowVotes(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	pkg := resolve.AURResult{
		Name:       "new-pkg",
		Maintainer: "alice",
		NumVotes:   0,
	}

	gotExcluded := CheckHealth(pkg, now, false)
	if len(gotExcluded) != 0 {
		t.Fatalf("expected no warnings when includeLowVotes=false, got %+v", gotExcluded)
	}

	gotIncluded := CheckHealth(pkg, now, true)
	if len(gotIncluded) != 1 {
		t.Fatalf("expected 1 warning when includeLowVotes=true, got %+v", gotIncluded)
	}
	if gotIncluded[0].Kind != HealthLowVotes {
		t.Errorf("kind = %q, want %q", gotIncluded[0].Kind, HealthLowVotes)
	}
	if gotIncluded[0].Message != "0 votes on the AUR (review PKGBUILD carefully)" {
		t.Errorf("message = %q", gotIncluded[0].Message)
	}
}

func TestCheckHealth_HealthyPackage(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	pkg := resolve.AURResult{
		Name:       "healthy",
		Maintainer: "alice",
		OutOfDate:  0,
		NumVotes:   42,
	}

	if got := CheckHealth(pkg, now, true); len(got) != 0 {
		t.Fatalf("expected no warnings for healthy package, got %+v", got)
	}
}

func TestCheckHealth_AllThreeWarningsInOrder(t *testing.T) {
	flagged := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	now := flagged.Add(45 * 24 * time.Hour)
	pkg := resolve.AURResult{
		Name:       "troubled",
		Maintainer: "",
		OutOfDate:  flagged.Unix(),
		NumVotes:   0,
	}

	got := CheckHealth(pkg, now, true)
	if len(got) != 3 {
		t.Fatalf("expected 3 warnings, got %d: %+v", len(got), got)
	}

	wantKinds := []string{HealthOrphaned, HealthOutOfDate, HealthLowVotes}
	wantMsgs := []string{
		"no maintainer (orphaned)",
		"flagged out-of-date since 2026-03-01 (1 month ago)",
		"0 votes on the AUR (review PKGBUILD carefully)",
	}

	for i := range wantKinds {
		if got[i].Kind != wantKinds[i] {
			t.Errorf("warning[%d].Kind = %q, want %q", i, got[i].Kind, wantKinds[i])
		}
		if got[i].Message != wantMsgs[i] {
			t.Errorf("warning[%d].Message = %q, want %q", i, got[i].Message, wantMsgs[i])
		}
	}
}
