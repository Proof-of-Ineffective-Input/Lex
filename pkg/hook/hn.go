package hook

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

var hnItemRe = regexp.MustCompile(`^https?://(?:news\.)?ycombinator\.com/item\?id=(\d+)`)

const hnIndentStep = 40

type hnComment struct {
	id       string
	author   string
	age      string
	ageTitle string
	text     string
	depth    int
	coll     bool
	children []*hnComment
}

type hnStory struct {
	id       string
	title    string
	url      string
	site     string
	score    string
	author   string
	age      string
	comments string
	text     string
	roots    []*hnComment
}

// HNHook 处理 Hacker News item 页，把扁平评论行还原为树并输出结构化 Markdown。
type HNHook struct{}

// Name 实现 Hook。
func (HNHook) Name() string { return "hn" }

// PreferRemote 实现 Hook：树重建依赖原始 DOM，远端抓取无法替代。
func (HNHook) PreferRemote(target string) bool { return false }

// Match 实现 Hook。
func (HNHook) Match(target string) bool { return hnItemRe.MatchString(target) }

// hnUA HN 对浏览器式 UA 返回 419（反伪装），诚实标识的客户端一律放行。
const hnUA = "lex/0.11.0 (+https://github.com/Mindires/lex; MCP web fetcher)"

// Fetch 实现 Hook。
func (HNHook) Fetch(ctx context.Context, client *http.Client, target string, limit int) (string, error) {
	data, contentType, err := hnReadURL(ctx, client, target)
	if err != nil {
		return "", err
	}
	story, err := parseHNItem(string(decodeToUTF8(data, contentType)))
	if err != nil {
		return (HTMLHook{}).Fetch(ctx, client, target, limit)
	}
	return Truncate(formatHNStory(story), limit), nil
}

func hnReadURL(ctx context.Context, client *http.Client, target string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", hnUA)
	resp, err := doWithRetry(ctx, client, req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("hn: unexpected status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	return data, resp.Header.Get("Content-Type"), err
}

func parseHNItem(src string) (*hnStory, error) {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return nil, err
	}
	fat := findNode(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "table" && hasClass(n, "fatitem")
	})
	if fat == nil {
		return nil, fmt.Errorf("hn: no fatitem")
	}
	story := &hnStory{}
	if row := findNode(fat, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "tr" && hasClass(n, "athing")
	}); row != nil {
		story.id = attr(row, "id")
		if tl := findNode(row, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "span" && hasClass(n, "titleline")
		}); tl != nil {
			if a := findNode(tl, func(n *html.Node) bool {
				return n.Type == html.ElementNode && n.Data == "a"
			}); a != nil {
				story.title = textOf(a)
				story.url = attr(a, "href")
			}
		}
		if s := findNode(row, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "span" && hasClass(n, "sitestr")
		}); s != nil {
			story.site = textOf(s)
		}
	}
	if sub := findNode(fat, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "td" && hasClass(n, "subtext")
	}); sub != nil {
		if s := findNode(sub, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "span" && hasClass(n, "score")
		}); s != nil {
			story.score = textOf(s)
		}
		if a := findNode(sub, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "a" && hasClass(n, "hnuser")
		}); a != nil {
			story.author = textOf(a)
		}
		if s := findNode(sub, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "span" && hasClass(n, "age")
		}); s != nil {
			story.age = textOf(s)
		}
		var walkLinks func(*html.Node)
		walkLinks = func(n *html.Node) {
			if n.Type == html.ElementNode && n.Data == "a" {
				if t := textOf(n); strings.Contains(t, "comment") {
					story.comments = t
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walkLinks(c)
			}
		}
		walkLinks(sub)
	}
	if top := findNode(fat, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "div" && hasClass(n, "toptext")
	}); top != nil {
		story.text = hnHTMLToMarkdown(innerHTML(top))
	}
	story.roots = buildHNTree(collectHNComments(doc))
	return story, nil
}

func collectHNComments(doc *html.Node) []*hnComment {
	var flat []*hnComment
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "tr" && hasClass(n, "athing") && hasClass(n, "comtr") {
			if c := parseHNComment(n); c != nil {
				flat = append(flat, c)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return flat
}

func parseHNComment(row *html.Node) *hnComment {
	id := attr(row, "id")
	if id == "" {
		return nil
	}
	textNode := findNode(row, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "div" && hasClass(n, "commtext")
	})
	if textNode == nil {
		return nil
	}
	body := hnHTMLToMarkdown(innerHTML(textNode))
	if strings.TrimSpace(body) == "" {
		return nil
	}
	c := &hnComment{
		id:    id,
		depth: hnRowDepth(row),
		text:  body,
		coll:  hasClass(row, "coll"),
	}
	if a := findNode(row, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "a" && hasClass(n, "hnuser")
	}); a != nil {
		c.author = textOf(a)
	}
	if s := findNode(row, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "span" && hasClass(n, "age")
	}); s != nil {
		c.age = textOf(s)
		c.ageTitle = attr(s, "title")
	}
	if c.author == "" {
		c.author = "[deleted]"
	}
	return c
}

func hnRowDepth(row *html.Node) int {
	td := findNode(row, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "td" && hasClass(n, "ind")
	})
	if td == nil {
		return 0
	}
	if v := attr(td, "indent"); v != "" {
		if d, err := strconv.Atoi(v); err == nil && d >= 0 {
			return d
		}
	}
	if img := findNode(td, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "img"
	}); img != nil {
		if w, err := strconv.Atoi(attr(img, "width")); err == nil {
			return w / hnIndentStep
		}
	}
	return 0
}

