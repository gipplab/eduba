package ondemandpin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	"github.com/ipfs/go-datastore/query"
	"github.com/libp2p/go-libp2p/core/peer"
)

var (
	ErrAlreadyRegistered = errors.New("CID is already registered for on-demand pinning")
	ErrNotRegistered     = errors.New("CID is not registered for on-demand pinning")
)

const dsPrefix = "/ondemand-pins/"

type Record struct {
	Cid               cid.Cid   `json:"Cid"`
	Name              string    `json:"Name,omitempty"`
	From              peer.ID   `json:"From,omitempty"`   // the node the CID was taken from
	Origin            peer.ID   `json:"Origin,omitempty"` // the node From had it from, if From passed it on
	LastAboveTarget   time.Time `json:"LastAboveTarget"`
	UnpinAt           time.Time `json:"UnpinAt"` // grace deadline (includes distance delay and jitter)
	FailureCount      int       `json:"FailureCount,omitempty"`
	NextCheckAt       time.Time `json:"NextCheckAt"`
	LastCheckedAt     time.Time `json:"LastCheckedAt"`
	LastProviderCount int       `json:"LastProviderCount,omitempty"`
	CloserProviders   int       `json:"CloserProviders,omitempty"` // of those, the ones closer to the CID than this node
	LastResult        string    `json:"LastResult,omitempty"`
	Seen              uint64    `json:"Seen,omitempty"` // bytes of the content that were seen when it turned out not to fit
	CreatedAt         time.Time `json:"CreatedAt"`

	// Sightings are the providers that recent lookups found, the latest first.
	Sightings []Sighting `json:"Sightings,omitempty"`

	// Wait is how long the last check was put off, while that gets longer and longer.
	Wait time.Duration `json:"Wait,omitempty"`
}

// A Sighting is when a lookup last found a provider.
type Sighting struct {
	ID peer.ID
	At time.Time
}

// KnownProviders counts what the lookups of the last providerMemory found
// together, which is at least what the last one found.
func (r *Record) KnownProviders() int {
	return max(r.LastProviderCount, len(r.Sightings))
}

// remember adds the providers that a lookup found to the sightings, and keeps the
// latest up to limit.
func (r *Record) remember(providers []peer.ID, now time.Time, limit int) {
	sightings := make([]Sighting, 0, len(providers)+len(r.Sightings))
	for _, id := range providers {
		sightings = append(sightings, Sighting{ID: id, At: now})
	}
	for _, s := range r.Sightings {
		if now.Sub(s.At) < providerMemory && !slices.Contains(providers, s.ID) {
			sightings = append(sightings, s)
		}
	}
	r.Sightings = sightings[:min(len(sightings), limit)]
}

type Store struct {
	ds  datastore.Batching
	mu  sync.RWMutex
	now func() time.Time

	onRemove map[cid.Cid]func() // for content that is being fetched
}

func NewStore(ds datastore.Batching) *Store {
	return &Store{ds: ds, now: time.Now, onRemove: make(map[cid.Cid]func())}
}

func dsKey(c cid.Cid) datastore.Key {
	return datastore.NewKey(dsPrefix + c.String())
}

func (s *Store) Add(ctx context.Context, c cid.Cid) error {
	return s.AddFrom(ctx, c, "", "")
}

// AddFrom is like Add and stores a display name and the node the CID was
// taken from with the record. Both may be empty.
func (s *Store) AddFrom(ctx context.Context, c cid.Cid, name string, from peer.ID) error {
	return s.AddPassedOn(ctx, c, name, from, "")
}

// AddPassedOn is like AddFrom for a CID that from had taken from origin.
// Without an origin the CID is one that from added itself. A CID that was taken
// from another node becomes the node's own when it is added without from.
func (s *Store) AddPassedOn(ctx context.Context, c cid.Cid, name string, from, origin peer.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := dsKey(c)
	rec, err := s.get(ctx, key)
	switch {
	case errors.Is(err, datastore.ErrNotFound):
		rec = &Record{
			Cid:       c,
			Name:      name,
			From:      from,
			Origin:    origin,
			CreatedAt: s.now(),
		}
	case err != nil:
		return err
	case from == "" && rec.From != "":
		rec.Name, rec.From, rec.Origin = cmp.Or(name, rec.Name), "", ""
	default:
		return fmt.Errorf("%s: %w", c, ErrAlreadyRegistered)
	}
	return s.put(ctx, key, rec)
}

// Reassign changes the source of a CID, and its name unless title is empty.
func (s *Store) Reassign(ctx context.Context, c cid.Cid, title string, from peer.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := dsKey(c)
	rec, err := s.get(ctx, key)
	if errors.Is(err, datastore.ErrNotFound) {
		return fmt.Errorf("%s: %w", c, ErrNotRegistered)
	}
	if err != nil {
		return err
	}
	rec.Name, rec.From, rec.Origin = cmp.Or(title, rec.Name), from, ""
	return s.put(ctx, key, rec)
}

