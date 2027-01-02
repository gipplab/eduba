package eduba

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	"github.com/ipfs/kubo/ondemandpin"
)

// metadataKey has a child for every CID that the user of this node described.
var metadataKey = datastore.NewKey("/eduba/metadata")

// Metadata is what is said about files and folders.
type Metadata map[cid.Cid]Description

// UnmarshalJSON reads the CIDs, which encoding/json cannot do for map keys
// before Go 1.27.
func (m *Metadata) UnmarshalJSON(data []byte) error {
	var found map[string]Description
	if err := json.Unmarshal(data, &found); err != nil {
		return err
	}
	metadata := make(Metadata, len(found))
	for key, said := range found {
		c, err := cid.Decode(key)
		if err != nil {
			return err
		}
		metadata[c] = said
	}
	*m = metadata
	return nil
}

// written is a description by the user of this node.
type written struct {
	Description
	// Final says that an AI or another node had described the file before. What is
	// missing was then cleared by the user, and is not to be filled in.
	Final bool `json:",omitempty"`
}

func (w written) completed(other Description) Description {
	said := w.Description
	if w.Final {
		return said
	}
	said.Title = cmp.Or(said.Title, other.Title)
	said.Source = cmp.Or(said.Source, other.Source)
	said.License = cmp.Or(said.License, other.License)
	if len(said.Keywords) == 0 {
		said.Keywords = other.Keywords
	}
	return said
}

// saidByOthers returns what is known about c without the user of this node.
func saidByOthers(ctx context.Context, store *ondemandpin.Store, ds datastore.Datastore, c cid.Cid) (Description, error) {
	others, err := readOthers(ctx, store, ds)
	if err != nil {
		return Description{}, err
	}
	return others.about(ctx, c)
}

// CurrentMetadata returns what the user, an AI and the node that c was taken from
// said about c.
func CurrentMetadata(ctx context.Context, store *ondemandpin.Store, ds datastore.Datastore, c cid.Cid) (Description, error) {
	other, err := saidByOthers(ctx, store, ds, c)
	if err != nil {
		return Description{}, err
	}
	var said written
	if err := getJSON(ctx, ds, metadataKey.ChildString(c.String()), &said); err != nil {
		return Description{}, err
	}
	return said.completed(other), nil
}

// SetMetadata describes a file or folder, which does not have to be on this
// node. It takes the place of what an AI or another node said before.
func SetMetadata(ctx context.Context, store *ondemandpin.Store, ds datastore.Datastore, c cid.Cid, said Description) error {
	tooLong := func(word string) bool { return utf8.RuneCountInString(word) > maxKeywordLength }
	switch {
	case utf8.RuneCountInString(said.Title) > maxTitleLength:
		return fmt.Errorf("the title is longer than %d characters", maxTitleLength)
	case len(said.Keywords) > maxKeywords:
		return fmt.Errorf("there are more than %d keywords", maxKeywords)
	case slices.ContainsFunc(said.Keywords, tooLong):
		return fmt.Errorf("a keyword is longer than %d characters", maxKeywordLength)
	case utf8.RuneCountInString(said.Source) > maxSourceLength:
		return fmt.Errorf("the source is longer than %d characters", maxSourceLength)
	case utf8.RuneCountInString(said.License) > maxLicenseLength:
		return fmt.Errorf("the license is longer than %d characters", maxLicenseLength)
	}
	other, err := saidByOthers(ctx, store, ds, c)
	if err != nil {
		return err
	}
	return putJSON(ctx, ds, metadataKey.ChildString(c.String()), written{Description: said.tidy(), Final: !other.empty()})
}

// RemoveMetadata takes back what SetMetadata stored about c.
func RemoveMetadata(ctx context.Context, ds datastore.Datastore, c cid.Cid) error {
	return ds.Delete(ctx, metadataKey.ChildString(c.String()))
}

// copyMetadata describes to as the user of this node described from, unless to is
// described already.
func copyMetadata(ctx context.Context, ds datastore.Datastore, from, to cid.Cid) error {
	if described, err := ds.Has(ctx, metadataKey.ChildString(to.String())); err != nil || described {
		return err
	}
	said, err := ds.Get(ctx, metadataKey.ChildString(from.String()))
	if errors.Is(err, datastore.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return ds.Put(ctx, metadataKey.ChildString(to.String()), said)
}

// ReadMetadata returns the current metadata of everything the user described, and
// what came with the entries that this node took from others.
func ReadMetadata(ctx context.Context, store *ondemandpin.Store, ds datastore.Datastore) (own, mirrored Metadata, err error) {
	stored, err := children[written](ctx, ds, metadataKey)
	if err != nil {
		return nil, nil, err
	}
	others, err := readOthers(ctx, store, ds)
	if err != nil {
		return nil, nil, err
	}
	own, mirrored = make(Metadata, len(stored)), make(Metadata)
	for c, said := range stored {
		other, err := others.about(ctx, c)
		if err != nil {
			return nil, nil, err
		}
		own[c] = said.completed(other)
	}
	for c, entry := range others.entries {
		if _, described := own[c]; described || entry.From == "" {
			continue
		}
		said, err := others.about(ctx, c)
		if err != nil {
			return nil, nil, err
		}
		if !said.empty() {
			mirrored[c] = said
		}
	}
	return own, mirrored, nil
}
