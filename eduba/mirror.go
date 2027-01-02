package eduba

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	gopath "path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
)

// mirrorInterval is how often the indexes of nodes are read that this one has
// files from without following them.
const mirrorInterval = time.Hour

// indexTimeout bounds the reading of an index that this node can do without. It is
// a variable for the tests.
var indexTimeout = 15 * time.Second

// A node that this one has files from has a child under both keys: the CID of its
// index, and the index itself. So what is said about the files stays when the node
// goes away.
var (
	mirroredKey   = datastore.NewKey("/eduba/mirrored")
	mirrorDataKey = datastore.NewKey("/eduba/mirror-data")
)

// Take adds a file or folder of id to the files of this node, under the title
// that it has there, and mirrors what is said about it. name is for the case that
// id is out of reach.
func (c *Collaborators) Take(ctx context.Context, id peer.ID, target cid.Cid, name string) error {
	if err := c.other(ctx, id); err != nil {
		return err
	}
	state := c.lastState(ctx, id)
	index := c.indexOf(ctx, id, state)
	if n := slices.IndexFunc(state.Files, func(f File) bool { return f.Cid == target }); n >= 0 {
		name = state.Files[n].Name
	} else if n := slices.IndexFunc(index.Files, func(f IndexedFile) bool { return f.Cid == target }); n >= 0 {
		name = gopath.Base(index.Files[n].Path)
	}
	if err := c.store.AddFrom(ctx, target, titled(name, index.descriptions()[target]), id); err != nil {
		return err
	}
	if c.checker != nil {
		c.checker.Enqueue(target)
	}
	c.mirrorIndex(ctx, id, state)
	return nil
}

// titled is what something that is taken from another node is called here: its
// title, with the ending that the name of a file has.
func titled(name string, said Description) string {
	if said.Title == "" {
		return name
	}
	ending := gopath.Ext(name)
	if len(ending) > 10 || !strings.ContainsFunc(ending, unicode.IsLetter) || strings.ContainsFunc(ending, unicode.IsSpace) {
		ending = "" // of a folder, such as "Version 1.2"
	}
	return strings.TrimSuffix(said.Title, ending) + ending
}

// indexOf returns the index that state points at, or the mirrored one if that is
// out of reach. Without either it is empty.
func (c *Collaborators) indexOf(ctx context.Context, id peer.ID, state State) Index {
	if state.Index.Defined() {
		ctx, cancel := context.WithTimeout(ctx, indexTimeout)
		defer cancel()
		if index, err := fetchIndex(ctx, c.api, state.Index); err == nil {
			return index
		}
	}
	index, err := readMirror(ctx, c.ds, id)
	if err != nil {
		log.Infow("nothing is known about the files of a node", "peer", id, "error", err)
	}
	return index
}

// mirrorIndex keeps the index that id publishes in state, if this node has files
// from it. Without it the files only lack what is said about them, so that is
// tried again later.
func (c *Collaborators) mirrorIndex(ctx context.Context, id peer.ID, state State) {
	if !state.Index.Defined() || !c.mirrorsIndexes() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, indexTimeout)
	defer cancel()
	if err := c.copyIndex(ctx, id, state.Index); err != nil {
		log.Infow("the index of a node is not mirrored", "peer", id, "error", err)
	}
}

func (c *Collaborators) copyIndex(ctx context.Context, id peer.ID, index cid.Cid) error {
	key := mirroredKey.ChildString(id.String())
	kept, err := storedCid(ctx, c.ds, key)
	if err != nil || kept == index {
		return err
	}
	from, err := c.sources(ctx)
	if err != nil || !slices.Contains(from, id) {
		return err
	}
	file, err := openFile(ctx, c.api, path.FromCid(index))
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxStateSize))
	if err != nil {
		return err
	}
	if _, err := decodeIndex(bytes.NewReader(data)); err != nil {
		return err
	}
	if err := c.ds.Put(ctx, mirrorDataKey.ChildString(id.String()), data); err != nil {
		return err
	}
	return c.ds.Put(ctx, key, index.Bytes())
}

func (c *Collaborators) mirrorsIndexes() bool {
	return c.settings().Search.WithDefault(true)
}

// sources returns the nodes that this one has files from, also those whose files
// another one passed on.
func (c *Collaborators) sources(ctx context.Context) ([]peer.ID, error) {
	records, err := c.store.List(ctx)
	if err != nil {
		return nil, err
	}
	found := make(map[peer.ID]struct{})
	for _, rec := range records {
		found[rec.From] = struct{}{}
		found[rec.Origin] = struct{}{}
	}
	delete(found, "")
	return slices.Collect(maps.Keys(found)), nil
}

