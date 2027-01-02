package ondemandpin

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ipfs/boxo/path"
	pin "github.com/ipfs/boxo/pinning/pinner"
	"github.com/ipfs/go-cid"
	logging "github.com/ipfs/go-log/v2"
	"github.com/ipfs/kubo/config"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/libp2p/go-libp2p-kad-dht/amino"
	kb "github.com/libp2p/go-libp2p-kbucket"
	peer "github.com/libp2p/go-libp2p/core/peer"
	routing "github.com/libp2p/go-libp2p/core/routing"
	mh "github.com/multiformats/go-multihash"
)

var log = logging.Logger("ondemandpin")

// OnDemandPinName is the pin name the checker uses when creating pins (Kubo specific. Other implementation may divert from this method).
// Pins carrying this name are considered managed by on-demand pinning and may be removed automatically when replication recovers.
// The name is part of the Kubo-internal "kubo:" namespace, which ValidatePinName refuses for user-supplied
// names, so only Kubo-internal code can create pins with this name.
const OnDemandPinName = "kubo:on-demand"

// CheckTimeout bounds a single provider/pin-state lookup (checker and ls --live).
const CheckTimeout = 5 * time.Minute

const (
	lookupParallelism     = 8
	stableCheckMultiplier = 2
	quietCheckMultiplier  = 12
	rankedLookupLimit     = 64

	// providerMemory is how long a provider counts after a lookup found it,
	// since a single lookup may miss some. It spans several checks, and adds little
	// to the 48h for which the DHT lists a provider that is gone.
	providerMemory = 12 * time.Hour

	// newFor is how long the checks of content that nobody else has do not get
	// rarer. Whoever added it may be waiting for the first copy.
	newFor = 24 * time.Hour
)

type PinOwnership struct {
	Pinned         bool
	HasOnDemandPin bool
}

type PinService interface {
	// Pin fetches and pins the DAG below c. Meanwhile and at the end it
	// reports how many bytes of the DAG it has seen.
	Pin(ctx context.Context, c cid.Cid, name string, report func(seen uint64)) error
	Unpin(ctx context.Context, c cid.Cid) error
	PinOwnership(ctx context.Context, c cid.Cid, onDemandName string) (PinOwnership, error)

	// Held returns the CIDs that are pinned under name.
	Held(ctx context.Context, name string) (*cid.Set, error)
	// Measure returns how many bytes of the DAG below c are on this node, and
	// how many are missing according to its links. It fetches the root.
	Measure(ctx context.Context, c cid.Cid) (here, missing uint64, err error)
}

type StorageChecker interface {
	StorageUsage(ctx context.Context) (used, limit uint64, err error)
}

// Kubo's DHTProvider; may be a no-op.
type Provider interface {
	StartProviding(force bool, keys ...mh.Multihash) error
	StopProviding(keys ...mh.Multihash) error
}

type Checker struct {
	store    *Store
	pins     PinService
	storage  StorageChecker
	routing  routing.ContentRouting
	provider Provider
	selfID   peer.ID

	replicationMin   int
	replicationMax   int
	checkInterval    time.Duration
	unpinGracePeriod time.Duration
	maxBackoff       time.Duration
	unpinEnabled     bool
	unpinThreshold   uint64 // percent of the storage limit, 0 for none
	makeRoomEnabled  bool
	dryRun           bool

	now         func() time.Time
	graceJitter func() time.Duration
	spread      func(wait time.Duration) time.Duration // keeps checks from falling due together

	roomMu      sync.Mutex // one check makes room at a time
	collect     atomic.Pointer[func(context.Context) error]
	collectedAt time.Time
	released    atomic.Bool        // the checker let go of blocks whose space is not freed yet
	sizes       map[cid.Cid]uint64 // measured sizes of held content, guarded by roomMu

	downloadsMu sync.Mutex
	downloads   map[cid.Cid]*download

	urgentMu sync.Mutex
	urgent   []cid.Cid
	wakeCh   chan struct{}

	checks   sync.WaitGroup
	lookups  chan struct{} // holds an entry for each check that looks up providers
	lanesMu  sync.Mutex
	lanes    map[lane]*laneState
	checking map[cid.Cid]bool // under check, and whether to check again afterwards
}

