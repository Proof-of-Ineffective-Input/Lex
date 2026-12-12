package hook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"lex/pkg/rerank"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var videoIDRe = regexp.MustCompile(`(?:youtube\.com/(?:watch\?v=|shorts/|embed/|live/|v/)|youtu\.be/)([A-Za-z0-9_-]{11})`)

type oembed struct {
	Title      string `json:"title"`
	AuthorName string `json:"author_name"`
	AuthorURL  string `json:"author_url"`
}

type videoDetails struct {
	LengthSeconds    string `json:"lengthSeconds"`
	ViewCount        string `json:"viewCount"`
	PublishDate      string `json:"publishDate"`
	ShortDescription string `json:"shortDescription"`
}

type ytInitialPlayerResponse struct {
	VideoDetails videoDetails `json:"videoDetails"`
}

type ytdlpInfo struct {
	Uploader    string         `json:"uploader"`
	Duration    float64        `json:"duration"`
	ViewCount   float64        `json:"view_count"`
	LikeCount   float64        `json:"like_count"`
	UploadDate  string         `json:"upload_date"`
	Description string         `json:"description"`
	Comments    []ytdlpComment `json:"comments"`
}

type ytdlpComment struct {
	Author    string  `json:"author"`
	Text      string  `json:"text"`
	LikeCount float64 `json:"like_count"`
	IsPinned  bool    `json:"is_pinned"`
}

var ytInitialPlayerResponseRe = regexp.MustCompile(`ytInitialPlayerResponse\s*=\s*(\{.*?\});`)

// YTHook 处理 YouTube 视频 URL（oEmbed + yt-dlp 字幕/评论）。
type YTHook struct{}

// Name 实现 Hook。
func (YTHook) Name() string { return "youtube" }

// PreferRemote 实现 Hook：字幕依赖 yt-dlp，远端抓取无法替代，保持本地优先。
func (YTHook) PreferRemote(target string) bool { return false }

// Match 实现 Hook：URL 含 YouTube 视频 ID。
func (YTHook) Match(target string) bool {
	return videoIDRe.MatchString(target)
}

// Fetch 实现 Hook。字幕完全由 Exa 提供；yt-dlp 仅抓评论区。
func (YTHook) Fetch(ctx context.Context, client *http.Client, target string, limit int) (string, error) {
	id := ExtractVideoID(target)
	if id == "" {
		return "", fmt.Errorf("not a valid YouTube URL: %s", target)
	}

	var (
		meta     *oembed
		metaErr  error
		enhanced *videoDetails

		exaTranscript string
		comments      []ytdlpComment
		description   string
		ytErr         error
	)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		meta, metaErr = fetchOEmbed(ctx, client, id)
	}()
	go func() {
		defer wg.Done()
		enhanced, _ = fetchEnhanced(ctx, client, target)
	}()

	if ExaFetcher != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if exaText, err := ExaFetcher(ctx, client, target, fullBudget); err == nil {
				exaTranscript = cleanTranscript(exaText)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, comments, description, ytErr = ytdlpFetchOpts(ctx, id, ytdlpOpts{wantComments: true})
	}()
	wg.Wait()

	if metaErr != nil {
		return "", metaErr
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Title: %s\n", meta.Title))
	sb.WriteString(fmt.Sprintf("Author: %s\n", meta.AuthorName))
	if meta.AuthorURL != "" {
		sb.WriteString(fmt.Sprintf("Channel URL: %s\n", meta.AuthorURL))
	}
	if enhanced != nil {
		if enhanced.LengthSeconds != "" {
			sb.WriteString(fmt.Sprintf("Duration: %ss\n", enhanced.LengthSeconds))
		}
		if enhanced.ViewCount != "" {
			sb.WriteString(fmt.Sprintf("Views: %s\n", enhanced.ViewCount))
		}
		if enhanced.PublishDate != "" {
			sb.WriteString(fmt.Sprintf("Published: %s\n", enhanced.PublishDate))
		}
	}
	sb.WriteString(fmt.Sprintf("URL: %s\n", target))

	transcript := exaTranscript

	if ytErr != nil && transcript == "" && len(comments) == 0 {
		sb.WriteString("\n\n---\n")
		sb.WriteString(ytErr.Error())
		return sb.String(), nil
	}

	discText := ""
	if len(comments) > 0 {
		discText = formatComments(comments)
	}

	tLen := utf8.RuneCountInString(transcript)
	dLen := utf8.RuneCountInString(discText)

	transcriptBudget, discussionBudget := splitBudget(limit, tLen, dLen)

	if transcript == "" && len(comments) > 0 {
		sb.WriteString("\n\nNote: No transcript available for this video; full budget allocated to discussion.")
	} else if transcript != "" && len(comments) == 0 {
		sb.WriteString("\n\nNote: No comments available for this video; full budget allocated to transcript.")
	}

	if transcript != "" {
		sb.WriteString("\n\nTranscript:\n")
		query := strings.TrimSpace(meta.Title + " " + description)
		sb.WriteString(rerank.RerankByChars(transcript, query, transcriptBudget))
	}
	if len(comments) > 0 {
		sb.WriteString("\n\nDiscussion:\n")
		sb.WriteString(Truncate(discText, discussionBudget))
	}

	return sb.String(), nil
}

