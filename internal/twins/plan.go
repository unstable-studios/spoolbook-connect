// Package twins plans and makes the twin of every spool on the other side:
// a Materials spool for each spoolbook spool not finished, a spoolbook spool
// for each Materials spool in stock. The plan is pure; the runner writes it.
// No SDK imports.
package twins

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/unstable-studios/spoolbook-connect/internal/match"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// MSpool is a Materials spool as twinning reads it.
type MSpool struct {
	match.Spool
	Notes    string
	Archived bool
	// OnTool is set while the spool is on a printer tool: Materials refuses to
	// archive or merge it until it comes off.
	OnTool     bool
	LocationID *int64
	// Read is from just before Materials was asked, so Remaining is no older;
	// zero for not known.
	Read time.Time
}

// Kind is what an action does.
type Kind string

const (
	// Link pairs two spools that exist.
	Link Kind = "link"
	// AddToMaterials makes the Materials twin of a spoolbook spool.
	AddToMaterials Kind = "add_to_materials"
	// AddToSpoolbook makes the spoolbook twin of a Materials spool.
	AddToSpoolbook Kind = "add_to_spoolbook"
	// Merge folds a hand-made Materials twin into the spool a printer read
	// from the same tag, and moves the link.
	Merge Kind = "merge"
	// Undecided waits on a person: no rule found the spool's color.
	Undecided Kind = "undecided"
	// Archive archives a Materials spool whose spoolbook twin was used up.
	Archive Kind = "archive"
	// Finish marks used up a spoolbook spool whose Materials twin was
	// archived.
	Finish Kind = "finish"
)

// Ends is whether each side of a link had ended (archived in Materials,
// finished in spoolbook) when last seen. Only a side that newly ends is
// carried to the other, so one brought back never flips again.
type Ends struct {
	Archived bool `json:"archived,omitempty"`
	Finished bool `json:"finished,omitempty"`
	// Path is the spoolbook spool the link pointed at: ends seen for
	// another link don't carry.
	Path string `json:"path"`
}

// Action is one step of a plan.
type Action struct {
	Kind Kind `json:"kind"`
	// Materials is the Materials spool: linked, merged from, or the source
	// of a spoolbook twin. Zero for AddToMaterials.
	Materials int64 `json:"materials,omitempty"`
	// Into is the Materials spool a Merge folds into (the printer-read one).
	Into int64 `json:"into,omitempty"`
	// Spoolbook is the spoolbook spool, "<brand>/<filament>/<spool>": linked,
	// or the source of a Materials twin. Empty for AddToSpoolbook.
	Spoolbook string `json:"spoolbook,omitempty"`
	// Rung is the matching rule that decided, for a Materials spool.
	Rung string `json:"rung,omitempty"`
	// Target says where an AddToSpoolbook spool goes.
	Target *spoolbook.CreateTarget `json:"target,omitempty"`
	// Material is the Materials material an AddToMaterials spool goes on: a
	// catalogue material's uuid, or empty for a custom one made from Custom.
	Material string `json:"material,omitempty"`
	// Package is the catalogue package, when the size has one.
	Package string `json:"package,omitempty"`
	// Custom is the custom material to make when Material is empty.
	Custom *Custom `json:"custom,omitempty"`
	// Remaining is the amount left an AddToMaterials spool starts with.
	Remaining float64 `json:"remaining,omitempty"`
	// Near lists the colors an Undecided spool came close to.
	Near []string `json:"near,omitempty"`
}

// Custom is a Materials custom material made from a spoolbook color.
type Custom struct {
	// Key is the spoolbook color, "<brand>/<filament>/<color>": one custom
	// material per color, reused.
	Key   string `json:"key"`
	Name  string `json:"name"`
	Brand string `json:"brand"`
	Type  string `json:"type"`
	Color string `json:"color_rgba,omitempty"`
}