func (s *Store) Remove(ctx context.Context, c cid.Cid) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := dsKey(c)
	if has, err := s.ds.Has(ctx, key); err != nil {
		return fmt.Errorf("checking record: %w", err)
	} else if !has {
		return fmt.Errorf("%s: %w", c, ErrNotRegistered)
	}

	if err := s.ds.Delete(ctx, key); err != nil {
		return fmt.Errorf("deleting record: %w", err)
	}
	if fn := s.onRemove[c]; fn != nil {
		fn()
	}
	return s.ds.Sync(ctx, key)
}

// OnRemove has fn called when c is removed, until stop is called. It is for
// content that is being fetched, and keeps one function per CID.
func (s *Store) OnRemove(ctx context.Context, c cid.Cid, fn func()) (stop func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if has, err := s.ds.Has(ctx, dsKey(c)); err != nil {
		return nil, fmt.Errorf("checking record: %w", err)
	} else if !has {
		return nil, fmt.Errorf("%s: %w", c, ErrNotRegistered)
	}
	s.onRemove[c] = fn
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.onRemove, c)
	}, nil
}

func (s *Store) Get(ctx context.Context, c cid.Cid) (*Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rec, err := s.get(ctx, dsKey(c))
	if errors.Is(err, datastore.ErrNotFound) {
		return nil, fmt.Errorf("%s: %w", c, ErrNotRegistered)
	}
	return rec, err
}

func (s *Store) List(ctx context.Context) ([]Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	results, err := s.ds.Query(ctx, query.Query{
		Prefix: dsPrefix,
	})
	if err != nil {
		return nil, fmt.Errorf("querying on-demand pins: %w", err)
	}
	defer results.Close()

	var records []Record
	for result := range results.Next() {
		if result.Error != nil {
			return nil, fmt.Errorf("iterating on-demand pins: %w", result.Error)
		}
		var rec Record
		if err := json.Unmarshal(result.Value, &rec); err != nil {
			return nil, fmt.Errorf("unmarshaling record %s: %w", result.Key, err)
		}
		records = append(records, rec)
	}
	return records, nil
}

// Undecided returns the registered CIDs that the checker has not decided on:
// it has yet to check them, its last check failed, or it is fetching them.
// Their content may be on this node without a pin, as after
// "ipfs add --pin=false".
func (s *Store) Undecided(ctx context.Context) ([]cid.Cid, error) {
	records, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var undecided []cid.Cid
	for _, rec := range records {
		if rec.LastCheckedAt.IsZero() || rec.FailureCount > 0 || s.onRemove[rec.Cid] != nil {
			undecided = append(undecided, rec.Cid)
		}
	}
	return undecided, nil
}

func (s *Store) Update(ctx context.Context, rec *Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := dsKey(rec.Cid)
	has, err := s.ds.Has(ctx, key)
	if err != nil {
		return fmt.Errorf("checking record: %w", err)
	}
	if !has {
		return fmt.Errorf("%s: %w", rec.Cid, ErrNotRegistered)
	}
	return s.put(ctx, key, rec)
}

// UpdateIfChanged stores the results of a check, and skips the write when the
// record is unchanged. Name, From and Origin stay as stored, since they may
// have changed during the check.
func (s *Store) UpdateIfChanged(ctx context.Context, rec *Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := dsKey(rec.Cid)
	old, err := s.ds.Get(ctx, key)
	if errors.Is(err, datastore.ErrNotFound) {
		return fmt.Errorf("%s: %w", rec.Cid, ErrNotRegistered)
	}
	if err != nil {
		return fmt.Errorf("getting record: %w", err)
	}
	var stored Record
	if err := json.Unmarshal(old, &stored); err != nil {
		return fmt.Errorf("unmarshaling record: %w", err)
	}
	rec.Name, rec.From, rec.Origin = stored.Name, stored.From, stored.Origin
	val, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshaling record: %w", err)
	}
	if bytes.Equal(old, val) {
		return nil
	}
	if err := s.ds.Put(ctx, key, val); err != nil {
		return fmt.Errorf("storing record: %w", err)
	}
	return s.ds.Sync(ctx, key)
}

func (s *Store) get(ctx context.Context, key datastore.Key) (*Record, error) {
	val, err := s.ds.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("getting record: %w", err)
	}
	var rec Record
	if err := json.Unmarshal(val, &rec); err != nil {
		return nil, fmt.Errorf("unmarshaling record: %w", err)
	}
	return &rec, nil
}

func (s *Store) put(ctx context.Context, key datastore.Key, rec *Record) error {
	val, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshaling record: %w", err)
	}
	if err := s.ds.Put(ctx, key, val); err != nil {
		return fmt.Errorf("storing record: %w", err)
	}
	return s.ds.Sync(ctx, key)
}
