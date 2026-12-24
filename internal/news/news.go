// Package news checks the Arch Linux news feed for announcements the user
// may not have seen yet.
//
// The package is deliberately fail-open at the call site: every fetch or
// state error is returned to the caller to ignore, so a news outage can
// never break an update. CheckUnread never writes the state file; advancing
// last-seen is the caller's job (after a successful system update) via
// AdvanceLastSeen, so news still unread is not silently marked seen when an
// update fails or is declined.
package news

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// FeedURL is the Arch Linux news RSS feed. It is a variable so tests can
// point it at a local server.
var FeedURL = "https://archlinux.org/feeds/news/"

// HTTPTimeout bounds a single feed fetch. It is a variable so tests can
// shorten it.
var HTTPTimeout = 2500 * time.Millisecond

// FirstRunWindow is how far back unread news is reported when Aurora has
// never recorded a last-seen time. Without it, a first run would report
// years of historical announcements.
const FirstRunWindow = 14 * 24 * time.Hour

// MaxFeedBytes bounds the news feed response body. It is a variable so tests
// can shrink it.
var MaxFeedBytes int64 = 2 << 20 // 2 MiB

// MaxFutureSkew is how far in the future a news item's publication time may
// be (clock differences between the feed server and this machine) before it
// is treated as unreasonable and ignored for last-seen advancement.
const MaxFutureSkew = 24 * time.Hour

// LockTimeout bounds how long withStateLock waits to acquire the state file
// lock before giving up. It is a variable so tests can shrink it.
var LockTimeout = 2 * time.Second

// withStateLock runs fn while holding an exclusive advisory lock on
// <dir>/last_news_seen.lock. The lock is taken non-blocking with a short
// retry so a wedged or long-lived holder can never hang the caller
// indefinitely: after LockTimeout it returns a timeout error instead.
func withStateLock(dir string, fn func() error) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("could not create state directory %s: %w", dir, err)
	}
	lockPath := filepath.Join(dir, "last_news_seen.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("could not open state lock file %s: %w", lockPath, err)
	}
	defer lockFile.Close()

	deadline := time.Now().Add(LockTimeout)
	for {
		err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("timed out after %s waiting for news state lock %s: %w", LockTimeout, lockPath, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	defer func() { _ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) }()

	return fn()
}

var (
	versionMu sync.RWMutex
	version   = "dev"
)

// SetVersion records the running Aurora version for the User-Agent header.
// The Arch servers ask clients to identify themselves, and a header that
// drifts from the real version makes their logs useless.
func SetVersion(v string) {
	if v == "" {
		return
	}
	versionMu.Lock()
	version = v
	versionMu.Unlock()
}

func userAgent() string {
	versionMu.RLock()
	defer versionMu.RUnlock()
	return "aurora/" + version
}

// Item is one Arch Linux news announcement.
type Item struct {
	Title   string
	Link    string
	PubDate time.Time
}

// Fetch downloads and parses the feed at FeedURL. Items come back
// newest-first (see ParseFeed). Any network, timeout, status, or parse
// failure is an error; callers are expected to fail open.
func Fetch() ([]Item, error) {
	req, err := http.NewRequest(http.MethodGet, FeedURL, nil)
	if err != nil {
		return nil, fmt.Errorf("error creating news request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent())

	client := &http.Client{Timeout: HTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("error fetching news feed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("error fetching news feed: received non-OK HTTP status: %s", resp.Status)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxFeedBytes+1))
	if err != nil {
		return nil, fmt.Errorf("error reading news feed: %w", err)
	}
	if int64(len(data)) > MaxFeedBytes {
		return nil, fmt.Errorf("news feed exceeded maximum size of %d bytes", MaxFeedBytes)
	}
	return ParseFeed(data)
}

type rssItemXML struct {
	Title   string `xml:"title"`
	Link    string `xml:"link"`
	PubDate string `xml:"pubDate"`
}

type rssChannelXML struct {
	Items []rssItemXML `xml:"item"`
}

// rssFeedXML mirrors an RSS document, normally <rss><channel><item>...
// The top-level Items field also accepts a bare <channel> document, which
// keeps ParseFeed forgiving about the envelope while strict about items.
type rssFeedXML struct {
	Channel *rssChannelXML `xml:"channel"`
	Items   []rssItemXML   `xml:"item"`
}

// ParseFeed parses RSS data into news items, newest-first by publication
// time with ties broken by title ascending so the order is deterministic.
// PubDate is stored in UTC.
func ParseFeed(data []byte) ([]Item, error) {
	// Require an <rss> or <channel> root so plain non-XML input is an
	// error rather than a silently empty feed.
	decoder := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("error parsing news feed: %w", err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if start.Name.Local != "rss" && start.Name.Local != "channel" {
			return nil, fmt.Errorf("error parsing news feed: unexpected root element %q", start.Name.Local)
		}
		break
	}

	var doc rssFeedXML
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("error parsing news feed: %w", err)
	}

	raw := doc.Items
	if doc.Channel != nil {
		raw = doc.Channel.Items
	}

	items := make([]Item, 0, len(raw))
	for _, r := range raw {
		pubDate, err := parsePubDate(r.PubDate)
		if err != nil {
			return nil, fmt.Errorf("error parsing news feed: item %q: %w", strings.TrimSpace(r.Title), err)
		}
		items = append(items, Item{
			Title:   strings.TrimSpace(r.Title),
			Link:    strings.TrimSpace(r.Link),
			PubDate: pubDate,
		})
	}
	sortItems(items)
	return items, nil
}

func parsePubDate(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, fmt.Errorf("empty pubDate")
	}
	if t, err := time.Parse(time.RFC1123Z, s); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC1123, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("unparsable pubDate %q: %w", s, err)
	}
	return t.UTC(), nil
}

func sortItems(items []Item) {
	sort.Slice(items, func(i, j int) bool {
		if !items[i].PubDate.Equal(items[j].PubDate) {
			return items[i].PubDate.After(items[j].PubDate)
		}
		return items[i].Title < items[j].Title
	})
}

// StatePath returns the last-seen state file, honouring XDG_STATE_HOME and
// falling back to ~/.local/state.
func StatePath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); dir != "" {
		return filepath.Join(dir, "aurora", "last_news_seen"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("could not determine home directory: %w", err)
	}
	return filepath.Join(home, ".local", "state", "aurora", "last_news_seen"), nil
}

