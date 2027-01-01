package eduba

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// said is a response of the AI with the given text.
func said(t *testing.T, text string) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{
		"parts": []any{map[string]any{"text": "let me think", "thought": true}, map[string]any{"text": text}},
	}}}})
	require.NoError(t, err)
	return data
}

func TestAsk(t *testing.T) {
	var got struct {
		Contents []struct {
			Parts []struct {
				Text       string
				InlineData struct{ MimeType, Data string }
			}
		}
		GenerationConfig struct {
			ResponseMimeType string
			ResponseSchema   map[string]any
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1beta/models/some-model:generateContent", r.URL.Path)
		assert.Empty(t, r.URL.RawQuery)
		assert.Equal(t, "secret", r.Header.Get("x-goog-api-key"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.NoError(t, json.Unmarshal(body, &got))
		_, _ = w.Write(said(t, `[{"file":2,"title":"Second","keywords":["b"],"source":"","license":""},{"file":1,"title":"First","keywords":["a"],"source":"10.1234/abc","license":"MIT"}]`))
	}))
	defer server.Close()

	setup := aiSetup{credentials: credentials{Key: "secret", Endpoint: server.URL}, model: "some-model"}
	answers, err := setup.ask(t.Context(), newAIClient(), []sentFile{
		{name: `a "quoted" name.txt`, kind: "text/plain", data: []byte("hello")},
		{name: "b.png", kind: "image/png", data: []byte{0, 1, 2, 3}},
	})
	require.NoError(t, err)
	assert.Equal(t, []Description{
		{Title: "First", Keywords: []string{"a"}, Source: "10.1234/abc", License: "MIT"},
		{Title: "Second", Keywords: []string{"b"}},
	}, answers)

	require.Len(t, got.Contents, 1)
	parts := got.Contents[0].Parts
	require.Len(t, parts, 5)
	assert.Contains(t, parts[0].Text, `a \"quoted\" name.txt`)
	assert.Equal(t, "text/plain", parts[1].InlineData.MimeType)
	assert.Equal(t, base64.StdEncoding.EncodeToString([]byte("hello")), parts[1].InlineData.Data)
	assert.Equal(t, "image/png", parts[3].InlineData.MimeType)
	assert.Equal(t, instructions, parts[4].Text)
	assert.Equal(t, "application/json", got.GenerationConfig.ResponseMimeType)
	assert.Equal(t, "ARRAY", got.GenerationConfig.ResponseSchema["type"])
}

// The message is shown to people.
func TestAskWithoutAnAnswer(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer server.Close()
	defer close(release)
	setup := aiSetup{credentials: credentials{Endpoint: server.URL, Key: "secret"}, model: "m"}

	client := newAIClient()
	client.Timeout = 50 * time.Millisecond
	_, err := setup.ask(t.Context(), client, nil)
	require.EqualError(t, err, "no answer within 50ms")

	setup.Endpoint = "http://127.0.0.1:1"
	_, err = setup.ask(t.Context(), newAIClient(), nil)
	require.ErrorContains(t, err, "connection refused")
	assert.NotContains(t, err.Error(), "generateContent")
}

func TestAskDoesNotFollowRedirects(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the key went to another address")
	}))
	defer elsewhere.Close()
	server := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
	defer server.Close()

	setup := aiSetup{credentials: credentials{Key: "secret", Endpoint: server.URL}, model: "m"}
	_, err := setup.ask(t.Context(), newAIClient(), []sentFile{{name: "a", kind: "text/plain", data: []byte("a")}})
	require.ErrorIs(t, err, errSetup)
}

// An answer that does not match its files could give one the keywords of
// another, so none of it is used.
func TestParseAnswer(t *testing.T) {
	for name, text := range map[string]string{
		"a file is missing":     `[{"file":1,"title":"a"}]`,
		"a file is there twice": `[{"file":1,"title":"a"},{"file":1,"title":"b"}]`,
		"a file is unknown":     `[{"file":1,"title":"a"},{"file":3,"title":"b"}]`,
		"files count from zero": `[{"file":0,"title":"a"},{"file":1,"title":"b"}]`,
		"no JSON":               `Here are the files`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseAnswer(said(t, text), 2)
			require.ErrorIs(t, err, errRefused)
		})
	}

	t.Run("blocked", func(t *testing.T) {
		_, err := parseAnswer([]byte(`{"promptFeedback":{"blockReason":"SAFETY"}}`), 1)
		require.ErrorIs(t, err, errRefused)
	})

	t.Run("long texts are cut", func(t *testing.T) {
		text := fmt.Sprintf(`[{"file":1,"title":%q}]`, strings.Repeat("x", 2*maxTitleLength))
		answers, err := parseAnswer(said(t, text), 1)
		require.NoError(t, err)
		assert.Len(t, answers[0].Title, maxTitleLength)
	})
}

func TestFailure(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   error // nil if waiting helps
	}{
		{"unsupported file", 400, `{"error":{"status":"INVALID_ARGUMENT","message":"Unsupported MIME type"}}`, errRefused},
		{"request too large", 413, ``, errRefused},
		{"wrong key", 400, `{"error":{"status":"INVALID_ARGUMENT","message":"API key not valid.","details":[{"reason":"API_KEY_INVALID"}]}}`, errSetup},
		{"not for this country", 400, `{"error":{"status":"FAILED_PRECONDITION","message":"User location is not supported"}}`, errSetup},
		{"forbidden", 403, `{"error":{"status":"PERMISSION_DENIED"}}`, errSetup},
		{"unknown model", 404, `not found`, errSetup},
		{"used up", 429, `{"error":{"status":"RESOURCE_EXHAUSTED","message":"quota"}}`, nil},
		{"broken", 503, ``, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := failure(test.status, []byte(test.body))
			require.Error(t, err)
			assert.NotEmpty(t, err.Error())
			assert.Equal(t, test.want == errRefused, errors.Is(err, errRefused))
			assert.Equal(t, test.want == errSetup, errors.Is(err, errSetup))
		})
	}
}
