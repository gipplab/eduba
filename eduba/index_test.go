package eduba

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ipfs/go-cid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIndexRoundTrip(t *testing.T) {
	c := cid.MustParse(missingCid)
	files := []IndexedFile{
		{Cid: c, Path: "Papers/1.pdf", Description: Description{Title: "On rain", Keywords: []string{"weather"}}},
		{Cid: c, Path: "Papers/2.pdf"},
	}
	data, err := encodeIndex(files)
	require.NoError(t, err)
	read, err := decodeIndex(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, files, read)
}

func TestDecodeIndex(t *testing.T) {
	decode := func(t *testing.T, text string) ([]IndexedFile, error) {
		var data bytes.Buffer
		w := gzip.NewWriter(&data)
		_, err := w.Write([]byte(text))
		require.NoError(t, err)
		require.NoError(t, w.Close())
		return decodeIndex(&data)
	}

	for name, text := range map[string]string{
		"no CID":    `{"Version":1,"Files":[{"Path":"a"}]}`,
		"no index":  `hello`,
		"too large": strings.Repeat(" ", maxStateSize) + `{"Version":1,"Files":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decode(t, text)
			require.Error(t, err)
		})
	}

	t.Run("unknown version", func(t *testing.T) {
		_, err := decode(t, `{"Version":2,"Files":[]}`)
		require.ErrorIs(t, err, ErrVersion)
	})

	t.Run("not compressed", func(t *testing.T) {
		_, err := decodeIndex(strings.NewReader(`{"Version":1,"Files":[]}`))
		require.Error(t, err)
	})

	t.Run("long texts are cut", func(t *testing.T) {
		text, err := json.Marshal(index{Version: indexVersion, Files: []IndexedFile{{
			Cid:         cid.MustParse(missingCid),
			Description: Description{Title: strings.Repeat("x", 2*maxTitleLength)},
		}}})
		require.NoError(t, err)
		files, err := decode(t, string(text))
		require.NoError(t, err)
		assert.Len(t, files[0].Title, maxTitleLength)
	})
}

func TestTidy(t *testing.T) {
	said := Description{
		Title:    strings.Repeat("ä", 2*maxTitleLength),
		Keywords: []string{"One", "one", "", "  two\n words "},
	}
	for i := range 2 * maxKeywords {
		said.Keywords = append(said.Keywords, fmt.Sprint(i))
	}
	tidied := said.tidy()
	assert.Equal(t, strings.Repeat("ä", maxTitleLength), tidied.Title)
	assert.Len(t, tidied.Keywords, maxKeywords)
	assert.Equal(t, []string{"One", "two words", "0"}, tidied.Keywords[:3])
}

// Other nodes unpack no more than maxStateSize of an index.
func TestIndexHasALimit(t *testing.T) {
	files := make([]IndexedFile, 50_000)
	for i := range files {
		files[i] = IndexedFile{Cid: cid.MustParse(missingCid), Path: fmt.Sprintf("%0200d", i)}
	}
	data, err := encodeIndex(files)
	require.NoError(t, err)
	assert.Less(t, len(data), maxStateSize/4)
	read, err := decodeIndex(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Greater(t, len(read), 20_000)
}

// Versions without an index read the state of a node that has none.
func TestStateWithoutIndex(t *testing.T) {
	data, err := json.Marshal(NewState("", nil))
	require.NoError(t, err)
	assert.JSONEq(t, `{"Version":1,"Files":[]}`, string(data))
}
