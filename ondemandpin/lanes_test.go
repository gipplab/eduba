package ondemandpin

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ipfs/go-cid"
	peer "github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/test"
	"github.com/stretchr/testify/assert"
)

// stuckPins fetches nothing that was taken from the node slow until release
// is closed.
type stuckPins struct {
	*mockPins
	store   *Store
	slow    peer.ID
	release chan struct{}
	fetches atomic.Int32
}

func (p *stuckPins) Pin(ctx context.Context, c cid.Cid, name string, report func(uint64)) error {
	rec, err := p.store.Get(ctx, c)
	if err != nil {
		return err
	}
	if rec.From == p.slow {
		p.fetches.Add(1)
		select {
		case <-p.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return p.mockPins.Pin(ctx, c, name, report)
}

// runStuck runs a checker that gets nothing from the node slow.
func runStuck(t *testing.T, check func(n *node, pins *stuckPins)) {
	synctest.Test(t, func(t *testing.T) {
		n := newNode(t, 0)
		pins := &stuckPins{mockPins: n.disk, store: n.store, slow: test.RandPeerIDFatal(t), release: make(chan struct{})}
		n.pins = pins
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			n.Run(ctx)
		}()
		check(n, pins)
		cancel()
		<-stopped
	})
}

func TestSlowNodeHoldsUpOnlyItsOwnContent(t *testing.T) {
	runStuck(t, func(n *node, pins *stuckPins) {
		for i := range 20 {
			n.Enqueue(n.register(fmt.Sprint("urgent ", i), 1, pins.slow))
			n.register(fmt.Sprint("due ", i), 1, pins.slow)
		}
		time.Sleep(n.checkInterval)
		synctest.Wait()

		urgent := n.register("urgent", 1, n.other)
		n.Enqueue(urgent)
		synctest.Wait()
		assert.True(t, n.holds(urgent))

		due := n.register("due", 1, n.other)
		time.Sleep(n.checkInterval)
		synctest.Wait()
		assert.True(t, n.holds(due))
	})
}

func TestOneCheckPerCIDAtATime(t *testing.T) {
	runStuck(t, func(n *node, pins *stuckPins) {
		c := n.register("slow", 1, pins.slow)
		for range 3 {
			n.Enqueue(c)
			time.Sleep(n.checkInterval)
			synctest.Wait()
		}
		assert.Equal(t, int32(1), pins.fetches.Load())

		close(pins.release)
		synctest.Wait()
		assert.Equal(t, int32(1), pins.fetches.Load())
		assert.Equal(t, "holding", mustGet(t, n.store, c).LastResult, "the check that was asked for meanwhile follows")
	})
}
