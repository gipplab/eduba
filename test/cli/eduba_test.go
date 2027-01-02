package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
		assert.Equal(t, "70", node.IPFS("config", "OnDemandPinning.UnpinThreshold").Stdout.Trimmed())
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
		for _, script := range []string{"app.js", "api.js", "dom.js", "graph.js", "links.js", "metadata.js"} {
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

// edubaDropDelay sets how long node keeps a file that a collaborator no
// longer lists.
func edubaDropDelay(node *harness.Node, delay time.Duration) {
	node.UpdateConfig(func(cfg *config.Config) {
		cfg.Eduba.DropDelay = *config.NewOptionalDuration(delay)
	})
}

// edubaRegister adds a file and registers it for on-demand pinning.
func edubaRegister(node *harness.Node, content, name string, args ...string) string {
	cid := node.IPFSAddStr(content, "--pin=false")
	node.IPFS(append([]string{"pin", "ondemand", "add", "--name", name, cid}, args...)...)
	return cid
}

// edubaPublished is the state that reader finds under the name of id, as it was
// published.
func edubaPublished(reader *harness.Node, id string) string {
	state := reader.RunIPFS("name", "resolve", "--nocache", "/ipns/"+id).Stdout.Trimmed()
	return reader.RunIPFS("cat", state).Stdout.String()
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
			assert.Equal(ct, "alias=\"House of Tablets\"\n"+cid+"  name=\"notes.txt\"  files=1", state)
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
	// The second node lets go at once of what the first no longer lists,
	// unless prepare gives it a drop delay.
	start := func(t *testing.T, prepare func(first, second *harness.Node)) (first, second *harness.Node, cid string) {
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		edubaDropDelay(nodes[1], 0)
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

	t.Run("a visible node tells whom it collaborates with", func(t *testing.T) {
		t.Parallel()
		first, second, _ := start(t, nil)
		firstID, secondID := first.PeerID().String(), second.PeerID().String()
		follow(t, second, first, func(*assert.CollectT, string) {})
		second.IPFS("eduba", "trust", "add", firstID)
		tells := func(list string) {
			t.Helper()
			require.EventuallyWithT(t, func(ct *assert.CollectT) {
				shown := first.RunIPFS("eduba", "show", secondID, "--enc=json").Stdout.String()
				assert.Contains(ct, shown, `"Files":[{`)
				if list == "" {
					assert.NotContains(ct, shown, "Collaborators")
				}
				assert.Contains(ct, shown, list)
			}, time.Minute, time.Second)
		}
		tells(`"Collaborators":["` + firstID + `"],"Trusted":["` + firstID + `"]`)
		assert.Contains(t, first.IPFS("eduba", "show", secondID).Stdout.String(), "collaborator="+firstID+"  trusted\n")

		second.IPFS("config", "--json", "Eduba.ShowCollaborators", "false")
		tells("")
		second.IPFS("config", "--json", "Eduba.ShowCollaborators", "true")
		second.IPFS("config", "Eduba.DropDelay", "72h")
		first.IPFS("config", "--json", "Eduba.Visible", "false")
		follow(t, second, first, func(ct *assert.CollectT, _ string) {
			assert.NotContains(ct, second.IPFS("eduba", "peer", "seen").Stdout.String(), firstID)
		})
		tells(`"Collaborators":[]`)
	})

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

	t.Run("a file that a collaborator no longer lists stays for the drop delay", func(t *testing.T) {
		t.Parallel()
		first, second, cid := start(t, func(_, second *harness.Node) { edubaDropDelay(second, time.Hour) })
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, registered, cid)
		})
		unlisted := func() string { return second.RunIPFS("eduba", "unlisted").Stdout.Trimmed() }
		assert.Empty(t, unlisted())

		// the file waits, and stays for good when it is listed again
		first.IPFS("pin", "ondemand", "rm", cid)
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, unlisted(), cid+"  from="+first.PeerID().String()+"  drop-at=")
		})
		assert.Contains(t, registered(second), cid)

		first.IPFS("pin", "ondemand", "add", "--name", "notes.txt", cid)
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Empty(ct, unlisted())
			assert.Contains(ct, registered, cid)
		})

		// unlisted for longer than the delay, it goes
		first.IPFS("pin", "ondemand", "rm", cid)
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.NotEmpty(ct, unlisted())
		})
		second.IPFS("eduba", "collab", "add", first.PeerID().String())
		assert.Contains(t, registered(second), cid)

		second.IPFS("config", "Eduba.DropDelay", "1s")
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.NotContains(ct, registered, cid)
		})
		assert.Empty(t, unlisted())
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

	t.Run("a file of a collaborator becomes the node's own when it is added here", func(t *testing.T) {
		t.Parallel()
		const delay = 5 * time.Second
		first, second, cid := start(t, func(_, second *harness.Node) { edubaDropDelay(second, delay) })
		unlisted := func() string { return second.RunIPFS("eduba", "unlisted").Stdout.Trimmed() }
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.Contains(ct, registered, cid)
		})
		first.IPFS("pin", "ondemand", "rm", cid)
		follow(t, second, first, func(ct *assert.CollectT, registered string) {
			assert.NotEmpty(ct, unlisted())
		})

		// as the UI adds a file
		require.Equal(t, cid, second.IPFSAddStr("replicated in "+t.Name()))
		second.IPFS("pin", "ondemand", "add", "--name", "own.txt", "--adopt", cid)
		assert.Empty(t, unlisted())

		time.Sleep(delay)
		second.IPFS("eduba", "collab", "add", first.PeerID().String())
		assert.Contains(t, registered(second), cid)
		assert.Contains(t, registered(second), `name="own.txt"`)
		assert.NotContains(t, registered(second), "from=")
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

	t.Run("a node that was seen stays known while it is offline", func(t *testing.T) {
		t.Parallel()
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		node, other := nodes[0], nodes[1]
		other.UpdateConfig(func(cfg *config.Config) { cfg.Eduba.Alias = "House of Tablets" })
		edubaRegister(other, "shown to others", "notes.txt")
		id := other.PeerID().String()
		seen := func() string { return node.IPFS("eduba", "peer", "seen").Stdout.Trimmed() }
		nodes.StartDaemons().Connect()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, node.RunIPFS("eduba", "show", id).Stdout.String(), "notes.txt")
		}, time.Minute, time.Second)
		nodes.StopDaemons()

		node.StartDaemon("--offline")
		defer node.StopDaemon()
		assert.Contains(t, seen(), `alias="House of Tablets"  entries=1`)
		peer, at, _ := strings.Cut(seen(), "  seen-at=")
		assert.Equal(t, id, peer)
		at, _, _ = strings.Cut(at, " ")
		seenAt, err := time.Parse(time.RFC3339, at)
		require.NoError(t, err)
		assert.WithinDuration(t, time.Now(), seenAt, 5*time.Minute, "a change renews the name")
		assert.Empty(t, node.IPFS("eduba", "peer", "ls").Stdout.Trimmed(), "it was not added")

		node.IPFS("config", "--json", "Eduba.RememberNodes", "false")
		assert.Empty(t, seen())
		node.IPFS("config", "--json", "Eduba.RememberNodes", "true")
		assert.Contains(t, seen(), id)
		node.IPFS("eduba", "peer", "rm", id)
		assert.Empty(t, seen())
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

