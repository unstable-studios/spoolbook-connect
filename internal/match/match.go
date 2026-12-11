// Package match decides which spoolbook color a Materials spool is, and which
// spoolbook spool is its twin. Strongest first: the tag, the OPT material, the
// OPT package, the package's GTIN, then brand, type and a near color with one
// candidate only. Anything else needs a person's decision; it is never guessed.
// No SDK imports.
package match

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// NearColor is how far apart two colors may be, as RGB distance, and still be
// the same color: the Spools page's picker uses the same bound.
const NearColor = 60

// Spool is a Materials spool as matching reads it.
type Spool struct {
	ID int64
	// UUID is a printer-read spool's tag instance UUID.
	UUID string
	// Source is "manual" or "printer".
	Source         string
	MaterialUUID   string
	MaterialSource string
	PackageUUID    string
	Brand          string
	Material       string
	Type           string
	ColorRGBA      string
	Remaining      float64
}

// Color is one spoolbook color with its filament's names.
type Color struct {
	// Filament is "<brand>/<slug>".
	Filament string
	Brand    string
	Name     string
	// Material is the filament's type, such as PLA.
	Material string
	ID       string
	// ColorName is what the library calls the color.
	ColorName string
	// Hex is the color's first swatch, #rrggbb, or empty.
	Hex   string
	OPT   string
	Sizes []spoolbook.LibrarySize
}

// Key is the color's id in the library, "<brand>/<slug>/<color>".
func (c Color) Key() string { return c.Filament + "/" + c.ID }

// Rung is the rule that decided.
type Rung int

const (
	// Undecided: no rule decided; a person picks.
	Undecided Rung = iota
	// Tag: the spool's tag is a spoolbook spool's tag.
	Tag
	// OPTMaterial: the spool's catalogue material is a color's OPT material.
	OPTMaterial
	// OPTPackage: the spool's catalogue package is a size's OPT package.
	OPTPackage
	// GTIN: the package's GTIN is one of a size's codes.
	GTIN
	// Name: same brand and type, and the one near color.
	Name
)

var rungNames = [...]string{"undecided", "tag", "opt_material", "opt_package", "gtin", "name"}

func (r Rung) String() string {
	if int(r) < len(rungNames) {
		return rungNames[r]
	}

	return "rung(" + strconv.Itoa(int(r)) + ")"
}

// Decision is what matching found for one Materials spool.
type Decision struct {
	Rung Rung
	// Color is the spoolbook color, nil when undecided.
	Color *Color
	// Spool is the tagged spoolbook spool ("<brand>/<filament>/<spool>"), set
	// only on the Tag rung.
	Spool string
	// Near lists the colors a person picks from when more than one came close.
	Near []Color
}

// Index is a library prepared for matching.
type Index struct {
	colors []Color
	// tags maps a tag to its spoolbook spool's path and color.
	tags map[string]tagged
	// doubled is a tag two spools claim; it matches neither.
	doubled map[string]bool
}

type tagged struct {
	path  string
	color *Color
}

// NewIndex prepares a library. Finished spools are left out of the tags: a
// used-up spool is no twin.
func NewIndex(lib spoolbook.Library) *Index {
	ix := &Index{tags: map[string]tagged{}, doubled: map[string]bool{}}
	byKey := map[string]int{}

	for _, f := range lib.Filaments {
		for _, c := range f.Colors {
			hex := ""
			if len(c.Swatch) > 0 {
				hex = c.Swatch[0]
			}

			byKey[f.ID+"/"+c.ID] = len(ix.colors)
			ix.colors = append(ix.colors, Color{
				Filament: f.ID, Brand: f.Brand, Name: f.Name, Material: f.Material,
				ID: c.ID, ColorName: c.Name, Hex: hex, OPT: c.OPT, Sizes: c.Sizes,
			})
		}
	}

	for _, f := range lib.Filaments {
		for _, s := range f.Spools {
			if s.Tag == "" || s.Finished != "" {
				continue
			}

			t := tagged{path: f.ID + "/" + s.ID}
			if i, ok := byKey[f.ID+"/"+s.Color]; ok && s.Color != "" {
				t.color = &ix.colors[i]
			}

			key := fold(s.Tag)
			if _, seen := ix.tags[key]; seen {
				// two spools claim one tag: neither is the tag's spool
				ix.doubled[key] = true
			}

			ix.tags[key] = t
		}
	}

	for key := range ix.doubled {
		delete(ix.tags, key)
	}

	return ix
}

// Colors returns the library's colors, in its order.
func (ix *Index) Colors() []Color { return ix.colors }

// Match decides one spool. gtin answers a catalogue package's GTIN, empty
// when it has none or can't be read; nil skips the GTIN rung.
func (ix *Index) Match(s Spool, gtin func(packageUUID string) string) Decision {
	if s.UUID != "" {
		if t, ok := ix.tags[fold(s.UUID)]; ok {
			return Decision{Rung: Tag, Spool: t.path, Color: t.color}
		}
	}

	if s.MaterialSource == "catalogue" && s.MaterialUUID != "" {
		if c := ix.one(func(c Color) bool { return c.OPT != "" && fold(c.OPT) == fold(s.MaterialUUID) }); c != nil {
			return Decision{Rung: OPTMaterial, Color: c}
		}
	}

	if s.PackageUUID != "" {
		if c := ix.one(func(c Color) bool {
			return slices.ContainsFunc(c.Sizes, func(z spoolbook.LibrarySize) bool {
				return z.OPT != "" && fold(z.OPT) == fold(s.PackageUUID)
			})
		}); c != nil {
			return Decision{Rung: OPTPackage, Color: c}
		}

		if code := gtinOf(gtin, s.PackageUUID); code != "" {
			if c := ix.one(func(c Color) bool {
				return slices.ContainsFunc(c.Sizes, func(z spoolbook.LibrarySize) bool {
					return slices.ContainsFunc(z.Codes, func(k string) bool { return digits(k) == code })
				})
			}); c != nil {
				return Decision{Rung: GTIN, Color: c}
			}
		}
	}

	return ix.byName(s)
}