func NewChecker(
	store *Store,
	pins PinService,
	storage StorageChecker,
	cr routing.ContentRouting,
	provider Provider,
	selfID peer.ID,
	cfg config.OnDemandPinning,
) *Checker {
	c := &Checker{
		store:    store,
		pins:     pins,
		storage:  storage,
		routing:  cr,
		provider: provider,
		selfID:   selfID,

		replicationMin:   int(cfg.ReplicationTargetMin.WithDefault(config.DefaultOnDemandPinReplicationTargetMin)),
		replicationMax:   int(cfg.ReplicationTargetMax.WithDefault(config.DefaultOnDemandPinReplicationTargetMax)),
		checkInterval:    cfg.CheckInterval.WithDefault(config.DefaultOnDemandPinCheckInterval),
		unpinGracePeriod: cfg.UnpinGracePeriod.WithDefault(config.DefaultOnDemandPinUnpinGracePeriod),
		maxBackoff:       config.DefaultOnDemandPinCheckBackoffMax,
		unpinEnabled:     cfg.UnpinEnabled.WithDefault(true),
		unpinThreshold:   uint64(cfg.UnpinThreshold.WithDefault(config.DefaultOnDemandPinUnpinThreshold)),
		makeRoomEnabled:  cfg.MakeRoom.WithDefault(false),
		dryRun:           cfg.DryRun.WithDefault(false),

		now:       time.Now,
		sizes:     make(map[cid.Cid]uint64),
		downloads: make(map[cid.Cid]*download),
		wakeCh:    make(chan struct{}, 1),
		lookups:   make(chan struct{}, lookupParallelism),
		lanes:     make(map[lane]*laneState),
		checking:  make(map[cid.Cid]bool),
	}
	c.graceJitter = c.defaultGraceJitter
	c.spread = func(wait time.Duration) time.Duration { return wait - rand.N(wait/4) }
	return c
}

func (c *Checker) defaultGraceJitter() time.Duration {
	maxJitter := 2 * c.checkInterval
	if maxJitter <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(maxJitter)))
}

// Enqueue schedules an immediate check.
func (c *Checker) Enqueue(ci cid.Cid) {
	c.urgentMu.Lock()
	c.urgent = append(c.urgent, ci)
	c.urgentMu.Unlock()
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

// Announce tells others that this node has content which was pinned for the
// checker. What the checker pins itself it announces on its own.
func (c *Checker) Announce(target cid.Cid) error {
	return c.provider.StartProviding(true, target.Hash())
}

// Run blocks until ctx is cancelled.
func (c *Checker) Run(ctx context.Context) {
	log.Info("on-demand pin checker started")
	defer log.Info("on-demand pin checker stopped")
	defer c.checks.Wait()

	if c.unpinGracePeriod < amino.DefaultProvideValidity {
		log.Warnw("UnpinGracePeriod is shorter than the DHT provider record validity; provider counts may include dead peers and this node may unpin the last live copy",
			"gracePeriod", c.unpinGracePeriod, "recordValidity", amino.DefaultProvideValidity)
	}

	ticker := time.NewTicker(c.checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wakeCh:
			c.startUrgent(ctx)
		case <-ticker.C:
			c.startDue(ctx)
		}
	}
}

