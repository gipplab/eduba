package eduba

import (
	"slices"
	"testing"
	"time"

	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSeen(t *testing.T) {
	ctx := t.Context()
	api := newAPI(t)
	var settings config.Eduba
	c := NewCollaborators(api, nil, nil, nil, dssync.MutexWrap(datastore.NewMapDatastore()), nil, func() config.Eduba { return settings })
	first, second := test.RandPeerIDFatal(t), test.RandPeerIDFatal(t)

	now := time.Now().UTC()
	see := func(id peer.ID, content string, renewed time.Time) {
		t.Helper()
		state, err := readState(ctx, api, path.FromCid(addFileFor(t, api, content)))
		require.NoError(t, err)
		state.Renewed = renewed
		require.NoError(t, c.see(ctx, id, state))
	}
	seen := func() []SeenNode {
		t.Helper()
		seen, err := c.Seen(ctx)
		require.NoError(t, err)
		return seen
	}

	see(first, `{"Version":1,"Name":"Library","Files":[{"Cid":{"/":"`+missingCid+`"}}]}`, now.Add(-time.Hour))
	see(second, `{"Version":1,"Name":"Desk","Files":[]}`, now)
	nodes := seen()
	require.Len(t, nodes, 2)
	assert.Equal(t, second, nodes[0].ID, "the last one comes first")
	assert.Equal(t, first, nodes[1].ID)
	assert.Equal(t, "Library", nodes[1].State.Name)
	assert.Equal(t, cid.MustParse(missingCid), nodes[1].State.Files[0].Cid)
	assert.Equal(t, now.Add(-time.Hour), nodes[1].State.Renewed)

	self, err := selfID(ctx, api)
	require.NoError(t, err)
	see(self, `{"Version":1,"Name":"this node","Files":[]}`, now)
	assert.Len(t, seen(), 2)

	see(second, `{"Version":1,"Files":[],"Index":{"/":"`+missingCid+`"}}`, now)
	assert.Len(t, seen(), 2, "an index is enough to be visible")

	see(second, `{"Version":1,"Files":[]}`, now)
	assert.Len(t, seen(), 1, "a node that is no longer visible is not remembered")

	assert.WithinDuration(t, now, seen()[0].Asked, time.Minute)
	stored := sighting{Path: nodes[1].State.path.String()}
	require.NoError(t, putJSON(ctx, c.ds, seenKey.ChildString(first.String()), stored))
	require.Zero(t, seen()[0].Asked)
	require.NoError(t, c.missed(ctx, first))
	assert.WithinDuration(t, now, seen()[0].Asked, time.Minute, "asked, without an answer")
	require.NoError(t, c.missed(ctx, test.RandPeerIDFatal(t)))
	assert.Len(t, seen(), 1, "a node that never answered is not remembered")

	gone := State{Name: "Library", Renewed: now, path: path.FromCid(cid.MustParse(missingCid))}
	require.NoError(t, c.see(ctx, first, gone))
	assert.Equal(t, State{Name: "Library", Renewed: now}, seen()[0].State, "the name stays without the list")

	require.NoError(t, c.Forget(ctx, first))
	assert.Empty(t, seen())
}

// A lookup can come back with an old record, above all without a connection.
func TestSeenIsNewer(t *testing.T) {
	m, library := newMirrorTest(t), newOwner(t)
	id := library.name.Peer()
	shown := func(list string) State {
		t.Helper()
		target := m.file(`{"Version":1,"Name":"` + list + `","Files":[{"Cid":{"/":"` + missingCid + `"}}]}`)
		require.NoError(t, m.router.PutValue(t.Context(), string(library.name.RoutingKey()), library.sign(t, target)))
		state, err := m.Show(t.Context(), id)
		require.NoError(t, err)
		return state
	}
	assert.Equal(t, "first", shown("first").Name)
	last := shown("second")
	assert.Equal(t, "second", last.Name)

	last.Renewed = time.Now().UTC()
	require.NoError(t, m.see(t.Context(), id, last))
	assert.Equal(t, last, shown("third"))
}

func TestSeenIsOff(t *testing.T) {
	ctx := t.Context()
	var settings config.Eduba
	ds := dssync.MutexWrap(datastore.NewMapDatastore())
	c := NewCollaborators(newAPI(t), nil, nil, ondemandpin.NewStore(ds), ds, nil, func() config.Eduba { return settings })
	node := State{Name: "Library", path: path.FromCid(MarkerCid)}
	stored := func() []string {
		names, err := c.names(ctx, seenKey)
		require.NoError(t, err)
		return names
	}
	require.NoError(t, c.see(ctx, test.RandPeerIDFatal(t), node))
	require.Len(t, stored(), 1)

	settings.RememberNodes = config.False
	seen, err := c.Seen(ctx)
	require.NoError(t, err)
	assert.Empty(t, seen)
	c.follow(ctx)
	assert.Empty(t, stored(), "what was remembered is deleted")
	require.NoError(t, c.see(ctx, test.RandPeerIDFatal(t), node))
	assert.Empty(t, stored())
}

// What a node publishes about its collaborators.
func TestVisibleCollaborators(t *testing.T) {
	m := newMirrorTest(t)
	partner, trusted, hidden := test.RandPeerIDFatal(t), test.RandPeerIDFatal(t), test.RandPeerIDFatal(t)
	collaborators, trust, err := m.visible(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, collaborators, "an empty list tells that there are none")
	assert.Empty(t, trust)

	for id, keys := range map[peer.ID][]datastore.Key{
		partner: {collaboratorsKey}, trusted: {collaboratorsKey, trustedKey}, hidden: {collaboratorsKey, trustedKey},
	} {
		for _, key := range keys {
			require.NoError(t, m.ds.Put(t.Context(), key.ChildString(id.String()), nil))
		}
	}
	m.publishes(partner, Index{})
	m.publishes(trusted, Index{})
	m.publishes(test.RandPeerIDFatal(t), Index{})
	collaborators, trust, err = m.visible(t.Context())
	require.NoError(t, err)
	assert.Equal(t, slices.Sorted(slices.Values([]peer.ID{partner, trusted})), collaborators)
	assert.Equal(t, []peer.ID{trusted}, trust)
}
