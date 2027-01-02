package eduba

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	gopath "path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ipfs/boxo/blockstore"
	"github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/ipld/unixfs"
	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/boxo/mfs"
	"github.com/ipfs/boxo/path"
	pin "github.com/ipfs/boxo/pinning/pinner"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	ipld "github.com/ipfs/go-ipld-format"
	"github.com/ipfs/kubo/config"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/core/coreiface/options"
	"github.com/ipfs/kubo/ondemandpin"
)

const (
	// liveLifetime is how long the name of a collection is valid once it was
	// signed. It is long, so that the name can outlast its owner for a while.
	liveLifetime = 365 * 24 * time.Hour

	// liveRenewal is when a name is signed anew without a change. Kubo announces
	// every name every 4 hours, but does not extend one that is valid for longer.
	liveRenewal = 30 * 24 * time.Hour

	liveKeyPrefix = "eduba-live-"

	// uploadPinName is the name of the pins that keep what is on its way into a
	// collection. Each is on a folder around it that is one of a kind, so that it is
	// never a pin of something else. The UI pins its uploads like that too.
	uploadPinName = "eduba:upload"
)

// liveKey has a child for every live collection, by its IPNS name.
var liveKey = datastore.NewKey("/eduba/live")

var (
	ErrLive    = errors.New("a live collection has exactly these files already")
	ErrNotLive = errors.New("not a live collection of this node")
)

// changing lets one change of a collection through at a time. Every command has
// Collections of its own.
var changing sync.Mutex

// A Collection is a folder of this node that can change. Each version has its own
// CID and is registered like any other folder, while the IPNS name stays. No
// collection of this node has the same version as another one.
type Collection struct {
	Name     ipns.Name
	Key      string  // what the key of the name is called in the keystore
	Cid      cid.Cid // the current version
	Changed  time.Time
	Archived bool `json:",omitempty"` // the current version stays registered when the next one replaces it

	Published cid.Cid `json:",omitzero"` // the version the name leads to
	Signed    time.Time

	// Record is what the owner signed, if that is another node. Signed is then when
	// this node last announced it.
	Record []byte `json:",omitempty"`
}

// followed reports whether the collection belongs to another node.
func (c Collection) followed() bool { return c.Record != nil }

// Collections are the live collections of this node. It lists those that the node
// follows as well, but only their owners can change them.
type Collections struct {
	api     coreiface.CoreAPI
	gc      blockstore.GCLocker
	pins    pin.Pinner
	store   *ondemandpin.Store
	ds      datastore.Datastore
	checker *ondemandpin.Checker // nil while on-demand pinning is disabled
	layout  []mfs.Option
}

// NewCollections takes the layout of the folders that a change writes.
func NewCollections(api coreiface.CoreAPI, gc blockstore.GCLocker, pins pin.Pinner, store *ondemandpin.Store, ds datastore.Datastore, checker *ondemandpin.Checker, layout ...mfs.Option) *Collections {
	return &Collections{api: api, gc: gc, pins: pins, store: store, ds: ds, checker: checker, layout: layout}
}

// Run keeps the names up to date until ctx is done.
func (c *Collections) Run(ctx context.Context) {
	if err := c.releaseUnfinished(ctx); err != nil {
		log.Warnw("removing unfinished uploads", "error", err)
	}
	every(ctx, publishInterval, func(ctx context.Context) {
		if err := c.publish(ctx); err != nil && ctx.Err() == nil {
			log.Warnw("publishing live collections failed, trying again", "error", err)
		}
	})
}

