package eduba

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ipfs/go-datastore"
	"github.com/ipfs/go-datastore/query"
	"github.com/ipfs/kubo/core/coreiface/options"
	"github.com/libp2p/go-libp2p/core/peer"
)

const (
	codePrefix = "eduba1"
	secretSize = 16

	meetingPinName = "eduba:invite"

	// maxGuests bounds how many providers of the meeting file one search
	// looks at, and searchTimeout how long it takes.
	maxGuests     = 100
	searchTimeout = 30 * time.Second

	// A host publishes the seal of a new invite within seconds, and what a
	// guest reads may be older than that. So a guest reads again for
	// confirmTimeout before it gives up on a code.
	confirmTimeout  = 30 * time.Second
	confirmInterval = 5 * time.Second
)

var (
	inviteKey = datastore.NewKey("/eduba/invite")

	// invitedKey lists the nodes the invite brought in. Each is added once,
	// so a collaboration that was ended is not started again.
	invitedKey = datastore.NewKey("/eduba/invited")

	// acceptedKey holds, by host, the invites of other nodes that this node
	// accepted.
	acceptedKey = datastore.NewKey("/eduba/accepted")
)

var (
	ErrInviteCode        = errors.New("not an invite code")
	ErrInviteUnconfirmed = errors.New("this invite code is not confirmed by the node that handed it out")
)

// codeEncoding has no character that ends a word, so a double click selects
// a whole code.
var codeEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// An invite is a secret that a node, the host, hands to the people it wants
// to collaborate with. The host collaborates with every node that accepts
// it, a guest. A guest collaborates with the host only if it is told to, as
// with any other node.
//
// The secret itself is never published. Three values are derived from it:
//
//   - the seal, which the host publishes in its state. A node that is about
//     to accept the invite sees from it that the code is still good.
//   - the proof, which a guest publishes in its state. It is bound to the
//     guest and the host, so it is of no use in the state of another node.
//   - the meeting file, which the guests pin. The host finds them among its
//     providers, as visible nodes are found among those of the marker.
type invite struct {
	host   peer.ID
	secret []byte
}

// String returns the code that is passed on: the secret and the host.
func (i invite) String() string {
	return codePrefix + codeEncoding.EncodeToString(slices.Concat(i.secret, []byte(i.host)))
}

func parseInvite(code string) (invite, error) {
	body, found := strings.CutPrefix(strings.ToLower(strings.TrimSpace(code)), codePrefix)
	data, err := codeEncoding.DecodeString(body)
	if !found || err != nil || len(data) <= secretSize {
		return invite{}, ErrInviteCode
	}
	host, err := peer.IDFromBytes(data[secretSize:])
	if err != nil {
		return invite{}, ErrInviteCode
	}
	return invite{host: host, secret: data[:secretSize]}, nil
}

// derive returns a value that takes the secret to compute. No purpose is the
// start of another and a peer ID says how long it is, so no two inputs read
// the same.
func (i invite) derive(purpose string, guest peer.ID) []byte {
	mac := hmac.New(sha256.New, i.secret)
	mac.Write([]byte(purpose))
	mac.Write([]byte(i.host))
	mac.Write([]byte(guest))
	return mac.Sum(nil)
}

func (i invite) seal() []byte               { return i.derive("seal", "") }
func (i invite) proof(guest peer.ID) []byte { return i.derive("proof", guest) }
func (i invite) meeting() []byte            { return i.derive("meeting", "") }

// ownInvite returns the invite that the node self hands out, if it has one.
func ownInvite(ctx context.Context, ds datastore.Datastore, self peer.ID) (invite, bool, error) {
	secret, err := ds.Get(ctx, inviteKey)
	if errors.Is(err, datastore.ErrNotFound) {
		return invite{}, false, nil
	}
	if err != nil {
		return invite{}, false, err
	}
	return invite{host: self, secret: secret}, true, nil
}

// acceptedInvites returns the invites of other nodes that this node holds,
// in a fixed order.
func acceptedInvites(ctx context.Context, ds datastore.Datastore) ([]invite, error) {
	results, err := ds.Query(ctx, query.Query{
		Prefix: acceptedKey.String(),
		Orders: []query.Order{query.OrderByKey{}},
	})
	if err != nil {
		return nil, err
	}
	entries, err := results.Rest()
	if err != nil {
		return nil, err
	}
	held := make([]invite, 0, len(entries))
	for _, entry := range entries {
		host, err := peer.Decode(datastore.RawKey(entry.Key).BaseNamespace())
		if err != nil {
			return nil, err
		}
		held = append(held, invite{host: host, secret: entry.Value})
	}
	return held, nil
}

// InviteCode returns the code of the invite this node hands out, which is
// empty while it has none.
func (c *Collaborators) InviteCode(ctx context.Context) (string, error) {
	own, ok, err := c.invite(ctx)
	if err != nil || !ok {
		return "", err
	}
	return own.String(), nil
}

