package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ipfs/kubo/test/cli/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEdubaLive(t *testing.T) {
	t.Parallel()

	t.Run("a change reaches the name and the collaborators", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		owner, other := nodes[0], nodes[1]
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		first := edubaRegisterFolder(t, owner, "Papers", map[string]string{"a.txt": "a paper"})
		live := strings.Fields(owner.IPFS("eduba", "live", "add", "--replace", first).Stdout.Trimmed())
		name := live[0]
		require.Equal(t, first, live[1])
		leadsTo := func(version string) {
			t.Helper()
			require.EventuallyWithT(t, func(ct *assert.CollectT) {
				assert.Equal(ct, "/ipfs/"+version, other.RunIPFS("name", "resolve", "--nocache", "/ipns/"+name).Stdout.Trimmed())
				assert.NotContains(ct, owner.RunIPFS("eduba", "live", "ls").Stdout.String(), "publishing")
			}, time.Minute, time.Second)
		}
		leadsTo(first)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, 0, other.RunIPFS("eduba", "collab", "add", owner.PeerID().String()).ExitCode())
			for _, node := range nodes {
				assert.Contains(ct, node.IPFS("pin", "ondemand", "ls").Stdout.String(), first+"  pinned")
			}
		}, time.Minute, time.Second)

		paper := filepath.Join(t.TempDir(), "b.txt")
		require.NoError(t, os.WriteFile(paper, []byte("another paper"), 0o644))
		folder := owner.IPFS("add", "-Q", "-w", "--pin=false", paper).Stdout.Trimmed()
		second := strings.Fields(owner.IPFS("eduba", "live", "put", name, folder, "--to", "2026").Stdout.Trimmed())[1]
		assert.Contains(t, onDemandRecord(owner, second), `"HasOnDemandPin":true`, "without waiting for a check")
		assert.NotContains(t, owner.IPFS("pin", "ondemand", "ls").Stdout.String(), first)
		assert.NotContains(t, owner.IPFS("pin", "ls", "--names").Stdout.String(), "eduba:upload")
		leadsTo(second)
		assert.Equal(t, "another paper", other.IPFS("cat", "/ipns/"+name+"/2026/b.txt").Stdout.String())

		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			other.RunIPFS("eduba", "collab", "add", owner.PeerID().String())
			assert.Contains(ct, other.IPFS("pin", "ondemand", "ls").Stdout.String(), second)
			assert.Contains(ct, other.RunIPFS("eduba", "unlisted").Stdout.String(), first, "what was removed goes later")
		}, time.Minute, time.Second)
	})

	t.Run("another node follows the name", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		owner, other := nodes[0], nodes[1]
		other.IPFS("config", "Eduba.DropDelay", "0s")
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()

		first := edubaRegisterFolder(t, owner, "Papers", map[string]string{"a.txt": "a paper", "b.txt": "another"})
		name := strings.Fields(owner.IPFS("eduba", "live", "add", first).Stdout.Trimmed())[0]
		follows := func(version string) {
			t.Helper()
			require.EventuallyWithT(t, func(ct *assert.CollectT) {
				followed := other.RunIPFS("eduba", "live", "follow", "--name", "Their papers", "/ipns/"+name).Stdout.Trimmed()
				assert.Contains(ct, followed, name+"  "+version)
				assert.Contains(ct, followed, "followed")
				listed := other.IPFS("pin", "ondemand", "ls").Stdout.Trimmed()
				assert.Contains(ct, listed, version+"  pinned")
				assert.Contains(ct, listed, "Their papers")
				assert.NotContains(ct, listed, "\n", "the version before is gone")
			}, time.Minute, time.Second)
		}
		follows(first)
		for _, node := range nodes {
			require.EventuallyWithT(t, func(ct *assert.CollectT) {
				assert.Contains(ct, other.RunIPFS("eduba", "show", node.PeerID().String()).Stdout.String(), "live="+name)
			}, time.Minute, time.Second)
		}
		second := strings.Fields(owner.IPFS("eduba", "live", "drop", name, "a.txt").Stdout.Trimmed())[1]
		follows(second)
		assert.Contains(t, owner.RunIPFS("eduba", "live", "follow", name).Stderr.String(), "belongs to this node")
		assert.Contains(t, other.RunIPFS("eduba", "live", "drop", name, "b.txt").Stderr.String(), "not a live collection of this node")

		assert.Equal(t, second, strings.Fields(other.IPFS("eduba", "live", "unfollow", name).Stdout.Trimmed())[1])
		assert.Empty(t, other.IPFS("eduba", "live", "ls").Stdout.Trimmed())
		assert.Contains(t, other.IPFS("pin", "ondemand", "ls").Stdout.String(), second, "the folder stays")
	})

	t.Run("without a daemon", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init("--profile=test,eduba")
		first := edubaRegisterFolder(t, node, "Papers", map[string]string{"a.txt": "a paper", "b.txt": "another"})
		added := node.IPFS("eduba", "live", "add", first).Stdout.Trimmed()
		name := strings.Fields(added)[0]
		assert.Contains(t, added, "archived", "the folder was there before")
		assert.Equal(t, added, node.IPFS("eduba", "live", "archive", "/ipns/"+name).Stdout.Trimmed())
		second := strings.Fields(node.IPFS("eduba", "live", "drop", name, "a.txt").Stdout.Trimmed())[1]
		assert.Equal(t, "b.txt", strings.Fields(node.IPFS("ls", second).Stdout.Trimmed())[2])
		listed := node.IPFS("pin", "ondemand", "ls").Stdout.String()
		assert.Contains(t, listed, first)
		assert.Contains(t, listed, second)

		key := filepath.Join(t.TempDir(), "backup.key")
		node.IPFS("key", "export", "-o", key, strings.TrimPrefix(strings.Fields(node.IPFS("eduba", "live", "ls").Stdout.Trimmed())[3], "key="))
		node.IPFS("eduba", "live", "rm", name)
		assert.Empty(t, node.IPFS("eduba", "live", "ls").Stdout.Trimmed())
		assert.Equal(t, "self", node.IPFS("key", "ls").Stdout.Trimmed())
		assert.Equal(t, listed, node.IPFS("pin", "ondemand", "ls").Stdout.String(), "the folders stay")
		assert.Contains(t, node.RunIPFS("eduba", "live", "drop", name, "b.txt").Stderr.String(), "not a live collection")

		node.IPFS("key", "import", "backup", key)
		again := node.IPFS("eduba", "live", "add", "--key", "backup", second).Stdout.Trimmed()
		assert.Equal(t, name, strings.Fields(again)[0], "the backup brings the collection back")
	})
}
