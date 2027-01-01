package ondemandpin

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ipfs/go-cid"
	peer "github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// node is a checker with a storage limit and a target of 3 other copies.
type node struct {
	*Checker
	t       *testing.T
	store   *Store
	routing *mockRouting
	disk    *mockPins
	clock   *fakeClock
	other   peer.ID // a node that content was taken from
}

func newNode(t *testing.T, limit uint64) *node {
	t.Helper()
	checker, store, r, p, clock, _ := newTestChecker(t)
	p.limit = limit
	checker.storage = p
	checker.replicationMin, checker.replicationMax = 3, 3
	checker.makeRoomEnabled = true
	checker.CollectWith(p.collect)
	return &node{Checker: checker, t: t, store: store, routing: r, disk: p, clock: clock, other: test.RandPeerIDFatal(t)}
}

// spare lets the node hold content that four other nodes hold as well, one
// more than the target asks for.
func (n *node) spare(name string, size uint64, from peer.ID) cid.Cid {
	n.t.Helper()
	c := n.hold(name, size, from, 4)
	n.routing.setProviders(c, providers(4)...)
	return c
}

// wait lets more time pass than any holder waits before it unpins.
func (n *node) wait() {
	n.clock.Advance(30 * 24 * time.Hour)
}

// hold lets the node hold content that it took from the given node, or added
// itself, and of which it counted that many other copies. With other copies
// around, the node is not the closest of the holders.
func (n *node) hold(name string, size uint64, from peer.ID, copies int) cid.Cid {
	n.t.Helper()
	ctx := n.t.Context()
	c := n.register(name, size, from)
	n.disk.set(c, OnDemandPinName)

	rec := mustGet(n.t, n.store, c)
	rec.LastCheckedAt = n.now()
	rec.LastProviderCount = copies
	rec.CloserProviders = min(copies, 1)
	require.NoError(n.t, n.store.Update(ctx, rec))
	return c
}

func (n *node) register(name string, size uint64, from peer.ID) cid.Cid {
	n.t.Helper()
	c := testCID(n.t, name)
	n.disk.mu.Lock()
	n.disk.sizes[c] = size
	n.disk.mu.Unlock()
	require.NoError(n.t, n.store.AddFrom(n.t.Context(), c, name, from))
	return c
}

// offer registers content with the given number of copies on other nodes and
// lets the checker decide on it.
func (n *node) offer(name string, size uint64, from peer.ID, copies int) cid.Cid {
	n.t.Helper()
	c := n.register(name, size, from)
	n.routing.setProviders(c, providers(copies)...)
	n.check(c)
	return c
}

func (n *node) check(c cid.Cid) {
	n.t.Helper()
	n.checkRecord(n.t.Context(), mustGet(n.t, n.store, c), true)
}

func (n *node) holds(c cid.Cid) bool {
	return n.disk.isPinned(c)
}

func TestRank(t *testing.T) {
	n := newNode(t, 0)
	own := peer.ID("")

	// from what goes first to what stays the longest
	order := []int{
		n.rank(n.other, 3),
		n.rank(n.other, 2),
		n.rank(n.other, 1),
		n.rank(n.other, 0),
		n.rank(own, 3),
		n.rank(own, 2),
		n.rank(own, 1),
		n.rank(own, 0),
	}
	assert.IsIncreasing(t, order)

	// what the node releases anyway goes before all of that
	assert.Less(t, n.rank(own, 4), order[0])
	assert.Equal(t, n.rank(own, 4), n.rank(n.other, 9))
}

func TestStandingCountsOnNoOtherCopy(t *testing.T) {
	n := newNode(t, 0)
	last := n.rank(n.other, 0)

	closest := &Record{From: n.other, LastProviderCount: 2}
	assert.Equal(t, last, n.standing(closest), "the closest holder is the one the others give way to")

	unknown := &Record{From: n.other, LastProviderCount: 2, CloserProviders: 1, FailureCount: 1}
	assert.Equal(t, last, n.standing(unknown), "a failed check says nothing about the copies")

	missed := &Record{From: n.other, LastProviderCount: 1, CloserProviders: 1, Sightings: make([]Sighting, 3)}
	assert.Equal(t, n.rank(n.other, 1), n.standing(missed), "only the copies that the last check found count")

	backed := &Record{From: n.other, LastProviderCount: 2, CloserProviders: 1}
	assert.Equal(t, n.rank(n.other, 2), n.standing(backed))
}

