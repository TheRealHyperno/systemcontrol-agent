package tools

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/llm"
)

// WebSearchTool searches DuckDuckGo's HTML endpoint (no API key needed).
type WebSearchTool struct {
	client *http.Client
}

// NewWebSearchTool builds the search tool.
func NewWebSearchTool() *WebSearchTool {
	return &WebSearchTool{client: &http.Client{Timeout: 15 * time.Second}}
}

func (w *WebSearchTool) Name() string   { return "web_search" }
func (w *WebSearchTool) Policy() string { return PolicyAllow }

func (w *WebSearchTool) Schema() llm.ToolSchema {
	return llm.ToolSchema{
		Name: "web_search",
		Description: "Search the web and get back {title, url, snippet} results. Use for anything " +
			"current or outside your training data. Follow up with run_shell (curl) for a page body.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":       map[string]any{"type": "string"},
				"max_results": map[string]any{"type": "integer", "description": "1-10, default 5"},
			},
			"required": []string{"query"},
		},
	}
}

// readAll drains a reader into a string (bounded at 2MB).
func readAll(r io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(r, 2*1024*1024))
	if err != nil {
		return ""
	}
	return string(raw)
}

func (w *WebSearchTool) Exec(ctx context.Context, args map[string]any, tc *ToolContext) (any, error) {
	query, _ := args["query"].(string)
	if strings.TrimSpace(query) == "" {
		return nil, fmt.Errorf("query is required")
	}
	maxResults := 5
	if n, ok := args["max_results"].(float64); ok && n >= 1 {
		maxResults = int(n)
	}
	if maxResults > 10 {
		maxResults = 10
	}

	form := url.Values{"q": {query}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://html.duckduckgo.com/html/", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; systemc-agent/3.0)")
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("search failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("search failed: HTTP %d", resp.StatusCode)
	}
	body := readAll(resp.Body)

	type result struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Snippet string `json:"snippet"`
	}
	titleRe := regexp.MustCompile(`(?s)<a[^>]+class="result__a"[^>]+href="([^"]+)"[^>]*>(.*?)</a>`)
	snippetRe := regexp.MustCompile(`(?s)<a[^>]+class="result__snippet"[^>]*>(.*?)</a>`)

	matches := titleRe.FindAllStringSubmatchIndex(body, -1)
	results := []result{}
	for i, m := range matches {
		rawHref := body[m[2]:m[3]]
		rawTitle := body[m[4]:m[5]]
		windowEnd := len(body)
		if i+1 < len(matches) {
			windowEnd = matches[i+1][0]
		} else if len(body) > m[1]+2000 {
			windowEnd = m[1] + 2000
		}
		window := body[m[1]:windowEnd]
		snippet := ""
		if sm := snippetRe.FindStringSubmatch(window); sm != nil {
			snippet = stripTags(sm[1])
		}
		results = append(results, result{
			Title:   stripTags(rawTitle),
			URL:     unwrapDDG(rawHref),
			Snippet: snippet,
		})
		if len(results) >= maxResults {
			break
		}
	}
	if len(results) == 0 {
		return map[string]any{"results": results, "note": "no results parsed — the search page may have changed"}, nil
	}
	return map[string]any{"results": results}, nil
}

var tagRe = regexp.MustCompile(`<[^>]+>`)

func stripTags(s string) string {
	return strings.TrimSpace(html.UnescapeString(tagRe.ReplaceAllString(s, "")))
}

// unwrapDDG resolves DuckDuckGo's //duckduckgo.com/l/?uddg= redirect links.
func unwrapDDG(href string) string {
	if !strings.Contains(href, "uddg=") {
		return href
	}
	parsed, err := url.Parse(href)
	if err != nil {
		return href
	}
	if got := parsed.Query().Get("uddg"); got != "" {
		return got
	}
	return href
}
