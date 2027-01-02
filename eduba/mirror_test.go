package eduba

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/boxo/path"
	"github.com/ipfs/boxo/routing/offline"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTitled(t *testing.T) {
	for _, tt := range []struct{ name, title, want string }{
		{"106590.pdf", "On rain", "On rain.pdf"},
		{"106590.pdf", "Rain.pdf", "Rain.pdf"},
		{"106590.pdf", "", "106590.pdf"},
		{"106590.7z", "On rain", "On rain.7z"},
		{"106590.geojson", "On rain", "On rain.geojson"},
		{"dist", "Paddle", "Paddle"},
		{"Version 1.2", "Paddle", "Paddle"},
		{"St. Gallen", "Paddle", "Paddle"},
		{"", "Paddle", "Paddle"},
	} {
		assert.Equal(t, tt.want, titled(tt.name, Description{Title: tt.title}), tt.name)
	}
}

// mirrorTest is a node that takes files from others, which it has all seen.
type mirrorTest struct {
	*Collaborators
	t        *testing.T
	settings *config.Eduba
}

func newMirrorTest(t *testing.T) mirrorTest {
	ds, settings := dssync.MutexWrap(datastore.NewMapDatastore()), &config.Eduba{}
	router := offline.NewOfflineRouter(ds, ipns.Validator{})
	c := NewCollaborators(newAPI(t), router, nil, ondemandpin.NewStore(ds), ds, nil, func() config.Eduba { return *settings })
	return mirrorTest{Collaborators: c, t: t, settings: settings}
}

func (m mirrorTest) file(content string) cid.Cid { return addFileFor(m.t, m.api, content) }

// publishes has a node publish files and an index.
func (m mirrorTest) publishes(id peer.ID, index Index, files ...File) State {
	m.t.Helper()
	index.Version = indexVersion
	data, err := encodeIndex(index)
	require.NoError(m.t, err)
	return m.saw(id, State{Version: stateVersion, Name: "a node", Files: files, Index: m.file(string(data))})
}

func (m mirrorTest) saw(id peer.ID, state State) State {
	m.t.Helper()
	data, err := json.Marshal(state)
	require.NoError(m.t, err)
	state, err = readState(m.t.Context(), m.api, path.FromCid(m.file(string(data))))
	require.NoError(m.t, err)
	require.NoError(m.t, m.see(m.t.Context(), id, state))
	m.mirrorIndex(m.t.Context(), id, state)
	return state
}

func (m mirrorTest) take(id peer.ID, targets ...cid.Cid) {
	m.t.Helper()
	for _, target := range targets {
		require.NoError(m.t, m.Take(m.t.Context(), id, target, "a name"))
	}
}

func (m mirrorTest) names() map[cid.Cid]string {
	m.t.Helper()
	records, err := m.store.List(m.t.Context())
	require.NoError(m.t, err)
	names := make(map[cid.Cid]string)
	for _, rec := range records {
		names[rec.Cid] = rec.Name
	}
	return names
}

func (m mirrorTest) metadata() (own, mirrored Metadata) {
	m.t.Helper()
	own, mirrored, err := ReadMetadata(m.t.Context(), m.store, m.ds)
	require.NoError(m.t, err)
	return own, mirrored
}

func (m mirrorTest) kept() []peer.ID {
	m.t.Helper()
	require.NoError(m.t, m.tidyMirror(m.t.Context()))
	kept, err := m.ids(m.t.Context(), mirroredKey)
	require.NoError(m.t, err)
	return kept
}

func TestTake(t *testing.T) {
	m, source := newMirrorTest(t), test.RandPeerIDFatal(t)
	folder, paper, plain, inside := MarkerCid, m.file("a paper"), m.file("a note"), m.file("a page")
	index := Index{
		Version: indexVersion,
		Files: []IndexedFile{
			{Cid: inside, Path: "dist/index.html", Description: Description{Title: "Front page"}},
			{Cid: paper, Path: "106590.pdf", Description: Description{Title: "On rain"}},
			{Cid: plain, Path: "notes.txt"},
		},
		Metadata: Metadata{folder: {Title: "Paddle", License: "MIT"}},
	}
	m.publishes(source, index, File{Cid: folder, Name: "dist"}, File{Cid: paper, Name: "106590.pdf"}, File{Cid: plain, Name: "notes.txt"})
	m.take(source, folder, paper, plain)
	require.ErrorIs(t, m.Take(t.Context(), source, folder, ""), ondemandpin.ErrAlreadyRegistered)
	assert.Equal(t, map[cid.Cid]string{folder: "Paddle", paper: "On rain.pdf", plain: "notes.txt"}, m.names())

	self, err := selfID(t.Context(), m.api)
	require.NoError(t, err)
	require.ErrorIs(t, m.Take(t.Context(), self, inside, ""), ErrSelf)

	t.Run("what is said about the files comes along", func(t *testing.T) {
		own, mirrored := m.metadata()
		assert.Empty(t, own)
		assert.Equal(t, Metadata{folder: {Title: "Paddle", License: "MIT"}, paper: {Title: "On rain"}}, mirrored)
		said, err := CurrentMetadata(t.Context(), m.store, m.ds, inside)
		require.NoError(t, err)
		assert.Equal(t, "Front page", said.Title, "also about a file in the folder")
	})

	t.Run("the user has the last word", func(t *testing.T) {
		require.NoError(t, SetMetadata(t.Context(), m.store, m.ds, folder, Description{Title: "Paddle 2"}))
		own, mirrored := m.metadata()
		assert.Equal(t, Metadata{folder: {Title: "Paddle 2"}}, own, "the license was cleared")
		assert.NotContains(t, mirrored, folder)
		require.NoError(t, RemoveMetadata(t.Context(), m.ds, folder))
		_, mirrored = m.metadata()
		assert.Equal(t, "Paddle", mirrored[folder].Title)
	})

	t.Run("the index stays while the node is out of reach", func(t *testing.T) {
		read, err := m.Index(t.Context(), source, false)
		require.NoError(t, err)
		assert.Equal(t, index, read)
	})

	t.Run("files of a node that is gone go by their title", func(t *testing.T) {
		require.NoError(t, m.clear(t.Context(), seenKey))
		m.take(source, inside)
		assert.Equal(t, "Front page.html", m.names()[inside])
		unknown := test.RandPeerIDFatal(t)
		other := m.file("other")
		m.take(unknown, other)
		assert.Equal(t, "a name", m.names()[other])
	})
}

