package hook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHNMatch(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://news.ycombinator.com/item?id=16582136", true},
		{"http://news.ycombinator.com/item?id=1", true},
		{"https://news.ycombinator.com/item?id=16582136&p=2", true},
		{"https://news.ycombinator.com/newcomments", false},
		{"https://news.ycombinator.com/user?id=pg", false},
		{"https://example.com/item?id=1", false},
	}
	for _, c := range cases {
		if got := (HNHook{}).Match(c.url); got != c.want {
			t.Errorf("Match(%q) = %v, want %v", c.url, got, c.want)
		}
	}
}

func TestHNPreferRemote(t *testing.T) {
	if (HNHook{}).PreferRemote("https://news.ycombinator.com/item?id=1") {
		t.Error("HNHook should stay local-first")
	}
}

const hnSample = `<html><body><table class="fatitem" border="0">
<tr class="athing submission" id="42"><td class="title"><span class="titleline"><a href="https://example.com/post">Example Post</a><span class="sitebit comhead"> (<a href="from?site=example.com"><span class="sitestr">example.com</span></a>)</span></span></td></tr>
<tr><td class="subtext"><span class="subline"><span class="score" id="score_42">128 points</span> by <a href="user?id=alice" class="hnuser">alice</a> <span class="age" title="2024-01-02T03:04:05"><a href="item?id=42">on Jan 2, 2024</a></span> | <a href="item?id=42">17&nbsp;comments</a></span></td></tr>
<tr><td><div class="toptext">Ask HN: <i>why</i>?</div></td></tr>
</table><br>
<table class="comment-tree">
<tr class="athing comtr" id="100"><td><table><tr><td class="ind" indent="0"><img src="s.gif" width="0"></td><td class="default"><span class="comhead"><a href="user?id=bob" class="hnuser">bob</a> <span class="age" title="2024-01-02T04:00:00"><a href="item?id=100">on Jan 2, 2024</a></span></span><br>
<div class="comment"><div class="commtext c00">Top remark.<p>Second paragraph with <a href="https://go.dev" rel="nofollow">Go</a> and &#x27;quotes&#x27;.</div></div></td></tr></table></td></tr>
<tr class="athing comtr" id="101"><td><table><tr><td class="ind" indent="1"><img src="s.gif" width="40"></td><td class="default"><span class="comhead"><a href="user?id=carol" class="hnuser">carol</a> <span class="age" title="2024-01-02T05:00:00"><a href="item?id=101">on Jan 2, 2024</a></span></span><br>
<div class="comment"><div class="commtext c00">Nested reply.<pre><code>func main() {
	println("hi")
}</code></pre></div></div></td></tr></table></td></tr>
<tr class="athing comtr" id="102"><td><table><tr><td class="ind" indent="2"><img src="s.gif" width="80"></td><td class="default"><span class="comhead"><a href="user?id=dave" class="hnuser">dave</a> <span class="age" title="2024-01-02T06:00:00"><a href="item?id=102">on Jan 2, 2024</a></span></span><br>
<div class="comment"><div class="commtext c00">Deep reply.</div></div></td></tr></table></td></tr>
<tr class="athing comtr" id="103"><td><table><tr><td class="ind" indent="0"><img src="s.gif" width="0"></td><td class="default"><span class="comhead"><a href="user?id=erin" class="hnuser">erin</a> <span class="age" title="2024-01-02T07:00:00"><a href="item?id=103">on Jan 2, 2024</a></span></span><br>
<div class="comment"><div class="commtext c00">Back to top level.</div></div></td></tr></table></td></tr>
<tr class="athing comtr coll" id="104"><td><table><tr><td class="ind" indent="0"><img src="s.gif" width="0"></td><td class="default"><span class="comhead"><a href="user?id=frank" class="hnuser">frank</a> <span class="age" title="2024-01-02T08:00:00"><a href="item?id=104">on Jan 2, 2024</a></span></span><br>
<div class="comment noshow"><div class="commtext c9C">.</div></div></td></tr></table></td></tr>
<tr class="athing comtr noshow" id="105"><td><table><tr><td class="ind" indent="1"><img src="s.gif" width="40"></td><td class="default"><span class="comhead"><a href="user?id=grace" class="hnuser">grace</a> <span class="age" title="2024-01-02T09:00:00"><a href="item?id=105">on Jan 2, 2024</a></span></span><br>
<div class="comment noshow"><div class="commtext c00">Hidden child.</div></div></td></tr></table></td></tr>
</table></body></html>`

