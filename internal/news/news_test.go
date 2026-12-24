package news

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// testNow is a fixed "now" so window and boundary tests are deterministic.
// 2026-06-15 is a Monday; formatting supplies the correct weekday.
var testNow = time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC)

func setFeedURL(t *testing.T, url string) {
	t.Helper()
	original := FeedURL
	FeedURL = url
	t.Cleanup(func() { FeedURL = original })
}

func setHTTPTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	original := HTTPTimeout
	HTTPTimeout = d
	t.Cleanup(func() { HTTPTimeout = original })
}

func setVersion(t *testing.T, v string) {
	t.Helper()
	original := strings.TrimPrefix(userAgent(), "aurora/")
	SetVersion(v)
	t.Cleanup(func() { SetVersion(original) })
}

type feedEntry struct {
	title   string
	link    string
	pubDate string
}

func buildFeed(entries ...feedEntry) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString(`<rss version="2.0"><channel><title>Arch Linux News</title>`)
	for _, e := range entries {
		fmt.Fprintf(&b, "<item><title>%s</title><link>%s</link><pubDate>%s</pubDate></item>",
			e.title, e.link, e.pubDate)
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

func serveFeed(t *testing.T, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	setFeedURL(t, srv.URL)
}

func assertTitles(t *testing.T, items []Item, want ...string) {
	t.Helper()
	got := make([]string, 0, len(items))
	for _, item := range items {
		got = append(got, item.Title)
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("titles = %v, want %v", got, want)
	}
}

func TestParseFeed_BothDateFormatsSortedNewestFirst(t *testing.T) {
	body := buildFeed(
		feedEntry{
			title:   "Older RFC1123",
			link:    "https://archlinux.org/news/older/",
			pubDate: testNow.Add(-48 * time.Hour).Format(time.RFC1123),
		},
		feedEntry{
			title:   "Newer RFC1123Z",
			link:    "https://archlinux.org/news/newer/",
			pubDate: "  " + testNow.Add(-time.Hour).Format(time.RFC1123Z) + "  ",
		},
		feedEntry{
			title:   "Another same time",
			link:    "https://archlinux.org/news/another/",
			pubDate: testNow.Add(-time.Hour).Format(time.RFC1123),
		},
	)

	items, err := ParseFeed([]byte(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Newest first; the two items at -1h tie-break by title ascending.
	assertTitles(t, items, "Another same time", "Newer RFC1123Z", "Older RFC1123")

	wantNewest := testNow.Add(-time.Hour)
	if !items[0].PubDate.Equal(wantNewest) {
		t.Errorf("newest PubDate = %v, want %v", items[0].PubDate, wantNewest)
	}
	if items[0].PubDate.Location() != time.UTC {
		t.Errorf("newest PubDate location = %v, want UTC", items[0].PubDate.Location())
	}
	if items[2].Link != "https://archlinux.org/news/older/" {
		t.Errorf("oldest Link = %q, want %q", items[2].Link, "https://archlinux.org/news/older/")
	}
	if !items[2].PubDate.Equal(testNow.Add(-48 * time.Hour)) {
		t.Errorf("oldest PubDate = %v, want %v", items[2].PubDate, testNow.Add(-48*time.Hour))
	}
}

func TestParseFeed_EmptyChannel(t *testing.T) {
	items, err := ParseFeed([]byte(buildFeed()))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("expected no items, got %v", items)
	}
}

func TestParseFeed_MalformedXML(t *testing.T) {
	cases := map[string]string{
		"not xml":        "this is not xml at all",
		"truncated":      `<rss version="2.0"><channel><item><title>broken</title>`,
		"wrong root":     `<html><body>nope</body></html>`,
		"bad pubDate":    buildFeed(feedEntry{title: "Bad date", link: "https://example.com/", pubDate: "not-a-date"}),
		"missing date":   `<rss><channel><item><title>No date</title><link>https://example.com/</link></item></channel></rss>`,
		"empty":          "",
		"mismatched tag": `<rss><channel></rss>`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseFeed([]byte(body)); err == nil {
				t.Errorf("expected an error for malformed feed %q", body)
			}
		})
	}
}

