package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ipfs/kubo/config"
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

		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, own, index(second, id))
		}, time.Minute, time.Second)

		shown := second.IPFS("eduba", "show", id).Stdout.String()
		assert.Contains(t, shown, folder+`  name="Papers"  files=2`)
		assert.Equal(t, own, index(second, "--cached", id))
		assert.NotContains(t, shown, "106590.txt")

		first.IPFS("pin", "ondemand", "rm", folder)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, `{"Version":1,"Files":[{"Cid":{"/":"`+taken+`"},"Name":"taken.txt","From":"`+second.PeerID().String()+`","Count":1}],"Collaborators":[]}`, edubaPublished(first, id))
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

		refused := node.RunPipeToIPFS(strings.NewReader("a key"), "eduba", "ai", "set")
		assert.NotEqual(t, 0, refused.ExitCode())
		assert.Equal(t, "off", node.IPFS("eduba", "ai", "show").Stdout.Trimmed())
	})
}

func TestEdubaMetadata(t *testing.T) {
	t.Parallel()

	t.Run("it is published, also for files of other nodes", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		first, second := nodes[0], nodes[1]
		folder := edubaRegisterFolder(t, first, "Papers", map[string]string{"106590.txt": "a paper"})
		foreign := second.IPFSAddStr("only the second node has this")
		first.IPFS("eduba", "metadata", "set", "--title", "Harvest 2025", "--keywords", "rye", folder)
		first.IPFS("eduba", "metadata", "set", "--keywords", "wheat, climate", folder)
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()
		id := first.PeerID().String()
		aboutFolder := folder + `  title="Harvest 2025"  keywords="wheat, climate"`
		aboutForeign := foreign + `  keywords="tablets"  source="10.1234/abc"  license="CC BY 4.0"`

		assert.Equal(t, aboutFolder, first.IPFS("eduba", "metadata", "ls").Stdout.Trimmed())
		assert.NotEqual(t, 0, first.RunIPFS("eduba", "metadata", "set", foreign).ExitCode(), "there is nothing to set")
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			read := second.RunIPFS("eduba", "index", id).Stdout.String()
			assert.Contains(ct, read, `path="Papers/106590.txt"`)
			assert.Contains(ct, read, aboutFolder)
		}, time.Minute, time.Second)

		first.IPFS("eduba", "metadata", "set", "--keywords", "tablets", "--source", "10.1234/abc", "--license", "CC BY 4.0", foreign)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, second.RunIPFS("eduba", "index", id).Stdout.String(), aboutForeign)
		}, time.Minute, time.Second)

		first.IPFS("eduba", "metadata", "rm", folder)
		assert.Equal(t, aboutForeign, first.IPFS("eduba", "metadata", "ls").Stdout.Trimmed())
		assert.NotContains(t, first.IPFS("eduba", "index").Stdout.String(), "Harvest")
	})

	t.Run("Eduba.Search keeps it on the node", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init("--profile=test,eduba")
		cid := node.IPFSAddStr("a file that is not listed")
		node.IPFS("eduba", "metadata", "set", "--title", "Harvest", cid)
		node.StartDaemon("--offline")
		defer node.StopDaemon()
		id := node.PeerID().String()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, node.RunIPFS("eduba", "index", id).Stdout.String(), "Harvest", "also without files")
		}, time.Minute, time.Second)

		node.IPFS("config", "--json", "Eduba.Search", "false")
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			read := node.RunIPFS("eduba", "index", id)
			assert.Equal(ct, 0, read.ExitCode())
			assert.Empty(ct, read.Stdout.Trimmed())
		}, time.Minute, time.Second)
		assert.Contains(t, node.IPFS("eduba", "metadata", "ls").Stdout.String(), "Harvest")
	})
}