// checkRecord pins below min, starts grace above max, clears grace in the deadband.
// immediate=true clears FailureCount/NextCheckAt before running.
// CheckTimeout covers DHT/pin-state lookup only; Pin uses ctx (daemon lifecycle).
func (c *Checker) checkRecord(ctx context.Context, rec *Record, immediate bool) {
	if immediate {
		rec.FailureCount = 0
		rec.Wait = 0
		rec.NextCheckAt = time.Time{}
	} else if !rec.NextCheckAt.IsZero() && c.now().Before(rec.NextCheckAt) {
		return
	}

	defer c.finish(rec.Cid)

	select {
	case c.lookups <- struct{}{}:
	case <-ctx.Done():
		return
	}
	lookupCtx, cancel := context.WithTimeout(ctx, CheckTimeout)
	endLookup := sync.OnceFunc(func() {
		cancel()
		<-c.lookups
	})
	defer endLookup()

	own, err := c.pins.PinOwnership(lookupCtx, rec.Cid, OnDemandPinName)
	if err != nil {
		c.recordFailure(ctx, rec, fmt.Errorf("check pin ownership: %w", err))
		return
	}
	if own.Pinned && !own.HasOnDemandPin {
		log.Debugw("skipping: CID has a user-managed pin", "cid", rec.Cid)
		rec.LastResult = "user-pin"
		c.finishOK(ctx, rec, "user-pin")
		return
	}

	needOverMax := own.HasOnDemandPin || !rec.LastAboveTarget.IsZero() || !rec.UnpinAt.IsZero()
	providers, ok := countedProviders(lookupCtx, c.routing, c.selfID, rec.Cid, c.replicationMin, c.replicationMax, needOverMax)
	count := len(providers)
	if !ok {
		rec.LastResult = "lookup-unknown"
		c.recordFailure(ctx, rec, fmt.Errorf("provider count unknown"))
		return
	}
	log.Debugw("provider count", "cid", rec.Cid, "count", count, "min", c.replicationMin, "max", c.replicationMax, "hasOnDemandPin", own.HasOnDemandPin)

	before := rec.KnownProviders()
	rec.LastProviderCount = count
	rec.CloserProviders = unpinRank(c.selfID, providers, rec.Cid)
	rec.remember(providers, c.now(), c.replicationMax+1)
	known := rec.KnownProviders()
	if known != before || known == 0 && c.now().Sub(rec.CreatedAt) < newFor {
		rec.Wait = 0
	}
	switch {
	case known < c.replicationMin:
		if err := c.handleUnderReplicated(ctx, lookupCtx, endLookup, rec, known, own); err != nil {
			c.recordFailure(ctx, rec, err)
			return
		}
	case count > c.replicationMax: // only what was found just now makes a copy surplus
		if err := c.handleWellReplicated(ctx, lookupCtx, rec, count, own); err != nil {
			c.recordFailure(ctx, rec, err)
			return
		}
	default:
		rec.LastAboveTarget = time.Time{}
		rec.UnpinAt = time.Time{}
		rec.LastResult = "deadband"
	}
	c.finishOK(ctx, rec, rec.LastResult)
}

func (c *Checker) handleUnderReplicated(runCtx, lookupCtx context.Context, endLookup func(), rec *Record, count int, own PinOwnership) error {
	if own.HasOnDemandPin {
		rec.LastAboveTarget = time.Time{}
		rec.UnpinAt = time.Time{}
		rec.LastResult = "holding"
		return nil
	}

	// Re-check: a user pin may have appeared during the provider lookup.
	ownNow, err := c.pins.PinOwnership(lookupCtx, rec.Cid, OnDemandPinName)
	if err != nil {
		return fmt.Errorf("re-check pin ownership: %w", err)
	}
	if ownNow.Pinned {
		log.Debugw("skipping pin: CID gained a pin during provider lookup", "cid", rec.Cid)
		rec.LastResult = "user-pin"
		return nil
	}

	if c.dryRun {
		if c.shortBy(runCtx, 0) > 0 {
			rec.LastResult = "storage-limit"
			return nil
		}
		log.Infow("dry-run: would pin", "cid", rec.Cid, "providers", count, "min", c.replicationMin)
		rec.LastResult = "would-pin"
		return nil
	}

	endLookup() // a fetch may take long
	err = c.fetch(runCtx, rec)
	if errors.Is(err, errNoRoom) {
		log.Warnw("not pinned: no room below the storage limit", "cid", rec.Cid)
		rec.LastResult = "storage-limit"
		return nil
	}
	if err != nil {
		return err
	}
	rec.LastAboveTarget = time.Time{}
	rec.UnpinAt = time.Time{}
	rec.LastResult = "pinned"
	log.Infow("pinned", "cid", rec.Cid, "providers", count, "min", c.replicationMin)

	if err := c.provider.StartProviding(true, rec.Cid.Hash()); err != nil {
		log.Warnw("failed to provide after pin", "cid", rec.Cid, "error", err)
	}
	return nil
}

