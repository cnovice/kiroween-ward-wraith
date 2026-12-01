package night

import (
	"testing"
	"testing/fstest"

	"ward-and-wraith/internal/manor"
)

// manorClasses returns the set of every vulnerability class defined in the
// manor catalog, used by tests to assert that unlocks are real classes.
func manorClasses() map[string]struct{} {
	set := make(map[string]struct{})
	for _, v := range manor.Catalog() {
		set[v.Class] = struct{}{}
	}
	return set
}

// loadEmbedded loads the real embedded catalog or fails the test.
func loadEmbedded(t *testing.T) *Catalog {
	t.Helper()
	c, err := Load()
	if err != nil {
		t.Fatalf("Load() embedded catalog: %v", err)
	}
	return c
}

// TestLoadShipsAtLeastFiveThemes covers Req 5.1: the catalog ships at least 5
// night themes.
func TestLoadShipsAtLeastFiveThemes(t *testing.T) {
	c := loadEmbedded(t)
	if c.Len() < MinThemes {
		t.Fatalf("catalog has %d themes, want >= %d (Req 5.1)", c.Len(), MinThemes)
	}
}

// TestThemesWellFormed covers Req 5.1: every theme has a non-empty name,
// themed_intro, real_meaning, and at least one unlock, and every unlock is a
// valid manor vulnerability class.
func TestThemesWellFormed(t *testing.T) {
	c := loadEmbedded(t)
	valid := manorClasses()

	for i, th := range c.Themes() {
		night := i + 1
		if th.ID == "" {
			t.Errorf("night %d: empty ID", night)
		}
		if th.Name == "" {
			t.Errorf("night %d (%s): empty Name", night, th.ID)
		}
		if th.ThemedIntro == "" {
			t.Errorf("night %d (%s): empty ThemedIntro", night, th.ID)
		}
		if th.RealMeaning == "" {
			t.Errorf("night %d (%s): empty RealMeaning", night, th.ID)
		}
		if len(th.Unlocks) == 0 {
			t.Errorf("night %d (%s): no unlocks", night, th.ID)
		}
		for _, class := range th.Unlocks {
			if _, ok := valid[class]; !ok {
				t.Errorf("night %d (%s): unlock %q is not a manor vulnerability class", night, th.ID, class)
			}
		}
	}
}

// TestThemesDistinctFirstClassPerNight covers Req 5.1/5.2: each night announces
// a distinct class of Red moves — the class a night newly introduces (one not
// unlocked by any earlier night) is unique to that night.
func TestThemesDistinctFirstClassPerNight(t *testing.T) {
	c := loadEmbedded(t)

	introducedOn := make(map[string]int) // class -> first night that unlocks it
	for i, th := range c.Themes() {
		night := i + 1
		newThisNight := 0
		for _, class := range th.Unlocks {
			if first, seen := introducedOn[class]; seen {
				t.Errorf("night %d (%s): class %q was already unlocked on night %d — not a distinct new class", night, th.ID, class, first)
				continue
			}
			introducedOn[class] = night
			newThisNight++
		}
		if newThisNight == 0 {
			t.Errorf("night %d (%s): introduces no new class; every night must enable a distinct class of Red moves (Req 5.1)", night, th.ID)
		}
	}
}

// TestThemeLookup covers Req 5.2: Theme(n) returns the right theme for night n,
// 1-based, and reports out-of-range lookups.
func TestThemeLookup(t *testing.T) {
	c := loadEmbedded(t)
	themes := c.Themes()

	if _, ok := c.Theme(0); ok {
		t.Error("Theme(0) should be out of range (nights are 1-based)")
	}
	if _, ok := c.Theme(c.Len() + 1); ok {
		t.Errorf("Theme(%d) should be out of range", c.Len()+1)
	}

	for i, want := range themes {
		night := i + 1
		got, ok := c.Theme(night)
		if !ok {
			t.Fatalf("Theme(%d) not found", night)
		}
		if got.ID != want.ID || got.Name != want.Name {
			t.Errorf("Theme(%d) = %q/%q, want %q/%q", night, got.ID, got.Name, want.ID, want.Name)
		}
	}
}

