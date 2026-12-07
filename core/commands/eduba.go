package commands

import (
	"context"
	"fmt"
	"io"
	"time"

	cmds "github.com/ipfs/go-ipfs-cmds"
	cmdenv "github.com/ipfs/kubo/core/commands/cmdenv"
	"github.com/ipfs/kubo/eduba"
	"github.com/libp2p/go-libp2p/core/peer"
)

const (
	edubaNumOptionName = "num"

	// edubaSearchTime bounds the search for nodes, which has no natural end.
	edubaSearchTime = 30 * time.Second
)

var EdubaCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Find Eduba nodes and see what they replicate.",
		ShortDescription: `
A node with Eduba.Visible publishes the list of its on-demand pins under its
IPNS name and pins a marker file. Other nodes find it among the providers of
that file and read the list by its peer ID.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"nodes": edubaNodesCmd,
		"show":  edubaShowCmd,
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