// fetch pins the content of rec, for as long as it stays registered and fits.
func (c *Checker) fetch(ctx context.Context, rec *Record) error {
	d, err := c.admit(ctx, rec)
	if err != nil {
		return err
	}

	pinCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop, err := c.store.OnRemove(ctx, rec.Cid, func() { cancel(ErrNotRegistered) })
	if err != nil {
		return err
	}
	err = c.pins.Pin(pinCtx, rec.Cid, OnDemandPinName, func(seen uint64) {
		d.seen.Store(seen)
		if c.tooLarge(ctx, d) {
			cancel(errNoRoom)
		}
	})
	stop()
	cause := context.Cause(pinCtx)
	switch {
	case errors.Is(cause, errNoRoom):
		rec.Seen = d.seen.Load()
	case errors.Is(cause, ErrNotRegistered):
	case err != nil:
		return fmt.Errorf("pin: %w", err)
	default:
		return nil
	}
	d.takenBack = true
	c.takeBack(ctx, rec.Cid)
	return cause
}

// takeBack removes the pin of a fetch that was cancelled, which may have been
// set just before.
func (c *Checker) takeBack(ctx context.Context, target cid.Cid) {
	own, err := c.pins.PinOwnership(ctx, target, OnDemandPinName)
	if err == nil && own.HasOnDemandPin {
		err = c.pins.Unpin(ctx, target)
	}
	if err != nil {
		log.Warnw("failed to unpin after a cancelled fetch", "cid", target, "error", err)
		return
	}
	c.stopProviding(ctx, target)
}

func (c *Checker) handleWellReplicated(runCtx, lookupCtx context.Context, rec *Record, count int, own PinOwnership) error {
	if !own.HasOnDemandPin {
		rec.LastResult = "above-max"
		return nil
	}

	// Pin-only mode: never unpin, and do not run the grace timer, so
	// re-enabling unpin later starts a fresh grace period.
	if !c.unpinEnabled {
		rec.LastAboveTarget = time.Time{}
		rec.UnpinAt = time.Time{}
		rec.LastResult = "unpin-disabled"
		return nil
	}

	// With a threshold the surplus copy stays for now, and no grace period
	// runs: started while there is room, the copies of every node would be
	// due the moment room gets tight.
	if keep := c.spares(runCtx, rec); keep != "" {
		rec.LastAboveTarget = time.Time{}
		rec.UnpinAt = time.Time{}
		rec.LastResult = keep
		return nil
	}

	// Surplus holders unpin farthest first.
	providers, ok := findProviders(lookupCtx, c.routing, c.selfID, rec.Cid, rankedLookupLimit)
	if !ok {
		return fmt.Errorf("provider lookup did not finish")
	}
	rank := unpinRank(c.selfID, providers, rec.Cid)
	rec.LastProviderCount = len(providers)
	rec.CloserProviders = rank
	if len(providers) <= c.replicationMax {
		rec.LastAboveTarget = time.Time{}
		rec.UnpinAt = time.Time{}
		rec.LastResult = "deadband"
		return nil
	}
	turn := c.unpinGracePeriod + time.Duration(len(providers)-rank)*(amino.DefaultProvideValidity+3*c.checkInterval)

	if rec.LastAboveTarget.IsZero() {
		now := c.now()
		jitter := c.graceJitter()
		rec.LastAboveTarget = now
		rec.UnpinAt = now.Add(turn + jitter)
		rec.LastResult = "grace"
		log.Debugw("grace period started", "cid", rec.Cid, "providers", count, "max", c.replicationMax, "unpinAt", rec.UnpinAt, "rank", rank, "jitter", jitter)
		return nil
	}
	if due := rec.LastAboveTarget.Add(turn); rec.UnpinAt.Before(due) {
		rec.UnpinAt = due
	}

	if c.now().Before(rec.UnpinAt) {
		rec.LastResult = "grace"
		return nil
	}

	ownNow, err := c.pins.PinOwnership(lookupCtx, rec.Cid, OnDemandPinName)
	if err != nil {
		return fmt.Errorf("check pin ownership before unpin: %w", err)
	}

	if ownNow.HasOnDemandPin {
		if c.dryRun {
			log.Infow("dry-run: would unpin", "cid", rec.Cid, "providers", count, "max", c.replicationMax)
			rec.LastResult = "would-unpin"
			return nil
		}
		if err := c.pins.Unpin(runCtx, rec.Cid); err != nil {
			return fmt.Errorf("unpin: %w", err)
		}
		log.Infow("unpinned", "cid", rec.Cid, "providers", count, "max", c.replicationMax)
		rec.LastResult = "unpinned"
		c.released.Store(true)
		c.stopProviding(lookupCtx, rec.Cid)
	} else {
		log.Infow("relinquishing management: pin name changed externally", "cid", rec.Cid)
		rec.LastResult = "released"
	}

	rec.LastAboveTarget = time.Time{}
	rec.UnpinAt = time.Time{}
	return nil
}