func TestFetch_SendsUserAgentAndParses(t *testing.T) {
	setVersion(t, "1.2.3")

	body := buildFeed(
		feedEntry{
			title:   "Older",
			link:    "https://archlinux.org/news/older/",
			pubDate: testNow.Add(-72 * time.Hour).Format(time.RFC1123),
		},
		feedEntry{
			title:   "Newer",
			link:    "https://archlinux.org/news/newer/",
			pubDate: testNow.Add(-time.Hour).Format(time.RFC1123Z),
		},
	)

	var mu sync.Mutex
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotUA = r.Header.Get("User-Agent")
		mu.Unlock()
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	setFeedURL(t, srv.URL)

	items, err := Fetch()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertTitles(t, items, "Newer", "Older")

	mu.Lock()
	ua := gotUA
	mu.Unlock()
	if ua != "aurora/1.2.3" {
		t.Errorf("User-Agent = %q, want %q", ua, "aurora/1.2.3")
	}
}

func TestFetch_HTTP500ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	setFeedURL(t, srv.URL)

	_, err := Fetch()
	if err == nil {
		t.Fatal("expected an error for a 500 response")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error = %q, want it to mention the 500 status", err)
	}
}

func TestFetch_TimeoutReturnsError(t *testing.T) {
	setHTTPTimeout(t, 50*time.Millisecond)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
		_, _ = w.Write([]byte(buildFeed()))
	}))
	defer srv.Close()
	setFeedURL(t, srv.URL)

	if _, err := Fetch(); err == nil {
		t.Fatal("expected a timeout error against a slow server")
	}
}

func TestFilterUnread_FirstRunWindow(t *testing.T) {
	cutoff := testNow.UTC().Add(-FirstRunWindow)
	items := []Item{
		{Title: "Recent", PubDate: testNow.Add(-time.Hour)},
		{Title: "Boundary", PubDate: cutoff},
		{Title: "Just too old", PubDate: cutoff.Add(-time.Second)},
		{Title: "Ancient", PubDate: testNow.Add(-90 * 24 * time.Hour)},
	}

	unread := FilterUnread(items, time.Time{}, false, testNow)
	assertTitles(t, unread, "Recent", "Boundary")
}

func TestFilterUnread_WithStateStrictlyNewer(t *testing.T) {
	lastSeen := testNow.Add(-48 * time.Hour)
	items := []Item{
		{Title: "Newer", PubDate: testNow.Add(-time.Hour)},
		{Title: "Equal", PubDate: lastSeen},
		{Title: "Older", PubDate: testNow.Add(-72 * time.Hour)},
	}

	unread := FilterUnread(items, lastSeen, true, testNow)
	assertTitles(t, unread, "Newer")
}

func TestCheckUnread_FirstRunDoesNotCreateStateFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	serveFeed(t, buildFeed(
		feedEntry{
			title:   "Recent",
			link:    "https://archlinux.org/news/recent/",
			pubDate: testNow.Add(-24 * time.Hour).Format(time.RFC1123Z),
		},
		feedEntry{
			title:   "Boundary",
			link:    "https://archlinux.org/news/boundary/",
			pubDate: testNow.Add(-FirstRunWindow).Format(time.RFC1123Z),
		},
		feedEntry{
			title:   "Too old",
			link:    "https://archlinux.org/news/old/",
			pubDate: testNow.Add(-FirstRunWindow - time.Hour).Format(time.RFC1123Z),
		},
	))

	unread, latest, err := CheckUnread(testNow)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertTitles(t, unread, "Recent", "Boundary")
	if want := testNow.Add(-24 * time.Hour); !latest.Equal(want) {
		t.Errorf("latest = %v, want %v", latest, want)
	}

	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("CheckUnread must not create %s (stat err = %v)", path, err)
	}
	if _, hasState, err := ReadLastSeen(); err != nil || hasState {
		t.Errorf("ReadLastSeen after CheckUnread = hasState %v, err %v; want false, nil", hasState, err)
	}
}

