package cli

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ipfs/go-test/random"
	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/test/cli/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPinOnDemand(t *testing.T) {
	t.Parallel()

	enable := func(cfg *config.Config) {
		cfg.Experimental.OnDemandPinningEnabled = true
		cfg.Provide.Strategy = config.NewOptionalString("pinned")
	}

	t.Run("disabled by default", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init().StartDaemon("--offline")
		defer node.StopDaemon()
		cid := node.IPFSAddStr("disabled", "--pin=false")

		res := node.RunIPFS("pin", "ondemand", "add", cid)
		assert.Equal(t, 1, res.ExitCode())
		assert.Contains(t, res.Stderr.String(), "Experimental.OnDemandPinningEnabled")
	})

	t.Run("registry and reserved pin names", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init()
		node.UpdateConfig(enable)
		node.StartDaemon("--offline")
		defer node.StopDaemon()
		cid := node.IPFSAddStr("registered", "--pin=false")

		node.IPFS("pin", "ondemand", "add", cid)
		assert.Contains(t, node.IPFS("pin", "ondemand", "ls").Stdout.String(), cid)
		assert.Contains(t, onDemandRecord(node, cid), `"HasOnDemandPin":false`)

		// rm keeps a pin the user made
		node.IPFS("pin", "add", "--name", "mine", cid)
		node.IPFS("pin", "ondemand", "rm", cid)
		assert.Contains(t, node.IPFS("pin", "ls", "--type=recursive").Stdout.String(), cid)
		assert.Empty(t, node.IPFS("pin", "ondemand", "ls").Stdout.Trimmed())

		// kubo: names cannot be created, but can be used as a filter
		res := node.RunIPFS("pin", "add", "--name", "kubo:on-demand", cid)
		assert.Equal(t, 1, res.ExitCode())
		assert.Contains(t, res.Stderr.String(), "reserved")
		node.IPFS("pin", "ls", "--name", "kubo:on-demand")

		// --live needs an online node
		res = node.RunIPFS("pin", "ondemand", "ls", "--live")
		assert.Equal(t, 1, res.ExitCode())

		// --num-providers belongs to --live
		res = node.RunIPFS("pin", "ondemand", "ls", "--num-providers=2")
		assert.Equal(t, 1, res.ExitCode())
		assert.Contains(t, res.Stderr.String(), "requires --live")
	})

	t.Run("daemon refuses the default provide strategy", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init()
		node.UpdateConfig(func(cfg *config.Config) {
			cfg.Experimental.OnDemandPinningEnabled = true
		})

		res := node.RunIPFS("daemon")
		assert.Equal(t, 1, res.ExitCode())
		assert.Contains(t, res.Stderr.String(), `needs Provide.Strategy to include "pinned" or "roots"`)
	})

	t.Run("checker pins under-replicated content", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init()
		nodes[1].UpdateConfig(enable)
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		// one provider is below the default min of 5
		cid := nodes[0].IPFSAddStr("under-replicated " + time.Now().String())
		nodes[1].IPFS("pin", "ondemand", "add", cid)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			pins := nodes[1].IPFS("pin", "ls", "--type=recursive", "--name", "kubo:on-demand")
			assert.Contains(ct, pins.Stdout.String(), cid)
		}, time.Minute, 500*time.Millisecond)
		assert.Contains(t, onDemandRecord(nodes[1], cid), `"HasOnDemandPin":true`)

		nodes[1].IPFS("pin", "ondemand", "rm", cid)
		assert.NotContains(t, nodes[1].IPFS("pin", "ls", "--type=recursive").Stdout.String(), cid)
	})

	t.Run("rm ends the fetch of content", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init()
		source, node := nodes[0], nodes[1]
		node.UpdateConfig(enable)
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		cid, _, complete := onDemandStuckFetch(t, source, node)
		node.IPFS("pin", "ondemand", "rm", cid)

		complete()
		assert.Never(t, func() bool {
			return strings.Contains(node.RunIPFS("pin", "ls", "--type=recursive").Stdout.String(), cid)
		}, 5*time.Second, 500*time.Millisecond)
	})

	t.Run("garbage collection and uploads do not wait for a fetch", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init()
		source, node := nodes[0], nodes[1]
		node.UpdateConfig(enable)
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		cid, fetched, complete := onDemandStuckFetch(t, source, node)
		node.IPFS("repo", "gc")
		node.IPFSAddStr("an upload")
		assert.NotContains(t, onDemandRecord(node, cid), "LastResult", "the fetch is still under way")
		assert.Equal(t, 0, node.RunIPFS("block", "stat", "--offline", fetched).ExitCode(), "the collection leaves what was fetched")

		complete()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandPins(node), cid)
		}, time.Minute, 500*time.Millisecond)
	})

	t.Run("a stuck fetch does not hold up other content", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init()
		source, node := nodes[0], nodes[1]
		node.UpdateConfig(enable)
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		stuck, _, _ := onDemandStuckFetch(t, source, node)
		other := source.IPFSAddStr("other content")
		node.IPFS("pin", "ondemand", "add", other)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandPins(node), other)
		}, time.Minute, 500*time.Millisecond)
		assert.NotContains(t, onDemandRecord(node, stuck), "LastResult", "the fetch is still under way")
	})

	t.Run("a live count ends at --num-providers", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(3).Init()
		nodes[2].UpdateConfig(enable)
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		content := "provided twice " + time.Now().String()
		cid := nodes[0].IPFSAddStr(content)
		require.Equal(t, cid, nodes[1].IPFSAddStr(content))
		nodes[2].IPFS("pin", "ondemand", "add", cid)

		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			counted := nodes[2].IPFS("pin", "ondemand", "ls", "--live")
			assert.Contains(ct, counted.Stdout.String(), "providers=2")
		}, time.Minute, time.Second)

		limited := nodes[2].IPFS("pin", "ondemand", "ls", "--live", "--num-providers=1")
		assert.Contains(t, limited.Stdout.String(), "providers=1")
	})

	t.Run("check counts again before the next check is due", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init()
		nodes[1].UpdateConfig(enable)
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		// the first check finds no other provider and is not due again for minutes
		content := "counted again " + time.Now().String()
		cid := nodes[1].IPFSAddStr(content, "--pin=false")
		nodes[1].IPFS("pin", "ondemand", "add", cid)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandRecord(nodes[1], cid), `"LastProviderCount":0`)
		}, time.Minute, 500*time.Millisecond)

		require.Equal(t, cid, nodes[0].IPFSAddStr(content))
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			nodes[1].IPFS("pin", "ondemand", "check", cid)
			assert.Contains(ct, onDemandRecord(nodes[1], cid), `"LastProviderCount":1,"KnownProviders":1`)
		}, time.Minute, time.Second)

		unknown := nodes[1].RunIPFS("pin", "ondemand", "check", nodes[0].IPFSAddStr("not registered"))
		assert.Equal(t, 1, unknown.ExitCode())
		assert.Contains(t, unknown.Stderr.String(), "not registered")
	})

	// Without a daemon nothing decides on the registration.
	t.Run("a registered upload outlasts a garbage collection", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init()
		node.UpdateConfig(enable)
		registered := node.IPFSAddStr("registered and not decided on", "--pin=false")
		loose := node.IPFSAddStr("not registered", "--pin=false")
		node.IPFS("pin", "ondemand", "add", registered)

		node.IPFS("repo", "gc")
		node.IPFS("block", "stat", "--offline", registered)
		assert.Equal(t, 1, node.RunIPFS("block", "stat", "--offline", loose).ExitCode())
	})

	t.Run("adopt hands a pin over to the checker", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init()
		node.UpdateConfig(enable)
		node.StartDaemon("--offline")
		defer node.StopDaemon()

		unpinned := node.IPFSAddStr("without a pin", "--pin=false")
		res := node.RunIPFS("pin", "ondemand", "add", "--adopt", unpinned)
		assert.Equal(t, 1, res.ExitCode())
		assert.Contains(t, res.Stderr.String(), "no recursive pin to adopt")
		assert.Empty(t, node.IPFS("pin", "ondemand", "ls").Stdout.Trimmed())

		pinned := node.IPFSAddStr("with a pin")
		node.IPFS("pin", "ondemand", "add", "--adopt", pinned)
		assert.Contains(t, onDemandPins(node), pinned)

		// a second time changes nothing
		res = node.RunIPFS("pin", "ondemand", "add", "--adopt", pinned)
		assert.Contains(t, res.Stderr.String(), "already registered")
		assert.Contains(t, onDemandPins(node), pinned)
	})

	const (
		fileSize = 2 << 20
		limit    = 3 << 20 // room for one of the files
	)
	megabytes := func() *bytes.Reader { return bytes.NewReader(random.Bytes(fileSize)) }

	// atLimit starts a node that holds a file of another node, which leaves
	// no room for a second file of that size.
	atLimit := func(t *testing.T, makeRoom config.Flag) (node, source *harness.Node, theirs string) {
		nodes := harness.NewT(t).NewNodes(2).Init()
		nodes[1].UpdateConfig(func(cfg *config.Config) {
			enable(cfg)
			cfg.OnDemandPinning.MakeRoom = makeRoom
			cfg.Datastore.StorageMax = "3MiB"
			cfg.Datastore.StorageGCWatermark = 100
		})
		nodes.StartDaemons().Connect()
		t.Cleanup(func() { nodes.StopDaemons() })
		source, node = nodes[0], nodes[1]

		theirs = source.IPFSAdd(megabytes())
		node.IPFS("pin", "ondemand", "add", "--from", source.PeerID().String(), theirs)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandPins(node), theirs)
		}, time.Minute, 500*time.Millisecond)
		return node, source, theirs
	}

	t.Run("a node at its limit gives up a file of another node for its own", func(t *testing.T) {
		t.Parallel()
		node, _, theirs := atLimit(t, config.True)

		own := node.IPFSAdd(megabytes())
		node.IPFS("pin", "ondemand", "add", "--adopt", own)

		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.NotContains(ct, onDemandPins(node), theirs)
			assert.Less(ct, repoSize(t, node), uint64(limit))
		}, time.Minute, 500*time.Millisecond)
		assert.Contains(t, onDemandPins(node), own)
		assert.Contains(t, onDemandRecord(node, theirs), `"LastResult":"storage-limit"`)
	})

	t.Run("a file that is larger than its links state does not stay above the limit", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init()
		source, node := nodes[0], nodes[1]
		node.UpdateConfig(func(cfg *config.Config) {
			enable(cfg)
			cfg.Datastore.StorageMax = "3MiB"
			cfg.Datastore.StorageGCWatermark = 100
		})
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		root := source.IPFS("dag", "get", source.IPFSAdd(bytes.NewReader(random.Bytes(2*limit)))).Stdout.String()
		root = regexp.MustCompile(`"Tsize":\d+`).ReplaceAllString(root, `"Tsize":1`)
		cid := source.PipeStrToIPFS(root, "dag", "put", "--store-codec=dag-pb", "--pin").Stdout.Trimmed()

		node.IPFS("pin", "ondemand", "add", cid)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandRecord(node, cid), `"LastResult":"storage-limit"`)
		}, time.Minute, 500*time.Millisecond)
		assert.Empty(t, onDemandPins(node))
	})

	t.Run("a node at its limit keeps what it has while making room is off", func(t *testing.T) {
		t.Parallel()
		node, source, theirs := atLimit(t, config.Default)

		// what does not fit is not fetched
		more := source.IPFSAdd(megabytes())
		node.IPFS("pin", "ondemand", "add", "--from", source.PeerID().String(), more)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandRecord(node, more), `"LastResult":"storage-limit"`)
		}, time.Minute, 500*time.Millisecond)
		assert.Less(t, repoSize(t, node), uint64(limit))

		// an own file is kept, and nothing gives way to it
		own := node.IPFSAdd(megabytes())
		node.IPFS("pin", "ondemand", "add", "--adopt", own)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandRecord(node, own), `"LastResult":"holding"`)
		}, time.Minute, 500*time.Millisecond)
		assert.Contains(t, onDemandPins(node), theirs)
		assert.Contains(t, onDemandPins(node), own)
		assert.Greater(t, repoSize(t, node), uint64(limit))
	})
}

