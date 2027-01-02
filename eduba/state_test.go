package eduba

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/boxo/path"
	"github.com/ipfs/boxo/routing/offline"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/routing"
	"github.com/libp2p/go-libp2p/core/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testRecords(t *testing.T) []ondemandpin.Record {
	t.Helper()
	return []ondemandpin.Record{
		{Cid: merkledag.NewRawNode([]byte("own")).Cid(), Name: "own.txt"},
		{Cid: merkledag.NewRawNode([]byte("taken")).Cid(), Name: "taken.txt", From: test.RandPeerIDFatal(t)},
	}
}

// The order of the registrations does not change the state.
func TestNewStateOrder(t *testing.T) {
	records := testRecords(t)
	reversed := []ondemandpin.Record{records[1], records[0]}

	assert.Equal(t, NewState("", records), NewState("", reversed))
}

// A state survives being written and read, with names and sources.
func TestDecode(t *testing.T) {
	state := NewState("House of Tablets", testRecords(t))
	data, err := json.Marshal(state)
	require.NoError(t, err)

	read, err := decode(strings.NewReader(string(data)))
	require.NoError(t, err)
	assert.Equal(t, state, read)
}

// A node without registrations publishes an empty list, not null.
func TestEmptyState(t *testing.T) {
	data, err := json.Marshal(NewState("", nil))
	require.NoError(t, err)
	assert.JSONEq(t, `{"Version":1,"Files":[]}`, string(data))
}

// An alias of any length is cut to what a list of nodes can show.
func TestAliasLength(t *testing.T) {
	long := strings.Repeat("é", maxAliasLength+1)
	assert.Equal(t, strings.Repeat("é", maxAliasLength), NewState(long, nil).Name)

	read, err := decode(strings.NewReader(`{"Version":1,"Name":"` + long + `","Files":[]}`))
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("é", maxAliasLength), read.Name)
}

// A trusted node passes on what it took from the node that added it, and
// nothing that was passed on to it or that came from the node that asks.
func TestPassedOn(t *testing.T) {
	self, other, third := test.RandPeerIDFatal(t), test.RandPeerIDFatal(t), test.RandPeerIDFatal(t)

	assert.True(t, File{From: other}.passedOn(self))
	assert.False(t, File{}.passedOn(self), "added by the node itself, which every collaboration takes")
	assert.False(t, File{From: other, Origin: third}.passedOn(self), "passed on once already")
	assert.False(t, File{From: self}.passedOn(self), "taken from the node that asks")
	assert.False(t, File{From: other, Live: ipns.NameFromPeer(other)}.passedOn(self), "a live collection that it follows")
}

func TestMarkLive(t *testing.T) {
	own, followed, other := ipns.NameFromPeer(test.RandPeerIDFatal(t)), ipns.NameFromPeer(test.RandPeerIDFatal(t)), test.RandPeerIDFatal(t)
	version := func(content string) cid.Cid { return merkledag.NewRawNode([]byte(content)).Cid() }
	files := []File{
		{Cid: version("own")},
		{Cid: version("followed"), From: followed.Peer()},
		{Cid: version("replaced"), From: followed.Peer()},
		{Cid: version("archive"), From: other},
	}
	collections := map[cid.Cid]Collection{
		own.Cid():      {Name: own, Cid: files[0].Cid},
		followed.Cid(): {Name: followed, Cid: files[1].Cid, Record: []byte("signed")},
	}
	marked := []File{files[0], files[1], files[3]}
	marked[0].Live, marked[1].Live = own, followed
	assert.Equal(t, marked, markLive(files, collections))

	data, err := json.Marshal(State{Version: stateVersion, Files: marked})
	require.NoError(t, err)
	state, err := decode(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, marked, state.Files)

	// the node had it from the owner, before it followed the name
	files[1].From = other
	assert.Equal(t, files[1], markLive(files, collections)[1])
}

// A state says where a file came from, also one step further back.
func TestNewStateOrigin(t *testing.T) {
	from, origin := test.RandPeerIDFatal(t), test.RandPeerIDFatal(t)
	record := ondemandpin.Record{Cid: merkledag.NewRawNode([]byte("passed on")).Cid(), From: from, Origin: origin}

	state := NewState("", []ondemandpin.Record{record})
	assert.Equal(t, []File{{Cid: record.Cid, From: from, Origin: origin}}, state.Files)

	data, err := json.Marshal(state)
	require.NoError(t, err)
	read, err := decode(strings.NewReader(string(data)))
	require.NoError(t, err)
	assert.Equal(t, state, read)
}

