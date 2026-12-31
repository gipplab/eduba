package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ipfs/kubo/test/cli/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// edubaRegisterFolder adds a folder with the given files and registers it for
// on-demand pinning.
func edubaRegisterFolder(t *testing.T, node *harness.Node, name string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	for file, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(file))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	cid := node.IPFS("add", "-r", "-Q", "--pin=false", dir).Stdout.Trimmed()
	node.IPFS("pin", "ondemand", "add", "--name", name, cid)
	return cid
}

func TestEdubaSearch(t *testing.T) {
	t.Parallel()

	index := func(node *harness.Node, args ...string) string {
		return node.RunIPFS(append([]string{"eduba", "index"}, args...)...).Stdout.String()
	}

	t.Run("files in folders are listed for other nodes", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		first, second := nodes[0], nodes[1]
		folder := edubaRegisterFolder(t, first, "Papers", map[string]string{"106590.txt": "a paper", "deep/er.txt": "another"})
		taken := edubaRegister(first, "from someone else", "taken.txt", "--from", second.PeerID().String())
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()
		id := first.PeerID().String()

		own := index(first)
		assert.Contains(t, own, `path="Papers/106590.txt"`)
		assert.Contains(t, own, `path="Papers/deep/er.txt"`)
		assert.NotContains(t, own, taken)

		// the second node caches the first state it reads
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, edubaPublished(first, id), `"Index"`)
		}, time.Minute, time.Second)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, own, index(second, id))
		}, time.Minute, time.Second)

		shown := second.IPFS("eduba", "show", id).Stdout.String()
		assert.Contains(t, shown, folder)
		assert.NotContains(t, shown, "106590.txt")

		first.IPFS("pin", "ondemand", "rm", folder)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, `{"Version":1,"Files":[{"Cid":{"/":"`+taken+`"},"Name":"taken.txt","From":"`+second.PeerID().String()+`"}]}`, edubaPublished(first, id))
			assert.NotContains(ct, first.RunIPFS("pin", "ls", "--names").Stdout.String(), "eduba:index")
		}, time.Minute, time.Second)
	})

	t.Run("Eduba.Search switches it off", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init("--profile=test,eduba")
		folder := edubaRegisterFolder(t, node, "Papers", map[string]string{"106590.txt": "a paper"})
		node.StartDaemon("--offline")
		defer node.StopDaemon()
		id := node.PeerID().String()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, index(node, id), "106590.txt")
		}, time.Minute, time.Second)

		node.IPFS("config", "--json", "Eduba.Search", "false")
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			read := node.RunIPFS("eduba", "index", id)
			assert.Equal(ct, 0, read.ExitCode())
			assert.Empty(ct, read.Stdout.Trimmed())
			assert.NotContains(ct, node.RunIPFS("pin", "ls", "--names").Stdout.String(), "eduba:index")
		}, time.Minute, time.Second)
		assert.Contains(t, node.IPFS("eduba", "show", id).Stdout.String(), folder, "everything else goes on")
	})
}
