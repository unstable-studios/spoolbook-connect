package twins

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
	"github.com/unstable-studios/spoolbook-connect/internal/match"
	"github.com/unstable-studios/spoolbook-connect/internal/setup"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// fakeMaterials is Materials in memory. lose drops the next Add's answer
// after the spool is made, as a crash between the two would.
type fakeMaterials struct {
	// onStock runs once the stock was read
	onStock func()
	stock   []MSpool
	next    int64
	customs map[string]Custom
	adds    int
	lose    bool
	gone    map[string]bool
	merge   error
	merged  [][2]int64
	patches map[int64][]Patch
}

func (f *fakeMaterials) Stock(context.Context) ([]MSpool, error) {
	stock := f.stock
	if f.onStock != nil {
		f.onStock()
	}

	return stock, nil
}

func (f *fakeMaterials) Add(_ context.Context, d Draft) (int64, error) {
	if f.gone[d.Material] {
		return 0, ErrNoMaterial
	}

	f.adds++
	f.next++
	id := 100 + f.next
	f.stock = append(f.stock, MSpool{Spool: match.Spool{ID: id, MaterialUUID: d.Material, Remaining: d.Remaining}, Notes: d.Notes})

	if f.lose {
		f.lose = false
		return 0, errors.New("connection reset")
	}

	return id, nil
}

func (f *fakeMaterials) Patch(_ context.Context, id int64, p Patch) error {
	if f.patches == nil {
		f.patches = map[int64][]Patch{}
	}

	f.patches[id] = append(f.patches[id], p)

	return nil
}

func (f *fakeMaterials) Custom(_ context.Context, c Custom) (string, error) {
	if f.customs == nil {
		f.customs = map[string]Custom{}
	}

	uuid := "custom-" + c.Key + "-" + string(rune('a'+len(f.customs)))
	f.customs[uuid] = c

	return uuid, nil
}

func (f *fakeMaterials) Merge(_ context.Context, id, into int64) error {
	if f.merge != nil {
		return f.merge
	}

	f.merged = append(f.merged, [2]int64{id, into})

	return nil
}

// fakeSpoolbook makes spools at "<variant or opt>/<key id>", refusing keys
// listed in refuse.
type fakeSpoolbook struct {
	// had is the keys whose spool an earlier create made
	had map[string]bool
	// behind refuses every time, as one ahead of spoolbook's clock
	behind   bool
	requests [][]spoolbook.CreateSpool
	refuse   map[string]bool
}

func (f *fakeSpoolbook) Create(_ context.Context, spools []spoolbook.CreateSpool) (spoolbook.CreateResult, error) {
	f.requests = append(f.requests, spools)

	var res spoolbook.CreateResult

	for _, c := range spools {
		if f.behind && c.At != "" {
			res.Spools = append(res.Spools, spoolbook.Created{Key: c.Key, Error: &struct {
				Code  string `json:"code"`
				Title string `json:"title"`
			}{spoolbook.CreateInvalid, "at is in the future."}})

			continue
		}

		if f.refuse[c.Key] {
			res.Spools = append(res.Spools, spoolbook.Created{Key: c.Key, Error: &struct {
				Code  string `json:"code"`
				Title string `json:"title"`
			}{"no-color", "No such color"}})

			continue
		}

		res.Spools = append(res.Spools, spoolbook.Created{
			Key: c.Key, Created: !f.had[c.Key], Path: "made/" + strings.ReplaceAll(c.Key, "/", "-") + "/1",
		})
	}

	return res, nil
}

func runner(m *fakeMaterials) (*Runner, *bridgekit.Links) {
	kv := bridgekit.NewMemKV()
	links := bridgekit.NewLinks(kv, "Materials spool")

	return &Runner{KV: kv, Links: links, Materials: m, Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}, links
}

// busyKV refuses every read, as Connect's store does while its slots are taken.
type busyKV struct{ bridgekit.KV }

var errBusy = errors.New("busy")

func (busyKV) Get(context.Context, string) ([]byte, error) { return nil, errBusy }

