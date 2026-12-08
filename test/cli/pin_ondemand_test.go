package cli

import (
	"testing"
	"time"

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
}

func onDemandPins(node *harness.Node) string {
	return node.IPFS("pin", "ls", "--type=recursive", "--name", "kubo:on-demand").Stdout.String()
}

func onDemandRecord(node *harness.Node, cid string) string {
	return node.IPFS("pin", "ondemand", "ls", "--enc=json", cid).Stdout.String()
}
