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
	index := Index{
		Version: indexVersion,
		Files: []IndexedFile{
			{Cid: c, Path: "Papers/1.pdf", Description: Description{Title: "On rain", Keywords: []string{"weather"}}},
			{Cid: c, Path: "Papers/2.pdf"},
		},
		Metadata: map[cid.Cid]Description{c: {Title: "On snow", License: "CC0 1.0"}},
	}
	data, err := encodeIndex(index)
	require.NoError(t, err)
	read, err := decodeIndex(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, index, read)
}

func TestDecodeIndex(t *testing.T) {
	decode := func(t *testing.T, text string) (Index, error) {
		var data bytes.Buffer
		w := gzip.NewWriter(&data)
		_, err := w.Write([]byte(text))
		require.NoError(t, err)
		require.NoError(t, w.Close())
		return decodeIndex(&data)
	}

	for name, text := range map[string]string{
		"no CID":      `{"Version":1,"Files":[{"Path":"a"}]}`,
		"invalid CID": `{"Version":1,"Files":[],"Metadata":{"a":{"Title":"b"}}}`,
		"no index":    `hello`,
		"too large":   strings.Repeat(" ", maxStateSize) + `{"Version":1,"Files":[]}`,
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
		c, long := cid.MustParse(missingCid), Description{Title: strings.Repeat("x", 2*maxTitleLength), Source: strings.Repeat("x", 2*maxSourceLength)}
		text, err := json.Marshal(Index{
			Version:  indexVersion,
			Files:    []IndexedFile{{Cid: c, Description: long}},
			Metadata: map[cid.Cid]Description{c: long},
		})
		require.NoError(t, err)
		index, err := decode(t, string(text))
		require.NoError(t, err)
		assert.Len(t, index.Files[0].Title, maxTitleLength)
		assert.Len(t, index.Metadata[c].Title, maxTitleLength)
		assert.Len(t, index.Metadata[c].Source, maxSourceLength)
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
	metadata := map[cid.Cid]Description{MarkerCid: {License: "CC0 1.0"}}
	data, err := encodeIndex(Index{Version: indexVersion, Files: files, Metadata: metadata})
	require.NoError(t, err)
	assert.Less(t, len(data), maxStateSize/4)
	read, err := decodeIndex(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Greater(t, len(read.Files), 20_000)
	assert.Equal(t, metadata, read.Metadata)

	metadata[MarkerCid] = Description{License: strings.Repeat("x", maxStateSize)}
	_, err = encodeIndex(Index{Version: indexVersion, Files: files[:1], Metadata: metadata})
	require.Error(t, err)
}

// Versions without an index read the state of a node that has none.
func TestStateWithoutIndex(t *testing.T) {
	data, err := json.Marshal(NewState("", nil))
	require.NoError(t, err)
	assert.JSONEq(t, `{"Version":1,"Files":[]}`, string(data))
}
