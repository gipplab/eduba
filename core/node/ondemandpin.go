package node

import (
	"context"
	"math"
	"time"

	"github.com/dustin/go-humanize"
	blockstore "github.com/ipfs/boxo/blockstore"
	"github.com/ipfs/boxo/ipld/merkledag"
	pin "github.com/ipfs/boxo/pinning/pinner"
	"github.com/ipfs/go-cid"
	format "github.com/ipfs/go-ipld-format"
	peer "github.com/libp2p/go-libp2p/core/peer"
	routing "github.com/libp2p/go-libp2p/core/routing"
	"go.uber.org/fx"

	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/core/node/helpers"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/ipfs/kubo/repo"
)

// pinIdleTimeout cancels a pin when no new blocks arrive for this long.
const pinIdleTimeout = 2 * time.Minute

const pinReportInterval = time.Second

type kuboPinService struct {
	pinner pin.Pinner
	dag    format.DAGService
	bs     blockstore.GCBlockstore
}

func (s *kuboPinService) Pin(ctx context.Context, c cid.Cid, name string, report func(seen uint64)) error {
	defer s.bs.PinLock(ctx).Unlock(ctx)

	node, err := s.fetchRoot(ctx, c)
	if err != nil {
		return err
	}
	if err := s.pinDAG(ctx, node, name, report); err != nil {
		return err
	}
	return s.pinner.Flush(ctx)
}

func (s *kuboPinService) fetchRoot(ctx context.Context, c cid.Cid) (format.Node, error) {
	ctx, cancel := context.WithTimeout(ctx, pinIdleTimeout)
	defer cancel()
	return s.dag.Get(ctx, c)
}

// pinDAG recursively pins the DAG rooted at node.
// A background goroutine reports the block-fetching progress and cancels the operation if no new blocks arrive within pinIdleTimeout.
func (s *kuboPinService) pinDAG(ctx context.Context, node format.Node, name string, report func(seen uint64)) error {
	tracker := new(merkledag.ProgressTracker)
	trackerCtx := tracker.DeriveContext(ctx)
	pinCtx, cancel := context.WithCancel(trackerCtx)
	defer cancel()

	go watchPinProgress(pinCtx, cancel, tracker, report)
	err := s.pinner.Pin(pinCtx, node, true, name)
	report(tracker.ProgressStat().Bytes)
	return err
}

func watchPinProgress(ctx context.Context, cancel context.CancelFunc, tracker *merkledag.ProgressTracker, report func(seen uint64)) {
	var last int
	lastProgress := time.Now()
	ticker := time.NewTicker(pinReportInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			stat := tracker.ProgressStat()
			report(stat.Bytes)
			if stat.Nodes != last {
				last = stat.Nodes
				lastProgress = time.Now()
			} else if time.Since(lastProgress) >= pinIdleTimeout {
				cancel()
				return
			}
		}
	}
}

func (s *kuboPinService) Unpin(ctx context.Context, c cid.Cid) error {
	defer s.bs.PinLock(ctx).Unlock(ctx)

	if err := s.pinner.Unpin(ctx, c, true); err != nil {
		return err
	}
	return s.pinner.Flush(ctx)
}

func (s *kuboPinService) Held(ctx context.Context, name string) (*cid.Set, error) {
	return ondemandpin.PinsNamed(ctx, s.pinner, name)
}

func (s *kuboPinService) Measure(ctx context.Context, c cid.Cid) (here, missing uint64, err error) {
	had, err := s.bs.Has(ctx, c)
	if err != nil {
		return 0, 0, err
	}
	root, err := s.fetchRoot(ctx, c)
	if err != nil {
		return 0, 0, err
	}
	if size := uint64(len(root.RawData())); had {
		here = size
	} else {
		missing = size
	}

	seen := cid.NewSet()
	var walk func(format.Node) error
	walk = func(node format.Node) error {
		for _, link := range node.Links() {
			if !seen.Visit(link.Cid) {
				continue
			}
			size, err := s.bs.GetSize(ctx, link.Cid)
			if format.IsNotFound(err) {
				// a link can state any size, the sum must not overflow
				missing += min(link.Size, math.MaxInt64-missing)
				continue
			}
			if err != nil {
				return err
			}
			here += uint64(size)
			if link.Cid.Type() == cid.Raw {
				continue // a leaf
			}
			child, err := s.dag.Get(ctx, link.Cid)
			if err != nil {
				return err
			}
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	err = walk(root)
	return here, missing, err
}

func (s *kuboPinService) PinOwnership(ctx context.Context, c cid.Cid, onDemandName string) (ondemandpin.PinOwnership, error) {
	return ondemandpin.PinOwnershipFromPinner(ctx, s.pinner, c, onDemandName)
}

type kuboStorageChecker struct {
	repo repo.Repo
}

func (s *kuboStorageChecker) StorageUsage(ctx context.Context) (uint64, uint64, error) {
	cfg, err := s.repo.Config()
	if err != nil {
		return 0, 0, err
	}
	used, err := s.repo.GetStorageUsage(ctx)
	if err != nil {
		return 0, 0, err
	}
	if cfg.Datastore.StorageMax == "" {
		return used, 0, nil
	}
	max, err := humanize.ParseBytes(cfg.Datastore.StorageMax)
	if err != nil {
		return 0, 0, err
	}
	wm := cfg.Datastore.StorageGCWatermark
	if wm <= 0 || wm > 100 {
		wm = 90
	}
	return used, max * uint64(wm) / 100, nil
}

func OnDemandPinStore(r repo.Repo) *ondemandpin.Store {
	return ondemandpin.NewStore(r.Datastore())
}

func OnDemandPinChecker(cfg config.OnDemandPinning) func(
	mctx helpers.MetricsCtx,
	lc fx.Lifecycle,
	r repo.Repo,
	store *ondemandpin.Store,
	pinner pin.Pinner,
	cr routing.ContentRouting,
	prov DHTProvider,
	dag format.DAGService,
	bs blockstore.GCBlockstore,
	id peer.ID,
) *ondemandpin.Checker {
	return func(
		mctx helpers.MetricsCtx,
		lc fx.Lifecycle,
		r repo.Repo,
		store *ondemandpin.Store,
		pinner pin.Pinner,
		cr routing.ContentRouting,
		prov DHTProvider,
		dag format.DAGService,
		bs blockstore.GCBlockstore,
		id peer.ID,
	) *ondemandpin.Checker {
		pins := &kuboPinService{pinner: pinner, dag: dag, bs: bs}
		storage := &kuboStorageChecker{repo: r}
		checker := ondemandpin.NewChecker(store, pins, storage, cr, prov, id, cfg)
		ctx, cancel := context.WithCancel(helpers.LifecycleCtx(mctx, lc))
		done := make(chan struct{})

		lc.Append(fx.Hook{
			OnStart: func(context.Context) error {
				go func() {
					defer close(done)
					checker.Run(ctx)
				}()
				return nil
			},
			// The checker uses the datastore, wait for it before the repo closes.
			OnStop: func(stopCtx context.Context) error {
				cancel()
				select {
				case <-done:
					return nil
				case <-stopCtx.Done():
					return stopCtx.Err()
				}
			},
		})
		return checker
	}
}