func TestParseHNItemMetadata(t *testing.T) {
	s, err := parseHNItem(hnSample)
	if err != nil {
		t.Fatalf("parseHNItem: %v", err)
	}
	if s.title != "Example Post" {
		t.Errorf("title = %q", s.title)
	}
	if s.url != "https://example.com/post" {
		t.Errorf("url = %q", s.url)
	}
	if s.site != "example.com" {
		t.Errorf("site = %q", s.site)
	}
	if s.score != "128 points" {
		t.Errorf("score = %q", s.score)
	}
	if s.author != "alice" {
		t.Errorf("author = %q", s.author)
	}
	if !strings.Contains(s.comments, "17") {
		t.Errorf("comments = %q", s.comments)
	}
	if !strings.Contains(s.text, "*why*") {
		t.Errorf("toptext = %q", s.text)
	}
}

func TestBuildHNTree(t *testing.T) {
	s, err := parseHNItem(hnSample)
	if err != nil {
		t.Fatalf("parseHNItem: %v", err)
	}
	if len(s.roots) != 3 {
		t.Fatalf("roots = %d, want 3", len(s.roots))
	}
	if s.roots[0].id != "100" || len(s.roots[0].children) != 1 {
		t.Fatalf("root0 = %+v", s.roots[0])
	}
	if s.roots[0].children[0].id != "101" || len(s.roots[0].children[0].children) != 1 {
		t.Fatalf("depth2 = %+v", s.roots[0].children[0])
	}
	if s.roots[0].children[0].children[0].id != "102" {
		t.Errorf("depth3 id = %q", s.roots[0].children[0].children[0].id)
	}
	if s.roots[1].id != "103" || len(s.roots[1].children) != 0 {
		t.Errorf("root1 = %+v", s.roots[1])
	}
	if s.roots[2].id != "104" || !s.roots[2].coll {
		t.Errorf("root2 = %+v", s.roots[2])
	}
	if len(s.roots[2].children) != 1 || s.roots[2].children[0].id != "105" {
		t.Errorf("collapsed children = %+v", s.roots[2].children)
	}
}

func TestFormatHNStory(t *testing.T) {
	s, err := parseHNItem(hnSample)
	if err != nil {
		t.Fatalf("parseHNItem: %v", err)
	}
	out := formatHNStory(s)
	for _, want := range []string{
		"# Example Post",
		"- Link: https://example.com/post (example.com)",
		"128 points | by alice",
		"## Comments",
		"- bob · on Jan 2, 2024 · id=100",
		"  - carol · on Jan 2, 2024 · id=101",
		"    - dave · on Jan 2, 2024 · id=102",
		"- erin · on Jan 2, 2024 · id=103",
		"- frank · on Jan 2, 2024 · id=104",
		"  - grace · on Jan 2, 2024 · id=105",
		"Top remark.",
		"Second paragraph with [Go](https://go.dev) and 'quotes'.",
		"```",
		"func main() {",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n---\n%s", want, out)
		}
	}
	if strings.Contains(out, "&") || strings.Contains(out, "&#x27;") {
		t.Errorf("output has undecoded entities:\n%s", out)
	}
}

func TestHNFetchFallsBackOnNonItem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<html><body><main>" + strings.Repeat("plain ", 100) + "</main></body></html>"))
	}))
	defer srv.Close()

	out, err := (HNHook{}).Fetch(context.Background(), srv.Client(), srv.URL+"/item?id=9", 4000)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !strings.Contains(out, "plain") {
		t.Errorf("fallback output = %q", out)
	}
}

func TestHNFetchLive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(hnSample))
	}))
	defer srv.Close()

	out, err := (HNHook{}).Fetch(context.Background(), srv.Client(), srv.URL+"/item?id=42", 64000)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !strings.Contains(out, "# Example Post") || !strings.Contains(out, "id=102") {
		t.Errorf("unexpected output:\n%s", out)
	}
}
