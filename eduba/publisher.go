package eduba

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ipfs/boxo/files"
	"github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	logging "github.com/ipfs/go-log/v2"
	"github.com/ipfs/kubo/config"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/core/coreiface/options"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
)

var log = logging.Logger("eduba")

const (
	publishInterval = 10 * time.Second

	statePinName  = "eduba:state"
	markerPinName = "eduba:marker"
)

// publishedKey holds the CID of the state that the IPNS name points at.
var publishedKey = datastore.NewKey("/eduba/published")

// Publisher keeps what the node publishes in step with its registrations.
type Publisher struct {
	api           coreiface.CoreAPI
	store         *ondemandpin.Store
	ds            datastore.Datastore
	collaborators *Collaborators
	settings      func() config.Eduba
	counter       *counter
}

// NewPublisher returns a publisher that asks for the settings before every
// run, so a changed setting applies without a restart.
func NewPublisher(api coreiface.CoreAPI, store *ondemandpin.Store, ds datastore.Datastore, collaborators *Collaborators, settings func() config.Eduba) (*Publisher, error) {
	counter, err := newCounter(api)
	if err != nil {
		return nil, err
	}
	return &Publisher{api: api, store: store, ds: ds, collaborators: collaborators, settings: settings, counter: counter}, nil
}

// Run publishes until ctx is done.
func (p *Publisher) Run(ctx context.Context) {
	every(ctx, publishInterval, func(ctx context.Context) {
		if err := p.sync(ctx); err != nil && ctx.Err() == nil {
			log.Warnw("publishing failed, trying again", "error", err)
		}
	})
}

