package twins

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/internal/match"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// fakeMaterials is Materials in memory. lose drops the next Add's answer
// after the spool is made, as a crash between the two would.
type fakeMaterials struct {
	stock   []MSpool
	next    int64
	customs map[string]Custom
	adds    int
	lose    bool
	gone    map[string]bool
}

func (f *fakeMaterials) Stock(context.Context) ([]MSpool, error) { return f.stock, nil }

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

func (f *fakeMaterials) Patch(context.Context, int64, Patch) error { return nil }

func (f *fakeMaterials) Custom(_ context.Context, c Custom) (string, error) {
	if f.customs == nil {
		f.customs = map[string]Custom{}
	}

	uuid := "custom-" + c.Key + "-" + string(rune('a'+len(f.customs)))
	f.customs[uuid] = c

	return uuid, nil
}

func (f *fakeMaterials) Merge(context.Context, int64, int64) error { return nil }

func runner(m *fakeMaterials) (*Runner, *bridgekit.Links) {
	kv := bridgekit.NewMemKV()
	links := bridgekit.NewLinks(kv, "Materials spool")

	return &Runner{KV: kv, Links: links, Materials: m, Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}, links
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

func TestRunCountsWaitingAndKeepsGoingPastAFailure(t *testing.T) {
	r, _ := runner(&fakeMaterials{})
	plan := Plan{Lost: []string{"a/b/c"}, Groups: []Group{{Actions: []Action{
		{Kind: Undecided, Materials: 1},
		{Kind: Link, Materials: 2, Spoolbook: "not a path"},
		{Kind: Link, Materials: 3, Spoolbook: "a/b/3"},
	}}}}

	rep := r.Run(context.Background(), plan, nil, nil)
	if rep.Waiting != 1 || rep.Done != 1 || len(rep.Failed) != 1 || rep.Lost != 1 ||
		!strings.Contains(rep.Failed[0].Reason, "not a spoolbook spool") {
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
