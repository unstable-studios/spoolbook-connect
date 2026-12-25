package twins

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unstable-studios/spoolbook-connect/internal/setup"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// Draft is a Materials spool to add: one spool of a material.
type Draft struct {
	Material  string
	Package   string
	Remaining float64
	Notes     string
}

// Patch changes a Materials spool; nil fields stay as they are.
type Patch struct {
	Archived   *bool
	Reason     *string
	ReasonNote *string
	LocationID *int64
	Remaining  *float64
}

// Materials is what twinning reads and writes in Materials, as this module.
type Materials interface {
	// Stock returns every spool, archived ones with them.
	Stock(ctx context.Context) ([]MSpool, error)
	// Add adds one spool and answers its id.
	Add(ctx context.Context, d Draft) (int64, error)
	Patch(ctx context.Context, id int64, p Patch) error
	// Custom makes a custom material and answers its uuid.
	Custom(ctx context.Context, c Custom) (string, error)
	// Merge folds the spool id into the printer spool into.
	Merge(ctx context.Context, id, into int64) error
}

// Spoolbook makes spools in spoolbook.
type Spoolbook interface {
	Create(ctx context.Context, spools []spoolbook.CreateSpool) (spoolbook.CreateResult, error)
}

// Materials' refusals the runner acts on, as the adapter reports them.
var (
	// ErrMergeRefused: Materials won't merge these two spools.
	ErrMergeRefused = errors.New("twins: merge refused")
	// ErrOnTool: the spool is on a printer tool, so it can't be archived or
	// merged until it comes off.
	ErrOnTool = errors.New("twins: spool is on a printer tool")
	// ErrArchived is Materials refusing a spool already archived.
	ErrArchived = errors.New("twins: spool is archived")
)

// ReplacedNote is the archive note of a hand-made twin a tag spool replaced.
const ReplacedNote = "Replaced by the spool its tag reported"

// Marker starts the notes of a Materials spool this module made, so a create
// whose answer was lost is found instead of made twice.
const Marker = "spoolbook: "

// MarkerOf is the notes line naming a spoolbook spool.
func MarkerOf(path string) string { return Marker + path }

// Store keys.
const (
	// Prefix holds every twins record.
	Prefix        = "twins/"
	stateKey      = "twins/state"
	pendingPrefix = "twins/pending/"
	customPrefix  = "twins/custom/"
	endsPrefix    = "twins/ends/"
)

// State is whether the first plan was applied. Until it is, nothing is
// created in the background: putting the review off (Review later) only hides it.
type State struct {
	// Started is when the first plan was applied and twins began to be made
	// automatically; zero before.
	Started time.Time `json:"started,omitzero"`
	// Dismissed is set when the person chose Review later on the review.
	Dismissed bool `json:"dismissed,omitempty"`
	// Picks are the review's decisions, kept for the background runs.
	Picks Picks `json:"picks,omitzero"`
}

// pending is a create sent or about to be sent.
type pending struct {
	Since time.Time `json:"since"`
}

// Runner makes a plan's actions.
type Runner struct {
	KV        bridgekit.KV
	Links     *bridgekit.Links
	Materials Materials
	// spoolbook is the library's client, nil while not connected (Use).
	spoolbook   Spoolbook
	spoolbookMu sync.RWMutex
	// Finish queues marking a spoolbook spool used up (the outbox).
	Finish func(ctx context.Context, spool spoolbook.Spool) error
	// Relinked runs after a link is made, as the link routes do.
	Relinked func(ctx context.Context, materialsSpool int64, before *bridgekit.Link) error
	// Made runs after a spoolbook twin is made and linked, with when the
	// amount it was made with was so, zero for one an earlier run made: the
	// amount may have moved before the link was there to send it. Optional.
	Made func(ctx context.Context, materialsSpool int64, at time.Time) error
	// GTIN answers a catalogue package's GTIN, read through Materials'
	// catalogue; nil skips that rung.
	GTIN func(ctx context.Context, material, pkg string) string
	Log  *slog.Logger
	Now  func() time.Time

	// mu keeps two runs (the poll and Apply) from making one twin twice.
	mu sync.Mutex
	// jobMu holds Begin's read-then-write; applying is set while an Apply
	// runs in this process.
	jobMu    sync.Mutex
	applying bool
	// stateMu holds UpdateState's read-then-write.
	stateMu sync.Mutex
}