// publish has the names lead to the current versions.
func (c *Collections) publish(ctx context.Context) error {
	collections, err := c.List(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, live := range collections {
		if live.followed() || live.Published == live.Cid && time.Since(live.Signed) < liveRenewal {
			continue
		}
		signed := time.Now()
		_, err := c.api.Name().Publish(ctx, path.FromCid(live.Cid), options.Name.Key(live.Key),
			options.Name.ValidTime(liveLifetime), options.Name.AllowOffline(true))
		if err == nil {
			err = c.published(ctx, live.Name, live.Cid, signed)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", live.Name, err))
		}
	}
	return errors.Join(failed...)
}

// published takes note of what a name leads to. The collection may have changed or
// ended in the meantime.
func (c *Collections) published(ctx context.Context, name ipns.Name, version cid.Cid, signed time.Time) error {
	changing.Lock()
	defer changing.Unlock()
	live, err := c.get(ctx, name)
	if errors.Is(err, ErrNotLive) {
		return nil
	}
	if err != nil {
		return err
	}
	live.Published, live.Signed = version, signed.UTC()
	return saveLive(ctx, c.ds, live)
}

// List returns the collections, the one that changed last first.
func (c *Collections) List(ctx context.Context) ([]Collection, error) {
	stored, err := children[Collection](ctx, c.ds, liveKey)
	if err != nil {
		return nil, err
	}
	return slices.SortedFunc(maps.Values(stored), func(a, b Collection) int { return b.Changed.Compare(a.Changed) }), nil
}

// Add makes a folder live and registers it under title, if it is not registered
// yet. One that is registered stays as an archive when the collection changes,
// unless replace is set. The name belongs to the key that keyName stands for, or to
// a new one.
func (c *Collections) Add(ctx context.Context, folder cid.Cid, title, keyName string, replace bool) (Collection, error) {
	if _, err := c.open(ctx, folder); err != nil {
		return Collection{}, err
	}
	changing.Lock()
	defer changing.Unlock()
	if err := c.ensureUnused(ctx, folder); err != nil {
		return Collection{}, err
	}
	key, err := c.key(ctx, keyName)
	if err != nil {
		return Collection{}, err
	}
	known, err := c.enter(ctx, folder, title)
	if err != nil {
		return Collection{}, err
	}
	if c.checker != nil {
		c.checker.Enqueue(folder)
	}
	live := Collection{
		Name:     ipns.NameFromPeer(key.ID()),
		Key:      key.Name(),
		Cid:      folder,
		Changed:  time.Now().UTC(),
		Archived: known && !replace,
	}
	return live, saveLive(ctx, c.ds, live)
}

// key returns the key called name, which no collection has yet, or a new one
// without a name.
func (c *Collections) key(ctx context.Context, name string) (coreiface.Key, error) {
	if name == "" {
		return c.api.Key().Generate(ctx, liveKeyPrefix+strings.ToLower(rand.Text()[:8]), options.Key.Type(options.Ed25519Key))
	}
	if name == "self" {
		return nil, errors.New("the key of the node itself is for the list of its files")
	}
	keys, err := c.api.Key().List(ctx)
	if err != nil {
		return nil, err
	}
	n := slices.IndexFunc(keys, func(key coreiface.Key) bool { return key.Name() == name })
	if n < 0 {
		return nil, fmt.Errorf("there is no key called %q", name)
	}
	switch live, err := c.get(ctx, ipns.NameFromPeer(keys[n].ID())); {
	case err == nil:
		return nil, fmt.Errorf("the key %q has a live collection already", name)
	case live.followed():
		return nil, fmt.Errorf("unfollow %s first, which is the live collection of the key %q", live.Name, name)
	case !errors.Is(err, ErrNotLive):
		return nil, err
	}
	return keys[n], nil
}

// Remove ends a collection for good, since its key goes too. The current version
// stays registered, as a folder that no longer changes.
func (c *Collections) Remove(ctx context.Context, name ipns.Name) (Collection, error) {
	changing.Lock()
	defer changing.Unlock()
	live, err := c.get(ctx, name)
	if err != nil {
		return Collection{}, err
	}
	if err := c.ds.Delete(ctx, liveKey.ChildString(name.String())); err != nil {
		return Collection{}, err
	}
	_, err = c.api.Key().Remove(ctx, live.Key)
	return live, err
}

// Archive keeps the current version registered when the collection changes.
func (c *Collections) Archive(ctx context.Context, name ipns.Name) (Collection, error) {
	changing.Lock()
	defer changing.Unlock()
	live, err := c.get(ctx, name)
	if err != nil {
		return Collection{}, err
	}
	live.Archived = true
	return live, saveLive(ctx, c.ds, live)
}

// Put copies files and folders into the folder to of a collection, and replaces
// what has the same name there. Each goes by the last part of its path. Of a folder
// that is given by its CID alone, everything that is in it is copied.
func (c *Collections) Put(ctx context.Context, name ipns.Name, to string, sources []path.Path) (Collection, error) {
	nodes := make([]ipld.Node, 0, len(sources))
	for _, source := range sources {
		node, err := c.api.ResolveNode(ctx, source)
		if err != nil {
			return Collection{}, err
		}
		nodes = append(nodes, node)
	}
	upload, err := c.protect(ctx, nodes)
	if err != nil {
		return Collection{}, err
	}
	defer func() {
		if err := c.release(context.WithoutCancel(ctx), upload); err != nil {
			log.Warnw("removing the pin of an upload", "error", err)
		}
	}()

	added := make(map[string]ipld.Node)
	for n, source := range sources {
		if segments := source.Segments(); len(segments) > 2 {
			added[segments[len(segments)-1]] = nodes[n]
		} else if err := c.collect(ctx, nodes[n].Cid(), added); err != nil {
			return Collection{}, err
		}
	}
	to = gopath.Join("/", to)
	return c.change(ctx, name, func(root *mfs.Root) error {
		folder, err := folderAt(root, to)
		// only what is known to be missing, since Mkdir replaces a folder it cannot read
		if errors.Is(err, os.ErrNotExist) {
			if err = mfs.Mkdir(root, to, mfs.MkdirOpts{Mkparents: true}); err == nil {
				folder, err = folderAt(root, to)
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", to, err)
		}
		for file, node := range added {
			if _, err := folder.Child(file); err == nil {
				if err := folder.Unlink(file); err != nil {
					return err
				}
			}
			if err := folder.AddChild(file, node); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
		return nil
	})
}

// collect adds what is in a folder to found, by name.
func (c *Collections) collect(ctx context.Context, folder cid.Cid, found map[string]ipld.Node) error {
	root, err := c.open(ctx, folder)
	if err != nil {
		return err
	}
	return root.GetDirectory().ForEachEntry(ctx, func(entry mfs.NodeListing) error {
		target, err := cid.Decode(entry.Hash)
		if err != nil {
			return err
		}
		found[entry.Name], err = c.api.Dag().Get(ctx, target)
		return err
	})
}

// protect pins nodes until they are released, and returns the CID to release. They
// share the pin of a folder with random names.
func (c *Collections) protect(ctx context.Context, nodes []ipld.Node) (cid.Cid, error) {
	folder := unixfs.EmptyDirNode()
	for _, node := range nodes {
		if err := folder.AddNodeLink(rand.Text(), node); err != nil {
			return cid.Undef, err
		}
	}
	if err := c.api.Dag().Add(ctx, folder); err != nil {
		return cid.Undef, err
	}
	return folder.Cid(), c.pin(ctx, folder, uploadPinName)
}

func (c *Collections) release(ctx context.Context, uploads ...cid.Cid) error {
	defer c.gc.PinLock(ctx).Unlock(ctx)
	for _, upload := range uploads {
		if err := c.pins.Unpin(ctx, upload, true); err != nil {
			return err
		}
	}
	return c.pins.Flush(ctx)
}

// releaseUnfinished is for the uploads that the last run of the node left.
func (c *Collections) releaseUnfinished(ctx context.Context) error {
	uploads, err := ondemandpin.PinsNamed(ctx, c.pins, uploadPinName)
	if err != nil {
		return err
	}
	return c.release(ctx, uploads.Keys()...)
}

// pin pins node under name, unless it has a pin by then. What is missing on this
// node is fetched before the pin lock is taken, which a garbage collection waits for.
func (c *Collections) pin(ctx context.Context, node ipld.Node, name string) error {
	if err := merkledag.FetchGraph(ctx, node.Cid(), c.api.Dag()); err != nil {
		return err
	}
	defer c.gc.PinLock(ctx).Unlock(ctx)
	if pinned, err := c.isPinned(ctx, node.Cid()); err != nil || pinned {
		return err
	}
	if err := c.pins.Pin(ctx, node, true, name); err != nil {
		return err
	}
	return c.pins.Flush(ctx)
}

// Drop removes files and folders from a collection, given by their paths in it.
func (c *Collections) Drop(ctx context.Context, name ipns.Name, files []string) (Collection, error) {
	return c.change(ctx, name, func(root *mfs.Root) error {
		for _, file := range files {
			parent, last := gopath.Split(gopath.Join("/", file))
			folder, err := folderAt(root, parent)
			if err == nil {
				err = folder.Unlink(last)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
		return nil
	})
}

// change has edit make the next version of a collection, which takes the place of
// the one before. What edit adds has to be pinned. If anything fails, the collection
// stays as it is.
func (c *Collections) change(ctx context.Context, name ipns.Name, edit func(*mfs.Root) error) (Collection, error) {
	live, before, err := c.current(ctx, name)
	if err != nil {
		return Collection{}, err
	}
	// Nobody else has the next version yet, so this node needs all of it, even if it
	// gave up its copy of the current one.
	if err := c.complete(ctx, before.Cid); err != nil {
		return Collection{}, err
	}

	changing.Lock()
	defer changing.Unlock()
	if live, before, err = c.current(ctx, name); err != nil {
		return Collection{}, err
	}
	root, err := c.open(ctx, before.Cid)
	if err != nil {
		return Collection{}, err
	}
	next, known, err := c.register(ctx, before, root, edit)
	if err != nil {
		return Collection{}, err
	}
	if next == before.Cid {
		return live, nil
	}

	ctx = context.WithoutCancel(ctx)
	if err := copyMetadata(ctx, c.ds, before.Cid, next); err != nil {
		return Collection{}, err
	}
	archived := live.Archived
	live.Cid, live.Changed, live.Archived = next, time.Now().UTC(), known
	if err := saveLive(ctx, c.ds, live); err != nil {
		return Collection{}, err
	}
	if c.checker != nil {
		c.checker.Enqueue(next)
	}
	if archived {
		return live, nil
	}
	if err := ondemandpin.Drop(ctx, c.store, c.pins, c.api.Pin(), before.Cid); err != nil {
		return Collection{}, err
	}
	return live, RemoveMetadata(ctx, c.ds, before.Cid)
}

// complete fetches what this node lacks of a version and pins it for the checker,
// unless it is pinned.
func (c *Collections) complete(ctx context.Context, version cid.Cid) error {
	if pinned, err := c.isPinned(ctx, version); err != nil || pinned {
		return err
	}
	node, err := c.api.Dag().Get(ctx, version)
	if err != nil {
		return err
	}
	return c.pin(ctx, node, ondemandpin.OnDemandPinName)
}

// register makes the version that follows before an entry of this node, which it
// stays if it was known as one already. No garbage collection gets in between.
func (c *Collections) register(ctx context.Context, before *ondemandpin.Record, root *mfs.Root, edit func(*mfs.Root) error) (next cid.Cid, known bool, err error) {
	defer c.gc.PinLock(ctx).Unlock(ctx)
	if pinned, err := c.isPinned(ctx, before.Cid); err != nil {
		return cid.Undef, false, err
	} else if !pinned {
		return cid.Undef, false, errors.New("this node let go of the collection just now, try again")
	}
	if err := edit(root); err != nil {
		return cid.Undef, false, err
	}
	node, err := root.GetDirectory().GetNode()
	if err != nil {
		return cid.Undef, false, err
	}
	next = node.Cid()
	if next == before.Cid {
		return next, true, nil
	}
	if err := c.ensureUnused(ctx, next); err != nil {
		return cid.Undef, false, err
	}
	if err := c.hold(ctx, next); err != nil {
		return cid.Undef, false, err
	}
	known, err = c.enter(ctx, next, before.Name)
	return next, known, err
}

// enter registers a folder as one of this node. known is whether it was registered
// before, also as one from another node. It then keeps its title.
func (c *Collections) enter(ctx context.Context, folder cid.Cid, title string) (known bool, err error) {
	if _, err := c.store.Get(ctx, folder); err == nil {
		known, title = true, ""
	}
	err = c.store.AddFrom(ctx, folder, title, "")
	if errors.Is(err, ondemandpin.ErrAlreadyRegistered) {
		err = nil
	}
	return known, err
}

// hold pins a new version for the checker and announces it. It reads nothing, since
// all parts of the version are pinned. A pin of the user stays as it is.
func (c *Collections) hold(ctx context.Context, version cid.Cid) error {
	if pinned, err := c.isPinned(ctx, version); err != nil || pinned {
		return err
	}
	if err := c.pins.PinWithMode(ctx, version, pin.Recursive, ondemandpin.OnDemandPinName); err != nil {
		return err
	}
	if c.checker != nil {
		if err := c.checker.Announce(version); err != nil {
			log.Warnw("announcing a live collection", "cid", version, "error", err)
		}
	}
	return c.pins.Flush(ctx)
}

// isPinned reports whether target has a recursive pin of its own.
func (c *Collections) isPinned(ctx context.Context, target cid.Cid) (bool, error) {
	_, pinned, err := c.pins.IsPinnedWithType(ctx, target, pin.Recursive)
	return pinned, err
}

func (c *Collections) open(ctx context.Context, folder cid.Cid) (*mfs.Root, error) {
	fetching, cancel := context.WithTimeout(ctx, config.DefaultMFSFetchTimeout)
	defer cancel()
	node, err := c.api.Dag().Get(fetching, folder)
	if err != nil {
		return nil, err
	}
	if node, ok := node.(*merkledag.ProtoNode); ok {
		if root, err := mfs.NewRoot(ctx, c.api.Dag(), node, nil, nil, c.layout...); err == nil {
			return root, nil
		}
	}
	return nil, fmt.Errorf("%s is not a folder", folder)
}

func folderAt(root *mfs.Root, at string) (*mfs.Directory, error) {
	found, err := mfs.Lookup(root, at)
	if err != nil {
		return nil, err
	}
	folder, ok := found.(*mfs.Directory)
	if !ok {
		return nil, fmt.Errorf("%s is not a folder", at)
	}
	return folder, nil
}

// ensureUnused reports ErrLive if version is the current one of a collection.
func (c *Collections) ensureUnused(ctx context.Context, version cid.Cid) error {
	collections, err := c.List(ctx)
	if slices.ContainsFunc(collections, func(live Collection) bool { return live.Cid == version }) {
		return fmt.Errorf("%s: %w", version, ErrLive)
	}
	return err
}

// current returns a collection and the entry of its current version.
func (c *Collections) current(ctx context.Context, name ipns.Name) (Collection, *ondemandpin.Record, error) {
	live, err := c.get(ctx, name)
	if err != nil {
		return Collection{}, nil, err
	}
	entry, err := c.store.Get(ctx, live.Cid)
	return live, entry, err
}

// get is readLive for a collection that this node can change.
func (c *Collections) get(ctx context.Context, name ipns.Name) (Collection, error) {
	live, err := readLive(ctx, c.ds, name)
	if err == nil && (!live.Cid.Defined() || live.followed()) {
		err = fmt.Errorf("%s: %w", name, ErrNotLive)
	}
	return live, err
}

// readLive returns the collection with that name, which is empty if there is none.
func readLive(ctx context.Context, ds datastore.Datastore, name ipns.Name) (Collection, error) {
	var live Collection
	err := getJSON(ctx, ds, liveKey.ChildString(name.String()), &live)
	return live, err
}

func saveLive(ctx context.Context, ds datastore.Datastore, live Collection) error {
	return putJSON(ctx, ds, liveKey.ChildString(live.Name.String()), live)
}