// A link or an end the store doesn't give is not one that isn't there.
func TestBusyStoreIsNotAMissingRecord(t *testing.T) {
	r, links := runner(&fakeMaterials{})
	ctx := context.Background()
	_ = links.Put(ctx, bridgekit.Link{OutsideSpool: 1, Spool: spoolbook.Spool{Brand: "b", Filament: "f", Spool: "old"}})
	_ = r.KV.Put(ctx, endsKey(1), []byte("{}"))

	kv := r.KV
	r.KV, r.Links = busyKV{kv}, bridgekit.NewLinks(busyKV{kv}, "Materials spool")
	r.Relinked = func(context.Context, int64, *bridgekit.Link) error { t.Error("relinked"); return nil }

	if err := r.link(ctx, 1, "b/f/new"); !errors.Is(err, errBusy) {
		t.Errorf("link: %v", err)
	}

	if l, _ := links.Get(ctx, 1); l.Spool.Spool != "old" {
		t.Errorf("link %+v", l)
	}

	if _, err := r.ends(ctx); !errors.Is(err, errBusy) {
		t.Errorf("ends: %v", err)
	}
}

func TestAddToMaterialsLinksTheNewSpool(t *testing.T) {
	m := &fakeMaterials{}
	r, links := runner(m)
	ctx := context.Background()

	a := Action{Kind: AddToMaterials, Spoolbook: "prusament/pla/3", Material: galaxyOPT, Remaining: 1000}
	if err := r.Do(ctx, a, nil); err != nil {
		t.Fatal(err)
	}

	l, err := links.Get(ctx, 101)
	if err != nil || l.Spool.String() != "prusament/pla/3" {
		t.Fatalf("link %+v %v", l, err)
	}

	if m.stock[0].Notes != "spoolbook: prusament/pla/3" || m.stock[0].Remaining != 1000 {
		t.Fatalf("spool %+v", m.stock[0])
	}
}

func TestAddToMaterialsFindsALostAnswerInsteadOfAddingAgain(t *testing.T) {
	m := &fakeMaterials{lose: true}
	r, links := runner(m)
	ctx := context.Background()
	a := Action{Kind: AddToMaterials, Spoolbook: "prusament/pla/3", Material: galaxyOPT}

	if err := r.Do(ctx, a, nil); err == nil {
		t.Fatal("a lost answer reported as done")
	}

	if err := r.Do(ctx, a, nil); err != nil {
		t.Fatal(err)
	}

	if m.adds != 1 {
		t.Fatalf("%d spools added, want the first one found again", m.adds)
	}

	if l, err := links.Get(ctx, 101); err != nil || l.Spool.String() != "prusament/pla/3" {
		t.Fatalf("link %+v %v", l, err)
	}

	if _, err := r.KV.Get(ctx, pendingPrefix+"m/prusament/pla/3"); !errors.Is(err, bridgekit.ErrNotFound) {
		t.Fatalf("pending record left behind: %v", err)
	}
}

func TestCustomMaterialIsMadeOncePerColorAndRemadeWhenDeleted(t *testing.T) {
	m := &fakeMaterials{gone: map[string]bool{}}
	r, _ := runner(m)
	ctx := context.Background()
	c := &Custom{Key: "prusament/pla/orange", Name: "PLA Orange", Brand: "Prusament", Type: "PLA"}

	for _, path := range []string{"prusament/pla/4", "prusament/pla/7"} {
		if err := r.Do(ctx, Action{Kind: AddToMaterials, Spoolbook: path, Custom: c}, nil); err != nil {
			t.Fatal(err)
		}
	}

	if len(m.customs) != 1 || m.stock[0].MaterialUUID != m.stock[1].MaterialUUID {
		t.Fatalf("%d custom materials for one color", len(m.customs))
	}

	m.gone[m.stock[0].MaterialUUID] = true

	if err := r.Do(ctx, Action{Kind: AddToMaterials, Spoolbook: "prusament/pla/8", Custom: c}, nil); err != nil {
		t.Fatal(err)
	}

	if len(m.customs) != 2 || m.gone[m.stock[2].MaterialUUID] {
		t.Fatalf("the deleted custom material wasn't made again: %+v", m.customs)
	}
}