func (r *Runner) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}

	return r.Now()
}

func (r *Runner) log() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}

	return r.Log
}

// State reads whether twins are made in the background.
func (r *Runner) State(ctx context.Context) (State, error) {
	var s State

	err := bridgekit.GetJSON(ctx, r.KV, stateKey, &s)
	if errors.Is(err, bridgekit.ErrNotFound) {
		return State{}, nil
	}

	return s, err
}

// SetState keeps it.
func (r *Runner) SetState(ctx context.Context, s State) error {
	return bridgekit.PutJSON(ctx, r.KV, stateKey, s)
}

// UpdateState reads, changes and keeps the state under one lock, so picks,
// Review later and Apply don't write over each other.
func (r *Runner) UpdateState(ctx context.Context, change func(*State)) (State, error) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()

	s, err := r.State(ctx)
	if err != nil {
		return State{}, err
	}

	change(&s)

	return s, r.SetState(ctx, s)
}

// ErrNoMaterial is Materials refusing a spool's material as unknown: a
// custom material deleted since it was made.
var ErrNoMaterial = errors.New("twins: no such material")

// ErrUnsupported is an action this runner doesn't make.
var ErrUnsupported = errors.New("twins: action not supported")

// Do makes one action. A Materials stock read beforehand is passed in so a
// run reads it once; nil reads it when needed.
func (r *Runner) Do(ctx context.Context, a Action, stock []MSpool) error {
	switch a.Kind {
	case Link:
		return r.link(ctx, a.Materials, a.Spoolbook)
	case AddToMaterials:
		return r.addToMaterials(ctx, a, stock)
	case AddToSpoolbook:
		rep := r.addToSpoolbook(ctx, []Action{a}, stock)
		if len(rep.Failed) > 0 {
			return errors.New(rep.Failed[0].Reason)
		}

		return nil
	case Merge:
		return r.merge(ctx, a, stock)
	case Archive:
		archived, reason := true, "consumed"
		if err := r.Materials.Patch(ctx, a.Materials, Patch{Archived: &archived, Reason: &reason}); err != nil {
			return fmt.Errorf("archive spool %d, used up in Spoolbook: %w", a.Materials, err)
		}

		return nil
	case Finish:
		s, err := parsePath(a.Spoolbook)
		if err != nil {
			return err
		}

		if r.Finish == nil {
			return errors.New("not connected to Spoolbook")
		}

		return r.Finish(ctx, s)
	default:
		return fmt.Errorf("%w: %s", ErrUnsupported, a.Kind)
	}
}

func parsePath(path string) (spoolbook.Spool, error) {
	parts := strings.Split(path, "/")
	if len(parts) != 3 {
		return spoolbook.Spool{}, fmt.Errorf("%q is not a Spoolbook spool", path)
	}

	s := spoolbook.Spool{Brand: parts[0], Filament: parts[1], Spool: parts[2]}

	return s, s.Validate()
}

func (r *Runner) link(ctx context.Context, id int64, path string) error {
	return r.linkWith(ctx, id, path, nil)
}

