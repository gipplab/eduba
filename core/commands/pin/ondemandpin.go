package pin

import (
	"context"
	"fmt"
	"io"
	"time"

	pin "github.com/ipfs/boxo/pinning/pinner"
	"github.com/ipfs/go-cid"
	cmds "github.com/ipfs/go-ipfs-cmds"
	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/core"
	cmdenv "github.com/ipfs/kubo/core/commands/cmdenv"
	"github.com/ipfs/kubo/core/commands/cmdutils"
	"github.com/ipfs/kubo/ondemandpin"
	"github.com/libp2p/go-libp2p/core/peer"
	"golang.org/x/sync/errgroup"
)

const (
	onDemandLiveOptionName         = "live"
	onDemandNumProvidersOptionName = "num-providers"
	onDemandFromOptionName         = "from"
	onDemandAdoptOptionName        = "adopt"
	liveLookupParallelism          = 8
)

var onDemandPinCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage on-demand pins.",
		ShortDescription: `
Pins registered CIDs when FindProviders finds few DHT providers; unpins after
the count stays above max for a grace period. Roughly like ipfs-cluster
replication factors
(https://ipfscluster.io/documentation/guides/pinning/#replication-factors),
except each node decides on its own from the DHT. Requires
Experimental.OnDemandPinningEnabled. Set OnDemandPinning.UnpinEnabled=false
to pin without ever unpinning.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"add":   addOnDemandPinCmd,
		"rm":    rmOnDemandPinCmd,
		"ls":    listOnDemandPinCmd,
		"check": checkOnDemandPinCmd,
	},
}

type OnDemandPinOutput struct {
	Cid string `json:"Cid"`
}

var addOnDemandPinCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline:          "Register CIDs for on-demand pinning.",
		ShortDescription: `Registers CID(s) for on-demand pinning; checker pins when needed.`,
		LongDescription: `
Registers CID(s) for on-demand pinning; checker pins when needed.

Content that is on this node without a pin stays through garbage collections
until the checker has decided on it. A garbage collection that runs during
'ipfs add --pin=false' still removes blocks of the content. To be safe, add
with a pin and register with --adopt: the pin goes over to the checker, which
keeps the content for as long as it is needed.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", true, true, "CID(s) to register."),
	},
	Options: []cmds.Option{
		cmds.StringOption(pinNameOptionName, "n", "An optional name shown in listings."),
		cmds.StringOption(onDemandFromOptionName, "Peer ID of the node the CID(s) were taken from."),
		cmds.BoolOption(onDemandAdoptOptionName, "Hand the recursive pin of the CID(s) over to the checker."),
	},
	Type: OnDemandPinOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}

		cfg, err := n.Repo.Config()
		if err != nil {
			return err
		}
		if !cfg.Experimental.OnDemandPinningEnabled {
			return fmt.Errorf("on-demand pinning is not enabled; set Experimental.OnDemandPinningEnabled = true in config")
		}

		store := n.OnDemandPinStore

		name, _ := req.Options[pinNameOptionName].(string)
		if err := cmdutils.ValidatePinName(name); err != nil {
			return err
		}

		var from peer.ID
		if s, _ := req.Options[onDemandFromOptionName].(string); s != "" {
			if from, err = peer.Decode(s); err != nil {
				return fmt.Errorf("invalid peer ID %q: %w", s, err)
			}
		}

		adopt, _ := req.Options[onDemandAdoptOptionName].(bool)

		api, err := cmdenv.GetApi(env, req)
		if err != nil {
			return err
		}

		for _, arg := range req.Arguments {
			p, err := cmdutils.PathOrCidPath(arg)
			if err != nil {
				return fmt.Errorf("invalid CID or path %q: %w", arg, err)
			}

			rp, _, err := api.ResolvePath(req.Context, p)
			if err != nil {
				return fmt.Errorf("resolving %q: %w", arg, err)
			}
			c := rp.RootCid()

			if adopt {
				if err := adoptPin(req.Context, n, c); err != nil {
					return err
				}
			}
			if err := store.AddFrom(req.Context, c, name, from); err != nil {
				return err
			}

			if checker := n.OnDemandPinChecker; checker != nil {
				checker.Enqueue(c)
			}

			if err := res.Emit(&OnDemandPinOutput{
				Cid: c.String(),
			}); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *OnDemandPinOutput) error {
			fmt.Fprintf(w, "registered %s for on-demand pinning\n", out.Cid)
			return nil
		}),
	},
}

