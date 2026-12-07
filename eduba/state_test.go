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
