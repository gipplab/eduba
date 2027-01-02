package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ipfs/boxo/ipns"
	"github.com/ipfs/boxo/path"
	offlineroute "github.com/ipfs/boxo/routing/offline"
	"github.com/ipfs/go-cid"
	cmds "github.com/ipfs/go-ipfs-cmds"
	"github.com/ipfs/kubo/config"
	"github.com/ipfs/kubo/core"
	cmdenv "github.com/ipfs/kubo/core/commands/cmdenv"
	"github.com/ipfs/kubo/core/commands/cmdutils"
	"github.com/ipfs/kubo/eduba"
	irouting "github.com/ipfs/kubo/routing"
	ddht "github.com/libp2p/go-libp2p-kad-dht/dual"
	routinghelpers "github.com/libp2p/go-libp2p-routing-helpers"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/routing"
)

const (
	edubaNumOptionName      = "num"
	edubaPruneOptionName    = "prune"
	edubaNameOptionName     = "name"
	edubaToOptionName       = "to"
	edubaKeyOptionName      = "key"
	edubaReplaceOptionName  = "replace"
	edubaCachedOptionName   = "cached"
	edubaTitleOptionName    = "title"
	edubaKeywordsOptionName = "keywords"
	edubaSourceOptionName   = "source"
	edubaLicenseOptionName  = "license"

	// edubaSearchTime bounds the search for nodes, which has no natural end.
	edubaSearchTime = 30 * time.Second

	edubaMaxKeySize = 1024
)

var errOnDemandPinningDisabled = errors.New("on-demand pinning is not enabled; set Experimental.OnDemandPinningEnabled = true in config")

var EdubaCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Find Eduba nodes, see what they replicate and collaborate.",
		ShortDescription: `
A node with Eduba.Visible publishes the list of its on-demand pins under its
IPNS name and pins a marker file. Other nodes find it among the providers of
that file and read the list by its peer ID.

A node that collaborates with another registers everything the other one
publishes for on-demand pinning, now and whenever the list changes. With an
invite code a node collaborates with everyone who accepts it.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"nodes":    edubaNodesCmd,
		"show":     edubaShowCmd,
		"index":    edubaIndexCmd,
		"metadata": edubaMetadataCmd,
		"take":     edubaTakeCmd,
		"live":     edubaLiveCmd,
		"ai":       edubaAICmd,
		"peer":     edubaPeerCmd,
		"collab":   edubaCollabCmd,
		"unlisted": edubaUnlistedCmd,
		"trust":    edubaTrustCmd,
		"invite":   edubaInviteCmd,
		"block":    edubaBlockCmd,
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
	Cid    string
	Name   string `json:",omitempty"`
	From   string `json:",omitempty"`
	Origin string `json:",omitempty"`
	Count  int    `json:",omitempty"`
	Live   string `json:",omitempty"` // the IPNS name, if it is a live collection
}

type EdubaShowOutput struct {
	Name          string `json:",omitempty"`
	Files         []EdubaFileOutput
	Index         string   `json:",omitempty"`
	Collaborators []string `json:",omitzero"` // none if the node does not tell
	Trusted       []string `json:",omitempty"`
	SeenAt        string   // when the node last renewed its name
}

func edubaShowOutput(state eduba.State) EdubaShowOutput {
	out := EdubaShowOutput{
		Name:          state.Name,
		Files:         make([]EdubaFileOutput, 0, len(state.Files)),
		Collaborators: idStrings(state.Collaborators),
		Trusted:       idStrings(state.Trusted),
		SeenAt:        state.Renewed.Format(time.RFC3339),
	}
	for _, file := range state.Files {
		shown := EdubaFileOutput{
			Cid:    file.Cid.String(),
			Name:   file.Name,
			From:   file.From.String(),
			Origin: file.Origin.String(),
			Count:  file.Count,
		}
		if file.Live != (ipns.Name{}) {
			shown.Live = file.Live.String()
		}
		out.Files = append(out.Files, shown)
	}
	if state.Index.Defined() {
		out.Index = state.Index.String()
	}
	return out
}

// idStrings keeps the difference between no list and an empty one.
func idStrings(ids []peer.ID) []string {
	if ids == nil {
		return nil
	}
	texts := make([]string, 0, len(ids))
	for _, id := range ids {
		texts = append(texts, id.String())
	}
	return texts
}

var edubaShowCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Show what an Eduba node publishes.",
		ShortDescription: `