// linkWith links a spool to one that has remaining already, nil for not known.
func (r *Runner) linkWith(ctx context.Context, id int64, path string, remaining *float64) error {
	s, err := parsePath(path)
	if err != nil {
		return err
	}

	var before *bridgekit.Link
	switch l, err := r.Links.Get(ctx, id); {
	case err == nil:
		before = &l
	case !errors.Is(err, bridgekit.ErrNotFound) && !errors.Is(err, bridgekit.ErrUnreadable):
		return fmt.Errorf("link %d to %s: %w", id, path, err)
	}

	if err := r.Links.Put(ctx, bridgekit.Link{OutsideSpool: id, Spool: s, Remaining: remaining}); err != nil {
		return fmt.Errorf("link %d to %s: %w", id, path, err)
	}

	if r.Relinked != nil {
		if err := r.Relinked(ctx, id, before); err != nil {
			r.log().Warn("could not move the spool's printer mark in spoolbook", "spool", id, "error", err)
		}
	}

	return nil
}

// addToMaterials makes the Materials twin of a spoolbook spool. The create is
// marked pending before it is sent; a pending one is looked for in the stock
// by its notes marker before it is sent again.
func (r *Runner) addToMaterials(ctx context.Context, a Action, stock []MSpool) error {
	if _, err := parsePath(a.Spoolbook); err != nil {
		return err
	}

	key := pendingPrefix + "m/" + a.Spoolbook

	var p pending

	switch err := bridgekit.GetJSON(ctx, r.KV, key, &p); {
	case err == nil:
		if stock == nil {
			var err error
			if stock, err = r.stock(ctx); err != nil {
				return err
			}
		}

		if id, ok := marked(stock, a.Spoolbook); ok {
			return r.finish(ctx, key, id, a.Spoolbook)
		}
	case !errors.Is(err, bridgekit.ErrNotFound):
		return err
	}

	material := a.Material
	if material == "" {
		if a.Custom == nil {
			return fmt.Errorf("no material for %s", a.Spoolbook)
		}

		var err error
		if material, err = r.custom(ctx, *a.Custom); err != nil {
			return err
		}
	}

	if err := bridgekit.PutJSON(ctx, r.KV, key, pending{Since: r.now()}); err != nil {
		return err
	}

	draft := Draft{Material: material, Package: a.Package, Remaining: a.Remaining, Notes: MarkerOf(a.Spoolbook)}

	id, err := r.Materials.Add(ctx, draft)
	if errors.Is(err, ErrNoMaterial) && a.Material == "" {
		// the custom material was deleted in Materials: make it again, once
		if err := r.KV.Delete(ctx, customPrefix+a.Custom.Key); err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
			return err
		}

		if draft.Material, err = r.custom(ctx, *a.Custom); err != nil {
			return err
		}

		id, err = r.Materials.Add(ctx, draft)
	}

	if err != nil {
		return fmt.Errorf("add the Materials twin of %s: %w", a.Spoolbook, err)
	}

	return r.finish(ctx, key, id, a.Spoolbook)
}

func (r *Runner) finish(ctx context.Context, key string, id int64, path string) error {
	if err := r.link(ctx, id, path); err != nil {
		return err
	}

	if err := r.KV.Delete(ctx, key); err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
		return err
	}

	return nil
}

// marked finds the spool not archived whose notes name path as its twin.
func marked(stock []MSpool, path string) (int64, bool) {
	for _, s := range stock {
		if got, ok := markedPath(s.Notes); ok && got == path && !s.Archived {
			return s.ID, true
		}
	}

	return 0, false
}

// custom finds or makes the custom material of one spoolbook color.
func (r *Runner) custom(ctx context.Context, c Custom) (string, error) {
	key := customPrefix + c.Key

	var held struct {
		UUID string `json:"uuid"`
	}

	err := bridgekit.GetJSON(ctx, r.KV, key, &held)
	if err == nil && held.UUID != "" {
		return held.UUID, nil
	}

	if err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
		return "", err
	}

	uuid, err := r.Materials.Custom(ctx, c)
	if err != nil {
		return "", fmt.Errorf("make the custom material %s: %w", c.Key, err)
	}

	held.UUID = uuid

	return uuid, bridgekit.PutJSON(ctx, r.KV, key, held)
}