// stopProviding ends the announcing of target after an unpin, unless
// something else still pins it.
func (c *Checker) stopProviding(ctx context.Context, target cid.Cid) {
	if left, err := c.pins.PinOwnership(ctx, target, OnDemandPinName); err != nil || left.Pinned {
		return
	}
	if err := c.provider.StopProviding(target.Hash()); err != nil {
		log.Warnw("failed to stop providing after unpin", "cid", target, "error", err)
	}
}

func (c *Checker) scheduleNext(rec *Record, outcome string) {
	now := c.now()
	switch outcome {
	case "grace":
		rec.NextCheckAt = rec.UnpinAt
	case "pinned", "would-pin":
		rec.NextCheckAt = now.Add(c.checkInterval)
	case "holding", "deadband", "above-max", "unpin-disabled", "own-content", "room-left":
		// the node has nothing to do, so every wait is twice as long as the one before
		rec.Wait = min(max(2*rec.Wait, stableCheckMultiplier*c.checkInterval), quietCheckMultiplier*c.checkInterval)
		rec.NextCheckAt = now.Add(c.spread(rec.Wait))
	default:
		rec.NextCheckAt = now.Add(stableCheckMultiplier * c.checkInterval)
	}
}

func (c *Checker) finishOK(ctx context.Context, rec *Record, outcome string) {
	rec.LastCheckedAt = c.now()
	rec.FailureCount = 0
	c.scheduleNext(rec, outcome)
	c.saveRecord(ctx, rec)
}

func (c *Checker) recordFailure(ctx context.Context, rec *Record, cause error) {
	// A check that the shutdown of the node cut short says nothing about the
	// content. The record stays as it is, and is due again after the restart.
	// One that the removal of the content cut short has no record to update.
	if ctx.Err() != nil || errors.Is(cause, ErrNotRegistered) {
		return
	}
	rec.LastCheckedAt = c.now()
	if rec.LastResult == "" {
		rec.LastResult = "error"
	}
	rec.FailureCount++
	delay := c.backoffDelay(rec.FailureCount)
	rec.NextCheckAt = c.now().Add(delay)
	log.Warnw("check failed", "cid", rec.Cid, "error", cause, "failures", rec.FailureCount, "nextCheckAt", rec.NextCheckAt)
	c.saveRecord(ctx, rec)
}

func (c *Checker) backoffDelay(failures int) time.Duration {
	if failures < 1 {
		return c.checkInterval
	}
	d := c.checkInterval
	for i := 1; i < failures; i++ {
		if d >= c.maxBackoff/2 {
			return c.maxBackoff
		}
		d *= 2
	}
	if d > c.maxBackoff {
		return c.maxBackoff
	}
	return d
}

func (c *Checker) saveRecord(ctx context.Context, rec *Record) {
	if err := c.store.UpdateIfChanged(ctx, rec); err != nil {
		if errors.Is(err, ErrNotRegistered) {
			log.Debugw("record gone during check, not recreating", "cid", rec.Cid)
			return
		}
		log.Errorw("failed to update record", "cid", rec.Cid, "error", err)
	}
}

// unpinRank returns how many providers are closer to c than self.
func unpinRank(self peer.ID, providers []peer.ID, c cid.Cid) int {
	rank := 0
	for _, p := range providers {
		if kb.Closer(p, self, string(c.Hash())) {
			rank++
		}
	}
	return rank
}

func PinOwnershipFromPinner(ctx context.Context, p pin.Pinner, c cid.Cid, onDemandName string) (PinOwnership, error) {
	results, err := p.CheckIfPinnedWithType(ctx, pin.Any, true, c)
	if err != nil {
		return PinOwnership{}, err
	}
	var own PinOwnership
	for _, r := range results {
		if !r.Pinned() {
			continue
		}
		own.Pinned = true
		if r.Mode == pin.Recursive && r.Name == onDemandName {
			own.HasOnDemandPin = true
		}
	}
	return own, nil
}

