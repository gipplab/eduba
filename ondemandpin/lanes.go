package ondemandpin

import (
	"context"
	"slices"

	"github.com/ipfs/go-cid"
	peer "github.com/libp2p/go-libp2p/core/peer"
)

// laneWidth is how many checks of a lane run side by side.
const laneWidth = 8

// A lane is a queue of checks. A slow fetch holds up only the lane it is in,
// so a slow node does not keep the content of the others waiting.
type lane struct {
	from   peer.ID // the node that the content was taken from
	held   bool    // the content is pinned here and needs no fetch
	urgent bool
}

type laneState struct {
	waiting []cid.Cid
	workers int
}

// startUrgent begins the checks that Enqueue asked for.
func (c *Checker) startUrgent(ctx context.Context) {
	c.urgentMu.Lock()
	batch := c.urgent
	c.urgent = nil
	c.urgentMu.Unlock()

	var records []Record
	for _, ci := range batch {
		rec, err := c.store.Get(ctx, ci)
		if err != nil {
			log.Debugw("CID not in store, skipping", "cid", ci, "error", err)
			continue
		}
		records = append(records, *rec)
	}
	c.start(ctx, records, true)
}

// startDue begins the checks that are due.
func (c *Checker) startDue(ctx context.Context) {
	records, err := c.store.List(ctx)
	if err != nil {
		log.Errorw("failed to list on-demand pins", "error", err)
		return
	}
	log.Infow("starting check cycle", "records", len(records))
	c.start(ctx, slices.DeleteFunc(records, func(rec Record) bool {
		return c.now().Before(rec.NextCheckAt)
	}), false)
}

func (c *Checker) start(ctx context.Context, records []Record, urgent bool) {
	if len(records) == 0 {
		return
	}
	held, err := c.pins.Held(ctx, OnDemandPinName)
	if err != nil {
		log.Warnw("failed to list held content, it waits with the rest", "error", err)
		held = cid.NewSet()
	}
	cids := make(map[lane][]cid.Cid)
	for _, rec := range records {
		l := lane{from: rec.From, urgent: urgent}
		if held.Has(rec.Cid) {
			l = lane{held: true, urgent: urgent}
		}
		cids[l] = append(cids[l], rec.Cid)
	}

	c.lanesMu.Lock()
	defer c.lanesMu.Unlock()
	for l, cids := range cids {
		state := c.lanes[l]
		if state == nil {
			state = &laneState{}
			c.lanes[l] = state
		}
		if urgent {
			state.waiting = append(state.waiting, cids...)
		} else {
			state.waiting = cids // has what still waits from the cycle before
		}
		for range min(len(state.waiting), laneWidth-state.workers) {
			state.workers++
			c.checks.Go(func() { c.work(ctx, l) })
		}
	}
}

// work checks what waits in the lane until nothing is left.
func (c *Checker) work(ctx context.Context, l lane) {
	for {
		ci, last := c.next(ctx, l)
		if ci.Defined() {
			c.check(ctx, ci, l.urgent)
			continue
		}
		// The checks of held content release surplus copies. Their space is
		// freed once, after the last of these checks.
		if ctx.Err() == nil && (l.held && last || c.released.Load() && c.shortBy(ctx, 0) > 0) {
			c.trim(ctx)
		}
		return
	}
}

// next takes a CID out of the lane. Without one the worker leaves, and last
// says whether it was the last one.
func (c *Checker) next(ctx context.Context, l lane) (ci cid.Cid, last bool) {
	c.lanesMu.Lock()
	defer c.lanesMu.Unlock()

	state := c.lanes[l]
	if len(state.waiting) > 0 && ctx.Err() == nil {
		ci, state.waiting = state.waiting[0], state.waiting[1:]
		return ci, false
	}
	state.workers--
	if state.workers == 0 {
		delete(c.lanes, l)
	}
	return cid.Undef, state.workers == 0
}

// check runs one check per CID at a time. An urgent one that comes in
// meanwhile follows afterwards.
func (c *Checker) check(ctx context.Context, ci cid.Cid, urgent bool) {
	c.lanesMu.Lock()
	again, running := c.checking[ci]
	c.checking[ci] = again || running && urgent
	c.lanesMu.Unlock()
	if running {
		return
	}

	// the record may have changed since the CID was queued
	if rec, err := c.store.Get(ctx, ci); err == nil {
		c.checkRecord(ctx, rec, urgent)
	}

	c.lanesMu.Lock()
	again = c.checking[ci]
	delete(c.checking, ci)
	c.lanesMu.Unlock()
	if again {
		c.Enqueue(ci)
	}
}
