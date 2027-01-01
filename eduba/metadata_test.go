package eduba

import (
	"slices"
	"strings"
	"testing"

	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetadata(t *testing.T) {
	ctx := t.Context()
	ds := dssync.MutexWrap(datastore.NewMapDatastore())
	store := ondemandpin.NewStore(ds)
	file, folder := cid.MustParse(missingCid), MarkerCid
	current := func() Description {
		t.Helper()
		said, err := CurrentMetadata(ctx, store, ds, file)
		require.NoError(t, err)
		return said
	}
	index := func() Index {
		t.Helper()
		index, err := newIndex(ctx, store, ds, []IndexedFile{{Cid: file, Path: "a.txt"}})
		require.NoError(t, err)
		return index
	}

	about := Description{Source: "https://example.org", License: "CC BY 4.0"}
	require.NoError(t, SetMetadata(ctx, store, ds, folder, Description{Title: "replaced"}))
	require.NoError(t, SetMetadata(ctx, store, ds, folder, about))
	require.NoError(t, SetMetadata(ctx, store, ds, file, Description{Title: " On\nrain "}))
	assert.Equal(t, Description{Title: "On rain"}, current())

	ai := Description{Title: "Rain", Keywords: []string{"weather"}, Source: "10.1234/rain", License: "MIT"}
	require.NoError(t, putJSON(ctx, ds, describedKey.ChildString(file.String()), outcome{Description: ai, Version: answerVersion}))
	completed := ai
	completed.Title = "On rain"
	assert.Equal(t, completed, current(), "an AI fills in what is missing")
	assert.Equal(t, Metadata{file: completed, folder: about}, index().Metadata)
	assert.Empty(t, index().Files[0].Description)

	// also if the AI described it for an older version
	require.NoError(t, putJSON(ctx, ds, describedKey.ChildString(file.String()), outcome{Description: ai}))
	completed.License = ""
	require.NoError(t, SetMetadata(ctx, store, ds, file, completed))
	assert.Equal(t, completed, current(), "what is cleared then stays cleared")
	assert.Equal(t, completed, index().Metadata[file])

	require.NoError(t, RemoveMetadata(ctx, ds, file))
	assert.Equal(t, ai, current())
	assert.Equal(t, ai, index().Files[0].Description)
	assert.NotContains(t, index().Metadata, file)
}

func TestMetadataHasLimits(t *testing.T) {
	ds := dssync.MutexWrap(datastore.NewMapDatastore())
	set := func(title, source, license string, keywords ...string) error {
		return SetMetadata(t.Context(), ondemandpin.NewStore(ds), ds, MarkerCid, Description{Title: title, Keywords: keywords, Source: source, License: license})
	}
	long := func(length int) string { return strings.Repeat("ä", length) }
	require.NoError(t, set(long(maxTitleLength), long(maxSourceLength), long(maxLicenseLength), long(maxKeywordLength)))
	require.ErrorContains(t, set(long(maxTitleLength+1), "", ""), "title")
	require.ErrorContains(t, set("", long(maxSourceLength+1), ""), "source")
	require.ErrorContains(t, set("", "", long(maxLicenseLength+1)), "license")
	require.ErrorContains(t, set("", "", "", long(maxKeywordLength+1)), "keyword")
	require.ErrorContains(t, set("", "", "", slices.Repeat([]string{"a"}, maxKeywords+1)...), "keywords")
}