const fullBudget = 100000

func splitBudget(limit, tLen, dLen int) (transcript, discussion int) {
	if limit <= 0 {
		limit = fullBudget
	}
	if tLen <= 0 && dLen <= 0 {
		return 0, 0
	}
	if tLen <= 0 {
		return 0, limit
	}
	if dLen <= 0 {
		return limit, 0
	}

	pct := math.Round(float64(tLen) / float64(tLen+dLen) * 100.0)
	tBudget := int(math.Round(float64(limit) * pct / 100.0))
	dBudget := limit - tBudget
	return tBudget, dBudget
}

func formatComments(comments []ytdlpComment) string {
	var b strings.Builder
	for i, c := range comments {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(fmt.Sprintf("- %s: %s (likes: %d)", c.Author, c.Text, int(c.LikeCount)))
	}
	return b.String()
}

func ExtractVideoID(target string) string {
	m := videoIDRe.FindStringSubmatch(target)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func init() {
	Register(YTHook{})
}

func fetchOEmbed(ctx context.Context, client *http.Client, id string) (*oembed, error) {
	u := fmt.Sprintf("https://www.youtube.com/oembed?format=json&url=%s",
		url.QueryEscape("https://www.youtube.com/watch?v="+id))
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UA)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oEmbed returned status %d", resp.StatusCode)
	}
	var m oembed
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

func fetchEnhanced(ctx context.Context, client *http.Client, target string) (*videoDetails, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UA)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	m := ytInitialPlayerResponseRe.FindSubmatch(body)
	if len(m) < 2 {
		return nil, fmt.Errorf("ytInitialPlayerResponse not found on watch page")
	}
	var pr ytInitialPlayerResponse
	if err := json.Unmarshal(m[1], &pr); err != nil {
		return nil, err
	}
	return &pr.VideoDetails, nil
}

type dlErr struct {
	msg string
}

func (e *dlErr) Error() string { return e.msg }

const dlErrNoYtDlp = `[ytb] yt-dlp not found; unable to fetch subtitles and comments, returning metadata only.
Please install and configure yt-dlp to enable full functionality:
  - Install: https://github.com/yt-dlp/yt-dlp/releases (or pip install yt-dlp)
  - For member/age-restricted videos, configure browser cookies (yt-dlp --cookies-from-browser <browser>)`

const dlErrNoSubs = "[yt-dlp] Failed to fetch comments (login required or rate-limited); returning metadata only."

var supportedBrowsers = []string{
	"edge", "chrome", "chromium", "firefox", "brave", "opera", "vivaldi", "whale", "safari",
}

var statePath = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".lex", "ytb-browser.txt")
}

func isSupportedBrowser(name string) bool {
	for _, b := range supportedBrowsers {
		if name == b {
			return true
		}
	}
	return false
}

func saveLastBrowser(name string) {
	p := statePath()
	if p == "" || !isSupportedBrowser(name) {
		return
	}
	_ = os.WriteFile(p, []byte(name), 0o600)
}