// Failure is an action that didn't happen, and why.
type Failure struct {
	Action Action `json:"action"`
	Reason string `json:"reason"`
	// Code is CodeTokenScope when the token's Access refused it, so the
	// page words it itself.
	Code string `json:"code,omitempty"`
}

// CodeTokenScope marks a refusal for the token's Access.
const CodeTokenScope = "token-scope"

// Report is what a run did.
type Report struct {
	Done   int       `json:"done"`
	Failed []Failure `json:"failed,omitempty"`
	// Waiting counts the spools that wait on a person.
	Waiting int `json:"waiting"`
	// Lost counts the spoolbook spools whose Materials twin was deleted.
	Lost int `json:"lost"`
}

// Follow rewrites links to spoolbook spools a merge or rename moved, so a
// moved spool never looks untwinned.
func (r *Runner) Follow(ctx context.Context, moved []spoolbook.Move) error {
	if len(moved) == 0 {
		return nil
	}

	to := map[string]string{}
	for _, m := range moved {
		to[m.From] = m.To
	}

	links, err := r.Links.List(ctx)
	if err != nil {
		return err
	}

	for _, l := range links {
		dest, ok := to[l.Spool.String()]
		if !ok {
			continue
		}

		s, err := parsePath(dest)
		if err != nil {
			r.log().Warn("spoolbook moved a spool somewhere that isn't a spool path", "from", l.Spool.String(), "to", dest)
			continue
		}

		if err := r.Links.Move(ctx, l.OutsideSpool, l.Spool, s); err != nil {
			return err
		}
	}

	return nil
}

// stock reads Materials' spools, each with when it was read.
func (r *Runner) stock(ctx context.Context) ([]MSpool, error) {
	read := r.now()

	spools, err := r.Materials.Stock(ctx)
	if err != nil {
		return nil, err
	}

	spools = slices.Clone(spools)
	for i := range spools {
		spools[i].Read = read
	}

	return spools, nil
}

// Input reads what a plan is made from: the stock, the links and the picks.
func (r *Runner) Input(ctx context.Context, lib spoolbook.Library) (Input, error) {
	if err := r.Follow(ctx, lib.Moved); err != nil {
		return Input{}, err
	}

	stock, err := r.stock(ctx)
	if err != nil {
		return Input{}, err
	}

	links, err := r.Links.List(ctx)
	if err != nil {
		return Input{}, err
	}

	state, err := r.State(ctx)
	if err != nil {
		return Input{}, err
	}

	in := Input{Materials: stock, Library: lib, Links: map[int64]string{}, Picks: state.Picks}

	if in.Ends, err = r.ends(ctx); err != nil {
		return Input{}, err
	}
	if r.GTIN != nil {
		materialOf, known := map[string]string{}, map[string]string{}
		for _, s := range stock {
			if s.PackageUUID != "" {
				materialOf[s.PackageUUID] = s.MaterialUUID
			}
		}

		in.GTIN = func(pkg string) string {
			code, ok := known[pkg]
			if !ok {
				code = r.GTIN(ctx, materialOf[pkg], pkg)
				known[pkg] = code
			}

			return code
		}
	}

	for _, l := range links {
		in.Links[l.OutsideSpool] = l.Spool.String()
	}

	return in, nil
}

// Sync makes every twin the plan holds, once the first plan was applied;
// before that it does nothing. Undecided spools are counted.
func (r *Runner) Sync(ctx context.Context, lib spoolbook.Library) (Report, error) {
	state, err := r.State(ctx)
	if err != nil || state.Started.IsZero() {
		return Report{}, err
	}

	// plan and run under one lock: a plan read before another run made its
	// twins would make them again
	r.mu.Lock()
	defer r.mu.Unlock()

	in, err := r.Input(ctx, lib)
	if err != nil {
		return Report{}, err
	}

	plan := Build(in)
	rep := r.run(ctx, plan, in.Materials, nil)

	if ctx.Err() != nil {
		// stopped mid-run: actions not made must not count as carried
		return rep, ctx.Err()
	}

	return rep, r.KeepEnds(ctx, plan, in.Ends, rep)
}