func TestEdubaTrust(t *testing.T) {
	t.Parallel()

	// The origin adds a file. The middle node takes it by collaborating and
	// adds one itself. The last node collaborates with the middle one, and
	// the fourth looks at the last one later.
	nodes := harness.NewT(t).NewNodes(4).Init("--profile=test,eduba")
	origin, middle, last, fourth := nodes[0], nodes[1], nodes[2], nodes[3]
	passed := edubaRegister(origin, "of the origin", "origin.txt")
	own := edubaRegister(middle, "of the middle node", "middle.txt")
	nodes.StartDaemons().Connect()
	defer nodes.StopDaemons()
	originID, middleID, lastID := origin.PeerID().String(), middle.PeerID().String(), last.PeerID().String()

	registered := func(node *harness.Node) string {
		return node.RunIPFS("pin", "ondemand", "ls").Stdout.String()
	}
	// a node can be added once it has published its state
	collaborate := func(node *harness.Node, id string) {
		t.Helper()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			added := node.RunIPFS("eduba", "collab", "add", id)
			assert.Equal(ct, 0, added.ExitCode(), added.Stderr.String())
		}, 2*time.Minute, time.Second)
	}
	publishes := func(reader *harness.Node, id, entry string) {
		t.Helper()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Contains(ct, edubaPublished(reader, id), entry)
		}, time.Minute, time.Second)
	}

	collaborate(middle, originID)
	publishes(last, middleID, `"Name":"origin.txt","From":"`+originID+`"`)
	collaborate(last, middleID)
	assert.Contains(t, registered(last), own)
	assert.NotContains(t, registered(last), passed)
	assert.Empty(t, last.IPFS("eduba", "trust", "ls").Stdout.Trimmed())

	t.Run("only a collaborator can be trusted", func(t *testing.T) {
		res := last.RunIPFS("eduba", "trust", "add", originID)
		assert.NotEqual(t, 0, res.ExitCode())
		assert.Contains(t, res.Stderr.String(), "not collaborating")
	})

	t.Run("a trusted collaborator passes on what it took from others", func(t *testing.T) {
		last.IPFS("eduba", "trust", "add", middleID)
		assert.Equal(t, middleID, last.IPFS("eduba", "trust", "ls").Stdout.Trimmed())
		assert.Contains(t, registered(last), "name=\"origin.txt\"  from="+middleID+"  origin="+originID)
	})

	t.Run("what was passed on is not passed on again", func(t *testing.T) {
		// the last node has the file of the middle node first hand and the
		// file of the origin second hand, and publishes that
		publishes(fourth, lastID, `"From":"`+middleID+`","Origin":"`+originID+`"`)
		collaborate(fourth, lastID)
		fourth.IPFS("eduba", "trust", "add", lastID)
		assert.Contains(t, registered(fourth), "name=\"middle.txt\"  from="+lastID+"  origin="+middleID)
		assert.NotContains(t, registered(fourth), passed)
	})

	t.Run("taking the trust back removes what was passed on", func(t *testing.T) {
		last.IPFS("eduba", "trust", "rm", middleID)
		assert.Empty(t, last.IPFS("eduba", "trust", "ls").Stdout.Trimmed())
		assert.NotContains(t, registered(last), passed)
		assert.Contains(t, registered(last), own)
		assert.Equal(t, middleID, last.IPFS("eduba", "collab", "ls").Stdout.Trimmed())
	})

	t.Run("the trust ends with the collaboration", func(t *testing.T) {
		last.IPFS("eduba", "trust", "add", middleID)
		last.IPFS("eduba", "collab", "rm", middleID)
		assert.Empty(t, last.IPFS("eduba", "trust", "ls").Stdout.Trimmed())
		assert.Contains(t, registered(last), passed)
	})

	t.Run("a node does not take back what was taken from it", func(t *testing.T) {
		// the last node still lists the file that the middle node removes
		middle.IPFS("pin", "ondemand", "rm", own)
		collaborate(middle, lastID)
		middle.IPFS("eduba", "trust", "add", lastID)
		assert.NotContains(t, registered(middle), own)
		assert.NotContains(t, registered(middle), "from="+lastID)
	})
}