// Group is the actions of one color, or of one Materials material no rule
// placed.
type Group struct {
	// Key is "<brand>/<filament>/<color>", or "materials/<material uuid>".
	Key   string `json:"key"`
	Brand string `json:"brand"`
	// Name is the filament's (or Materials material's) name.
	Name string `json:"name"`
	// Color is the color's name, empty for a Materials material.
	Color string `json:"color,omitempty"`
	// Swatch is #rrggbb, or empty.
	Swatch string `json:"swatch,omitempty"`
	// Spoolbook and Materials count the group's unlinked spools on each side.
	Spoolbook int      `json:"spoolbook"`
	Materials int      `json:"materials"`
	Actions   []Action `json:"actions"`
}

// Plan is every action that would make each side whole.
type Plan struct {
	Groups []Group `json:"groups"`
	// Linked counts the links already in place, kept as they are.
	Linked int `json:"linked"`
	// Lost lists the spoolbook spools whose Materials twin was deleted: they
	// get no new twin until a person links or adds one.
	Lost []string `json:"lost,omitempty"`
	// Unweighed lists the spoolbook spools with no amount left or weight to
	// start a Materials twin from: they wait until weighed in spoolbook.
	Unweighed []string `json:"unweighed,omitempty"`
	// Gone lists the Materials spools whose spoolbook twin is no longer in
	// the library (deleted, or its filament archived).
	Gone []int64 `json:"gone,omitempty"`
	// Ends is each link's ends as seen now, kept once the plan is made.
	Ends map[int64]Ends `json:"-"`
}

// Count is how many actions of a kind the plan holds.
func (p Plan) Count(k Kind) int {
	n := 0

	for _, g := range p.Groups {
		for _, a := range g.Actions {
			if a.Kind == k {
				n++
			}
		}
	}

	return n
}

// Picks are a person's decisions on the review: a color for a Materials
// material no rule placed ("materials/<uuid>" to a color key), and a
// Materials spool's twin when the pairing by amount left was wrong.
type Picks struct {
	Colors map[string]string `json:"colors,omitempty"`
	// Twins maps a Materials spool id to a spoolbook path, or to "" to add
	// it to spoolbook instead.
	Twins map[int64]string `json:"twins,omitempty"`
	// Skip lists spools to leave alone: Materials ids as "m/<id>", spoolbook
	// paths as "s/<path>".
	Skip []string `json:"skip,omitempty"`
}

func (p Picks) skipped(key string) bool { return slices.Contains(p.Skip, key) }

// Input is what a plan is made from.
type Input struct {
	Materials []MSpool
	Library   spoolbook.Library
	// Links maps a Materials spool id to its spoolbook path.
	Links map[int64]string
	// GTIN answers a catalogue package's GTIN; nil skips that rung.
	GTIN  func(packageUUID string) string
	Picks Picks
	// Ends is each link's ends when last seen; a link not in it is only
	// recorded, never acted on, the first time.
	Ends map[int64]Ends
}

type bucket struct {
	color     *match.Color
	materials []match.Spool
	spoolbook []match.Candidate
}

