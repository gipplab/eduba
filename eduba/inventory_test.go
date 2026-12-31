package eduba

import (
	"strings"
	"testing"

	"github.com/ipfs/boxo/files"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/ipfs/kubo/core/coreapi"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/core/coreiface/options"
	coremock "github.com/ipfs/kubo/core/mock"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const missingCid = "bafkreifzjut3te2nhyekklss27nh3k72ysco7y32koao5eei66wof36n5e"

func newAPI(t *testing.T) coreiface.CoreAPI {
	t.Helper()
	node, err := coremock.NewMockNode()
	require.NoError(t, err)
	t.Cleanup(func() { _ = node.Close() })
	api, err := coreapi.NewCoreAPI(node)
	require.NoError(t, err)
	return api
}

// addTree adds files under the paths they have as keys.
func addTree(t *testing.T, api coreiface.CoreAPI, tree map[string]string) cid.Cid {
	t.Helper()
	var folder func(prefix string) files.Node
	folder = func(prefix string) files.Node {
		entries := make(map[string]files.Node)
		for name, content := range tree {
			rest, ok := strings.CutPrefix(name, prefix)
			if !ok {
				continue
			}
			if first, _, nested := strings.Cut(rest, "/"); nested {
				entries[first] = folder(prefix + first + "/")
			} else {
				entries[rest] = files.NewBytesFile([]byte(content))
			}
		}
		return files.NewMapDirectory(entries)
	}
	added, err := api.Unixfs().Add(t.Context(), folder(""), options.Unixfs.CidVersion(1), options.Unixfs.RawLeaves(true))
	require.NoError(t, err)
	return added.RootCid()
}

func addFileFor(t *testing.T, api coreiface.CoreAPI, content string) cid.Cid {
	t.Helper()
	added, err := addFile(t.Context(), api, []byte(content))
	require.NoError(t, err)
	return added.RootCid()
}

// inventoryOf is an inventory of a node that has registered files.
func inventoryOf(t *testing.T, api coreiface.CoreAPI, registered ...File) *inventory {
	t.Helper()
	store := ondemandpin.NewStore(dssync.MutexWrap(datastore.NewMapDatastore()))
	for _, file := range registered {
		require.NoError(t, store.AddFrom(t.Context(), file.Cid, file.Name, ""))
	}
	own, err := newInventory(api, store)
	require.NoError(t, err)
	return own
}

func listed(t *testing.T, own *inventory) (paths []string) {
	t.Helper()
	found, err := own.list(t.Context())
	require.NoError(t, err)
	for _, file := range found {
		assert.NotZero(t, file.size, file.path)
		paths = append(paths, file.path)
	}
	return paths
}

func TestInventory(t *testing.T) {
	api := newAPI(t)
	folder := addTree(t, api, map[string]string{
		"106590.pdf":    "one",
		"deep/er/x.txt": "two",
		"deep/copy.pdf": "one",
	})
	single := addFileFor(t, api, "single")

	t.Run("files in folders are listed once", func(t *testing.T) {
		own := inventoryOf(t, api, File{Cid: folder, Name: "Papers"}, File{Cid: single, Name: "notes.txt"})
		assert.ElementsMatch(t, []string{"Papers/106590.pdf", "Papers/deep/er/x.txt", "notes.txt"}, listed(t, own))
		assert.True(t, own.complete)
	})

	t.Run("a folder without a name", func(t *testing.T) {
		own := inventoryOf(t, api, File{Cid: folder})
		assert.ElementsMatch(t, []string{"106590.pdf", "deep/er/x.txt"}, listed(t, own))
	})

	t.Run("a slash in a name is not a folder", func(t *testing.T) {
		assert.Equal(t, []string{"AC DC.mp3"}, listed(t, inventoryOf(t, api, File{Cid: single, Name: "AC/DC.mp3"})))
	})

	t.Run("missing content is not listed and not waited for", func(t *testing.T) {
		own := inventoryOf(t, api, File{Cid: cid.MustParse(missingCid), Name: "gone"}, File{Cid: single, Name: "here"})
		assert.Equal(t, []string{"here"}, listed(t, own))
		assert.False(t, own.complete)
	})

	t.Run("a new registration is listed at once", func(t *testing.T) {
		own := inventoryOf(t, api)
		assert.Empty(t, listed(t, own))
		require.NoError(t, own.store.AddFrom(t.Context(), single, "new", ""))
		assert.Equal(t, []string{"new"}, listed(t, own))
	})
}

func TestInventoryOfAWebsite(t *testing.T) {
	api := newAPI(t)
	site := addTree(t, api, map[string]string{
		"index.html":    "<html>home",
		"about/us.HTML": "<html>us",
		"js/app.js":     "code",
		"logo.png":      "logo",
	})
	found, err := inventoryOf(t, api, File{Cid: site, Name: "Site"}).list(t.Context())
	require.NoError(t, err)
	assets := make(map[string]bool)
	for _, file := range found {
		assets[file.path] = file.asset
	}
	assert.Equal(t, map[string]bool{
		"Site/index.html":    false,
		"Site/about/us.HTML": false,
		"Site/js/app.js":     true,
		"Site/logo.png":      true,
	}, assets)
}