func loadLastBrowser() string {
	p := statePath()
	if p == "" {
		return ""
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(string(data))
	if !isSupportedBrowser(name) {
		return ""
	}
	return name
}

func browserRetryOrder() []string {
	var order []string
	add := func(name string) {
		if name == "" || !isSupportedBrowser(name) {
			return
		}
		for _, b := range order {
			if b == name {
				return
			}
		}
		order = append(order, name)
	}
	if b := os.Getenv("LEX_YT_BROWSER"); b != "" {
		add(b)
	}
	add(loadLastBrowser())
	for _, b := range supportedBrowsers {
		add(b)
	}
	order = append(order, "")
	return order
}

func newDlErr(stderr string) *dlErr {
	msg := "[yt-dlp] Failed to fetch subtitles/comments; returning metadata only."
	if s := strings.TrimSpace(stderr); s != "" {
		if len(s) > 300 {
			s = s[:300]
		}
		msg += "\nstderr: " + s
	}
	return &dlErr{msg: msg}
}

// cookieMode 描述一次 yt-dlp 调用的 cookie 策略：
// browser 非空则加 --cookies-from-browser，cacheFile 非空则加 --cookies。
// 两者同时非空时，yt-dlp 会从浏览器提取 cookies 并写入 cacheFile（一边抓取一边更新缓存）。
type cookieMode struct {
	browser   string
	cacheFile string
}

func (c cookieMode) args() []string {
	var a []string
	if c.browser != "" {
		a = append(a, "--cookies-from-browser", c.browser)
	}
	if c.cacheFile != "" {
		a = append(a, "--cookies", c.cacheFile)
	}
	return a
}

// defaultCookiesPath 返回静态 cookie 缓存路径：{userprofile}/.lex/cookies.txt。
// 读取失败返回 ""。作为变量以便测试替换。
var defaultCookiesPath = func() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".lex", "cookies.txt")
}

const maxYTComments = 100

const ytCommentsTimeout = 60 * time.Second

type ytdlpOpts struct {
	wantComments bool
}

func cleanTranscript(raw string) string {
	return extractExaTranscript(raw)
}

var (
	transcriptHeaderRe = regexp.MustCompile(`(?im)^#{1,6}\s*transcript\s*$`)
	exaMetaLineRe      = regexp.MustCompile(`(?i)^(url|published|author|channel|duration|views?|title):`)
	urlLineRe          = regexp.MustCompile(`https?://\S+`)
)

// extractExaTranscript 从 Exa 的 YouTube markdown 中抽出纯口播文字。
// Exa 返回结构形如：标题/URL/Published/Author → 重复标题 → "- Channel:" 列表 →
// "## Description" + 描述 → "## Transcript" → 正文。
// 策略：优先取 "## Transcript" 之后的正文；无该标记时逐行剥离头部元数据块，
// 若整块都是头部噪声（无可保留正文）则返回空，交由上层打印"无字幕"提示。
func extractExaTranscript(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if loc := transcriptHeaderRe.FindStringIndex(raw); loc != nil {
		return normalizeTranscriptBody(raw[loc[1]:])
	}

	var body []string
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		switch {
		case strings.HasPrefix(t, "# "):
			continue
		case strings.HasPrefix(t, "## Description"):
			return ""
		case exaMetaLineRe.MatchString(t):
			continue
		case strings.HasPrefix(t, "- "):
			continue
		}
		body = append(body, t)
	}
	return normalizeTranscriptBody(strings.Join(body, "\n"))
}

// normalizeTranscriptBody 清掉正文中残留的链接、广告与空白行，合并为单段密集文本。
func normalizeTranscriptBody(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var out []string
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "## ") || strings.HasPrefix(t, "# ") {
			continue
		}
		t = strings.TrimSpace(urlLineRe.ReplaceAllString(t, ""))
		if t == "" {
			continue
		}
		out = append(out, t)
	}
	return strings.Join(out, "\n")
}

func ytdlpFetchOpts(ctx context.Context, id string, opts ytdlpOpts) (string, []ytdlpComment, string, error) {
	path, err := exec.LookPath("yt-dlp")
	if err != nil {
		return "", nil, "", &dlErr{msg: dlErrNoYtDlp}
	}

	tmp, err := os.MkdirTemp("", "lex-ytb-*")
	if err != nil {
		return "", nil, "", newDlErr(err.Error())
	}
	defer os.RemoveAll(tmp)

	raceCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ytCommentsTimeout)
	defer cancel()

	var fast []cookieMode
	for i, p := range browserRetryOrder() {
		if p == "" {
			continue
		}
		m := cookieMode{browser: p}
		if i < 2 || p == "brave" {
			fast = append(fast, m)
		}
	}
	var slow []cookieMode
	fastSet := make(map[string]bool, len(fast))
	for _, m := range fast {
		fastSet[m.browser] = true
	}
	for _, p := range browserRetryOrder() {
		if p == "" || fastSet[p] {
			continue
		}
		slow = append(slow, cookieMode{browser: p})
	}
	if cache := defaultCookiesPath(); cache != "" {
		if _, err := os.Stat(cache); err == nil {
			slow = append(slow, cookieMode{cacheFile: cache})
		}
	}
	slow = append(slow, cookieMode{})

	var attempted []string

	for _, batch := range [][]cookieMode{fast, slow} {
		if len(batch) == 0 {
			continue
		}
		if res, ok := raceYtdlp(raceCtx, tmp, path, id, opts, batch); ok {
			cancel()
			saveLastBrowser(res.browser)
			return "", res.out.comments, res.out.description, nil
		}
		for _, m := range batch {
			attempted = append(attempted, describeMode(m))
		}
	}

	return "", nil, "", &dlErr{msg: dlErrNoSubs + "\nTried " + strings.Join(attempted, "/") + "; all failed to fetch comments (login required or rate-limited) within " + ytCommentsTimeout.String() + ".\nSet LEX_YT_BROWSER to specify a browser, e.g. LEX_YT_BROWSER=edge."}
}