func TestDecodeRejects(t *testing.T) {
	t.Run("an unknown version", func(t *testing.T) {
		_, err := decode(strings.NewReader(`{"Version":2,"Files":[]}`))
		assert.ErrorIs(t, err, ErrVersion)
	})
	t.Run("a file without a CID", func(t *testing.T) {
		_, err := decode(strings.NewReader(`{"Version":1,"Files":[{"Name":"notes.txt"}]}`))
		assert.Error(t, err)
	})
	t.Run("something that is not a state", func(t *testing.T) {
		_, err := decode(strings.NewReader(`<html>`))
		assert.Error(t, err)
	})
}

func TestResolve(t *testing.T) {
	key, _, err := crypto.GenerateEd25519Key(nil)
	require.NoError(t, err)
	id, err := peer.IDFromPrivateKey(key)
	require.NoError(t, err)
	name, target := ipns.NameFromPeer(id), path.FromCid(MarkerCid)
	router := offline.NewOfflineRouter(dssync.MutexWrap(datastore.NewMapDatastore()), ipns.Validator{})

	_, _, err = resolve(t.Context(), router, name)
	assert.ErrorIs(t, err, coreiface.ErrResolveFailed)

	now := time.Now()
	for sequence, tt := range []struct{ expires, renewed time.Time }{
		{now.Add(41 * time.Hour), now.Add(-7 * time.Hour)},
		{now.Add(72 * time.Hour), now}, // not in the future
	} {
		record, err := ipns.NewRecord(key, target, uint64(sequence), tt.expires, time.Minute)
		require.NoError(t, err)
		data, err := ipns.MarshalRecord(record)
		require.NoError(t, err)
		require.NoError(t, router.PutValue(t.Context(), string(name.RoutingKey()), data))

		p, renewed, err := resolve(t.Context(), router, name)
		require.NoError(t, err)
		assert.Equal(t, target.String(), p.String())
		assert.WithinDuration(t, tt.renewed, renewed, time.Minute)
	}
}

// owner has the key of a name.
type owner struct {
	key      crypto.PrivKey
	name     ipns.Name
	sequence uint64
}

func newOwner(t *testing.T) *owner {
	t.Helper()
	key, _, err := crypto.GenerateEd25519Key(nil)
	require.NoError(t, err)
	id, err := peer.IDFromPrivateKey(key)
	require.NoError(t, err)
	return &owner{key: key, name: ipns.NameFromPeer(id)}
}

// sign returns the next record of the name.
func (o *owner) sign(t *testing.T, target cid.Cid) []byte {
	t.Helper()
	o.sequence++
	record, err := ipns.NewRecord(o.key, path.FromCid(target), o.sequence, time.Now().Add(time.Hour), time.Minute)
	require.NoError(t, err)
	data, err := ipns.MarshalRecord(record)
	require.NoError(t, err)
	return data
}

// unsorted is a router that finds the records of several sources.
type unsorted struct {
	routing.ValueStore
	records [][]byte
	endless bool // it goes on searching, without success
}

func (u unsorted) SearchValue(context.Context, string, ...routing.Option) (<-chan []byte, error) {
	found := make(chan []byte, len(u.records))
	for _, record := range u.records {
		found <- record
	}
	if !u.endless {
		close(found)
	}
	return found, nil
}

func TestLookUp(t *testing.T) {
	o := newOwner(t)
	first, second := o.sign(t, MarkerCid), o.sign(t, MarkerCid)
	for _, records := range [][][]byte{{first, second}, {second, first}, {second}} {
		found, err := lookUp(t.Context(), unsorted{records: records}, o.name)
		require.NoError(t, err)
		assert.Equal(t, second, found)
	}
	_, err := lookUp(t.Context(), unsorted{}, o.name)
	assert.ErrorIs(t, err, coreiface.ErrResolveFailed)

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		found, err := lookUp(t.Context(), unsorted{records: [][]byte{first, second}, endless: true}, o.name)
		require.NoError(t, err)
		assert.Equal(t, second, found)
		assert.Equal(t, compareTime, time.Since(start))
	})
}
