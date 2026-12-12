package hook

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractVideoID(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"https://www.youtube.com/watch?v=MWx0KFdWg7A", "MWx0KFdWg7A"},
		{"https://youtu.be/MWx0KFdWg7A", "MWx0KFdWg7A"},
		{"https://www.youtube.com/shorts/MWx0KFdWg7A", "MWx0KFdWg7A"},
		{"https://www.youtube.com/embed/MWx0KFdWg7A", "MWx0KFdWg7A"},
		{"https://www.youtube.com/live/MWx0KFdWg7A", "MWx0KFdWg7A"},
		{"https://www.youtube.com/watch?v=MWx0KFdWg7A&t=30s", "MWx0KFdWg7A"},
		{"https://example.com/not-youtube", ""},
		{"", ""},
		{"https://www.youtube.com/watch?v=tooshort", ""},
	}
	for _, c := range cases {
		if got := ExtractVideoID(c.url); got != c.want {
			t.Errorf("ExtractVideoID(%q) = %q, want %q", c.url, got, c.want)
		}
	}
}

func TestParseSRT(t *testing.T) {
	srt := `1
00:00:00,000 --> 00:00:02,000
Hello <i>world</i>

2
00:00:02,000 --> 00:00:04,000
Hello world

3
00:00:04,000 --> 00:00:06,000
This is a test
`
	got := parseSRT(srt)
	want := "Hello world\nThis is a test"
	if got != want {
		t.Errorf("parseSRT = %q, want %q", got, want)
	}
}

func TestParseSRTWebVTT(t *testing.T) {
	vtt := `WEBVTT

00:00:00.000 --> 00:00:02.000
First line

00:00:02.000 --> 00:00:04.000
Second line
`
	got := parseSRT(vtt)
	want := "First line\nSecond line"
	if got != want {
		t.Errorf("parseSRT(webvtt) = %q, want %q", got, want)
	}
}

