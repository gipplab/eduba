package eduba

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	gopath "path"
	"strings"
	"time"

	"github.com/ipfs/boxo/path"
	"github.com/ipfs/go-cid"
	"github.com/ipfs/go-datastore"
	"github.com/ipfs/go-datastore/query"
	"github.com/ipfs/kubo/config"
	coreiface "github.com/ipfs/kubo/core/coreiface"
)

const (
	askInterval = 10 * time.Second

	// maxSentSize is how large a file can be to be sent whole, and how much goes
	// into one request, which is held in memory.
	maxSentSize = 20 << 20

	// maxSentText is how much of a text is sent. Its beginning says what it is
	// about.
	maxSentText = 100 << 10

	// maxAtOnce is how many files share a request. Free keys are limited by
	// the number of requests.
	maxAtOnce = 10

	minPause = time.Minute
	maxPause = time.Hour

	// maxRefusals is how many files of one kind the AI refuses before the
	// others of that kind are not sent, if it has never described one.
	maxRefusals = 3

	// answerVersion goes up when the AI is asked for more about a file. Every
	// file with an older answer is then sent once more.
	answerVersion = 1
)

var (
	aiKey       = datastore.NewKey("/eduba/ai/key")
	aiStatusKey = datastore.NewKey("/eduba/ai/status")

	// describedKey has a child with the outcome for every file that was sent.
	describedKey = datastore.NewKey("/eduba/described")
)

// credentials bind a key to the address it was entered for, so that whoever
// can change the config cannot have the key sent to another one.
type credentials struct {
	Key      string
	Endpoint string
	Entered  int64 // tells a key that is entered again from the one before
}

// SetAIKey stores the key for the AI in settings and starts describing files.
func SetAIKey(ctx context.Context, ds datastore.Datastore, settings config.Eduba, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("the key is empty")
	}
	if !settings.Search.WithDefault(true) {
		return errors.New("the search is switched off; set Eduba.Search = true in config")
	}
	if err := ds.Delete(ctx, aiStatusKey); err != nil {
		return err
	}
	return putJSON(ctx, ds, aiKey, credentials{Key: key, Endpoint: aiEndpoint(settings), Entered: time.Now().UnixNano()})
}

// RemoveAIKey forgets the key. What was described stays described.
func RemoveAIKey(ctx context.Context, ds datastore.Datastore) error {
	if err := ds.Delete(ctx, aiKey); err != nil {
		return err
	}
	return ds.Delete(ctx, aiStatusKey)
}

func aiEndpoint(settings config.Eduba) string {
	return strings.TrimRight(settings.AI.Endpoint.WithDefault(config.DefaultEdubaAIEndpoint), "/")
}

// AIStatus is how far the describing is.
type AIStatus struct {
	Active    bool   // whether files are sent
	Endpoint  string // where they are sent
	Files     int    // the files this node added
	Described int    // those that the AI described for this version
	NameOnly  int    // those that are found by their name alone
	Problem   string `json:",omitempty"` // why no files are sent right now
}

func (s AIStatus) done() bool {
	return s.Described+s.NameOnly == s.Files
}

// ReadAIStatus returns how far the describing is. It never has the key in it.
func ReadAIStatus(ctx context.Context, ds datastore.Datastore, settings config.Eduba) (AIStatus, error) {
	var status AIStatus
	if err := getJSON(ctx, ds, aiStatusKey, &status); err != nil {
		return AIStatus{}, err
	}
	var stored credentials
	if err := getJSON(ctx, ds, aiKey, &stored); err != nil {
		return AIStatus{}, err
	}
	status.Endpoint = aiEndpoint(settings)
	switch {
	case stored.Key == "":
	case !settings.Search.WithDefault(true):
		status.Problem = "the search is switched off"
	case stored.Endpoint != status.Endpoint:
		status.Problem = "the address of the AI changed, enter the key again"
	default:
		status.Active = true
	}
	return status, nil
}

// outcome is what came of a file: a description, or the model that had none
// for it. Another model gets to see the file again.
type outcome struct {
	Description
	Refused string `json:",omitempty"`
	Version int    `json:",omitempty"`
}

// answered is false for an older answer, which is used until there is a new one.
func (o outcome) answered() bool {
	return !o.empty() && o.Version == answerVersion
}

func outcomes(ctx context.Context, ds datastore.Datastore) (map[cid.Cid]outcome, error) {
	return children[outcome](ctx, ds, describedKey)
}

// children returns the values under key, each of which is stored for a CID.
func children[T any](ctx context.Context, ds datastore.Datastore, key datastore.Key) (map[cid.Cid]T, error) {
	results, err := ds.Query(ctx, query.Query{Prefix: key.String()})
	if err != nil {
		return nil, err
	}
	defer results.Close()

	found := make(map[cid.Cid]T)
	for result := range results.Next() {
		if result.Error != nil {
			return nil, result.Error
		}
		c, err := cid.Decode(datastore.RawKey(result.Key).BaseNamespace())
		if err != nil {
			return nil, err
		}
		var value T
		if err := json.Unmarshal(result.Value, &value); err != nil {
			return nil, err
		}
		found[c] = value
	}
	return found, nil
}

