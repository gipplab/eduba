package eduba

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	pin "github.com/ipfs/boxo/pinning/pinner"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	"github.com/ipfs/go-datastore/query"
	"github.com/ipfs/kubo/config"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/routing"
)

const (
	followInterval = 5 * time.Minute

	// followTimeout bounds the reading of one collaborator, which may be offline.
	followTimeout = 2 * time.Minute
)

var (
	peersKey         = datastore.NewKey("/eduba/peers")
	collaboratorsKey = datastore.NewKey("/eduba/collaborators")
	trustedKey       = datastore.NewKey("/eduba/trusted")
	blockedKey       = datastore.NewKey("/eduba/blocked")

	// unlistedKey holds, by collaborator and CID, when a file was first
	// missing from the list of the collaborator it was taken from.
	unlistedKey = datastore.NewKey("/eduba/unlisted")
)

var (
	ErrNotCollaborating = errors.New("not collaborating with this node")
	ErrCollaborating    = errors.New("still collaborating with this node")
	ErrSelf             = errors.New("a node cannot add itself")
)

// Collaborators replicates what the nodes this node collaborates with
// publish, now and whenever they change it. It remembers those nodes, the ones
// that were added to look at, and the ones it has seen, until they are forgotten.
//
// It keeps no state of its own besides the datastore, so the daemon and the
// commands each use their own.
type Collaborators struct {
	api      coreiface.CoreAPI
	router   routing.ValueStore
	pins     pin.Pinner
	store    *ondemandpin.Store
	ds       datastore.Datastore
	checker  *ondemandpin.Checker // nil while on-demand pinning is disabled
	settings func() config.Eduba
}

// NewCollaborators asks for the settings whenever it needs them, so a
// changed setting applies without a restart.
func NewCollaborators(api coreiface.CoreAPI, router routing.ValueStore, pins pin.Pinner, store *ondemandpin.Store, ds datastore.Datastore, checker *ondemandpin.Checker, settings func() config.Eduba) *Collaborators {
	return &Collaborators{api: api, router: router, pins: pins, store: store, ds: ds, checker: checker, settings: settings}
}

// Run follows the collaborators and welcomes the nodes that accepted the
// invite, until ctx is done. A guest that is slow to read does not hold up
// the collaborators.
func (c *Collaborators) Run(ctx context.Context) {
	go every(ctx, followInterval, func(ctx context.Context) {
		if _, err := c.Welcome(ctx); err != nil && ctx.Err() == nil {
			log.Infow("nodes with the invite not looked for", "error", err)
		}
	})
	go every(ctx, mirrorInterval, c.refreshMirror)
	go every(ctx, followInterval, c.followCollections)
	every(ctx, followInterval, c.follow)
}

func (c *Collaborators) follow(ctx context.Context) {
	if !c.remembersNodes() {
		if err := c.clear(ctx, seenKey); err != nil {
			log.Warnw("forgetting the nodes that were seen", "error", err)
		}
	}
	ids, err := c.List(ctx)
	if err != nil {
		log.Warnw("listing collaborators", "error", err)
		return
	}
	for _, id := range ids {
		state, err := c.read(ctx, id)
		if err == nil {
			err = c.mirror(ctx, id, state)
		}
		// a collaborator that is offline is the case this node is there for
		if err != nil && ctx.Err() == nil {
			log.Infow("collaborator not followed, keeping its files", "peer", id, "error", err)
		}
	}
	if err := c.tidyMirror(ctx); err != nil && ctx.Err() == nil {
		log.Warnw("tidying the mirrored indexes", "error", err)
	}
}

// read is Show with a limit on how long it may take.
func (c *Collaborators) read(ctx context.Context, id peer.ID) (State, error) {
	ctx, cancel := context.WithTimeout(ctx, followTimeout)
	defer cancel()
	return c.Show(ctx, id)
}

// Remember keeps id in the list of other nodes until Forget takes it off.
func (c *Collaborators) Remember(ctx context.Context, id peer.ID) error {
	if err := c.other(ctx, id); err != nil {
		return err
	}
	return c.ds.Put(ctx, peersKey.ChildString(id.String()), nil)
}

// other reports an error for the ID of this node itself.
func (c *Collaborators) other(ctx context.Context, id peer.ID) error {
	self, err := selfID(ctx, c.api)
	if err != nil {
		return err
	}
	if self == id {
		return ErrSelf
	}
	return nil
}

