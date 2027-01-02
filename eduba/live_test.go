package eduba

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/boxo/keystore"
	"github.com/ipfs/boxo/mfs"
	"github.com/ipfs/boxo/path"
	pin "github.com/ipfs/boxo/pinning/pinner"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	ipld "github.com/ipfs/go-ipld-format"
	"github.com/ipfs/kubo/core"
	"github.com/ipfs/kubo/core/coreapi"
	"github.com/ipfs/kubo/core/coreiface/options"
	"github.com/ipfs/kubo/core/corerepo"
	coremock "github.com/ipfs/kubo/core/mock"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/ipfs/kubo/repo"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tree has the content of files by their paths.
type tree = map[string]string

// liveTest has one live collection, called Papers, which the checker has pinned.
type liveTest struct {
	*Collections
	t     *testing.T
	node  *core.IpfsNode
	first cid.Cid
	name  ipns.Name
}

func newLiveTest(t *testing.T, files tree) liveTest {
	t.Helper()
	node, err := coremock.NewMockNode()
	require.NoError(t, err)
	t.Cleanup(func() { _ = node.Close() })
	node.Repo.(*repo.Mock).K = keystore.NewMemKeystore()
	api, err := coreapi.NewCoreAPI(node)
	require.NoError(t, err)
	ds := dssync.MutexWrap(datastore.NewMapDatastore())
	l := liveTest{Collections: NewCollections(api, node.Blockstore, node.Pinning, ondemandpin.NewStore(ds), ds, nil), t: t, node: node}
	l.first = l.folder(files)
	l.pinAs(ondemandpin.OnDemandPinName, l.first)
	live, err := l.Add(t.Context(), l.first, "Papers", "", false)
	require.NoError(t, err)
	l.name = live.Name
	return l
}

func (l liveTest) folder(files tree) cid.Cid { return addTree(l.t, l.api, files) }

func (l liveTest) put(to string, source path.Path) Collection {
	l.t.Helper()
	live, err := l.Put(l.t.Context(), l.name, to, []path.Path{source})
	require.NoError(l.t, err)
	return live
}

func (l liveTest) putAll(files tree) Collection {
	l.t.Helper()
	return l.put("", path.FromCid(l.folder(files)))
}

func (l liveTest) drop(files ...string) Collection {
	l.t.Helper()
	live, err := l.Drop(l.t.Context(), l.name, files)
	require.NoError(l.t, err)
	return live
}

func (l liveTest) live() Collection {
	l.t.Helper()
	live, err := l.get(l.t.Context(), l.name)
	require.NoError(l.t, err)
	return live
}

func (l liveTest) describe(c cid.Cid, title string) {
	l.t.Helper()
	require.NoError(l.t, SetMetadata(l.t.Context(), l.store, l.ds, c, Description{Title: title}))
}

// titles returns how the user described files and folders.
func (l liveTest) titles() map[cid.Cid]string {
	l.t.Helper()
	own, _, err := ReadMetadata(l.t.Context(), l.store, l.ds)
	require.NoError(l.t, err)
	titles := make(map[cid.Cid]string)
	for c, said := range own {
		titles[c] = said.Title
	}
	return titles
}

// entries returns what is registered, and under which name.
func (l liveTest) entries() map[cid.Cid]string {
	l.t.Helper()
	records, err := l.store.List(l.t.Context())
	require.NoError(l.t, err)
	names := make(map[cid.Cid]string)
	for _, rec := range records {
		names[rec.Cid] = rec.Name
	}
	return names
}

func (l liveTest) pinAs(name string, c cid.Cid) {
	l.t.Helper()
	require.NoError(l.t, l.api.Pin().Add(l.t.Context(), path.FromCid(c), options.Pin.Name(name)))
}

// pinned returns the name of the recursive pin of c, which is empty without one.
func (l liveTest) pinned(c cid.Cid) string {
	l.t.Helper()
	found, err := l.pins.CheckIfPinnedWithType(l.t.Context(), pin.Recursive, true, c)
	require.NoError(l.t, err)
	return found[0].Name
}

func (l liveTest) collectGarbage() {
	l.t.Helper()
	require.NoError(l.t, corerepo.GarbageCollect(l.node, l.t.Context()))
}

