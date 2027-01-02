package ondemandpin

import (
	"cmp"
	"context"
	"testing"

	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/libp2p/go-libp2p/core/test"
	mh "github.com/multiformats/go-multihash"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testCID(t *testing.T, data string) cid.Cid {
	t.Helper()
	h, err := mh.Sum([]byte(data), mh.SHA2_256, -1)
	require.NoError(t, err)
	return cid.NewCidV1(cid.Raw, h)
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(dssync.MutexWrap(datastore.NewMapDatastore()))
}

// Add, Get, Remove lifecycle works.
func TestStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	c := testCID(t, "hello")

	require.NoError(t, s.Add(ctx, c))

	rec, err := s.Get(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, c, rec.Cid)

	require.NoError(t, s.Remove(ctx, c))

	_, err = s.Get(ctx, c)
	assert.ErrorIs(t, err, ErrNotRegistered)
}

// AddFrom keeps the display name and the node the CID was taken from.
func TestStoreAddFrom(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	c := testCID(t, "named")
	from := test.RandPeerIDFatal(t)

	require.NoError(t, s.AddFrom(ctx, c, "notes.txt", from))

	rec, err := s.Get(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, "notes.txt", rec.Name)
	assert.Equal(t, from, rec.From)
	assert.Empty(t, rec.Origin)
}

// AddPassedOn also keeps the node that the CID came from one step before.
func TestStoreAddPassedOn(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	c := testCID(t, "passed on")
	from, origin := test.RandPeerIDFatal(t), test.RandPeerIDFatal(t)

	require.NoError(t, s.AddPassedOn(ctx, c, "notes.txt", from, origin))

	rec, err := s.Get(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, from, rec.From)
	assert.Equal(t, origin, rec.Origin)
}

func TestStoreReassign(t *testing.T) {
	s := newTestStore(t)
	c, from := testCID(t, "taken"), test.RandPeerIDFatal(t)
	require.NoError(t, s.AddPassedOn(t.Context(), c, "a name", test.RandPeerIDFatal(t), test.RandPeerIDFatal(t)))
	for _, title := range []string{"", "a title"} {
		require.NoError(t, s.Reassign(t.Context(), c, title, from))
		rec, err := s.Get(t.Context(), c)
		require.NoError(t, err)
		assert.Equal(t, cmp.Or(title, "a name"), rec.Name)
		assert.Equal(t, from, rec.From)
		assert.Empty(t, rec.Origin)
	}
}

// Get on a CID that was never registered returns ErrNotRegistered.
func TestStoreAddMakesTakenContentOwn(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	c := testCID(t, "taken")
	from, origin := test.RandPeerIDFatal(t), test.RandPeerIDFatal(t)

	require.NoError(t, s.AddPassedOn(ctx, c, "theirs.txt", from, origin))
	assert.ErrorIs(t, s.AddFrom(ctx, c, "", origin), ErrAlreadyRegistered)
	checked := mustGet(t, s, c)

	require.NoError(t, s.AddFrom(ctx, c, "mine.txt", ""))
	assert.ErrorIs(t, s.Add(ctx, c), ErrAlreadyRegistered)

	// a check that began before does not undo it
	checked.LastResult = "pinned"
	require.NoError(t, s.UpdateIfChanged(ctx, checked))

	rec := mustGet(t, s, c)
	assert.Equal(t, "mine.txt", rec.Name)
	assert.Empty(t, rec.From)
	assert.Empty(t, rec.Origin)
	assert.Equal(t, "pinned", rec.LastResult)
}

func TestStoreGetNotRegistered(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	_, err := s.Get(ctx, testCID(t, "never-registered"))
	assert.ErrorIs(t, err, ErrNotRegistered)
}

// List returns all registered records.
func TestStoreList(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	require.NoError(t, s.Add(ctx, testCID(t, "a")))
	require.NoError(t, s.Add(ctx, testCID(t, "b")))

	records, err := s.List(ctx)
	require.NoError(t, err)
	assert.Len(t, records, 2)
}

func TestStoreOnRemove(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	c := testCID(t, "watched")

	_, err := s.OnRemove(ctx, c, func() {})
	assert.ErrorIs(t, err, ErrNotRegistered)

	calls := 0
	for range 2 {
		require.NoError(t, s.Add(ctx, c))
		stop, err := s.OnRemove(ctx, c, func() { calls++ })
		require.NoError(t, err)
		require.NoError(t, s.Remove(ctx, c))
		stop()
	}
	assert.Equal(t, 2, calls)

	require.NoError(t, s.Add(ctx, c))
	require.NoError(t, s.Remove(ctx, c))
	assert.Equal(t, 2, calls, "nothing is called after stop")
}

func TestStoreUpdateDoesNotResurrect(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	c := testCID(t, "gone")

	require.NoError(t, s.Add(ctx, c))
	rec, err := s.Get(ctx, c)
	require.NoError(t, err)

	require.NoError(t, s.Remove(ctx, c))
	err = s.Update(ctx, rec)
	assert.ErrorIs(t, err, ErrNotRegistered)

	_, err = s.Get(ctx, c)
	assert.ErrorIs(t, err, ErrNotRegistered)
}

func TestUpdateIfChangedSkipsIdenticalWrites(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	c := testCID(t, "stable")

	require.NoError(t, s.Add(ctx, c))
	rec := mustGet(t, s, c)
	rec.LastResult = "deadband"
	require.NoError(t, s.UpdateIfChanged(ctx, rec))
	require.NoError(t, s.UpdateIfChanged(ctx, rec))

	got := mustGet(t, s, c)
	assert.Equal(t, "deadband", got.LastResult)
}

// What the checker has not decided on is the content a garbage collection
// has to leave alone.
func TestStoreUndecided(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	fresh, failed, decided, fetching := testCID(t, "fresh"), testCID(t, "failed"), testCID(t, "decided"), testCID(t, "fetching")
	for _, c := range []cid.Cid{fresh, failed, decided, fetching} {
		require.NoError(t, s.Add(ctx, c))
	}

	rec, err := s.Get(ctx, failed)
	require.NoError(t, err)
	rec.LastCheckedAt, rec.FailureCount = s.now(), 1
	require.NoError(t, s.Update(ctx, rec))

	for _, c := range []cid.Cid{decided, fetching} {
		rec, err = s.Get(ctx, c)
		require.NoError(t, err)
		rec.LastCheckedAt, rec.LastResult = s.now(), "deadband"
		require.NoError(t, s.Update(ctx, rec))
	}
	stop, err := s.OnRemove(ctx, fetching, func() {})
	require.NoError(t, err)

	undecided, err := s.Undecided(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []cid.Cid{fresh, failed, fetching}, undecided)

	stop()
	undecided, err = s.Undecided(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []cid.Cid{fresh, failed}, undecided)
}
