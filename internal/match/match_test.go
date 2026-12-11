package match

import (
	"slices"
	"testing"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

func grams(g float64) *float64 { return &g }

// library is two Prusament PLA blacks (near each other), a Prusament PLA
// orange, and a Polymaker PETG teal.
func library() spoolbook.Library {
	return spoolbook.Library{Filaments: []spoolbook.LibraryFilament{
		{
			ID: "prusament/pla", Brand: "Prusament", Name: "PLA", Material: "PLA",
			Colors: []spoolbook.LibraryColor{
				{
					ID: "galaxy-black", Name: "Galaxy Black", Swatch: []string{"#1b1b1f"},
					OPT:   "6f1b0c2e-0000-4000-8000-000000000001",
					Sizes: []spoolbook.LibrarySize{{ID: "1kg", Codes: []string{"8594173675698"}}},
				},
				{ID: "jet-black", Name: "Jet Black", Swatch: []string{"#101010"}},
				{
					ID: "orange", Name: "Orange", Swatch: []string{"#ff6a13"},
					Sizes: []spoolbook.LibrarySize{{ID: "1kg", OPT: "aa000000-0000-4000-8000-0000000000ff"}},
				},
			},
			Spools: []spoolbook.LibrarySpool{
				{ID: "1", Color: "galaxy-black", Tag: "AB12CD34-0000-4000-8000-000000000001"},
				{ID: "2", Color: "orange", Tag: "used-up-tag", Finished: "2026-11-01"},
			},
		},
		{
			ID: "polymaker/petg", Brand: "Polymaker", Name: "PolyLite PETG", Material: "PETG",
			Colors: []spoolbook.LibraryColor{{ID: "teal", Name: "Teal", Swatch: []string{"#00808080"}}},
		},
	}}
}

func TestMatchRungs(t *testing.T) {
	ix := NewIndex(library())
	gtin := func(pkg string) string {
		if pkg == "pkg-gtin" {
			return "8594173675698"
		}

		return ""
	}

	cases := []struct {
		name  string
		spool Spool
		rung  Rung
		color string
		path  string
		near  int
	}{
		{
			name:  "the tag, whatever its case",
			spool: Spool{UUID: "ab12cd34-0000-4000-8000-000000000001", Brand: "Other", Type: "ABS"},
			rung:  Tag, color: "prusament/pla/galaxy-black", path: "prusament/pla/1",
		},
		{
			name:  "a finished spool's tag is no twin",
			spool: Spool{UUID: "used-up-tag"},
		},
		{
			name: "the OPT material",
			spool: Spool{
				MaterialSource: "catalogue", MaterialUUID: "6F1B0C2E-0000-4000-8000-000000000001",
			},
			rung: OPTMaterial, color: "prusament/pla/galaxy-black",
		},
		{
			name: "a custom material's uuid is never an OPT material",
			spool: Spool{
				MaterialSource: "custom", MaterialUUID: "6f1b0c2e-0000-4000-8000-000000000001",
			},
		},
		{
			name:  "the OPT package",
			spool: Spool{PackageUUID: "aa000000-0000-4000-8000-0000000000ff"},
			rung:  OPTPackage, color: "prusament/pla/orange",
		},
		{
			name:  "the package's GTIN",
			spool: Spool{PackageUUID: "pkg-gtin"},
			rung:  GTIN, color: "prusament/pla/galaxy-black",
		},
		{
			name:  "brand, type and the one near color",
			spool: Spool{Brand: " polymaker ", Type: "petg", ColorRGBA: "#04857eff"},
			rung:  Name, color: "polymaker/petg/teal",
		},
		{
			name:  "two near colors, the material's name picks one",
			spool: Spool{Brand: "Prusament", Type: "PLA", Material: "PLA Galaxy Black", ColorRGBA: "#151515ff"},
			rung:  Name, color: "prusament/pla/galaxy-black",
		},
		{
			name:  "two near colors and no name to choose: a person picks",
			spool: Spool{Brand: "Prusament", Type: "PLA", Material: "PLA Blackish", ColorRGBA: "#151515ff"},
			near:  2,
		},
		{
			name:  "another brand",
			spool: Spool{Brand: "Elegoo", Type: "PLA", ColorRGBA: "#151515ff"},
		},
		{
			name:  "a far color",
			spool: Spool{Brand: "Polymaker", Type: "PETG", ColorRGBA: "#ff0000ff"},
		},
		{
			name:  "no color",
			spool: Spool{Brand: "Polymaker", Type: "PETG"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := ix.Match(c.spool, gtin)
			if d.Rung != c.rung {
				t.Fatalf("rung %v, want %v", d.Rung, c.rung)
			}

			got := ""
			if d.Color != nil {
				got = d.Color.Key()
			}

			if got != c.color || d.Spool != c.path || len(d.Near) != c.near {
				t.Fatalf("color %q spool %q near %d, want %q %q %d", got, d.Spool, len(d.Near), c.color, c.path, c.near)
			}
		})
	}
}

func TestMatchSkipsGTINWithoutALookup(t *testing.T) {
	if d := NewIndex(library()).Match(Spool{PackageUUID: "pkg-gtin"}, nil); d.Rung != Undecided {
		t.Fatalf("rung %v without a GTIN lookup", d.Rung)
	}
}

func TestMatchTwoColorsWithOneOPTIsUndecided(t *testing.T) {
	lib := library()
	lib.Filaments[0].Colors[1].OPT = lib.Filaments[0].Colors[0].OPT

	d := NewIndex(lib).Match(Spool{MaterialSource: "catalogue", MaterialUUID: lib.Filaments[0].Colors[0].OPT}, nil)
	if d.Rung != Undecided {
		t.Fatalf("rung %v for an OPT material two colors share", d.Rung)
	}
}

func TestDistance(t *testing.T) {
	if d, ok := Distance("#000000", "#000304ff"); !ok || d != 5 {
		t.Fatalf("distance %v %v", d, ok)
	}

	for _, bad := range []string{"", "000000", "#00000", "#gg0000"} {
		if _, ok := Distance(bad, "#000000"); ok {
			t.Fatalf("%q read as a color", bad)
		}
	}
}

func TestPairByClosestAmountLeft(t *testing.T) {
	materials := []Spool{{ID: 3, Remaining: 400}, {ID: 1, Remaining: 990}, {ID: 2, Remaining: 0}}
	candidates := []Candidate{
		{Path: "b/f/sealed", NetWeight: grams(1000)},
		{Path: "b/f/half", Remaining: grams(420)},
		{Path: "b/f/unknown"},
	}

	got := Pair(materials, candidates)
	want := []Twin{{1, "b/f/sealed"}, {2, "b/f/unknown"}, {3, "b/f/half"}}

	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPairLeavesTheRestUnpaired(t *testing.T) {
	got := Pair([]Spool{{ID: 1, Remaining: 500}, {ID: 2, Remaining: 500}}, []Candidate{{Path: "b/f/2", Remaining: grams(500)}})
	if want := []Twin{{1, "b/f/2"}}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v (the lower id wins a tie)", got, want)
	}

	if got := Pair(nil, []Candidate{{Path: "b/f/1"}}); len(got) != 0 {
		t.Fatalf("paired %v with no Materials spools", got)
	}
}

func TestADoubledTagMatchesNeither(t *testing.T) {
	lib := spoolbook.Library{Filaments: []spoolbook.LibraryFilament{{
		ID: "p/pla", Brand: "P", Material: "PLA",
		Colors: []spoolbook.LibraryColor{{ID: "c", Swatch: []string{"#000000"}}},
		Spools: []spoolbook.LibrarySpool{{ID: "1", Color: "c", Tag: "T1"}, {ID: "2", Color: "c", Tag: "t1"}},
	}}}

	d := NewIndex(lib).Match(Spool{UUID: "T1", Source: "printer"}, nil)
	if d.Rung == Tag {
		t.Fatalf("a doubled tag matched %+v", d)
	}
}

func TestGTINIgnoresZeroPadding(t *testing.T) {
	if digits("0012345678905") != digits("12345678905") {
		t.Fatal("a padded GTIN differs")
	}
}