func TestFormatDuration(t *testing.T) {
	cases := []struct {
		sec  float64
		want string
	}{
		{0, "0:00"},
		{65, "1:05"},
		{3600, "1:00:00"},
		{3725, "1:02:05"},
	}
	for _, c := range cases {
		if got := formatDuration(c.sec); got != c.want {
			t.Errorf("formatDuration(%v) = %q, want %q", c.sec, got, c.want)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := Truncate("hello", 0); got != "hello" {
		t.Errorf("Truncate no-limit = %q, want hello", got)
	}
	if got := Truncate("hello", 10); got != "hello" {
		t.Errorf("Truncate under-limit = %q, want hello", got)
	}
	got := Truncate("hello world", 5)
	if !strings.Contains(got, "hello") || !strings.Contains(got, "truncated") {
		t.Errorf("Truncate over-limit = %q, want truncated marker", got)
	}
}

func TestSplitBudget(t *testing.T) {
	cases := []struct {
		limit, tLen, dLen int
		wantT, wantD      int
	}{
		{0, 2000, 1000, 67000, 33000}, // limit<=0 -> fullBudget: 67% of 100000
		{3000, 2000, 1000, 2010, 990},  // 66.666% -> 67% of 3000 = 2010
		{3000, 1000, 2000, 990, 2010},  // 33.333% -> 33% of 3000 = 990
		{3000, 1000, 1000, 1500, 1500}, // 50%
		{3000, 0, 1000, 0, 3000},       // partial fetch: no transcript
		{3000, 2000, 0, 3000, 0},       // partial fetch: no discussion
		{3000, 0, 0, 0, 0},
	}
	for _, c := range cases {
		gotT, gotD := splitBudget(c.limit, c.tLen, c.dLen)
		if gotT != c.wantT || gotD != c.wantD {
			t.Errorf("splitBudget(%d, %d, %d) = (%d,%d), want (%d,%d)", c.limit, c.tLen, c.dLen, gotT, gotD, c.wantT, c.wantD)
		}
	}
}

func TestFetchDegradesWithoutYtDlp(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	t.Setenv("PATH", "")
	client := &http.Client{}
	out, err := (YTHook{}).Fetch(context.Background(), client, "https://www.youtube.com/watch?v=MWx0KFdWg7A", 0)
	if err != nil {
		t.Fatalf("Fetch should not error even without yt-dlp: %v", err)
	}
	if !strings.Contains(out, "Title:") {
		t.Errorf("expected metadata Title, got: %q", out)
	}
	if !strings.Contains(out, "yt-dlp") {
		t.Errorf("expected yt-dlp hint for calling AI, got: %q", out)
	}
}

func TestFetchInvalidURL(t *testing.T) {
	client := &http.Client{}
	_, err := (YTHook{}).Fetch(context.Background(), client, "https://example.com", 0)
	if err == nil {
		t.Fatal("expected error for non-YouTube URL")
	}
}

func TestBrowserRetryOrder(t *testing.T) {
	t.Setenv("LEX_YT_BROWSER", "")
	order := browserRetryOrder()
	if len(order) != len(supportedBrowsers)+1 {
		t.Fatalf("browserRetryOrder len = %d, want %d", len(order), len(supportedBrowsers)+1)
	}
	if order[len(order)-1] != "" {
		t.Errorf("last element should be empty fallback, got %q", order[len(order)-1])
	}
	seen := map[string]bool{}
	for _, b := range order {
		if seen[b] {
			t.Errorf("duplicate browser in order: %q", b)
		}
		seen[b] = true
	}
}

func TestBrowserRetryOrderEnv(t *testing.T) {
	t.Setenv("LEX_YT_BROWSER", "firefox")
	order := browserRetryOrder()
	if order[0] != "firefox" {
		t.Errorf("first browser = %q, want firefox", order[0])
	}
}

func TestBrowserRetryOrderLast(t *testing.T) {
	t.Setenv("LEX_YT_BROWSER", "")
	dir := t.TempDir()
	orig := statePath
	statePath = func() string { return filepath.Join(dir, "ytb-browser.txt") }
	defer func() { statePath = orig }()
	saveLastBrowser("brave")
	order := browserRetryOrder()
	if order[0] != "brave" {
		t.Errorf("first browser = %q, want brave", order[0])
	}
}

func TestSaveLoadLastBrowser(t *testing.T) {
	dir := t.TempDir()
	orig := statePath
	statePath = func() string { return filepath.Join(dir, "ytb-browser.txt") }
	defer func() { statePath = orig }()
	saveLastBrowser("edge")
	if got := loadLastBrowser(); got != "edge" {
		t.Errorf("loadLastBrowser = %q, want edge", got)
	}
	saveLastBrowser("not-a-browser")
	if got := loadLastBrowser(); got != "edge" {
		t.Errorf("loadLastBrowser after invalid save = %q, want edge", got)
	}
}

func TestCookieModeArgs(t *testing.T) {
	if got := (cookieMode{}).args(); len(got) != 0 {
		t.Errorf("empty mode args = %v, want none", got)
	}
	got := (cookieMode{browser: "edge", cacheFile: "/tmp/c.txt"}).args()
	want := []string{"--cookies-from-browser", "edge", "--cookies", "/tmp/c.txt"}
	if len(got) != len(want) {
		t.Fatalf("args len = %d, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("args[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestReadTranscript(t *testing.T) {
	dir := t.TempDir()
	srt := "1\n00:00:00,000 --> 00:00:02,000\nHello world\n\n2\n00:00:02,000 --> 00:00:04,000\nSecond line\n"
	if err := os.WriteFile(filepath.Join(dir, "abc.srt"), []byte(srt), 0o600); err != nil {
		t.Fatal(err)
	}
	out, ok := readTranscript(dir)
	if !ok {
		t.Fatal("readTranscript should succeed")
	}
	if !strings.Contains(out, "Hello world") || !strings.Contains(out, "Second line") {
		t.Errorf("transcript should contain subtitle lines, got: %q", out)
	}
	if strings.Contains(out, "00:00") {
		t.Errorf("timestamps should be stripped, got: %q", out)
	}
}

func TestReadTranscriptMissing(t *testing.T) {
	dir := t.TempDir()
	if _, ok := readTranscript(dir); ok {
		t.Error("readTranscript should fail when no srt file exists")
	}
}

func TestReadComments(t *testing.T) {
	dir := t.TempDir()
	info := `{"description":"A test description","comments":[{"author":"alice","text":"first comment","like_count":5,"is_pinned":false},{"author":"bob","text":"second comment","like_count":2,"is_pinned":true}]}`
	if err := os.WriteFile(filepath.Join(dir, "abc.info.json"), []byte(info), 0o600); err != nil {
		t.Fatal(err)
	}
	comments, desc, ok := readComments(dir, "abc")
	if !ok {
		t.Fatal("readComments should succeed")
	}
	if desc != "A test description" {
		t.Errorf("description = %q, want %q", desc, "A test description")
	}
	if len(comments) != 2 {
		t.Fatalf("comments len = %d, want 2", len(comments))
	}
	if comments[0].Author != "alice" || comments[0].Text != "first comment" {
		t.Errorf("first comment = %+v", comments[0])
	}
	if comments[1].IsPinned != true {
		t.Errorf("second comment should be pinned, got %+v", comments[1])
	}
}

func TestReadCommentsMissing(t *testing.T) {
	dir := t.TempDir()
	if _, _, ok := readComments(dir, "abc"); ok {
		t.Error("readComments should fail when info.json missing")
	}
}

func TestExtractExaTranscriptWithHeader(t *testing.T) {
	raw := `# HNOW: Ryan Bridge TODAY
URL: https://www.youtube.com/watch?v=x
Published: 2026-12-09
Author: nzherald.co.nz

# HNOW: Ryan Bridge TODAY

- Channel: nzherald.co.nz
- Duration: 3:02:23

## Description

Join Ryan Bridge today for the news.

## Transcript

Good morning it is Thursday. Today we discuss the OCR.
`
	got := extractExaTranscript(raw)
	if strings.Contains(got, "Description") || strings.Contains(got, "Channel:") || strings.Contains(got, "https://") {
		t.Errorf("header noise leaked into transcript: %q", got)
	}
	if !strings.Contains(got, "Good morning it is Thursday") {
		t.Errorf("transcript body missing, got: %q", got)
	}
}

func TestExtractExaTranscriptNoHeader(t *testing.T) {
	raw := "first spoken line\nsecond spoken line\n"
	got := extractExaTranscript(raw)
	if got != "first spoken line\nsecond spoken line" {
		t.Errorf("extractExaTranscript = %q", got)
	}
}

func TestExtractExaTranscriptMetaOnly(t *testing.T) {
	raw := `# Title
URL: https://www.youtube.com/watch?v=x
Author: someone

## Description

Only a description, no transcript here.
`
	if got := extractExaTranscript(raw); got != "" {
		t.Errorf("meta-only page should yield empty transcript, got: %q", got)
	}
}