func gtinOf(gtin func(string) string, pkg string) string {
	if gtin == nil {
		return ""
	}

	return digits(gtin(pkg))
}

// one returns the only color that passes, nil for none or more than one.
func (ix *Index) one(ok func(Color) bool) *Color {
	var found *Color

	for i := range ix.colors {
		if !ok(ix.colors[i]) {
			continue
		}

		if found != nil {
			return nil
		}

		found = &ix.colors[i]
	}

	return found
}

// byName is the last rung: same brand, same type, a near color. With several
// near colors, the one whose name the Materials material's name carries wins,
// if exactly one does.
func (ix *Index) byName(s Spool) Decision {
	hex := rgb(s.ColorRGBA)
	if hex == "" || s.Brand == "" || s.Type == "" {
		return Decision{}
	}

	var near []Color

	for _, c := range ix.colors {
		if fold(c.Brand) != fold(s.Brand) || fold(c.Material) != fold(s.Type) {
			continue
		}

		if d, ok := Distance(c.Hex, hex); ok && d <= NearColor {
			near = append(near, c)
		}
	}

	switch len(near) {
	case 0:
		return Decision{}
	case 1:
		return Decision{Rung: Name, Color: &near[0]}
	}

	material := " " + words(s.Material) + " "

	var named []int

	for i, c := range near {
		if n := words(c.ColorName); n != "" && strings.Contains(material, " "+n+" ") {
			named = append(named, i)
		}
	}

	if len(named) == 1 {
		return Decision{Rung: Name, Color: &near[named[0]]}
	}

	return Decision{Near: near}
}

// Distance is the RGB distance between two #rrggbb[aa] colors; false when
// either isn't one.
func Distance(a, b string) (float64, bool) {
	a, b = rgb(a), rgb(b)
	if a == "" || b == "" {
		return 0, false
	}

	var sum float64

	for i := 1; i < 7; i += 2 {
		x, _ := strconv.ParseUint(a[i:i+2], 16, 8)
		y, _ := strconv.ParseUint(b[i:i+2], 16, 8)
		d := float64(x) - float64(y)
		sum += d * d
	}

	return math.Sqrt(sum), true
}

// rgb is #rrggbb from #rrggbb or #rrggbbaa, empty for anything else.
func rgb(s string) string {
	s = strings.TrimSpace(s)
	if (len(s) != 7 && len(s) != 9) || s[0] != '#' {
		return ""
	}

	if _, err := strconv.ParseUint(s[1:], 16, 64); err != nil {
		return ""
	}

	return strings.ToLower(s[:7])
}

// fold is spoolbook's: trimmed and lower case.
func fold(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// words is lower-case letters and digits, one space between runs.
func words(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}), " ")
}

// digits keeps the digits of a code, so "0 8594 1234" and "085941234" agree.
func digits(s string) string {
	var b strings.Builder

	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}

	// a 12-digit UPC and the same code padded to 13 or 14 digits are one
	return strings.TrimLeft(b.String(), "0")
}

// Candidate is a spoolbook spool that may become a twin.
type Candidate struct {
	// Path is "<brand>/<filament>/<spool>".
	Path      string
	Remaining *float64
	NetWeight *float64
}

// grams is what a candidate has left: its amount left, else a sealed spool's
// net weight, else nothing known.
func (c Candidate) grams() (float64, bool) {
	switch {
	case c.Remaining != nil:
		return *c.Remaining, true
	case c.NetWeight != nil:
		return *c.NetWeight, true
	}

	return 0, false
}

// Twin pairs a Materials spool with a spoolbook spool.
type Twin struct {
	Materials int64
	Spoolbook string
}

// Pair twins spools of one color by closest amount left: the closest pair
// first, then the next among those left. Ties go to the lower Materials id,
// then the lower path. A candidate with no amount known pairs only after every
// known one. Spools left over on either side are not paired.
func Pair(materials []Spool, spoolbook []Candidate) []Twin {
	type option struct {
		m, s  int
		gap   float64
		known bool
	}

	var options []option

	for i, m := range materials {
		for j, s := range spoolbook {
			g, ok := s.grams()
			options = append(options, option{m: i, s: j, gap: math.Abs(g - m.Remaining), known: ok})
		}
	}

	slices.SortStableFunc(options, func(a, b option) int {
		if a.known != b.known {
			if a.known {
				return -1
			}

			return 1
		}

		return cmp.Or(
			cmp.Compare(a.gap, b.gap),
			cmp.Compare(materials[a.m].ID, materials[b.m].ID),
			cmp.Compare(spoolbook[a.s].Path, spoolbook[b.s].Path),
		)
	})

	usedM, usedS := map[int]bool{}, map[int]bool{}

	var twins []Twin

	for _, o := range options {
		if usedM[o.m] || usedS[o.s] {
			continue
		}

		usedM[o.m], usedS[o.s] = true, true
		twins = append(twins, Twin{Materials: materials[o.m].ID, Spoolbook: spoolbook[o.s].Path})
	}

	slices.SortFunc(twins, func(a, b Twin) int { return cmp.Compare(a.Materials, b.Materials) })

	return twins
}