// Build plans the twins. Linked spools are counted, never planned again;
// archived Materials spools and finished spoolbook spools are left out.
func Build(in Input) Plan {
	ix := match.NewIndex(in.Library)
	// no groups is an empty list, not null: a reader takes its length
	plan := Plan{Groups: []Group{}}

	undecided := map[string]*Group{}
	taken := map[string]bool{}
	keyOf := colorKeys(in.Library)
	linkedM := map[int64]bool{}
	linkedS := map[string]int64{}

	live := map[int64]MSpool{}
	for _, m := range in.Materials {
		live[m.ID] = m
	}

	for id, path := range in.Links {
		if _, ok := live[id]; !ok {
			plan.Lost = append(plan.Lost, path)
			taken[path] = true

			continue
		}

		linkedM[id] = true
		linkedS[path] = id
		plan.Linked++
	}

	buckets := map[string]*bucket{}
	colors := map[string]*match.Color{}

	for i := range ix.Colors() {
		c := &ix.Colors()[i]
		colors[c.Key()] = c
	}

	ends(&plan, in, live, keyOf, colors)

	bucketOf := func(c *match.Color) *bucket {
		b, ok := buckets[c.Key()]
		if !ok {
			b = &bucket{color: c}
			buckets[c.Key()] = b
		}

		return b
	}

	open := openPaths(in.Library)
	free := func(path string) bool {
		_, linked := linkedS[path]
		return open[path] && !linked && !taken[path]
	}

	// A spool this module added (a lost answer, found again) goes back to
	// the spoolbook spool its notes name, before anything is matched.
	for _, m := range in.Materials {
		if m.Archived || linkedM[m.ID] {
			continue
		}

		if path, ok := markedPath(m.Notes); ok && free(path) {
			taken[path], linkedM[m.ID] = true, true
			g := groupFor(&plan, colors, keyOf[path])
			g.Actions = append(g.Actions, Action{Kind: Link, Materials: m.ID, Spoolbook: path, Rung: "marker"})
		}
	}

	// Materials spools: the tag first, then a color.
	for _, m := range in.Materials {
		if m.Archived || linkedM[m.ID] || in.Picks.skipped("m/"+strconv.FormatInt(m.ID, 10)) {
			continue
		}

		// a pick holds only while its spool is still free
		if path, ok := in.Picks.Twins[m.ID]; ok && path != "" && free(path) {
			taken[path] = true
			g := groupFor(&plan, colors, keyOf[path])
			g.Actions = append(g.Actions, Action{Kind: Link, Materials: m.ID, Spoolbook: path, Rung: "picked"})

			continue
		}

		d := ix.Match(m.Spool, in.GTIN)

		if path, ok := in.Picks.Twins[m.ID]; ok && path == "" {
			color := d.Color
			if d.Rung == match.Tag {
				color = nil
			}

			// a color the person picked for the material, as a sync's bucket
			// takes it
			if color == nil {
				if key, ok := in.Picks.Colors["materials/"+m.MaterialUUID]; ok {
					color = colors[key]
				}
			}

			target := newTarget(m)
			if color != nil {
				target = colorTarget(color, m)
			}

			g := materialGroup(undecided, m)
			g.Actions = append(g.Actions, Action{Kind: AddToSpoolbook, Materials: m.ID, Rung: "picked", Target: target})

			continue
		}

		if d.Rung == match.Tag {
			if twin, linked := linkedS[d.Spool]; linked && twin != m.ID {
				if hand := live[twin]; hand.Source != "printer" {
					taken[d.Spool] = true

					if hand.OnTool && !hand.Archived {
						// Materials won't merge it while it's on a tool: wait
						continue
					}

					g := groupFor(&plan, colors, keyOf[d.Spool])
					g.Actions = append(g.Actions, Action{Kind: Merge, Materials: twin, Into: m.ID, Spoolbook: d.Spool, Rung: d.Rung.String()})

					continue
				}
			}

			if _, linked := linkedS[d.Spool]; !linked && !taken[d.Spool] {
				taken[d.Spool] = true
				g := groupFor(&plan, colors, keyOf[d.Spool])
				g.Actions = append(g.Actions, Action{Kind: Link, Materials: m.ID, Spoolbook: d.Spool, Rung: d.Rung.String()})

				continue
			}

			// the tag's spool is another printer spool's twin: two spools
			// report one tag, which a person sorts out
			g := materialGroup(undecided, m)
			g.Actions = append(g.Actions, Action{Kind: Undecided, Materials: m.ID, Rung: d.Rung.String()})

			continue
		}

		if d.Color == nil {
			if key, ok := in.Picks.Colors["materials/"+m.MaterialUUID]; ok && colors[key] != nil {
				d = match.Decision{Rung: match.Undecided, Color: colors[key]}
			}
		}

		if d.Color != nil {
			b := bucketOf(d.Color)
			b.materials = append(b.materials, m.Spool)

			continue
		}

		// No color: a catalogue spool nothing came near is new to the
		// library, made from its OPT material; anything else waits.
		if m.MaterialSource == "catalogue" && m.MaterialUUID != "" && len(d.Near) == 0 {
			g := materialGroup(undecided, m)
			g.Actions = append(g.Actions, Action{Kind: AddToSpoolbook, Materials: m.ID, Rung: d.Rung.String(), Target: newTarget(m)})

			continue
		}

		g := materialGroup(undecided, m)
		a := Action{Kind: Undecided, Materials: m.ID}

		for _, c := range d.Near {
			a.Near = append(a.Near, c.Key())
		}

		g.Actions = append(g.Actions, a)
	}

	// spoolbook spools: every one not finished and not linked.
	for _, f := range in.Library.Filaments {
		for _, s := range f.Spools {
			path := f.ID + "/" + s.ID
			if s.Finished != "" || taken[path] || in.Picks.skipped("s/"+path) {
				continue
			}

			if _, linked := linkedS[path]; linked {
				continue
			}

			c, ok := colors[f.ID+"/"+s.Color]
			if !ok {
				continue // a spool with no color has nothing to make a Materials twin from
			}

			b := bucketOf(c)
			b.spoolbook = append(b.spoolbook, match.Candidate{Path: path, Remaining: s.Remaining, NetWeight: s.NetWeight})
		}
	}

	for _, b := range buckets {
		g := groupFor(&plan, colors, b.color.Key())
		g.Materials += len(b.materials)
		g.Spoolbook += len(b.spoolbook)

		twins := match.Pair(b.materials, b.spoolbook)
		pairedM, pairedS := map[int64]bool{}, map[string]bool{}

		for _, t := range twins {
			pairedM[t.Materials], pairedS[t.Spoolbook] = true, true
			g.Actions = append(g.Actions, Action{Kind: Link, Materials: t.Materials, Spoolbook: t.Spoolbook, Rung: rungOf(ix, t.Materials, in)})
		}

		for _, m := range b.materials {
			if !pairedM[m.ID] {
				g.Actions = append(g.Actions, Action{Kind: AddToSpoolbook, Materials: m.ID, Rung: rungOf(ix, m.ID, in), Target: colorTarget(b.color, live[m.ID])})
			}
		}

		for _, s := range b.spoolbook {
			if pairedS[s.Path] {
				continue
			}

			if a, weighed := toMaterials(b.color, s, in.Library); weighed {
				g.Actions = append(g.Actions, a)
			} else {
				plan.Unweighed = append(plan.Unweighed, s.Path)
			}
		}
	}

	for _, g := range undecided {
		plan.Groups = append(plan.Groups, *g)
	}

	slices.Sort(plan.Lost)
	slices.Sort(plan.Unweighed)
	slices.Sort(plan.Gone)
	plan.Groups = slices.DeleteFunc(plan.Groups, func(g Group) bool { return len(g.Actions) == 0 })

	for i := range plan.Groups {
		slices.SortStableFunc(plan.Groups[i].Actions, func(a, b Action) int {
			return cmp.Or(cmp.Compare(a.Materials, b.Materials), cmp.Compare(a.Spoolbook, b.Spoolbook))
		})
	}

	// What needs a decision first, then by brand and name.
	slices.SortStableFunc(plan.Groups, func(a, b Group) int {
		return cmp.Or(
			cmp.Compare(rank(a), rank(b)),
			cmp.Compare(strings.ToLower(a.Brand), strings.ToLower(b.Brand)),
			cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			cmp.Compare(strings.ToLower(a.Color), strings.ToLower(b.Color)),
			cmp.Compare(a.Key, b.Key),
		)
	})

	return plan
}