// TestCumulativeUnlocksMonotonic covers Req 5.3: the unlocked set only grows.
// For every n, CumulativeUnlocks(n) is a subset of CumulativeUnlocks(n+1).
func TestCumulativeUnlocksMonotonic(t *testing.T) {
	c := loadEmbedded(t)

	// Night 0 (before the first night) unlocks nothing.
	if got := c.CumulativeUnlocks(0); len(got) != 0 {
		t.Errorf("CumulativeUnlocks(0) = %v, want empty", got)
	}

	for n := 1; n <= c.Len(); n++ {
		prev := toSet(c.CumulativeUnlocks(n - 1))
		cur := c.CumulativeUnlocks(n)
		curSet := toSet(cur)

		// Subset: everything unlocked by night n-1 is still unlocked at night n.
		for class := range prev {
			if _, ok := curSet[class]; !ok {
				t.Errorf("CumulativeUnlocks(%d) dropped class %q unlocked by night %d (Req 5.3 violated)", n, class, n-1)
			}
		}
		// Sorted output.
		if !isSorted(cur) {
			t.Errorf("CumulativeUnlocks(%d) = %v is not sorted", n, cur)
		}
	}
}

// TestCumulativeUnlocksEqualsUnion covers Req 5.3: CumulativeUnlocks(n) equals
// the union of the per-night unlocks from night 1 through night n.
func TestCumulativeUnlocksEqualsUnion(t *testing.T) {
	c := loadEmbedded(t)
	themes := c.Themes()

	for n := 1; n <= c.Len(); n++ {
		want := make(map[string]struct{})
		for i := 0; i < n; i++ {
			for _, class := range themes[i].Unlocks {
				want[class] = struct{}{}
			}
		}
		got := toSet(c.CumulativeUnlocks(n))
		if !setsEqual(got, want) {
			t.Errorf("CumulativeUnlocks(%d) = %v, want union %v", n, keys(got), keys(want))
		}
	}
}

// TestCumulativeUnlocksClampsAboveRange covers the documented clamp: asking for
// a night beyond the last returns the full union.
func TestCumulativeUnlocksClampsAboveRange(t *testing.T) {
	c := loadEmbedded(t)
	full := toSet(c.CumulativeUnlocks(c.Len()))
	beyond := toSet(c.CumulativeUnlocks(c.Len() + 5))
	if !setsEqual(full, beyond) {
		t.Errorf("CumulativeUnlocks beyond range = %v, want full union %v", keys(beyond), keys(full))
	}
}

// TestFirstNightUnlocksAtLeastOne is a sanity floor on the very first night: it
// must unlock Red's opening class so night 1 is playable (Req 5.2).
func TestFirstNightUnlocksAtLeastOne(t *testing.T) {
	c := loadEmbedded(t)
	if got := c.CumulativeUnlocks(1); len(got) == 0 {
		t.Error("night 1 unlocks nothing; Red would have no legal act on the opening night")
	}
}

// --- LoadFS validation tests (controlled in-memory filesystems) ---

// validClass returns some real manor vulnerability class to build valid fixtures.
func validClass(t *testing.T) string {
	t.Helper()
	cat := manor.Catalog()
	if len(cat) == 0 {
		t.Fatal("manor catalog is empty")
	}
	return cat[0].Class
}

func TestLoadFSRejectsTooFewThemes(t *testing.T) {
	class := validClass(t)
	fsys := fstest.MapFS{
		"01.yaml": file("a", "A", class),
		"02.yaml": file("b", "B", class),
	}
	if _, err := LoadFS(fsys); err == nil {
		t.Fatalf("LoadFS with 2 themes should fail (need >= %d)", MinThemes)
	}
}