// refreshMirror reads the nodes again that this one has files from. Those it
// collaborates with are read by follow.
func (c *Collaborators) refreshMirror(ctx context.Context) {
	if !c.mirrorsIndexes() {
		return
	}
	from, err := c.sources(ctx)
	if err != nil {
		log.Warnw("listing the nodes that files are from", "error", err)
		return
	}
	followed, err := c.List(ctx)
	if err != nil {
		log.Warnw("listing collaborators", "error", err)
		return
	}
	collections, err := c.followed(ctx)
	if err != nil {
		log.Warnw("listing live collections", "error", err)
		return
	}
	for _, live := range collections {
		followed = append(followed, live.Name.Peer()) // it stands for no node
	}
	for _, id := range from {
		if slices.Contains(followed, id) {
			continue
		}
		if _, err := c.read(ctx, id); err != nil && ctx.Err() == nil {
			log.Debugw("a node that files are from is out of reach", "peer", id, "error", err)
		}
	}
}

// tidyMirror lets go of the indexes of nodes that this one has no files from any
// more, and of all once Eduba.Search is off.
func (c *Collaborators) tidyMirror(ctx context.Context) error {
	var from []peer.ID
	if c.mirrorsIndexes() {
		var err error
		if from, err = c.sources(ctx); err != nil {
			return err
		}
	}
	kept, err := c.ids(ctx, mirroredKey)
	if err != nil {
		return err
	}
	for _, id := range kept {
		if slices.Contains(from, id) {
			continue
		}
		for _, parent := range []datastore.Key{mirroredKey, mirrorDataKey} {
			if err := c.ds.Delete(ctx, parent.ChildString(id.String())); err != nil {
				return err
			}
		}
	}
	return nil
}

// readMirror returns the index of id that this node keeps, which is empty if it
// keeps none.
func readMirror(ctx context.Context, ds datastore.Datastore, id peer.ID) (Index, error) {
	data, err := ds.Get(ctx, mirrorDataKey.ChildString(id.String()))
	if errors.Is(err, datastore.ErrNotFound) {
		return Index{}, nil
	}
	if err != nil {
		return Index{}, err
	}
	return decodeIndex(bytes.NewReader(data))
}

// descriptions returns everything that is said in the index.
func (i Index) descriptions() Metadata {
	found := make(Metadata, len(i.Files)+len(i.Metadata))
	for _, file := range i.Files {
		if !file.empty() {
			found[file.Cid] = file.Description
		}
	}
	maps.Copy(found, i.Metadata)
	return found
}

// others knows what an AI and the nodes that files came from say about them.
type others struct {
	ds      datastore.Datastore
	entries map[cid.Cid]File // what this node has registered
	said    map[peer.ID]Metadata
}

func readOthers(ctx context.Context, store *ondemandpin.Store, ds datastore.Datastore) (others, error) {
	records, err := store.List(ctx)
	if err != nil {
		return others{}, err
	}
	o := others{ds: ds, entries: make(map[cid.Cid]File, len(records)), said: make(map[peer.ID]Metadata)}
	for _, file := range NewState("", records).Files {
		o.entries[file.Cid] = file
		for _, id := range []peer.ID{file.From, file.Origin} {
			if _, known := o.said[id]; known || id == "" {
				continue
			}
			index, err := readMirror(ctx, ds, id)
			if err != nil {
				log.Warnw("a mirrored index cannot be read", "peer", id, "error", err)
			}
			o.said[id] = index.descriptions()
		}
	}
	return o, nil
}

// about returns what an AI said about c, or else the node that c was taken from.
// Nobody else has a say about an entry of this node. What is no entry may be a file
// in a folder that was taken from any of them.
func (o others) about(ctx context.Context, c cid.Cid) (Description, error) {
	var ai outcome
	if err := getJSON(ctx, o.ds, describedKey.ChildString(c.String()), &ai); err != nil || !ai.empty() {
		return ai.Description, err
	}
	from := slices.Sorted(maps.Keys(o.said))
	if entry, ok := o.entries[c]; ok {
		from = []peer.ID{entry.From, entry.Origin}
	}
	for _, id := range from {
		if said := o.said[id][c]; !said.empty() {
			return said, nil
		}
	}
	return Description{}, nil
}
