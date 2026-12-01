package mcpadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const maxWebSearchResults = 10

var webSearchHTTPClient = &http.Client{Timeout: 10 * time.Second}

type webSearchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

func newWebSearchHandler() Handler {
	return func(ctx context.Context, args map[string]any) (interface{}, error) {
		endpoint := strings.TrimSpace(os.Getenv("VIBES_WEB_SEARCH_URL"))
		if endpoint == "" {
			return nil, fmt.Errorf("web search is not configured")
		}
		query, _ := args["query"].(string)
		limit := maxWebSearchResults
		if raw, ok := args["limit"]; ok {
			switch value := raw.(type) {
			case float64:
				limit = int(value)
			case int:
				limit = value
			}
		}
		if limit < 1 || limit > maxWebSearchResults {
			return nil, fmt.Errorf("limit must be between 1 and %d", maxWebSearchResults)
		}
		u, err := url.Parse(endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid web search endpoint")
		}
		q := u.Query()
		q.Set("q", query)
		q.Set("format", "json")
		q.Set("categories", "general")
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		if token := strings.TrimSpace(os.Getenv("VIBES_WEB_SEARCH_TOKEN")); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := webSearchHTTPClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("web search unavailable: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			return nil, fmt.Errorf("web search upstream returned %d", resp.StatusCode)
		}
		var payload struct {
			Results []struct {
				Title   string `json:"title"`
				URL     string `json:"url"`
				Content string `json:"content"`
			} `json:"results"`
			Query string `json:"query"`
		}
		decoder := json.NewDecoder(io.LimitReader(resp.Body, 256<<10))
		if err := decoder.Decode(&payload); err != nil {
			return nil, fmt.Errorf("invalid web search response")
		}
		results := make([]webSearchResult, 0, min(limit, len(payload.Results)))
		for _, item := range payload.Results {
			if item.Title == "" || item.URL == "" {
				continue
			}
			parsed, err := url.Parse(item.URL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
				continue
			}
			results = append(results, webSearchResult{Title: strings.TrimSpace(item.Title), URL: parsed.String(), Snippet: strings.TrimSpace(item.Content)})
			if len(results) >= limit {
				break
			}
		}
		return map[string]any{"query": query, "count": len(results), "results": results}, nil
	}
}
