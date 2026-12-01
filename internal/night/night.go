// Package night loads the Localhost Manor night-theme catalog: the ordered set
// of themed weapons, one per night, that the Game Master announces at dusk and
// that unlock classes of Red moves for the night (Requirement 5).
//
// Each night is defined by a YAML file in the repo-root nights/ directory,
// embedded into the binary by the repo-root package (via NightsFS) so the single
// static binary needs no external files. A file supplies an id, a themed name, a
// horror themed_intro
// read at dusk, the real security meaning the theme stands for, and the list of
// vulnerability classes the night newly unlocks for Red:
//
//	id: the-open-window
//	name: The Open Window
//	themed_intro: >- ...
//	real_meaning: >- ...
//	unlocks:
//	  - network-exposure
//
// Three guarantees shape the API:
//
//   - Order is stable. Themes load in ascending filename order (the files are
//     named 01-..., 02-..., so filename order is night order) and that order is
//     the 1-based night numbering. Nothing here iterates a map in a way that
//     affects output.
//   - Unlocks are cumulative (Req 5.3). CumulativeUnlocks(n) returns the sorted
//     union of every night's unlocks from night 1 through night n, so a move
//     unlocked on an early night stays available on every later night. This is
//     exactly the set the GM takes as Config.UnlockedClasses.
//   - Unlocks are validated. Every unlock must name a real manor vulnerability
//     class (cross-checked against manor.Catalog), so a typo cannot silently
//     leave a class locked and turn a legitimate Red move into a false whistle.
//
// Dependency direction: night sits on the engine side of the wall. It may import
// manor (engine-side map data) to validate classes and imports the repo-root
// package for the embedded files; it must never import gm, llm, web or crew. The
// GM reads the cumulative set from here; this package never reaches back into the
// GM.
package night

import (
	"fmt"
	"io/fs"
	"sort"

	"gopkg.in/yaml.v3"

	wardwraith "ward-and-wraith"
	"ward-and-wraith/internal/manor"
)

// MinThemes is the floor on how many night themes the catalog must ship
// (Requirement 5.1: "at least 5 night themes"). Load fails if fewer than this
// many themes are present, so the requirement cannot regress unnoticed.
const MinThemes = 5

// Theme is one night's definition: a themed weapon that unlocks a class (or
// classes) of Red moves. It is immutable data parsed from a nights/*.yaml file.
type Theme struct {
	// ID is the stable identifier from the file (e.g. "the-open-window"). It is
	// independent of the themed Name and never changes once shipped.
	ID string
	// Name is the themed, audience-facing title (e.g. "The Open Window"),
	// announced when the night starts (Req 5.2).
	Name string
	// ThemedIntro is the horror narration line read at dusk when the night
	// begins. It is paired with RealMeaning so themed text and real meaning
	// travel together (steering).
	ThemedIntro string
	// RealMeaning is the plain-language security explanation the themed line
	// stands for, surfaced on demand by commentary.
	RealMeaning string
	// Unlocks is the list of manor vulnerability classes this night newly
	// enables for Red. Each entry is a real manor.Vuln.Class (validated at load
	// time). Stored sorted and de-duplicated.
	Unlocks []string
}

// themeFile is the on-disk YAML shape. It is separate from Theme so the exported
// type carries no YAML tags and the file format can evolve independently.
type themeFile struct {
	ID          string   `yaml:"id"`
	Name        string   `yaml:"name"`
	ThemedIntro string   `yaml:"themed_intro"`
	RealMeaning string   `yaml:"real_meaning"`
	Unlocks     []string `yaml:"unlocks"`
}

// Catalog is an ordered, validated set of night themes. Night numbering is
// 1-based and contiguous: themes[0] is night 1, themes[1] is night 2, and so on.
// Build one with Load (embedded files) or LoadFS (an arbitrary fs.FS, for tests).
type Catalog struct {
	themes []Theme
}

// Load reads and validates the night themes embedded in the binary (the
// repo-root nights/ directory via package nightfs). It is the normal entry
// point; the GM asks a loaded Catalog for each night's cumulative unlock set.
func Load() (*Catalog, error) {
	return LoadFS(wardwraith.NightsFS())
}

// LoadFS reads every "*.yaml" file at the root of fsys, parses each into a
// Theme, orders them by filename (which is night order), and validates the
// whole catalog. It is the seam tests use to feed a controlled set of files;
// Load wires it to the embedded filesystem.
//
// Validation (fail-closed — any problem returns an error and no Catalog):
//   - at least MinThemes themes are present (Req 5.1),
//   - every theme has a non-empty id, name, themed_intro and real_meaning,
//   - every theme unlocks at least one class, and every unlocked class names a
//     real manor vulnerability class (Req 5.1: each night enables a distinct
//     class of Red moves),
//   - ids are unique across the catalog.
//
// Order is derived from a sorted filename list, never from map iteration, so the
// resulting night numbering is deterministic.
func LoadFS(fsys fs.FS) (*Catalog, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("night: read themes dir: %w", err)
	}

	// Collect YAML filenames and sort them; filename order is night order
	// because the files are named 01-..., 02-..., etc.
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !hasYAMLExt(name) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	valid := validClasses()
	seen := make(map[string]string, len(names)) // id -> filename, for dup detection
	themes := make([]Theme, 0, len(names))

	for _, name := range names {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("night: read %s: %w", name, err)
		}
		var tf themeFile
		if err := yaml.Unmarshal(data, &tf); err != nil {
			return nil, fmt.Errorf("night: parse %s: %w", name, err)
		}

		theme, err := buildTheme(name, tf, valid)
		if err != nil {
			return nil, err
		}
		if prev, dup := seen[theme.ID]; dup {
			return nil, fmt.Errorf("night: duplicate theme id %q in %s and %s", theme.ID, prev, name)
		}
		seen[theme.ID] = name
		themes = append(themes, theme)
	}

	if len(themes) < MinThemes {
		return nil, fmt.Errorf("night: need at least %d themes (Req 5.1), loaded %d", MinThemes, len(themes))
	}

	return &Catalog{themes: themes}, nil
}