func endsKey(id int64) string { return endsPrefix + strconv.FormatInt(id, 10) }

func (r *Runner) ends(ctx context.Context) (map[int64]Ends, error) {
	keys, err := r.KV.List(ctx, endsPrefix)
	if err != nil {
		return nil, err
	}

	out := map[int64]Ends{}

	for _, k := range keys {
		id, err := strconv.ParseInt(strings.TrimPrefix(k, endsPrefix), 10, 64)
		if err != nil {
			continue
		}

		var e Ends
		switch err := bridgekit.GetJSON(ctx, r.KV, k, &e); {
		case err == nil:
			out[id] = e
		case !errors.Is(err, bridgekit.ErrNotFound) && !errors.Is(err, bridgekit.ErrUnreadable):
			return nil, err
		}
	}

	return out, nil
}

// KeepEnds stores each link's ends as the plan saw them, once its actions
// are made: an end carried across counts as seen on both sides, and a link
// whose action failed keeps what it had, so the next run tries again.
func (r *Runner) KeepEnds(ctx context.Context, plan Plan, before map[int64]Ends, rep Report) error {
	failed := map[int64]bool{}
	for _, f := range rep.Failed {
		failed[f.Action.Materials] = true
	}

	for id, now := range plan.Ends {
		if failed[id] {
			continue
		}

		for _, g := range plan.Groups {
			for _, a := range g.Actions {
				if a.Materials == id && (a.Kind == Archive || a.Kind == Finish) {
					now = Ends{Archived: true, Finished: true, Path: now.Path}
				}
			}
		}

		if old, ok := before[id]; ok && old == now {
			continue
		}

		if err := bridgekit.PutJSON(ctx, r.KV, endsKey(id), now); err != nil {
			return err
		}
	}

	return nil
}

// Run makes a plan's actions, each on its own: one failing doesn't stop the
// rest. progress, when set, hears after each action.
func (r *Runner) Run(ctx context.Context, plan Plan, stock []MSpool, progress func(Report)) Report {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.run(ctx, plan, stock, progress)
}

func (r *Runner) run(ctx context.Context, plan Plan, stock []MSpool, progress func(Report)) Report {
	rep := Report{Lost: len(plan.Lost)}

	var creates []Action

	for _, g := range plan.Groups {
		for _, a := range g.Actions {
			if ctx.Err() != nil {
				return rep
			}

			if a.Kind == Undecided {
				rep.Waiting++
				continue
			}

			if a.Kind == AddToSpoolbook {
				creates = append(creates, a)
				continue
			}

			if err := r.Do(ctx, a, stock); err != nil {
				if errors.Is(err, ErrUnsupported) {
					continue
				}

				rep.Failed = append(rep.Failed, Failure{Action: a, Reason: err.Error()})
				r.log().Warn("could not make a twin", "kind", a.Kind, "materials", a.Materials, "spoolbook", a.Spoolbook, "error", err)
			} else {
				rep.Done++
			}

			if progress != nil {
				progress(rep)
			}
		}
	}

	for len(creates) > 0 && ctx.Err() == nil {
		n := min(len(creates), spoolbook.MaxCreate)
		batch := r.addToSpoolbook(ctx, creates[:n], stock)
		creates = creates[n:]

		rep.Done += batch.Done
		rep.Failed = append(rep.Failed, batch.Failed...)

		if progress != nil {
			progress(rep)
		}
	}

	return rep
}