// PinsNamed returns the CIDs that are pinned recursively under name. It reads
// the pins once.
func PinsNamed(ctx context.Context, p pin.Pinner, name string) (*cid.Set, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	named := cid.NewSet()
	for pinned := range p.RecursiveKeys(ctx, true) {
		if pinned.Err != nil {
			return nil, pinned.Err
		}
		if pinned.Pin.Name == name {
			named.Add(pinned.Pin.Key)
		}
	}
	return named, nil
}

// Drop removes the registration of c and the pin of the checker. Pins with
// another name stay. The registration goes first: a check that pins c after
// that takes its pin back.
func Drop(ctx context.Context, store *Store, pinner pin.Pinner, api coreiface.PinAPI, c cid.Cid) error {
	if err := store.Remove(ctx, c); err != nil {
		return err
	}
	// a request that ends here must not leave the pin behind
	ctx = context.WithoutCancel(ctx)

	pinned, err := pinner.CheckIfPinnedWithType(ctx, pin.Recursive, true, c)
	if err != nil {
		return fmt.Errorf("checking pin state for %s: %w", c, err)
	}
	if !pinned[0].Pinned() || pinned[0].Name != OnDemandPinName {
		return nil
	}
	if err := api.Rm(ctx, path.FromCid(c)); err != nil {
		return fmt.Errorf("unpinning %s: %w", c, err)
	}
	return nil
}

// CountProviders counts providers excluding self.
// When needOverMax is false, cancels once count >= min; otherwise only once count > max.
// ok is false if the lookup was cancelled before reaching min providers.
func CountProviders(ctx context.Context, cr routing.ContentRouting, selfID peer.ID, c cid.Cid, min, max int, needOverMax bool) (count int, ok bool) {
	providers, ok := countedProviders(ctx, cr, selfID, c, min, max, needOverMax)
	return len(providers), ok
}

// countedProviders is CountProviders with the providers it counted.
func countedProviders(ctx context.Context, cr routing.ContentRouting, selfID peer.ID, c cid.Cid, min, max int, needOverMax bool) (providers []peer.ID, ok bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// No limit here: routers that work in parallel may report the same provider,
	// and every report would count towards it.
	ch := cr.FindProvidersAsync(ctx, c, 0)
	seen := make(map[peer.ID]struct{})
	done := false
	for pi := range ch {
		if _, dup := seen[pi.ID]; done || dup || pi.ID == selfID {
			continue
		}
		seen[pi.ID] = struct{}{}
		providers = append(providers, pi.ID)
		if len(providers) > max || (!needOverMax && len(providers) >= min) {
			done = true
			cancel()
		}
	}
	if ctx.Err() != nil && len(providers) < min {
		return providers, false
	}
	return providers, true
}

// CountProvidersLive is like CountProviders but does not cancel early.
// Used by `ipfs pin ondemand ls --live`.
func CountProvidersLive(ctx context.Context, cr routing.ContentRouting, selfID peer.ID, c cid.Cid, min int) (count int, ok bool) {
	ch := cr.FindProvidersAsync(ctx, c, rankedLookupLimit)
	seen := make(map[peer.ID]struct{})
	for pi := range ch {
		if pi.ID == selfID {
			continue
		}
		seen[pi.ID] = struct{}{}
	}
	count = len(seen)
	if ctx.Err() != nil && count < min {
		return count, false
	}
	return count, true
}

// findProviders returns the providers other than self. ok is false if the
// lookup did not finish.
func findProviders(ctx context.Context, cr routing.ContentRouting, selfID peer.ID, c cid.Cid, limit int) (providers []peer.ID, ok bool) {
	seen := make(map[peer.ID]struct{})
	for pi := range cr.FindProvidersAsync(ctx, c, limit) {
		if _, dup := seen[pi.ID]; dup || pi.ID == selfID {
			continue
		}
		seen[pi.ID] = struct{}{}
		providers = append(providers, pi.ID)
	}
	return providers, ctx.Err() == nil
}
