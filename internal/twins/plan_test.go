package twins

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/unstable-studios/spoolbook-connect/internal/match"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

func grams(g float64) *float64 { return &g }

const galaxyOPT = "6f1b0c2e-0000-4000-8000-000000000001"

// shelf is Mike's install in small: both sides populated, one pair already
// linked by hand.
func shelf() Input {
	lib := spoolbook.Library{Filaments: []spoolbook.LibraryFilament{
		{
			ID: "prusament/pla", Brand: "Prusament", Name: "PLA", Material: "PLA",
			Colors: []spoolbook.LibraryColor{
				{ID: "galaxy-black", Name: "Galaxy Black", Swatch: []string{"#1b1b1f"}, OPT: galaxyOPT,
					Sizes: []spoolbook.LibrarySize{{ID: "1kg", OPT: "pkg-1kg", NetWeight: grams(1000)}}},
				{ID: "orange", Name: "Orange", Swatch: []string{"#ff6a13"}},
			},
			Spools: []spoolbook.LibrarySpool{
				{ID: "1", Color: "galaxy-black", Remaining: grams(800)},             // linked to 10
				{ID: "2", Color: "galaxy-black", Remaining: grams(300)},             // pairs with 11
				{ID: "3", Color: "galaxy-black", Size: "1kg"},                       // sealed: to Materials
				{ID: "4", Color: "orange", Remaining: grams(500)},                   // custom twin
				{ID: "5", Color: "orange", Finished: "2026-11-01"},                  // used up
				{ID: "6", Color: "galaxy-black", Tag: "tag-6", Remaining: grams(1)}, // its twin was made by hand
			},
		},
	}}

	cat := func(id int64, rem float64) MSpool {
		return MSpool{Spool: match.Spool{
			ID: id, Source: "manual", MaterialSource: "catalogue", MaterialUUID: galaxyOPT,
			Brand: "Prusament", Material: "PLA Galaxy Black", Type: "PLA", ColorRGBA: "#1b1b1fff", Remaining: rem,
		}}
	}

	hand := cat(12, 5)
	tagged := cat(13, 1)
	tagged.Source, tagged.UUID = "printer", "tag-6"
	archived := cat(14, 0)
	archived.Archived = true

	return Input{
		Library: lib,
		Materials: []MSpool{
			cat(10, 790), cat(11, 290), hand, tagged, archived,
			{Spool: match.Spool{ID: 20, Source: "manual", MaterialSource: "catalogue", MaterialUUID: "opt-new",
				Brand: "Polymaker", Material: "PolyTerra PLA Sakura", Type: "PLA", ColorRGBA: "#f4a6c0ff"}},
			{Spool: match.Spool{ID: 30, Source: "manual", MaterialSource: "custom", MaterialUUID: "custom-1",
				Brand: "Noname", Material: "Mystery", Type: "PLA", ColorRGBA: "#00ff00ff"}},
		},
		Links: map[int64]string{10: "prusament/pla/1", 12: "prusament/pla/6", 99: "prusament/pla/gone"},
	}
}

func actions(p Plan) []Action {
	var all []Action
	for _, g := range p.Groups {
		all = append(all, g.Actions...)
	}

	return all
}

func find(t *testing.T, p Plan, ok func(Action) bool) Action {
	t.Helper()

	i := slices.IndexFunc(actions(p), ok)
	if i < 0 {
		t.Fatalf("no such action in %+v", p)
	}

	return actions(p)[i]
}