func TestCheckUnread_SubsequentRunUsesStateFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	lastSeen := testNow.Add(-48 * time.Hour)
	if err := WriteLastSeen(lastSeen); err != nil {
		t.Fatalf("WriteLastSeen: %v", err)
	}

	serveFeed(t, buildFeed(
		feedEntry{
			title:   "Before",
			link:    "https://archlinux.org/news/before/",
			pubDate: testNow.Add(-72 * time.Hour).Format(time.RFC1123Z),
		},
		feedEntry{
			title:   "Equal",
			link:    "https://archlinux.org/news/equal/",
			pubDate: lastSeen.Format(time.RFC1123Z),
		},
		feedEntry{
			title:   "After",
			link:    "https://archlinux.org/news/after/",
			pubDate: testNow.Add(-time.Hour).Format(time.RFC1123Z),
		},
	))

	unread, latest, err := CheckUnread(testNow)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertTitles(t, unread, "After")
	if want := testNow.Add(-time.Hour); !latest.Equal(want) {
		t.Errorf("latest = %v, want %v", latest, want)
	}

	// CheckUnread must not advance state on its own.
	got, hasState, err := ReadLastSeen()
	if err != nil {
		t.Fatalf("ReadLastSeen: %v", err)
	}
	if !hasState || !got.Equal(lastSeen) {
		t.Errorf("state after CheckUnread = %v (hasState %v), want unchanged %v", got, hasState, lastSeen)
	}
}

func TestCheckUnread_EmptyFeed(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	serveFeed(t, buildFeed())

	unread, latest, err := CheckUnread(testNow)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(unread) != 0 {
		t.Errorf("expected no unread items, got %v", unread)
	}
	if !latest.IsZero() {
		t.Errorf("latest = %v, want zero for an empty feed", latest)
	}
}

func TestWriteLastSeen_ReadLastSeenRoundTrip(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	// RFC3339 has second precision, so round-trip times must too.
	want := time.Date(2026, time.June, 10, 8, 30, 15, 0, time.UTC)
	if err := WriteLastSeen(want); err != nil {
		t.Fatalf("WriteLastSeen: %v", err)
	}

	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("state file was not created: %v", err)
	}
	if string(data) != want.Format(time.RFC3339) {
		t.Errorf("state file content = %q, want %q", data, want.Format(time.RFC3339))
	}

	got, hasState, err := ReadLastSeen()
	if err != nil {
		t.Fatalf("ReadLastSeen: %v", err)
	}
	if !hasState {
		t.Fatal("expected hasState=true after WriteLastSeen")
	}
	if !got.Equal(want) {
		t.Errorf("ReadLastSeen = %v, want %v", got, want)
	}
}

func TestWriteLastSeen_ZeroTimeUsesNow(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	before := time.Now().UTC().Add(-time.Second)
	if err := WriteLastSeen(time.Time{}); err != nil {
		t.Fatalf("WriteLastSeen(zero): %v", err)
	}
	after := time.Now().UTC()

	got, hasState, err := ReadLastSeen()
	if err != nil {
		t.Fatalf("ReadLastSeen: %v", err)
	}
	if !hasState {
		t.Fatal("expected hasState=true after WriteLastSeen(zero)")
	}
	// Stored at RFC3339 precision, so allow a second of truncation slack.
	if got.Before(before) || got.After(after) {
		t.Errorf("WriteLastSeen(zero) recorded %v, want between %v and %v", got, before, after)
	}
}

func TestReadLastSeen_MissingFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	got, hasState, err := ReadLastSeen()
	if err != nil {
		t.Fatalf("ReadLastSeen on missing file: %v", err)
	}
	if hasState {
		t.Error("expected hasState=false when the state file does not exist")
	}
	if !got.IsZero() {
		t.Errorf("expected zero time for missing state file, got %v", got)
	}
}

func TestReadLastSeen_RFC3339Nano(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)

	want := time.Date(2026, time.June, 10, 8, 30, 15, 123456789, time.UTC)
	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(want.Format(time.RFC3339Nano)), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, hasState, err := ReadLastSeen()
	if err != nil {
		t.Fatalf("ReadLastSeen: %v", err)
	}
	if !hasState || !got.Equal(want) {
		t.Errorf("ReadLastSeen = %v (hasState %v), want %v", got, hasState, want)
	}
}

// writeCorruptStateAtPath replaces the state file with unparsable content,
// returning its path.
func writeCorruptStateAtPath(t *testing.T) string {
	t.Helper()
	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte("not-a-timestamp"), 0o644); err != nil {
		t.Fatalf("WriteFile corrupt state: %v", err)
	}
	return path
}