// Content that is on the node already takes no further room, so the limit
// does not keep the node from pinning it.
func TestCheckerPinsWhatIsOnTheNodeAtTheLimit(t *testing.T) {
	n := newNode(t, 100)
	n.makeRoomEnabled = false
	n.hold("held", 100, "", 0)

	upload := n.register("upload", 50, "")
	n.disk.loose[upload] = struct{}{}
	n.check(upload)

	assert.True(t, n.holds(upload))
	assert.Equal(t, "pinned", mustGet(t, n.store, upload).LastResult)
}

// What has to be fetched has to fit, by its size.
func TestCheckerFetchesOnlyWhatFits(t *testing.T) {
	n := newNode(t, 100)
	n.makeRoomEnabled = false
	held := n.hold("held", 60, n.other, 3)

	large := n.offer("large", 50, "", 0)
	assert.False(t, n.holds(large))
	assert.Equal(t, "storage-limit", mustGet(t, n.store, large).LastResult)

	small := n.offer("small", 40, "", 0)
	assert.True(t, n.holds(small))

	assert.True(t, n.holds(held), "nothing is given up while making room is off")
	assert.Zero(t, n.disk.collections)
}

// What the node fetched of content to learn its size does not make that
// content fit at the next check.
func TestCheckerTurnsAwayAgainWhatDidNotFit(t *testing.T) {
	n := newNode(t, 100)
	n.hold("held", 60, "", 0)

	large := n.offer("large", 50, "", 0)
	require.False(t, n.holds(large))

	n.disk.loose[large] = struct{}{}
	n.check(large)
	assert.False(t, n.holds(large))
}

// slowPins takes a while for every fetch and counts them.
type slowPins struct {
	*mockPins
	fetches atomic.Int32
}

func (p *slowPins) Pin(ctx context.Context, c cid.Cid, name string, report func(uint64)) error {
	p.fetches.Add(1)
	time.Sleep(time.Minute)
	return p.mockPins.Pin(ctx, c, name, report)
}

// Checks that run side by side do not count on the same room.
func TestCheckerKeepsRoomForDownloads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNode(t, 100)
		pins := &slowPins{mockPins: n.disk}
		n.pins = pins
		for _, name := range []string{"a", "b", "c", "d"} {
			n.register(name, 40, n.other)
		}

		n.checkAll(t.Context())
		assert.Equal(t, int32(2), pins.fetches.Load())
		assert.Empty(t, n.downloads)
	})
}

func TestDownloadLeftAndExcess(t *testing.T) {
	d := &download{total: 100, need: 60}
	for _, step := range []struct{ seen, left, excess uint64 }{{0, 60, 0}, {40, 60, 0}, {70, 30, 0}, {100, 0, 0}, {150, 0, 50}} {
		d.seen.Store(step.seen)
		assert.Equal(t, step.left, d.left(), "after %d bytes", step.seen)
		assert.Equal(t, step.excess, d.excess(), "after %d bytes", step.seen)
	}
}

// No held content is given up for what a fetch adds beyond the stated size.
func TestExcessOfADownloadIsItsOwn(t *testing.T) {
	n := newNode(t, 100)
	held := n.hold("held", 90, n.other, 1)
	n.hold("own", 5, "", 1)
	large := n.register("large", 80, n.other)
	n.disk.set(large, "")
	d := &download{total: 1}
	d.seen.Store(80)
	n.begin(large, d)

	n.trim(t.Context())
	assert.True(t, n.holds(held))
	assert.True(t, n.tooLarge(t.Context(), d))
}

// Content that is larger than its links state is held to the limit as well.
func TestCheckerDoesNotCountOnTheStatedSize(t *testing.T) {
	n := newNode(t, 100)
	pins := &slowPins{mockPins: n.disk}
	own := n.hold("own", 60, "", 1)
	understate := func(name string, size uint64) cid.Cid {
		c := n.register(name, size, n.other)
		n.disk.stated[c] = 1
		return c
	}

	small := understate("small", 30)
	n.check(small)
	assert.True(t, n.holds(small), "it fits all the same")

	synctest.Test(t, func(t *testing.T) {
		n.pins = pins
		large := understate("large", 80)
		n.check(large)
		assert.False(t, n.holds(large))
		rec := mustGet(t, n.store, large)
		assert.Equal(t, "storage-limit", rec.LastResult)
		assert.Equal(t, uint64(80), rec.Seen)

		require.NoError(t, n.disk.collect(t.Context()))
		n.check(large)
		assert.Equal(t, int32(1), pins.fetches.Load(), "it is not fetched again without room")
	})
	assert.True(t, n.holds(own))
}