type ytdlpRaceRes struct {
	browser string
	out     ytdlpOutcome
}

func raceYtdlp(ctx context.Context, tmp, path, id string, opts ytdlpOpts, batch []cookieMode) (ytdlpRaceRes, bool) {
	ch := make(chan ytdlpRaceRes, len(batch))
	var wg sync.WaitGroup
	for _, m := range batch {
		m := m
		wg.Add(1)
		go func() {
			defer wg.Done()
			subTmp, err := os.MkdirTemp(tmp, "m-*")
			if err != nil {
				return
			}
			out := runYtdlpOpts(ctx, path, subTmp, id, m, opts)
			ch <- ytdlpRaceRes{browser: m.browser, out: out}
		}()
	}
	go func() {
		wg.Wait()
		close(ch)
	}()
	for res := range ch {
		if res.out.commentOK {
			return res, true
		}
	}
	return ytdlpRaceRes{}, false
}

func describeMode(m cookieMode) string {
	if m.browser != "" {
		return m.browser
	}
	if m.cacheFile != "" {
		return "cached"
	}
	return "no-cookie"
}

// ytdlpOutcome 汇总一次 yt-dlp 调用（仅评论）的结果。
type ytdlpOutcome struct {
	comments    []ytdlpComment
	description string
	commentOK   bool
}

func runYtdlpOpts(ctx context.Context, path, tmp, id string, m cookieMode, opts ytdlpOpts) ytdlpOutcome {
	out := filepath.Join(tmp, "%(id)s.%(ext)s")
	extractorArgs := "youtube:player_client=web_embedded"
	args := []string{
		"--skip-download",
		"--write-info-json",
		"--output", out,
		"--no-progress",
	}
	if opts.wantComments {
		args = append(args, "--write-comments")
		extractorArgs += fmt.Sprintf(";max_comments=%d,all,%d,0", maxYTComments, maxYTComments)
	}
	args = append(args, "--extractor-args", extractorArgs)
	args = append(args, m.args()...)
	args = append(args, "https://www.youtube.com/watch?v="+id)
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdout = io.Discard
	_ = cmd.Run()

	comments, description, commentOK := readComments(tmp, id)
	return ytdlpOutcome{
		comments:    comments,
		description: description,
		commentOK:   commentOK,
	}
}

// readTranscript 从 tmp 目录读取转换后的 srt 字幕。
func readTranscript(tmp string) (string, bool) {
	files, _ := filepath.Glob(filepath.Join(tmp, "*.srt"))
	if len(files) == 0 {
		return "", false
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		return "", false
	}
	transcript := parseSRT(string(data))
	if strings.TrimSpace(transcript) == "" {
		return "", false
	}
	return transcript, true
}

// readComments 从 tmp 目录读取 %(id)s.info.json 中的评论与描述。
func readComments(tmp, id string) ([]ytdlpComment, string, bool) {
	data, err := os.ReadFile(filepath.Join(tmp, id+".info.json"))
	if err != nil {
		return nil, "", false
	}
	var info ytdlpInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, "", false
	}
	if len(info.Comments) == 0 {
		return nil, "", false
	}
	return info.Comments, info.Description, true
}

func parseSRT(content string) string {
	tagRe := regexp.MustCompile(`<[^>]+>`)
	var lines []string
	prev := ""
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(tagRe.ReplaceAllString(raw, ""))
		if line == "" || isNumeric(line) || strings.Contains(line, "-->") || strings.HasPrefix(line, "WEBVTT") {
			continue
		}
		if line != prev {
			lines = append(lines, line)
		}
		prev = line
	}
	return strings.Join(lines, "\n")
}

func isNumeric(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func Truncate(content string, limit int) string {
	if limit <= 0 || len(content) <= limit {
		return content
	}
	return fmt.Sprintf("%s\n\n---\n*Content truncated to %d characters (original: %d characters)*",
		content[:limit], limit, len(content))
}

func formatDuration(sec float64) string {
	d := time.Duration(sec) * time.Second
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}