// TestPinOnDemandThreshold covers what a node does with a copy that the
// network has to spare. Unpinning it takes days, so the tests stop at the
// decision.
func TestPinOnDemandThreshold(t *testing.T) {
	t.Parallel()

	// spare starts a node that holds a file of another node, which two more
	// nodes then hold as well: one more than its target of a single copy.
	spare := func(t *testing.T, threshold *config.OptionalInteger) (node *harness.Node, cid string) {
		nodes := harness.NewT(t).NewNodes(3).Init()
		node = nodes[0]
		node.UpdateConfig(func(cfg *config.Config) {
			cfg.Experimental.OnDemandPinningEnabled = true
			cfg.Provide.Strategy = config.NewOptionalString("pinned")
			cfg.OnDemandPinning.ReplicationTargetMin = *config.NewOptionalInteger(1)
			cfg.OnDemandPinning.ReplicationTargetMax = *config.NewOptionalInteger(1)
			cfg.OnDemandPinning.CheckInterval = *config.NewOptionalDuration(time.Second)
			if threshold != nil {
				cfg.OnDemandPinning.UnpinThreshold = *threshold
			}
		})
		nodes.StartDaemons().Connect()
		t.Cleanup(func() { nodes.StopDaemons() })

		cid = node.IPFSAddStr("spare copy in "+t.Name(), "--pin=false")
		node.IPFS("pin", "ondemand", "add", "--from", nodes[1].PeerID().String(), cid)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandPins(node), cid)
		}, time.Minute, 500*time.Millisecond)

		nodes[1].IPFS("pin", "add", cid)
		nodes[2].IPFS("pin", "add", cid)
		return node, cid
	}
	decides := func(t *testing.T, node *harness.Node, cid, result string) {
		t.Helper()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, onDemandRecord(node, cid), `"LastResult":"`+result+`"`)
		}, 2*time.Minute, 500*time.Millisecond)
		assert.Contains(t, onDemandPins(node), cid)
	}

	t.Run("without a threshold the grace period starts", func(t *testing.T) {
		t.Parallel()
		node, cid := spare(t, nil)
		decides(t, node, cid, "grace")
	})

	t.Run("below the threshold the copy stays", func(t *testing.T) {
		t.Parallel()
		node, cid := spare(t, config.NewOptionalInteger(70))
		decides(t, node, cid, "room-left")
		assert.NotContains(t, onDemandRecord(node, cid), `"UnpinAt"`)
	})
}

