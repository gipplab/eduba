package eduba

import (
	"context"
	"encoding/json"
	"errors"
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
	Asked time.Time // when this node last asked for the state, or zero if that is gone
}

// sighting is a SeenNode as it is stored under its peer ID. The state stays
// where reading it left it, without a pin.
type sighting struct {
	At    time.Time
	Asked time.Time // also if there was no answer
	Name  string    `json:",omitempty"`
	Path  string
}

// Show returns what id publishes and remembers it. It also mirrors the index, if
// this node has files from id.
func (c *Collaborators) Show(ctx context.Context, id peer.ID) (State, error) {
	state, err := c.ask(ctx, id)
	if err != nil {
		return State{}, errors.Join(err, c.missed(context.WithoutCancel(ctx), id))
	}
	if err := c.see(ctx, id, state); err != nil {
		return state, err
	}
	c.mirrorIndex(ctx, id, state)
	return state, nil
}

// ask returns what id publishes. Without a connection that can be an old record of
// this node, and then what it remembers is newer.
func (c *Collaborators) ask(ctx context.Context, id peer.ID) (State, error) {
	state, err := fetchState(ctx, c.api, c.router, id)
	if err != nil {
		return State{}, err
	}
	last, err := c.recall(ctx, id)
	if err == nil && !last.Asked.IsZero() && last.State.Renewed.After(state.Renewed) {
		state = last.State
	}
	return state, err
}

// lastState returns what id published when this node last saw it, or what it
// publishes now if that is not remembered. It is empty if id is out of reach.
func (c *Collaborators) lastState(ctx context.Context, id peer.ID) State {
	ctx, cancel := context.WithTimeout(ctx, indexTimeout)
	defer cancel()
	if node, err := c.recall(ctx, id); err == nil && len(node.State.Files) > 0 {
		return node.State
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
	return putJSON(ctx, c.ds, key, sighting{At: state.Renewed, Asked: time.Now().UTC(), Name: state.Name, Path: state.path.String()})
}

// missed remembers that id did not answer, if it is remembered at all.
func (c *Collaborators) missed(ctx context.Context, id peer.ID) error {
	var stored sighting
	key := seenKey.ChildString(id.String())
	if err := getJSON(ctx, c.ds, key, &stored); err != nil || stored.Path == "" {
		return err
	}
	stored.Asked = time.Now().UTC()
	return putJSON(ctx, c.ds, key, stored)
}

// recall returns the node id from those that Seen returns, or nothing but its ID.
func (c *Collaborators) recall(ctx context.Context, id peer.ID) (SeenNode, error) {
	var stored sighting
	err := getJSON(ctx, c.ds, seenKey.ChildString(id.String()), &stored)
	if err != nil || stored.Path == "" || !c.remembersNodes() {
		return SeenNode{ID: id}, err
	}
	return c.remembered(ctx, id, stored)
}

// remembered reads the state of a node that was seen. It asks no other node.
func (c *Collaborators) remembered(ctx context.Context, id peer.ID, stored sighting) (SeenNode, error) {
	local, err := c.api.WithOptions(options.Api.Offline(true))
	if err != nil {
		return SeenNode{}, err
	}
	p, err := path.NewPath(stored.Path)
	if err != nil {
		return SeenNode{}, err
	}
	state, err := readState(ctx, local, p)
	if err != nil {
		log.Debugw("the state of a node is gone, its name is left", "peer", id, "error", err)
		state, stored.Asked = State{Name: stored.Name}, time.Time{}
	}
	state.Renewed = stored.At
	return SeenNode{ID: id, State: state, Asked: stored.Asked}, nil
}

// Seen returns the nodes that are remembered, beginning with the one that was
// seen last. It asks no other node.
func (c *Collaborators) Seen(ctx context.Context) ([]SeenNode, error) {
	if !c.remembersNodes() {
		return nil, nil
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
		node, err := c.remembered(ctx, id, stored)
		if err != nil {
			return nil, err
		}
		seen = append(seen, node)
	}
	slices.SortFunc(seen, func(a, b SeenNode) int { return b.State.Renewed.Compare(a.State.Renewed) })
	return seen, nil
}

func (c *Collaborators) remembersNodes() bool {
	return c.settings().RememberNodes.WithDefault(true)
}