func TestSyncWaitsForTheFirstPlan(t *testing.T) {
	m := &fakeMaterials{}
	r, _ := runner(m)
	ctx := context.Background()
	lib := shelf().Library

	if rep, err := r.Sync(ctx, lib); err != nil || rep.Done != 0 || m.adds != 0 {
		t.Fatalf("synced before the first plan: %+v %v", rep, err)
	}

	if err := r.SetState(ctx, State{Started: r.now()}); err != nil {
		t.Fatal(err)
	}

	rep, err := r.Sync(ctx, lib)
	if err != nil {
		t.Fatal(err)
	}

	// every spool not finished gets a twin; the second sync finds nothing to do
	if m.adds != 5 || rep.Done != 5 || len(rep.Failed) != 0 {
		t.Fatalf("adds %d report %+v", m.adds, rep)
	}

	if rep, err = r.Sync(ctx, lib); err != nil || rep.Done != 0 || m.adds != 5 {
		t.Fatalf("second sync %+v %v, adds %d", rep, err, m.adds)
	}
}

func TestFollowRewritesMovedLinks(t *testing.T) {
	r, links := runner(&fakeMaterials{})
	ctx := context.Background()

	if err := links.Put(ctx, bridgekit.Link{OutsideSpool: 5, Spool: spoolbook.Spool{Brand: "old", Filament: "pla", Spool: "1"}}); err != nil {
		t.Fatal(err)
	}

	if err := r.Follow(ctx, []spoolbook.Move{{From: "old/pla/1", To: "new/pla/9"}, {From: "x/y/z", To: "not a path"}}); err != nil {
		t.Fatal(err)
	}

	if l, _ := links.Get(ctx, 5); l.Spool.String() != "new/pla/9" {
		t.Fatalf("link %s", l.Spool)
	}
}

// Moved, it is the same spool: what was last queued stands, so a weight told
// of again isn't sent over a weighing.
func TestFollowKeepsWhatWasQueued(t *testing.T) {
	r, links := runner(&fakeMaterials{})
	ctx := context.Background()
	old := spoolbook.Spool{Brand: "old", Filament: "pla", Spool: "1"}
	left := 690.0
	_ = links.Put(ctx, bridgekit.Link{OutsideSpool: 5, Spool: old, Remaining: &left})

	if err := r.Follow(ctx, []spoolbook.Move{{From: "old/pla/1", To: "new/pla/9"}}); err != nil {
		t.Fatal(err)
	}

	if l, _ := links.Get(ctx, 5); l.Spool.String() != "new/pla/9" || l.Remaining == nil || *l.Remaining != 690 {
		t.Fatalf("link %+v", l)
	}
}

func TestRunCountsWaitingAndKeepsGoingPastAFailure(t *testing.T) {
	r, _ := runner(&fakeMaterials{})
	plan := Plan{Lost: []string{"a/b/c"}, Groups: []Group{{Actions: []Action{
		{Kind: Undecided, Materials: 1},
		{Kind: Link, Materials: 2, Spoolbook: "not a path"},
		{Kind: Link, Materials: 3, Spoolbook: "a/b/3"},
	}}}}

	rep := r.Run(context.Background(), plan, nil, nil)
	if rep.Waiting != 1 || rep.Done != 1 || len(rep.Failed) != 1 || rep.Lost != 1 ||
		!strings.Contains(rep.Failed[0].Reason, "not a Spoolbook spool") {
		t.Fatalf("report %+v", rep)
	}
}

