// Paket main - Tests: Muster, Listenfilter und Cursorregel (Build 93, Teil 1)
//
// Prüft die reine Fachlogik aus filemanager_filter.go ohne Oberfläche:
//   - compileFMPattern: leer, Trenner ";", ungültige Muster (path.ErrBadPattern)
//   - fmPattern.matches / matchesEntry: Shell-Muster auf den Rohnamen, ohne
//     Groß-/Kleinschreibung, Teilstring ohne Joker, "/" am Ende = nur
//     Verzeichnisse, ".." nie, Steuerzeichen und sehr lange Namen
//   - entryKey, fmEntryLess (gleiche Reihenfolge wie sortFMEntries), refreshCursor
//   - filePanel.visibleOf/setFilter/filterCounts/markByPattern
//   - filePanel.applyRefresh: die Cursorregel des Nutzerwunsches vom
//     2026-11-30 (Name bleibt mit gleicher Bildschirmzeile, fehlender Name ->
//     nächster in der Sortierung, keiner danach -> letzter, Versatz geklemmt,
//     Cursor auf "..", unveränderte Liste, leere Liste) und die Markierungen
//     über Name + Art (Datei "x" -> Verzeichnis "x" löscht die Markierung)
//
// @author Kurt Ingwer
// @date   2026-12-02 13:12
package main

import (
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"testing"
	"time"
)

// --- Bausteine ---

// b93Up, b93Dir, b93File, b93Link erzeugen Einträge für die Fachlogik.
func b93Up() fmEntry              { return fmEntry{name: "..", dir: true, parent: true} }
func b93Dir(name string) fmEntry  { return fmEntry{name: name, dir: true} }
func b93File(name string) fmEntry { return fmEntry{name: name, size: 10} }

// b93Link erzeugt einen Symlink; dir=true: Ziel ist ein Verzeichnis,
// dir=false: Ziel ist eine Datei bzw. defekt.
func b93Link(name string, dir bool) fmEntry {
	return fmEntry{name: name, dir: dir, symlink: true}
}

// b93Panel baut ein Fenster mit sortierter, ungefilterter Liste.
func b93Panel(entries ...fmEntry) *filePanel {
	sorted := append([]fmEntry(nil), entries...)
	sortFMEntries(sorted)
	p := &filePanel{path: "/x"}
	p.applyListing("/x", sorted, "")
	return p
}

// b93Names liefert die Namen einer Liste.
func b93Names(list []fmEntry) []string {
	names := make([]string, len(list))
	for i, e := range list {
		names[i] = e.name
	}
	return names
}

// b93Numbered liefert n Dateien f00, f01, ... (bereits sortiert).
func b93Numbered(n int) []fmEntry {
	out := make([]fmEntry, n)
	for i := range out {
		out[i] = b93File(fmt.Sprintf("f%02d", i))
	}
	return out
}

// b93CursorName liefert den Namen unter dem Cursor ("" = keiner).
func b93CursorName(p *filePanel) string {
	if e, ok := p.current(); ok {
		return e.name
	}
	return ""
}

// --- compileFMPattern ---

// TestCompileFMPatternEmpty - leere Eingabe, nur Leerzeichen und nur Trenner
// ergeben kein Muster (nil, nil): der Filter wird aufgehoben, nichts wird
// markiert. Randfall: ";;" und Tabulator dürfen nicht als Muster "" gelten
// (das würde alles treffen).
func TestCompileFMPatternEmpty(t *testing.T) {
	for _, in := range []string{"", " ", "  \t ", ";", ";;", " ; ; ", "\t;\t"} {
		pat, err := compileFMPattern(in)
		if pat != nil || err != nil {
			t.Errorf("compileFMPattern(%q) = %v, %v; erwartet nil, nil", in, pat, err)
		}
	}
}

// TestCompileFMPatternInvalid - ungültige Shell-Muster werden abgelehnt
// (path.ErrBadPattern), auch wenn nur EIN Teil ungültig ist und auch mit
// "/" am Ende. Der Aufrufer behält dann den alten Filter.
func TestCompileFMPatternInvalid(t *testing.T) {
	for _, in := range []string{"[a-", "[", "*[", "a[b", "[]a]x[", "*.jpg;[a-", "[a-/", "[^"} {
		pat, err := compileFMPattern(in)
		if pat != nil || !errors.Is(err, path.ErrBadPattern) {
			t.Errorf("compileFMPattern(%q) = %v, %v; erwartet nil, ErrBadPattern", in, pat, err)
		}
	}
}

// TestCompileFMPatternValid - gültige Muster werden übersetzt; ein Muster
// ohne Joker (auch mit Backslash-freiem Text) ist kein Fehler, selbst wenn
// es "]" oder "-" enthält (nur "*", "?" und "[" machen es zum Shell-Muster).
func TestCompileFMPatternValid(t *testing.T) {
	for _, in := range []string{"*.jpg", "a?c", "[a-c]*", "rechnung", "a]b", "a-b", "a\\b", "*.jpg;*.png", "src/", "/", "*.JPG ; src/"} {
		pat, err := compileFMPattern(in)
		if pat == nil || err != nil {
			t.Errorf("compileFMPattern(%q) = %v, %v; erwartet ein Muster", in, pat, err)
		}
	}
}

