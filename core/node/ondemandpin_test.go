package node

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/ipfs/boxo/blockservice"
	blockstore "github.com/ipfs/boxo/blockstore"
	"github.com/ipfs/boxo/exchange"
	offline "github.com/ipfs/boxo/exchange/offline"
	"github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/pinning/pinner/dspinner"
	blocks "github.com/ipfs/go-block-format"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	format "github.com/ipfs/go-ipld-format"
	"github.com/stretchr/testify/require"
)

func TestMeasure(t *testing.T) {
	ctx := t.Context()
	bs := blockstore.NewBlockstore(dssync.MutexWrap(datastore.NewMapDatastore()))
	dag := merkledag.NewDAGService(blockservice.New(bs, offline.Exchange(bs)))
	pins := &kuboPinService{dag: dag, bs: blockstore.NewGCBlockstore(bs, blockstore.NewGCLocker())}

	leaf := merkledag.NewRawNode([]byte("a leaf that is here"))
	require.NoError(t, dag.Add(ctx, leaf))
	link := func(node *merkledag.ProtoNode, target format.Node, stated uint64) {
		require.NoError(t, node.AddRawLink("", &format.Link{Cid: target.Cid(), Size: stated}))
	}
	measure := func(root *merkledag.ProtoNode) (here, missing uint64) {
		require.NoError(t, dag.Add(ctx, root))
		here, missing, err := pins.Measure(ctx, root.Cid())
		require.NoError(t, err)
		return here, missing
	}

	// what is here counts by its size, and once
	inner := new(merkledag.ProtoNode)
	link(inner, leaf, 1)
	require.NoError(t, dag.Add(ctx, inner))
	root := new(merkledag.ProtoNode)
	link(root, leaf, 1)
	link(root, inner, 1)
	link(root, merkledag.NewRawNode([]byte("elsewhere")), 1000)
	here, missing := measure(root)
	require.Equal(t, uint64(len(root.RawData())+len(inner.RawData())+len(leaf.RawData())), here)
	require.Equal(t, uint64(1000), missing)

	// the sum of what the links state does not overflow
	root = new(merkledag.ProtoNode)
	link(root, merkledag.NewRawNode([]byte("one")), math.MaxInt64)
	link(root, merkledag.NewRawNode([]byte("two")), math.MaxInt64)
	_, missing = measure(root)
	require.Equal(t, uint64(math.MaxInt64), missing)
}

// slowExchange has every block of another node, and holds one back.
type slowExchange struct {
	exchange.Interface
	slow    cid.Cid
	asked   chan struct{}
	release chan struct{}
}

func (e *slowExchange) GetBlock(ctx context.Context, c cid.Cid) (blocks.Block, error) {
	if c == e.slow {
		close(e.asked)
		select {
		case <-e.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return e.Interface.GetBlock(ctx, c)
}

// A slow fetch does not keep a garbage collection waiting, and what the
// collection takes is there again when the content is pinned.
func TestPinLetsGarbageCollectionsThrough(t *testing.T) {
	ctx := t.Context()
	remote := blockstore.NewBlockstore(dssync.MutexWrap(datastore.NewMapDatastore()))
	remoteDag := merkledag.NewDAGService(blockservice.New(remote, offline.Exchange(remote)))
	root, fast, slow := new(merkledag.ProtoNode), merkledag.NewRawNode([]byte("fast")), merkledag.NewRawNode([]byte("slow"))
	require.NoError(t, root.AddNodeLink("", fast))
	require.NoError(t, root.AddNodeLink("", slow))
	require.NoError(t, remoteDag.AddMany(ctx, []format.Node{root, fast, slow}))

	ds := dssync.MutexWrap(datastore.NewMapDatastore())
	bs := blockstore.NewGCBlockstore(blockstore.NewBlockstore(ds), blockstore.NewGCLocker())
	ex := &slowExchange{Interface: offline.Exchange(remote), slow: slow.Cid(), asked: make(chan struct{}), release: make(chan struct{})}
	dag := merkledag.NewDAGService(blockservice.New(bs, ex))
	pinner, err := dspinner.New(ctx, ds, dag)
	require.NoError(t, err)
	pins := &kuboPinService{pinner: pinner, dag: dag, bs: bs}

	pinned := make(chan error, 1)
	go func() { pinned <- pins.Pin(ctx, root.Cid(), "test", func(uint64) {}) }()
	<-ex.asked
	require.Eventually(t, func() bool {
		has, err := bs.Has(ctx, fast.Cid())
		return err == nil && has
	}, 10*time.Second, time.Millisecond)

	collected := make(chan error, 1)
	go func() {
		defer bs.GCLock(ctx).Unlock(ctx)
		collected <- bs.DeleteBlock(ctx, fast.Cid())
	}()
	select {
	case err := <-collected:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Error("the collection waits for the fetch")
	}

	close(ex.release)
	require.NoError(t, <-pinned)
	for _, node := range []format.Node{root, fast, slow} {
		has, err := bs.Has(ctx, node.Cid())
		require.NoError(t, err)
		require.True(t, has)
	}
}