func (l liveTest) goOffline() {
	l.t.Helper()
	api, err := l.api.WithOptions(options.Api.Offline(true))
	require.NoError(l.t, err)
	l.api = api
}

func TestLiveCollectionChanges(t *testing.T) {
	l := newLiveTest(t, tree{"a.txt": "a", "2025/b.txt": "b"})
	l.describe(l.first, "My papers")
	more := path.FromCid(l.folder(tree{"a.txt": "another a", "c/d.txt": "d"}))

	// a folder without a name gives what is in it
	second := l.folder(tree{"a.txt": "another a", "2025/b.txt": "b", "c/d.txt": "d"})
	assert.Equal(t, second, l.put("", more).Cid, "the same as a folder that is added anew")
	assert.Equal(t, map[cid.Cid]string{second: "Papers"}, l.entries())
	assert.Equal(t, map[cid.Cid]string{second: "My papers"}, l.titles())
	assert.Equal(t, ondemandpin.OnDemandPinName, l.pinned(second))
	assert.Empty(t, l.pinned(l.first))

	file, err := path.Join(more, "c", "d.txt")
	require.NoError(t, err)
	l.put("2025/new", file)
	third := l.drop("a.txt", "/c")
	assert.Equal(t, l.folder(tree{"2025/b.txt": "b", "2025/new/d.txt": "d"}), third.Cid)
	assert.Equal(t, third, l.put("2025/new", file), "nothing changed")
}

func TestLiveCollectionArchive(t *testing.T) {
	l := newLiveTest(t, tree{"a.txt": "a"})
	_, err := l.Archive(t.Context(), l.name)
	require.NoError(t, err)
	second := l.putAll(tree{"b.txt": "b"})
	assert.False(t, second.Archived)
	both := map[cid.Cid]string{l.first: "Papers", second.Cid: "Papers"}
	assert.Equal(t, both, l.entries())

	// back at the archive, which the next change does not take along
	again := l.drop("b.txt")
	assert.Equal(t, l.first, again.Cid)
	assert.True(t, again.Archived)
	l.putAll(tree{"b.txt": "b"})
	assert.Equal(t, both, l.entries())
}

// Somebody may have the link to an archive, so it does not go with the first change.
func TestLiveCollectionOnAnArchive(t *testing.T) {
	for name, tt := range map[string]struct {
		from           peer.ID
		replace, stays bool
	}{
		"added here":              {stays: true},
		"taken from another node": {from: test.RandPeerIDFatal(t), stays: true},
		"to be replaced":          {replace: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLiveTest(t, tree{"a.txt": "a"})
			archive := l.folder(tree{"b.txt": "b"})
			require.NoError(t, l.store.AddFrom(t.Context(), archive, "Archive", tt.from))
			l.describe(archive, "An archive")
			live, err := l.Add(t.Context(), archive, "", "", tt.replace)
			require.NoError(t, err)
			assert.Equal(t, tt.stays, live.Archived)
			live, err = l.Put(t.Context(), live.Name, "", []path.Path{path.FromCid(l.first)})
			require.NoError(t, err)

			entries := map[cid.Cid]string{l.first: "Papers", live.Cid: "Archive"}
			titles := map[cid.Cid]string{live.Cid: "An archive"}
			if tt.stays {
				entries[archive], titles[archive] = "Archive", "An archive"
			}
			assert.Equal(t, entries, l.entries())
			assert.Equal(t, titles, l.titles())
		})
	}
}

// An entry that has the same files as a version stays as it was.
func TestLiveCollectionMeetsAnEntry(t *testing.T) {
	l := newLiveTest(t, tree{"a.txt": "a"})
	entry := l.folder(tree{"a.txt": "a", "b.txt": "b"})
	require.NoError(t, l.store.AddFrom(t.Context(), entry, "Taken", test.RandPeerIDFatal(t)))
	l.pinAs("of the user", entry)
	l.describe(l.first, "My papers")
	l.describe(entry, "Theirs")

	assert.Equal(t, entry, l.putAll(tree{"b.txt": "b"}).Cid)
	l.drop("a.txt")
	assert.Equal(t, "Taken", l.entries()[entry])
	assert.Equal(t, "Theirs", l.titles()[entry])
	assert.Equal(t, "of the user", l.pinned(entry))
}