func rank(g Group) int {
	if slices.ContainsFunc(g.Actions, func(a Action) bool { return a.Kind == Undecided }) {
		return 0
	}

	return 1
}

func rungOf(ix *match.Index, id int64, in Input) string {
	for _, m := range in.Materials {
		if m.ID == id {
			if _, ok := in.Picks.Twins[id]; ok {
				return "picked"
			}

			if d := ix.Match(m.Spool, in.GTIN); d.Rung != match.Undecided {
				return d.Rung.String()
			}

			return "picked"
		}
	}

	return ""
}

// groupFor finds or adds the group of a color key.
func groupFor(plan *Plan, colors map[string]*match.Color, key string) *Group {
	for i := range plan.Groups {
		if plan.Groups[i].Key == key {
			return &plan.Groups[i]
		}
	}

	g := Group{Key: key}
	if c := colors[key]; c != nil {
		g.Brand, g.Name, g.Color, g.Swatch = c.Brand, c.Name, c.ColorName, hex(c.Hex)
	}

	plan.Groups = append(plan.Groups, g)

	return &plan.Groups[len(plan.Groups)-1]
}

// colorKeys maps each spoolbook spool path to its color key; a spool with no
// color maps to its filament.
func colorKeys(lib spoolbook.Library) map[string]string {
	keys := map[string]string{}

	for _, f := range lib.Filaments {
		for _, s := range f.Spools {
			if s.Color != "" {
				keys[f.ID+"/"+s.ID] = f.ID + "/" + s.Color
			} else {
				keys[f.ID+"/"+s.ID] = f.ID
			}
		}
	}

	return keys
}