// Forget takes id off the list of other nodes and gives back the invite
// that this node accepted from it. A collaboration has to be ended first.
func (c *Collaborators) Forget(ctx context.Context, id peer.ID) error {
	collaborating, err := c.ds.Has(ctx, collaboratorsKey.ChildString(id.String()))
	if err != nil {
		return err
	}
	if collaborating {
		return fmt.Errorf("%s: %w", id, ErrCollaborating)
	}
	if err := c.giveBack(ctx, id); err != nil {
		return err
	}
	if err := c.ds.Delete(ctx, seenKey.ChildString(id.String())); err != nil {
		return err
	}
	return c.ds.Delete(ctx, peersKey.ChildString(id.String()))
}

// Remembered returns the nodes that were added and not forgotten.
func (c *Collaborators) Remembered(ctx context.Context) ([]peer.ID, error) {
	return c.ids(ctx, peersKey)
}

// Add starts collaborating with id and replicates what it publishes. For a
// node that is a collaborator already it brings the registrations up to date.
// The node is remembered, also after the collaboration has ended.
func (c *Collaborators) Add(ctx context.Context, id peer.ID) error {
	if err := c.other(ctx, id); err != nil {
		return err
	}
	// a node that cannot be read is not added
	state, err := c.read(ctx, id)
	if err != nil {
		return err
	}
	return c.join(ctx, id, state)
}

// join makes id a collaborator and replicates what it publishes in state.
func (c *Collaborators) join(ctx context.Context, id peer.ID, state State) error {
	if err := c.ds.Put(ctx, peersKey.ChildString(id.String()), nil); err != nil {
		return err
	}
	if err := c.ds.Put(ctx, collaboratorsKey.ChildString(id.String()), nil); err != nil {
		return err
	}
	return c.mirror(ctx, id, state)
}

// mirror brings the registrations taken from id in line with what id publishes.
func (c *Collaborators) mirror(ctx context.Context, id peer.ID, state State) error {
	blocked, err := c.Blocked(ctx)
	if err != nil {
		return err
	}
	trusted, err := c.ds.Has(ctx, trustedKey.ChildString(id.String()))
	if err != nil {
		return err
	}
	self, err := selfID(ctx, c.api)
	if err != nil {
		return err
	}

	records, err := c.store.List(ctx)
	if err != nil {
		return err
	}
	// A file that is registered already stays as it is: what this node added
	// itself does not depend on the list of another node.
	registered := make(map[cid.Cid]struct{}, len(records))
	for _, rec := range records {
		registered[rec.Cid] = struct{}{}
	}

	var added []File
	listed := make(map[cid.Cid]struct{}, len(state.Files))
	for _, file := range state.Files {
		listed[file.Cid] = struct{}{}
		// What id took from others is left out, unless id is trusted.
		taken := file.From == "" || trusted && file.passedOn(self)
		if _, known := registered[file.Cid]; taken && !known && !slices.Contains(blocked, file.Cid) {
			added = append(added, file)
		}
	}
	var said Metadata
	if len(added) > 0 {
		said = c.indexOf(ctx, id, state).descriptions()
	}
	for _, file := range added {
		// the node id took the file from, if any, is its origin here
		err := c.store.AddPassedOn(ctx, file.Cid, titled(file.Name, said[file.Cid]), id, file.From)
		if errors.Is(err, ondemandpin.ErrAlreadyRegistered) {
			continue
		}
		if err != nil {
			return err
		}
		if c.checker != nil {
			c.checker.Enqueue(file.Cid)
		}
	}

	c.mirrorIndex(ctx, id, state)
	return c.letGo(ctx, id, listed)
}

// UnlistedFile is a file that the collaborator it was taken from no longer
// lists.
type UnlistedFile struct {
	Cid    cid.Cid
	From   peer.ID
	DropAt time.Time // from then on this node lets go of it, if it is still not listed
}

