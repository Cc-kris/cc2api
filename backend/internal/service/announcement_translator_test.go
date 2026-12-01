package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAIAnnouncementTranslator(t *testing.T) {
	const baseURL = "http://announcement-translator.invalid/v1"
	translator := newAnnouncementTranslator(config.AnnouncementTranslationConfig{
		Enabled:        true,
		BaseURL:        baseURL,
		APIKey:         "secret",
		Model:          "translation-model",
		TimeoutSeconds: 5,
	})
	require.NotNil(t, translator)
	impl, ok := translator.(*openAIAnnouncementTranslator)
	require.True(t, ok)
	impl.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer func() { _ = r.Body.Close() }()
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, baseURL+"/chat/completions", r.URL.String())
		require.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
		require.Equal(t, "application/json", r.Header.Get("Content-Type"))
		var payload struct {
			Model    string              `json:"model"`
			Messages []map[string]string `json:"messages"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
		require.Equal(t, "translation-model", payload.Model)
		require.Len(t, payload.Messages, 2)
		require.Equal(t, "system", payload.Messages[0]["role"])
		require.Equal(t, "user", payload.Messages[1]["role"])
		require.Contains(t, payload.Messages[1]["content"], "Translate from zh to fr.")
		require.Contains(t, payload.Messages[1]["content"], "标题")
		require.Contains(t, payload.Messages[1]["content"], "正文")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"{\"title\":\"Titre\",\"content\":\"Contenu **Markdown**\"}"}}]}`)),
		}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	translated, err := translator.Translate(ctx, "zh", "fr", "标题", "正文")
	require.NoError(t, err)
	require.Equal(t, "Titre", translated.Title)
	require.Equal(t, "Contenu **Markdown**", translated.Content)
}

func TestAnnouncementTranslatorDisabledWithoutConfiguration(t *testing.T) {
	require.Nil(t, newAnnouncementTranslator(config.AnnouncementTranslationConfig{}))
}
