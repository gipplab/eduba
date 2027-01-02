package eduba

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	uio "github.com/ipfs/boxo/ipld/unixfs/io"
	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/kubo/ondemandpin"
)

// announceInterval is how often this node puts the names it follows back into the
// DHT, which forgets them after 48 hours. So a name outlasts its owner.
const announceInterval = 12 * time.Hour

// ErrOwnCollection is returned for the name of a live collection of this node.
var ErrOwnCollection = errors.New("this live collection belongs to this node")

// Follow registers a live collection of another node under title, and its next
// versions as they come. One that is followed already is brought up to date.
func (c *Collaborators) Follow(ctx context.Context, name ipns.Name, title string) (Collection, error) {
	if err := c.catchUp(ctx, name); err != nil {
		return Collection{}, err
	}
	live, err := readLive(ctx, c.ds, name)
	switch {
	case err != nil:
		return Collection{}, err
	case live.followed():
		return live, nil
	case live.Cid.Defined():
		return Collection{}, fmt.Errorf("%s: %w", name, ErrOwnCollection)
	}

	live.Name = name
	next, err := c.newest(ctx, live)
	if err == nil {
		err = c.replace(ctx, live, next, title)
	}
	if err != nil {
		return Collection{}, err
	}
	return readLive(ctx, c.ds, name)
}

// Unfollow ends that. The current version stays as a folder of this node, which no
// longer changes.
func (c *Collaborators) Unfollow(ctx context.Context, name ipns.Name) (Collection, error) {
	changing.Lock()
	defer changing.Unlock()
	live, err := readLive(ctx, c.ds, name)
	if err != nil {
		return Collection{}, err
	}
	if !live.followed() {
		return Collection{}, fmt.Errorf("%s: %w", name, ErrNotLive)
	}
	if err := c.store.Reassign(ctx, live.Cid, "", ""); err != nil && !errors.Is(err, ondemandpin.ErrNotRegistered) {
		return Collection{}, err
	}
	if err := c.ds.Delete(ctx, liveKey.ChildString(name.String())); err != nil {
		return Collection{}, err
	}
	if err := c.clear(ctx, unlistedKey.ChildString(name.Peer().String())); err != nil {
		return Collection{}, err
	}
	return live, c.dropFrom(ctx, name.Peer(), func(ondemandpin.Record) bool { return true })
}

// followCollections brings every collection that this node follows up to date.
func (c *Collaborators) followCollections(ctx context.Context) {
	followed, err := c.followed(ctx)
	if err != nil {
		log.Warnw("listing live collections", "error", err)
		return
	}
	for _, live := range followed {
		if err := c.catchUp(ctx, live.Name); err != nil && ctx.Err() == nil {
			log.Infow("live collection not followed, keeping its current version", "name", live.Name, "error", err)
		}
	}
}

// catchUp takes the next version of a collection that is followed, if there is one,
// and lets go of the ones before. It also keeps the name of one whose owner is gone.
func (c *Collaborators) catchUp(ctx context.Context, name ipns.Name) error {
	live, err := readLive(ctx, c.ds, name)
	if err != nil || !live.followed() {
		return err
	}
	entry, err := c.store.Get(ctx, live.Cid)
	if errors.Is(err, ondemandpin.ErrNotRegistered) { // the user removed it
		_, err := c.Unfollow(ctx, name)
		return err
	}
	if err != nil {
		return err
	}
	next, err := c.newest(ctx, live)
	if err == nil && next.Cid != live.Cid {
		err = c.replace(ctx, live, next, entry.Name)
	}
	if err != nil {
		next = live
	}
	return errors.Join(err, c.announceName(ctx, next), c.letGoReplaced(ctx, next))
}

// newest looks up what the name of a collection leads to. A record that is older
// than the one in live does not count.
func (c *Collaborators) newest(ctx context.Context, live Collection) (Collection, error) {
	ctx, cancel := context.WithTimeout(ctx, followTimeout)
	defer cancel()
	record, err := lookUp(ctx, c.router, live.Name)
	if err != nil {
		return Collection{}, err
	}
	if live.followed() {
		records := [][]byte{live.Record, record}
		n, err := ipns.Validator{}.Select(string(live.Name.RoutingKey()), records)
		if err != nil {
			return Collection{}, err
		}
		record = records[n]
	}
	signed, err := ipns.UnmarshalRecord(record)
	if err != nil {
		return Collection{}, err
	}
	target, err := signed.Value()
	if err != nil {
		return Collection{}, err
	}
	node, err := c.api.ResolveNode(ctx, target)
	if err != nil {
		return Collection{}, err
	}
	if _, err := uio.NewDirectoryFromNode(c.api.Dag(), node); err != nil {
		return Collection{}, fmt.Errorf("%s does not lead to a folder: %w", live.Name, err)
	}
	live.Record, live.Cid = record, node.Cid()
	return live, nil
}

