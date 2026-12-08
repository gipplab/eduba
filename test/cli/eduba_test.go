package cli

import (
	"net/http"
	"testing"
	"time"

	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/eduba"
	"github.com/ipfs/kubo/test/cli/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEduba(t *testing.T) {
	t.Parallel()
	node := harness.NewT(t).NewNode().Init("--profile=test,eduba")

	t.Run("profile enables on-demand pinning", func(t *testing.T) {
		assert.Equal(t, "true", node.IPFS("config", "Experimental.OnDemandPinningEnabled").Stdout.Trimmed())
		assert.Equal(t, "pinned", node.IPFS("config", "Provide.Strategy").Stdout.Trimmed())
		assert.Equal(t, "3", node.IPFS("config", "OnDemandPinning.ReplicationTargetMin").Stdout.Trimmed())
		assert.Equal(t, "3", node.IPFS("config", "OnDemandPinning.ReplicationTargetMax").Stdout.Trimmed())
		assert.Equal(t, "true", node.IPFS("config", "OnDemandPinning.MakeRoom").Stdout.Trimmed())
		assert.Equal(t, "true", node.IPFS("config", "Eduba.Visible").Stdout.Trimmed())
		assert.Equal(t, "inbrowser.link", node.IPFS("config", "Eduba.ShareGateway").Stdout.Trimmed())
	})

	node.StartDaemon("--offline")
	defer node.StopDaemon()

	t.Run("UI is served on the RPC port", func(t *testing.T) {
		res := node.APIClient().Get("/eduba/")
		assert.Equal(t, http.StatusOK, res.StatusCode)
		assert.Contains(t, res.Body, "<title>Eduba</title>")
		for _, script := range []string{"app.js", "api.js", "dom.js", "links.js"} {
			assert.Equal(t, http.StatusOK, node.APIClient().Get("/eduba/"+script).StatusCode, script)
		}
	})

	// The CID is a test vector of IPIP-0499 for unixfs-v1-2025.
	t.Run("files get the CID of unixfs-v1-2025", func(t *testing.T) {
		cid := node.IPFSAddStr("hello world", "--pin=false")
		assert.Equal(t, "bafkreifzjut3te2nhyekklss27nh3k72ysco7y32koao5eei66wof36n5e", cid)
	})

	t.Run("registrations carry a name", func(t *testing.T) {
		cid := node.IPFSAddStr("named", "--pin=false")
		node.IPFS("pin", "ondemand", "add", "--name", "notes.txt", cid)
		assert.Contains(t, node.IPFS("pin", "ondemand", "ls", "--enc=json").Stdout.String(), `"Name":"notes.txt"`)
	})
}

// edubaRegister adds a file and registers it for on-demand pinning.
func edubaRegister(node *harness.Node, content, name string, args ...string) string {
	cid := node.IPFSAddStr(content, "--pin=false")
	node.IPFS(append([]string{"pin", "ondemand", "add", "--name", name, cid}, args...)...)
	return cid
}

func TestEdubaVisible(t *testing.T) {
	t.Parallel()
	marker := eduba.MarkerCid.String()

	t.Run("a visible node is found and shows its alias and files", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		nodes[0].UpdateConfig(func(cfg *config.Config) { cfg.Eduba.Alias = "House of Tablets" })
		// registered before the daemon starts, so the first state lists it
		cid := edubaRegister(nodes[0], "shown to others", "notes.txt")
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()
		shown := nodes[0].PeerID().String()

		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, shown, nodes[1].RunIPFS("eduba", "nodes").Stdout.Trimmed())
		}, 2*time.Minute, time.Second)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			state := nodes[1].RunIPFS("eduba", "show", shown).Stdout.Trimmed()
			assert.Equal(ct, "alias=\"House of Tablets\"\n"+cid+"  name=\"notes.txt\"", state)
		}, time.Minute, time.Second)

		nodes[1].IPFS("pin", "ondemand", "add", "--name", "notes.txt", "--from", shown, cid)
		assert.Contains(t, nodes[1].IPFS("pin", "ondemand", "ls").Stdout.String(), "from="+shown)
	})

	t.Run("a node that is not visible publishes nothing", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init("--profile=test,eduba")
		node.UpdateConfig(func(cfg *config.Config) { cfg.Eduba.Visible = config.False })
		edubaRegister(node, "kept to this node", "private.txt")
		node.StartDaemon("--offline")
		defer node.StopDaemon()

		// longer than one run of the publisher
		time.Sleep(2 * time.Second)
		assert.NotContains(t, node.IPFS("pin", "ls").Stdout.String(), marker)
		assert.NotEqual(t, 0, node.RunIPFS("eduba", "show", node.PeerID().String()).ExitCode())
	})

	t.Run("a node that stops being visible withdraws its files", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init("--profile=test,eduba")
		edubaRegister(node, "shown for a while", "notes.txt")
		node.StartDaemon("--offline")
		defer node.StopDaemon()
		self := node.PeerID().String()

		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, node.RunIPFS("eduba", "show", self).Stdout.String(), "notes.txt")
		}, time.Minute, time.Second)
		assert.Contains(t, node.IPFS("pin", "ls").Stdout.String(), marker)

		node.IPFS("config", "--json", "Eduba.Visible", "false")
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			state := node.RunIPFS("eduba", "show", self)
			assert.Equal(ct, 0, state.ExitCode())
			assert.Empty(ct, state.Stdout.Trimmed())
			assert.NotContains(ct, node.RunIPFS("pin", "ls").Stdout.String(), marker)
		}, time.Minute, time.Second)
	})
}

