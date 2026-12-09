package eduba

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ipfs/boxo/ipld/merkledag"
	"github.com/ipfs/kubo/ondemandpin"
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