// every runs fn now and then once per interval, until ctx is done.
func every(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		fn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *Publisher) sync(ctx context.Context) error {
	settings := p.settings()
	visible := settings.Visible.WithDefault(false)
	accepted, err := acceptedInvites(ctx, p.ds)
	if err != nil {
		return err
	}
	if err := p.announce(ctx, visible, accepted); err != nil {
		return fmt.Errorf("announcing: %w", err)
	}

	published, err := storedCid(ctx, p.ds, publishedKey)
	if err != nil {
		return err
	}
	if !visible && !published.Defined() {
		return nil // this node never published, its IPNS name is left alone
	}

	state, err := p.state(ctx, settings, accepted)
	if err != nil {
		return err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	file, err := addFile(ctx, p.api, data, options.Unixfs.HashOnly(true))
	if err != nil {
		return err
	}
	if file.RootCid() == published {
		return nil
	}
	return p.publish(ctx, data)
}

// state is what the node shows: its registrations, its collaborators and what
// its invites derive for others to see while it is visible, and an empty list
// once it no longer is.
func (p *Publisher) state(ctx context.Context, settings config.Eduba, accepted []invite) (State, error) {
	if !settings.Visible.WithDefault(false) {
		return NewState("", nil), nil
	}
	records, err := p.store.List(ctx)
	if err != nil {
		return State{}, err
	}
	collections, err := children[Collection](ctx, p.ds, liveKey)
	if err != nil {
		return State{}, err
	}
	state := NewState(settings.Alias, records)
	state.Files = markLive(state.Files, collections)
	for n, file := range state.Files {
		state.Files[n].Count = p.counter.files(ctx, file.Cid)
	}
	if state.Index, err = storedCid(ctx, p.ds, indexKey); err != nil {
		return State{}, err
	}
	// a node that remembers no others cannot tell which of them are visible
	if settings.ShowCollaborators.WithDefault(true) && settings.RememberNodes.WithDefault(true) {
		if state.Collaborators, state.Trusted, err = p.collaborators.visible(ctx); err != nil {
			return State{}, err
		}
	}

	self, err := selfID(ctx, p.api)
	if err != nil {
		return State{}, err
	}
	own, ok, err := ownInvite(ctx, p.ds, self)
	if err != nil {
		return State{}, err
	}
	if ok {
		state.Invite = own.seal()
	}
	for _, inv := range accepted {
		state.Accepted = append(state.Accepted, inv.proof(self))
	}
	return state, nil
}

// publish points the IPNS name at data and lets go of the state it pointed
// at before.
func (p *Publisher) publish(ctx context.Context, data []byte) error {
	file, err := pinFile(ctx, p.api, data, statePinName)
	if err != nil {
		return err
	}
	if _, err := p.api.Name().Publish(ctx, file, options.Name.AllowOffline(true), options.Name.ValidTime(nameLifetime)); err != nil {
		return fmt.Errorf("publishing %s: %w", file, err)
	}
	return replacePin(ctx, p.api, p.ds, publishedKey, file)
}

// announce shows the files that others find a visible node by: the marker,
// and the meeting file of every invite it accepted.
func (p *Publisher) announce(ctx context.Context, visible bool, accepted []invite) error {
	if err := p.show(ctx, []byte(marker), markerPinName, visible); err != nil {
		return err
	}
	for _, inv := range accepted {
		if err := p.show(ctx, inv.meeting(), meetingPinName, visible); err != nil {
			return err
		}
	}
	return nil
}

// show pins a file on a visible node, which makes the node one of its
// providers, and unpins it on any other.
func (p *Publisher) show(ctx context.Context, content []byte, name string, visible bool) error {
	file := fileOf(content)
	_, pinned, err := p.api.Pin().IsPinned(ctx, file)
	if err != nil || pinned == visible {
		return err
	}
	if !visible {
		return p.api.Pin().Rm(ctx, file)
	}
	_, err = pinFile(ctx, p.api, content, name)
	return err
}

// pinFile stores data as a pinned file and announces it. Left alone, the provide
// system finds a new pin only on its next pass over the pinset.
func pinFile(ctx context.Context, api coreiface.CoreAPI, data []byte, name string) (path.ImmutablePath, error) {
	file, err := addFile(ctx, api, data, options.Unixfs.Pin(true, name))
	if err != nil {
		return file, err
	}
	if err := api.Routing().Provide(ctx, file); err != nil && !errors.Is(err, coreiface.ErrOffline) {
		return file, err
	}
	return file, nil
}

// addFile stores data as a file. The options are fixed, so a file has the same
// CID on every node.
func addFile(ctx context.Context, api coreiface.CoreAPI, data []byte, opts ...options.UnixfsAddOption) (path.ImmutablePath, error) {
	opts = append(opts, options.Unixfs.CidVersion(1), options.Unixfs.RawLeaves(true))
	return api.Unixfs().Add(ctx, files.NewBytesFile(data), opts...)
}

// fileOf is where addFile puts a file that fits into one block.
func fileOf(content []byte) path.ImmutablePath {
	return path.FromCid(merkledag.NewRawNode(content).Cid())
}

func selfID(ctx context.Context, api coreiface.CoreAPI) (peer.ID, error) {
	self, err := api.Key().Self(ctx)
	if err != nil {
		return "", err
	}
	return self.ID(), nil
}

// replacePin stores the CID of a pinned file under key and unpins the file that
// was there before.
func replacePin(ctx context.Context, api coreiface.CoreAPI, ds datastore.Datastore, key datastore.Key, file path.ImmutablePath) error {
	previous, err := storedCid(ctx, ds, key)
	if err != nil || previous == file.RootCid() {
		return err
	}
	if err := ds.Put(ctx, key, file.RootCid().Bytes()); err != nil {
		return err
	}
	if !previous.Defined() {
		return nil
	}
	return api.Pin().Rm(ctx, path.FromCid(previous))
}

// storedCid returns the CID under key, which is undefined without one.
func storedCid(ctx context.Context, ds datastore.Datastore, key datastore.Key) (cid.Cid, error) {
	value, err := ds.Get(ctx, key)
	if errors.Is(err, datastore.ErrNotFound) {
		return cid.Undef, nil
	}
	if err != nil {
		return cid.Undef, err
	}
	return cid.Cast(value)
}
