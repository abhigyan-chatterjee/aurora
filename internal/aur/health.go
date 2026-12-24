package aur

import (
	"fmt"
	"strings"
	"time"

	"github.com/abhigyan-chatterjee/aurora/internal/resolve"
)

const (
	// HealthOrphaned marks an AUR package with no maintainer.
	HealthOrphaned = "orphaned"
	// HealthOutOfDate marks an AUR package flagged out-of-date.
	HealthOutOfDate = "out_of_date"
	// HealthLowVotes marks an AUR package with zero votes.
	HealthLowVotes = "low_votes"
)

// HealthWarning represents a single maintenance or trust warning for an AUR package.
type HealthWarning struct {
	Kind    string
	Message string
}

// CheckHealth inspects an AUR package for maintenance and adoption warnings.
// Low-vote warnings are only emitted when includeLowVotes is true (typically
// during install, not update). Warnings are returned in deterministic order:
// orphaned, out-of-date, low votes.
func CheckHealth(pkg resolve.AURResult, now time.Time, includeLowVotes bool) []HealthWarning {
	var warnings []HealthWarning

	if strings.TrimSpace(pkg.Maintainer) == "" {
		warnings = append(warnings, HealthWarning{
			Kind:    HealthOrphaned,
			Message: "no maintainer (orphaned)",
		})
	}

	if pkg.OutOfDate > 0 {
		warnings = append(warnings, HealthWarning{
			Kind:    HealthOutOfDate,
			Message: FormatOutOfDateWarning(pkg.OutOfDate, now),
		})
	}

	if includeLowVotes && pkg.NumVotes == 0 {
		warnings = append(warnings, HealthWarning{
			Kind:    HealthLowVotes,
			Message: "0 votes on the AUR (review PKGBUILD carefully)",
		})
	}

	return warnings
}

// FormatOutOfDateDate formats a Unix timestamp as a UTC YYYY-MM-DD date string.
// Returns an empty string if ts <= 0.
func FormatOutOfDateDate(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).UTC().Format("2006-01-02")
}

// FormatOutOfDateWarning formats an out-of-date timestamp with its UTC date and
// relative age against now:
//
//	"flagged out-of-date since YYYY-MM-DD (<N> days/months ago)"
//
// Ages under 30 days are formatted in days (future timestamps clamped to 0 days);
// ages of 30 days or more are formatted in 30-day months.
func FormatOutOfDateWarning(ts int64, now time.Time) string {
	if ts <= 0 {
		return ""
	}

	flagged := time.Unix(ts, 0).UTC()
	date := flagged.Format("2006-01-02")

	dur := now.UTC().Sub(flagged)
	days := int(dur / (24 * time.Hour))
	if days < 0 {
		days = 0
	}

	var age string
	switch {
	case days >= 30:
		months := days / 30
		if months == 1 {
			age = "1 month ago"
		} else {
			age = fmt.Sprintf("%d months ago", months)
		}
	case days == 1:
		age = "1 day ago"
	default:
		age = fmt.Sprintf("%d days ago", days)
	}

	return fmt.Sprintf("flagged out-of-date since %s (%s)", date, age)
}
