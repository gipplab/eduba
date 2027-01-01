package eduba

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/ipfs/kubo/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	pngHead = "\x89PNG\x0D\x0A\x1A\x0A"
	gifHead = "GIF89a"
	zipHead = "PK\x03\x04"
)

// fakeAI stands in for the Gemini API. It says about every file what is in it,
// and knows no GIF.
type fakeAI struct {
	*httptest.Server
	models   []string   // the model of each request
	requests [][]string // the contents of the files in each request
	status   int        // answers with this instead, if set
	asked    func()     // runs before an answer, if set
}

func newFakeAI(t *testing.T) *fakeAI {
	ai := &fakeAI{}
	ai.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got struct {
			Contents []struct {
				Parts []struct {
					InlineData *struct{ MimeType, Data string }
				}
			}
		}
		body, _ := io.ReadAll(r.Body)
		assert.NoError(t, json.Unmarshal(body, &got))
		var sent []string
		var answer []map[string]any
		known := true
		for _, part := range got.Contents[0].Parts {
			if part.InlineData == nil {
				continue
			}
			data, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
			assert.NoError(t, err)
			known = known && part.InlineData.MimeType != "image/gif"
			sent = append(sent, string(data))
			answer = append(answer, map[string]any{"file": len(sent), "title": "about " + string(data[:min(len(data), 20)])})
		}
		ai.models = append(ai.models, strings.TrimSuffix(path.Base(r.URL.Path), ":generateContent"))
		ai.requests = append(ai.requests, sent)
		if ai.asked != nil {
			ai.asked()
		}
		switch {
		case ai.status != 0:
			w.WriteHeader(ai.status)
			_, _ = io.WriteString(w, `{"error":{"status":"RESOURCE_EXHAUSTED","message":"used up"}}`)
		case !known:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"status":"INVALID_ARGUMENT","message":"Unsupported MIME type: image/gif"}}`)
		default:
			text, _ := json.Marshal(answer)
			_, _ = w.Write(said(t, string(text)))
		}
	}))
	t.Cleanup(ai.Close)
	return ai
}

func (ai *fakeAI) sent() []string {
	var all []string
	for _, request := range ai.requests {
		all = append(all, request...)
	}
	return all
}

type testDescriber struct {
	*describer
	t      *testing.T
	config *config.Eduba
}

// describeTree describes the files of a node that has a folder with tree.
func describeTree(t *testing.T, ai *fakeAI, tree map[string]string) testDescriber {
	t.Helper()
	api := newAPI(t)
	own := inventoryOf(t, api, File{Cid: addTree(t, api, tree), Name: "All"})
	settings := &config.Eduba{AI: config.EdubaAI{Endpoint: config.NewOptionalString(ai.URL + "/")}}
	d := newDescriber(own, dssync.MutexWrap(datastore.NewMapDatastore()), func() config.Eduba { return *settings })
	require.NoError(t, SetAIKey(t.Context(), d.ds, *settings, " secret\n"))
	return testDescriber{describer: d, t: t, config: settings}
}

func (d testDescriber) status() AIStatus {
	d.t.Helper()
	status, err := ReadAIStatus(d.t.Context(), d.ds, *d.config)
	require.NoError(d.t, err)
	return status
}

func (d testDescriber) run(times int) AIStatus {
	d.t.Helper()
	for range times {
		require.NoError(d.t, d.sync(d.t.Context()))
	}
	return d.status()
}

func TestDescribe(t *testing.T) {
	ai := newFakeAI(t)
	long := strings.Repeat("long text ", maxSentText)
	tree := map[string]string{
		"empty.txt":       "",
		"program":         "\x7fELF\x00\x01",
		"archive.pdf":     zipHead + "says it is a PDF",
		"picture":         pngHead + "picture",
		"video.mov":       pngHead + strings.Repeat("x", maxSentSize),
		"long.csv":        long,
		"site/index.html": "<html>home",
		"site/app.js":     "script",
	}
	for i := range 2 * maxAtOnce {
		tree[fmt.Sprintf("notes/%d.txt", i)] = fmt.Sprintf("note %d", i)
	}
	d := describeTree(t, ai, tree)
	status := d.run(6)

	want := []string{pngHead + "picture", long[:maxSentText], "<html>home"}
	for i := range 2 * maxAtOnce {
		want = append(want, fmt.Sprintf("note %d", i))
	}
	assert.ElementsMatch(t, want, ai.sent(), "every file is sent once, and only those the AI can read")
	assert.LessOrEqual(t, len(ai.requests), 4)
	assert.Equal(t, AIStatus{
		Active:    true,
		Endpoint:  ai.URL,
		Files:     len(tree),
		Described: len(want),
		NameOnly:  len(tree) - len(want),
	}, status)
	assert.True(t, status.done())

	t.Run("nothing is sent again after a restart", func(t *testing.T) {
		before := len(ai.requests)
		again := newDescriber(d.own, d.ds, d.settings)
		status := testDescriber{describer: again, t: t, config: d.config}.run(2)
		assert.Len(t, ai.requests, before)
		assert.Equal(t, len(want), status.Described)
	})
}

// The first answer can take minutes on a slow connection.
func TestDescribeReportsBeforeTheFirstAnswer(t *testing.T) {
	ai := newFakeAI(t)
	d := describeTree(t, ai, map[string]string{"a.txt": "a", "b.txt": "b"})
	var before AIStatus
	ai.asked = func() { before = d.status() }
	after := d.run(1)
	assert.Equal(t, 2, before.Files)
	assert.Zero(t, before.Described)
	assert.Equal(t, 2, after.Described)
}

func TestDescribeWithARefusedFile(t *testing.T) {
	ai := newFakeAI(t)
	d := describeTree(t, ai, map[string]string{"a.txt": "a", "b.gif": gifHead, "c.txt": "c", "d.txt": "d"})
	status := d.run(8)
	assert.Equal(t, 3, status.Described)
	assert.Equal(t, 1, status.NameOnly)
	assert.Empty(t, status.Problem)

	t.Run("another model gets to see it", func(t *testing.T) {
		before := len(ai.requests)
		d.config.AI.Model = config.NewOptionalString("another")
		d.run(1)
		assert.Equal(t, [][]string{{gifHead}}, ai.requests[before:before+1])
		assert.Equal(t, "another", ai.models[before])
	})
}

func TestDescribeAgainForANewerVersion(t *testing.T) {
	ai := newFakeAI(t)
	d := describeTree(t, ai, map[string]string{"a.txt": "a", "b.gif": gifHead})
	own, err := d.own.list(t.Context())
	require.NoError(t, err)
	old := Description{Title: "old"}
	for _, file := range own {
		require.NoError(t, putJSON(t.Context(), d.ds, describedKey.ChildString(file.cid.String()), outcome{Description: old}))
	}

	ai.asked = func() {
		if len(ai.requests) == 1 {
			assert.Zero(t, d.status().Described, "the status shows how far it is")
		}
	}
	assert.Equal(t, 2, d.run(6).Described)
	stored, err := outcomes(t.Context(), d.ds)
	require.NoError(t, err)
	for _, file := range own {
		want := old // stays without a new answer
		if file.path == "All/a.txt" {
			want = Description{Title: "about a"}
		}
		assert.Equal(t, want, stored[file.cid].Description, file.path)
	}

	sent := len(ai.requests)
	d.run(2)
	assert.Len(t, ai.requests, sent, "every file is sent again only once")
}

func TestDescribeStopsSendingARefusedKind(t *testing.T) {
	ai := newFakeAI(t)
	tree := map[string]string{"a.txt": "a"}
	for i := range 30 {
		tree[fmt.Sprintf("%d.gif", i)] = fmt.Sprintf("%s%d", gifHead, i)
	}
	d := describeTree(t, ai, tree)
	status := d.run(20)
	assert.Equal(t, 1, status.Described)
	assert.Equal(t, 30, status.NameOnly)
	assert.LessOrEqual(t, len(ai.requests), 10)

	stored, err := outcomes(t.Context(), d.ds)
	require.NoError(t, err)
	assert.Len(t, stored, 1+maxRefusals, "files that were not sent get another chance after a restart")
}

func TestDescribeWaits(t *testing.T) {
	ai := newFakeAI(t)
	ai.status = http.StatusTooManyRequests
	d := describeTree(t, ai, map[string]string{"a.txt": "a", "b.txt": "b", "c.txt": "c", "d.txt": "d"})
	status := d.run(5)
	assert.Len(t, ai.requests, 1, "no requests during the pause")
	assert.Equal(t, "used up", status.Problem)
	assert.True(t, status.Active)
	assert.Zero(t, status.NameOnly, "a limit says nothing about the files")

	d.pausedUntil = time.Time{}
	d.run(1)
	require.Len(t, ai.requests, 2)
	assert.Len(t, ai.requests[1], 2, "less is sent the next time")
	assert.Equal(t, 2*minPause, d.pause)

	t.Run("a key that is entered again is tried at once", func(t *testing.T) {
		ai.status = 0
		require.NoError(t, SetAIKey(t.Context(), d.ds, *d.config, "secret"))
		status := d.run(1)
		assert.Equal(t, 4, status.Described)
		assert.Empty(t, status.Problem)
	})
}

// When nothing works, the files are not the reason and have to stay for later.
func TestDescribeWithAWrongSetup(t *testing.T) {
	for name, status := range map[string]int{"wrong key": http.StatusForbidden, "refuses everything": http.StatusRequestEntityTooLarge} {
		t.Run(name, func(t *testing.T) {
			ai := newFakeAI(t)
			ai.status = status
			d := describeTree(t, ai, map[string]string{"a.txt": "a", "b.txt": "b", "c.txt": "c", "d.txt": "d", "e.txt": "e"})
			got := d.run(20)
			assert.NotEmpty(t, got.Problem)
			assert.Zero(t, got.NameOnly)
			assert.Equal(t, maxPause, d.pause)
			assert.LessOrEqual(t, len(ai.requests), 3)
		})
	}
}

// Whoever can change the config must not get the key by naming their address.
func TestKeyStaysWithItsAddress(t *testing.T) {
	ai, other := newFakeAI(t), newFakeAI(t)
	d := describeTree(t, ai, map[string]string{"a.txt": "a"})
	d.config.AI.Endpoint = config.NewOptionalString(other.URL)
	status := d.run(2)
	assert.Empty(t, other.requests)
	assert.False(t, status.Active)
	assert.NotEmpty(t, status.Problem)
}

func TestAIKey(t *testing.T) {
	ai := newFakeAI(t)
	d := describeTree(t, ai, map[string]string{"a.txt": "a"})
	require.Error(t, SetAIKey(t.Context(), d.ds, *d.config, " \n"))

	require.NoError(t, RemoveAIKey(t.Context(), d.ds))
	assert.False(t, d.run(2).Active)
	assert.Empty(t, ai.requests)

	require.NoError(t, SetAIKey(t.Context(), d.ds, *d.config, "secret"))
	d.config.Search = config.False
	status := d.run(2)
	assert.False(t, status.Active)
	assert.NotEmpty(t, status.Problem)
	assert.Empty(t, ai.requests, "nothing is described that cannot be searched")
	require.Error(t, SetAIKey(t.Context(), d.ds, *d.config, "secret"))
}

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

func TestRemovingTheKeyEndsARequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ds := dssync.MutexWrap(datastore.NewMapDatastore())
		require.NoError(t, SetAIKey(t.Context(), ds, config.Eduba{}, "secret"))
		d := newDescriber(nil, ds, func() config.Eduba { return config.Eduba{} })
		var err error
		d.setup, err = d.current(t.Context())
		require.NoError(t, err)
		d.client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			assert.NoError(t, RemoveAIKey(t.Context(), ds))
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}

		start := time.Now()
		require.NoError(t, d.describe(t.Context(), []sentFile{{name: "a.txt", kind: "text/plain", data: []byte("a")}}))
		assert.LessOrEqual(t, time.Since(start), askInterval)
		assert.Empty(t, d.problem)
	})
}

func TestMediaType(t *testing.T) {
	for head, want := range map[string]string{
		"%PDF-1.7":                 "application/pdf",
		"<!DOCTYPE html><html>":    "text/html",
		`{"some":"json"}`:          "text/plain",
		pngHead:                    "image/png",
		"RIFF\x00\x00\x00\x00WAVE": "audio/wav",
		"OggS\x00":                 "audio/ogg",
		"ID3":                      "audio/mpeg",
		zipHead:                    "",
		"\x1F\x8B\x08":             "",
		"\x7fELF\x00\x01":          "",
		"\x00\x01\x02\x03":         "",
	} {
		assert.Equal(t, want, mediaType([]byte(head)), "%q", head)
	}
}
