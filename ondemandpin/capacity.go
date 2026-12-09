package ondemandpin

import (
	"cmp"
	"context"
	"slices"
	"time"

	peer "github.com/libp2p/go-libp2p/core/peer"
)

// A node at its storage limit holds on to the content that matters most.
// Content gives way only to content that ranks above it, and only when that
// makes enough room.
//
// Below the limit a threshold decides about copies that the network has to
// spare. Under it the node keeps them all. Above it, room is tight: the node
// releases them after the grace period, and frees their space to see when it
// is back below the threshold.

// CollectWith sets how the checker frees the space of blocks that nothing
// pins. Until it is set the checker gives up nothing to make room.
func (c *Checker) CollectWith(collect func(context.Context) error) {
	c.collect.Store(&collect)
}

// rank orders content by how long the node holds on to it: what ranks lowest
// goes first. Content with more copies than the target is on its way out and
// ranks lowest, whoever it belongs to. Above that, what this node added
// itself ranks above what it took from other nodes, and within both, fewer
// other copies rank higher.
func (c *Checker) rank(from peer.ID, copies int) int {
	if copies > c.replicationMax {
		return 0
	}
	rank := c.replicationMax + 1 - copies
	if from == "" {
		rank += c.replicationMax + 1
	}
	return rank
}

// claim is the rank of content the node is about to take.
func (c *Checker) claim(rec *Record) int {
	return c.rank(rec.From, rec.LastProviderCount)
}

// standing is the rank of content the node holds. It counts on no other copy
// after a failed check, and on none as the holder closest to the content:
// every other holder may give way to that one, so it does not give way too.
func (c *Checker) standing(rec *Record) int {
	if rec.FailureCount > 0 || rec.CloserProviders == 0 {
		return c.rank(rec.From, 0)
	}
	return c.rank(rec.From, rec.LastProviderCount)
}

// usage returns what the repo holds and the limit for it. Without a limit,
// or without an answer, limited is false.
func (c *Checker) usage(ctx context.Context) (used, limit uint64, limited bool) {
	if c.storage == nil {
		return 0, 0, false
	}
	used, limit, err := c.storage.StorageUsage(ctx)
	if err != nil {
		log.Warnw("failed to check storage usage, proceeding without a limit", "error", err)
		return 0, 0, false
	}
	return used, limit, limit > 0
}

// spares names the reason why the node keeps a surplus copy for now, and is
// empty when the copy is to be released. With a threshold the node has room
// for every copy until the threshold is reached, and for what it added
// itself until it has to make room.
func (c *Checker) spares(ctx context.Context, rec *Record) string {
	switch {
	case c.unpinThreshold == 0:
		return ""
	case rec.From == "":
		return "own-content"
	case !c.tight(ctx):
		return "room-left"
	}
	return ""
}

// tight reports whether the repo has reached the threshold. A node without
// a storage limit never does.
func (c *Checker) tight(ctx context.Context) bool {
	used, limit, limited := c.usage(ctx)
	return limited && used >= limit/100*c.unpinThreshold
}

// shortBy returns how many bytes extra more would go over the storage limit.
func (c *Checker) shortBy(ctx context.Context, extra uint64) uint64 {
	used, limit, limited := c.usage(ctx)
	if !limited || used+extra <= limit {
		return 0
	}
	return used + extra - limit
}

// admit reports whether the node has room for the content of rec, if need be
// after it gave up content that ranks below it.
func (c *Checker) admit(ctx context.Context, rec *Record) (bool, error) {
	if _, _, limited := c.usage(ctx); !limited {
		return true, nil
	}
	// What is on the node already takes no further room. Not so for content
	// that was turned away before: what is here of that is a leftover.
	measure := c.pins.Missing
	if rec.LastResult == "storage-limit" {
		measure = c.pins.Size
	}
	need, err := measure(ctx, rec.Cid)
	if err != nil {
		return false, err
	}
	return need == 0 || c.makeRoom(ctx, c.claim(rec), need), nil
}

// trim runs after checks. It frees the space of the surplus copies they
// released, and brings a node that is above its storage limit back below it,
// as far as content that ranks below the best it holds allows.
func (c *Checker) trim(ctx context.Context) {
	if !c.canGiveUp() {
		return
	}
	c.collectReleased(ctx)
	if c.shortBy(ctx, 0) == 0 {
		return
	}
	held, err := c.held(ctx)
	if err != nil || len(held) == 0 {
		return
	}
	c.makeRoom(ctx, c.standing(&held[len(held)-1]), 0)
}