func TestSyncsAtOnceMakeEachTwinOnce(t *testing.T) {
	m := &lockedMaterials{fakeMaterials: &fakeMaterials{}}
	r, _ := runner(m.fakeMaterials)
	r.Materials = m
	ctx := context.Background()
	_ = r.SetState(ctx, State{Started: r.now()})

	in := shelf()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := r.Sync(ctx, in.Library); err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()

	// each spoolbook spool without a twin gets one Materials spool
	first := m.adds()
	if _, err := r.Sync(ctx, in.Library); err != nil {
		t.Fatal(err)
	}

	if m.adds() != first {
		t.Fatalf("a later sync added %d more", m.adds()-first)
	}

	paths := map[string]int{}
	for _, s := range m.stock() {
		if p, ok := markedPath(s.Notes); ok {
			paths[p]++
		}
	}

	for p, n := range paths {
		if n != 1 {
			t.Fatalf("%s has %d Materials twins", p, n)
		}
	}
}

// lockedMaterials makes the fake safe to call from several goroutines.
type lockedMaterials struct {
	mu sync.Mutex
	*fakeMaterials
}

func (l *lockedMaterials) Stock(ctx context.Context) ([]MSpool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.fakeMaterials.stock), nil
}

func (l *lockedMaterials) Add(ctx context.Context, d Draft) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.fakeMaterials.Add(ctx, d)
}

func (l *lockedMaterials) Custom(ctx context.Context, c Custom) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.fakeMaterials.Custom(ctx, c)
}

func (l *lockedMaterials) adds() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.fakeMaterials.adds
}

func (l *lockedMaterials) stock() []MSpool {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.fakeMaterials.stock)
}

func TestAddToSpoolbookSendsBatchesAndLinks(t *testing.T) {
	var stock []MSpool
	var plan Plan

	g := Group{}
	for i := int64(1); i <= 60; i++ {
		m := MSpool{Spool: match.Spool{ID: i, UUID: fmt.Sprintf("u-%d", i), Remaining: float64(i)}}
		if i == 2 {
			m.Source, m.UUID = "printer", "tag-2"
		}

		stock = append(stock, m)
		g.Actions = append(g.Actions, Action{Kind: AddToSpoolbook, Materials: i, Target: &spoolbook.CreateTarget{OPT: "opt"}})
	}

	plan.Groups = []Group{g}
	sb := &fakeSpoolbook{refuse: map[string]bool{"materials/u-7": true}}
	r, links := runner(&fakeMaterials{stock: stock})
	r.Use(sb)

	rep := r.Run(context.Background(), plan, stock, nil)

	if len(sb.requests) != 2 || len(sb.requests[0]) != spoolbook.MaxCreate || len(sb.requests[1]) != 10 {
		t.Fatalf("%d requests", len(sb.requests))
	}

	first := sb.requests[0]
	if first[1].Tag != "tag-2" || first[0].Tag != "" || *first[2].Remaining != 3 || first[2].Key != "materials/u-3" {
		t.Fatalf("sent %+v", first[:3])
	}

	if rep.Done != 59 || len(rep.Failed) != 1 || rep.Failed[0].Reason != "No such color" {
		t.Fatalf("report %+v", rep)
	}

	if l, err := links.Get(context.Background(), 3); err != nil || l.Spool.String() != "made/materials-u-3/1" {
		t.Fatalf("link %+v %v", l, err)
	}
}

func TestMergeMovesTheLink(t *testing.T) {
	m := &fakeMaterials{}
	r, links := runner(m)
	ctx := context.Background()

	if err := links.Put(ctx, bridgekit.Link{OutsideSpool: 12, Spool: spoolbook.Spool{Brand: "p", Filament: "pla", Spool: "6"}}); err != nil {
		t.Fatal(err)
	}

	if err := r.Do(ctx, Action{Kind: Merge, Materials: 12, Into: 13, Spoolbook: "p/pla/6"}, nil); err != nil {
		t.Fatal(err)
	}

	if len(m.merged) != 1 || m.merged[0] != [2]int64{12, 13} {
		t.Fatalf("merged %v", m.merged)
	}

	if _, err := links.Get(ctx, 12); !errors.Is(err, bridgekit.ErrNotFound) {
		t.Fatalf("hand twin still linked: %v", err)
	}

	if l, err := links.Get(ctx, 13); err != nil || l.Spool.String() != "p/pla/6" {
		t.Fatalf("tag spool link %+v %v", l, err)
	}
}