func TestLoadFSRejectsUnknownClass(t *testing.T) {
	class := validClass(t)
	files := fiveValid(t, class)
	files["01.yaml"] = file("a", "A", "not-a-real-class")
	if _, err := LoadFS(files); err == nil {
		t.Fatal("LoadFS with an unknown unlock class should fail (typo guard)")
	}
}

func TestLoadFSRejectsMissingFields(t *testing.T) {
	class := validClass(t)
	cases := map[string]fstest.MapFS{
		"missing name":         withFirst(t, class, "{id: a, themed_intro: x, real_meaning: y, unlocks: ["+class+"]}"),
		"missing themed_intro": withFirst(t, class, "{id: a, name: A, real_meaning: y, unlocks: ["+class+"]}"),
		"missing real_meaning": withFirst(t, class, "{id: a, name: A, themed_intro: x, unlocks: ["+class+"]}"),
		"no unlocks":           withFirst(t, class, "{id: a, name: A, themed_intro: x, real_meaning: y}"),
	}
	for name, fsys := range cases {
		if _, err := LoadFS(fsys); err == nil {
			t.Errorf("%s: LoadFS should fail", name)
		}
	}
}

func TestLoadFSRejectsDuplicateID(t *testing.T) {
	class := validClass(t)
	files := fiveValid(t, class)
	// Make night 2 reuse night 1's id.
	files["02.yaml"] = file("a", "B", class)
	if _, err := LoadFS(files); err == nil {
		t.Fatal("LoadFS with a duplicate theme id should fail")
	}
}

func TestLoadFSOrdersByFilename(t *testing.T) {
	class := validClass(t)
	fsys := fstest.MapFS{
		"03.yaml": file("c", "C", class),
		"01.yaml": file("a", "A", class),
		"02.yaml": file("b", "B", class),
		"05.yaml": file("e", "E", class),
		"04.yaml": file("d", "D", class),
	}
	c, err := LoadFS(fsys)
	if err != nil {
		t.Fatalf("LoadFS: %v", err)
	}
	wantIDs := []string{"a", "b", "c", "d", "e"}
	for i, want := range wantIDs {
		got, ok := c.Theme(i + 1)
		if !ok || got.ID != want {
			t.Errorf("night %d: got %q, want %q (themes must load in filename order)", i+1, got.ID, want)
		}
	}
}

// --- helpers ---

func file(id, name, class string) *fstest.MapFile {
	body := "id: " + id + "\nname: " + name +
		"\nthemed_intro: a dusk line\nreal_meaning: the real meaning\nunlocks:\n  - " + class + "\n"
	return &fstest.MapFile{Data: []byte(body)}
}

// fiveValid returns a fresh five-theme valid fixture using distinct ids.
func fiveValid(t *testing.T, class string) fstest.MapFS {
	t.Helper()
	return fstest.MapFS{
		"01.yaml": file("a", "A", class),
		"02.yaml": file("b", "B", class),
		"03.yaml": file("c", "C", class),
		"04.yaml": file("d", "D", class),
		"05.yaml": file("e", "E", class),
	}
}

// withFirst returns a five-theme fixture whose first file has a raw (possibly
// malformed) body, to test field validation.
func withFirst(t *testing.T, class, rawFirst string) fstest.MapFS {
	t.Helper()
	fsys := fiveValid(t, class)
	fsys["01.yaml"] = &fstest.MapFile{Data: []byte(rawFirst + "\n")}
	return fsys
}

func toSet(ss []string) map[string]struct{} {
	m := make(map[string]struct{}, len(ss))
	for _, s := range ss {
		m[s] = struct{}{}
	}
	return m
}

func setsEqual(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

func keys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func isSorted(ss []string) bool {
	for i := 1; i < len(ss); i++ {
		if ss[i-1] > ss[i] {
			return false
		}
	}
	return true
}