// letGo drops what id no longer lists, once that has lasted for the drop
// delay and id still does not list it. A list that got shorter by mistake,
// or that a node emptied on its way out, takes nothing with it at once.
// The current version of a live collection that this node follows stays.
func (c *Collaborators) letGo(ctx context.Context, id peer.ID, listed map[cid.Cid]struct{}) error {
	marks := unlistedKey.ChildString(id.String())
	since, err := c.unlistedSince(ctx, marks)
	if err != nil {
		return err
	}
	records, err := c.store.List(ctx)
	if err != nil {
		return err
	}
	followed, err := c.followed(ctx)
	if err != nil {
		return err
	}
	delay := c.dropDelay()
	now := time.Now()

	for _, rec := range records {
		if rec.From != id {
			continue
		}
		mark := marks.ChildString(rec.Cid.String())
		first, marked := since[rec.Cid]
		delete(since, rec.Cid)
		_, there := listed[rec.Cid]
		there = there || slices.ContainsFunc(followed, func(live Collection) bool { return live.Cid == rec.Cid })

		switch {
		case there && marked: // listed again
			err = c.ds.Delete(ctx, mark)
		case there:
		case !marked && delay > 0: // the wait starts
			err = c.ds.Put(ctx, mark, []byte(now.UTC().Format(time.RFC3339)))
		case now.Sub(first) >= delay: // the wait is over, or there is none
			if err = c.drop(ctx, rec.Cid); err == nil {
				err = c.ds.Delete(ctx, mark)
			}
		}
		if err != nil {
			return err
		}
	}

	// what is left marks files that went another way
	for gone := range since {
		if err := c.ds.Delete(ctx, marks.ChildString(gone.String())); err != nil {
			return err
		}
	}
	return nil
}

func (c *Collaborators) dropDelay() time.Duration {
	settings := c.settings()
	return settings.DropDelay.WithDefault(config.DefaultEdubaDropDelay)
}

// unlistedSince returns when each file below parent, which is unlistedKey
// or the part of it for one collaborator, was first missing from a list.
func (c *Collaborators) unlistedSince(ctx context.Context, parent datastore.Key) (map[cid.Cid]time.Time, error) {
	entries, err := c.entries(ctx, query.Query{Prefix: parent.String()})
	if err != nil {
		return nil, err
	}
	since := make(map[cid.Cid]time.Time, len(entries))
	for _, entry := range entries {
		target, err := cid.Decode(datastore.RawKey(entry.Key).BaseNamespace())
		if err != nil {
			return nil, err
		}
		first, err := time.Parse(time.RFC3339, string(entry.Value))
		if err != nil {
			return nil, err
		}
		since[target] = first
	}
	return since, nil
}

// Unlisted returns the files that are waiting to be let go.
func (c *Collaborators) Unlisted(ctx context.Context) ([]UnlistedFile, error) {
	since, err := c.unlistedSince(ctx, unlistedKey)
	if err != nil {
		return nil, err
	}
	records, err := c.store.List(ctx)
	if err != nil {
		return nil, err
	}
	delay := c.dropDelay()
	var waiting []UnlistedFile
	for _, rec := range records {
		if first, marked := since[rec.Cid]; marked && rec.From != "" {
			waiting = append(waiting, UnlistedFile{Cid: rec.Cid, From: rec.From, DropAt: first.Add(delay)})
		}
	}
	return waiting, nil
}

// Trust extends the collaboration with id to the files that id took from
// other nodes, and replicates them. For a node that is trusted already it
// brings the registrations up to date.
func (c *Collaborators) Trust(ctx context.Context, id peer.ID) error {
	collaborating, err := c.ds.Has(ctx, collaboratorsKey.ChildString(id.String()))
	if err != nil {
		return err
	}
	if !collaborating {
		return fmt.Errorf("%s: %w", id, ErrNotCollaborating)
	}
	// as with Add, a node that cannot be read stays as it is
	state, err := c.read(ctx, id)
	if err != nil {
		return err
	}
	if err := c.ds.Put(ctx, trustedKey.ChildString(id.String()), nil); err != nil {
		return err
	}
	return c.mirror(ctx, id, state)
}

// Untrust takes the collaboration with id back to what id added itself, and
// removes the files that id passed on.
func (c *Collaborators) Untrust(ctx context.Context, id peer.ID) error {
	if err := c.ds.Delete(ctx, trustedKey.ChildString(id.String())); err != nil {
		return err
	}
	return c.dropFrom(ctx, id, func(rec ondemandpin.Record) bool { return rec.Origin != "" })
}

// Trusted returns the collaborators that are trusted.
func (c *Collaborators) Trusted(ctx context.Context) ([]peer.ID, error) {
	return c.ids(ctx, trustedKey)
}

// Remove ends the collaboration with id and the trust in it. With prune it
// also removes every file that was taken from id.
func (c *Collaborators) Remove(ctx context.Context, id peer.ID, prune bool) error {
	key := collaboratorsKey.ChildString(id.String())
	collaborating, err := c.ds.Has(ctx, key)
	if err != nil {
		return err
	}
	if !collaborating {
		return fmt.Errorf("%s: %w", id, ErrNotCollaborating)
	}
	if err := c.ds.Delete(ctx, key); err != nil {
		return err
	}
	if err := c.ds.Delete(ctx, trustedKey.ChildString(id.String())); err != nil {
		return err
	}
	// what is kept of its files no longer waits to be let go
	if err := c.clear(ctx, unlistedKey.ChildString(id.String())); err != nil {
		return err
	}
	if !prune {
		return nil
	}
	return c.dropFrom(ctx, id, func(ondemandpin.Record) bool { return true })
}

