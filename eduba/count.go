package eduba

import (
	"context"
	"time"

	"github.com/ipfs/go-cid"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/core/coreiface/options"
)

// counter knows how many files are behind a CID. That never changes, so it
// counts them once.
type counter struct {
	local  coreiface.CoreAPI // fetches nothing from other nodes
	counts map[cid.Cid]count
}

type count struct {
	files int // 0 if not all folders were on this node
	at    time.Time
}

func newCounter(api coreiface.CoreAPI) (*counter, error) {
	local, err := api.WithOptions(options.Api.Offline(true))
	if err != nil {
		return nil, err
	}
	return &counter{local: local, counts: make(map[cid.Cid]count)}, nil
}

// files counts a file that is there more than once only once. It returns 0
// while not all folders are on this node.
func (c *counter) files(ctx context.Context, target cid.Cid) int {
	last := c.counts[target]
	if last.files > 0 || time.Since(last.at) < rereadInterval {
		return last.files
	}
	found := count{at: time.Now()}
	w := walker{api: c.local, seen: cid.NewSet()}
	if err := w.registration(ctx, File{Cid: target}); err == nil {
		found.files = len(w.files)
	}
	c.counts[target] = found
	return found.files
}
