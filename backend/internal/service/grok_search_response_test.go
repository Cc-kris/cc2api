package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokSearchResultsExtractsSeparateSourcesAndCitations(t *testing.T) {
	const body = `{"output":[
		{"type":"x_search_call","action":{"sources":[
			"https://x.example.test/a#frag",
			{"url":"https://x.example.test/b","title":"B title","snippet":"B snippet"},
			{"url":"ftp://x.example.test/ignored"},
			{"url":"https://user:secret@x.example.test/creds"}
		]}},
		{"type":"message","content":[{"type":"output_text","text":"no json here",
			"annotations":[
				{"type":"url_citation","url":"https://x.example.test/a","title":"A title"},
				{"type":"web","url":"https://y.example.test/c"},
				{"type":"file_citation","url":"https://z.example.test/skip"}
			]}]}
	]}`
	got := grokSearchResults([]byte(body), 10)
	require.Equal(t, []string{
		"https://x.example.test/a",
		"https://x.example.test/b",
		"https://y.example.test/c",
	}, searchResultURLs(got))
	require.Equal(t, "A title", got[0].Title, "a later citation supplies the title for a hostname-only source")
	require.Equal(t, "B title", got[1].Title)
	require.Equal(t, "B snippet", got[1].Snippet)
	require.Equal(t, "y.example.test", got[2].Title, "title falls back to hostname")
}

func TestGrokSearchResultsReadsStructuredJSONAndRespectsLimit(t *testing.T) {
	const body = `{"response":{"output":[{"type":"message","content":[{"type":"output_text",
		"text":"prefix {\"results\":[{\"url\":\"https://x.example.test/1\",\"title\":\"One\",\"snippet\":\"s1\"},{\"url\":\"https://x.example.test/2\",\"title\":\"Two\",\"snippet\":\"s2\"}]} suffix"}]}]}}`
	got := grokSearchResults([]byte(body), 1)
	require.Equal(t, []string{"https://x.example.test/1"}, searchResultURLs(got))
	require.Equal(t, "One", got[0].Title)
	require.Equal(t, "s1", got[0].Snippet)
}

func TestWriteGrokStructuredSearchIsIsolatedFromOrdinaryRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const upstream = `{"output":[{"type":"x_search_call","action":{"sources":["https://x.example.test/a"]}}]}`

	t.Run("ordinary request is not rewritten", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		require.False(t, writeGrokStructuredSearch(c, http.StatusOK, []byte(upstream)))
		require.Empty(t, rec.Body.String())
		require.False(t, c.Writer.Written())
	})

	t.Run("structured request writes the envelope once", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		prompt := PrepareGrokStructuredSearch(c, "fixture query", 3)
		require.Contains(t, prompt, "at most 3")
		require.True(t, writeGrokStructuredSearch(c, http.StatusOK, []byte(upstream)))
		require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
		require.Equal(t, "fixture query", gjson.Get(rec.Body.String(), "query").String())
		require.Equal(t, "grok-native", gjson.Get(rec.Body.String(), "provider").String())
		require.Equal(t, "https://x.example.test/a", gjson.Get(rec.Body.String(), "results.0.url").String())
	})

	t.Run("structured upstream error is not converted", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		PrepareGrokStructuredSearch(c, "fixture query", 3)
		require.False(t, writeGrokStructuredSearch(c, http.StatusBadGateway, []byte(upstream)))
		require.False(t, c.Writer.Written())
	})
}

func searchResultURLs(results []websearch.SearchResult) []string {
	out := make([]string, 0, len(results))
	for _, r := range results {
		out = append(out, r.URL)
	}
	return out
}