func onDemandPins(node *harness.Node) string {
	return node.IPFS("pin", "ls", "--type=recursive", "--name", "kubo:on-demand").Stdout.String()
}

// onDemandStuckFetch lets node fetch content of which source lacks a block. It
// returns when another block has arrived, and complete hands in the last one.
func onDemandStuckFetch(t *testing.T, source, node *harness.Node) (cid, fetched string, complete func()) {
	cid = source.IPFSAdd(bytes.NewReader(random.Bytes(1<<20)), "--pin=false", "--raw-leaves", "--chunker=size-262144")
	leaves := strings.Fields(source.IPFS("refs", cid).Stdout.String())
	fetched, lacking := leaves[0], leaves[len(leaves)-1]
	block := source.IPFS("block", "get", lacking).Stdout.String()
	source.IPFS("block", "rm", lacking)

	node.IPFS("pin", "ondemand", "add", cid)
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		assert.Equal(ct, 0, node.RunIPFS("block", "stat", "--offline", fetched).ExitCode())
	}, time.Minute, 500*time.Millisecond)
	return cid, fetched, func() {
		require.Equal(t, lacking, source.PipeStrToIPFS(block, "block", "put").Stdout.Trimmed())
	}
}

func onDemandRecord(node *harness.Node, cid string) string {
	return node.IPFS("pin", "ondemand", "ls", "--enc=json", cid).Stdout.String()
}

func repoSize(t require.TestingT, node *harness.Node) uint64 {
	var stat struct{ RepoSize uint64 }
	require.NoError(t, json.Unmarshal(node.IPFS("repo", "stat", "--size-only", "--enc=json").Stdout.Bytes(), &stat))
	return stat.RepoSize
}