func TestFetch_OversizedFeedRejected(t *testing.T) {
	original := MaxFeedBytes
	MaxFeedBytes = 64
	t.Cleanup(func() { MaxFeedBytes = original })

	serveFeed(t, buildFeed(feedEntry{
		title:   strings.Repeat("x", 200),
		link:    "https://archlinux.org/news/big/",
		pubDate: testNow.Add(-time.Hour).Format(time.RFC1123Z),
	}))

	if _, err := Fetch(); err == nil {
		t.Fatal("expected an oversized feed to be rejected")
	} else if !strings.Contains(err.Error(), "news feed exceeded maximum size") {
		t.Errorf("error = %q, want it to mention the maximum size", err.Error())
	}
}

func TestCheckUnread_CorruptStateRecovers(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	writeCorruptStateAtPath(t)

	// ReadLastSeen itself still reports the corruption for callers to inspect.
	if _, _, err := ReadLastSeen(); err == nil {
		t.Fatal("expected ReadLastSeen to report corrupt state")
	}

	serveFeed(t, buildFeed(
		feedEntry{
			title:   "Recent",
			link:    "https://archlinux.org/news/recent/",
			pubDate: testNow.Add(-24 * time.Hour).Format(time.RFC1123Z),
		},
		feedEntry{
			title:   "Too old",
			link:    "https://archlinux.org/news/old/",
			pubDate: testNow.Add(-FirstRunWindow - time.Hour).Format(time.RFC1123Z),
		},
	))

	unread, latest, err := CheckUnread(testNow)
	if err != nil {
		t.Fatalf("corrupt state must not abort the news check: %v", err)
	}
	assertTitles(t, unread, "Recent")
	if want := testNow.Add(-24 * time.Hour); !latest.Equal(want) {
		t.Errorf("latest = %v, want %v", latest, want)
	}
}

func TestCheckUnread_FutureItemNotLatest(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	serveFeed(t, buildFeed(
		feedEntry{
			title:   "Far future",
			link:    "https://archlinux.org/news/future/",
			pubDate: testNow.Add(30 * 24 * time.Hour).Format(time.RFC1123Z),
		},
		feedEntry{
			title:   "Recent",
			link:    "https://archlinux.org/news/recent/",
			pubDate: testNow.Add(-time.Hour).Format(time.RFC1123Z),
		},
	))

	_, latest, err := CheckUnread(testNow)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := testNow.Add(-time.Hour); !latest.Equal(want) {
		t.Errorf("latest = %v, want %v (far-future item must be ignored)", latest, want)
	}
}

func TestCheckUnread_OnlyFutureItemsLatestZero(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	serveFeed(t, buildFeed(feedEntry{
		title:   "Far future",
		link:    "https://archlinux.org/news/future/",
		pubDate: testNow.Add(30 * 24 * time.Hour).Format(time.RFC1123Z),
	}))

	_, latest, err := CheckUnread(testNow)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !latest.IsZero() {
		t.Errorf("latest = %v, want zero when no sane item exists", latest)
	}
}

func TestAdvanceLastSeen_EmptyFeedDoesNotAdvance(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	if err := AdvanceLastSeen(time.Time{}, testNow); err != nil {
		t.Fatalf("AdvanceLastSeen(zero): %v", err)
	}
	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("empty feed must not create %s (stat err = %v)", path, err)
	}

	// With existing state, a zero advance leaves it untouched.
	existing := testNow.Add(-48 * time.Hour)
	if err := WriteLastSeen(existing); err != nil {
		t.Fatalf("WriteLastSeen: %v", err)
	}
	if err := AdvanceLastSeen(time.Time{}, testNow); err != nil {
		t.Fatalf("AdvanceLastSeen(zero) with state: %v", err)
	}
	got, hasState, err := ReadLastSeen()
	if err != nil || !hasState || !got.Equal(existing) {
		t.Errorf("state = %v (hasState %v, err %v), want unchanged %v", got, hasState, err, existing)
	}
}

