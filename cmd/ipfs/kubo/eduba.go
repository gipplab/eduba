package kubo

import (
	oldcmds "github.com/ipfs/kubo/commands"
	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/core"
	"github.com/ipfs/kubo/core/coreapi"
	"github.com/ipfs/kubo/eduba"
)

// startEduba publishes what this node replicates and follows the nodes it
// collaborates with.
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
	go eduba.NewPublisher(api, node.OnDemandPinStore, ds, settings).Run(node.Context())
	go eduba.NewCollaborators(api, node.Pinning, node.OnDemandPinStore, ds, node.OnDemandPinChecker, settings).Run(node.Context())
	return nil
}