func materialGroup(groups map[string]*Group, m MSpool) *Group {
	key := "materials/" + m.MaterialUUID
	g, ok := groups[key]
	if !ok {
		g = &Group{Key: key, Brand: m.Brand, Name: m.Material, Swatch: hex(m.ColorRGBA)}
		groups[key] = g
	}

	g.Materials++

	return g
}

// colorTarget adds m to a color the library has. spoolbook needs the size
// when the color has several: the one with m's package, else the smallest
// that holds what m has left, else the largest.
func colorTarget(c *match.Color, m MSpool) *spoolbook.CreateTarget {
	t := &spoolbook.CreateTarget{Color: c.Filament, Variant: c.ID}
	if len(c.Sizes) < 2 {
		return t
	}

	t.Size = sizeFor(c.Sizes, m)

	return t
}

func sizeFor(sizes []spoolbook.LibrarySize, m MSpool) string {
	if m.PackageUUID != "" {
		for _, z := range sizes {
			if z.OPT != "" && strings.EqualFold(z.OPT, m.PackageUUID) {
				return z.ID
			}
		}
	}

	var fits, largest *spoolbook.LibrarySize

	for i := range sizes {
		z := &sizes[i]
		if z.NetWeight == nil {
			continue
		}

		if largest == nil || *z.NetWeight > *largest.NetWeight {
			largest = z
		}

		if *z.NetWeight >= m.Remaining && (fits == nil || *z.NetWeight < *fits.NetWeight) {
			fits = z
		}
	}

	switch {
	case fits != nil:
		return fits.ID
	case largest != nil:
		return largest.ID
	}

	return sizes[0].ID
}

// newTarget makes a spoolbook filament and color for a Materials spool:
// from its OPT material when it is a catalogue one, else from its fields.
func newTarget(m MSpool) *spoolbook.CreateTarget {
	if m.MaterialSource == "catalogue" && m.MaterialUUID != "" {
		return &spoolbook.CreateTarget{OPT: m.MaterialUUID, Package: m.PackageUUID}
	}

	return &spoolbook.CreateTarget{Fields: &spoolbook.CreateFields{
		Brand: m.Brand, Name: m.Material, Material: m.Type, Color: m.Material, Hex: hex(m.ColorRGBA),
	}}
}