func TestEdubaInvite(t *testing.T) {
	t.Parallel()

	t.Run("a node has no code until it is given one", func(t *testing.T) {
		t.Parallel()
		node := harness.NewT(t).NewNode().Init("--profile=test,eduba").StartDaemon("--offline")
		defer node.StopDaemon()
		show := func() string { return node.IPFS("eduba", "invite", "show").Stdout.Trimmed() }

		assert.Empty(t, show())
		assert.Empty(t, node.IPFS("eduba", "invite", "welcome").Stdout.Trimmed())

		code := node.IPFS("eduba", "invite", "new").Stdout.Trimmed()
		assert.Regexp(t, `^eduba1[a-z2-7]+$`, code)
		assert.Equal(t, code, show())
		assert.NotEqual(t, code, node.IPFS("eduba", "invite", "new").Stdout.Trimmed())

		own := node.RunIPFS("eduba", "invite", "accept", code)
		assert.NotEqual(t, 0, own.ExitCode())
		assert.Contains(t, own.Stderr.String(), "cannot add itself")
		other := node.RunIPFS("eduba", "invite", "accept", node.PeerID().String())
		assert.NotEqual(t, 0, other.ExitCode())
		assert.Contains(t, other.Stderr.String(), "not an invite code")

		node.IPFS("eduba", "invite", "rm")
		assert.Empty(t, show())
	})

	// Two nodes with a file each. What prepare does to the host is there
	// before the daemons start, so it is in the first state the host
	// publishes.
	start := func(t *testing.T, prepare func(host *harness.Node)) (host, guest *harness.Node, ofGuest string) {
		nodes := harness.NewT(t).NewNodes(2).Init("--profile=test,eduba")
		edubaRegister(nodes[0], "of the host in "+t.Name(), "host.txt")
		ofGuest = edubaRegister(nodes[1], "of the guest in "+t.Name(), "guest.txt")
		prepare(nodes[0])
		nodes.StartDaemons().Connect()
		t.Cleanup(func() { nodes.StopDaemons() })
		return nodes[0], nodes[1], ofGuest
	}
	collaborators := func(node *harness.Node) string {
		return node.RunIPFS("eduba", "collab", "ls").Stdout.Trimmed()
	}

	t.Run("the host collaborates with a node that accepts the code, and only the host", func(t *testing.T) {
		t.Parallel()
		var code string
		host, guest, ofGuest := start(t, func(host *harness.Node) {
			code = host.IPFS("eduba", "invite", "new").Stdout.Trimmed()
		})
		hostID, guestID := host.PeerID().String(), guest.PeerID().String()

		// the code is good once the host has published its state
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			accepted := guest.RunIPFS("eduba", "invite", "accept", code)
			assert.Equal(ct, hostID, accepted.Stdout.Trimmed(), accepted.Stderr.String())
		}, 2*time.Minute, time.Second)
		// the guest has the host in its list and takes nothing from it
		taken := func() string { return guest.IPFS("pin", "ondemand", "ls").Stdout.String() }
		assert.Empty(t, collaborators(guest))
		assert.Equal(t, hostID, guest.IPFS("eduba", "peer", "ls").Stdout.Trimmed())
		assert.NotContains(t, taken(), "from="+hostID)

		// the daemon looks for guests every few minutes, the command at once
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			host.RunIPFS("eduba", "invite", "welcome")
			assert.Equal(ct, guestID, collaborators(host))
		}, 3*time.Minute, time.Second)
		registered := host.IPFS("pin", "ondemand", "ls").Stdout.String()
		assert.Contains(t, registered, ofGuest)
		assert.Contains(t, registered, "from="+guestID)

		// a collaboration that the host ended is not started again
		host.IPFS("eduba", "collab", "rm", guestID)
		assert.Empty(t, host.IPFS("eduba", "invite", "welcome").Stdout.Trimmed())
		assert.Empty(t, collaborators(host))

		// the guest collaborates with the host once it is told to
		guest.IPFS("eduba", "collab", "add", hostID)
		assert.Contains(t, taken(), "from="+hostID)

		// the guest keeps the code until it forgets the host
		pins := func() string { return guest.IPFS("pin", "ls", "--names").Stdout.String() }
		guest.IPFS("eduba", "collab", "rm", hostID)
		assert.Contains(t, pins(), "eduba:invite")
		guest.IPFS("eduba", "peer", "rm", hostID)
		assert.NotContains(t, pins(), "eduba:invite")
	})

	t.Run("a code works as soon as it was created", func(t *testing.T) {
		t.Parallel()
		host, guest, _ := start(t, func(*harness.Node) {})
		hostID := host.PeerID().String()
		// the host has published a state by now, without a code
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, 0, guest.RunIPFS("eduba", "show", hostID).ExitCode())
		}, 2*time.Minute, time.Second)

		code := host.IPFS("eduba", "invite", "new").Stdout.Trimmed()
		assert.Equal(t, hostID, guest.IPFS("eduba", "invite", "accept", code).Stdout.Trimmed())
	})

	t.Run("a code that was withdrawn brings no one in", func(t *testing.T) {
		t.Parallel()
		var code string
		host, guest, _ := start(t, func(host *harness.Node) {
			code = host.IPFS("eduba", "invite", "new").Stdout.Trimmed()
			host.IPFS("eduba", "invite", "rm")
		})

		// the guest reads the host's state for a while before it gives up
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			refused := guest.RunIPFS("eduba", "invite", "accept", code)
			assert.Contains(ct, refused.Stderr.String(), "not confirmed")
		}, 3*time.Minute, time.Second)
		assert.Empty(t, guest.IPFS("eduba", "peer", "ls").Stdout.Trimmed())

		assert.Empty(t, host.IPFS("eduba", "invite", "welcome").Stdout.Trimmed())
		assert.Empty(t, collaborators(host))
	})
}