Resolves the IPNS name of the peer and shows the alias and the on-demand pins
it publishes there. A file that the peer took from another node names that
node, and the node that one had it from if it passed the file on. The number
of files is there once the peer has read the folders. The visible nodes that
the peer collaborates with come first, if it tells.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the node."),
	},
	Type: EdubaShowOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		id, err := edubaPeerArg(req)
		if err != nil {
			return err
		}
		state, err := collaborators.Show(req.Context, id)
		if err != nil {
			return err
		}
		out := edubaShowOutput(state)
		return res.Emit(&out)
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaShowOutput) error {
			if out.Name != "" {
				fmt.Fprintf(w, "alias=%q\n", out.Name)
			}
			for _, id := range out.Collaborators {
				fmt.Fprintf(w, "collaborator=%s", id)
				if slices.Contains(out.Trusted, id) {
					fmt.Fprint(w, "  trusted")
				}
				fmt.Fprintln(w)
			}
			for _, file := range out.Files {
				fmt.Fprint(w, file.Cid)
				if file.Name != "" {
					fmt.Fprintf(w, "  name=%q", file.Name)
				}
				if file.From != "" {
					fmt.Fprintf(w, "  from=%s", file.From)
				}
				if file.Origin != "" {
					fmt.Fprintf(w, "  origin=%s", file.Origin)
				}
				if file.Count > 0 {
					fmt.Fprintf(w, "  files=%d", file.Count)
				}
				if file.Live != "" {
					fmt.Fprintf(w, "  live=%s", file.Live)
				}
				fmt.Fprintln(w)
			}
			return nil
		}),
	},
}

type EdubaIndexedFileOutput struct {
	Cid  string
	Path string `json:",omitempty"`
	eduba.Description
}

type EdubaIndexOutput struct {
	Files    []EdubaIndexedFileOutput
	Metadata eduba.Metadata `json:",omitempty"`
}

var edubaIndexCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the single files of an Eduba node.",
		ShortDescription: `
Lists every file that the peer added itself, also the ones inside folders, so
that they can be searched by name. A file that an AI described has a title and
keywords as well, and may have a source and license, see
'ipfs eduba ai --help'.

What the user of the peer said about files and folders comes last, see
'ipfs eduba metadata --help'.

Without a peer ID this lists the files of this node. Nothing is listed for a
peer that has Eduba.Search switched off. Of a peer that is out of reach this
lists what this node mirrored, if it has files from there.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", false, false, "Peer ID of the node. Default: this node."),
	},
	Options: []cmds.Option{
		cmds.BoolOption(edubaCachedOptionName, "Do not ask the node if that was done in the last 5 minutes."),
	},
	Type: EdubaIndexOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		api, err := cmdenv.GetApi(env, req)
		if err != nil {
			return err
		}
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}

		var index eduba.Index
		if len(req.Arguments) == 0 {
			index, err = eduba.OwnIndex(req.Context, api, n.OnDemandPinStore, n.Repo.Datastore())
		} else {
			var id peer.ID
			if id, err = edubaPeerArg(req); err != nil {
				return err
			}
			cached, _ := req.Options[edubaCachedOptionName].(bool)
			index, err = collaborators.Index(req.Context, id, cached)
		}
		if err != nil {
			return err
		}

		out := EdubaIndexOutput{
			Files:    make([]EdubaIndexedFileOutput, 0, len(index.Files)),
			Metadata: index.Metadata,
		}
		for _, file := range index.Files {
			out.Files = append(out.Files, EdubaIndexedFileOutput{
				Cid:         file.Cid.String(),
				Path:        file.Path,
				Description: file.Description,
			})
		}
		return res.Emit(&out)
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaIndexOutput) error {
			for _, file := range out.Files {
				fmt.Fprintf(w, "%s  path=%q", file.Cid, file.Path)
				printDescription(w, file.Description)
				fmt.Fprintln(w)
			}
			printMetadata(w, "", out.Metadata)
			return nil
		}),
	},
}

func printDescription(w io.Writer, said eduba.Description) {
	if said.Title != "" {
		fmt.Fprintf(w, "  title=%q", said.Title)
	}
	if len(said.Keywords) > 0 {
		fmt.Fprintf(w, "  keywords=%q", strings.Join(said.Keywords, ", "))
	}
	if said.Source != "" {
		fmt.Fprintf(w, "  source=%q", said.Source)
	}
	if said.License != "" {
		fmt.Fprintf(w, "  license=%q", said.License)
	}
}

// printMetadata writes note after every CID.
func printMetadata(w io.Writer, note string, metadata eduba.Metadata) {
	byString := func(a, b cid.Cid) int { return strings.Compare(a.String(), b.String()) }
	for _, c := range slices.SortedFunc(maps.Keys(metadata), byString) {
		fmt.Fprint(w, c, note)
		printDescription(w, metadata[c])
		fmt.Fprintln(w)
	}
}

var edubaMetadataCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Give files and folders a title, keywords, source and license.",
		ShortDescription: `
Any file or folder can have them, also one that only other nodes have. They
take the place of what an AI said about a file of this node, and of what came
with a file from another node.

A visible node publishes them in its index, so that others find the file by
them. Eduba.Search = false in the config keeps them on this node.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"set": edubaMetadataSetCmd,
		"rm":  edubaMetadataRmCmd,
		"ls":  edubaMetadataLsCmd,
	},
}

var edubaMetadataSetCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Set the metadata of a CID.",
		ShortDescription: `
Changes only what is given, and an empty value clears it:

  $ ipfs eduba metadata set --title "Harvest" --keywords "wheat,climate" <cid>

What is still missing when an AI describes the file comes from the AI.
'ipfs eduba metadata rm' goes back to everything that the AI said, or the node
that the file came from.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", true, false, "CID of the file or folder."),
	},
	Options: []cmds.Option{
		cmds.StringOption(edubaTitleOptionName, "What it is, in a few words."),
		cmds.DelimitedStringsOption(",", edubaKeywordsOptionName, "Words to find it by, separated by commas."),
		cmds.StringOption(edubaSourceOptionName, "Where it comes from, such as a link or a DOI."),
		cmds.StringOption(edubaLicenseOptionName, "What others may do with it, such as \"CC BY 4.0\"."),
	},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		target, err := cmdutils.CidFromArg(req.Arguments[0])
		if err != nil {
			return err
		}
		said, err := eduba.CurrentMetadata(req.Context, n.OnDemandPinStore, n.Repo.Datastore(), target)
		if err != nil {
			return err
		}
		given := false
		for option, field := range map[string]*string{
			edubaTitleOptionName:   &said.Title,
			edubaSourceOptionName:  &said.Source,
			edubaLicenseOptionName: &said.License,
		} {
			if value, ok := req.Options[option].(string); ok {
				*field, given = value, true
			}
		}
		if keywords, ok := req.Options[edubaKeywordsOptionName].([]string); ok {
			said.Keywords, given = keywords, true
		}
		if !given {
			return errors.New("give a title, keywords, a source or a license")
		}
		return eduba.SetMetadata(req.Context, n.OnDemandPinStore, n.Repo.Datastore(), target, said)
	},
}

var edubaMetadataRmCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Remove the metadata of CIDs.",
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", true, true, "CID(s) of the files or folders."),
	},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		for _, arg := range req.Arguments {
			target, err := cmdutils.CidFromArg(arg)
			if err != nil {
				return err
			}
			if err := eduba.RemoveMetadata(req.Context, n.Repo.Datastore(), target); err != nil {
				return err
			}
		}
		return nil
	},
}

type EdubaMetadataOutput struct {
	Metadata eduba.Metadata
	Mirrored eduba.Metadata `json:",omitempty"`
}

var edubaMetadataLsCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the metadata of this node.",
		ShortDescription: `
Lists what was set on this node, and marks as mirrored what came with files
and folders from other nodes.
`,
	},
	Type: EdubaMetadataOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		own, mirrored, err := eduba.ReadMetadata(req.Context, n.OnDemandPinStore, n.Repo.Datastore())
		if err != nil {
			return err
		}
		return res.Emit(&EdubaMetadataOutput{Metadata: own, Mirrored: mirrored})
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaMetadataOutput) error {
			printMetadata(w, "", out.Metadata)
			printMetadata(w, "  mirrored", out.Mirrored)
			return nil
		}),
	},
}

var edubaTakeCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Add files and folders of another node to this one.",
		ShortDescription: `
Registers them for on-demand pinning, as 'ipfs pin ondemand add --from' does.
Each goes by the title that it has on the other node, or else by its name.

What is said about it there comes along, also about the files in a folder that
the other node added itself. It stays here if that node goes away, unless
Eduba.Search is switched off.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the node that has them."),
		cmds.StringArg("cid", true, true, "CID(s) of the files or folders."),
	},
	Options: []cmds.Option{
		cmds.StringOption(edubaNameOptionName, "What to call them if the node is out of reach."),
	},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		name, _ := req.Options[edubaNameOptionName].(string)
		if err := cmdutils.ValidatePinName(name); err != nil {
			return err
		}
		collaborators, err := edubaReplicating(req, env)
		if err != nil {
			return err
		}
		id, err := edubaPeerArg(req)
		if err != nil {
			return err
		}
		for _, arg := range req.Arguments[1:] {
			target, err := cmdutils.CidFromArg(arg)
			if err != nil {
				return err
			}
			if err := collaborators.Take(req.Context, id, target, name); err != nil {
				return err
			}
		}
		return nil
	},
}

type EdubaLiveOutput struct {
	Name      string // the IPNS name
	Key       string // the name of its key in the keystore
	Cid       string
	Changed   string
	Archived  bool   // the current version stays when the next one replaces it
	Published bool   // the name leads to the current version
	From      string `json:",omitempty"` // the source of its entry, if it belongs to another node
}

func emitLive(res cmds.ResponseEmitter, live eduba.Collection) error {
	var from string
	if live.Record != nil {
		from = live.Name.Peer().String()
	}
	return res.Emit(&EdubaLiveOutput{
		Name:      live.Name.String(),
		Key:       live.Key,
		Cid:       live.Cid.String(),
		Changed:   live.Changed.Format(time.RFC3339),
		Archived:  live.Archived,
		Published: live.Published == live.Cid,
		From:      from,
	})
}

