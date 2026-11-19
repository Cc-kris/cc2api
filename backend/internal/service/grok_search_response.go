package service

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const grokSearchResponseKey = "grok_search_structured_response"

type grokSearchResponseOptions struct {
	query string
	limit int
}

// PrepareGrokStructuredSearch configures the versioned standalone result
// contract; the unversioned x_search alias retains its Responses format.
func PrepareGrokStructuredSearch(c *gin.Context, query string, maxResults int) string {
	if maxResults <= 0 {
		maxResults = 5
	}
	maxResults = min(maxResults, 20)
	c.Set(grokSearchResponseKey, grokSearchResponseOptions{query: query, limit: maxResults})
	return fmt.Sprintf(`Search for the query below. Return only JSON with a "results" array of at most %d objects containing "url", "title" and "snippet". Include only actual search sources.
Query: %s`, maxResults, query)
}

func writeGrokStructuredSearch(c *gin.Context, status int, body []byte) bool {
	v, _ := c.Get(grokSearchResponseKey)
	options, ok := v.(grokSearchResponseOptions)
	if !ok || status < 200 || status >= 300 || !gjson.ValidBytes(body) {
		return false
	}
	c.Writer.Header().Del("Content-Length")
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.JSON(status, gin.H{"query": options.query, "results": grokSearchResults(body, options.limit), "provider": "grok-native"})
	return true
}

func grokSearchResults(body []byte, limit int) []websearch.SearchResult {
	out := make([]websearch.SearchResult, 0)
	positions := make(map[string]int)
	add := func(result websearch.SearchResult) {
		u, err := url.Parse(strings.TrimSpace(result.URL))
		if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return
		}
		u.Fragment = ""
		result.URL = u.String()
		if i, ok := positions[result.URL]; ok {
			if out[i].Title == u.Hostname() && strings.TrimSpace(result.Title) != "" {
				out[i].Title = result.Title
			}
			if out[i].Snippet == "" {
				out[i].Snippet = result.Snippet
			}
			return
		}
		if len(out) >= limit {
			return
		}
		if strings.TrimSpace(result.Title) == "" {
			result.Title = u.Hostname()
		}
		positions[result.URL] = len(out)
		out = append(out, result)
	}
	readSource := func(source gjson.Result) websearch.SearchResult {
		if source.Type == gjson.String {
			return websearch.SearchResult{URL: source.String()}
		}
		return websearch.SearchResult{URL: source.Get("url").String(), Title: source.Get("title").String(), Snippet: source.Get("snippet").String()}
	}
	var texts []string
	output := gjson.GetBytes(body, "output")
	if !output.IsArray() {
		output = gjson.GetBytes(body, "response.output")
	}
	for _, item := range output.Array() {
		switch item.Get("type").String() {
		case "x_search_call", "web_search_call":
			for _, source := range item.Get("action.sources").Array() {
				add(readSource(source))
			}
		case "message":
			for _, part := range item.Get("content").Array() {
				if part.Get("type").String() != "output_text" {
					continue
				}
				for _, citation := range part.Get("annotations").Array() {
					if kind := citation.Get("type").String(); kind == "url_citation" || kind == "web" {
						add(readSource(citation))
					}
				}
				texts = append(texts, part.Get("text").String())
			}
		}
	}
	for _, text := range texts {
		start, end := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
		if start < 0 || end < start {
			continue
		}
		var payload struct {
			Results []websearch.SearchResult `json:"results"`
		}
		if json.Unmarshal([]byte(text[start:end+1]), &payload) != nil {
			continue
		}
		for _, result := range payload.Results {
			add(result)
		}
	}
	return out
}
