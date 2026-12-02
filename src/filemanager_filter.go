// Paket main - Datei-Manager (MC-Modus): Muster für Listenfilter und
// Auswahl per Muster (Build 93)
//
// Nutzerwunsch 2026-11-30: "ein dateifilter für die auflistung wäre schön.
// auch einer für das auswählen." Beide nutzen dieselben Musterregeln:
//   - Shell-Muster mit "*", "?" und "[...]" (path.Match) auf den ROHEN
//     Namen (nie auf den bereinigten Anzeigenamen), ohne Beachtung der
//     Groß-/Kleinschreibung.
//   - Mehrere Muster mit ";" trennen ("*.jpg;*.png").
//   - Ein Muster ohne Joker ("*", "?", "[") sucht als Teilstring ("rechnung"
//     findet "2026-rechnung-03.pdf").
//   - Ein Muster mit "/" am Ende gilt nur für Verzeichnisse ("src/"), alle
//     anderen nur für Dateien (Nutzerentscheidung 2026-12-01, wie im mc).
//   - Ungültige Muster ("[a-") werden beim Übersetzen abgelehnt; der
//     Aufrufer zeigt eine Meldung und behält den alten Zustand.
//
// Listenfilter: Das Fenster hält alle Einträge (filePanel.all) und zeigt
// davon nur die sichtbaren (filePanel.entries). Verzeichnisse und ".."
// bleiben immer sichtbar. Weil alle Dateifunktionen (F3-F8, "*", Infozeile)
// nur filePanel.entries kennen, wirken sie nie auf Ausgeblendetes; eine
// Markierung geht beim Ausblenden verloren.
//
// Dazu gehört die Cursorregel beim Neueinlesen (Strg+R und automatisch,
// applyRefresh): Der Cursor bleibt auf demselben Namen und in derselben
// Bildschirmzeile; fehlt der Name, steht er auf dem Eintrag, der in der
// Sortierung danach käme, sonst auf dem letzten.
//
// @author Kurt Ingwer
// @date   2026-12-02 19:15
package main

import (
	"path"
	"strings"
)

// fmPatternMaxLength - Höchstlänge einer Mustereingabe (Zeichen)
const fmPatternMaxLength = 256

// fmPatternPart ist ein einzelnes Muster (ein Teil zwischen ";").
type fmPatternPart struct {
	// Muster in Kleinbuchstaben (ohne "/" am Ende)
	text string
	// Shell-Muster (enthält "*", "?" oder "[")? Sonst Teilstring
	glob bool
	// Nur für Verzeichnisse ("/" am Ende)
	dirOnly bool
}

// fmPattern ist eine übersetzte Mustereingabe (mehrere Teile, ODER-verknüpft).
type fmPattern struct {
	parts []fmPatternPart
}