// addToSpoolbook makes the spoolbook twins of Materials spools in one
// request, keyed by the Materials spool: spoolbook answers the spool it
// already made for a key, so a lost answer is sent again safely.
func (r *Runner) addToSpoolbook(ctx context.Context, actions []Action, stock []MSpool) Report {
	var rep Report

	fail := func(a Action, reason string) {
		rep.Failed = append(rep.Failed, Failure{Action: a, Reason: reason})
	}

	sb := r.client()
	if sb == nil {
		for _, a := range actions {
			fail(a, "not connected to Spoolbook")
		}

		return rep
	}

	if stock == nil {
		var err error
		if stock, err = r.stock(ctx); err != nil {
			for _, a := range actions {
				fail(a, err.Error())
			}

			return rep
		}
	}

	byID := map[int64]MSpool{}
	for _, m := range stock {
		byID[m.ID] = m
	}

	var (
		send []spoolbook.CreateSpool
		sent []Action
	)

	for _, a := range actions {
		m, ok := byID[a.Materials]

		switch {
		case !ok:
			fail(a, "the Materials spool is gone")
			continue
		case a.Target == nil:
			fail(a, "nothing says what to add it as")
			continue
		case m.UUID == "":
			fail(a, "the Materials spool has no uuid")
			continue
		}

		c, _ := createOf(m, *a.Target)
		send, sent = append(send, c), append(sent, a)
	}

	if len(send) == 0 {
		return rep
	}

	res, err := r.create(ctx, sb, send)
	if err != nil {
		for _, a := range sent {
			if spoolbook.InsufficientScope(err) {
				rep.Failed = append(rep.Failed, Failure{Action: a, Reason: setup.TokenScope, Code: CodeTokenScope})
				continue
			}

			fail(a, err.Error())
		}

		return rep
	}

	answers := map[string]spoolbook.Created{}
	for _, c := range res.Spools {
		answers[c.Key] = c
	}

	for _, a := range sent {
		c, ok := answers[CreateKey(byID[a.Materials].UUID)]

		switch {
		case !ok:
			fail(a, "Spoolbook didn't answer for this spool")
		case c.Error != nil:
			fail(a, c.Error.Title)
		default:
			if err := r.linkMade(ctx, byID[a.Materials], c); err != nil {
				fail(a, err.Error())
			} else {
				rep.Done++
			}
		}
	}

	return rep
}

// create sends new spools. Spoolbook refuses one whose time is ahead of its
// clock, so those it calls invalid go again without: a wrong clock here costs
// the time, not the spool.
func (r *Runner) create(ctx context.Context, sb Spoolbook, spools []spoolbook.CreateSpool) (spoolbook.CreateResult, error) {
	res, err := sb.Create(ctx, spools)
	if err != nil {
		return res, err
	}

	invalid := map[string]bool{}
	for _, c := range res.Spools {
		if c.Error != nil && c.Error.Code == spoolbook.CreateInvalid {
			invalid[c.Key] = true
		}
	}

	var again []spoolbook.CreateSpool
	for _, c := range spools {
		if invalid[c.Key] && c.At != "" {
			c.At = ""
			again = append(again, c)
		}
	}

	if len(again) == 0 {
		return res, nil
	}

	second, err := sb.Create(ctx, again)
	if err != nil {
		// the others were made: these fail with their first answer, and the
		// next run sends them again
		r.log().Warn("could not add spools again without their time", "spools", len(again), "error", err)
		return res, nil
	}

	r.log().Warn("spoolbook refused new spools as invalid; sent again without their time. If they went through, check this machine's clock",
		"spools", len(again))

	answers := map[string]spoolbook.Created{}
	for _, c := range second.Spools {
		answers[c.Key] = c
	}

	for i, c := range res.Spools {
		if a, ok := answers[c.Key]; ok {
			res.Spools[i] = a
		}
	}

	res.Revision = second.Revision

	return res, nil
}

// linkMade links a spool to the twin made for it. One not created now is from
// a run whose answer was lost, with the amount of then.
func (r *Runner) linkMade(ctx context.Context, m MSpool, made spoolbook.Created) error {
	var (
		sent *float64
		at   time.Time
	)

	if made.Created {
		// to a tenth of a gram, as the bridge compares it
		left := math.Round(max(m.Remaining, 0)*10) / 10
		sent, at = &left, m.Read
	}

	if err := r.linkWith(ctx, m.ID, made.Path, sent); err != nil {
		return err
	}

	if r.Made != nil {
		if err := r.Made(ctx, m.ID, at); err != nil {
			r.log().Warn("could not queue what a new twin's spool has left now", "spool", m.ID, "error", err)
		}
	}

	return nil
}