// --- matches ---

// TestFMPatternMatches - Tabelle der Musterregeln: Groß-/Kleinschreibung
// egal, Joker müssen den GANZEN Namen treffen, ohne Joker gilt Teilstring,
// ";" verknüpft mit ODER, "/" am Ende gilt nur für Verzeichnisse und alle
// anderen Muster nur für Dateien.
func TestFMPatternMatches(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		dir     bool
		want    bool
	}{
		{"*.jpg", "foto.jpg", false, true},
		{"*.JPG", "Foto.jpg", false, true},
		{"*.jpg", "FOTO.JPG", false, true},
		{"*.jpg", "foto.jpg.bak", false, false},
		{"*.jpg", "jpg", false, false},
		{"foto.*", "foto.jpg", false, true},
		{"a?c", "abc", false, true},
		{"a?c", "ac", false, false},
		{"a?c", "abbc", false, false},
		{"[a-c]*", "beta", false, true},
		{"[a-c]*", "delta", false, false},
		{"[^a-c]*", "delta", false, true},
		{"rechnung", "2026-Rechnung-03.pdf", false, true},
		{"RECHNUNG", "2026-rechnung-03.pdf", false, true},
		{"rechnung", "quittung.pdf", false, false},
		{"*.jpg;*.png", "a.png", false, true},
		{"*.jpg;*.png", "a.gif", false, false},
		{" *.jpg ; *.png ", "a.png", false, true},
		{"*.jpg;;*.png", "a.jpg", false, true},
		// Verzeichnisse: nur Teile mit "/" am Ende
		{"src/", "src", true, true},
		{"src/", "SRC", true, true},
		{"src/", "mysrc", true, true},
		{"src/", "src", false, false},
		{"s*/", "src", true, true},
		{"s*/", "docs", true, false},
		{"/", "irgendein", true, true},
		{"/", "datei", false, false},
		{"*.jpg", "bilder.jpg", true, false},
		{"*.jpg;src/", "src", true, true},
		{"*.jpg;src/", "src", false, false},
		{"*.jpg;src/", "x.jpg", false, true},
		// Umlaute und Unicode: Kleinschreibung nach Unicode
		{"*.TXT", "Bärenstark.txt", false, true},
		{"ärger", "ÄRGER.md", false, true},
		{"*.txt", "日本語.txt", false, true},
	}
	for _, c := range cases {
		pat, err := compileFMPattern(c.pattern)
		if err != nil || pat == nil {
			t.Fatalf("compileFMPattern(%q): %v, %v", c.pattern, pat, err)
		}
		if got := pat.matches(c.name, c.dir); got != c.want {
			t.Errorf("%q.matches(%q, dir=%v) = %v, erwartet %v", c.pattern, c.name, c.dir, got, c.want)
		}
	}
}

// TestFMPatternMatchesNil - ein nil-Muster passt auf nichts (kein Absturz).
func TestFMPatternMatchesNil(t *testing.T) {
	var pat *fmPattern
	if pat.matches("a", false) || pat.matches("a", true) || pat.matchesEntry(b93File("a")) {
		t.Error("nil-Muster trifft")
	}
}

// TestFMPatternMatchesRawNames - Angriff: Der Name vom Server enthält
// Steuerzeichen und Escape-Folgen. Das Muster arbeitet auf dem ROHNAMEN
// (nicht auf dem bereinigten Anzeigenamen): "*" und die Endung treffen, ein
// Muster auf den bereinigten Text ("?") trifft das Steuerzeichen nicht
// zufällig anders als der Rohname.
func TestFMPatternMatchesRawNames(t *testing.T) {
	evil := "a\x1b[2Jb\x07.txt"
	pat, _ := compileFMPattern("*.txt")
	if !pat.matches(evil, false) {
		t.Error("*.txt trifft den Rohnamen mit Steuerzeichen nicht")
	}
	pat, _ = compileFMPattern("a\x1b*")
	if !pat.matches(evil, false) {
		t.Error("Muster mit ESC trifft den Rohnamen nicht (Rohname erwartet)")
	}
	// Zeilenumbruch im Namen: "*" trifft ihn trotzdem (path.Match, kein Regex)
	pat, _ = compileFMPattern("*")
	if !pat.matches("zeile1\nzeile2", false) {
		t.Error("* trifft einen Namen mit Zeilenumbruch nicht")
	}
}