func TestEdubaBrowser(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows opens the browser with a command that a script cannot stand in for")
	}

	// start runs a daemon that finds a script in place of the commands that
	// open a browser. The script notes the address it was given in a file.
	start := func(t *testing.T, env map[string]string) (*harness.Node, string) {
		dir := t.TempDir()
		opened := filepath.Join(dir, "opened")
		script := "#!/bin/sh\necho \"$1\" > \"" + opened + "\"\n"
		for _, name := range []string{"open", "xdg-open"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755))
		}
		env["PATH"] = dir + string(os.PathListSeparator) + os.Getenv("PATH")

		node := harness.NewT(t).NewNode().Init("--profile=test,eduba")
		node.StartDaemonWithReq(harness.RunRequest{
			Args:    []string{"--offline"},
			CmdOpts: []harness.CmdOpt{harness.RunWithEnv(env)},
		}, "")
		t.Cleanup(func() { node.StopDaemon() })
		return node, opened
	}

	t.Run("a daemon that was asked opens the UI", func(t *testing.T) {
		t.Parallel()
		node, opened := start(t, map[string]string{"EDUBA_BROWSER": "1"})
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			url, err := os.ReadFile(opened)
			require.NoError(ct, err)
			assert.Equal(ct, node.APIURL()+"/eduba", strings.TrimSpace(string(url)))
		}, 10*time.Second, 100*time.Millisecond)
	})

	t.Run("a daemon that was not asked opens nothing", func(t *testing.T) {
		t.Parallel()
		for _, env := range []map[string]string{{}, {"EDUBA_BROWSER": "0"}} {
			_, opened := start(t, env)
			// the daemon answers by now, which is when it would have opened the UI
			time.Sleep(time.Second)
			assert.NoFileExists(t, opened)
		}
	})
}