func buildHNTree(flat []*hnComment) []*hnComment {
	var roots []*hnComment
	var stack []*hnComment
	for _, c := range flat {
		for len(stack) > c.depth {
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			roots = append(roots, c)
		} else {
			p := stack[len(stack)-1]
			p.children = append(p.children, c)
		}
		stack = append(stack, c)
	}
	return roots
}

func formatHNStory(s *hnStory) string {
	var sb strings.Builder
	sb.WriteString("# ")
	sb.WriteString(s.title)
	sb.WriteString("\n\n")
	if s.url != "" {
		sb.WriteString("- Link: ")
		sb.WriteString(s.url)
		if s.site != "" {
			sb.WriteString(" (")
			sb.WriteString(s.site)
			sb.WriteString(")")
		}
		sb.WriteString("\n")
	}
	var meta []string
	if s.score != "" {
		meta = append(meta, s.score)
	}
	if s.author != "" {
		meta = append(meta, "by "+s.author)
	}
	if s.age != "" {
		meta = append(meta, s.age)
	}
	if s.comments != "" {
		meta = append(meta, s.comments)
	}
	if len(meta) > 0 {
		sb.WriteString("- ")
		sb.WriteString(strings.Join(meta, " | "))
		sb.WriteString("\n")
	}
	if s.id != "" {
		sb.WriteString("- Item: https://news.ycombinator.com/item?id=")
		sb.WriteString(s.id)
		sb.WriteString("\n")
	}
	if s.text != "" {
		sb.WriteString("\n")
		sb.WriteString(s.text)
		sb.WriteString("\n")
	}
	if len(s.roots) > 0 {
		sb.WriteString("\n## Comments\n\n")
		writeHNComments(&sb, s.roots, 0)
	}
	return strings.TrimRight(sb.String(), "\n")
}

func writeHNComments(sb *strings.Builder, list []*hnComment, level int) {
	indent := strings.Repeat("  ", level)
	for _, c := range list {
		sb.WriteString(indent)
		sb.WriteString("- ")
		sb.WriteString(c.author)
		if c.age != "" {
			sb.WriteString(" · ")
			sb.WriteString(c.age)
		}
		sb.WriteString(" · id=")
		sb.WriteString(c.id)
		sb.WriteString("\n")
		if c.text != "" && c.text != "." {
			for _, line := range strings.Split(c.text, "\n") {
				sb.WriteString(indent)
				sb.WriteString("  ")
				sb.WriteString(line)
				sb.WriteString("\n")
			}
		}
		if len(c.children) > 0 {
			writeHNComments(sb, c.children, level+1)
		}
	}
}

func hnHTMLToMarkdown(src string) string {
	doc, err := html.Parse(strings.NewReader("<div>" + src + "</div>"))
	if err != nil {
		return strings.TrimSpace(decodeEntities(src))
	}
	var sb strings.Builder
	renderHNNode(&sb, doc, false)
	return strings.TrimSpace(collapseBlankLines(sb.String()))
}

func renderHNNode(sb *strings.Builder, n *html.Node, inPre bool) {
	switch n.Type {
	case html.TextNode:
		if inPre {
			sb.WriteString(n.Data)
		} else {
			sb.WriteString(decodeEntities(n.Data))
		}
		return
	case html.ElementNode:
		switch n.Data {
		case "p":
			sb.WriteString("\n\n")
			renderHNChildren(sb, n, inPre)
			sb.WriteString("\n\n")
			return
		case "pre":
			sb.WriteString("\n\n```\n")
			renderHNChildren(sb, n, true)
			sb.WriteString("\n```\n\n")
			return
		case "code":
			if inPre {
				renderHNChildren(sb, n, true)
			} else {
				sb.WriteString("`")
				renderHNChildren(sb, n, false)
				sb.WriteString("`")
			}
			return
		case "i", "em":
			sb.WriteString("*")
			renderHNChildren(sb, n, inPre)
			sb.WriteString("*")
			return
		case "b", "strong":
			sb.WriteString("**")
			renderHNChildren(sb, n, inPre)
			sb.WriteString("**")
			return
		case "a":
			href := attr(n, "href")
			label := strings.TrimSpace(textOf(n))
			if href == "" {
				renderHNChildren(sb, n, inPre)
				return
			}
			if label == "" || label == href {
				sb.WriteString(href)
				return
			}
			sb.WriteString("[")
			sb.WriteString(label)
			sb.WriteString("](")
			sb.WriteString(href)
			sb.WriteString(")")
			return
		case "br":
			sb.WriteString("\n")
			return
		}
	}
	renderHNChildren(sb, n, inPre)
}

func renderHNChildren(sb *strings.Builder, n *html.Node, inPre bool) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		renderHNNode(sb, c, inPre)
	}
}

func collapseBlankLines(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := 0
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			blank++
			if blank > 1 {
				continue
			}
			out = append(out, "")
			continue
		}
		blank = 0
		out = append(out, strings.TrimRight(l, " \t"))
	}
	return strings.Join(out, "\n")
}

func decodeEntities(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	return html.UnescapeString(s)
}

func findNode(root *html.Node, pred func(*html.Node) bool) *html.Node {
	if root == nil {
		return nil
	}
	if root.Type == html.ElementNode && pred(root) {
		return root
	}
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if got := findNode(c, pred); got != nil {
			return got
		}
	}
	return nil
}

func hasClass(n *html.Node, want string) bool {
	for _, a := range n.Attr {
		if a.Key != "class" {
			continue
		}
		for _, c := range strings.Fields(a.Val) {
			if c == want {
				return true
			}
		}
	}
	return false
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func textOf(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.TextNode {
			sb.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(html.UnescapeString(sb.String()))
}

func innerHTML(n *html.Node) string {
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&sb, c); err != nil {
			return ""
		}
	}
	return sb.String()
}

func init() {
	Register(HNHook{})
}