var edubaLiveEncoders = cmds.EncoderMap{
	cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaLiveOutput) error {
		fmt.Fprintf(w, "%s  %s  changed=%s", out.Name, out.Cid, out.Changed)
		if out.From != "" {
			fmt.Fprint(w, "  followed")
		} else {
			fmt.Fprintf(w, "  key=%s", out.Key)
		}
		if out.Archived {
			fmt.Fprint(w, "  archived")
		}
		if !out.Published {
			fmt.Fprint(w, "  publishing")
		}
		_, err := fmt.Fprintln(w)
		return err
	}),
}

func edubaCollections(req *cmds.Request, env cmds.Environment) (*eduba.Collections, error) {
	n, err := cmdenv.GetNode(env)
	if err != nil {
		return nil, err
	}
	cfg, err := n.Repo.Config()
	if err != nil {
		return nil, err
	}
	if !cfg.Experimental.OnDemandPinningEnabled {
		return nil, errOnDemandPinningDisabled
	}
	layout, err := cfg.Import.MFSRootOptions()
	if err != nil {
		return nil, err
	}
	api, err := cmdenv.GetApi(env, req)
	if err != nil {
		return nil, err
	}
	return eduba.NewCollections(api, n.Blockstore, n.Pinning, n.OnDemandPinStore, n.Repo.Datastore(), n.OnDemandPinChecker, layout...), nil
}

// edubaLiveRun runs a command on the collection that its first argument names, with
// what open returns.
func edubaLiveRun[T any](open func(*cmds.Request, cmds.Environment) (T, error), run func(*cmds.Request, T, ipns.Name) (eduba.Collection, error)) cmds.Function {
	return func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		opened, err := open(req, env)
		if err != nil {
			return err
		}
		name, err := ipns.NameFromString(req.Arguments[0])
		if err != nil {
			return fmt.Errorf("invalid name %q: %w", req.Arguments[0], err)
		}
		live, err := run(req, opened, name)
		if err != nil {
			return err
		}
		return emitLive(res, live)
	}
}

var edubaLiveNameArg = cmds.StringArg("name", true, false, "IPNS name of the collection.")

var edubaLiveCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage live collections, which are folders that can change.",
		ShortDescription: `
A folder never changes under its CID, which makes it an archive. A live
collection also has an IPNS name, which always leads to its current version:

  $ ipfs eduba live add <cid>
  $ ipfs add -Q -w --pin=false paper.pdf
  $ ipfs eduba live put <name> <cid of the folder around paper.pdf>

Every version is registered for on-demand pinning in place of the one before.
Nodes that collaborate with this one take the new version, and let go of the
old one after their Eduba.DropDelay.

Only this node can change the collection, since it has the key of the name.
Back it up with 'ipfs key export'. 'ipfs eduba live add --key' takes it after
'ipfs key import', also on another node, once the collection has ended here.

Any other node can follow the collection, and replicates what it becomes:

  $ ipfs eduba live follow <name>
`,
	},
	Subcommands: map[string]*cmds.Command{
		"add":      edubaLiveAddCmd,
		"rm":       edubaLiveRmCmd,
		"ls":       edubaLiveLsCmd,
		"put":      edubaLivePutCmd,
		"drop":     edubaLiveDropCmd,
		"archive":  edubaLiveArchiveCmd,
		"follow":   edubaLiveFollowCmd,
		"unfollow": edubaLiveUnfollowCmd,
	},
}

var edubaLiveAddCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Make a folder a live collection.",
		ShortDescription: `
Gives the folder an IPNS name, which the daemon publishes within seconds, also
on a node that is not visible. The folder is registered for on-demand pinning.
One that is registered already stays as an archive when the collection
changes, unless --replace is given.

With --key the name is the one of a key that this node has already. That
brings a collection back from a backup, or to another node. Two nodes with the
same key undo the changes of each other.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("cid", true, false, "CID of the folder."),
	},
	Options: []cmds.Option{
		cmds.StringOption(edubaNameOptionName, "What to call it if it is not registered yet."),
		cmds.StringOption(edubaKeyOptionName, "Name of the key to use, instead of a new one."),
		cmds.BoolOption(edubaReplaceOptionName, "Keep no archive of the folder."),
	},
	Type: EdubaLiveOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		title, _ := req.Options[edubaNameOptionName].(string)
		if err := cmdutils.ValidatePinName(title); err != nil {
			return err
		}
		collections, err := edubaCollections(req, env)
		if err != nil {
			return err
		}
		folder, err := cmdutils.CidFromArg(req.Arguments[0])
		if err != nil {
			return err
		}
		key, _ := req.Options[edubaKeyOptionName].(string)
		replace, _ := req.Options[edubaReplaceOptionName].(bool)
		live, err := collections.Add(req.Context, folder, title, key, replace)
		if err != nil {
			return err
		}
		return emitLive(res, live)
	},
	Encoders: edubaLiveEncoders,
}

var edubaLiveRmCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "End a live collection and keep its current version.",
		ShortDescription: `