// Uploads are pinned until they are in the collection, by folders of their own.
func TestLiveCollectionUploads(t *testing.T) {
	l := newLiveTest(t, tree{"a.txt": "a"})
	ctx := t.Context()
	uploads := func() int {
		t.Helper()
		pinned, err := ondemandpin.PinsNamed(ctx, l.pins, uploadPinName)
		require.NoError(t, err)
		return pinned.Len()
	}

	all := l.folder(tree{"a.txt": "another a"})
	require.Equal(t, all, l.put("", path.FromCid(all)).Cid, "it replaces all that is there")
	assert.Equal(t, ondemandpin.OnDemandPinName, l.pinned(all))
	some := l.folder(tree{"b.txt": "b"})
	l.pinAs("of the user", some)
	l.put("", path.FromCid(some))
	assert.Equal(t, "of the user", l.pinned(some))
	_, err := l.Put(ctx, l.name, "a.txt", []path.Path{path.FromCid(some)})
	require.ErrorContains(t, err, "not a folder")
	assert.Zero(t, uploads())

	// whoever else has pinned it can let go of it in the meantime
	node, err := l.api.Dag().Get(ctx, some)
	require.NoError(t, err)
	_, err = l.protect(ctx, []ipld.Node{node})
	require.NoError(t, err)
	require.NoError(t, l.api.Pin().Rm(ctx, path.FromCid(some)))
	l.collectGarbage()
	l.goOffline()
	require.NoError(t, merkledag.FetchGraph(ctx, some, l.api.Dag()))

	assert.Equal(t, 1, uploads())
	require.NoError(t, l.releaseUnfinished(ctx))
	assert.Zero(t, uploads())
}

// A node that is full can give up its copy of a collection, but nobody else has
// what is added to it.
func TestLiveCollectionThatWasGivenUp(t *testing.T) {
	l := newLiveTest(t, tree{"a.txt": "a", "b.txt": "b"})
	ctx := t.Context()
	giveUp := func(c cid.Cid) { require.NoError(t, l.api.Pin().Rm(ctx, path.FromCid(c))) }

	giveUp(l.first)
	before, err := l.store.Get(ctx, l.first)
	require.NoError(t, err)
	root, err := l.open(ctx, l.first)
	require.NoError(t, err)
	_, _, err = l.register(ctx, before, root, func(*mfs.Root) error { return nil })
	require.ErrorContains(t, err, "try again", "it went between the preparation and the change")

	next := l.putAll(tree{"c.txt": "c"}).Cid
	l.collectGarbage()
	l.goOffline()
	require.NoError(t, merkledag.FetchGraph(ctx, next, l.api.Dag()), "all of it is here")

	giveUp(next)
	l.collectGarbage()
	_, err = l.Drop(ctx, l.name, []string{"a.txt"})
	require.True(t, ipld.IsNotFound(err), "nobody has it any more: %v", err)
	assert.Equal(t, next, l.live().Cid)
}

// Nothing may pass for missing because it cannot be read right now.
func TestLiveCollectionOutOfReach(t *testing.T) {
	l := newLiveTest(t, tree{"2025/a.txt": "a"})
	source := path.FromCid(l.folder(tree{"b.txt": "b"}))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := l.Put(ctx, l.name, "", []path.Path{path.FromCid(cid.MustParse(missingCid))})
	require.ErrorIs(t, err, context.DeadlineExceeded)

	l.goOffline()
	require.NoError(t, l.node.Blockstore.DeleteBlock(t.Context(), l.folder(tree{"a.txt": "a"})))
	_, err = l.Put(t.Context(), l.name, "2025", []path.Path{source})
	require.True(t, ipld.IsNotFound(err), err)
	assert.Equal(t, l.first, l.live().Cid)
}

