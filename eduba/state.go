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
	"time"

	"github.com/ipfs/boxo/files"
	"github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/boxo/namesys"
	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/ondemandpin"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/routing"
)

const (
	stateVersion = 1

	// maxStateSize bounds how much is read of what another node publishes.
	maxStateSize = 8 << 20

	// nameLifetime is how long an IPNS name is valid once its node signed it,
	// with every change and, while it runs, every 4 hours.
	nameLifetime = ipns.DefaultRecordLifetime

	// A lookup compares this many records of a name, since some nodes of the DHT have
	// an old one. Kubo asks for 16, but there are often fewer. It waits no longer for
	// them than compareTime once it has one, as a node that can open few connections
	// does not get them for minutes.
	comparedRecords = 8
	compareTime     = 10 * time.Second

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

	// Collaborators are the visible nodes that this one collaborates with, and
	// Trusted those of them that it trusts. Without a list the node does not tell,
	// while an empty one says that there are none.
	Collaborators []peer.ID `json:",omitzero"`
	Trusted       []peer.ID `json:",omitempty"`

	// Renewed is when the node last signed its name. Only the node itself can,
	// so it was online then.
	Renewed time.Time `json:"-"`

	path path.Path // where it was read from
}

// File is a CID that the node has registered for on-demand pinning.
type File struct {
	Cid    cid.Cid
	Name   string  `json:",omitempty"`
	From   peer.ID `json:",omitempty"` // empty for a file the node added itself
	Origin peer.ID `json:",omitempty"` // the node From had the file from, if From passed it on
	Count  int     `json:",omitempty"` // how many files it is, 0 while the publisher cannot tell

	// Live is the name of the live collection that the file is the current version
	// of. If the publisher follows that, From stands for the name.
	Live ipns.Name `json:",omitzero"`
}

// passedOn reports whether a node that trusts the publisher of the file
// takes it, although the publisher did not add it: the publisher took it
// from a node that is not self. Trust reaches one node further and ends
// there, so a file that was passed on to the publisher is left out. So is a live
// collection that the publisher follows, as any node can do that itself.
func (f File) passedOn(self peer.ID) bool {
	return f.From != "" && f.From != self && f.Origin == "" && f.Live == (ipns.Name{})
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

// markLive names the live collections among files. It leaves out the versions of a
// followed one that were replaced, since this node is about to let go of them.
func markLive(files []File, collections map[cid.Cid]Collection) []File {
	names := make(map[cid.Cid]ipns.Name, len(collections))
	followed := make(map[peer.ID]struct{})
	for _, live := range collections {
		names[live.Cid] = live.Name
		if live.followed() {
			followed[live.Name.Peer()] = struct{}{}
		}
	}
	marked := make([]File, 0, len(files))
	for _, file := range files {
		name, live := names[file.Cid]
		_, version := followed[file.From]
		switch {
		case live && (version || file.From == ""):
			file.Live = name
		case version:
			continue
		}
		marked = append(marked, file)
	}
	return marked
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

// fetchState reads what the node id publishes.
func fetchState(ctx context.Context, api coreiface.CoreAPI, router routing.ValueStore, id peer.ID) (State, error) {
	p, renewed, err := resolve(ctx, router, ipns.NameFromPeer(id))
	if err != nil {
		return State{}, fmt.Errorf("resolving the name of %s: %w", id, err)
	}
	state, err := readState(ctx, api, p)
	if err != nil {
		return State{}, fmt.Errorf("fetching the state of %s: %w", id, err)
	}
	state.Renewed = renewed
	return state, nil
}

// lookUp returns the newest record of name among the first that are found.
func lookUp(ctx context.Context, router routing.ValueStore, name ipns.Name) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, namesys.DefaultResolverDhtTimeout)
	defer cancel()
	key := string(name.RoutingKey())
	found, err := router.SearchValue(ctx, key, dht.Quorum(comparedRecords))
	if err != nil {
		return nil, err
	}
	record, searching := <-found
	if !searching {
		return nil, coreiface.ErrResolveFailed
	}
	records := [][]byte{record}
	timeUp := time.After(compareTime)
	for searching {
		select {
		case record, searching = <-found:
			if searching {
				records = append(records, record)
			}
		case <-timeUp:
			searching = false
		}
	}
	newest, err := ipns.Validator{}.Select(key, records)
	if err != nil {
		return nil, err
	}
	return records[newest], nil
}

// resolve returns what name points at and when it was renewed. The name API does
// not tell the latter, and may answer from its cache.
func resolve(ctx context.Context, router routing.ValueStore, name ipns.Name) (path.Path, time.Time, error) {
	newest, err := lookUp(ctx, router, name)
	if err != nil {
		return nil, time.Time{}, err
	}
	record, err := ipns.UnmarshalRecord(newest)
	if err != nil {
		return nil, time.Time{}, err
	}
	p, err := record.Value()
	if err != nil {
		return nil, time.Time{}, err
	}
	expires, err := record.Validity()
	if err != nil {
		return nil, time.Time{}, err
	}
	renewed := expires.Add(-nameLifetime)
	if now := time.Now(); renewed.After(now) {
		renewed = now // the node has another lifetime in its config, or its clock is ahead
	}
	return p, renewed.UTC(), nil
}

func readState(ctx context.Context, api coreiface.CoreAPI, p path.Path) (State, error) {
	file, err := openFile(ctx, api, p)
	if err != nil {
		return State{}, err
	}
	defer file.Close()
	state, err := decode(file)
	state.path = p
	return state, err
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