func TestEdubaCollaboration(t *testing.T) {
	t.Parallel()

	// Two connected nodes. The first one has a file, and more if prepare
	// registers them: what is there before the daemon starts is in the
	// first list it publishes.
	start := func(t *testing.T, prepare func(first, second *harness.Node)) (first, second *harness.Node, cid string) {
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		cid = edubaRegister(nodes[0], "replicated in "+t.Name(), "notes.txt")
		if prepare != nil {
			prepare(nodes[0], nodes[1])
		}
		nodes.StartDaemons().Connect()
		t.Cleanup(func() { nodes.StopDaemons() })
		return nodes[0], nodes[1], cid
	}
	registered := func(node *harness.Node) string {
		return node.IPFS("pin", "ondemand", "ls").Stdout.String()
	}
	// The daemon reads a collaborator's list every few minutes. Adding the
	// collaborator again reads it at once.
	follow := func(t *testing.T, node, other *harness.Node, check func(ct *assert.CollectT, registered string)) {
		t.Helper()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			added := node.RunIPFS("eduba", "collab", "add", other.PeerID().String())
			if assert.Equal(ct, 0, added.ExitCode(), added.Stderr.String()) {
				check(ct, node.RunIPFS("pin", "ondemand", "ls").Stdout.String())
			}
		}, time.Minute, time.Second)
	}

	t.Run("the files of a collaborator are replicated, also later changes", func(t *testing.T) {
		t.Parallel()
		first, second, cid := start(t, nil)
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, registered, cid)
			assert.Contains(ct, registered, "from="+first.PeerID().String())
		})
		assert.Equal(t, first.PeerID().String(), second.IPFS("eduba", "collab", "ls").Stdout.Trimmed())

		later := edubaRegister(first, "added later in "+t.Name(), "later.txt")
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, registered, later)
		})

		first.IPFS("pin", "ondemand", "rm", cid)
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.NotContains(ct, registered, cid)
			assert.Contains(ct, registered, later)
		})
	})

	t.Run("what a collaborator took from a third node is left out", func(t *testing.T) {
		t.Parallel()
		var passed string
		first, second, cid := start(t, func(first, second *harness.Node) {
			passed = edubaRegister(first, "passed on in "+t.Name(), "passed.txt", "--from", second.PeerID().String())
		})
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, registered, cid)
			assert.NotContains(ct, registered, passed)
		})
		assert.Contains(t, second.IPFS("eduba", "show", first.PeerID().String()).Stdout.String(), passed)
	})

	t.Run("a file that is registered already stays the node's own", func(t *testing.T) {
		t.Parallel()
		first, second, cid := start(t, func(_, second *harness.Node) {
			edubaRegister(second, "replicated in "+t.Name(), "own.txt")
		})
		id := first.PeerID().String()
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, registered, cid)
			assert.Contains(ct, registered, `name="own.txt"`)
			assert.NotContains(ct, registered, "from="+id)
		})

		second.IPFS("eduba", "collab", "rm", "--prune", id)
		assert.Contains(t, registered(second), cid)
	})

	t.Run("a blocked file stays out until it is unblocked", func(t *testing.T) {
		t.Parallel()
		first, second, cid := start(t, nil)
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, registered, cid)
		})

		second.IPFS("eduba", "block", "add", cid)
		assert.NotContains(t, registered(second), cid)
		assert.Equal(t, cid, second.IPFS("eduba", "block", "ls").Stdout.Trimmed())
		second.IPFS("eduba", "collab", "add", first.PeerID().String())
		assert.NotContains(t, registered(second), cid)

		second.IPFS("eduba", "block", "rm", cid)
		second.IPFS("eduba", "collab", "add", first.PeerID().String())
		assert.Contains(t, registered(second), cid)
	})

	t.Run("ending a collaboration keeps the files or removes them", func(t *testing.T) {
		t.Parallel()
		first, second, cid := start(t, nil)
		id := first.PeerID().String()
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, registered, cid)
		})

		// a collaborator is remembered and cannot be forgotten while it is one
		assert.Equal(t, id, second.IPFS("eduba", "peer", "ls").Stdout.Trimmed())
		assert.NotEqual(t, 0, second.RunIPFS("eduba", "peer", "rm", id).ExitCode())

		second.IPFS("eduba", "collab", "rm", id)
		assert.Empty(t, second.IPFS("eduba", "collab", "ls").Stdout.Trimmed())
		assert.Contains(t, registered(second), cid)
		assert.Equal(t, id, second.IPFS("eduba", "peer", "ls").Stdout.Trimmed())

		second.IPFS("eduba", "collab", "add", id)
		second.IPFS("eduba", "collab", "rm", "--prune", id)
		assert.NotContains(t, registered(second), cid)

		assert.NotEqual(t, 0, second.RunIPFS("eduba", "collab", "rm", id).ExitCode())
	})

	t.Run("an added node stays listed until it is forgotten", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		node, other := nodes[0], nodes[1].PeerID().String()
		node.StartDaemon("--offline")
		defer node.StopDaemon()

		// the other node does not run, an added node need not be reachable
		node.IPFS("eduba", "peer", "add", other)
		assert.Equal(t, other, node.IPFS("eduba", "peer", "ls").Stdout.Trimmed())

		node.IPFS("eduba", "peer", "rm", other)
		assert.Empty(t, node.IPFS("eduba", "peer", "ls").Stdout.Trimmed())

		assert.NotEqual(t, 0, node.RunIPFS("eduba", "peer", "add", node.PeerID().String()).ExitCode())
	})

	t.Run("a node does not collaborate with itself", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init("--profile=test,eduba").StartDaemon("--offline")
		defer node.StopDaemon()

		res := node.RunIPFS("eduba", "collab", "add", node.PeerID().String())
		assert.NotEqual(t, 0, res.ExitCode())
		assert.Contains(t, res.Stderr.String(), "cannot add itself")
	})
}