func TestBuildMikesInstall(t *testing.T) {
	p := Build(shelf())

	if p.Linked != 2 {
		t.Fatalf("linked %d, want the 2 links whose Materials spool exists", p.Linked)
	}

	if !slices.Equal(p.Lost, []string{"prusament/pla/gone"}) {
		t.Fatalf("lost %v", p.Lost)
	}

	find(t, p, func(a Action) bool { return a.Kind == Link && a.Materials == 11 && a.Spoolbook == "prusament/pla/2" })

	sealed := find(t, p, func(a Action) bool { return a.Kind == AddToMaterials && a.Spoolbook == "prusament/pla/3" })
	if sealed.Material != galaxyOPT || sealed.Package != "pkg-1kg" || sealed.Remaining != 1000 || sealed.Custom != nil {
		t.Fatalf("sealed spool's twin %+v, want the catalogue material, its package and its net weight", sealed)
	}

	orange := find(t, p, func(a Action) bool { return a.Kind == AddToMaterials && a.Spoolbook == "prusament/pla/4" })
	if orange.Material != "" || orange.Custom == nil || orange.Custom.Key != "prusament/pla/orange" ||
		orange.Custom.Name != "PLA Orange" || orange.Custom.Color != "#ff6a13ff" || orange.Remaining != 500 {
		t.Fatalf("orange twin %+v, want a custom material from the color", orange)
	}

	merge := find(t, p, func(a Action) bool { return a.Kind == Merge })
	if merge.Materials != 12 || merge.Into != 13 || merge.Spoolbook != "prusament/pla/6" {
		t.Fatalf("merge %+v, want the hand twin 12 folded into the tag spool 13", merge)
	}

	newer := find(t, p, func(a Action) bool { return a.Kind == AddToSpoolbook && a.Materials == 20 })
	if newer.Target == nil || newer.Target.OPT != "opt-new" {
		t.Fatalf("new catalogue spool %+v, want a spoolbook color made from its OPT material", newer)
	}

	find(t, p, func(a Action) bool { return a.Kind == Undecided && a.Materials == 30 })

	for _, a := range actions(p) {
		if a.Materials == 10 || a.Materials == 14 || a.Spoolbook == "prusament/pla/1" || a.Spoolbook == "prusament/pla/5" {
			t.Fatalf("planned a linked, archived or used-up spool: %+v", a)
		}
	}

	if p.Groups[0].Key != "materials/custom-1" {
		t.Fatalf("first group %q, want what needs a decision on top", p.Groups[0].Key)
	}

	if n := p.Count(AddToMaterials); n != 2 {
		t.Fatalf("%d adds to Materials", n)
	}
}

func TestBuildIsStableOnceApplied(t *testing.T) {
	in := shelf()
	// what Apply leaves: every action done
	in.Links[11] = "prusament/pla/2"
	in.Links[40] = "prusament/pla/3"
	in.Links[41] = "prusament/pla/4"
	in.Links[13] = "prusament/pla/6"
	delete(in.Links, 12)
	in.Materials = append(in.Materials, MSpool{Spool: match.Spool{ID: 40}}, MSpool{Spool: match.Spool{ID: 41}})
	in.Materials = slices.DeleteFunc(in.Materials, func(m MSpool) bool { return m.ID == 12 })
	in.Picks.Skip = []string{"m/20", "m/30"}

	if p := Build(in); len(p.Groups) != 0 {
		t.Fatalf("planned again after applying: %+v", p.Groups)
	}
}

func TestBuildPicks(t *testing.T) {
	in := shelf()
	in.Picks = Picks{
		Colors: map[string]string{"materials/custom-1": "prusament/pla/orange"},
		Twins:  map[int64]string{11: "", 20: "prusament/pla/3"},
		Skip:   []string{"s/prusament/pla/2"},
	}
	p := Build(in)

	// the picked color takes the custom spool, which pairs with orange's spool
	find(t, p, func(a Action) bool { return a.Kind == Link && a.Materials == 30 && a.Spoolbook == "prusament/pla/4" })

	add := find(t, p, func(a Action) bool { return a.Materials == 11 })
	if add.Kind != AddToSpoolbook || add.Target.Color != "prusament/pla" || add.Target.Variant != "galaxy-black" {
		t.Fatalf("spool 11 %+v, want it added to its matched color", add)
	}

	find(t, p, func(a Action) bool { return a.Kind == Link && a.Materials == 20 && a.Spoolbook == "prusament/pla/3" })

	for _, a := range actions(p) {
		if a.Spoolbook == "prusament/pla/2" {
			t.Fatalf("planned a skipped spool: %+v", a)
		}
	}
}