// List returns the nodes this node collaborates with.
func (c *Collaborators) List(ctx context.Context) ([]peer.ID, error) {
	return c.ids(ctx, collaboratorsKey)
}

// visible returns the collaborators that are visible, as far as this node knows, and
// those of them that are trusted.
func (c *Collaborators) visible(ctx context.Context) (collaborators, trusted []peer.ID, err error) {
	seen, err := c.ids(ctx, seenKey)
	if err != nil {
		return nil, nil, err
	}
	if collaborators, err = c.List(ctx); err != nil {
		return nil, nil, err
	}
	if trusted, err = c.Trusted(ctx); err != nil {
		return nil, nil, err
	}
	hidden := func(id peer.ID) bool { return !slices.Contains(seen, id) }
	collaborators, trusted = slices.DeleteFunc(collaborators, hidden), slices.DeleteFunc(trusted, hidden)
	slices.Sort(collaborators)
	slices.Sort(trusted)
	return collaborators, trusted, nil
}

// ids returns the peer IDs that are stored below parent.
func (c *Collaborators) ids(ctx context.Context, parent datastore.Key) ([]peer.ID, error) {
	names, err := c.names(ctx, parent)
	if err != nil {
		return nil, err
	}
	ids := make([]peer.ID, 0, len(names))
	for _, name := range names {
		id, err := peer.Decode(name)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// Block removes the registration of target and keeps collaborations from
// bringing it back.
func (c *Collaborators) Block(ctx context.Context, target cid.Cid) error {
	if err := c.ds.Put(ctx, blockedKey.ChildString(target.String()), nil); err != nil {
		return err
	}
	err := c.drop(ctx, target)
	if errors.Is(err, ondemandpin.ErrNotRegistered) {
		return nil
	}
	return err
}

// Unblock lets collaborations register target again.
func (c *Collaborators) Unblock(ctx context.Context, target cid.Cid) error {
	return c.ds.Delete(ctx, blockedKey.ChildString(target.String()))
}

// Blocked returns the CIDs that collaborations leave out.
func (c *Collaborators) Blocked(ctx context.Context) ([]cid.Cid, error) {
	names, err := c.names(ctx, blockedKey)
	if err != nil {
		return nil, err
	}
	blocked := make([]cid.Cid, 0, len(names))
	for _, name := range names {
		target, err := cid.Decode(name)
		if err != nil {
			return nil, err
		}
		blocked = append(blocked, target)
	}
	return blocked, nil
}

// dropFrom removes the registrations taken from id that gone reports.
func (c *Collaborators) dropFrom(ctx context.Context, id peer.ID, gone func(ondemandpin.Record) bool) error {
	records, err := c.store.List(ctx)
	if err != nil {
		return err
	}
	for _, rec := range records {
		if rec.From != id || !gone(rec) {
			continue
		}
		if err := c.drop(ctx, rec.Cid); err != nil {
			return err
		}
	}
	return nil
}

// drop removes a registration and the copy the checker pinned for it, as
// "ipfs pin ondemand rm" does.
func (c *Collaborators) drop(ctx context.Context, target cid.Cid) error {
	return ondemandpin.Drop(ctx, c.store, c.pins, c.api.Pin(), target)
}

// names returns the last part of every key below parent.
func (c *Collaborators) names(ctx context.Context, parent datastore.Key) ([]string, error) {
	entries, err := c.entries(ctx, query.Query{Prefix: parent.String(), KeysOnly: true})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, datastore.RawKey(entry.Key).BaseNamespace())
	}
	return names, nil
}

func (c *Collaborators) entries(ctx context.Context, q query.Query) ([]query.Entry, error) {
	results, err := c.ds.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	return results.Rest()
}

// clear removes every key below parent.
func (c *Collaborators) clear(ctx context.Context, parent datastore.Key) error {
	entries, err := c.entries(ctx, query.Query{Prefix: parent.String(), KeysOnly: true})
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := c.ds.Delete(ctx, datastore.RawKey(entry.Key)); err != nil {
			return err
		}
	}
	return nil
}
