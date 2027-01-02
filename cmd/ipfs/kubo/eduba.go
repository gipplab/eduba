package kubo

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"

	oldcmds "github.com/ipfs/kubo/commands"
	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/core"
	"github.com/ipfs/kubo/core/commands"
	"github.com/ipfs/kubo/core/coreapi"
	"github.com/ipfs/kubo/eduba"
)

// startEduba publishes what this node replicates and its live collections, lists
// its files for the search and follows the nodes it collaborates with.
func startEduba(cctx *oldcmds.Context, node *core.IpfsNode) error {
	api, err := coreapi.NewCoreAPI(node)
	if err != nil {
		return err
	}
	settings := func() config.Eduba {
		cfg, err := cctx.GetConfig()
		if err != nil {
			return config.Eduba{}
		}
		return cfg.Eduba
	}
	ds := node.Repo.Datastore()
	indexer, err := eduba.NewIndexer(api, node.OnDemandPinStore, ds, settings, node.IsOnline)
	if err != nil {
		return err
	}
	collaborators := eduba.NewCollaborators(api, commands.EdubaRouter(node), node.Pinning, node.OnDemandPinStore, ds, node.OnDemandPinChecker, settings)
	publisher, err := eduba.NewPublisher(api, node.OnDemandPinStore, ds, collaborators, settings)
	if err != nil {
		return err
	}
	go indexer.Run(node.Context())
	go publisher.Run(node.Context())
	go eduba.NewCollections(api, node.Blockstore, node.Pinning, node.OnDemandPinStore, ds, node.OnDemandPinChecker).Run(node.Context())
	go collaborators.Run(node.Context())
	return nil
}

// browserEnv asks the daemon to open the UI. The launcher of a download sets
// it, so a daemon that is started by hand, as a service or in a container
// opens nothing.
const browserEnv = "EDUBA_BROWSER"

// openEduba shows the UI at url in the browser of the user.
func openEduba(url string) {
	if url == "" || os.Getenv(browserEnv) != "1" {
		return
	}
	name, args := browserCommand(runtime.GOOS, url)
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		fmt.Printf("Eduba: could not open the browser: %s\n", err)
		return
	}
	go func() { _ = cmd.Wait() }()
}

// browserCommand is the command that opens url in the default browser.
func browserCommand(goos, url string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{url}
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		return "xdg-open", []string{url}
	}
}
