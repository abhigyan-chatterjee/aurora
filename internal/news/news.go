// Package news checks the Arch Linux news feed for announcements the user
// may not have seen yet.
//
// The package is deliberately fail-open at the call site: every fetch or
// state error is returned to the caller to ignore, so a news outage can
// never break an update. CheckUnread never writes the state file; advancing
// last-seen is the caller's job (after a successful system update) via
// WriteLastSeen, so news still unread is not silently marked seen when an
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

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("error reading news feed: %w", err)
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

// WriteLastSeen records t (or now, if t is zero) as the last-seen time. The
// write goes through a temporary file in the same directory and a rename,
// so a reader never observes a partially written timestamp.
func WriteLastSeen(t time.Time) error {
	path, err := StatePath()
	if err != nil {
		return err
	}
	if t.IsZero() {
		t = time.Now()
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
// the newest publication time across the whole feed (zero if the feed is
// empty). It never writes the state file: the caller records progress with
// WriteLastSeen only once the news has been acted on.
func CheckUnread(now time.Time) (unread []Item, latest time.Time, err error) {
	items, err := Fetch()
	if err != nil {
		return nil, time.Time{}, err
	}
	for _, item := range items {
		if item.PubDate.After(latest) {
			latest = item.PubDate
		}
	}

	lastSeen, hasState, err := ReadLastSeen()
	if err != nil {
		return nil, time.Time{}, err
	}
	return FilterUnread(items, lastSeen, hasState, now), latest, nil
}