// createOf is what spoolbook's create gets for a Materials spool: keyed by
// its uuid, with what was left when the stock was read and, for a printer's
// spool, its tag. False for a spool with no uuid.
func createOf(m MSpool, target spoolbook.CreateTarget) (spoolbook.CreateSpool, bool) {
	if m.UUID == "" {
		return spoolbook.CreateSpool{}, false
	}

	left := m.Remaining
	c := spoolbook.CreateSpool{Key: CreateKey(m.UUID), Target: target, Remaining: &left}
	if !m.Read.IsZero() {
		c.At = spoolbook.Stamp(m.Read)
	}

	if m.Source == "printer" {
		c.Tag = m.UUID
	}

	return c, true
}

// CreateKey is a Materials spool's key in spoolbook's create route: its
// uuid, which no other Materials database reuses, unlike its id.
func CreateKey(uuid string) string { return "materials/" + uuid }

// merge folds a hand-made Materials twin into the spool a printer read from
// the same tag, and moves the link to it. When Materials refuses the merge
// (another material, say), the tag spool takes the link and the hand twin is
// archived, its place carried over. A hand twin on a tool waits until it
// comes off.
func (r *Runner) merge(ctx context.Context, a Action, stock []MSpool) error {
	if stock == nil {
		var err error
		if stock, err = r.stock(ctx); err != nil {
			return err
		}
	}

	var err error

	// an archived hand twin has left stock: Materials won't merge it, and
	// only the link moves
	if hand, ok := spoolIn(stock, a.Materials); !ok || !hand.Archived {
		err = r.Materials.Merge(ctx, a.Materials, a.Into)
	}

	switch {
	case err == nil, errors.Is(err, ErrArchived):
	case errors.Is(err, ErrOnTool):
		return fmt.Errorf("spool %d is on a printer tool; it merges once it comes off: %w", a.Materials, err)
	case errors.Is(err, ErrMergeRefused):
		if err := r.replace(ctx, a, stock); err != nil {
			return err
		}
	default:
		return fmt.Errorf("merge spool %d into %d: %w", a.Materials, a.Into, err)
	}

	if err := r.link(ctx, a.Into, a.Spoolbook); err != nil {
		return err
	}

	if err := r.Links.Delete(ctx, a.Materials); err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
		return err
	}

	return nil
}

// replace archives a hand twin Materials won't merge, after moving its
// location to the tag spool.
func (r *Runner) replace(ctx context.Context, a Action, stock []MSpool) error {
	if stock == nil {
		var err error
		if stock, err = r.stock(ctx); err != nil {
			return err
		}
	}

	// as a merge does: the location only where the tag spool has none
	hand, _ := spoolIn(stock, a.Materials)
	if tag, ok := spoolIn(stock, a.Into); hand.LocationID != nil && ok && tag.LocationID == nil {
		if err := r.Materials.Patch(ctx, a.Into, Patch{LocationID: hand.LocationID}); err != nil {
			return fmt.Errorf("move spool %d to its twin's place: %w", a.Into, err)
		}
	}

	archived, reason, note := true, "other", ReplacedNote
	if err := r.Materials.Patch(ctx, a.Materials, Patch{Archived: &archived, Reason: &reason, ReasonNote: &note}); err != nil {
		return fmt.Errorf("archive spool %d: %w", a.Materials, err)
	}

	return nil
}

func spoolIn(stock []MSpool, id int64) (MSpool, bool) {
	for _, m := range stock {
		if m.ID == id {
			return m, true
		}
	}

	return MSpool{}, false
}

