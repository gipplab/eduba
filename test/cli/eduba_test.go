package cli

import (
	"net/http"
	"testing"

	"github.com/ipfs/kubo/test/cli/harness"
	"github.com/stretchr/testify/assert"
)

func TestEduba(t *testing.T) {
	t.Parallel()
	node := harness.NewT(t).NewNode().Init("--profile=test,eduba")

	t.Run("profile enables on-demand pinning", func(t *testing.T) {
		assert.Equal(t, "true", node.IPFS("config", "Experimental.OnDemandPinningEnabled").Stdout.Trimmed())
		assert.Equal(t, "pinned", node.IPFS("config", "Provide.Strategy").Stdout.Trimmed())
		assert.Equal(t, "3", node.IPFS("config", "OnDemandPinning.ReplicationTargetMin").Stdout.Trimmed())
		assert.Equal(t, "3", node.IPFS("config", "OnDemandPinning.ReplicationTargetMax").Stdout.Trimmed())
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
