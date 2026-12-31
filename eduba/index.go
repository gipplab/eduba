package eduba

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	"github.com/ipfs/kubo/config"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
)

const (
	indexVersion = 1
	indexPinName = "eduba:index"

	indexInterval = 10 * time.Second
)

// indexKey holds the CID of the index that the state points at.
var indexKey = datastore.NewKey("/eduba/index")

// index is what a node publishes for the search: every single file that it
// added itself, also the ones inside folders.
type index struct {
	Version int
	Files   []IndexedFile
}

// IndexedFile is a file with what it can be found by.
type IndexedFile struct {
	Cid  cid.Cid
	Path string // the name of the file, after the folders it is in
}

// Indexer publishes the index of this node and keeps it in step with the
// registrations.
type Indexer struct {
	api      coreiface.CoreAPI
	ds       datastore.Datastore
	settings func() config.Eduba
	own      *inventory
	files    []IndexedFile // what the published index has
}

// NewIndexer asks for the settings whenever it needs them, so a changed
// setting applies without a restart.
func NewIndexer(api coreiface.CoreAPI, store *ondemandpin.Store, ds datastore.Datastore, settings func() config.Eduba) (*Indexer, error) {
	own, err := newInventory(api, store)
	if err != nil {
		return nil, err
	}
	return &Indexer{api: api, ds: ds, settings: settings, own: own}, nil
}

// Run keeps the index up to date until ctx is done.
func (i *Indexer) Run(ctx context.Context) {
	every(ctx, indexInterval, func(ctx context.Context) {
		if err := i.sync(ctx); err != nil && ctx.Err() == nil {
			log.Warnw("indexing failed, trying again", "error", err)
		}
	})
}

func (i *Indexer) sync(ctx context.Context) error {
	settings := i.settings()
	if !settings.Search.WithDefault(true) || !settings.Visible.WithDefault(false) {
		return i.withdraw(ctx)
	}
	own, err := i.own.list(ctx)
	if err != nil {
		return err
	}
	if len(own) == 0 {
		return i.withdraw(ctx)
	}
	if slices.Equal(own, i.files) {
		return nil
	}
	if err := i.publish(ctx, own); err != nil {
		return err
	}
	i.files = own
	return nil
}

func (i *Indexer) publish(ctx context.Context, own []IndexedFile) error {
	data, err := encodeIndex(own)
	if err != nil {
		return err
	}
	file, err := pinFile(ctx, i.api, data, indexPinName)
	if err != nil {
		return err
	}
	return replacePin(ctx, i.api, i.ds, indexKey, file)
}

// withdraw takes the index back. The next state that is published has none.
func (i *Indexer) withdraw(ctx context.Context) error {
	i.files = nil
	published, err := storedCid(ctx, i.ds, indexKey)
	if err != nil || !published.Defined() {
		return err
	}
	if err := i.ds.Delete(ctx, indexKey); err != nil {
		return err
	}
	return i.api.Pin().Rm(ctx, path.FromCid(published))
}

// encodeIndex leaves out the last files if there are too many for other nodes
// to read. It compresses the rest, because a home connection may take seconds
// for a few hundred kilobytes.
func encodeIndex(listed []IndexedFile) ([]byte, error) {
	data, err := json.Marshal(index{Version: indexVersion, Files: listed})
	if err != nil {
		return nil, err
	}
	if len(data) > maxStateSize {
		fits := int(0.9 * maxStateSize / float64(len(data)) * float64(len(listed)))
		log.Warnw("too many files for one index, leaving some out", "files", len(listed), "listed", fits)
		return encodeIndex(listed[:fits])
	}
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// decodeIndex reads an index that another node wrote. It bounds what it reads
// and also what that unpacks to.
func decodeIndex(r io.Reader) ([]IndexedFile, error) {
	unpacked, err := gzip.NewReader(io.LimitReader(r, maxStateSize))
	if err != nil {
		return nil, fmt.Errorf("decoding index: %w", err)
	}
	var found index
	if err := json.NewDecoder(io.LimitReader(unpacked, maxStateSize)).Decode(&found); err != nil {
		return nil, fmt.Errorf("decoding index: %w", err)
	}
	if found.Version != indexVersion {
		return nil, fmt.Errorf("decoding index: %w: %d", ErrVersion, found.Version)
	}
	for _, file := range found.Files {
		if !file.Cid.Defined() {
			return nil, errors.New("index lists a file without a CID")
		}
	}
	return found.Files, nil
}

func fetchIndex(ctx context.Context, api coreiface.CoreAPI, c cid.Cid) ([]IndexedFile, error) {
	file, err := openFile(ctx, api, path.FromCid(c))
	if err != nil {
		return nil, fmt.Errorf("fetching index: %w", err)
	}
	defer file.Close()
	return decodeIndex(file)
}

// ReadIndex returns the single files that the node id publishes, which are
// none if it publishes no index.
func ReadIndex(ctx context.Context, api coreiface.CoreAPI, id peer.ID) ([]IndexedFile, error) {
	state, err := Read(ctx, api, id)
	if err != nil || !state.Index.Defined() {
		return nil, err
	}
	return fetchIndex(ctx, api, state.Index)
}

// OwnIndex returns the single files of this node, also while it publishes no
// index. It prefers a published one, since reading thousands of files anew can
// take a small node seconds.
func OwnIndex(ctx context.Context, api coreiface.CoreAPI, store *ondemandpin.Store, ds datastore.Datastore) ([]IndexedFile, error) {
	published, err := storedCid(ctx, ds, indexKey)
	if err != nil {
		return nil, err
	}
	if published.Defined() {
		return fetchIndex(ctx, api, published)
	}
	own, err := newInventory(api, store)
	if err != nil {
		return nil, err
	}
	return own.list(ctx)
}