// ReadLastSeen returns the recorded last-seen time. A missing state file
// (first run) reports hasState=false and no error.
func ReadLastSeen() (time.Time, bool, error) {
	path, err := StatePath()
	if err != nil {
		return time.Time{}, false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, fmt.Errorf("could not read %s: %w", path, err)
	}

	s := strings.TrimSpace(string(data))
	if s == "" {
		return time.Time{}, false, fmt.Errorf("could not parse %s: file is empty", path)
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), true, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("could not parse %s: %w", path, err)
	}
	return t.UTC(), true, nil
}

// AdvanceLastSeen advances the last-seen marker to t, but only monotonically
// and only for sane timestamps:
//
//   - a zero t (empty feed) never advances the marker;
//   - a t unreasonably far in the future relative to now is clamped to now,
//     so a bogus future-dated feed cannot hide future news;
//   - a t that is not after the recorded last-seen time never regresses it.
//
// A corrupt existing state file does not block advancement: it is replaced,
// so the next successful upgrade recovers. A zero now means time.Now().UTC().
func AdvanceLastSeen(t, now time.Time) error {
	if t.IsZero() {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	if t.After(now.Add(MaxFutureSkew)) {
		t = now
	}

	path, err := StatePath()
	if err != nil {
		return err
	}
	// The read-compare-write runs under the state lock so concurrent
	// `aurora update` processes cannot interleave and regress the marker.
	return withStateLock(filepath.Dir(path), func() error {
		existing, hasState, err := ReadLastSeen()
		if err == nil && hasState {
			// A persisted timestamp unreasonably far in the future (clock
			// skew, a bogus feed, a manual edit) is invalid: the valid
			// clamped t must be able to overwrite it, otherwise news
			// stays suppressed forever.
			if existing.After(now.UTC().Add(MaxFutureSkew)) {
				// fall through and overwrite
			} else if !t.After(existing) {
				return nil
			}
		}
		return writeLastSeen(t)
	})
}

// WriteLastSeen records t (or now, if t is zero) as the last-seen time. It is
// the explicit-write primitive retained for backwards compatibility; callers
// advancing the marker after an update should prefer AdvanceLastSeen, which
// never regresses and ignores empty/future-dated feeds. The write goes
// through a temporary file in the same directory and a rename, so a reader
// never observes a partially written timestamp.
func WriteLastSeen(t time.Time) error {
	if t.IsZero() {
		t = time.Now()
	}
	return writeLastSeen(t)
}

func writeLastSeen(t time.Time) error {
	path, err := StatePath()
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("could not create state directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".last_news_seen-*")
	if err != nil {
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := io.WriteString(tmp, t.UTC().Format(time.RFC3339)); err != nil {
		tmp.Close()
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	return nil
}

// FilterUnread selects the items the user has not seen, preserving the
// newest-first order of items. With recorded state only items strictly
// newer than lastSeen count; on a first run (no state) items within
// FirstRunWindow of now count.
func FilterUnread(items []Item, lastSeen time.Time, hasState bool, now time.Time) []Item {
	if hasState {
		var unread []Item
		for _, item := range items {
			if item.PubDate.After(lastSeen) {
				unread = append(unread, item)
			}
		}
		return unread
	}

	cutoff := now.UTC().Add(-FirstRunWindow)
	var unread []Item
	for _, item := range items {
		if !item.PubDate.Before(cutoff) {
			unread = append(unread, item)
		}
	}
	return unread
}

// CheckUnread fetches the feed and reports what is unread as of now, plus
// the newest sane publication time across the feed (zero if the feed has no
// items within MaxFutureSkew of now). It never writes the state file: the
// caller records progress with AdvanceLastSeen only once the news has been
// acted on. A corrupt state file does not abort the check: it falls back to
// first-run filtering so news still displays and a later successful
// AdvanceLastSeen replaces the corrupt file.
func CheckUnread(now time.Time) (unread []Item, latest time.Time, err error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	items, err := Fetch()
	if err != nil {
		return nil, time.Time{}, err
	}
	futureLimit := now.UTC().Add(MaxFutureSkew)
	for _, item := range items {
		if !item.PubDate.After(futureLimit) && item.PubDate.After(latest) {
			latest = item.PubDate
		}
	}

	lastSeen, hasState, readErr := ReadLastSeen()
	if readErr != nil {
		// Corrupt/unreadable state (a missing file reports no error): fall
		// back to first-run filtering rather than hiding all news.
		lastSeen = time.Time{}
		hasState = false
	}
	if hasState && lastSeen.After(now.UTC().Add(MaxFutureSkew)) {
		// A persisted future marker (e.g. 2036) would suppress every real
		// item forever. Treat it as skewed/invalid and fall back to
		// first-run filtering so announcements are not hidden.
		lastSeen = time.Time{}
		hasState = false
	}
	return FilterUnread(items, lastSeen, hasState, now), latest, nil
}
