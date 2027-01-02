package eduba

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	"github.com/ipfs/go-datastore/query"
	"github.com/ipfs/kubo/config"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
)

const (
	indexVersion = 1
	indexPinName = "eduba:index"

	indexInterval = 10 * time.Second

	// refreshInterval keeps keywords that arrive a few at a time from
	// publishing a new index every time.
	refreshInterval = time.Hour

	// limits for what is said about a file, in characters
	maxTitleLength   = 200
	maxKeywordLength = 60
	maxKeywords      = 30
	maxSourceLength  = 500
	maxLicenseLength = 100
)

// indexKey holds the CID of the index that the state points at.
var indexKey = datastore.NewKey("/eduba/index")

// Index is what a node publishes for the search: every single file that it
// added itself, also the ones inside folders. Metadata has what its user said
// about files and folders on any node, and what came with the entries that the
// node took from others.
type Index struct {
	Version  int
	Files    []IndexedFile
	Metadata Metadata `json:",omitempty"`
}

// IndexedFile is a file with what it can be found by.
type IndexedFile struct {
	Cid  cid.Cid
	Path string // the name of the file, after the folders it is in
	Description
}

// Description is what a user or an AI said about a file.
type Description struct {
	Title    string   `json:",omitempty"`
	Keywords []string `json:",omitempty"`
	Source   string   `json:",omitempty"` // where it comes from, such as a DOI or a link
	License  string   `json:",omitempty"`
}

func (d Description) empty() bool {
	return d.Title == "" && len(d.Keywords) == 0 && d.Source == "" && d.License == ""
}

// tidy brings a description into a form that can be shown, whoever wrote it.
func (d Description) tidy() Description {
	var keywords []string
	for _, word := range d.Keywords {
		word = oneLine(word, maxKeywordLength)
		again := slices.ContainsFunc(keywords, func(known string) bool { return strings.EqualFold(known, word) })
		if word != "" && !again && len(keywords) < maxKeywords {
			keywords = append(keywords, word)
		}
	}
	return Description{
		Title:    oneLine(d.Title, maxTitleLength),
		Keywords: keywords,
		Source:   oneLine(d.Source, maxSourceLength),
		License:  oneLine(d.License, maxLicenseLength),
	}
}

func oneLine(text string, limit int) string {
	return truncate(strings.Join(strings.Fields(text), " "), limit)
}

// Indexer publishes the index of this node and keeps it in step with the
// registrations. It has the files described if there is a key for that.
type Indexer struct {
	api      coreiface.CoreAPI
	ds       datastore.Datastore
	settings func() config.Eduba
	own      *inventory
	ai       *describer // nil on a node that is offline

	published   contents
	described   int
	publishedAt time.Time
}

// contents is what an index is made of.
type contents struct {
	files    []ownFile
	metadata map[cid.Cid]written
	entries  []File
	mirrored []string // of which nodes, and the CIDs of their indexes
}

// NewIndexer asks for the settings whenever it needs them, so a changed
// setting applies without a restart.
func NewIndexer(api coreiface.CoreAPI, store *ondemandpin.Store, ds datastore.Datastore, settings func() config.Eduba, online bool) (*Indexer, error) {
	own, err := newInventory(api, store)
	if err != nil {
		return nil, err
	}
	i := &Indexer{api: api, ds: ds, settings: settings, own: own}
	if online {
		i.ai = newDescriber(own, ds, settings)
	}
	return i, nil
}

// Run keeps the index up to date until ctx is done. A request to the AI can
// take minutes and does not hold up the index.
func (i *Indexer) Run(ctx context.Context) {
	if i.ai != nil {
		go every(ctx, askInterval, func(ctx context.Context) {
			if err := i.ai.sync(ctx); err != nil && ctx.Err() == nil {
				log.Warnw("describing files failed, trying again", "error", err)
			}
		})
	}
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
	now, err := i.contents(ctx)
	if err != nil {
		return err
	}
	if len(now.files) == 0 && len(now.metadata) == 0 && len(now.mirrored) == 0 {
		return i.withdraw(ctx)
	}
	var ai AIStatus
	if err := getJSON(ctx, i.ds, aiStatusKey, &ai); err != nil {
		return err
	}
	refresh := ai.Described != i.described && (ai.done() || time.Since(i.publishedAt) >= refreshInterval)
	if reflect.DeepEqual(now, i.published) && !refresh {
		return nil
	}
	if err := i.publish(ctx, now.files); err != nil {
		return err
	}
	i.published, i.described, i.publishedAt = now, ai.Described, time.Now()
	return nil
}

func (i *Indexer) contents(ctx context.Context) (now contents, err error) {
	if now.files, err = i.own.list(ctx); err != nil {
		return now, err
	}
	if now.metadata, err = children[written](ctx, i.ds, metadataKey); err != nil {
		return now, err
	}
	records, err := i.own.store.List(ctx)
	if err != nil {
		return now, err
	}
	now.entries = NewState("", records).Files
	results, err := i.ds.Query(ctx, query.Query{Prefix: mirroredKey.String(), Orders: []query.Order{query.OrderByKey{}}})
	if err != nil {
		return now, err
	}
	mirrored, err := results.Rest()
	for _, entry := range mirrored {
		now.mirrored = append(now.mirrored, entry.Key+string(entry.Value))
	}
	return now, err
}