func TestAdvanceLastSeen_OlderDoesNotRegress(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	existing := testNow.Add(-time.Hour)
	if err := WriteLastSeen(existing); err != nil {
		t.Fatalf("WriteLastSeen: %v", err)
	}
	if err := AdvanceLastSeen(testNow.Add(-48*time.Hour), testNow); err != nil {
		t.Fatalf("AdvanceLastSeen(older): %v", err)
	}
	got, hasState, err := ReadLastSeen()
	if err != nil || !hasState || !got.Equal(existing) {
		t.Errorf("state = %v (hasState %v, err %v), want non-regressed %v", got, hasState, err, existing)
	}

	// Equal timestamps also do not rewrite.
	if err := AdvanceLastSeen(existing, testNow); err != nil {
		t.Fatalf("AdvanceLastSeen(equal): %v", err)
	}
	got, _, _ = ReadLastSeen()
	if !got.Equal(existing) {
		t.Errorf("state after equal advance = %v, want %v", got, existing)
	}

	// A genuinely newer timestamp does advance.
	newer := testNow.Add(-30 * time.Minute)
	if err := AdvanceLastSeen(newer, testNow); err != nil {
		t.Fatalf("AdvanceLastSeen(newer): %v", err)
	}
	got, _, _ = ReadLastSeen()
	if !got.Equal(newer) {
		t.Errorf("state after newer advance = %v, want %v", got, newer)
	}
}

func TestAdvanceLastSeen_FutureTimestampClampedToNow(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	if err := AdvanceLastSeen(testNow.Add(30*24*time.Hour), testNow); err != nil {
		t.Fatalf("AdvanceLastSeen(future): %v", err)
	}
	got, hasState, err := ReadLastSeen()
	if err != nil || !hasState {
		t.Fatalf("ReadLastSeen = hasState %v, err %v", hasState, err)
	}
	if !got.Equal(testNow) {
		t.Errorf("clamped state = %v, want now %v (future marker must not suppress future news)", got, testNow)
	}

	// Within the allowed skew, the timestamp is stored as-is.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	withinSkew := testNow.Add(12 * time.Hour)
	if err := AdvanceLastSeen(withinSkew, testNow); err != nil {
		t.Fatalf("AdvanceLastSeen(within skew): %v", err)
	}
	got, _, _ = ReadLastSeen()
	if !got.Equal(withinSkew) {
		t.Errorf("state within skew = %v, want %v", got, withinSkew)
	}
}

func TestAdvanceLastSeen_CorruptStateRecovers(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	writeCorruptStateAtPath(t)

	want := testNow.Add(-time.Hour)
	if err := AdvanceLastSeen(want, testNow); err != nil {
		t.Fatalf("AdvanceLastSeen over corrupt state: %v", err)
	}
	got, hasState, err := ReadLastSeen()
	if err != nil || !hasState || !got.Equal(want) {
		t.Errorf("recovered state = %v (hasState %v, err %v), want %v", got, hasState, err, want)
	}
}

func TestCheckUnread_PersistedFutureMarkerDoesNotSuppress(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	// Seed a bogus persisted marker far in the future (2036). WriteLastSeen
	// writes verbatim, exactly like a skewed clock or a bad feed could.
	future := time.Date(2036, time.January, 1, 0, 0, 0, 0, time.UTC)
	if err := WriteLastSeen(future); err != nil {
		t.Fatalf("WriteLastSeen(future): %v", err)
	}

	serveFeed(t, buildFeed(
		feedEntry{
			title:   "Recent 2026",
			link:    "https://archlinux.org/news/recent/",
			pubDate: testNow.Add(-time.Hour).Format(time.RFC1123Z),
		},
		feedEntry{
			title:   "Too old for first-run window",
			link:    "https://archlinux.org/news/old/",
			pubDate: testNow.Add(-FirstRunWindow - time.Hour).Format(time.RFC1123Z),
		},
	))

	unread, latest, err := CheckUnread(testNow)
	if err != nil {
		t.Fatalf("CheckUnread: %v", err)
	}
	// First-run filtering applies: the recent 2026 item shows, the old one
	// (outside the 14-day window) does not, and the 2036 marker suppressed
	// nothing.
	assertTitles(t, unread, "Recent 2026")
	if want := testNow.Add(-time.Hour); !latest.Equal(want) {
		t.Errorf("latest = %v, want %v", latest, want)
	}

	// Advancing with the valid 2026 timestamp replaces the bogus marker.
	if err := AdvanceLastSeen(latest, testNow); err != nil {
		t.Fatalf("AdvanceLastSeen over future marker: %v", err)
	}
	got, hasState, err := ReadLastSeen()
	if err != nil || !hasState {
		t.Fatalf("ReadLastSeen = hasState %v, err %v", hasState, err)
	}
	if !got.Equal(testNow.Add(-time.Hour)) {
		t.Errorf("state after advance = %v, want valid 2026 timestamp %v (2036 marker must be overwritten)", got, testNow.Add(-time.Hour))
	}
}