// adoptPin puts the recursive pin of c under the name of the checker, which
// decides from then on how long the node keeps the content.
func adoptPin(ctx context.Context, n *core.IpfsNode, c cid.Cid) error {
	defer n.Blockstore.PinLock(ctx).Unlock(ctx)

	pinned, err := n.Pinning.CheckIfPinnedWithType(ctx, pin.Recursive, true, c)
	if err != nil {
		return err
	}
	if !pinned[0].Pinned() {
		return fmt.Errorf("%s has no recursive pin to adopt", c)
	}
	if pinned[0].Name == ondemandpin.OnDemandPinName {
		return nil
	}

	root, err := n.DAG.Get(ctx, c)
	if err != nil {
		return err
	}
	if err := n.Pinning.Pin(ctx, root, true, ondemandpin.OnDemandPinName); err != nil {
		return err
	}
	return n.Pinning.Flush(ctx)
}

var rmOnDemandPinCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Remove CIDs from on-demand pinning.",
		ShortDescription: `
Removes CID(s) from the registry. Checker-pinned content is unpinned.

Works when on-demand pinning is disabled, to clear old registrations.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", true, true, "CID(s) to remove."),
	},
	Type: OnDemandPinOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}

		store := n.OnDemandPinStore

		api, err := cmdenv.GetApi(env, req)
		if err != nil {
			return err
		}

		for _, arg := range req.Arguments {
			p, err := cmdutils.PathOrCidPath(arg)
			if err != nil {
				return fmt.Errorf("invalid CID or path %q: %w", arg, err)
			}

			rp, _, err := api.ResolvePath(req.Context, p)
			if err != nil {
				return fmt.Errorf("resolving %q: %w", arg, err)
			}
			c := rp.RootCid()

			// Check the store first so an unregistered CID errors before any pin is touched.
			if _, err := store.Get(req.Context, c); err != nil {
				return err
			}

			// Only remove pins carrying the Kubo-internal kubo:on-demand name; user pins on the same CID are kept.
			hasOnDemandPin, err := ondemandpin.PinHasName(req.Context, n.Pinning, c, ondemandpin.OnDemandPinName)
			if err != nil {
				return fmt.Errorf("checking pin state for %s: %w", c, err)
			}
			if hasOnDemandPin {
				if err := api.Pin().Rm(req.Context, rp); err != nil {
					return fmt.Errorf("unpinning %s: %w", c, err)
				}
			}

			if err := store.Remove(req.Context, c); err != nil {
				return err
			}

			if err := res.Emit(&OnDemandPinOutput{
				Cid: c.String(),
			}); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *OnDemandPinOutput) error {
			fmt.Fprintf(w, "removed %s from on-demand pinning\n", out.Cid)
			return nil
		}),
	},
}

var checkOnDemandPinCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Check registered CIDs now.",
		ShortDescription: `
Has the checker look at the CID(s) right away, where it would wait until
their next check is due. As with every check it counts the providers, keeps
the count and pins the content or starts to release it. The command returns
before the check is done: 'ipfs pin ondemand ls' shows its result.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", true, true, "CID(s) to check."),
	},
	Type: OnDemandPinOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		checker := n.OnDemandPinChecker
		if checker == nil {
			return fmt.Errorf("the checker is not running; it needs a daemon with Experimental.OnDemandPinningEnabled = true in config")
		}
		api, err := cmdenv.GetApi(env, req)
		if err != nil {
			return err
		}

		for _, arg := range req.Arguments {
			p, err := cmdutils.PathOrCidPath(arg)
			if err != nil {
				return fmt.Errorf("invalid CID or path %q: %w", arg, err)
			}
			rp, _, err := api.ResolvePath(req.Context, p)
			if err != nil {
				return fmt.Errorf("resolving %q: %w", arg, err)
			}
			c := rp.RootCid()

			if _, err := n.OnDemandPinStore.Get(req.Context, c); err != nil {
				return err
			}
			checker.Enqueue(c)

			if err := res.Emit(&OnDemandPinOutput{Cid: c.String()}); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *OnDemandPinOutput) error {
			fmt.Fprintf(w, "checking %s\n", out.Cid)
			return nil
		}),
	},
}