// toMaterials plans the Materials twin of a spoolbook spool; weighed is
// false when nothing says how much it holds.
func toMaterials(c *match.Color, s match.Candidate, lib spoolbook.Library) (_ Action, weighed bool) {
	a := Action{Kind: AddToMaterials, Spoolbook: s.Path}

	switch {
	case s.Remaining != nil:
		a.Remaining = *s.Remaining
	case s.NetWeight != nil:
		a.Remaining = *s.NetWeight
	}

	size := sizeOf(lib, s.Path)

	if s.Remaining == nil && s.NetWeight == nil {
		if size == nil || size.NetWeight == nil {
			return Action{}, false
		}

		a.Remaining = *size.NetWeight
	}

	if c.OPT != "" {
		a.Material = c.OPT
		if size != nil {
			a.Package = size.OPT
		}

		return a, true
	}

	a.Custom = &Custom{
		Key: c.Key(), Name: strings.TrimSpace(c.Name + " " + c.ColorName), Brand: c.Brand, Type: c.Material,
		Color: rgba(c.Hex),
	}

	return a, true
}

func sizeOf(lib spoolbook.Library, path string) *spoolbook.LibrarySize {
	for _, f := range lib.Filaments {
		for _, s := range f.Spools {
			if f.ID+"/"+s.ID != path || s.Size == "" {
				continue
			}

			for _, c := range f.Colors {
				if c.ID != s.Color {
					continue
				}

				for i := range c.Sizes {
					if c.Sizes[i].ID == s.Size {
						return &c.Sizes[i]
					}
				}
			}
		}
	}

	return nil
}

// hex is #rrggbb from #rrggbb or #rrggbbaa, empty otherwise.
func hex(s string) string {
	if len(s) == 7 || len(s) == 9 {
		return strings.ToLower(s[:7])
	}

	return ""
}

// rgba is #rrggbbff from #rrggbb, as Materials writes colors.
func rgba(s string) string {
	if h := hex(s); h != "" {
		return h + "ff"
	}

	return ""
}

// openPaths are the library's spools not used up.
func openPaths(lib spoolbook.Library) map[string]bool {
	out := map[string]bool{}

	for _, f := range lib.Filaments {
		for _, sp := range f.Spools {
			if sp.Finished == "" {
				out[f.ID+"/"+sp.ID] = true
			}
		}
	}

	return out
}

// markedPath is the spoolbook spool a Materials spool's notes name as its
// twin, when this module added it.
func markedPath(notes string) (string, bool) {
	first, _, _ := strings.Cut(notes, "\n")

	path, ok := strings.CutPrefix(strings.TrimSpace(first), Marker)
	if !ok || path == "" {
		return "", false
	}

	return path, true
}

// ends plans what a link's newly ended side carries to the other.
func ends(plan *Plan, in Input, live map[int64]MSpool, keyOf map[string]string, colors map[string]*match.Color) {
	finished := map[string]bool{}
	for _, f := range in.Library.Filaments {
		for _, s := range f.Spools {
			finished[f.ID+"/"+s.ID] = s.Finished != ""
		}
	}

	plan.Ends = map[int64]Ends{}

	for id, path := range in.Links {
		m, ok := live[id]
		if !ok {
			continue
		}

		done, inLibrary := finished[path]
		if !inLibrary {
			plan.Gone = append(plan.Gone, id)
			continue
		}

		now := Ends{Archived: m.Archived, Finished: done, Path: path}
		plan.Ends[id] = now

		before, seen := in.Ends[id]
		if !seen || before.Path != path {
			continue // a new link: what it is now is where it starts
		}

		switch {
		case now.Finished && !before.Finished && !now.Archived:
			g := groupFor(plan, colors, keyOf[path])
			g.Actions = append(g.Actions, Action{Kind: Archive, Materials: id, Spoolbook: path})
		case now.Archived && !before.Archived && !now.Finished:
			g := groupFor(plan, colors, keyOf[path])
			g.Actions = append(g.Actions, Action{Kind: Finish, Materials: id, Spoolbook: path})
		}
	}
}
