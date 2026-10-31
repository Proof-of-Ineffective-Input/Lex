package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lex/pkg"
	"lex/pkg/httpapi"
	"lex/pkg/search"
)

const defaultFetchLimit = 2000

type SearchArgs struct {
	Query      string `json:"query" jsonschema:"Natural language search query. Describe the ideal page rather than listing keywords — e.g. 'blog post comparing React and Vue rendering performance' instead of 'React vs Vue'."`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"Number of search results to return (default: 10). Clamped to [5, 50]."`
}

// CharArg 接受 JSON 数字或字符串，统一解析为字符串。
type CharArg string

func (c *CharArg) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*c = ""
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*c = CharArg(s)
		return nil
	}
	*c = CharArg(trimmed)
	return nil
}

// FetchArgs 单 URL 入参。多 URL 并行由模型自身的并行工具调用承担，
// 避免 array 型 schema 触发 Gemini function_declarations 校验失败。
type FetchArgs struct {
	URL        string  `json:"url" jsonschema:"URL to read."`
	Char       CharArg `json:"char,omitempty" jsonschema:"Characters to return in this single window (default: 2000). Clamped to [2000, 64000] and rounded to nearest 1000. It bounds one response only, never the total length of the page."`
	StartIndex int     `json:"start_index,omitempty" jsonschema:"0-based character offset into the full page content (default: 0). Pass the next_start_index from a previous response to continue reading a long page."`
}

type searchResult struct {
	Title      string
	URL        string
	Snippet    string
	Highlights string
	Score      float64
}

type toolSpec struct {
	name string
	desc string
	reg  func(s *mcp.Server, name, desc string)
}

var tools = []toolSpec{
	{
		name: "web_search",
		desc: "Search the web and get relevant pages with their main content already extracted, not just snippets.\n\nBest for: current information, news, facts, people, companies, or answering questions on any topic.\nReturns: title, URL, snippet, and BM25-selected highlights taken from the actual page body.\n\nQuery tips:\n- describe the ideal page, not keywords. \"blog post comparing React and Vue performance\" not \"React vs Vue\".\n- if the highlights are still insufficient, follow up with web_fetch on the best URLs.",
		reg: func(s *mcp.Server, name, desc string) {
			mcp.AddTool[SearchArgs, any](s, &mcp.Tool{Name: name, Description: desc}, searchHandler)
		},
	},
	{
		name: "web_fetch",
		desc: "Read a webpage's full content as clean Markdown. Use after web_search when highlights are insufficient, or to read any URL the user shares.\n\nBest for: extracting full content from known URLs. Call this tool multiple times in parallel to read several URLs at once.\nReturns: url, title, total_length, and content. Long pages come back in parts — when the response has next_start_index, call again with that value as start_index to keep reading until it disappears.\n\nNotes:\n- char bounds a single response only; it never limits how much of the page you can read in total.\n- Supports Office documents (PDF, DOCX, XLSX, PPTX) and YouTube transcripts.",
		reg: func(s *mcp.Server, name, desc string) {
			mcp.AddTool[FetchArgs, any](s, &mcp.Tool{Name: name, Description: desc}, fetchHandler)
		},
	},
}

func main() {
	exaAPI := flag.Bool("exa-api", false, "Enable the local Exa-compatible HTTP endpoint (for Kelivo builtin search).")
	flag.Parse()

	if *exaAPI {
		httpapi.Start()
	}

	s := mcp.NewServer(&mcp.Implementation{Name: "Lex", Version: "0.10.0"}, nil)

	for _, t := range tools {
		t.reg(s, t.name, t.desc)
	}

	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		panic(err)
	}
}

func searchHandler(ctx context.Context, req *mcp.CallToolRequest, args SearchArgs) (*mcp.CallToolResult, any, error) {
	maxResults := args.MaxResults
	if maxResults <= 0 {
		maxResults = 10
	}
	maxResults = min(max(maxResults, 5), 50)

	if cached, ok := httpapi.GetCached(args.Query); ok {
		return formatSearchResults(cached), nil, nil
	}

	client := pkg.SharedClient
	results, _, err := search.Execute(ctx, client, args.Query, maxResults)
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			IsError: true,
		}, nil, nil
	}

	httpapi.SetCached(args.Query, results)
	return formatSearchResults(results), nil, nil
}

func formatSearchResults(results []search.SearchResult) *mcp.CallToolResult {
	var sb strings.Builder
	for i, r := range results {
		if i > 0 {
			sb.WriteString("\n\n---\n\n")
		}
		sb.WriteString(fmt.Sprintf("Title: %s\nURL: %s\nSnippet: %s", r.Title, r.URL, r.Snippet))
		if r.Highlights != "" {
			sb.WriteString(fmt.Sprintf("\nHighlights:\n%s", r.Highlights))
		}
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: sb.String()}},
	}
}

// parseChar 解析 fetch 的 char 参数：空值取默认预算，其余转换为 int 后
// clamp 到 [2000, 64000] 并取整到千位。不存在无过滤模式。
func parseChar(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return pkg.NormalizeLimit(defaultFetchLimit), nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("char must be a number, got %q", s)
	}
	return pkg.NormalizeLimit(n), nil
}

// pageWindow 从全文按 startIndex 起截取 limit 个字符，返回本段内容与下一段起点。
// 切点回退到最近的换行或句末，避免把 Markdown 结构切断；无剩余时 next 为 0。
func pageWindow(content string, startIndex, limit int) (string, int) {
	runes := []rune(content)
	total := len(runes)
	if startIndex < 0 {
		startIndex = 0
	}
	if startIndex >= total {
		return "", 0
	}
	end := min(startIndex+limit, total)
	if end < total {
		floor := max(startIndex+limit/2, startIndex)
		cut := end
		for i := end; i > floor; i-- {
			if runes[i-1] == '\n' {
				cut = i
				break
			}
		}
		end = cut
	}
	next := 0
	if end < total {
		next = end
	}
	return string(runes[startIndex:end]), next
}

// pageTitle 取 Markdown 首个一级标题作为页面标题，缺失时返回空串。
func pageTitle(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "# "))
		}
	}
	return ""
}

// formatFetch 组装 fetch 响应：url/title/content/total_length/next_start_index。
func formatFetch(url, title, content string, totalLength, next int) string {
	var sb strings.Builder
	sb.WriteString("URL: ")
	sb.WriteString(url)
	if title != "" {
		sb.WriteString("\nTitle: ")
		sb.WriteString(title)
	}
	sb.WriteString("\nTotal length: ")
	sb.WriteString(strconv.Itoa(totalLength))
	if next > 0 {
		sb.WriteString("\nNext start index: ")
		sb.WriteString(strconv.Itoa(next))
	}
	sb.WriteString("\n\n")
	sb.WriteString(content)
	return sb.String()
}

func fetchHandler(ctx context.Context, req *mcp.CallToolRequest, args FetchArgs) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(args.URL) == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "no url provided"}},
			IsError: true,
		}, nil, nil
	}

	limit, err := parseChar(string(args.Char))
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			IsError: true,
		}, nil, nil
	}

	client := pkg.SharedClient
	fetched := pkg.FetchAll(ctx, client, []string{args.URL}, []int{0})

	if fetched[0].Err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("Fetch failed: %v\n\n(from %s)", fetched[0].Err, args.URL)}},
			IsError: true,
		}, nil, nil
	}

	full := fetched[0].Content
	content, next := pageWindow(full, args.StartIndex, limit)
	text := formatFetch(args.URL, pageTitle(full), content, len([]rune(full)), next)

	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}, nil, nil
}