// makeRoom reports whether extra more bytes fit below the storage limit, if
// need be after the node gave up content that ranks below bar.
func (c *Checker) makeRoom(ctx context.Context, bar int, extra uint64) bool {
	c.roomMu.Lock()
	defer c.roomMu.Unlock()

	short := c.shortBy(ctx, extra)
	if short == 0 {
		return true
	}
	if !c.canGiveUp() {
		return false
	}

	// What nothing pins goes before anything that is pinned.
	if c.collectDue() {
		if short = c.reclaim(ctx, extra); short == 0 {
			return true
		}
	}
	if !c.giveUp(ctx, bar, short) {
		return false
	}
	return c.reclaim(ctx, extra) == 0
}

// canGiveUp says whether the checker may unpin and collect to make room.
func (c *Checker) canGiveUp() bool {
	return c.makeRoomEnabled && c.unpinEnabled && !c.dryRun && c.collect.Load() != nil
}

// collectReleased frees the space of surplus copies that were unpinned
// with a threshold. Until then the repo is as full as before, and the node
// would go on releasing.
func (c *Checker) collectReleased(ctx context.Context) {
	c.roomMu.Lock()
	defer c.roomMu.Unlock()

	if c.unpinThreshold == 0 || !c.collectDue() || !c.released.Swap(false) {
		return
	}
	c.reclaim(ctx, 0)
}

// collectDue spaces out the collecting of garbage, which walks every pin.
func (c *Checker) collectDue() bool {
	return c.now().Sub(c.collectedAt) >= stableCheckMultiplier*c.checkInterval
}

// reclaim collects garbage and returns how many bytes extra more would still
// go over the limit.
func (c *Checker) reclaim(ctx context.Context, extra uint64) uint64 {
	if err := (*c.collect.Load())(ctx); err != nil {
		log.Warnw("collecting garbage failed", "error", err)
	}
	c.collectedAt = c.now()
	return c.shortBy(ctx, extra)
}

// giveUp unpins held content that ranks below bar, lowest first, until short
// bytes are let go. It gives up nothing when that much is not there.
func (c *Checker) giveUp(ctx context.Context, bar int, short uint64) bool {
	held, err := c.held(ctx)
	if err != nil {
		log.Warnw("failed to list held content", "error", err)
		return false
	}

	var going []Record
	var sum uint64
	for _, rec := range held {
		if sum >= short || c.standing(&rec) >= bar {
			break
		}
		size, err := c.pins.Size(ctx, rec.Cid)
		if err != nil {
			log.Warnw("failed to size held content", "cid", rec.Cid, "error", err)
			continue
		}
		going = append(going, rec)
		sum += size
	}
	if sum < short {
		return false
	}
	for i := range going {
		c.letGo(ctx, &going[i])
	}
	return true
}

// letGo unpins rec to make room. Its registration stays, so the node takes
// the content again once it is needed and fits.
func (c *Checker) letGo(ctx context.Context, rec *Record) {
	if err := c.pins.Unpin(ctx, rec.Cid); err != nil {
		log.Warnw("failed to unpin for room", "cid", rec.Cid, "error", err)
		return
	}
	log.Infow("unpinned to make room", "cid", rec.Cid, "providers", rec.LastProviderCount)
	c.stopProviding(ctx, rec.Cid)

	rec.LastAboveTarget = time.Time{}
	rec.UnpinAt = time.Time{}
	rec.LastResult = "storage-limit"
	c.scheduleNext(rec, rec.LastResult)
	c.saveRecord(ctx, rec)
}

// held returns the records of the content the checker has pinned, in the
// order in which the node gives it up.
func (c *Checker) held(ctx context.Context) ([]Record, error) {
	pinned, err := c.pins.Held(ctx, OnDemandPinName)
	if err != nil {
		return nil, err
	}
	records, err := c.store.List(ctx)
	if err != nil {
		return nil, err
	}

	held := slices.DeleteFunc(records, func(rec Record) bool { return !pinned.Has(rec.Cid) })
	slices.SortStableFunc(held, func(a, b Record) int {
		return cmp.Or(
			cmp.Compare(c.standing(&a), c.standing(&b)),
			// among equals the farthest holder lets go first, as for unpinning
			cmp.Compare(b.CloserProviders, a.CloserProviders),
		)
	})
	return held, nil
}