// describer has an AI describe the files of this node, one request per run.
// Every file is sent once per answerVersion.
type describer struct {
	own      *inventory
	ds       datastore.Datastore
	settings func() config.Eduba
	client   *http.Client
	attempt
}

// attempt is the progress with one setup. A change of the setup resets it.
type attempt struct {
	setup       aiSetup
	known       map[cid.Cid]outcome
	accepted    map[string]struct{}  // kinds of files that were described
	refused     map[string]int       // how many files of a kind were not
	postponed   map[cid.Cid]struct{} // files that go last
	atOnce      int                  // files for the next request
	pause       time.Duration
	pausedUntil time.Time
	problem     string
}

func newDescriber(own *inventory, ds datastore.Datastore, settings func() config.Eduba) *describer {
	return &describer{own: own, ds: ds, settings: settings, client: newAIClient()}
}

// current returns whom to ask right now, which is nobody without a key.
func (d *describer) current(ctx context.Context) (aiSetup, error) {
	settings := d.settings()
	var stored credentials
	if err := getJSON(ctx, d.ds, aiKey, &stored); err != nil {
		return aiSetup{}, err
	}
	if !settings.Search.WithDefault(true) || stored.Endpoint != aiEndpoint(settings) {
		return aiSetup{}, nil
	}
	return aiSetup{credentials: stored, model: settings.AI.Model.WithDefault(config.DefaultEdubaAIModel)}, nil
}

func (d *describer) sync(ctx context.Context) error {
	setup, err := d.current(ctx)
	if err != nil {
		return err
	}
	if setup != d.setup {
		known, err := outcomes(ctx, d.ds)
		if err != nil {
			return err
		}
		d.attempt = attempt{
			setup:     setup,
			known:     known,
			accepted:  make(map[string]struct{}),
			refused:   make(map[string]int),
			postponed: make(map[cid.Cid]struct{}),
			atOnce:    maxAtOnce,
		}
	}
	if setup == (aiSetup{}) {
		return nil
	}

	own, err := d.own.list(ctx)
	if err != nil {
		return err
	}
	// also before the request, which can take minutes
	if err := d.report(ctx, own); err != nil || time.Now().Before(d.pausedUntil) {
		return err
	}
	batch, err := d.next(ctx, own)
	if err != nil {
		return err
	}
	if len(batch) > 0 {
		if err := d.describe(ctx, batch); err != nil {
			return err
		}
	}
	return d.report(ctx, own)
}

// describe asks about the files in batch and keeps the answers. It gives up when
// the setup changes, for example because the key was removed.
func (d *describer) describe(ctx context.Context, batch []sentFile) error {
	setup := d.setup
	asking, stop := context.WithCancel(ctx)
	defer stop()
	go every(asking, askInterval, func(ctx context.Context) {
		if current, err := d.current(ctx); err == nil && current != setup {
			stop()
		}
	})

	answers, problem := setup.ask(asking, d.client, batch)
	if errors.Is(problem, errRefused) && len(batch) == 1 && len(d.accepted) == 0 {
		// the file is the reason only if anything can be described at all
		if err := d.try(asking); err != nil {
			problem = err
		}
	}
	if asking.Err() != nil {
		return ctx.Err()
	}
	return d.settle(ctx, batch, answers, problem)
}

// try asks about a harmless text, to see whether the setup works at all.
func (d *describer) try(ctx context.Context) error {
	text := sentFile{name: "hello.txt", kind: "text/plain", data: []byte("Hello world")}
	_, err := d.setup.ask(ctx, d.client, []sentFile{text})
	if errors.Is(err, errRefused) {
		return fmt.Errorf("%w: %s", errSetup, err)
	}
	if err == nil {
		d.accepted[text.kind] = struct{}{}
	}
	return err
}

// settle keeps the answers, or decides how to go on without them.
func (d *describer) settle(ctx context.Context, batch []sentFile, answers []Description, problem error) error {
	alone := len(batch) == 1
	switch {
	case problem == nil:
		for n, file := range batch {
			if err := d.keep(ctx, file.cid, answers[n]); err != nil {
				return err
			}
			d.accepted[file.kind] = struct{}{}
		}
		d.atOnce = min(2*d.atOnce, maxAtOnce)

	case errors.Is(problem, errRefused) && alone:
		log.Infow("the AI cannot describe a file, it is found by its name", "cid", batch[0].cid, "error", problem)
		if err := d.keep(ctx, batch[0].cid, Description{}); err != nil {
			return err
		}
		d.refused[batch[0].kind]++

	case errors.Is(problem, errRefused):
		d.atOnce = 1 // shows which of the files is the reason

	default:
		log.Infow("the AI does not answer, waiting", "error", problem)
		d.problem = problem.Error()
		d.pause = min(max(2*d.pause, minPause), maxPause)
		if errors.Is(problem, errSetup) {
			d.pause = maxPause
		}
		d.pausedUntil = time.Now().Add(d.pause)
		// The limit may be about the size of a request, so less is sent the next
		// time, and a file that is too much on its own goes last.
		d.atOnce = max(1, len(batch)/2)
		if alone {
			d.postponed[batch[0].cid] = struct{}{}
		}
		return nil
	}
	d.problem, d.pause = "", 0
	return nil
}