// buildTheme validates one parsed file and projects it to a Theme. It enforces
// non-empty text fields, at least one unlock, and that every unlock names a real
// manor vulnerability class; unlocks are returned sorted and de-duplicated so
// the Theme is a canonical value regardless of file ordering.
func buildTheme(filename string, tf themeFile, valid map[string]struct{}) (Theme, error) {
	if tf.ID == "" {
		return Theme{}, fmt.Errorf("night: %s: missing id", filename)
	}
	if tf.Name == "" {
		return Theme{}, fmt.Errorf("night: %s (%s): missing name", filename, tf.ID)
	}
	if tf.ThemedIntro == "" {
		return Theme{}, fmt.Errorf("night: %s (%s): missing themed_intro", filename, tf.ID)
	}
	if tf.RealMeaning == "" {
		return Theme{}, fmt.Errorf("night: %s (%s): missing real_meaning", filename, tf.ID)
	}
	if len(tf.Unlocks) == 0 {
		return Theme{}, fmt.Errorf("night: %s (%s): must unlock at least one class (Req 5.1)", filename, tf.ID)
	}

	// De-duplicate and validate each unlock against the manor catalog so a typo
	// cannot silently leave a class locked (which would turn a legitimate Red
	// move into a false whistle).
	set := make(map[string]struct{}, len(tf.Unlocks))
	for _, class := range tf.Unlocks {
		if class == "" {
			return Theme{}, fmt.Errorf("night: %s (%s): empty unlock entry", filename, tf.ID)
		}
		if _, ok := valid[class]; !ok {
			return Theme{}, fmt.Errorf("night: %s (%s): unlock %q is not a manor vulnerability class", filename, tf.ID, class)
		}
		set[class] = struct{}{}
	}
	unlocks := sortedKeys(set)

	return Theme{
		ID:          tf.ID,
		Name:        tf.Name,
		ThemedIntro: tf.ThemedIntro,
		RealMeaning: tf.RealMeaning,
		Unlocks:     unlocks,
	}, nil
}

// Len reports how many night themes the catalog holds. Nights are numbered 1..Len.
func (c *Catalog) Len() int { return len(c.themes) }

// Themes returns the themes in night order (night 1 first). The returned slice
// is a fresh copy, so callers may hold or reorder it without affecting the
// catalog; the Unlocks slice inside each Theme is likewise copied.
func (c *Catalog) Themes() []Theme {
	out := make([]Theme, len(c.themes))
	for i, t := range c.themes {
		out[i] = cloneTheme(t)
	}
	return out
}

// Theme returns the theme for night n (1-based) and true, or the zero Theme and
// false when n is out of range. The returned Theme is a copy.
func (c *Catalog) Theme(n int) (Theme, bool) {
	if n < 1 || n > len(c.themes) {
		return Theme{}, false
	}
	return cloneTheme(c.themes[n-1]), true
}

// CumulativeUnlocks returns the sorted union of every vulnerability class
// unlocked from night 1 through night n inclusive (Req 5.3: earlier unlocks stay
// available on later nights). This is exactly the set the Game Master takes as
// Config.UnlockedClasses for night n.
//
// n is clamped to the catalog range: n <= 0 yields an empty set (nothing
// unlocked before the first night), and n beyond the last night yields the full
// union. The result is a freshly allocated, sorted, de-duplicated slice.
func (c *Catalog) CumulativeUnlocks(n int) []string {
	if n < 0 {
		n = 0
	}
	if n > len(c.themes) {
		n = len(c.themes)
	}
	set := make(map[string]struct{})
	for i := 0; i < n; i++ {
		for _, class := range c.themes[i].Unlocks {
			set[class] = struct{}{}
		}
	}
	return sortedKeys(set)
}

// validClasses builds the set of every vulnerability class defined in the manor
// catalog. Unlocks are validated against this set at load time.
func validClasses() map[string]struct{} {
	cat := manor.Catalog()
	set := make(map[string]struct{}, len(cat))
	for _, v := range cat {
		set[v.Class] = struct{}{}
	}
	return set
}

// sortedKeys returns the keys of set as a sorted slice. Sorting makes the output
// deterministic regardless of Go's map-iteration order.
func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// cloneTheme returns a deep copy of t so callers never share the catalog's
// backing Unlocks slice.
func cloneTheme(t Theme) Theme {
	t.Unlocks = append([]string(nil), t.Unlocks...)
	return t
}

// hasYAMLExt reports whether name ends in a YAML extension (.yaml or .yml).
func hasYAMLExt(name string) bool {
	return hasSuffix(name, ".yaml") || hasSuffix(name, ".yml")
}

// hasSuffix is a tiny local helper to avoid importing strings for one call.
func hasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}