func TestBuildTagSpoolLinkedToAnotherPrinterSpoolWaits(t *testing.T) {
	in := shelf()
	for i := range in.Materials {
		if in.Materials[i].ID == 12 {
			in.Materials[i].Source = "printer"
		}
	}

	p := Build(in)

	if p.Count(Merge) != 0 {
		t.Fatal("merged two printer spools")
	}

	find(t, p, func(a Action) bool { return a.Materials == 13 && a.Kind == Undecided })
}

func twoUnlinkedBlacks() Input {
	return Input{Library: spoolbook.Library{Filaments: []spoolbook.LibraryFilament{{
		ID: "prusament/pla", Brand: "Prusament", Name: "PLA", Material: "PLA",
		Colors: []spoolbook.LibraryColor{{ID: "galaxy-black", Name: "Galaxy Black", Swatch: []string{"#1b1b1f"}, OPT: galaxyOPT}},
		Spools: []spoolbook.LibrarySpool{
			{ID: "1", Color: "galaxy-black", Remaining: grams(500)},
			{ID: "2", Color: "galaxy-black", Remaining: grams(500)},
		},
	}}}, Links: map[int64]string{}}
}

func TestAMarkedSpoolGoesBackToItsMarkedPath(t *testing.T) {
	in := twoUnlinkedBlacks()
	// a lost answer for pla/2, found again: same color and amount as pla/1
	in.Materials = []MSpool{{Spool: match.Spool{
		ID: 7, Source: "manual", MaterialSource: "catalogue", MaterialUUID: galaxyOPT,
		Brand: "Prusament", Type: "PLA", ColorRGBA: "#1b1b1fff", Remaining: 500,
	}, Notes: "spoolbook: prusament/pla/2\nmore"}}

	acts := actions(Build(in))

	var linked, added string
	for _, a := range acts {
		switch a.Kind {
		case Link:
			linked = a.Spoolbook
		case AddToMaterials:
			added = a.Spoolbook
		}
	}

	if linked != "prusament/pla/2" || added != "prusament/pla/1" || len(acts) != 2 {
		t.Fatalf("actions %+v", acts)
	}
}

func TestAPickToATakenSpoolIsIgnored(t *testing.T) {
	in := twoUnlinkedBlacks()
	in.Materials = []MSpool{
		{Spool: match.Spool{ID: 1, Brand: "Prusament", Type: "PLA", ColorRGBA: "#1b1b1fff"}},
		{Spool: match.Spool{ID: 2, Brand: "Prusament", Type: "PLA", ColorRGBA: "#1b1b1fff"}},
	}
	in.Links = map[int64]string{1: "prusament/pla/1"}
	in.Picks.Twins = map[int64]string{2: "prusament/pla/1"}

	for _, a := range actions(Build(in)) {
		if a.Spoolbook == "prusament/pla/1" {
			t.Fatalf("a linked spool was picked again: %+v", a)
		}
	}

	in.Picks.Twins = map[int64]string{2: "prusament/pla/nope"}
	for _, a := range actions(Build(in)) {
		if a.Spoolbook == "prusament/pla/nope" {
			t.Fatalf("a missing spool was picked: %+v", a)
		}
	}
}

func TestAnUnweighedSpoolWaits(t *testing.T) {
	in := twoUnlinkedBlacks()
	in.Library.Filaments[0].Spools = []spoolbook.LibrarySpool{{ID: "1", Color: "galaxy-black"}}

	p := Build(in)
	if len(actions(p)) != 0 || !slices.Equal(p.Unweighed, []string{"prusament/pla/1"}) {
		t.Fatalf("plan %+v", p)
	}
}