// Use sets the library's client: on connecting, and nil on disconnecting.
func (r *Runner) Use(sb Spoolbook) {
	r.spoolbookMu.Lock()
	defer r.spoolbookMu.Unlock()

	r.spoolbook = sb
}

func (r *Runner) client() Spoolbook {
	r.spoolbookMu.RLock()
	defer r.spoolbookMu.RUnlock()

	return r.spoolbook
}

// ErrLinked is a Materials spool that already has a spoolbook twin.
var ErrLinked = errors.New("twins: the spool is already linked")

// ErrNotFree is a Materials spool gone from stock, or archived.
var ErrNotFree = errors.New("twins: the spool isn't in stock")

// ErrPlanned is a Materials spool the plan links rather than adds, such as
// one whose notes name its spoolbook spool.
var ErrPlanned = errors.New("twins: the plan links the spool")

// ErrApplying is a create asked for while the first plan is being applied.
var ErrApplying = errors.New("twins: the plan is being applied")

// ErrNoSpoolbook is a create with no spoolbook connected, or one spoolbook
// didn't answer.
var ErrNoSpoolbook = errors.New("twins: spoolbook can't be reached")

// CreateError is spoolbook's own answer when it didn't make the twin.
type CreateError struct{ Reason string }

func (e *CreateError) Error() string { return "twins: spoolbook didn't add the spool: " + e.Reason }

// LinkError is a twin spoolbook made that couldn't be linked. Path is the
// new spool.
type LinkError struct {
	Path string
	Err  error
}

func (e *LinkError) Error() string { return "twins: link " + e.Path + ": " + e.Err.Error() }
func (e *LinkError) Unwrap() error { return e.Err }

// Create makes the spoolbook twin of one Materials spool and links it, as a
// sync does for a spool picked to be added: the plan's own target (the color
// it matched or the person picked, else what Materials knows of it). It
// answers the new spool's path. The person's picks aren't changed.
func (r *Runner) Create(ctx context.Context, lib spoolbook.Library, id int64) (string, error) {
	r.jobMu.Lock()
	applying := r.applying
	r.jobMu.Unlock()
	if applying {
		return "", ErrApplying
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	in, err := r.Input(ctx, lib)
	if err != nil {
		return "", err
	}

	if _, ok := in.Links[id]; ok {
		return "", ErrLinked
	}

	m, ok := spoolIn(in.Materials, id)
	if !ok || m.Archived {
		return "", ErrNotFree
	}

	// pick it to be added, for this plan only
	in.Picks.Twins = maps.Clone(in.Picks.Twins)
	if in.Picks.Twins == nil {
		in.Picks.Twins = map[int64]string{}
	}
	in.Picks.Twins[id] = ""
	in.Picks.Skip = slices.DeleteFunc(slices.Clone(in.Picks.Skip), func(k string) bool {
		return k == "m/"+strconv.FormatInt(id, 10)
	})

	var target *spoolbook.CreateTarget
	for _, g := range Build(in).Groups {
		for _, a := range g.Actions {
			if a.Kind == AddToSpoolbook && a.Materials == id {
				target = a.Target
			}
		}
	}
	if target == nil {
		return "", ErrPlanned
	}

	sb := r.client()
	if sb == nil {
		return "", ErrNoSpoolbook
	}

	c, ok := createOf(m, *target)
	if !ok {
		return "", ErrNotFree
	}

	res, err := r.create(ctx, sb, []spoolbook.CreateSpool{c})
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoSpoolbook, err)
	}

	for _, made := range res.Spools {
		switch {
		case made.Key != c.Key:
			continue
		case made.Error != nil:
			return "", &CreateError{Reason: made.Error.Title}
		}

		if err := r.linkMade(ctx, m, made); err != nil {
			return made.Path, &LinkError{Path: made.Path, Err: err}
		}

		return made.Path, nil
	}

	return "", fmt.Errorf("%w: no answer for the spool", ErrNoSpoolbook)
}