// The node that publishes the index cannot be asked here.
func TestCachedIndex(t *testing.T) {
	m, source := newMirrorTest(t), test.RandPeerIDFatal(t)
	file := m.file("a file")
	publish := func(title string) {
		index := Index{Files: []IndexedFile{{Cid: file, Path: "a.txt", Description: Description{Title: title}}}}
		m.publishes(source, index, File{Cid: file, Name: "a.txt"})
	}
	title := func(cached bool) string {
		t.Helper()
		index, err := m.Index(t.Context(), source, cached)
		require.NoError(t, err)
		return index.Files[0].Title
	}

	publish("first")
	assert.Equal(t, "first", title(true))
	_, err := m.Index(t.Context(), source, false)
	require.Error(t, err)
	m.take(source, file)
	assert.Equal(t, "first", title(false), "this node mirrors it by now")

	m.settings.Search = config.False // and no longer does
	publish("second")
	assert.Equal(t, "second", title(true))
	var stored sighting
	key := seenKey.ChildString(source.String())
	require.NoError(t, getJSON(t.Context(), m.ds, key, &stored))
	stored.Asked = stored.Asked.Add(-2 * followInterval)
	require.NoError(t, putJSON(t.Context(), m.ds, key, stored))
	assert.Equal(t, "first", title(true), "that was too long ago")
}

// A node has a say only about what was taken from it.
func TestMirrorOfTwoNodes(t *testing.T) {
	m, first, second := newMirrorTest(t), test.RandPeerIDFatal(t), test.RandPeerIDFatal(t)
	own, fromFirst, fromSecond := m.file("own"), m.file("first"), m.file("second")
	everything := func(title string) Index {
		return Index{Metadata: Metadata{own: {Title: title}, fromFirst: {Title: title}, fromSecond: {Title: title}}}
	}
	m.publishes(first, everything("says the first"), File{Cid: fromFirst, Name: "1"})
	m.publishes(second, everything("says the second"), File{Cid: fromSecond, Name: "2"})
	require.NoError(t, m.store.AddFrom(t.Context(), own, "mine", ""))
	m.take(first, fromFirst)
	m.take(second, fromSecond)

	_, mirrored := m.metadata()
	assert.Equal(t, Metadata{fromFirst: {Title: "says the first"}, fromSecond: {Title: "says the second"}}, mirrored)
	said, err := CurrentMetadata(t.Context(), m.store, m.ds, own)
	require.NoError(t, err)
	assert.Empty(t, said)

	// both publish the same now, and one of them goes
	m.publishes(first, everything("the same"), File{Cid: fromFirst, Name: "1"})
	m.publishes(second, everything("the same"), File{Cid: fromSecond, Name: "2"})
	require.NoError(t, m.store.Remove(t.Context(), fromFirst))
	assert.Equal(t, []peer.ID{second}, m.kept(), "the index goes with the last file from there")
	_, mirrored = m.metadata()
	assert.Equal(t, Metadata{fromSecond: {Title: "the same"}}, mirrored)

	m.settings.Search = config.False
	assert.Empty(t, m.kept(), "Eduba.Search switches it off")
	m.publishes(second, everything("later"), File{Cid: fromSecond, Name: "2"})
	assert.Empty(t, m.kept())
}

// An index that nobody has must not hold up the files, and what others said must
// not crowd out the files of this node.
func TestMirrorOfAHostileNode(t *testing.T) {
	m, source := newMirrorTest(t), test.RandPeerIDFatal(t)
	target := m.file("a file")
	limit := indexTimeout
	indexTimeout = 50 * time.Millisecond
	state := m.saw(source, State{Version: stateVersion, Files: []File{{Cid: target, Name: "a.txt"}}, Index: cid.MustParse(missingCid)})
	require.NoError(t, m.mirror(t.Context(), source, state))
	assert.Equal(t, "a.txt", m.names()[target])
	indexTimeout = limit

	long := make(Metadata)
	var files []File
	for i := range 1000 {
		c := m.file(strings.Repeat("x", i+1))
		long[c] = Description{Source: strings.Repeat("<", maxSourceLength)}
		files = append(files, File{Cid: c})
	}
	require.NoError(t, m.mirror(t.Context(), source, m.publishes(source, Index{Metadata: long}, append(files, File{Cid: target})...)))
	index, err := newIndex(t.Context(), m.store, m.ds, []IndexedFile{{Cid: MarkerCid, Path: "mine"}})
	require.NoError(t, err)
	assert.Len(t, index.Files, 1)
	assert.Empty(t, index.Metadata)
}