func (d *describer) keep(ctx context.Context, c cid.Cid, said Description) error {
	if said.empty() {
		said = d.known[c].Description // from an older answer
	}
	out := outcome{Description: said, Version: answerVersion}
	if said.empty() {
		out.Refused = d.setup.model
	}
	d.known[c] = out
	return putJSON(ctx, d.ds, describedKey.ChildString(c.String()), out)
}

// pending reports whether the AI still has to be asked about a file. Empty files
// and the assets of a website are never sent.
func (d *describer) pending(file ownFile) bool {
	out := d.known[file.cid]
	return file.size > 0 && !file.asset && !out.answered() && out.Refused != d.setup.model
}

// report stores the status for those who ask.
func (d *describer) report(ctx context.Context, own []ownFile) error {
	status := AIStatus{Files: len(own), Problem: d.problem}
	for _, file := range own {
		if d.known[file.cid].answered() {
			status.Described++
		} else if !d.pending(file) {
			status.NameOnly++
		}
	}
	var stored AIStatus
	if err := getJSON(ctx, d.ds, aiStatusKey, &stored); err != nil || stored == status {
		return err
	}
	return putJSON(ctx, d.ds, aiStatusKey, status)
}

// sentFile is a file as it is sent.
type sentFile struct {
	cid  cid.Cid
	name string
	kind string // its media type
	data []byte
}

// next reads the files for one request. It passes over those of a kind that is
// not sent, which get another chance after a restart.
func (d *describer) next(ctx context.Context, own []ownFile) ([]sentFile, error) {
	var batch []sentFile
	var size uint64
	for _, file := range own {
		if _, later := d.postponed[file.cid]; later || !d.pending(file) {
			continue
		}
		if len(batch) == d.atOnce || len(batch) > 0 && size+file.size > maxSentSize {
			break
		}
		kind, data, err := readFile(ctx, d.own.local, file.cid)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			log.Debugw("a file cannot be read right now", "cid", file.cid, "error", err)
			d.postponed[file.cid] = struct{}{}
			continue
		}
		_, accepted := d.accepted[kind]
		if kind == "" || !accepted && d.refused[kind] >= maxRefusals {
			d.known[file.cid] = outcome{Refused: d.setup.model}
			continue
		}
		batch = append(batch, sentFile{cid: file.cid, name: gopath.Base(file.path), kind: kind, data: data})
		size += file.size
	}
	if len(batch) == 0 && len(d.postponed) > 0 {
		clear(d.postponed)
		d.pausedUntil = time.Now().Add(minPause)
	}
	return batch, nil
}

// readFile returns what is sent of a file. The kind is empty if that is nothing.
func readFile(ctx context.Context, api coreiface.CoreAPI, c cid.Cid) (kind string, data []byte, err error) {
	file, err := openFile(ctx, api, path.FromCid(c))
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	size, err := file.Size()
	if err != nil {
		return "", nil, err
	}
	head, err := io.ReadAll(io.LimitReader(file, 512)) // as much as tells the type
	if err != nil {
		return "", nil, err
	}
	kind = mediaType(head)
	if strings.HasPrefix(kind, "text/") {
		size = min(size, maxSentText)
	}
	if kind == "" || size > maxSentSize {
		return "", nil, nil
	}
	data = make([]byte, size)
	read := copy(data, head)
	if _, err := io.ReadFull(file, data[read:]); err != nil {
		return "", nil, err
	}
	return kind, data, nil
}

// mediaType tells what a file is by its first bytes, since a name can say
// anything. It is empty for archives, programs and bytes of an unknown kind.
func mediaType(head []byte) string {
	kind, _, _ := strings.Cut(http.DetectContentType(head), ";")
	switch kind {
	case "application/pdf":
		return kind
	case "application/ogg":
		return "audio/ogg"
	case "audio/wave":
		return "audio/wav"
	}
	switch group, _, _ := strings.Cut(kind, "/"); group {
	case "text", "image", "audio", "video":
		return kind
	}
	return ""
}

// getJSON leaves value as it is if there is nothing under key.
func getJSON(ctx context.Context, ds datastore.Datastore, key datastore.Key, value any) error {
	data, err := ds.Get(ctx, key)
	if errors.Is(err, datastore.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func putJSON(ctx context.Context, ds datastore.Datastore, key datastore.Key, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return ds.Put(ctx, key, data)
}