The folder stays registered and no longer changes. This deletes the key of the
name, which cannot be undone. The name leads to the version that was published
last for up to 48 hours more.
`,
	},
	Arguments: []cmds.Argument{edubaLiveNameArg},
	Type:      EdubaLiveOutput{},
	Run: edubaLiveRun(edubaCollections, func(req *cmds.Request, collections *eduba.Collections, name ipns.Name) (eduba.Collection, error) {
		return collections.Remove(req.Context, name)
	}),
	Encoders: edubaLiveEncoders,
}

var edubaLiveLsCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the live collections that this node has or follows.",
		ShortDescription: `
Shows the IPNS name, the current version, when it changed and what the key of
the name is called, the collection that changed last first.
`,
	},
	Type: EdubaLiveOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collections, err := edubaCollections(req, env)
		if err != nil {
			return err
		}
		listed, err := collections.List(req.Context)
		if err != nil {
			return err
		}
		for _, live := range listed {
			if err := emitLive(res, live); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: edubaLiveEncoders,
}

var edubaLivePutCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Copy files and folders into a live collection.",
		ShortDescription: `
Each goes by the last part of its path and replaces what has the same name in
the collection. Of a folder that is given by its CID alone, everything that is
in it is copied:

  $ ipfs eduba live put <name> /ipfs/<cid>/2026/paper.pdf
  $ ipfs eduba live put <name> /ipfs/<cid> --to 2026
`,
	},
	Arguments: []cmds.Argument{
		edubaLiveNameArg,
		cmds.StringArg("path", true, true, "Path(s) of what to copy."),
	},
	Options: []cmds.Option{
		cmds.StringOption(edubaToOptionName, "The folder in the collection to copy into."),
	},
	Type: EdubaLiveOutput{},
	Run: edubaLiveRun(edubaCollections, func(req *cmds.Request, collections *eduba.Collections, name ipns.Name) (eduba.Collection, error) {
		to, _ := req.Options[edubaToOptionName].(string)
		sources := make([]path.Path, 0, len(req.Arguments)-1)
		for _, arg := range req.Arguments[1:] {
			source, err := cmdutils.PathOrCidPath(arg)
			if err != nil {
				return eduba.Collection{}, err
			}
			sources = append(sources, source)
		}
		return collections.Put(req.Context, name, to, sources)
	}),
	Encoders: edubaLiveEncoders,
}

var edubaLiveDropCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Remove files and folders from a live collection.",
		ShortDescription: `
They are gone from the next version on. Whoever has an earlier version can
keep it.
`,
	},
	Arguments: []cmds.Argument{
		edubaLiveNameArg,
		cmds.StringArg("file", true, true, "Path(s) in the collection, such as 2026/paper.pdf."),
	},
	Type: EdubaLiveOutput{},
	Run: edubaLiveRun(edubaCollections, func(req *cmds.Request, collections *eduba.Collections, name ipns.Name) (eduba.Collection, error) {
		return collections.Drop(req.Context, name, req.Arguments[1:])
	}),
	Encoders: edubaLiveEncoders,
}

var edubaLiveArchiveCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Keep the current version of a live collection.",
		ShortDescription: `
It stays registered under its CID when the collection changes, for example
because a paper cites it.
`,
	},
	Arguments: []cmds.Argument{edubaLiveNameArg},
	Type:      EdubaLiveOutput{},
	Run: edubaLiveRun(edubaCollections, func(req *cmds.Request, collections *eduba.Collections, name ipns.Name) (eduba.Collection, error) {
		return collections.Archive(req.Context, name)
	}),
	Encoders: edubaLiveEncoders,
}

var edubaLiveFollowCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Replicate a live collection of another node.",
		ShortDescription: `
Registers the collection for on-demand pinning and looks for a new version
every 5 minutes. So this node also fetches what its owner adds later. What is
no longer in the collection goes after Eduba.DropDelay, as with a
collaboration, and not before the new version is here.

This node also keeps the name known while the owner is offline. For a
collection that is followed already it looks for a new version at once.
`,
	},
	Arguments: []cmds.Argument{edubaLiveNameArg},
	Options: []cmds.Option{
		cmds.StringOption(edubaNameOptionName, "What to call it on this node."),
	},
	Type: EdubaLiveOutput{},
	Run: edubaLiveRun(edubaReplicating, func(req *cmds.Request, collaborators *eduba.Collaborators, name ipns.Name) (eduba.Collection, error) {
		title, _ := req.Options[edubaNameOptionName].(string)
		if err := cmdutils.ValidatePinName(title); err != nil {
			return eduba.Collection{}, err
		}
		return collaborators.Follow(req.Context, name, title)
	}),
	Encoders: edubaLiveEncoders,
}

var edubaLiveUnfollowCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Stop following a live collection.",
		ShortDescription: `
The current version stays as a folder of this node, which no longer changes.
`,
	},
	Arguments: []cmds.Argument{edubaLiveNameArg},
	Type:      EdubaLiveOutput{},
	Run: edubaLiveRun(edubaCollaborators, func(req *cmds.Request, collaborators *eduba.Collaborators, name ipns.Name) (eduba.Collection, error) {
		return collaborators.Unfollow(req.Context, name)
	}),
	Encoders: edubaLiveEncoders,
}

var edubaAICmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Have an AI describe the files of this node for the search.",
		ShortDescription: `