type OnDemandLsOutput struct {
	Cid               string `json:"Cid"`
	Name              string `json:"Name,omitempty"`
	From              string `json:"From,omitempty"`
	Origin            string `json:"Origin,omitempty"`
	HasOnDemandPin    bool   `json:"HasOnDemandPin"`
	Providers         *int   `json:"Providers,omitempty"` // live lookup only
	ProvidersUnknown  bool   `json:"ProvidersUnknown,omitempty"`
	LastProviderCount *int   `json:"LastProviderCount,omitempty"`
	LastCheckedAt     string `json:"LastCheckedAt,omitempty"`
	LastResult        string `json:"LastResult,omitempty"`
	LastAboveTarget   string `json:"LastAboveTarget,omitempty"`
	UnpinAt           string `json:"UnpinAt,omitempty"`
	FailureCount      int    `json:"FailureCount,omitempty"`
	NextCheckAt       string `json:"NextCheckAt,omitempty"`
	CreatedAt         string `json:"CreatedAt"`
}

var listOnDemandPinCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List on-demand pins.",
		ShortDescription: `
Lists registered CIDs with last check result, provider count, and unpin time.
Use --live for a fresh DHT provider count (requires content routing).
With --num-providers a live count ends once it has found that many, which
is quicker for content that has many providers.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", false, true, "Optional CID(s) to filter."),
	},
	Options: []cmds.Option{
		cmds.BoolOption(onDemandLiveOptionName, "l", "Perform live provider lookup."),
		cmds.IntOption(onDemandNumProvidersOptionName, "n", "With --live, the number of providers to stop at."),
	},
	Type: OnDemandLsOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}

		store := n.OnDemandPinStore

		live, _ := req.Options[onDemandLiveOptionName].(bool)
		limit, limited := req.Options[onDemandNumProvidersOptionName].(int)
		if limited && !live {
			return fmt.Errorf("--num-providers requires --live")
		}
		if limited && limit < 1 {
			return fmt.Errorf("--num-providers must be positive")
		}

		var replicationMin int
		if live {
			if !n.IsOnline || n.Routing == nil {
				return fmt.Errorf("--live requires content routing; none is available")
			}
			cfg, err := n.Repo.Config()
			if err != nil {
				return err
			}
			if err := config.ValidateOnDemandPinningRouting(cfg.Routing.Type.WithDefault(config.DefaultRoutingType)); err != nil {
				return err
			}
			replicationMin = int(cfg.OnDemandPinning.ReplicationTargetMin.WithDefault(config.DefaultOnDemandPinReplicationTargetMin))
		}

		var records []ondemandpin.Record
		if len(req.Arguments) > 0 {
			api, err := cmdenv.GetApi(env, req)
			if err != nil {
				return err
			}
			for _, arg := range req.Arguments {
				p, err := cmdutils.PathOrCidPath(arg)
				if err != nil {
					return fmt.Errorf("invalid CID or path %q: %w", arg, err)
				}
				rp, _, err := api.ResolvePath(req.Context, p)
				if err != nil {
					return fmt.Errorf("resolving %q: %w", arg, err)
				}
				rec, err := store.Get(req.Context, rp.RootCid())
				if err != nil {
					return err
				}
				records = append(records, *rec)
			}
		} else {
			records, err = store.List(req.Context)
			if err != nil {
				return err
			}
		}

		type liveResult struct {
			count int
			ok    bool
		}
		liveResults := make([]liveResult, len(records))
		if live && len(records) > 0 {
			g, gctx := errgroup.WithContext(req.Context)
			g.SetLimit(liveLookupParallelism)
			for i := range records {
				c := records[i].Cid
				g.Go(func() error {
					lookupCtx, cancel := context.WithTimeout(gctx, ondemandpin.CheckTimeout)
					defer cancel()
					var found liveResult
					if limited {
						// the lookup is cancelled at the limit, which is no failure
						found.count, found.ok = ondemandpin.CountProviders(lookupCtx, n.Routing, n.Identity, c, min(replicationMin, limit), limit-1, true)
					} else {
						found.count, found.ok = ondemandpin.CountProvidersLive(lookupCtx, n.Routing, n.Identity, c, replicationMin)
					}
					liveResults[i] = found
					return nil
				})
			}
			if err := g.Wait(); err != nil {
				return err
			}
		}

		held, err := ondemandpin.PinsNamed(req.Context, n.Pinning, ondemandpin.OnDemandPinName)
		if err != nil {
			return fmt.Errorf("listing on-demand pins: %w", err)
		}

		for i, rec := range records {
			out := OnDemandLsOutput{
				Cid:            rec.Cid.String(),
				Name:           rec.Name,
				From:           rec.From.String(),
				Origin:         rec.Origin.String(),
				HasOnDemandPin: held.Has(rec.Cid),
				LastResult:     rec.LastResult,
				FailureCount:   rec.FailureCount,
				CreatedAt:      rec.CreatedAt.Format(time.RFC3339),
			}
			if !rec.LastCheckedAt.IsZero() {
				out.LastCheckedAt = rec.LastCheckedAt.Format(time.RFC3339)
			}
			if rec.LastResult != "" || !rec.LastCheckedAt.IsZero() {
				count := rec.LastProviderCount
				out.LastProviderCount = &count
			}
			if !rec.LastAboveTarget.IsZero() {
				out.LastAboveTarget = rec.LastAboveTarget.Format(time.RFC3339)
			}
			if !rec.UnpinAt.IsZero() {
				out.UnpinAt = rec.UnpinAt.Format(time.RFC3339)
			}
			if !rec.NextCheckAt.IsZero() {
				out.NextCheckAt = rec.NextCheckAt.Format(time.RFC3339)
			}
			if live {
				if liveResults[i].ok {
					count := liveResults[i].count
					out.Providers = &count
				} else {
					out.ProvidersUnknown = true
				}
			}

			if err := res.Emit(&out); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *OnDemandLsOutput) error {
			pinState := "not-pinned"
			if out.HasOnDemandPin {
				pinState = "pinned"
			}
			fmt.Fprintf(w, "%s  %s", out.Cid, pinState)
			if out.Name != "" {
				fmt.Fprintf(w, "  name=%q", out.Name)
			}
			if out.From != "" {
				fmt.Fprintf(w, "  from=%s", out.From)
			}
			if out.Origin != "" {
				fmt.Fprintf(w, "  origin=%s", out.Origin)
			}
			if out.Providers != nil {
				fmt.Fprintf(w, "  providers=%d", *out.Providers)
			} else if out.ProvidersUnknown {
				fmt.Fprintf(w, "  providers=unknown")
			} else if out.LastProviderCount != nil {
				fmt.Fprintf(w, "  last-providers=%d", *out.LastProviderCount)
			}
			if out.LastResult != "" {
				fmt.Fprintf(w, "  result=%s", out.LastResult)
			}
			if out.LastCheckedAt != "" {
				fmt.Fprintf(w, "  checked=%s", out.LastCheckedAt)
			}
			if out.UnpinAt != "" {
				fmt.Fprintf(w, "  unpin-at=%s", out.UnpinAt)
			}
			if out.NextCheckAt != "" {
				fmt.Fprintf(w, "  next-check=%s", out.NextCheckAt)
			}
			if out.FailureCount > 0 {
				fmt.Fprintf(w, "  failures=%d", out.FailureCount)
			}
			fmt.Fprintf(w, "  created=%s", out.CreatedAt)
			fmt.Fprintln(w)
			return nil
		}),
	},
}