// What a fetch leaves behind that did not fit goes at once and before anything
// held, even right after a collection.
func TestCheckerClearsUpAfterAFetchThatDidNotFit(t *testing.T) {
	n := newNode(t, 100)
	fetch := func(name string, size uint64) (used uint64) {
		c := n.register(name, size, n.other)
		n.disk.stated[c] = 1
		n.collectedAt = n.now()
		n.checkAll(t.Context())
		assert.False(t, n.holds(c))
		used, _, _ = n.usage(t.Context())
		return used
	}
	assert.Zero(t, fetch("too large", 120))

	own, theirs := n.hold("own", 20, "", 1), n.hold("theirs", 70, n.other, 1)
	assert.Equal(t, uint64(90), fetch("large", 80))
	assert.True(t, n.holds(own))
	assert.True(t, n.holds(theirs))
}

// Files of other nodes go before the node's own, and within both the ones
// with the most other copies go first.
func TestCheckerMakesRoomInOrder(t *testing.T) {
	n := newNode(t, 40)
	three := n.hold("three copies", 10, n.other, 3)
	one := n.hold("one copy", 10, n.other, 1)
	last := n.hold("last copy", 10, n.other, 0)
	own := n.hold("own with two copies", 10, "", 2)

	upload := n.offer("upload", 20, "", 0)
	assert.True(t, n.holds(upload))
	assert.False(t, n.holds(three))
	assert.False(t, n.holds(one))
	assert.True(t, n.holds(last), "no more is given up than the room that is needed")
	assert.True(t, n.holds(own))

	rec := mustGet(t, n.store, three)
	assert.Equal(t, "storage-limit", rec.LastResult)
	assert.Equal(t, n.now().Add(2*n.checkInterval), rec.NextCheckAt)

	second := n.offer("second upload", 10, "", 0)
	assert.True(t, n.holds(second))
	assert.False(t, n.holds(last), "the last copy of another node's file goes before any own file")
	assert.True(t, n.holds(own))

	// content gives way only to content that ranks above it
	theirs := n.offer("their last copy", 10, n.other, 0)
	assert.False(t, n.holds(theirs))
	equal := n.offer("own with two copies too", 10, "", 2)
	assert.False(t, n.holds(equal))
	assert.True(t, n.holds(own))
}

// Among holders that could all give way, the farthest from the content goes
// first, as it does when surplus copies are unpinned.
func TestCheckerGivesUpFarthestFirst(t *testing.T) {
	ctx := t.Context()
	n := newNode(t, 20)
	near := n.hold("near", 10, n.other, 3)
	far := n.hold("far", 10, n.other, 3)

	rec := mustGet(t, n.store, far)
	rec.CloserProviders = 3
	require.NoError(t, n.store.Update(ctx, rec))

	n.offer("upload", 10, "", 0)
	assert.False(t, n.holds(far))
	assert.True(t, n.holds(near))
}

func TestCheckerGivesUpNothingThatDoesNotMakeEnoughRoom(t *testing.T) {
	n := newNode(t, 40)
	theirs := n.hold("theirs", 10, n.other, 3)
	n.hold("own last copy", 30, "", 0)

	upload := n.offer("upload", 20, "", 0)
	assert.False(t, n.holds(upload))
	assert.True(t, n.holds(theirs))
}

// What nothing pins goes before anything that is pinned.
func TestCheckerCollectsBeforeItGivesUp(t *testing.T) {
	n := newNode(t, 40)
	theirs := n.hold("theirs", 20, n.other, 3)
	garbage := testCID(t, "garbage")
	n.disk.sizes[garbage] = 20
	n.disk.loose[garbage] = struct{}{}

	upload := n.offer("upload", 20, "", 0)
	assert.True(t, n.holds(upload))
	assert.True(t, n.holds(theirs))
	assert.Equal(t, 1, n.disk.collections)

	// and not again for every file that does not fit
	n.offer("next upload", 30, n.other, 3)
	assert.Equal(t, 1, n.disk.collections)
}

