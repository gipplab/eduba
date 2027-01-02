package commands

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ipfs/kubo/core"
	"github.com/libp2p/go-libp2p"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	ddht "github.com/libp2p/go-libp2p-kad-dht/dual"
	pb "github.com/libp2p/go-libp2p-kad-dht/pb"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/stretchr/testify/require"
)

// highest is a validator of records that are numbers.
type highest struct{}

func (highest) Validate(string, []byte) error { return nil }

func (highest) Select(_ string, records [][]byte) (int, error) {
	return slices.IndexFunc(records, func(r []byte) bool { return bytes.Equal(r, slices.MaxFunc(records, bytes.Compare)) }), nil
}

// The node stored a record that is old by now, and has nobody on its local network.
func TestEdubaRouter(t *testing.T) {
	ctx, key := t.Context(), "/ipns/a name"
	newHost := func() host.Host {
		h, err := libp2p.New(libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"))
		require.NoError(t, err)
		t.Cleanup(func() { _ = h.Close() })
		return h
	}
	shared := []dht.Option{dht.ProtocolPrefix("/test"), dht.Validator(highest{}), dht.Mode(dht.ModeServer)}
	slow := dht.OnRequestHook(func(context.Context, network.Stream, *pb.Message) { time.Sleep(100 * time.Millisecond) })
	other, err := dht.New(newHost(), append(shared, slow)...)
	require.NoError(t, err)
	defer other.Close()
	reader, err := ddht.New(newHost(), ddht.DHTOption(shared...),
		ddht.WanDHTOption(dht.QueryFilter(nil), dht.RoutingTableFilter(nil), dht.AddressFilter(nil)),
		ddht.LanDHTOption(dht.ProtocolExtension(ddht.LanExtension)))
	require.NoError(t, err)
	defer reader.Close()
	// each is alone, so it stores the record and then finds nobody else for it
	require.Error(t, reader.LAN.PutValue(ctx, key, []byte("1")))
	require.Error(t, other.PutValue(ctx, key, []byte("2")))

	require.NoError(t, reader.WAN.Host().Connect(ctx, peer.AddrInfo{ID: other.PeerID(), Addrs: other.Host().Addrs()}))
	require.Eventually(t, func() bool { return reader.WAN.RoutingTable().Size() == 1 }, 10*time.Second, 10*time.Millisecond)
	found, err := EdubaRouter(&core.IpfsNode{DHT: reader}).SearchValue(ctx, key)
	require.NoError(t, err)
	var records []string
	for record := range found {
		records = append(records, string(record))
	}
	require.Contains(t, records, "2")
}