func TestRefusedMergeArchivesTheHandTwin(t *testing.T) {
	place := int64(4)
	m := &fakeMaterials{merge: ErrMergeRefused, stock: []MSpool{{Spool: match.Spool{ID: 12}, LocationID: &place}, {Spool: match.Spool{ID: 13}}}}
	r, links := runner(m)
	ctx := context.Background()

	if err := r.Do(ctx, Action{Kind: Merge, Materials: 12, Into: 13, Spoolbook: "p/pla/6"}, nil); err != nil {
		t.Fatal(err)
	}

	if p := m.patches[13]; len(p) != 1 || *p[0].LocationID != 4 {
		t.Fatalf("tag spool patches %+v, want the hand twin's place", p)
	}

	if p := m.patches[12]; len(p) != 1 || !*p[0].Archived || *p[0].Reason != "other" || *p[0].ReasonNote != ReplacedNote {
		t.Fatalf("hand twin patches %+v", p)
	}

	if l, err := links.Get(ctx, 13); err != nil || l.Spool.String() != "p/pla/6" {
		t.Fatalf("tag spool link %+v %v", l, err)
	}
}

func TestMergeWaitsForASpoolOnATool(t *testing.T) {
	m := &fakeMaterials{merge: ErrOnTool}
	r, links := runner(m)
	ctx := context.Background()

	if err := links.Put(ctx, bridgekit.Link{OutsideSpool: 12, Spool: spoolbook.Spool{Brand: "p", Filament: "pla", Spool: "6"}}); err != nil {
		t.Fatal(err)
	}

	if err := r.Do(ctx, Action{Kind: Merge, Materials: 12, Into: 13, Spoolbook: "p/pla/6"}, nil); !errors.Is(err, ErrOnTool) {
		t.Fatalf("err %v", err)
	}

	if _, err := links.Get(ctx, 12); err != nil || len(m.patches) != 0 {
		t.Fatalf("changed something while the spool is on a tool: %v %v", err, m.patches)
	}
}

func TestMergeIntoAnArchivedHandTwinOnlyMovesTheLink(t *testing.T) {
	m := &fakeMaterials{stock: []MSpool{
		{Spool: match.Spool{ID: 12}, Archived: true},
		{Spool: match.Spool{ID: 13, Source: "printer"}},
	}}
	r, links := runner(m)
	ctx := context.Background()

	_ = links.Put(ctx, bridgekit.Link{OutsideSpool: 12, Spool: spoolbook.Spool{Brand: "p", Filament: "pla", Spool: "6"}})

	if err := r.Do(ctx, Action{Kind: Merge, Materials: 12, Into: 13, Spoolbook: "p/pla/6"}, m.stock); err != nil {
		t.Fatal(err)
	}

	if len(m.merged) != 0 {
		t.Fatalf("merged an archived spool: %v", m.merged)
	}

	if l, err := links.Get(ctx, 13); err != nil || l.Spool.String() != "p/pla/6" {
		t.Fatalf("tag link %+v %v", l, err)
	}
}

func TestSyncArchivesOnceAndDoesNotFlipBack(t *testing.T) {
	m := &fakeMaterials{stock: []MSpool{{Spool: match.Spool{ID: 5}}}}
	r, links := runner(m)
	ctx := context.Background()
	var finished []string
	r.Finish = func(_ context.Context, s spoolbook.Spool) error { finished = append(finished, s.String()); return nil }

	if err := links.Put(ctx, bridgekit.Link{OutsideSpool: 5, Spool: spoolbook.Spool{Brand: "p", Filament: "pla", Spool: "1"}}); err != nil {
		t.Fatal(err)
	}

	if err := r.SetState(ctx, State{Started: r.now()}); err != nil {
		t.Fatal(err)
	}

	lib := func(done string) spoolbook.Library {
		return spoolbook.Library{Filaments: []spoolbook.LibraryFilament{{
			ID: "p/pla", Colors: []spoolbook.LibraryColor{{ID: "c"}},
			Spools: []spoolbook.LibrarySpool{{ID: "1", Color: "c", Finished: done}},
		}}}
	}

	// first sight records; then spoolbook marks it used up
	for _, done := range []string{"", "2026-12-10"} {
		if _, err := r.Sync(ctx, lib(done)); err != nil {
			t.Fatal(err)
		}
	}

	if p := m.patches[5]; len(p) != 1 || !*p[0].Archived || *p[0].Reason != "consumed" {
		t.Fatalf("patches %+v", m.patches)
	}

	// Materials archived it; spoolbook brings it back: nothing flips
	m.stock[0].Archived = true
	for range 2 {
		if _, err := r.Sync(ctx, lib("")); err != nil {
			t.Fatal(err)
		}
	}

	if len(finished) != 0 || len(m.patches[5]) != 1 {
		t.Fatalf("flipped back: finished %v patches %+v", finished, m.patches[5])
	}
}