// compileFMPattern übersetzt eine Mustereingabe. Leere Teile (";;",
// Leerzeichen) fallen weg; bleibt nichts übrig, ist das Ergebnis nil
// (kein Muster, z. B. Filter aufheben).
//
// @param input - Eingabe des Nutzers
// @return *fmPattern - Muster (nil = leer)
// @return error - path.ErrBadPattern bei ungültigem Shell-Muster
// @date   2026-12-01 20:20
func compileFMPattern(input string) (*fmPattern, error) {
	var parts []fmPatternPart
	for _, raw := range strings.Split(input, ";") {
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		part := fmPatternPart{}
		if strings.HasSuffix(text, "/") {
			// "src/" = nur Verzeichnisse; "/" allein = alle Verzeichnisse
			part.dirOnly = true
			text = strings.TrimRight(text, "/")
		}
		part.text = strings.ToLower(text)
		part.glob = strings.ContainsAny(part.text, "*?[")
		if part.glob {
			// path.Match prüft das ganze Muster, auch ohne Treffer
			if _, err := path.Match(part.text, ""); err != nil {
				return nil, err
			}
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return nil, nil
	}
	return &fmPattern{parts: parts}, nil
}

// matches prüft einen Namen gegen die Teile für Dateien (dir=false) bzw.
// für Verzeichnisse (dir=true).
//
// @param name - Rohname vom Dateisystem
// @param dir - true = nur Teile mit "/" am Ende, false = nur die anderen
// @return bool - true bei einem Treffer
// @date   2026-12-01 20:20
func (p *fmPattern) matches(name string, dir bool) bool {
	if p == nil {
		return false
	}
	lower := strings.ToLower(name)
	for _, part := range p.parts {
		if part.dirOnly != dir {
			continue
		}
		if !part.glob {
			if strings.Contains(lower, part.text) {
				return true
			}
			continue
		}
		// Fehler sind beim Übersetzen ausgeschlossen
		if ok, err := path.Match(part.text, lower); err == nil && ok {
			return true
		}
	}
	return false
}

// matchesEntry prüft einen Eintrag für die Auswahl per Muster: Dateien
// (auch Symlinks auf Dateien und defekte Symlinks) gegen die Dateiteile,
// Verzeichnisse (auch Symlinks auf Verzeichnisse) gegen die Teile mit "/".
// ".." passt nie.
//
// @param e - Eintrag
// @return bool - true bei einem Treffer
// @date   2026-12-01 20:20
func (p *fmPattern) matchesEntry(e fmEntry) bool {
	if e.parent {
		return false
	}
	return p.matches(e.name, e.dir)
}

// fmEntryKind ordnet einen Eintrag für die Markierung ein: Datei,
// Verzeichnis oder Symlink. Wird aus der Datei "x" ein Verzeichnis "x",
// ist es ein anderer Eintrag und verliert seine Markierung.
type fmEntryKind int

const (
	fmKindFile fmEntryKind = iota
	fmKindDir
	fmKindSymlink
)

// fmEntryKey identifiziert einen Eintrag über Neueinlesen hinweg.
type fmEntryKey struct {
	name string
	kind fmEntryKind
}

// entryKey liefert den Schlüssel eines Eintrags (Name + Art).
//
// @param e - Eintrag
// @return fmEntryKey - Schlüssel
// @date   2026-12-01 20:20
func entryKey(e fmEntry) fmEntryKey {
	kind := fmKindFile
	switch {
	case e.symlink:
		kind = fmKindSymlink
	case e.dir:
		kind = fmKindDir
	}
	return fmEntryKey{name: e.name, kind: kind}
}

// visibleOf liefert die sichtbaren Einträge einer Liste: ohne Filter alle,
// mit Filter ".." und alle Verzeichnisse sowie die passenden Dateien. Das
// Ergebnis ist eine neue Liste ohne Markierungen (die Quelle bleibt
// unverändert).
//
// @param all - alle Einträge (sortiert)
// @return []fmEntry - sichtbare Einträge (sortiert)
// @date   2026-12-01 20:20
func (p *filePanel) visibleOf(all []fmEntry) []fmEntry {
	out := make([]fmEntry, 0, len(all))
	for _, e := range all {
		e.marked = false
		if p.filter == nil || e.parent || e.dir || p.filter.matches(e.name, false) {
			out = append(out, e)
		}
	}
	return out
}

// listing liefert alle Einträge des Verzeichnisses (ungefiltert). Fenster,
// die ohne applyListing befüllt wurden (Tests), haben kein all - dann gilt
// die sichtbare Liste.
//
// @return []fmEntry - alle Einträge
// @date   2026-12-01 20:20
func (p *filePanel) listing() []fmEntry {
	if p.all != nil {
		return p.all
	}
	return p.entries
}

// filterCounts liefert die Zahl der sichtbaren und aller Einträge (jeweils
// ohne "..") für die Anzeige "Filter: *.jpg (12/340)".
//
// @return int - sichtbare Einträge
// @return int - alle Einträge
// @date   2026-12-01 20:20
func (p *filePanel) filterCounts() (int, int) {
	count := func(list []fmEntry) int {
		n := 0
		for _, e := range list {
			if !e.parent {
				n++
			}
		}
		return n
	}
	return count(p.entries), count(p.listing())
}

// setFilter setzt (bzw. mit nil entfernt) den Listenfilter und baut die
// sichtbare Liste neu auf. Cursor und Markierungen folgen der Cursorregel
// (applyRefresh); ausgeblendete Einträge verlieren ihre Markierung.
//
// @param text - Eingabe (für die Anzeige, "" = kein Filter)
// @param pattern - übersetztes Muster (nil = kein Filter)
// @param rows - sichtbare Zeilen des Fensters
// @date   2026-12-01 20:20
func (p *filePanel) setFilter(text string, pattern *fmPattern, rows int) {
	if pattern == nil {
		text = ""
	}
	p.filterText = text
	p.filter = pattern
	p.applyRefresh(p.listing(), rows)
}

// markByPattern markiert (mark=true) bzw. entmarkiert die sichtbaren
// Einträge, die zum Muster passen ("+" bzw. "-" wie im mc). ".." passt
// nie; Ausgeblendetes ist nicht in der Liste und bleibt unberührt.
//
// @param pattern - Muster
// @param mark - true = markieren, false = Markierung aufheben
// @return int - Zahl der passenden Einträge (0 = keine Treffer)
// @date   2026-12-01 20:20
func (p *filePanel) markByPattern(pattern *fmPattern, mark bool) int {
	matched := 0
	for i := range p.entries {
		if pattern.matchesEntry(p.entries[i]) {
			p.entries[i].marked = mark
			matched++
		}
	}
	return matched
}

// fmEntryLess ist die Sortierreihenfolge des Datei-Managers (wie mc): ".."
// zuerst, dann Verzeichnisse, dann Dateien, jeweils alphabetisch ohne
// Groß-/Kleinschreibung, bei Gleichstand nach dem Rohnamen.
//
// @param a - erster Eintrag
// @param b - zweiter Eintrag
// @return bool - true, wenn a vor b steht
// @date   2026-12-01 20:20
func fmEntryLess(a, b fmEntry) bool {
	rank := func(e fmEntry) int {
		switch {
		case e.parent:
			return 0
		case e.dir:
			return 1
		}
		return 2
	}
	ra, rb := rank(a), rank(b)
	if ra != rb {
		return ra < rb
	}
	la, lb := strings.ToLower(a.name), strings.ToLower(b.name)
	if la != lb {
		return la < lb
	}
	return a.name < b.name
}

// refreshCursor sucht die neue Cursorposition nach dem Neueinlesen: den
// Eintrag mit demselben Namen (".." bleibt ".."), sonst den ersten, der in
// der Sortierung nach dem bisherigen käme, sonst den letzten.
//
// @param entries - neue sichtbare Einträge (sortiert)
// @param old - bisheriger Eintrag unter dem Cursor
// @return int - Position (0 bei leerer Liste)
// @date   2026-12-01 20:20
func refreshCursor(entries []fmEntry, old fmEntry) int {
	for i, e := range entries {
		if e.name == old.name && e.parent == old.parent {
			return i
		}
	}
	for i, e := range entries {
		if fmEntryLess(old, e) {
			return i
		}
	}
	return max(len(entries)-1, 0)
}

// applyRefresh übernimmt eine neu gelesene Liste DESSELBEN Verzeichnisses
// (Strg+R, automatisches Neueinlesen, Filterwechsel) nach der Cursorregel
// (Nutzerwunsch 2026-11-30):
//   - Der Name unter dem Cursor ist noch da: Cursor bleibt darauf, und
//     zwar in derselben Bildschirmzeile (cursor - offset).
//   - Er fehlt: der Eintrag, der in der Sortierung danach käme; gibt es
//     keinen, der letzte.
//   - Der Versatz bleibt in [0, len-rows]; die Bildschirmzeile hält nur,
//     wo das möglich ist.
//   - Markierungen bleiben über Name + Art (entryKey) erhalten;
//     weggefallene oder ausgeblendete Einträge zählen nicht mehr.
//
// Eine unveränderte Liste lässt Cursor, Versatz und Markierungen gleich.
//
// @param entries - alle Einträge (sortiert, ungefiltert)
// @param rows - sichtbare Zeilen des Fensters
// @date   2026-12-01 20:20
func (p *filePanel) applyRefresh(entries []fmEntry, rows int) {
	row := p.screenRow(rows)
	old, hasOld := p.current()
	marks := map[fmEntryKey]bool{}
	for _, e := range p.entries {
		if e.marked && !e.parent {
			marks[entryKey(e)] = true
		}
	}

	visible := p.visibleOf(entries)
	for i := range visible {
		if !visible[i].parent && marks[entryKey(visible[i])] {
			visible[i].marked = true
		}
	}
	p.all = entries
	p.entries = visible
	p.cursor = 0
	if hasOld {
		p.cursor = refreshCursor(visible, old)
	}
	p.keepScreenRow(row, rows)
}

// screenRow liefert die Bildschirmzeile des Cursors im Fenster (cursor
// minus angezeigtem Versatz, begrenzt auf [0, rows-1]).
//
// @param rows - sichtbare Zeilen des Fensters
// @return int - Zeile (0 = oberste Eintragszeile)
// @date   2026-12-02 19:15
func (p *filePanel) screenRow(rows int) int {
	rows = max(rows, 1)
	offset := scrollOffset(len(p.entries), p.cursor, p.offset, rows)
	return min(max(p.cursor-offset, 0), rows-1)
}

// keepScreenRow setzt den Versatz so, dass der Cursor möglichst in der
// Bildschirmzeile row steht (Nutzerwunsch "in der selben höhe"). Der
// Versatz bleibt in [0, len-rows]; wo das die Zeile verschiebt, hält sie
// eben nicht.
//
// @param row - gewünschte Bildschirmzeile (screenRow vor dem Neuladen)
// @param rows - sichtbare Zeilen des Fensters
// @date   2026-12-02 19:15
func (p *filePanel) keepScreenRow(row, rows int) {
	rows = max(rows, 1)
	p.offset = min(max(p.cursor-row, 0), max(len(p.entries)-rows, 0))
	p.offset = scrollOffset(len(p.entries), p.cursor, p.offset, rows)
}
