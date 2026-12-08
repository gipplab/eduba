package node

import (
	"context"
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

type kuboPinService struct {
	pinner pin.Pinner
	dag    format.DAGService
	bs     blockstore.GCBlockstore
}

func (s *kuboPinService) Pin(ctx context.Context, c cid.Cid, name string) error {
	defer s.bs.PinLock(ctx).Unlock(ctx)

	node, err := s.fetchRoot(ctx, c)
	if err != nil {
		return err
	}
	if err := s.pinDAG(ctx, node, name); err != nil {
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
// A background goroutine monitors block-fetching progress and cancels the operation if no new blocks arrive within pinIdleTimeout.
func (s *kuboPinService) pinDAG(ctx context.Context, node format.Node, name string) error {
	tracker := new(merkledag.ProgressTracker)
	trackerCtx := tracker.DeriveContext(ctx)
	pinCtx, cancel := context.WithCancel(trackerCtx)
	defer cancel()

	go watchPinProgress(pinCtx, cancel, tracker, pinIdleTimeout)
	return s.pinner.Pin(pinCtx, node, true, name)
}

func watchPinProgress(ctx context.Context, cancel context.CancelFunc, tracker *merkledag.ProgressTracker, timeout time.Duration) {
	var last int
	lastProgress := time.Now()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if cur := tracker.Value(); cur != last {
				last = cur
				lastProgress = time.Now()
			} else if time.Since(lastProgress) >= timeout {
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

func (s *kuboPinService) Size(ctx context.Context, c cid.Cid) (uint64, error) {
	root, err := s.fetchRoot(ctx, c)
	if err != nil {
		return 0, err
	}
	return root.Size()
}

func (s *kuboPinService) Missing(ctx context.Context, c cid.Cid) (uint64, error) {
	here, err := s.bs.Has(ctx, c)
	if err != nil {
		return 0, err
	}
	root, err := s.fetchRoot(ctx, c)
	if err != nil {
		return 0, err
	}
	missing, err := s.missingBelow(ctx, root, cid.NewSet())
	if err != nil {
		return 0, err
	}
	if !here {
		missing += uint64(len(root.RawData()))
	}
	return missing, nil
}

// missingBelow adds up the sizes of the links below node that lead to blocks
// this node does not have. A link states the size of all that is below it.
func (s *kuboPinService) missingBelow(ctx context.Context, node format.Node, seen *cid.Set) (uint64, error) {
	var missing uint64
	for _, link := range node.Links() {
		if !seen.Visit(link.Cid) {
			continue
		}
		has, err := s.bs.Has(ctx, link.Cid)
		if err != nil {
			return 0, err
		}
		if !has {
			missing += link.Size
			continue
		}
		if link.Cid.Type() == cid.Raw {
			continue // a leaf
		}
		child, err := s.dag.Get(ctx, link.Cid)
		if err != nil {
			return 0, err
		}
		below, err := s.missingBelow(ctx, child, seen)
		if err != nil {
			return 0, err
		}
		missing += below
	}
	return missing, nil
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