// TestFMPatternMatchesLongName - Randfall: sehr lange Namen (4000 Zeichen)
// und ein Muster mit vielen Sternen dürfen nicht ewig rechnen (kein
// exponentielles Zurückgehen).
func TestFMPatternMatchesLongName(t *testing.T) {
	long := strings.Repeat("a", 4000)
	pat, err := compileFMPattern("*" + strings.Repeat("a*", 30) + "b")
	if err != nil || pat == nil {
		t.Fatalf("compileFMPattern: %v, %v", pat, err)
	}
	done := make(chan bool, 1)
	go func() { done <- pat.matches(long, false) }()
	select {
	case got := <-done:
		if got {
			t.Error("Muster mit b trifft einen Namen ohne b")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Muster auf langem Namen rechnet länger als 5 s")
	}
	plain, _ := compileFMPattern(strings.Repeat("a", 3999))
	if !plain.matches(long, false) {
		t.Error("Teilstring im langen Namen nicht gefunden")
	}
}

// TestFMPatternMatchesEntry - Auswahl per Muster: ".." passt nie (auch nicht
// mit "*" oder "/"), Symlinks auf Verzeichnisse zählen als Verzeichnis,
// Symlinks auf Dateien und defekte Symlinks als Datei.
func TestFMPatternMatchesEntry(t *testing.T) {
	all, _ := compileFMPattern("*")
	dirs, _ := compileFMPattern("/")
	both, _ := compileFMPattern("*;/")
	cases := []struct {
		e         fmEntry
		all, dirs bool
	}{
		{b93Up(), false, false},
		{b93File("a"), true, false},
		{b93Dir("d"), false, true},
		{b93Link("l-dir", true), false, true},
		{b93Link("l-file", false), true, false},
	}
	for _, c := range cases {
		if got := all.matchesEntry(c.e); got != c.all {
			t.Errorf("* auf %q = %v, erwartet %v", c.e.name, got, c.all)
		}
		if got := dirs.matchesEntry(c.e); got != c.dirs {
			t.Errorf("/ auf %q = %v, erwartet %v", c.e.name, got, c.dirs)
		}
	}
	if both.matchesEntry(b93Up()) {
		t.Error("\"*;/\" trifft \"..\"")
	}
}

// --- entryKey / Sortierung / refreshCursor ---

// TestEntryKeyKinds - Name + Art unterscheiden Datei, Verzeichnis und
// Symlink; derselbe Name mit anderer Art ist ein anderer Schlüssel.
func TestEntryKeyKinds(t *testing.T) {
	file, dir, link := entryKey(b93File("x")), entryKey(b93Dir("x")), entryKey(b93Link("x", true))
	if file.kind != fmKindFile || dir.kind != fmKindDir || link.kind != fmKindSymlink {
		t.Errorf("Arten = %v %v %v", file.kind, dir.kind, link.kind)
	}
	if file == dir || file == link || dir == link {
		t.Error("gleicher Name, andere Art: Schlüssel gleich")
	}
	if entryKey(b93Link("x", false)) != link {
		t.Error("Symlink auf Datei und auf Verzeichnis sind verschiedene Schlüssel")
	}
}

// TestFMEntryLessMatchesSort - fmEntryLess ist die Reihenfolge von
// sortFMEntries: ".." zuerst, dann Verzeichnisse (auch Symlinks darauf),
// dann Dateien; ohne Beachtung der Groß-/Kleinschreibung, bei Gleichstand
// nach Rohnamen. Irreflexiv und asymmetrisch.
func TestFMEntryLessMatchesSort(t *testing.T) {
	list := []fmEntry{b93File("b.txt"), b93Dir("Zeta"), b93File("A.txt"), b93Up(), b93Dir("alpha"), b93Link("lnk", true), b93File("a.txt"), b93File("B.txt")}
	sorted := append([]fmEntry(nil), list...)
	sortFMEntries(sorted)
	want := ".., alpha, lnk, Zeta, A.txt, a.txt, B.txt, b.txt"
	if got := strings.Join(b93Names(sorted), ", "); got != want {
		t.Fatalf("Sortierung = %s, erwartet %s", got, want)
	}
	for i, a := range sorted {
		if fmEntryLess(a, a) {
			t.Errorf("fmEntryLess(%q, %q) = true (nicht irreflexiv)", a.name, a.name)
		}
		for j, b := range sorted {
			if got := fmEntryLess(a, b); got != (i < j) {
				t.Errorf("fmEntryLess(%q, %q) = %v, erwartet %v", a.name, b.name, got, i < j)
			}
		}
	}
}

// TestRefreshCursor - Cursorregel für die Position: gleicher Name, sonst der
// erste Eintrag, der danach käme, sonst der letzte; ".." bleibt "..".
func TestRefreshCursor(t *testing.T) {
	list := []fmEntry{b93Up(), b93Dir("d1"), b93Dir("d3"), b93File("a.txt"), b93File("c.txt"), b93File("e.txt")}
	cases := []struct {
		label string
		old   fmEntry
		want  int
	}{
		{"gleicher Name", b93File("c.txt"), 4},
		{"Verzeichnis bleibt", b93Dir("d3"), 2},
		{"Eltern bleibt", b93Up(), 0},
		{"fehlende Datei -> nächste in der Sortierung", b93File("b.txt"), 4},
		{"fehlendes Verzeichnis -> nächstes Verzeichnis", b93Dir("d2"), 2},
		{"fehlendes Verzeichnis nach allen -> erste Datei", b93Dir("zz"), 3},
		{"fehlende Datei nach allen -> letzter", b93File("zzz.txt"), 5},
		{"fehlende Datei vor allen -> erste Datei", b93File("0.txt"), 3},
	}
	for _, c := range cases {
		if got := refreshCursor(list, c.old); got != c.want {
			t.Errorf("%s: refreshCursor = %d, erwartet %d", c.label, got, c.want)
		}
	}
	if got := refreshCursor(nil, b93File("a")); got != 0 {
		t.Errorf("leere Liste: %d, erwartet 0", got)
	}
	if got := refreshCursor([]fmEntry{b93File("a")}, b93File("zz")); got != 0 {
		t.Errorf("ein Eintrag davor: %d, erwartet 0 (letzter)", got)
	}
}

// --- Filter auf dem Fenster ---

// TestVisibleOfKeepsDirsAndParent - Verzeichnisse und ".." bleiben immer
// sichtbar, Dateien nur bei Treffer; ohne Filter alles. Das Ergebnis ist
// eine neue Liste ohne Markierungen, die Quelle bleibt unverändert
// (Randfall: Aliasing).
func TestVisibleOfKeepsDirsAndParent(t *testing.T) {
	marked := b93File("a.jpg")
	marked.marked = true
	src := []fmEntry{b93Up(), b93Dir("d"), b93Link("ld", true), marked, b93File("b.txt"), b93Link("lf.jpg", false)}
	p := &filePanel{}
	if got := p.visibleOf(src); len(got) != len(src) {
		t.Fatalf("ohne Filter %d Einträge, erwartet %d", len(got), len(src))
	}
	p.filter, _ = compileFMPattern("*.jpg")
	got := p.visibleOf(src)
	if want := "..,d,ld,a.jpg,lf.jpg"; strings.Join(b93Names(got), ",") != want {
		t.Errorf("sichtbar = %v, erwartet %s", b93Names(got), want)
	}
	for _, e := range got {
		if e.marked {
			t.Errorf("%q kommt markiert aus visibleOf", e.name)
		}
	}
	if !src[3].marked {
		t.Error("visibleOf hat die Quelle verändert (Markierung verloren)")
	}
}

// TestFilterCounts - die Zahlen in "Filter: *.jpg (12/340)" zählen ohne "..".
func TestFilterCounts(t *testing.T) {
	p := b93Panel(b93Up(), b93Dir("d"), b93File("a.jpg"), b93File("b.txt"), b93File("c.txt"))
	if v, a := p.filterCounts(); v != 4 || a != 4 {
		t.Errorf("ohne Filter %d/%d, erwartet 4/4", v, a)
	}
	pat, _ := compileFMPattern("*.jpg")
	p.setFilter("*.jpg", pat, 10)
	if v, a := p.filterCounts(); v != 2 || a != 4 {
		t.Errorf("mit Filter %d/%d, erwartet 2/4", v, a)
	}
	if p.listing()[2].name != "a.jpg" || len(p.listing()) != 5 {
		t.Errorf("listing() verliert Einträge: %v", b93Names(p.listing()))
	}
}

// TestListingFallsBackToEntries - Fenster ohne all (von Hand befüllt, wie in
// älteren Tests) liefern ihre sichtbare Liste.
func TestListingFallsBackToEntries(t *testing.T) {
	p := &filePanel{entries: []fmEntry{b93File("a")}}
	if got := p.listing(); len(got) != 1 || got[0].name != "a" {
		t.Errorf("listing() = %v", got)
	}
	if v, a := p.filterCounts(); v != 1 || a != 1 {
		t.Errorf("filterCounts = %d/%d", v, a)
	}
}

// TestSetFilterRemovesHiddenMarks - SICHERHEIT: Ein markierter Eintrag, den
// der Filter ausblendet, verliert die Markierung und bekommt sie auch beim
// Aufheben des Filters nicht zurück (F5/F6/F8 dürfen nie auf Unsichtbares
// wirken). Sichtbare Markierungen bleiben.
func TestSetFilterRemovesHiddenMarks(t *testing.T) {
	p := b93Panel(b93Up(), b93Dir("d"), b93File("a.jpg"), b93File("b.txt"), b93File("c.jpg"))
	for i := range p.entries {
		if !p.entries[i].parent {
			p.entries[i].marked = true
		}
	}
	pat, _ := compileFMPattern("*.jpg")
	p.setFilter("*.jpg", pat, 10)
	if got := markedNames(*p); strings.Join(got, ",") != "d,a.jpg,c.jpg" {
		t.Errorf("nach Filter markiert: %v", got)
	}
	for _, e := range p.listing() {
		if e.marked {
			t.Errorf("all enthält markierten Eintrag %q", e.name)
		}
	}
	p.setFilter("", nil, 10)
	if got := markedNames(*p); strings.Join(got, ",") != "d,a.jpg,c.jpg" {
		t.Errorf("nach Aufheben markiert: %v (b.txt darf nicht zurückkehren)", got)
	}
	if p.filterText != "" || p.filter != nil || len(p.entries) != 5 {
		t.Errorf("Filter nicht aufgehoben: %q %v %d", p.filterText, p.filter, len(p.entries))
	}
}

// TestSetFilterNilClearsText - setFilter mit nil-Muster löscht auch den
// Anzeigetext (kein Rest wie "Filter: x" ohne Wirkung).
func TestSetFilterNilClearsText(t *testing.T) {
	p := b93Panel(b93Up(), b93File("a"))
	p.setFilter("irgendwas", nil, 10)
	if p.filterText != "" || p.filter != nil {
		t.Errorf("filterText = %q, filter = %v", p.filterText, p.filter)
	}
}

// TestSetFilterCursorOnHiddenEntry - Steht der Cursor auf einer Datei, die
// der Filter ausblendet, geht er nach der Cursorregel auf den nächsten
// sichtbaren Eintrag (nicht an einen beliebigen Platz, kein Index außerhalb).
func TestSetFilterCursorOnHiddenEntry(t *testing.T) {
	p := b93Panel(b93Up(), b93Dir("d"), b93File("a.txt"), b93File("b.txt"), b93File("c.jpg"), b93File("d.txt"))
	p.cursor = 3 // b.txt
	pat, _ := compileFMPattern("*.jpg")
	p.setFilter("*.jpg", pat, 10)
	if got := b93CursorName(p); got != "c.jpg" {
		t.Errorf("Cursor auf %q, erwartet c.jpg (nächster sichtbarer)", got)
	}
	// Alle Dateien ausgeblendet, Cursor auf einer Datei: letzter Eintrag
	p = b93Panel(b93Up(), b93Dir("d"), b93File("a.txt"))
	p.cursor = 2
	pat, _ = compileFMPattern("*.jpg")
	p.setFilter("*.jpg", pat, 10)
	if got := b93CursorName(p); got != "d" {
		t.Errorf("Cursor auf %q, erwartet d (letzter)", got)
	}
}

// TestMarkByPattern - "+" und "-": nur Dateien, "/" am Ende nur
// Verzeichnisse, ".." nie; Rückgabe = Zahl der Treffer (0 = "Keine passenden
// Einträge"); mark=false hebt nur die Treffer auf.
func TestMarkByPattern(t *testing.T) {
	p := b93Panel(b93Up(), b93Dir("src"), b93Dir("docs"), b93Link("ld", true), b93File("a.txt"), b93File("b.txt"), b93File("c.jpg"), b93Link("lf.txt", false))
	txt, _ := compileFMPattern("*.txt")
	if n := p.markByPattern(txt, true); n != 3 {
		t.Errorf("*.txt: %d Treffer, erwartet 3", n)
	}
	if got := strings.Join(markedNames(*p), ","); got != "a.txt,b.txt,lf.txt" {
		t.Errorf("markiert = %s", got)
	}
	dirs, _ := compileFMPattern("s*/")
	if n := p.markByPattern(dirs, true); n != 1 {
		t.Errorf("s*/: %d Treffer, erwartet 1", n)
	}
	all, _ := compileFMPattern("*;/")
	p.markByPattern(all, true)
	for _, e := range p.entries {
		if e.parent && e.marked {
			t.Error("\"..\" wurde markiert")
		}
		if !e.parent && !e.marked {
			t.Errorf("%q nicht markiert nach \"*;/\"", e.name)
		}
	}
	if n := p.markByPattern(txt, false); n != 3 {
		t.Errorf("Abwählen: %d Treffer, erwartet 3", n)
	}
	if got := len(markedNames(*p)); got != 4 {
		t.Errorf("nach Abwählen %d markiert, erwartet 4 (src, docs, ld, c.jpg)", got)
	}
	none, _ := compileFMPattern("*.zip")
	if n := p.markByPattern(none, true); n != 0 {
		t.Errorf("*.zip: %d Treffer, erwartet 0", n)
	}
}

// TestMarkByPatternOnlyVisible - SICHERHEIT: Unter einem Filter markiert "+"
// nur Sichtbares; die ausgeblendete Datei bleibt auch nach Aufheben des
// Filters unmarkiert.
func TestMarkByPatternOnlyVisible(t *testing.T) {
	p := b93Panel(b93Up(), b93File("a.jpg"), b93File("b.txt"))
	jpg, _ := compileFMPattern("*.jpg")
	p.setFilter("*.jpg", jpg, 10)
	all, _ := compileFMPattern("*")
	if n := p.markByPattern(all, true); n != 1 {
		t.Errorf("%d Treffer unter dem Filter, erwartet 1", n)
	}
	p.setFilter("", nil, 10)
	if got := strings.Join(markedNames(*p), ","); got != "a.jpg" {
		t.Errorf("markiert nach Aufheben = %q, erwartet nur a.jpg (b.txt war nie sichtbar)", got)
	}
}

// --- applyRefresh: Cursorregel ---

// TestApplyRefreshKeepsNameAndRow - Nutzerwunsch: der Cursor bleibt auf
// derselben Datei UND in derselben Bildschirmzeile, auch wenn davor
// Einträge hinzukommen.
func TestApplyRefreshKeepsNameAndRow(t *testing.T) {
	p := b93Panel(b93Numbered(20)...)
	p.cursor, p.offset = 8, 5 // f08 in Bildschirmzeile 3
	list := append([]fmEntry{b93File("a1"), b93File("a2"), b93File("a3")}, b93Numbered(20)...)
	p.applyRefresh(list, 5)
	if got := b93CursorName(p); got != "f08" {
		t.Fatalf("Cursor auf %q, erwartet f08", got)
	}
	if p.cursor != 11 || p.offset != 8 {
		t.Errorf("cursor/offset = %d/%d, erwartet 11/8 (Bildschirmzeile 3)", p.cursor, p.offset)
	}
}

// TestApplyRefreshRowWhenOffsetCannotHold - Die Höhe hält nur, wo es geht:
// rutscht der Name ganz nach oben (Index 1), ist der Versatz 0 und die
// Bildschirmzeile 1 statt 3.
func TestApplyRefreshRowWhenOffsetCannotHold(t *testing.T) {
	p := b93Panel(b93Numbered(20)...)
	p.cursor, p.offset = 8, 5
	list := b93Numbered(20)[7:] // f07.. : f08 steht auf Index 1
	p.applyRefresh(list, 5)
	if got := b93CursorName(p); got != "f08" || p.cursor != 1 || p.offset != 0 {
		t.Errorf("Cursor %q (%d), Versatz %d; erwartet f08 (1), 0", got, p.cursor, p.offset)
	}
}

// TestApplyRefreshMissingNameTakesNext - Der Name fehlt: der Cursor geht auf
// den Eintrag, der in der Sortierung danach käme (hier f09, jetzt an der
// Stelle des gelöschten).
func TestApplyRefreshMissingNameTakesNext(t *testing.T) {
	p := b93Panel(b93Numbered(20)...)
	p.cursor, p.offset = 8, 5
	var list []fmEntry
	for _, e := range b93Numbered(20) {
		if e.name != "f08" {
			list = append(list, e)
		}
	}
	p.applyRefresh(list, 5)
	if got := b93CursorName(p); got != "f09" {
		t.Errorf("Cursor auf %q, erwartet f09", got)
	}
	if p.cursor-p.offset != 3 {
		t.Errorf("Bildschirmzeile %d, erwartet 3", p.cursor-p.offset)
	}
}

// TestApplyRefreshMissingNameNothingAfter - Nutzerwunsch: ist der Cursor
// tiefer als das letzte Element, wird das letzte gewählt; der Versatz bleibt
// in [0, len-rows] und der Cursor sichtbar.
func TestApplyRefreshMissingNameNothingAfter(t *testing.T) {
	p := b93Panel(b93Numbered(20)...)
	p.cursor, p.offset = 17, 15
	list := b93Numbered(8)
	p.applyRefresh(list, 5)
	if got := b93CursorName(p); got != "f07" {
		t.Errorf("Cursor auf %q, erwartet f07 (letzter)", got)
	}
	if p.offset < 0 || p.offset > 3 || p.cursor < p.offset || p.cursor >= p.offset+5 {
		t.Errorf("Versatz %d bei Cursor %d (len 8, rows 5): unzulässig", p.offset, p.cursor)
	}
}

// TestApplyRefreshOffsetClamped - schrumpft die Liste auf weniger Zeilen als
// das Fenster hat, ist der Versatz 0 (nicht negativ, nicht über das Ende).
func TestApplyRefreshOffsetClamped(t *testing.T) {
	p := b93Panel(b93Numbered(30)...)
	p.cursor, p.offset = 25, 20
	p.applyRefresh(b93Numbered(3), 10)
	if p.offset != 0 || p.cursor != 2 {
		t.Errorf("cursor/offset = %d/%d, erwartet 2/0", p.cursor, p.offset)
	}
	// Liste etwas länger als das Fenster: Versatz höchstens len-rows
	p = b93Panel(b93Numbered(30)...)
	p.cursor, p.offset = 29, 25
	p.applyRefresh(b93Numbered(12), 10)
	if p.offset > 2 || p.cursor != 11 {
		t.Errorf("cursor/offset = %d/%d, erwartet 11/<=2", p.cursor, p.offset)
	}
}

// TestApplyRefreshCursorOnParent - der Cursor auf ".." bleibt dort (Versatz
// 0), auch wenn sich die Liste ändert.
func TestApplyRefreshCursorOnParent(t *testing.T) {
	p := b93Panel(append([]fmEntry{b93Up()}, b93Numbered(10)...)...)
	p.cursor, p.offset = 0, 0
	list := append([]fmEntry{b93Up(), b93Dir("neu")}, b93Numbered(12)...)
	p.applyRefresh(list, 5)
	if p.cursor != 0 || p.offset != 0 || !p.entries[0].parent {
		t.Errorf("cursor/offset = %d/%d", p.cursor, p.offset)
	}
}

// TestApplyRefreshUnchanged - eine unveränderte Liste lässt Cursor, Versatz
// und Markierungen genau gleich.
func TestApplyRefreshUnchanged(t *testing.T) {
	list := append([]fmEntry{b93Up(), b93Dir("d")}, b93Numbered(30)...)
	p := b93Panel(list...)
	p.cursor, p.offset = 14, 9
	p.entries[3].marked, p.entries[20].marked = true, true
	before := strings.Join(markedNames(*p), ",")
	p.applyRefresh(list, 8)
	if p.cursor != 14 || p.offset != 9 {
		t.Errorf("cursor/offset = %d/%d, erwartet 14/9", p.cursor, p.offset)
	}
	if got := strings.Join(markedNames(*p), ","); got != before || got == "" {
		t.Errorf("Markierungen %q, vorher %q", got, before)
	}
}

// TestApplyRefreshEmptyLists - leere Liste vorher/nachher und Fenstergröße
// 0 oder negativ: kein Absturz, Cursor 0, Versatz 0.
func TestApplyRefreshEmptyLists(t *testing.T) {
	p := &filePanel{}
	p.applyRefresh(nil, 5)
	if p.cursor != 0 || p.offset != 0 || len(p.entries) != 0 {
		t.Errorf("leer -> leer: %d/%d/%d", p.cursor, p.offset, len(p.entries))
	}
	p.applyRefresh(b93Numbered(4), 5)
	if p.cursor != 0 || len(p.entries) != 4 {
		t.Errorf("leer -> 4 Einträge: Cursor %d, %d Einträge", p.cursor, len(p.entries))
	}
	p.cursor = 3
	p.applyRefresh(nil, 5)
	if p.cursor != 0 || p.offset != 0 || len(p.entries) != 0 {
		t.Errorf("4 -> leer: %d/%d/%d", p.cursor, p.offset, len(p.entries))
	}
	for _, rows := range []int{0, -3} {
		p = b93Panel(b93Numbered(10)...)
		p.cursor = 5
		p.applyRefresh(b93Numbered(10), rows)
		if got := b93CursorName(p); got != "f05" {
			t.Errorf("rows=%d: Cursor auf %q, erwartet f05", rows, got)
		}
	}
}

// TestApplyRefreshMarksFollowNameAndKind - Markierungen laufen über Name +
// Art: bleibt der Eintrag, bleibt die Markierung; fällt er weg, zählt er nicht
// mehr; wird aus der Datei "x" ein Verzeichnis "x" (oder ein Symlink), ist es
// ein anderer Eintrag und die Markierung ist weg (SICHERHEIT: F8 darf nicht
// ein neues Verzeichnis treffen, das der Nutzer nie markiert hat).
func TestApplyRefreshMarksFollowNameAndKind(t *testing.T) {
	p := b93Panel(b93Up(), b93File("keep"), b93File("gone"), b93File("x"), b93File("y"), b93Dir("dd"))
	for i := range p.entries {
		if !p.entries[i].parent {
			p.entries[i].marked = true
		}
	}
	list := []fmEntry{b93Up(), b93Dir("dd"), b93Dir("x"), b93File("keep"), b93Link("y", false), b93File("neu")}
	sortFMEntries(list)
	p.applyRefresh(list, 10)
	if got := strings.Join(markedNames(*p), ","); got != "dd,keep" {
		t.Errorf("markiert = %s, erwartet dd,keep (x: Datei->Verzeichnis, y: Datei->Symlink, gone: weg)", got)
	}
	if n, _ := p.markedSummary(); n != 2 {
		t.Errorf("markedSummary zählt %d, erwartet 2", n)
	}
}

// TestApplyRefreshAppliesFilter - applyRefresh wendet den Filter an: all
// hält alles, entries nur das Sichtbare; Markierungen ausgeblendeter
// Einträge sind weg.
func TestApplyRefreshAppliesFilter(t *testing.T) {
	p := b93Panel(b93Up(), b93File("a.jpg"), b93File("b.txt"))
	p.filter, _ = compileFMPattern("*.jpg")
	p.filterText = "*.jpg"
	p.entries[1].marked = true
	list := []fmEntry{b93Up(), b93File("a.jpg"), b93File("b.txt"), b93File("c.jpg"), b93File("d.txt")}
	p.applyRefresh(list, 10)
	if got := strings.Join(b93Names(p.entries), ","); got != "..,a.jpg,c.jpg" {
		t.Errorf("sichtbar = %s", got)
	}
	if len(p.all) != 5 {
		t.Errorf("all hat %d Einträge, erwartet 5", len(p.all))
	}
	if got := strings.Join(markedNames(*p), ","); got != "a.jpg" {
		t.Errorf("markiert = %s", got)
	}
}

// TestApplyRefreshRandomized - Eigenschaftstest über viele zufällige Listen
// (feste Folge, kein Zufall zur Laufzeit): Nach applyRefresh liegt der Cursor
// im Bereich, der Versatz in [0, max(len-rows,0)], der Cursor ist sichtbar,
// und steht der Name noch in der Liste, bleibt der Cursor darauf.
func TestApplyRefreshRandomized(t *testing.T) {
	state := uint32(12345)
	next := func(n int) int {
		state = state*1664525 + 1013904223
		return int(state>>8) % n
	}
	for round := 0; round < 400; round++ {
		oldN, newN, rows := next(40), next(40), 1+next(12)
		var oldList, newList []fmEntry
		for i := 0; i < oldN; i++ {
			oldList = append(oldList, b93File(fmt.Sprintf("n%03d", i*2)))
		}
		for i := 0; i < newN; i++ {
			newList = append(newList, b93File(fmt.Sprintf("n%03d", i*3)))
		}
		p := &filePanel{}
		p.applyRefresh(oldList, rows)
		if oldN > 0 {
			p.cursor = next(oldN)
			p.offset = min(next(oldN), max(oldN-rows, 0))
			p.offset = scrollOffset(oldN, p.cursor, p.offset, rows)
		}
		name := b93CursorName(p)
		p.applyRefresh(newList, rows)
		if newN == 0 {
			if p.cursor != 0 || p.offset != 0 {
				t.Fatalf("Runde %d: leer, aber %d/%d", round, p.cursor, p.offset)
			}
			continue
		}
		if p.cursor < 0 || p.cursor >= newN || p.offset < 0 || p.offset > max(newN-rows, 0) {
			t.Fatalf("Runde %d: cursor %d, offset %d bei %d Einträgen, rows %d", round, p.cursor, p.offset, newN, rows)
		}
		if p.cursor < p.offset || p.cursor >= p.offset+rows {
			t.Fatalf("Runde %d: Cursor %d außerhalb des Fensters ab %d (%d Zeilen)", round, p.cursor, p.offset, rows)
		}
		idx := sort.Search(newN, func(i int) bool { return newList[i].name >= name })
		if name != "" && idx < newN && newList[idx].name == name && b93CursorName(p) != name {
			t.Fatalf("Runde %d: %q ist noch da, Cursor auf %q", round, name, b93CursorName(p))
		}
	}
}

// TestApplyListingFocusRespectsFilter - Fund des Sicherheits-Audits
// 2026-12-02 (behoben in Build 93): applyListing suchte den Fokus-Namen in
// der UNGEFILTERTEN Liste und setzte den Index in die gefilterte. Filter
// *.jpg auf [.., d/, a.txt, b.jpg]: sichtbar sind [.., d, b.jpg]; b.jpg hat
// dort Index 2, in der vollen Liste Index 3 (der Cursor stand dann hinter dem
// Ende und fiel auf ".." zurück). Erwartet: Cursor auf b.jpg.
func TestApplyListingFocusRespectsFilter(t *testing.T) {
	p := &filePanel{path: "/x"}
	p.filter, _ = compileFMPattern("*.jpg")
	p.filterText = "*.jpg"
	list := []fmEntry{b93Up(), b93Dir("d"), b93File("a.txt"), b93File("b.jpg")}
	p.applyListing("/x", list, "b.jpg")
	if got := strings.Join(b93Names(p.entries), ","); got != "..,d,b.jpg" {
		t.Fatalf("sichtbar = %s", got)
	}
	if got := b93CursorName(p); got != "b.jpg" {
		t.Errorf("Cursor auf %q (Index %d), erwartet b.jpg (Index 2)", got, p.cursor)
	}
}

// TestApplyListingFocusHiddenCountsAsMissing - Ein ausgeblendeter Fokus-Name
// (Datei, die der Filter versteckt) zählt als nicht vorhanden: Cursor bleibt
// im gültigen Bereich (Anfang), kein Index außerhalb der sichtbaren Liste.
func TestApplyListingFocusHiddenCountsAsMissing(t *testing.T) {
	p := &filePanel{path: "/x"}
	p.filter, _ = compileFMPattern("*.jpg")
	list := []fmEntry{b93Up(), b93File("a.txt"), b93File("b.jpg")}
	p.applyListing("/x", list, "a.txt")
	if p.cursor < 0 || p.cursor >= len(p.entries) {
		t.Errorf("Cursor %d außerhalb der sichtbaren Liste (%d Einträge)", p.cursor, len(p.entries))
	}
}