// replace registers next in the place of live, unless that changed or ended in the
// meantime.
func (c *Collaborators) replace(ctx context.Context, live, next Collection, title string) error {
	changing.Lock()
	defer changing.Unlock()
	if now, err := readLive(ctx, c.ds, live.Name); err != nil || now.Cid != live.Cid {
		return err
	}
	collections, err := children[Collection](ctx, c.ds, liveKey)
	if err != nil {
		return err
	}
	for _, other := range collections {
		if other.Cid == next.Cid && !other.followed() {
			return fmt.Errorf("%s: %w", next.Cid, ErrLive)
		}
	}

	if live.Cid.Defined() {
		if err := c.handOver(ctx, live, next); err != nil {
			return err
		}
	}
	if err := c.enter(ctx, next, title); err != nil {
		return err
	}
	if c.checker != nil {
		c.checker.Enqueue(next.Cid)
	}
	next.Changed, next.Published = time.Now().UTC(), next.Cid
	return saveLive(ctx, c.ds, next)
}

// handOver gives next the metadata of the version before. That one keeps its own if
// it stays, which is so if the user added it.
func (c *Collaborators) handOver(ctx context.Context, live, next Collection) error {
	before, err := c.store.Get(ctx, live.Cid)
	if err != nil {
		return err
	}
	if err := copyMetadata(ctx, c.ds, live.Cid, next.Cid); err != nil || before.From != live.Name.Peer() {
		return err
	}
	return RemoveMetadata(ctx, c.ds, live.Cid)
}

// enter registers the current version with the name as its source, since the owner is
// not known. A version that a collaboration brought is no longer part of that, and
// one that the user added stays as it is.
func (c *Collaborators) enter(ctx context.Context, live Collection, title string) error {
	known, err := c.store.Get(ctx, live.Cid)
	if errors.Is(err, ondemandpin.ErrNotRegistered) {
		return c.store.AddFrom(ctx, live.Cid, title, live.Name.Peer())
	}
	if err != nil {
		return err
	}
	collaborators, err := c.List(ctx)
	if err != nil || !slices.Contains(collaborators, known.From) {
		return err
	}
	return c.store.Reassign(ctx, live.Cid, title, live.Name.Peer())
}

// letGoReplaced treats a collection like a collaborator that lists nothing but the
// current version. The ones before stay until that is here or has enough copies.
func (c *Collaborators) letGoReplaced(ctx context.Context, live Collection) error {
	undecided, err := c.store.Undecided(ctx)
	if err != nil || slices.Contains(undecided, live.Cid) {
		return err
	}
	if entry, err := c.store.Get(ctx, live.Cid); err != nil || entry.LastResult == "storage-limit" {
		return err
	}
	return c.letGo(ctx, live.Name.Peer(), nil)
}

func (c *Collaborators) announceName(ctx context.Context, live Collection) error {
	if time.Since(live.Signed) < announceInterval {
		return nil
	}
	if err := c.router.PutValue(ctx, string(live.Name.RoutingKey()), live.Record); err != nil {
		return fmt.Errorf("announcing the name: %w", err)
	}
	changing.Lock()
	defer changing.Unlock()
	if now, err := readLive(ctx, c.ds, live.Name); err != nil || now.Cid != live.Cid {
		return err
	}
	live.Signed = time.Now().UTC()
	return saveLive(ctx, c.ds, live)
}

// followed returns the collections of other nodes that this one follows.
func (c *Collaborators) followed(ctx context.Context) ([]Collection, error) {
	stored, err := children[Collection](ctx, c.ds, liveKey)
	if err != nil {
		return nil, err
	}
	var followed []Collection
	for _, live := range stored {
		if live.followed() {
			followed = append(followed, live)
		}
	}
	return followed, nil
}