func TestCheckerDoesNotMakeRoom(t *testing.T) {
	for name, off := range map[string]func(*Checker){
		"while unpin is disabled":  func(c *Checker) { c.unpinEnabled = false },
		"in a dry run":             func(c *Checker) { c.dryRun = true },
		"without a way to collect": func(c *Checker) { c.collect.Store(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, 20)
			off(n.Checker)
			theirs := n.hold("theirs", 20, n.other, 3)

			upload := n.offer("upload", 20, "", 0)
			assert.False(t, n.holds(upload))
			assert.True(t, n.holds(theirs))
			assert.Zero(t, n.disk.collections)
		})
	}
}

// A node that got above its limit, as by an upload, comes back below it at
// the cost of what ranks below the best it holds.
func TestCheckerTrimsAboveTheLimit(t *testing.T) {
	ctx := t.Context()
	n := newNode(t, 40)
	three := n.hold("three copies", 10, n.other, 3)
	last := n.hold("last copy", 10, n.other, 0)
	upload := n.hold("upload", 30, "", 0)

	n.trim(ctx)
	assert.False(t, n.holds(three))
	assert.True(t, n.holds(last))
	assert.True(t, n.holds(upload))

	// the last copy of another node's file goes for an own file as well
	second := n.hold("second upload", 10, "", 0)
	n.trim(ctx)
	assert.False(t, n.holds(last))

	// nothing ranks below the best that is left, so it all stays
	n.limit(10)
	n.trim(ctx)
	assert.True(t, n.holds(upload))
	assert.True(t, n.holds(second))
}

// With a threshold the node keeps a copy that the network has to spare for as
// long as it has room, however long the surplus lasts.
func TestCheckerKeepsSurplusBelowTheThreshold(t *testing.T) {
	for name, limit := range map[string]uint64{
		"with room left":          100,
		"without a storage limit": 0,
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, limit)
			n.unpinThreshold = 70
			spare := n.spare("spare", 60, n.other)

			n.check(spare)
			rec := mustGet(t, n.store, spare)
			assert.Equal(t, "room-left", rec.LastResult)
			assert.Zero(t, rec.UnpinAt, "no grace period runs while there is room")

			n.wait()
			n.check(spare)
			assert.True(t, n.holds(spare))
		})
	}
}

// Above the threshold the node unpins surplus copies after the grace period.
// It frees their space, and stops once that brought it below the threshold.
func TestCheckerReleasesSurplusAboveTheThreshold(t *testing.T) {
	n := newNode(t, 100)
	n.unpinThreshold = 70
	first := n.spare("first", 40, n.other)
	second := n.spare("second", 40, n.other)

	n.check(first)
	n.check(second)
	assert.Equal(t, "grace", mustGet(t, n.store, first).LastResult)
	assert.Equal(t, "grace", mustGet(t, n.store, second).LastResult)

	n.wait()
	n.check(first)
	assert.False(t, n.holds(first))
	n.trim(t.Context())
	assert.Equal(t, 1, n.disk.collections)

	n.check(second)
	assert.True(t, n.holds(second))
	assert.Equal(t, "room-left", mustGet(t, n.store, second).LastResult)
}

// What the node added itself stays above the threshold as well. It goes when
// the node has to make room.
func TestCheckerKeepsOwnSurplusUntilItMakesRoom(t *testing.T) {
	n := newNode(t, 100)
	n.unpinThreshold = 70
	own := n.spare("own", 80, "")
	holdAtRank(n.Checker, n.routing, own, 5, 4)

	n.check(own)
	assert.Equal(t, "own-content", mustGet(t, n.store, own).LastResult)
	n.wait()
	n.check(own)
	assert.True(t, n.holds(own))

	needed := n.offer("needed", 30, n.other, 0)
	assert.True(t, n.holds(needed))
	assert.False(t, n.holds(own))
}

func (n *node) limit(limit uint64) {
	n.disk.mu.Lock()
	defer n.disk.mu.Unlock()
	n.disk.limit = limit
}
