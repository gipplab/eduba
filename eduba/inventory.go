package eduba

import (
	"context"
	gopath "path"
	"slices"
	"strings"
	"time"

	"github.com/ipfs/boxo/files"
	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	coreiface "github.com/ipfs/kubo/core/coreiface"
	"github.com/ipfs/kubo/core/coreiface/options"
	"github.com/ipfs/kubo/ondemandpin"
)

const (
	// rereadInterval is how long to wait for content that was registered and
	// is not on this node yet.
	rereadInterval = 10 * time.Minute

	// maxOwnFiles bounds how many files are listed.
	maxOwnFiles = 100_000
)

// inventory lists the single files behind what this node added itself. It
// reads the folders again only when the registrations changed.
type inventory struct {
	local coreiface.CoreAPI // fetches nothing from other nodes
	store *ondemandpin.Store

	registered []File // what files was read from
	files      []IndexedFile
	complete   bool // whether all of the content was on this node
	readAt     time.Time
}

func newInventory(api coreiface.CoreAPI, store *ondemandpin.Store) (*inventory, error) {
	local, err := api.WithOptions(options.Api.Offline(true))
	if err != nil {
		return nil, err
	}
	return &inventory{local: local, store: store}, nil
}

// list returns the files in a fixed order. A CID that is there more than once
// is listed where it was found first. The caller must not change the result.
func (v *inventory) list(ctx context.Context) ([]IndexedFile, error) {
	records, err := v.store.List(ctx)
	if err != nil {
		return nil, err
	}
	registered := slices.DeleteFunc(NewState("", records).Files, func(f File) bool { return f.From != "" })
	upToDate := v.complete || time.Since(v.readAt) < rereadInterval
	if upToDate && slices.Equal(registered, v.registered) {
		return v.files, nil
	}

	w := walker{api: v.local, seen: cid.NewSet()}
	complete := true
	for _, file := range registered {
		if err := w.registration(ctx, file); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			log.Debugw("not all of a registration is on this node", "cid", file.Cid, "error", err)
			complete = false
		}
	}
	v.registered, v.files, v.complete, v.readAt = registered, w.files, complete, time.Now()
	return v.files, nil
}

// walker collects files. It reads folders, but not the files in them.
type walker struct {
	api   coreiface.CoreAPI
	seen  *cid.Set
	files []IndexedFile
}

// registration lists what is behind a CID that may be a file or a folder.
func (w *walker) registration(ctx context.Context, file File) error {
	node, err := w.api.Unixfs().Get(ctx, path.FromCid(file.Cid))
	if err != nil {
		return err
	}
	defer node.Close()
	name := strings.ReplaceAll(file.Name, "/", " ") // only folders divide a path
	if _, ok := node.(files.Directory); ok {
		return w.folder(ctx, file.Cid, name)
	}
	w.add(IndexedFile{Cid: file.Cid, Path: name})
	return nil
}

// folder lists what it can read, also when it returns an error.
func (w *walker) folder(ctx context.Context, c cid.Cid, name string) error {
	if !w.seen.Visit(c) {
		return nil
	}
	var failed error
	for entry, err := range coreiface.LsIter(ctx, w.api.Unixfs(), path.FromCid(c)) {
		if err != nil {
			return err
		}
		inside := gopath.Join(name, entry.Name)
		switch entry.Type {
		case coreiface.TDirectory:
			if err := w.folder(ctx, entry.Cid, inside); err != nil {
				failed = err
			}
		case coreiface.TFile:
			w.add(IndexedFile{Cid: entry.Cid, Path: inside})
		}
	}
	return failed
}

func (w *walker) add(file IndexedFile) {
	if len(w.files) < maxOwnFiles && w.seen.Visit(file.Cid) {
		w.files = append(w.files, file)
	}
}
