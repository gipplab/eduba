package eduba

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ipfs/go-datastore"
	"github.com/libp2p/go-libp2p/core/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testInvite(t *testing.T, secret string) invite {
	t.Helper()
	require.Len(t, secret, secretSize)
	return invite{host: test.RandPeerIDFatal(t), secret: []byte(secret)}
}

// A code survives being passed on, whatever a chat does to its case and to
// the space around it.
func TestInviteCode(t *testing.T) {
	inv := testInvite(t, "sixteen byte key")
	code := inv.String()
	assert.Regexp(t, `^eduba1[a-z2-7]+$`, code)

	for _, passed := range []string{code, strings.ToUpper(code), " " + code + "\n"} {
		read, err := parseInvite(passed)
		require.NoError(t, err)
		assert.Equal(t, inv, read)
	}
}

func TestParseInviteRejects(t *testing.T) {
	inv := testInvite(t, "sixteen byte key")
	code := inv.String()

	for name, text := range map[string]string{
		"nothing":                   "",
		"a peer ID":                 inv.host.String(),
		"a code without its start":  strings.TrimPrefix(code, codePrefix),
		"a code that is cut off":    code[:len(codePrefix)+secretSize],
		"a code with more after it": code + "!",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseInvite(text)
			assert.ErrorIs(t, err, ErrInviteCode)
		})
	}
}

// What an invite derives is of use only between its host and one guest.
func TestInviteDerives(t *testing.T) {
	inv := testInvite(t, "sixteen byte key")
	guest := test.RandPeerIDFatal(t)
	renewed := invite{host: inv.host, secret: []byte("another such key")}
	elsewhere := invite{host: test.RandPeerIDFatal(t), secret: inv.secret}

	assert.Equal(t, inv.proof(guest), inv.proof(guest))
	assert.NotEqual(t, inv.proof(guest), inv.proof(test.RandPeerIDFatal(t)), "of another guest")
	assert.NotEqual(t, inv.proof(guest), elsewhere.proof(guest), "for another host")
	assert.NotEqual(t, inv.proof(guest), renewed.proof(guest), "of an earlier code")

	assert.NotEqual(t, inv.seal(), renewed.seal())
	assert.NotEqual(t, inv.seal(), elsewhere.seal())
	assert.NotEqual(t, inv.meeting(), renewed.meeting())
	assert.NotEqual(t, inv.meeting(), elsewhere.meeting())

	assert.NotEqual(t, inv.seal(), inv.meeting())
	assert.NotEqual(t, inv.seal(), inv.proof(""))
	assert.NotEqual(t, inv.meeting(), inv.proof(""))
}

// A state carries the seal and the proofs to the nodes that check them.
func TestDecodeInvites(t *testing.T) {
	inv := testInvite(t, "sixteen byte key")
	state := NewState("", nil)
	state.Invite = inv.seal()
	state.Accepted = [][]byte{inv.proof(test.RandPeerIDFatal(t))}

	data, err := json.Marshal(state)
	require.NoError(t, err)
	read, err := decode(strings.NewReader(string(data)))
	require.NoError(t, err)
	assert.Equal(t, state, read)
}

func TestOwnInvite(t *testing.T) {
	ctx := t.Context()
	ds := datastore.NewMapDatastore()
	self := test.RandPeerIDFatal(t)

	_, ok, err := ownInvite(ctx, ds, self)
	require.NoError(t, err)
	assert.False(t, ok, "a node has no invite until it is given one")

	require.NoError(t, ds.Put(ctx, inviteKey, []byte("sixteen byte key")))
	own, ok, err := ownInvite(ctx, ds, self)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, invite{host: self, secret: []byte("sixteen byte key")}, own)
}

// The invites a node accepted are the collaborations that keep a secret.
func TestAcceptedInvites(t *testing.T) {
	ctx := t.Context()
	ds := datastore.NewMapDatastore()
	first, second := testInvite(t, "sixteen byte key"), testInvite(t, "another such key")
	if first.host.String() > second.host.String() {
		first, second = second, first
	}

	require.NoError(t, ds.Put(ctx, collaboratorsKey.ChildString(second.host.String()), second.secret))
	require.NoError(t, ds.Put(ctx, collaboratorsKey.ChildString(test.RandPeerIDFatal(t).String()), nil))
	require.NoError(t, ds.Put(ctx, collaboratorsKey.ChildString(first.host.String()), first.secret))

	held, err := acceptedInvites(ctx, ds)
	require.NoError(t, err)
	assert.Equal(t, []invite{first, second}, held)
}
