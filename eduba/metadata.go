package eduba

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
)

// metadataKey has a child for every CID that the user of this node described.
var metadataKey = datastore.NewKey("/eduba/metadata")

// Metadata is what the user of a node said about files and folders.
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
	// Final says that an AI had described the file before. What is missing was
	// then cleared by the user, and is not for the AI to fill in.
	Final bool `json:",omitempty"`
}

func (w written) completed(ai Description) Description {
	said := w.Description
	if w.Final {
		return said
	}
	said.Title = cmp.Or(said.Title, ai.Title)
	said.Source = cmp.Or(said.Source, ai.Source)
	said.License = cmp.Or(said.License, ai.License)
	if len(said.Keywords) == 0 {
		said.Keywords = ai.Keywords
	}
	return said
}

func storedOutcome(ctx context.Context, ds datastore.Datastore, c cid.Cid) (ai outcome, err error) {
	err = getJSON(ctx, ds, describedKey.ChildString(c.String()), &ai)
	return ai, err
}

// CurrentMetadata returns what the user and an AI said about c.
func CurrentMetadata(ctx context.Context, ds datastore.Datastore, c cid.Cid) (Description, error) {
	ai, err := storedOutcome(ctx, ds, c)
	if err != nil {
		return Description{}, err
	}
	var said written
	if err := getJSON(ctx, ds, metadataKey.ChildString(c.String()), &said); err != nil {
		return Description{}, err
	}
	return said.completed(ai.Description), nil
}

// SetMetadata describes a file or folder, which does not have to be on this
// node. It takes the place of what an AI said before.
func SetMetadata(ctx context.Context, ds datastore.Datastore, c cid.Cid, said Description) error {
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
	ai, err := storedOutcome(ctx, ds, c)
	if err != nil {
		return err
	}
	return putJSON(ctx, ds, metadataKey.ChildString(c.String()), written{Description: said.tidy(), Final: !ai.empty()})
}

// RemoveMetadata takes back what SetMetadata stored about c.
func RemoveMetadata(ctx context.Context, ds datastore.Datastore, c cid.Cid) error {
	return ds.Delete(ctx, metadataKey.ChildString(c.String()))
}

// ReadMetadata returns the current metadata of everything the user described.
func ReadMetadata(ctx context.Context, ds datastore.Datastore) (Metadata, error) {
	stored, err := children[written](ctx, ds, metadataKey)
	if err != nil {
		return nil, err
	}
	metadata := make(Metadata, len(stored))
	for c, said := range stored {
		ai, err := storedOutcome(ctx, ds, c)
		if err != nil {
			return nil, err
		}
		metadata[c] = said.completed(ai.Description)
	}
	return metadata, nil
}