func (c *Collaborators) invite(ctx context.Context) (invite, bool, error) {
	self, err := selfID(ctx, c.api)
	if err != nil {
		return invite{}, false, err
	}
	return ownInvite(ctx, c.ds, self)
}

// NewInvite gives this node an invite and returns its code. An invite it had
// before brings in no more nodes.
func (c *Collaborators) NewInvite(ctx context.Context) (string, error) {
	secret := make([]byte, secretSize)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	if err := c.ds.Put(ctx, inviteKey, secret); err != nil {
		return "", err
	}
	// the new invite may bring in a node that the one before brought in
	if err := c.clear(ctx, invitedKey); err != nil {
		return "", err
	}
	return c.InviteCode(ctx)
}

// Withdraw ends the invite of this node. The collaborations it started stay.
func (c *Collaborators) Withdraw(ctx context.Context) error {
	if err := c.ds.Delete(ctx, inviteKey); err != nil {
		return err
	}
	return c.clear(ctx, invitedKey)
}

// Accept keeps the invite that code stands for, which the publisher then
// shows to the node that handed it out, and remembers that node. It returns
// that node, which collaborates with this one once it has seen the invite.
// This node does not collaborate with it for that.
func (c *Collaborators) Accept(ctx context.Context, code string) (peer.ID, error) {
	inv, err := parseInvite(code)
	if err != nil {
		return "", err
	}
	if err := c.other(ctx, inv.host); err != nil {
		return "", err
	}
	if err := c.confirmed(ctx, inv); err != nil {
		return "", err
	}
	if err := c.ds.Put(ctx, peersKey.ChildString(inv.host.String()), nil); err != nil {
		return "", err
	}
	return inv.host, c.ds.Put(ctx, acceptedKey.ChildString(inv.host.String()), inv.secret)
}

// confirmed returns once the host shows the seal of inv. A state without it
// does not settle that the invite was withdrawn: the host may not have
// published a new one yet, or an older state was read.
func (c *Collaborators) confirmed(ctx context.Context, inv invite) error {
	deadline := time.Now().Add(confirmTimeout)
	for {
		state, err := c.read(ctx, inv.host)
		if err != nil {
			return err
		}
		if hmac.Equal(state.Invite, inv.seal()) {
			return nil
		}
		if time.Now().After(deadline) {
			return ErrInviteUnconfirmed
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(confirmInterval):
		}
	}
}

// giveBack lets go of the invite that this node accepted from host, if any,
// and stops announcing that it holds one. The publisher drops the proof by
// itself.
func (c *Collaborators) giveBack(ctx context.Context, host peer.ID) error {
	key := acceptedKey.ChildString(host.String())
	secret, err := c.ds.Get(ctx, key)
	if errors.Is(err, datastore.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := c.ds.Delete(ctx, key); err != nil {
		return err
	}
	meeting := fileOf(invite{host: host, secret: secret}.meeting())
	_, pinned, err := c.api.Pin().IsPinned(ctx, meeting)
	if err != nil || !pinned {
		return err
	}
	return c.api.Pin().Rm(ctx, meeting)
}

// Welcome starts collaborating with the nodes that accepted the invite of
// this node, and returns the ones that are new. Without an invite it does
// nothing.
func (c *Collaborators) Welcome(ctx context.Context) ([]peer.ID, error) {
	own, ok, err := c.invite(ctx)
	if err != nil || !ok {
		return nil, err
	}

	search, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	found, err := c.api.Routing().FindProviders(search, fileOf(own.meeting()), options.Routing.NumProviders(maxGuests))
	if err != nil {
		return nil, err
	}
	// the states are read after the search, which would run out meanwhile
	var providers []peer.ID
	for provider := range found {
		providers = append(providers, provider.ID)
	}

	var welcomed []peer.ID
	for _, id := range providers {
		joined, err := c.welcome(ctx, own, id)
		if err != nil {
			// a guest that cannot be read is welcomed the next time
			log.Infow("node with the invite not welcomed", "peer", id, "error", err)
			continue
		}
		if joined {
			welcomed = append(welcomed, id)
		}
	}
	return welcomed, nil
}

// welcome starts collaborating with id if it proves that it holds own and
// was not brought in before. Any peer can provide the meeting file.
func (c *Collaborators) welcome(ctx context.Context, own invite, id peer.ID) (bool, error) {
	key := invitedKey.ChildString(id.String())
	invited, err := c.ds.Has(ctx, key)
	if err != nil || invited || id == own.host {
		return false, err
	}
	state, err := c.read(ctx, id)
	if err != nil {
		return false, err
	}
	proof := own.proof(id)
	if !slices.ContainsFunc(state.Accepted, func(shown []byte) bool { return hmac.Equal(shown, proof) }) {
		return false, nil
	}
	if err := c.ds.Put(ctx, key, nil); err != nil {
		return false, err
	}
	return true, c.join(ctx, id, state)
}
