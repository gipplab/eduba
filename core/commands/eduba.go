package commands

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/ipfs/go-cid"
	cmds "github.com/ipfs/go-ipfs-cmds"
	cmdenv "github.com/ipfs/kubo/core/commands/cmdenv"
	"github.com/ipfs/kubo/eduba"
	"github.com/libp2p/go-libp2p/core/peer"
)

const (
	edubaNumOptionName   = "num"
	edubaPruneOptionName = "prune"

	// edubaSearchTime bounds the search for nodes, which has no natural end.
	edubaSearchTime = 30 * time.Second
)

var EdubaCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Find Eduba nodes, see what they replicate and collaborate.",
		ShortDescription: `
A node with Eduba.Visible publishes the list of its on-demand pins under its
IPNS name and pins a marker file. Other nodes find it among the providers of
that file and read the list by its peer ID.

A node that collaborates with another registers everything the other one
publishes for on-demand pinning, now and whenever the list changes.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"nodes":  edubaNodesCmd,
		"show":   edubaShowCmd,
		"peer":   edubaPeerCmd,
		"collab": edubaCollabCmd,
		"block":  edubaBlockCmd,
	},
}

type EdubaNodeOutput struct {
	ID string
}

// edubaPeerArg reads the peer ID that a command takes as its argument.
func edubaPeerArg(req *cmds.Request) (peer.ID, error) {
	id, err := peer.Decode(req.Arguments[0])
	if err != nil {
		return "", fmt.Errorf("invalid peer ID %q: %w", req.Arguments[0], err)
	}
	return id, nil
}

func emitNode(res cmds.ResponseEmitter, id peer.ID) error {
	return res.Emit(&EdubaNodeOutput{ID: id.String()})
}

var edubaNodeEncoders = cmds.EncoderMap{
	cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaNodeOutput) error {
		_, err := fmt.Fprintln(w, out.ID)
		return err
	}),
}

var edubaNodesCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Find visible Eduba nodes.",
		ShortDescription: `
Lists the peers that provide the marker file and stops after 30 seconds.
Any peer can provide that file, so a peer counts as an Eduba node only once
'ipfs eduba show' can read what it publishes.
`,
	},
	Options: []cmds.Option{
		cmds.IntOption(edubaNumOptionName, "n", "The number of nodes to find.").WithDefault(20),
	},
	Type: EdubaNodeOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		if !n.IsOnline {
			return ErrNotOnline
		}

		num, _ := req.Options[edubaNumOptionName].(int)
		if num < 1 {
			return fmt.Errorf("--%s must be at least 1", edubaNumOptionName)
		}

		ctx, cancel := context.WithTimeout(req.Context, edubaSearchTime)
		defer cancel()

		// this node may be among the providers and does not count
		found := 0
		for p := range n.Routing.FindProvidersAsync(ctx, eduba.MarkerCid, num+1) {
			if p.ID == n.Identity || found == num {
				continue
			}
			found++
			if err := emitNode(res, p.ID); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: edubaNodeEncoders,
}

type EdubaFileOutput struct {
	Cid  string
	Name string `json:",omitempty"`
	From string `json:",omitempty"`
}

type EdubaShowOutput struct {
	Name  string `json:",omitempty"`
	Files []EdubaFileOutput
}

var edubaShowCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Show what an Eduba node publishes.",
		ShortDescription: `
Resolves the IPNS name of the peer and shows the alias and the on-demand pins
it publishes there. A file that the peer took from another node names that
node.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the node."),
	},
	Type: EdubaShowOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		api, err := cmdenv.GetApi(env, req)
		if err != nil {
			return err
		}
		id, err := edubaPeerArg(req)
		if err != nil {
			return err
		}

		state, err := eduba.Read(req.Context, api, id)
		if err != nil {
			return err
		}
		out := EdubaShowOutput{Name: state.Name, Files: make([]EdubaFileOutput, 0, len(state.Files))}
		for _, file := range state.Files {
			out.Files = append(out.Files, EdubaFileOutput{Cid: file.Cid.String(), Name: file.Name, From: file.From.String()})
		}
		return res.Emit(&out)
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaShowOutput) error {
			if out.Name != "" {
				fmt.Fprintf(w, "alias=%q\n", out.Name)
			}
			for _, file := range out.Files {
				fmt.Fprint(w, file.Cid)
				if file.Name != "" {
					fmt.Fprintf(w, "  name=%q", file.Name)
				}
				if file.From != "" {
					fmt.Fprintf(w, "  from=%s", file.From)
				}
				fmt.Fprintln(w)
			}
			return nil
		}),
	},
}

func edubaCollaborators(req *cmds.Request, env cmds.Environment) (*eduba.Collaborators, error) {
	n, err := cmdenv.GetNode(env)
	if err != nil {
		return nil, err
	}
	api, err := cmdenv.GetApi(env, req)
	if err != nil {
		return nil, err
	}
	return eduba.NewCollaborators(api, n.Pinning, n.OnDemandPinStore, n.Repo.Datastore(), n.OnDemandPinChecker), nil
}

var edubaPeerCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage the nodes that stay in the list of other nodes.",
		ShortDescription: `
A node that is added stays listed until it is removed, also while it cannot
be reached. Starting a collaboration adds the node as well.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"add": edubaPeerAddCmd,
		"rm":  edubaPeerRmCmd,
		"ls":  edubaPeerLsCmd,
	},
}

// edubaPeerRun applies change to the peer given as the argument.
func edubaPeerRun(change func(*eduba.Collaborators, context.Context, peer.ID) error) cmds.Function {
	return func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		id, err := edubaPeerArg(req)
		if err != nil {
			return err
		}
		if err := change(collaborators, req.Context, id); err != nil {
			return err
		}
		return emitNode(res, id)
	}
}

// edubaPeerList emits the peers that list returns.
func edubaPeerList(list func(*eduba.Collaborators, context.Context) ([]peer.ID, error)) cmds.Function {
	return func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		ids, err := list(collaborators, req.Context)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := emitNode(res, id); err != nil {
				return err
			}
		}
		return nil
	}
}

var edubaPeerAddCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Add a node to the list of other nodes.",
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the node."),
	},
	Type:     EdubaNodeOutput{},
	Run:      edubaPeerRun((*eduba.Collaborators).Remember),
	Encoders: edubaNodeEncoders,
}

var edubaPeerRmCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Forget a node.",
		ShortDescription: `
Takes the node off the list of other nodes. A collaboration with it has to be
ended first, with 'ipfs eduba collab rm'.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the node."),
	},
	Type:     EdubaNodeOutput{},
	Run:      edubaPeerRun((*eduba.Collaborators).Forget),
	Encoders: edubaNodeEncoders,
}

var edubaPeerLsCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the nodes that were added.",
	},
	Type:     EdubaNodeOutput{},
	Run:      edubaPeerList((*eduba.Collaborators).Remembered),
	Encoders: edubaNodeEncoders,
}

var edubaCollabCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage the nodes this node collaborates with.",
		ShortDescription: `
Collaborating is a matter of trust. This node registers every file the other
node adds, now and later, without asking again, and it lets go of a file once
the other node no longer lists it. Files the other node took from third
nodes are left out.

'ipfs eduba block add' keeps a single file out.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"add": edubaCollabAddCmd,
		"rm":  edubaCollabRmCmd,
		"ls":  edubaCollabLsCmd,
	},
}

var edubaCollabAddCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Collaborate with a node.",
		ShortDescription: `
Registers what the node publishes for on-demand pinning and keeps following
its list. For a node that is a collaborator already, this brings the
registrations up to date at once.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the node."),
	},
	Type: EdubaNodeOutput{},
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

		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		id, err := edubaPeerArg(req)
		if err != nil {
			return err
		}
		if err := collaborators.Add(req.Context, id); err != nil {
			return err
		}
		return emitNode(res, id)
	},
	Encoders: edubaNodeEncoders,
}

var edubaCollabRmCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "End the collaboration with a node.",
		ShortDescription: `
Stops following the node. The files taken from it stay registered, unless
--prune removes them along with the copies this node pinned for them.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the node."),
	},
	Options: []cmds.Option{
		cmds.BoolOption(edubaPruneOptionName, "Remove the files taken from the node."),
	},
	Type: EdubaNodeOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		id, err := edubaPeerArg(req)
		if err != nil {
			return err
		}
		prune, _ := req.Options[edubaPruneOptionName].(bool)
		if err := collaborators.Remove(req.Context, id, prune); err != nil {
			return err
		}
		return emitNode(res, id)
	},
	Encoders: edubaNodeEncoders,
}

var edubaCollabLsCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the nodes this node collaborates with.",
	},
	Type:     EdubaNodeOutput{},
	Run:      edubaPeerList((*eduba.Collaborators).List),
	Encoders: edubaNodeEncoders,
}

type EdubaBlockOutput struct {
	Cid string
}

var edubaBlockEncoders = cmds.EncoderMap{
	cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaBlockOutput) error {
		_, err := fmt.Fprintln(w, out.Cid)
		return err
	}),
}

var edubaBlockCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage the files that collaborations leave out.",
		ShortDescription: `
A blocked CID is not registered when a collaborator publishes it. Registering
it by hand with 'ipfs pin ondemand add' stays possible.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"add": edubaBlockAddCmd,
		"rm":  edubaBlockRmCmd,
		"ls":  edubaBlockLsCmd,
	},
}

// edubaBlockRun applies change to every CID given as an argument.
func edubaBlockRun(change func(*eduba.Collaborators, context.Context, cid.Cid) error) cmds.Function {
	return func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		for _, arg := range req.Arguments {
			target, err := cid.Decode(arg)
			if err != nil {
				return fmt.Errorf("invalid CID %q: %w", arg, err)
			}
			if err := change(collaborators, req.Context, target); err != nil {
				return err
			}
			if err := res.Emit(&EdubaBlockOutput{Cid: target.String()}); err != nil {
				return err
			}
		}
		return nil
	}
}

var edubaBlockAddCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Block CIDs.",
		ShortDescription: `
Removes the registration of each CID, with the copy this node pinned for it,
and keeps collaborations from registering it again.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", true, true, "CID(s) to block."),
	},
	Type:     EdubaBlockOutput{},
	Run:      edubaBlockRun((*eduba.Collaborators).Block),
	Encoders: edubaBlockEncoders,
}

var edubaBlockRmCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Unblock CIDs.",
		ShortDescription: `
Lets collaborations register each CID again. That happens the next time the
collaborator's list is read, or at once with 'ipfs eduba collab add'.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", true, true, "CID(s) to unblock."),
	},
	Type:     EdubaBlockOutput{},
	Run:      edubaBlockRun((*eduba.Collaborators).Unblock),
	Encoders: edubaBlockEncoders,
}

var edubaBlockLsCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the blocked CIDs.",
	},
	Type: EdubaBlockOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		blocked, err := collaborators.Blocked(req.Context)
		if err != nil {
			return err
		}
		for _, target := range blocked {
			if err := res.Emit(&EdubaBlockOutput{Cid: target.String()}); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: edubaBlockEncoders,
}