func TestEdubaMetadataComesAlong(t *testing.T) {
	t.Parallel()
	nodes := harness.NewT(t).NewNodes(3).Init("--profile=test,eduba")
	source, taker, collaborator := nodes[0], nodes[1], nodes[2]
	folder := edubaRegisterFolder(t, source, "dist", map[string]string{"1.txt": "a game"})
	paper := edubaRegister(source, "a paper", "106590.txt")
	source.IPFS("eduba", "metadata", "set", "--title", "Paddle", "--keywords", "surf", folder)
	source.IPFS("eduba", "metadata", "set", "--title", "On rain", paper)
	nodes.StartDaemons().Connect()
	defer nodes.StopDaemons()
	id := source.PeerID().String()
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		read := taker.RunIPFS("eduba", "index", id).Stdout.String()
		assert.Contains(ct, read, "Paddle")
		assert.Contains(ct, read, "On rain")
		assert.Contains(ct, read, "dist/1.txt")
	}, time.Minute, time.Second)

	taker.IPFS("eduba", "take", id, folder, paper)
	assert.NotEqual(t, 0, taker.RunIPFS("eduba", "take", id, folder).ExitCode(), "it is there already")
	collaborator.IPFS("eduba", "collab", "add", id)
	source.StopDaemon()

	aboutFolder := folder + `  mirrored  title="Paddle"  keywords="surf"`
	aboutPaper := paper + `  mirrored  title="On rain"`
	for _, node := range []*harness.Node{taker, collaborator} {
		listed := node.IPFS("pin", "ondemand", "ls", "--enc=json").Stdout.String()
		assert.Contains(t, listed, `"Name":"Paddle"`)
		assert.Contains(t, listed, `"Name":"On rain.txt"`)
		assert.ElementsMatch(t, []string{aboutFolder, aboutPaper}, node.IPFS("eduba", "metadata", "ls").Stdout.Lines())
		assert.Contains(t, node.IPFS("--offline", "eduba", "index", id).Stdout.String(), "dist/1.txt", "the index of the source stays")
	}

	// others find it by its title, also without the node that gave it
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		assert.Contains(ct, collaborator.RunIPFS("eduba", "index", taker.PeerID().String()).Stdout.String(), "Paddle")
	}, time.Minute, time.Second)
}

// fakeGemini stands in for the Gemini API and keeps what it was sent.
type fakeGemini struct {
	*httptest.Server
	silent   bool // never answers
	mu       sync.Mutex
	requests []string
	keys     []string
}

func newFakeGemini(t *testing.T) *fakeGemini {
	ai := &fakeGemini{}
	ai.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ai.mu.Lock()
		ai.requests = append(ai.requests, string(body))
		ai.keys = append(ai.keys, r.Header.Get("x-goog-api-key"))
		ai.mu.Unlock()
		if ai.silent {
			<-r.Context().Done()
			return
		}

		answer := []map[string]any{}
		for i := range strings.Count(string(body), `"inlineData"`) {
			answer = append(answer, map[string]any{"file": i + 1, "title": "Rain in Konstanz", "keywords": []string{"weather", "lake"}, "source": "10.1234/rain", "license": "MIT"})
		}
		text, _ := json.Marshal(answer)
		_ = json.NewEncoder(w).Encode(map[string]any{"candidates": []any{
			map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": string(text)}}}},
		}})
	}))
	t.Cleanup(ai.Close)
	return ai
}

func (ai *fakeGemini) sent() (requests, keys []string) {
	ai.mu.Lock()
	defer ai.mu.Unlock()
	return slices.Clone(ai.requests), slices.Clone(ai.keys)
}

