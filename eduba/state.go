// Package eduba publishes which files a node replicates and reads what other
// nodes publish.
//
// A visible node publishes a State under its IPNS name and pins the marker
// file. Other nodes find it among the providers of the marker and read its
// state by its peer ID.
//
// A node collaborates with the nodes it chose, and with the ones that hold
// the invite it handed out. It takes what a collaborator added itself, and
// from a collaborator it trusts also what that one took from others.
package eduba

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/ipfs/boxo/files"
	"github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/core/coreiface/options"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
)

const (
	stateVersion = 1

	// maxStateSize bounds how much is read of what another node publishes.
	maxStateSize = 8 << 20

	// maxAliasLength is counted in characters.
	maxAliasLength = 64

	marker = "Eduba nodes pin this file to find each other.\n"
)

// MarkerCid is the CID of the file that every visible node pins.
var MarkerCid = merkledag.NewRawNode([]byte(marker)).Cid()

// ErrVersion is returned for what another version of Eduba published and this
// one cannot read.
var ErrVersion = errors.New("unknown version")

// State is what a visible node publishes under its IPNS name.
type State struct {
	Version int
	Name    string `json:",omitempty"` // the alias the node gave itself
	Files   []File

	// Invite is the seal of the invite the node hands out, and Accepted has
	// a proof for every invite of another node that it accepted.
	Invite   []byte   `json:",omitempty"`
	Accepted [][]byte `json:",omitempty"`

	// Index is the file with the single files of the node, for those who search.
	Index cid.Cid `json:",omitzero"`
}

// File is a CID that the node has registered for on-demand pinning.
type File struct {
	Cid    cid.Cid
	Name   string  `json:",omitempty"`
	From   peer.ID `json:",omitempty"` // empty for a file the node added itself
	Origin peer.ID `json:",omitempty"` // the node From had the file from, if From passed it on
}

// passedOn reports whether a node that trusts the publisher of the file
// takes it, although the publisher did not add it: the publisher took it
// from a node that is not self. Trust reaches one node further and ends
// there, so a file that was passed on to the publisher is left out.
func (f File) passedOn(self peer.ID) bool {
	return f.From != "" && f.From != self && f.Origin == ""
}

// NewState lists the records in a fixed order, so that the same registrations
// always give the same state.
func NewState(alias string, records []ondemandpin.Record) State {
	listed := make([]File, 0, len(records))
	for _, rec := range records {
		listed = append(listed, File{Cid: rec.Cid, Name: rec.Name, From: rec.From, Origin: rec.Origin})
	}
	slices.SortFunc(listed, func(a, b File) int {
		return strings.Compare(a.Cid.KeyString(), b.Cid.KeyString())
	})
	return State{Version: stateVersion, Name: trimAlias(alias), Files: listed}
}

func trimAlias(alias string) string {
	return truncate(strings.TrimSpace(alias), maxAliasLength)
}

// truncate counts in characters.
func truncate(text string, limit int) string {
	if chars := []rune(text); len(chars) > limit {
		return string(chars[:limit])
	}
	return text
}

// Read fetches the state that the node id publishes.
func Read(ctx context.Context, api coreiface.CoreAPI, id peer.ID, opts ...options.NameResolveOption) (State, error) {
	p, err := api.Name().Resolve(ctx, ipns.NameFromPeer(id).AsPath().String(), opts...)
	if err != nil {
		return State{}, fmt.Errorf("resolving the name of %s: %w", id, err)
	}
	file, err := openFile(ctx, api, p)
	if err != nil {
		return State{}, fmt.Errorf("fetching the state of %s: %w", id, err)
	}
	defer file.Close()
	return decode(file)
}

func openFile(ctx context.Context, api coreiface.CoreAPI, p path.Path) (files.File, error) {
	node, err := api.Unixfs().Get(ctx, p)
	if err != nil {
		return nil, err
	}
	file, ok := node.(files.File)
	if !ok {
		node.Close()
		return nil, files.ErrNotReader
	}
	return file, nil
}

// decode reads a state that another node wrote.
func decode(r io.Reader) (State, error) {
	var state State
	if err := json.NewDecoder(io.LimitReader(r, maxStateSize)).Decode(&state); err != nil {
		return State{}, fmt.Errorf("decoding state: %w", err)
	}
	if state.Version != stateVersion {
		return State{}, fmt.Errorf("decoding state: %w: %d", ErrVersion, state.Version)
	}
	for _, file := range state.Files {
		if !file.Cid.Defined() {
			return State{}, errors.New("state lists a file without a CID")
		}
	}
	state.Name = trimAlias(state.Name)
	return state, nil
}