func TestEndsCarryOnlyANewlyEndedSide(t *testing.T) {
	base := func(archived bool, finished string) Input {
		return Input{
			Library: spoolbook.Library{Filaments: []spoolbook.LibraryFilament{{
				ID: "p/pla", Colors: []spoolbook.LibraryColor{{ID: "c"}},
				Spools: []spoolbook.LibrarySpool{{ID: "1", Color: "c", Finished: finished}},
			}}},
			Materials: []MSpool{{Spool: match.Spool{ID: 5}, Archived: archived}},
			Links:     map[int64]string{5: "p/pla/1"},
		}
	}

	cases := []struct {
		name     string
		archived bool
		finished string
		before   *Ends
		want     Kind
	}{
		{"first sight is only recorded", true, "", nil, ""},
		{"used up in spoolbook archives", false, "2026-12-10", &Ends{Path: "p/pla/1"}, Archive},
		{"archived in Materials finishes", true, "", &Ends{Path: "p/pla/1"}, Finish},
		{"brought back in spoolbook stays as is", true, "", &Ends{Archived: true, Finished: true, Path: "p/pla/1"}, ""},
		{"both ended", true, "2026-12-10", &Ends{Path: "p/pla/1"}, ""},
		{"ends seen for another link are first sight", false, "2026-12-10", &Ends{Path: "p/pla/9"}, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := base(c.archived, c.finished)
			if c.before != nil {
				in.Ends = map[int64]Ends{5: *c.before}
			}

			p := Build(in)

			var got Kind
			for _, a := range actions(p) {
				got = a.Kind
			}

			if got != c.want {
				t.Fatalf("action %q, want %q", got, c.want)
			}

			if e := p.Ends[5]; e.Archived != c.archived || e.Finished != (c.finished != "") {
				t.Fatalf("ends %+v", e)
			}
		})
	}
}

func TestEndsCountATwinGoneFromTheLibrary(t *testing.T) {
	in := shelf()
	in.Links[11] = "prusament/pla/deleted"

	if p := Build(in); !slices.Equal(p.Gone, []int64{11}) {
		t.Fatalf("gone %v", p.Gone)
	}
}

func TestAColorWithSeveralSizesGetsOne(t *testing.T) {
	sizes := []spoolbook.LibrarySize{
		{ID: "250g", NetWeight: grams(250)},
		{ID: "1kg", OPT: "pkg-1kg", NetWeight: grams(1000)},
		{ID: "2kg", NetWeight: grams(2000)},
	}
	c := &match.Color{Filament: "p/pla", ID: "black", Sizes: sizes}

	cases := []struct {
		name string
		m    MSpool
		want string
	}{
		{"its package", MSpool{Spool: match.Spool{PackageUUID: "PKG-1KG", Remaining: 100}}, "1kg"},
		{"the smallest that holds what's left", MSpool{Spool: match.Spool{Remaining: 600}}, "1kg"},
		{"more than any holds", MSpool{Spool: match.Spool{Remaining: 3000}}, "2kg"},
	}

	for _, tc := range cases {
		if got := colorTarget(c, tc.m).Size; got != tc.want {
			t.Errorf("%s: size %q, want %q", tc.name, got, tc.want)
		}
	}

	if one := colorTarget(&match.Color{Filament: "p/pla", ID: "black", Sizes: sizes[:1]}, MSpool{}); one.Size != "" {
		t.Errorf("a color with one size sent %q", one.Size)
	}
}

func TestBuildAnswersNoGroupsAsAnEmptyList(t *testing.T) {
	raw, err := json.Marshal(Build(Input{}))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(raw), `"groups":[]`) {
		t.Fatalf("plan %s", raw)
	}
}

func TestAnAddPickTakesThePickedColor(t *testing.T) {
	in := shelf()
	in.Picks = Picks{
		Twins:  map[int64]string{30: ""},
		Colors: map[string]string{"materials/custom-1": "prusament/pla/orange"},
	}

	a := find(t, Build(in), func(a Action) bool { return a.Kind == AddToSpoolbook && a.Materials == 30 })
	if a.Target == nil || a.Target.Color != "prusament/pla" || a.Target.Variant != "orange" {
		t.Fatalf("target %+v, want the picked color", a.Target)
	}
}