With a key for the Gemini API, every file that was added to this node is sent
to Google. The title and keywords that come back, and the source and license
if the file states them, are published in the index of the node. Without a key
nothing is sent, and files are found by their names.

Archives, programs and files over 20 MiB are not sent, and neither are files
that this node took from others.

The terms at https://ai.google.dev/gemini-api/terms say what Google may do
with the files, and where a paid key is needed. Eduba.AI in the config names
another service or model.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"set":  edubaAISetCmd,
		"rm":   edubaAIRmCmd,
		"show": edubaAIShowCmd,
	},
}

var edubaAISetCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Set the key for the AI and start sending files.",
		ShortDescription: `
Reads the key from a file or from the standard input:

  $ ipfs eduba ai set < key.txt

The key stays on this node and no command shows it again. It is sent only to
the address that Eduba.AI.Endpoint had when the key was set.
`,
	},
	Arguments: []cmds.Argument{
		cmds.FileArg("key", true, false, "A file with the key.").EnableStdin(),
	},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		cfg, err := n.Repo.Config()
		if err != nil {
			return err
		}
		file, err := cmdenv.GetFileArg(req.Files.Entries())
		if err != nil {
			return err
		}
		defer file.Close()
		key, err := io.ReadAll(io.LimitReader(file, edubaMaxKeySize+1))
		if err != nil {
			return err
		}
		if len(key) > edubaMaxKeySize {
			return fmt.Errorf("this is not a key: it is longer than %d characters", edubaMaxKeySize)
		}
		return eduba.SetAIKey(req.Context, n.Repo.Datastore(), cfg.Eduba, string(key))
	},
}

var edubaAIRmCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Forget the key for the AI and stop sending files.",
		ShortDescription: `
What the AI said so far stays in the index of this node.
`,
	},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		return eduba.RemoveAIKey(req.Context, n.Repo.Datastore())
	},
}

var edubaAIShowCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Show how many files the AI has described.",
		ShortDescription: `
Also shows where files are sent, how many are found by their name alone, and
the reason if no files are sent right now. It does not show the key.
`,
	},
	Type: eduba.AIStatus{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		n, err := cmdenv.GetNode(env)
		if err != nil {
			return err
		}
		cfg, err := n.Repo.Config()
		if err != nil {
			return err
		}
		status, err := eduba.ReadAIStatus(req.Context, n.Repo.Datastore(), cfg.Eduba)
		if err != nil {
			return err
		}
		return res.Emit(&status)
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *eduba.AIStatus) error {
			if !out.Active {
				fmt.Fprintln(w, "off")
			} else {
				fmt.Fprintf(w, "sending files to %s\n", out.Endpoint)
				fmt.Fprintf(w, "described %d of %d files, %d are found by their name\n", out.Described, out.Files, out.NameOnly)
			}
			if out.Problem != "" {
				fmt.Fprintf(w, "problem: %s\n", out.Problem)
			}
			return nil
		}),
	},
}

// EdubaRouter is where Eduba looks up names.
func EdubaRouter(n *core.IpfsNode) routing.ValueStore {
	if n.DHT == nil {
		return n.Routing
	}
	return edubaDHT{n.DHT}
}

// edubaDHT looks up a name in both parts of the DHT, and returns the records of each
// in turn. The DHT itself ends with the part that is done first. That is the one for
// the local network, often with nothing but an old record that this node stored.
type edubaDHT struct{ *ddht.DHT }

func (d edubaDHT) SearchValue(ctx context.Context, key string, opts ...routing.Option) (<-chan []byte, error) {
	return routinghelpers.NewComposableParallel([]*routinghelpers.ParallelRouter{
		{Router: d.WAN, IgnoreError: true},
		{Router: d.LAN, IgnoreError: true},
	}).SearchValue(ctx, key, opts...)
}

// edubaRouter asks no other node for a name if the command runs with --offline.
func edubaRouter(req *cmds.Request, n *core.IpfsNode) routing.ValueStore {
	if offline, _ := req.Options[OfflineOption].(bool); offline {
		return offlineroute.NewOfflineRouter(irouting.DHTValueDatastore(n.Repo.Datastore()), n.RecordValidator)
	}
	return EdubaRouter(n)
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
	cfg, err := n.Repo.Config()
	if err != nil {
		return nil, err
	}
	settings := func() config.Eduba { return cfg.Eduba }
	return eduba.NewCollaborators(api, edubaRouter(req, n), n.Pinning, n.OnDemandPinStore, n.Repo.Datastore(), n.OnDemandPinChecker, settings), nil
}