func TestSyncFinishesInSpoolbookWhenArchivedInMaterials(t *testing.T) {
	m := &fakeMaterials{stock: []MSpool{{Spool: match.Spool{ID: 5}}}}
	r, links := runner(m)
	ctx := context.Background()
	var finished []string
	r.Finish = func(_ context.Context, s spoolbook.Spool) error { finished = append(finished, s.String()); return nil }

	_ = links.Put(ctx, bridgekit.Link{OutsideSpool: 5, Spool: spoolbook.Spool{Brand: "p", Filament: "pla", Spool: "1"}})
	_ = r.SetState(ctx, State{Started: r.now()})
	lib := spoolbook.Library{Filaments: []spoolbook.LibraryFilament{{
		ID: "p/pla", Colors: []spoolbook.LibraryColor{{ID: "c"}}, Spools: []spoolbook.LibrarySpool{{ID: "1", Color: "c"}},
	}}}

	if _, err := r.Sync(ctx, lib); err != nil {
		t.Fatal(err)
	}

	m.stock[0].Archived = true
	for range 2 {
		if _, err := r.Sync(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	if !slices.Equal(finished, []string{"p/pla/1"}) {
		t.Fatalf("finished %v, want once", finished)
	}
}

func TestCreateAddsOneSpoolAsTheSyncWould(t *testing.T) {
	ctx := context.Background()
	stock := []MSpool{
		{Spool: match.Spool{ID: 1, UUID: "u-1", Remaining: 640, MaterialSource: "catalogue", MaterialUUID: "opt-x", PackageUUID: "pkg-x"}},
		{Spool: match.Spool{ID: 2, UUID: "u-2", MaterialSource: "catalogue", MaterialUUID: "opt-y"}},
		{Spool: match.Spool{ID: 3, UUID: "u-3"}, Archived: true},
	}
	sb := &fakeSpoolbook{refuse: map[string]bool{"materials/u-2": true}}
	r, links := runner(&fakeMaterials{stock: stock})
	r.Use(sb)

	path, err := r.Create(ctx, spoolbook.Library{}, 1)
	if err != nil || path != "made/materials-u-1/1" {
		t.Fatalf("create: %q %v", path, err)
	}

	sent := sb.requests[0]
	if len(sb.requests) != 1 || len(sent) != 1 || sent[0].Target.OPT != "opt-x" || sent[0].Target.Package != "pkg-x" || *sent[0].Remaining != 640 {
		t.Fatalf("sent %+v", sb.requests)
	}

	if l, err := links.Get(ctx, 1); err != nil || l.Spool.String() != path {
		t.Fatalf("link %+v %v", l, err)
	}

	if _, err := r.Create(ctx, spoolbook.Library{}, 1); !errors.Is(err, ErrLinked) {
		t.Fatalf("again: %v", err)
	}

	var refused *CreateError
	if _, err := r.Create(ctx, spoolbook.Library{}, 2); !errors.As(err, &refused) || refused.Reason != "No such color" {
		t.Fatalf("refused: %v", err)
	}

	for _, id := range []int64{3, 9} {
		if _, err := r.Create(ctx, spoolbook.Library{}, id); !errors.Is(err, ErrNotFree) {
			t.Fatalf("spool %d: %v", id, err)
		}
	}

	// the picks are the person's: a create leaves them as they were
	if s, err := r.State(ctx); err != nil || len(s.Picks.Twins) != 0 {
		t.Fatalf("picks %+v %v", s.Picks, err)
	}
}

type refusesScope struct{}

func (refusesScope) Create(context.Context, []spoolbook.CreateSpool) (spoolbook.CreateResult, error) {
	return spoolbook.CreateResult{}, &spoolbook.Error{Status: 403, Code: "insufficient_scope", Message: "This token can only update spools."}
}

func TestAddToSpoolbookSaysTheTokenCantAdd(t *testing.T) {
	stock := []MSpool{{Spool: match.Spool{ID: 1, UUID: "u-1"}}}
	plan := Plan{Groups: []Group{{Actions: []Action{{Kind: AddToSpoolbook, Materials: 1, Target: &spoolbook.CreateTarget{OPT: "opt"}}}}}}
	r, _ := runner(&fakeMaterials{stock: stock})
	r.Use(refusesScope{})

	rep := r.Run(context.Background(), plan, stock, nil)

	if len(rep.Failed) != 1 || rep.Failed[0].Code != CodeTokenScope || rep.Failed[0].Reason != setup.TokenScope {
		t.Fatalf("report %+v", rep)
	}
}

func addAction(id int64) Action {
	return Action{Kind: AddToSpoolbook, Materials: id, Target: &spoolbook.CreateTarget{OPT: "opt"}}
}

// Spoolbook's clock is behind: the time goes, not the spool. One refused for
// something else isn't sent again.
func TestCreateRefusedForItsTimeGoesWithout(t *testing.T) {
	m := &fakeMaterials{stock: []MSpool{{Spool: match.Spool{ID: 1, UUID: "u-1", Remaining: 800}}}}
	r, links := runner(m)
	sb := &fakeSpoolbook{behind: true}
	r.Use(sb)

	if err := r.Do(context.Background(), addAction(1), nil); err != nil {
		t.Fatal(err)
	}

	if len(sb.requests) != 2 || sb.requests[0][0].At != spoolbook.Stamp(r.now()) || sb.requests[1][0].At != "" ||
		*sb.requests[1][0].Remaining != 800 {
		t.Fatalf("sent %+v", sb.requests)
	}

	if _, err := links.Get(context.Background(), 1); err != nil {
		t.Fatal(err)
	}

	sb = &fakeSpoolbook{refuse: map[string]bool{CreateKey("u-1"): true}}
	r.Use(sb)
	if err := r.Do(context.Background(), addAction(1), nil); err == nil || len(sb.requests) != 1 {
		t.Fatalf("error %v, sent %+v", err, sb.requests)
	}
}

// bridgeMaterials is a printer whose one spool has what remaining says.
type bridgeMaterials struct{ remaining float64 }

func (m *bridgeMaterials) Tools(context.Context, string) ([]bridge.Tool, error) {
	id := int64(1)
	return []bridge.Tool{{ToolID: "0", SpoolID: &id, Remaining: m.remaining}}, nil
}

func (m *bridgeMaterials) Spool(context.Context, int64) (bridge.MaterialsSpool, error) {
	return bridge.MaterialsSpool{ID: 1, Remaining: m.remaining}, nil
}

// A print ends after the stock was read and before the twin is made with what
// it said. Whether the print settles before or after the link, its amount is
// queued as of its end, which is after the time the twin was made with.
func TestPrintEndingBeforeTheCreateStillCounts(t *testing.T) {
	for _, late := range []bool{false, true} {
		ctx := context.Background()
		now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
		read, ended := now, now.Add(time.Minute)
		clock := func() time.Time { return now }

		kv := bridgekit.NewMemKV()
		bm := &bridgeMaterials{remaining: 800}
		b := bridge.New(kv, bm, slog.New(slog.DiscardHandler), clock)
		b.Sleep = func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			return nil
		}
		if err := b.OnJobStarted(ctx, "p1", bridge.JobStarted{JobID: "j1"}); err != nil {
			t.Fatal(err)
		}

		settle := func() {
			s := bridge.Settle{Job: bridge.Job{DeviceID: "p1", JobID: "j1", Tools: []bridge.JobTool{{ToolID: "0", SpoolID: 1, Remaining: 800}}},
				Outcome: bridge.Finished, Ended: ended, Queued: now}
			if err := bridgekit.PutJSON(ctx, kv, "settle/p1/j1", s); err != nil {
				t.Fatal(err)
			}
			b.Settle(ctx, s)
		}

		m := &fakeMaterials{stock: []MSpool{{Spool: match.Spool{ID: 1, UUID: "u-1", Remaining: 800}}}}
		m.onStock = func() {
			now, bm.remaining = ended, 690
			_ = b.OnSpool(ctx, bridge.SpoolEvent{SpoolID: 1, Remaining: 690}, now)
			_ = b.OnJobSettled(ctx, "p1", bridge.JobSettled{JobID: "j1", Outcome: bridge.Finished, Ended: ended})
			if !late {
				settle()
			}
			now = now.Add(2 * time.Minute)
		}
		sb := &fakeSpoolbook{}
		r := &Runner{KV: kv, Links: b.Links, Materials: m, Made: b.Made, Now: clock}
		r.Use(sb)

		if err := r.Do(ctx, addAction(1), nil); err != nil {
			t.Fatal(err)
		}
		if late {
			settle()
		}

		if c := sb.requests[0][0]; *c.Remaining != 800 || c.At != spoolbook.Stamp(read) {
			t.Fatalf("late %v: made with %v at %s", late, *c.Remaining, c.At)
		}

		e, err := b.Outbox.Pending(ctx)
		if err != nil || len(e) != 1 || *e[0].Body.Remaining != 690 || e[0].Body.At != spoolbook.Stamp(ended) {
			t.Fatalf("late %v: queued %+v, %v", late, e, err)
		}
	}
}

// madeFrom makes the twin of spool 1, at 800 g, after Materials told of what
// told says a minute before the stock read.
func madeFrom(t *testing.T, told float64, had bool) (b *bridge.Bridge, toldAt time.Time) {
	t.Helper()

	ctx := context.Background()
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	b = bridge.New(bridgekit.NewMemKV(), &bridgeMaterials{}, slog.New(slog.DiscardHandler), clock)
	toldAt = now
	_ = b.OnSpool(ctx, bridge.SpoolEvent{SpoolID: 1, Remaining: told}, toldAt)
	now = now.Add(time.Minute)

	r := &Runner{KV: b.KV, Links: b.Links, Materials: &fakeMaterials{
		stock: []MSpool{{Spool: match.Spool{ID: 1, UUID: "u-1", Remaining: 800.04}}},
	}, Made: b.Made, Now: clock}
	r.Use(&fakeSpoolbook{had: map[string]bool{CreateKey("u-1"): had}})

	if err := r.Do(ctx, addAction(1), nil); err != nil {
		t.Fatal(err)
	}

	return b, toldAt
}

// Spoolbook had the spool from a create whose answer was lost, with the amount
// of then: the last one told of goes, as of when it was told, not of the read.
func TestSpoolFromALostCreateGetsTheLastAmount(t *testing.T) {
	b, toldAt := madeFrom(t, 800, true)

	e, err := b.Outbox.Pending(context.Background())
	if err != nil || len(e) != 1 || *e[0].Body.Remaining != 800 || e[0].Body.At != spoolbook.Stamp(toldAt) {
		t.Fatalf("queued %+v, %v", e, err)
	}
}

// Made with an amount, a spool has it: told again, it isn't sent.
func TestAmountASpoolWasMadeWithIsNotSentAgain(t *testing.T) {
	b, toldAt := madeFrom(t, 800, false)

	if err := b.OnSpool(context.Background(), bridge.SpoolEvent{SpoolID: 1, Remaining: 800.04}, toldAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if e, err := b.Outbox.Pending(context.Background()); err != nil || len(e) != 0 {
		t.Fatalf("queued %+v, %v", e, err)
	}
}