func (i *Indexer) publish(ctx context.Context, own []ownFile) error {
	index, err := newIndex(ctx, i.own.store, i.ds, indexed(own))
	if err != nil {
		return err
	}
	data, err := encodeIndex(index)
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
	i.published = contents{}
	published, err := storedCid(ctx, i.ds, indexKey)
	if err != nil || !published.Defined() {
		return err
	}
	if err := i.ds.Delete(ctx, indexKey); err != nil {
		return err
	}
	return i.api.Pin().Rm(ctx, path.FromCid(published))
}

func indexed(own []ownFile) []IndexedFile {
	listed := make([]IndexedFile, 0, len(own))
	for _, file := range own {
		listed = append(listed, IndexedFile{Cid: file.cid, Path: file.path})
	}
	return listed
}

// newIndex adds the descriptions there are by now. What an AI said about a file
// that the user described is part of its metadata.
func newIndex(ctx context.Context, store *ondemandpin.Store, ds datastore.Datastore, listed []IndexedFile) (Index, error) {
	known, err := outcomes(ctx, ds)
	if err != nil {
		return Index{}, err
	}
	metadata, mirrored, err := ReadMetadata(ctx, store, ds)
	if err != nil {
		return Index{}, err
	}
	for c := range metadata {
		delete(known, c)
	}
	// what others said must not crowd out the files of this node
	if data, err := json.Marshal(mirrored); err == nil && len(data) < maxStateSize/4 {
		maps.Copy(metadata, mirrored)
	}
	for n, file := range listed {
		listed[n].Description = known[file.Cid].Description
	}
	return Index{Version: indexVersion, Files: listed, Metadata: metadata}, nil
}

// encodeIndex leaves out the last files if there are too many for other nodes
// to read. It compresses the rest, because a home connection may take seconds
// for a few hundred kilobytes.
func encodeIndex(index Index) ([]byte, error) {
	data, err := json.Marshal(index)
	if err != nil {
		return nil, err
	}
	if len(data) > maxStateSize {
		if len(index.Files) == 0 {
			return nil, errors.New("too much metadata for one index")
		}
		fits := int(0.9 * maxStateSize / float64(len(data)) * float64(len(index.Files)))
		log.Warnw("too many files for one index, leaving some out", "files", len(index.Files), "listed", fits)
		index.Files = index.Files[:fits]
		return encodeIndex(index)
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
func decodeIndex(r io.Reader) (Index, error) {
	unpacked, err := gzip.NewReader(io.LimitReader(r, maxStateSize))
	if err != nil {
		return Index{}, fmt.Errorf("decoding index: %w", err)
	}
	var found Index
	if err := json.NewDecoder(io.LimitReader(unpacked, maxStateSize)).Decode(&found); err != nil {
		return Index{}, fmt.Errorf("decoding index: %w", err)
	}
	if found.Version != indexVersion {
		return Index{}, fmt.Errorf("decoding index: %w: %d", ErrVersion, found.Version)
	}
	for n, file := range found.Files {
		if !file.Cid.Defined() {
			return Index{}, errors.New("index lists a file without a CID")
		}
		found.Files[n].Description = file.tidy()
	}
	for c, said := range found.Metadata {
		found.Metadata[c] = said.tidy()
	}
	return found, nil
}

func fetchIndex(ctx context.Context, api coreiface.CoreAPI, c cid.Cid) (Index, error) {
	file, err := openFile(ctx, api, path.FromCid(c))
	if err != nil {
		return Index{}, fmt.Errorf("fetching index: %w", err)
	}
	defer file.Close()
	return decodeIndex(file)
}

// Index returns the index that id publishes, which is empty if it publishes none. Of
// a node that is out of reach it is the one this node mirrors. With cached, this
// node does not ask id again if it did so a short while ago.
func (c *Collaborators) Index(ctx context.Context, id peer.ID, cached bool) (Index, error) {
	mirrored, err := storedCid(ctx, c.ds, mirroredKey.ChildString(id.String()))
	if err != nil {
		return Index{}, err
	}
	if !mirrored.Defined() {
		published, err := c.publishedIndex(ctx, id, cached)
		if err != nil || !published.Defined() {
			return Index{}, err
		}
		return fetchIndex(ctx, c.api, published)
	}

	limited, cancel := context.WithTimeout(ctx, indexTimeout)
	defer cancel()
	switch published, err := c.publishedIndex(limited, id, cached); {
	case err != nil || published == mirrored:
	case !published.Defined():
		return Index{}, nil
	default:
		if index, err := fetchIndex(limited, c.api, published); err == nil {
			return index, nil
		}
	}
	return readMirror(ctx, c.ds, id)
}

func (c *Collaborators) publishedIndex(ctx context.Context, id peer.ID, cached bool) (cid.Cid, error) {
	node, err := c.recall(ctx, id)
	if err != nil || !cached || time.Since(node.Asked) > followInterval {
		node.State, err = fetchState(ctx, c.api, c.router, id)
	}
	return node.State.Index, err
}

// OwnIndex returns the index of this node with the descriptions there are by
// now, also while it publishes none. It takes the files from a published one,
// since reading thousands of files anew can take a small node seconds.
func OwnIndex(ctx context.Context, api coreiface.CoreAPI, store *ondemandpin.Store, ds datastore.Datastore) (Index, error) {
	published, err := storedCid(ctx, ds, indexKey)
	if err != nil {
		return Index{}, err
	}
	if published.Defined() {
		index, err := fetchIndex(ctx, api, published)
		if err != nil {
			return Index{}, err
		}
		return newIndex(ctx, store, ds, index.Files)
	}
	own, err := newInventory(api, store)
	if err != nil {
		return Index{}, err
	}
	found, err := own.list(ctx)
	if err != nil {
		return Index{}, err
	}
	return newIndex(ctx, store, ds, indexed(found))
}