func TestLiveCollectionRefuses(t *testing.T) {
	l := newLiveTest(t, tree{"a.txt": "a"})
	ctx, file := t.Context(), addFileFor(t, l.api, "a file")
	_, err := l.Add(ctx, l.folder(tree{"a.txt": "a", "b.txt": "b"}), "Other", "", false)
	require.NoError(t, err)
	before := l.entries()
	put := func(to string, source cid.Cid) error {
		_, err := l.Put(ctx, l.name, to, []path.Path{path.FromCid(source)})
		return err
	}

	_, err = l.Add(ctx, l.first, "", "", false)
	require.ErrorIs(t, err, ErrLive)
	_, err = l.Add(ctx, file, "", "", false)
	require.ErrorContains(t, err, "not a folder")
	require.ErrorIs(t, put("", l.folder(tree{"b.txt": "b"})), ErrLive, "two collections with the same files")
	require.ErrorContains(t, put("", file), "not a folder", "a file without a name")
	_, err = l.Drop(ctx, l.name, []string{"a.txt", "b.txt"})
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = l.Archive(ctx, ipns.NameFromPeer(test.RandPeerIDFatal(t)))
	require.ErrorIs(t, err, ErrNotLive)

	assert.Equal(t, before, l.entries(), "a change happens as a whole or not at all")
	assert.Equal(t, l.first, l.live().Cid)
	assert.Equal(t, ondemandpin.OnDemandPinName, l.pinned(l.first))

	require.NoError(t, ondemandpin.Drop(ctx, l.store, l.pins, l.api.Pin(), l.first))
	require.ErrorIs(t, put("", l.folder(tree{"c.txt": "c"})), ondemandpin.ErrNotRegistered)
	assert.Empty(t, l.pinned(l.first), "a pin would stay for good")
}

func TestLiveCollectionKey(t *testing.T) {
	l := newLiveTest(t, tree{"a.txt": "a"})
	ctx, other := t.Context(), l.folder(tree{"b.txt": "b"})
	for _, key := range []string{"self", "unknown", l.live().Key} {
		_, err := l.Add(ctx, other, "", key, false)
		require.ErrorContains(t, err, "key", key)
	}
	assert.NotContains(t, l.entries(), other)

	key, err := l.api.Key().Generate(ctx, "imported")
	require.NoError(t, err)
	live, err := l.Add(ctx, other, "", "imported", false)
	require.NoError(t, err)
	assert.Equal(t, key.ID(), live.Name.Peer())

	// one that this node follows cannot be taken over on the way
	live.Record = []byte("signed by the owner")
	require.NoError(t, saveLive(ctx, l.ds, live))
	_, err = l.Add(ctx, l.folder(tree{"c.txt": "c"}), "", "imported", false)
	assert.ErrorContains(t, err, "unfollow "+live.Name.String())
}

func TestLiveCollectionName(t *testing.T) {
	l := newLiveTest(t, tree{"a.txt": "a"})
	ctx := t.Context()
	leadsTo := func() cid.Cid {
		t.Helper()
		found, err := l.api.Name().Resolve(ctx, l.name.AsPath().String(), options.Name.Cache(false))
		require.NoError(t, err)
		resolved, _, err := l.api.ResolvePath(ctx, found)
		require.NoError(t, err)
		return resolved.RootCid()
	}

	require.NoError(t, l.publish(ctx))
	assert.Equal(t, l.first, leadsTo())
	next := l.putAll(tree{"b.txt": "b"}).Cid
	require.NoError(t, l.publish(ctx))
	assert.Equal(t, next, leadsTo())

	live := l.live()
	require.NoError(t, l.publish(ctx))
	assert.Equal(t, live, l.live(), "there is nothing to publish")
	live.Signed = time.Now().Add(-liveRenewal)
	require.NoError(t, saveLive(ctx, l.ds, live))
	require.NoError(t, l.publish(ctx))
	assert.WithinDuration(t, time.Now(), l.live().Signed, time.Minute, "renewed in time")

	_, err := l.Remove(ctx, l.name)
	require.NoError(t, err)
	require.NoError(t, l.published(ctx, l.name, next, time.Now()), "it ended while its name was published")
	collections, err := l.List(ctx)
	require.NoError(t, err)
	assert.Empty(t, collections)
	assert.Contains(t, l.entries(), next, "the folder stays")
	keys, err := l.api.Key().List(ctx)
	require.NoError(t, err)
	assert.Len(t, keys, 1, "only that of the node")
}
