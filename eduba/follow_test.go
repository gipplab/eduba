package eduba

import (
	"testing"
	"time"

	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/boxo/routing/offline"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/core/coreapi"
	coremock "github.com/ipfs/kubo/core/mock"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/routing"
	"github.com/libp2p/go-libp2p/core/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// followTest is a node that lets go at once of what a collection replaced.
type followTest struct {
	*Collaborators
	t *testing.T
}

func newFollowTest(t *testing.T) *followTest {
	t.Helper()
	node, err := coremock.NewMockNode()
	require.NoError(t, err)
	t.Cleanup(func() { _ = node.Close() })
	api, err := coreapi.NewCoreAPI(node)
	require.NoError(t, err)
	ds := dssync.MutexWrap(datastore.NewMapDatastore())
	settings := config.Eduba{DropDelay: *config.NewOptionalDuration(0)}
	f := &followTest{t: t}
	f.Collaborators = NewCollaborators(api, emptyRouter(), node.Pinning, ondemandpin.NewStore(ds), ds, nil, func() config.Eduba { return settings })
	return f
}

func emptyRouter() routing.ValueStore {
	return offline.NewOfflineRouter(dssync.MutexWrap(datastore.NewMapDatastore()), ipns.Validator{})
}

// publish has the name of a collection lead to a folder with files.
func (f *followTest) publish(o *owner, files tree) cid.Cid {
	f.t.Helper()
	folder := addTree(f.t, f.api, files)
	f.lead(o, folder)
	return folder
}

func (f *followTest) lead(o *owner, target cid.Cid) {
	f.t.Helper()
	require.NoError(f.t, f.router.PutValue(f.t.Context(), string(o.name.RoutingKey()), o.sign(f.t, target)))
}

func (f *followTest) follow(o *owner) Collection {
	f.t.Helper()
	live, err := f.Follow(f.t.Context(), o.name, "Papers")
	require.NoError(f.t, err)
	return live
}

// check is what the checker does once it has dealt with an entry.
func (f *followTest) check(target cid.Cid, result string) {
	f.t.Helper()
	entry, err := f.store.Get(f.t.Context(), target)
	require.NoError(f.t, err)
	entry.LastCheckedAt, entry.LastResult = time.Now(), result
	require.NoError(f.t, f.store.Update(f.t.Context(), entry))
}

// entries returns what is registered, and where each entry is from.
func (f *followTest) entries() map[cid.Cid]peer.ID {
	f.t.Helper()
	records, err := f.store.List(f.t.Context())
	require.NoError(f.t, err)
	entries := make(map[cid.Cid]peer.ID)
	for _, rec := range records {
		assert.Equal(f.t, "Papers", rec.Name)
		entries[rec.Cid] = rec.From
	}
	return entries
}

func TestFollow(t *testing.T) {
	f, papers := newFollowTest(t), newOwner(t)
	first := f.publish(papers, tree{"a.txt": "a paper"})
	live := f.follow(papers)
	assert.Equal(t, first, live.Cid)
	assert.NotZero(t, live.Changed)
	assert.Equal(t, map[cid.Cid]peer.ID{first: papers.name.Peer()}, f.entries())
	require.NoError(t, SetMetadata(t.Context(), f.store, f.ds, first, Description{Title: "On rain"}))

	second := f.publish(papers, tree{"a.txt": "a paper", "b.txt": "another"})
	f.followCollections(t.Context())
	assert.Len(t, f.entries(), 2, "the old version stays until the new one is here")
	own, _, err := ReadMetadata(t.Context(), f.store, f.ds)
	require.NoError(t, err)
	assert.Equal(t, Metadata{second: {Title: "On rain"}}, own)

	f.check(second, "storage-limit")
	f.followCollections(t.Context())
	assert.Len(t, f.entries(), 2, "it has no room")
	f.check(second, "pinned")
	f.followCollections(t.Context())
	assert.Equal(t, map[cid.Cid]peer.ID{second: papers.name.Peer()}, f.entries())
}

// A name outlasts its owner, and nobody can turn it back.
func TestFollowKeepsTheName(t *testing.T) {
	f, papers := newFollowTest(t), newOwner(t)
	f.publish(papers, tree{"a.txt": "a paper"})
	outdated := f.router
	second := addTree(t, f.api, tree{"b.txt": "another"})
	f.router = emptyRouter()
	f.lead(papers, second)
	require.Equal(t, second, f.follow(papers).Cid)

	f.router = outdated
	assert.Equal(t, second, f.follow(papers).Cid)

	f.router = emptyRouter()
	_, err := f.Follow(t.Context(), papers.name, "")
	require.Error(t, err, "the owner is gone")
	_, err = lookUp(t.Context(), f.router, papers.name)
	require.Error(t, err, "it was announced a short while ago")
	live, err := readLive(t.Context(), f.ds, papers.name)
	require.NoError(t, err)
	live.Signed = live.Signed.Add(-announceInterval)
	require.NoError(t, saveLive(t.Context(), f.ds, live))
	f.followCollections(t.Context())
	record, err := lookUp(t.Context(), f.router, papers.name)
	require.NoError(t, err)
	assert.Equal(t, live.Record, record)
}

func TestFollowEnds(t *testing.T) {
	f, papers := newFollowTest(t), newOwner(t)
	f.publish(papers, tree{"a.txt": "a paper"})
	before := f.follow(papers)
	second := f.publish(papers, tree{"b.txt": "another"})
	f.follow(papers)
	require.Len(t, f.entries(), 2)

	ended, err := f.Unfollow(t.Context(), papers.name)
	require.NoError(t, err)
	assert.Equal(t, second, ended.Cid)
	assert.Equal(t, map[cid.Cid]peer.ID{second: ""}, f.entries(), "it is a folder of this node now")
	_, err = f.Unfollow(t.Context(), papers.name)
	assert.ErrorIs(t, err, ErrNotLive)

	// a lookup that took longer
	next := before
	next.Cid = f.publish(papers, tree{"c.txt": "a third"})
	require.NoError(t, f.replace(t.Context(), ended, next, "Papers"))
	assert.Len(t, f.entries(), 1)
}

func TestFollowAfterRemoval(t *testing.T) {
	f, papers := newFollowTest(t), newOwner(t)
	f.publish(papers, tree{"a.txt": "a paper"})
	f.follow(papers)
	second := f.publish(papers, tree{"b.txt": "another"})
	f.follow(papers)
	require.NoError(t, f.drop(t.Context(), second))
	f.followCollections(t.Context())
	assert.Empty(t, f.entries(), "the version before goes as well")
	followed, err := f.followed(t.Context())
	require.NoError(t, err)
	assert.Empty(t, followed)

	live := f.follow(papers)
	require.NoError(t, f.drop(t.Context(), second))
	next := live
	next.Cid = f.publish(papers, tree{"c.txt": "a third"})
	require.Error(t, f.replace(t.Context(), live, next, "Papers"), "the user removed it during a lookup")
	assert.Empty(t, f.entries())
	assert.Equal(t, next.Cid, f.follow(papers).Cid, "following it again counts more")
	assert.Len(t, f.entries(), 1)
}

func TestFollowNextToACollaboration(t *testing.T) {
	f, papers, id := newFollowTest(t), newOwner(t), test.RandPeerIDFatal(t)
	require.NoError(t, f.ds.Put(t.Context(), collaboratorsKey.ChildString(id.String()), nil))
	publish := func(files tree) cid.Cid {
		version := f.publish(papers, files)
		require.NoError(t, f.store.AddFrom(t.Context(), version, "Papers", id))
		return version
	}
	publish(tree{"a.txt": "a paper"})
	f.follow(papers)
	second := publish(tree{"b.txt": "another"})
	f.follow(papers)
	f.check(second, "pinned")
	f.follow(papers)
	require.NoError(t, f.Remove(t.Context(), id, true))
	assert.Equal(t, map[cid.Cid]peer.ID{second: papers.name.Peer()}, f.entries())
	assert.Equal(t, second, f.follow(papers).Cid)
}

// What the user took before stays, as an archive does for the owner.
func TestFollowOnAnArchive(t *testing.T) {
	f, papers, letters, id := newFollowTest(t), newOwner(t), newOwner(t), test.RandPeerIDFatal(t)
	own, taken := f.publish(papers, tree{"a.txt": "a paper"}), f.publish(letters, tree{"a.txt": "a letter"})
	require.NoError(t, f.store.AddFrom(t.Context(), own, "Papers", ""))
	require.NoError(t, f.store.AddFrom(t.Context(), taken, "Papers", id))
	require.NoError(t, SetMetadata(t.Context(), f.store, f.ds, own, Description{Title: "On rain"}))
	for _, o := range []*owner{papers, letters} {
		f.follow(o)
		f.publish(o, tree{})
		f.check(f.follow(o).Cid, "pinned")
		f.follow(o)
	}
	empty := addTree(t, f.api, nil)
	assert.Equal(t, map[cid.Cid]peer.ID{own: "", taken: id, empty: papers.name.Peer()}, f.entries())
	described, _, err := ReadMetadata(t.Context(), f.store, f.ds)
	require.NoError(t, err)
	assert.Len(t, described, 2)

	// both collections are empty now, and the entry belongs to the first
	third := f.publish(papers, tree{"c.txt": "a third"})
	f.check(f.follow(papers).Cid, "pinned")
	f.followCollections(t.Context())
	assert.Len(t, f.entries(), 4, "the other one still is")
	assert.Contains(t, f.entries(), third)
}

func TestFollowRefuses(t *testing.T) {
	f, papers := newFollowTest(t), newOwner(t)
	_, err := f.Follow(t.Context(), papers.name, "")
	assert.Error(t, err, "nobody published that")
	f.lead(papers, addFileFor(t, f.api, "a file"))
	_, err = f.Follow(t.Context(), papers.name, "")
	assert.ErrorContains(t, err, "does not lead to a folder")

	own := Collection{Name: newOwner(t).name, Cid: f.publish(papers, tree{"a.txt": "a paper"})}
	require.NoError(t, saveLive(t.Context(), f.ds, own))
	_, err = f.Follow(t.Context(), papers.name, "")
	assert.ErrorIs(t, err, ErrLive)
	_, err = f.Follow(t.Context(), own.Name, "")
	assert.ErrorIs(t, err, ErrOwnCollection)
	_, err = f.Unfollow(t.Context(), own.Name)
	assert.ErrorIs(t, err, ErrNotLive)
	assert.Empty(t, f.entries())
}