// edubaReplicating is edubaCollaborators for a command that starts a
// collaboration, which takes on-demand pinning.
func edubaReplicating(req *cmds.Request, env cmds.Environment) (*eduba.Collaborators, error) {
	n, err := cmdenv.GetNode(env)
	if err != nil {
		return nil, err
	}
	cfg, err := n.Repo.Config()
	if err != nil {
		return nil, err
	}
	if !cfg.Experimental.OnDemandPinningEnabled {
		return nil, errOnDemandPinningDisabled
	}
	return edubaCollaborators(req, env)
}

var edubaPeerCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage the nodes that stay in the list of other nodes.",
		ShortDescription: `
A node that is added stays listed until it is removed, also while it cannot
be reached. Starting a collaboration adds the node as well.

This node also remembers the ones it has seen, for itself alone. Setting
Eduba.RememberNodes = false in the config forgets them.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"add":  edubaPeerAddCmd,
		"rm":   edubaPeerRmCmd,
		"ls":   edubaPeerLsCmd,
		"seen": edubaPeerSeenCmd,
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
Takes the node off the list of other nodes and gives back the invite code
that was accepted from it. A collaboration with it has to be ended first,
with 'ipfs eduba collab rm'.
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

type EdubaSeenOutput struct {
	ID string
	EdubaShowOutput
	AskedAt string // when this node last asked for that, with or without an answer
}

var edubaPeerSeenCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the nodes that were seen, with what they published last.",
		ShortDescription: `
A node was seen when it last renewed its name. It does so every 4 hours while
it runs, and with every change to its files. A node that is no longer visible
is not listed.
`,
	},
	Type: EdubaSeenOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		seen, err := collaborators.Seen(req.Context)
		if err != nil {
			return err
		}
		for _, node := range seen {
			out := EdubaSeenOutput{
				ID:              node.ID.String(),
				EdubaShowOutput: edubaShowOutput(node.State),
				AskedAt:         node.Asked.Format(time.RFC3339),
			}
			if err := res.Emit(&out); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaSeenOutput) error {
			_, err := fmt.Fprintf(w, "%s  seen-at=%s  alias=%q  entries=%d\n", out.ID, out.SeenAt, out.Name, len(out.Files))
			return err
		}),
	},
}

var edubaCollabCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage the nodes this node collaborates with.",
		ShortDescription: `
Collaborating is a matter of trust. This node registers every file the other
node adds, now and later, without asking again. It lets go of a file that
the other node no longer lists once Eduba.DropDelay has passed, and 'ipfs
eduba unlisted' shows the files that wait for that. Files the other node
took from third nodes are left out, unless 'ipfs eduba trust add' extends
the collaboration to them.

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
		collaborators, err := edubaReplicating(req, env)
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

type EdubaUnlistedOutput struct {
	Cid    string
	From   string
	DropAt string
}

var edubaUnlistedCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the files that their collaborator no longer lists.",
		ShortDescription: `
A file that a collaborator stops listing is not removed at once. A list can
get shorter by mistake, and a node that leaves may empty its list on the way
out. The file stays for Eduba.DropDelay, 72 hours unless that was changed.
It is removed when the list is read after that time and still lacks the
file, and it stays for good when the collaborator lists it again.

Shows each such file with the collaborator and the time from which it can be
removed. A collaborator that cannot be read keeps all its files.
`,
	},
	Type: EdubaUnlistedOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		waiting, err := collaborators.Unlisted(req.Context)
		if err != nil {
			return err
		}
		for _, file := range waiting {
			out := EdubaUnlistedOutput{
				Cid:    file.Cid.String(),
				From:   file.From.String(),
				DropAt: file.DropAt.Format(time.RFC3339),
			}
			if err := res.Emit(&out); err != nil {
				return err
			}
		}
		return nil
	},
	Encoders: cmds.EncoderMap{
		cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaUnlistedOutput) error {
			_, err := fmt.Fprintf(w, "%s  from=%s  drop-at=%s\n", out.Cid, out.From, out.DropAt)
			return err
		}),
	},
}

var edubaTrustCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage the collaborators this node trusts further.",
		ShortDescription: `
A collaboration replicates what the other node added itself. Trusting a
collaborator extends it to the files that node took from other nodes: from
the nodes it collaborates with, and the ones it picked by hand. Whom it takes
files from is then its choice, not this node's.

Trust reaches one node further and ends there. What a trusted node was
passed on by the nodes it trusts in turn is left out, and so is what it took
from this node.

No collaborator is trusted by default. The step is this node's alone: for it
to hold both ways, the other node takes it too.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"add": edubaTrustAddCmd,
		"rm":  edubaTrustRmCmd,
		"ls":  edubaTrustLsCmd,
	},
}

var edubaTrustAddCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Trust a collaborator further.",
		ShortDescription: `
Registers what the collaborator took from other nodes, now and whenever its
list changes. Such a file names the collaborator as the node it is from and
the other node as its origin.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the collaborator."),
	},
	Type:     EdubaNodeOutput{},
	Run:      edubaPeerRun((*eduba.Collaborators).Trust),
	Encoders: edubaNodeEncoders,
}

var edubaTrustRmCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Take the trust in a collaborator back.",
		ShortDescription: `
Removes the files the collaborator passed on, with the copies this node
pinned for them. The collaboration and the files the collaborator added
itself stay.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("peer", true, false, "Peer ID of the collaborator."),
	},
	Type:     EdubaNodeOutput{},
	Run:      edubaPeerRun((*eduba.Collaborators).Untrust),
	Encoders: edubaNodeEncoders,
}

var edubaTrustLsCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "List the collaborators this node trusts further.",
	},
	Type:     EdubaNodeOutput{},
	Run:      edubaPeerList((*eduba.Collaborators).Trusted),
	Encoders: edubaNodeEncoders,
}

type EdubaInviteOutput struct {
	Code string
}

var edubaInviteEncoders = cmds.EncoderMap{
	cmds.Text: cmds.MakeTypedEncoder(func(req *cmds.Request, w io.Writer, out *EdubaInviteOutput) error {
		if out.Code == "" {
			return nil
		}
		_, err := fmt.Fprintln(w, out.Code)
		return err
	}),
}

var edubaInviteCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Manage the invite code of this node.",
		ShortDescription: `
This node collaborates with every node that accepts its invite code, without
asking again. A node that accepts the code does not collaborate with this
node for that. It starts that itself, as with any other node.

One code serves everyone it is passed to. Whoever has it can make this node
replicate what they publish, so hand it out as carefully as you would start a
collaboration yourself. 'ipfs eduba invite new' replaces a code that went too
far, and 'ipfs eduba invite rm' leaves the node without one, as it is by
default. Then no node is added this way.

The code is not sent to the node that handed it out. A node that accepts it
publishes a proof that it holds the code, which takes the code to check.
Both nodes have to be visible, see Eduba.Visible.
`,
	},
	Subcommands: map[string]*cmds.Command{
		"new":     edubaInviteNewCmd,
		"show":    edubaInviteShowCmd,
		"rm":      edubaInviteRmCmd,
		"accept":  edubaInviteAcceptCmd,
		"welcome": edubaInviteWelcomeCmd,
	},
}

var edubaInviteNewCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Create the invite code of this node.",
		ShortDescription: `
Prints a new code. A code this node had before stops working: no more nodes
join with it, and the collaborations it started stay.
`,
	},
	Type: EdubaInviteOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaReplicating(req, env)
		if err != nil {
			return err
		}
		code, err := collaborators.NewInvite(req.Context)
		if err != nil {
			return err
		}
		return res.Emit(&EdubaInviteOutput{Code: code})
	},
	Encoders: edubaInviteEncoders,
}

var edubaInviteShowCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Show the invite code of this node.",
		ShortDescription: `
Prints nothing while the node has no code.
`,
	},
	Type: EdubaInviteOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		code, err := collaborators.InviteCode(req.Context)
		if err != nil {
			return err
		}
		return res.Emit(&EdubaInviteOutput{Code: code})
	},
	Encoders: edubaInviteEncoders,
}

var edubaInviteRmCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Withdraw the invite code of this node.",
		ShortDescription: `
No more nodes join with the code. The collaborations it started stay until
'ipfs eduba collab rm' ends them.
`,
	},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		return collaborators.Withdraw(req.Context)
	},
}

var edubaInviteAcceptCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Accept the invite code of another node.",
		ShortDescription: `
Shows the node that handed out the code that this node has it, and prints
the peer ID of that node. It finds this node within minutes and collaborates
with it. This node does not collaborate in return: 'ipfs eduba collab add'
starts that.

The code has to be the one that node shows in what it publishes. This node
looks for half a minute before it gives up: a new code takes a moment to be
published, and a withdrawn one never is. A code that is not confirmed is not
kept.

The node that handed out the code is added to the list of other nodes, and
the code is kept with it. 'ipfs eduba peer rm' gives the code back.
`,
	},
	Arguments: []cmds.Argument{
		cmds.StringArg("code", true, false, "Invite code of the other node."),
	},
	Type: EdubaNodeOutput{},
	Run: func(req *cmds.Request, res cmds.ResponseEmitter, env cmds.Environment) error {
		collaborators, err := edubaCollaborators(req, env)
		if err != nil {
			return err
		}
		host, err := collaborators.Accept(req.Context, req.Arguments[0])
		if err != nil {
			return err
		}
		return emitNode(res, host)
	},
	Encoders: edubaNodeEncoders,
}

var edubaInviteWelcomeCmd = &cmds.Command{
	Status: cmds.Experimental,
	Helptext: cmds.HelpText{
		Tagline: "Collaborate with the nodes that accepted the invite code.",
		ShortDescription: `
Looks for the nodes that accepted the code of this node, starts collaborating
with the new ones and prints them. The daemon does this every 5 minutes.

A node is added once. After its collaboration was ended, it comes back only
with a new code.
`,
	},
	Type:     EdubaNodeOutput{},
	Run:      edubaPeerList((*eduba.Collaborators).Welcome),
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
