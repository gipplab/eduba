package eduba

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-datastore"
	"github.com/ipfs/go-datastore/query"
	"github.com/ipfs/kubo/core/coreiface/options"
	"github.com/libp2p/go-libp2p/core/peer"
)

// seenKey has a child for every node whose state this node has read.
var seenKey = datastore.NewKey("/eduba/seen")

// SeenNode is what this node remembers of another one. Its state has only the
// name once a garbage collection took the rest.
type SeenNode struct {
	ID    peer.ID
	State State
}

// sighting is a SeenNode as it is stored under its peer ID. The state stays
// where reading it left it, without a pin.
type sighting struct {
	At   time.Time
	Name string `json:",omitempty"`
	Path string
}

// Show returns what id publishes and remembers it. It also mirrors the index, if
// this node has files from id.
func (c *Collaborators) Show(ctx context.Context, id peer.ID) (State, error) {
	state, err := fetchState(ctx, c.api, c.router, id)
	if err != nil {
		return State{}, err
	}
	if err := c.see(ctx, id, state); err != nil {
		return state, err
	}
	c.mirrorIndex(ctx, id, state)
	return state, nil
}

// lastState returns what id published when this node last saw it, or what it
// publishes now if that is not remembered. It is empty if id is out of reach.
func (c *Collaborators) lastState(ctx context.Context, id peer.ID) State {
	ctx, cancel := context.WithTimeout(ctx, indexTimeout)
	defer cancel()
	seen, err := c.Seen(ctx)
	if n := slices.IndexFunc(seen, func(node SeenNode) bool { return node.ID == id }); err == nil && n >= 0 && len(seen[n].State.Files) > 0 {
		return seen[n].State
	}
	state, err := c.Show(ctx, id)
	if err != nil {
		log.Infow("a node that files are taken from is out of reach", "peer", id, "error", err)
	}
	return state
}

// see remembers what id publishes. A node that is no longer visible publishes an
// empty state and is not remembered.
func (c *Collaborators) see(ctx context.Context, id peer.ID, state State) error {
	self, err := selfID(ctx, c.api)
	if err != nil || id == self || !c.remembersNodes() {
		return err
	}
	key := seenKey.ChildString(id.String())
	if state.Name == "" && len(state.Files) == 0 && !state.Index.Defined() {
		return c.ds.Delete(ctx, key)
	}
	return putJSON(ctx, c.ds, key, sighting{At: state.Renewed, Name: state.Name, Path: state.path.String()})
}

// Seen returns the nodes that are remembered, beginning with the one that was
// seen last. It asks no other node.
func (c *Collaborators) Seen(ctx context.Context) ([]SeenNode, error) {
	if !c.remembersNodes() {
		return nil, nil
	}
	local, err := c.api.WithOptions(options.Api.Offline(true))
	if err != nil {
		return nil, err
	}
	entries, err := c.entries(ctx, query.Query{Prefix: seenKey.String()})
	if err != nil {
		return nil, err
	}

	seen := make([]SeenNode, 0, len(entries))
	for _, entry := range entries {
		id, err := peer.Decode(datastore.RawKey(entry.Key).BaseNamespace())
		if err != nil {
			return nil, err
		}
		var stored sighting
		if err := json.Unmarshal(entry.Value, &stored); err != nil {
			return nil, err
		}
		p, err := path.NewPath(stored.Path)
		if err != nil {
			return nil, err
		}
		state, err := readState(ctx, local, p)
		if err != nil {
			log.Debugw("the state of a node is gone, its name is left", "peer", id, "error", err)
			state = State{Name: stored.Name}
		}
		state.Renewed = stored.At
		seen = append(seen, SeenNode{ID: id, State: state})
	}
	slices.SortFunc(seen, func(a, b SeenNode) int { return b.State.Renewed.Compare(a.State.Renewed) })
	return seen, nil
}

func (c *Collaborators) remembersNodes() bool {
	return c.settings().RememberNodes.WithDefault(true)
}