func TestEdubaAI(t *testing.T) {
	t.Parallel()
	const key = "a-key-that-nobody-may-see"

	t.Run("files are described once there is a key", func(t *testing.T) {
		t.Parallel()
		ai := newFakeGemini(t)
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		first, second := nodes[0], nodes[1]
		first.UpdateConfig(func(cfg *config.Config) {
			cfg.Eduba.AI.Endpoint = config.NewOptionalString(ai.URL)
		})
		edubaRegisterFolder(t, first, "Papers", map[string]string{"106590.txt": "a paper", "106591.txt": "another", "data.bin": "\x00\x01\x02\x03"})
		edubaRegister(first, "from someone else", "taken.txt", "--from", second.PeerID().String())
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()
		id := first.PeerID().String()

		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, edubaPublished(first, id), `"Index"`)
		}, time.Minute, time.Second)
		before := edubaPublished(first, id)
		requests, _ := ai.sent()
		assert.Empty(t, requests, "nothing is sent without a key")
		assert.Equal(t, "off", first.IPFS("eduba", "ai", "show").Stdout.Trimmed())

		first.PipeStrToIPFS(key+"\n", "eduba", "ai", "set")
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, "sending files to "+ai.URL+"\ndescribed 2 of 3 files, 1 are found by their name",
				first.RunIPFS("eduba", "ai", "show").Stdout.Trimmed())
		}, time.Minute, time.Second)
		requests, keys := ai.sent()
		assert.Len(t, requests, 1)
		assert.Equal(t, []string{key}, keys)
		assert.NotContains(t, requests[0], "taken.txt")
		assert.NotContains(t, requests[0], "data.bin")

		// others find the files by the keywords
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			state := edubaPublished(first, id)
			assert.Contains(ct, state, `"Index"`)
			assert.NotEqual(ct, before, state)
		}, time.Minute, time.Second)
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, second.RunIPFS("eduba", "index", id).Stdout.String(),
				`path="Papers/106590.txt"  title="Rain in Konstanz"  keywords="weather, lake"  source="10.1234/rain"  license="MIT"`)
		}, time.Minute, time.Second)

		// no command shows the key
		for _, args := range [][]string{{"eduba", "ai", "show", "--enc=json"}, {"config", "show"}, {"eduba", "index", "--enc=json"}, {"eduba", "show", id, "--enc=json"}} {
			assert.NotContains(t, first.IPFS(args...).Stdout.String(), key, args)
		}
		assert.NotContains(t, first.ReadFile("config"), key)

		// without the key nothing more is sent, and the descriptions stay
		first.IPFS("eduba", "ai", "rm")
		assert.Equal(t, "off", first.IPFS("eduba", "ai", "show").Stdout.Trimmed())
		edubaRegister(first, "added without a key", "later.txt")
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, first.RunIPFS("eduba", "index").Stdout.String(), "later.txt")
		}, time.Minute, time.Second)
		assert.Contains(t, first.IPFS("eduba", "index").Stdout.String(), "weather")
		requests, _ = ai.sent()
		assert.Len(t, requests, 1)
	})

	t.Run("new files are listed while the AI takes its time", func(t *testing.T) {
		t.Parallel()
		ai := newFakeGemini(t)
		ai.silent = true
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		node := nodes[0]
		node.UpdateConfig(func(cfg *config.Config) {
			cfg.Eduba.AI.Endpoint = config.NewOptionalString(ai.URL)
		})
		edubaRegister(node, "a file", "early.txt")
		nodes.StartDaemons().Connect()
		defer nodes.StopDaemons()
		index := func() string {
			_, index, _ := strings.Cut(edubaPublished(node, node.PeerID().String()), `"Index"`)
			return index
		}

		node.PipeStrToIPFS(key, "eduba", "ai", "set")
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			requests, _ := ai.sent()
			assert.Len(ct, requests, 1)
			assert.NotEmpty(ct, index())
		}, time.Minute, time.Second)
		before := index()
		edubaRegister(node, "another file", "later.txt")
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			now := index()
			assert.NotEmpty(ct, now)
			assert.NotEqual(ct, before, now)
		}, time.Minute, time.Second)
	})

	t.Run("something that cannot be a key is not taken", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init("--profile=test,eduba")
		node.StartDaemon("--offline")
		defer node.StopDaemon()
		for _, wrong := range []string{" \n", strings.Repeat("x", 2000)} {
			assert.NotEqual(t, 0, node.RunPipeToIPFS(strings.NewReader(wrong), "eduba", "ai", "set").ExitCode())
		}
		assert.Equal(t, "off", node.IPFS("eduba", "ai", "show").Stdout.Trimmed())
	})
}
