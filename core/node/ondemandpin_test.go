package node

import (
	"math"
	"testing"

	"github.com/ipfs/boxo/blockservice"
	blockstore "github.com/ipfs/boxo/blockstore"
	offline "github.com/ipfs/boxo/exchange/offline"
	"github.com/ipfs/boxo/ipld/merkledag"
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