func TestAdvanceLastSeen_ConcurrentMonotonic(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	// Seed an old marker.
	if err := WriteLastSeen(testNow.Add(-72 * time.Hour)); err != nil {
		t.Fatalf("WriteLastSeen seed: %v", err)
	}

	// Concurrent advances with out-of-order timestamps must serialize under
	// the lock and converge on the maximum without regressing.
	candidates := []time.Time{
		testNow.Add(-48 * time.Hour),
		testNow.Add(-time.Hour),
		testNow.Add(-24 * time.Hour),
		testNow.Add(-30 * time.Minute),
		testNow.Add(-72 * time.Hour),
		testNow.Add(-2 * time.Hour),
	}
	wantMax := testNow.Add(-30 * time.Minute)

	var wg sync.WaitGroup
	errs := make(chan error, len(candidates)*2)
	for round := 0; round < 2; round++ {
		for _, cand := range candidates {
			wg.Add(1)
			go func(ts time.Time) {
				defer wg.Done()
				if err := AdvanceLastSeen(ts, testNow); err != nil {
					errs <- err
				}
			}(cand)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent AdvanceLastSeen: %v", err)
	}

	got, hasState, err := ReadLastSeen()
	if err != nil || !hasState {
		t.Fatalf("ReadLastSeen = hasState %v, err %v", hasState, err)
	}
	if !got.Equal(wantMax) {
		t.Errorf("state after concurrent advances = %v, want monotonic maximum %v", got, wantMax)
	}
}

func TestAdvanceLastSeen_LockTimeoutIsBounded(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)

	original := LockTimeout
	LockTimeout = 120 * time.Millisecond
	t.Cleanup(func() { LockTimeout = original })

	path, err := StatePath()
	if err != nil {
		t.Fatalf("StatePath: %v", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	lockPath := filepath.Join(dir, "last_news_seen.lock")
	held, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	lockHeld := true
	defer func() {
		if lockHeld {
			// Best-effort cleanup; the fd is closed below via held.Close.
			_ = held.Close()
		}
	}()
	// Hold the lock exclusively (blocking form is fine in the test holder).
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("holding lock: %v", err)
	}

	start := time.Now()
	err = AdvanceLastSeen(testNow.Add(-time.Hour), testNow)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected a lock timeout error while the state lock is held")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("error = %q, want a lock timeout error", err.Error())
	}
	if elapsed > 2*time.Second {
		t.Errorf("AdvanceLastSeen blocked for %s; lock wait must be bounded by LockTimeout", elapsed)
	}

	// Release and confirm advancement works again.
	_ = syscall.Flock(int(held.Fd()), syscall.LOCK_UN)
	lockHeld = false
	_ = held.Close()
	if err := AdvanceLastSeen(testNow.Add(-time.Hour), testNow); err != nil {
		t.Fatalf("AdvanceLastSeen after unlock: %v", err)
	}
}

func TestStatePath_XDGAndFallback(t *testing.T) {
	t.Run("XDG_STATE_HOME set", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("XDG_STATE_HOME", dir)

		path, err := StatePath()
		if err != nil {
			t.Fatalf("StatePath: %v", err)
		}
		if want := filepath.Join(dir, "aurora", "last_news_seen"); path != want {
			t.Errorf("StatePath = %q, want %q", path, want)
		}
	})

	for _, xdg := range []string{"", "   "} {
		t.Run(fmt.Sprintf("fallback when XDG_STATE_HOME is %q", xdg), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("XDG_STATE_HOME", xdg)
			t.Setenv("HOME", home)

			path, err := StatePath()
			if err != nil {
				t.Fatalf("StatePath: %v", err)
			}
			want := filepath.Join(home, ".local", "state", "aurora", "last_news_seen")
			if path != want {
				t.Errorf("StatePath = %q, want %q", path, want)
			}
		})
	}
}
