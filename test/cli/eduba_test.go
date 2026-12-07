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
		assert.Equal(t, "true", node.IPFS("config", "Eduba.Visible").Stdout.Trimmed())
		assert.Equal(t, "inbrowser.link", node.IPFS("config", "Eduba.ShareGateway").Stdout.Trimmed())
	})

	node.StartDaemon("--offline")
	defer node.StopDaemon()

	t.Run("UI is served on the RPC port", func(t *testing.T) {
		res := node.APIClient().Get("/eduba/")
		assert.Equal(t, http.StatusOK, res.StatusCode)
		assert.Contains(t, res.Body, "<title>Eduba</title>")
		assert.Equal(t, http.StatusOK, node.APIClient().Get("/eduba/app.js").StatusCode)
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
