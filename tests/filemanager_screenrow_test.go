// Paket main - Tests: Bildschirmzeile des Cursors beim Neuladen (Build 93, Teil 6)
//
// Nutzerwunsch 2026-11-30: Der Cursor soll "noch in der selben höhe" liegen.
// Das gilt nicht nur für Strg+R und das automatische Neueinlesen, sondern für
// jedes Neuladen DESSELBEN Verzeichnisses mit Fokus-Name (handleFMDirLoaded
// mit msg.path == panel.path): F4 speichern, F5, F6, F7, F8, Neuverbinden.
// Fachlogik: filePanel.screenRow / keepScreenRow (filemanager_filter.go).
// Geprüft wird:
//   - screenRow und keepScreenRow als reine Funktionen (Klemmung, Randfälle)
//   - Neuladen nach F5, F6, F8, F4 (closeFMEditor) und F7 mit Fokus-Name
//   - fehlender Fokus mit Ersatzposition
//   - neues Verzeichnis weit oben und weiter unten
//   - Liste kürzer als der Versatz, Fenster kleiner geworden
//   - Verzeichniswechsel (Enter, "..") bleibt wie bisher
//   - Neuladen nach Passwort-Neuverbinden
//
// @author Kurt Ingwer
// @date   2026-12-02 19:40
package main

import (
	"fmt"
	"strings"
	"testing"
)

// b93RowHeight - Terminalhöhe, bei der ein Fenster genau 10 Eintragszeilen hat
// (Höhe - 2 Zeilen Bildschirmrahmen - 5 Zeilen Fensterrahmen).
const b93RowHeight = 17

// b93RowTree legt in /home/a die Dateien f00 bis f39 an (dazu "..": 41
// Einträge); prefix "f" bzw. "g" trennt die Namen links und rechts.
func b93RowTree(root, prefix string, files int) *b93AutoFS {
	fsys := newMemFS(root)
	for i := 0; i < files; i++ {
		fsys.addFile(fmt.Sprintf("%s/%s%02d", root, prefix, i), "x", 0o644, copyTestTime)
	}
	return &b93AutoFS{memFS: fsys}
}

// b93RowModel öffnet den Datei-Manager mit 40 Dateien links (f00..f39) und
// 40 Dateien rechts (g00..g39), Terminalhöhe 17 (10 Zeilen). In beiden
// Fenstern steht der Cursor auf Eintrag 25 (f24 bzw. g24) mit Versatz 20, also
// in Bildschirmzeile 5.
func b93RowModel(t *testing.T) (AppModel, *b93AutoFS, *b93AutoFS) {
	t.Helper()
	left, right := b93RowTree("/home/a", "f", 40), b93RowTree("/srv/b", "g", 40)
	m := b93OpenConn(t, &b93Connector{left: left, right: right})
	m.termHeight = b93RowHeight
	b93RowPlace(t, &m, 0, "f24")
	b93RowPlace(t, &m, 1, "g24")
	return m, left, right
}

// b93RowPlace stellt den Cursor eines Fensters auf name, Versatz 20, und
// prüft Zeile 5 von 10.
func b93RowPlace(t *testing.T, m *AppModel, side int, name string) {
	t.Helper()
	rows := m.fmVisibleRows()
	if rows != 10 {
		t.Fatalf("fmVisibleRows = %d, erwartet 10", rows)
	}
	p := &m.fm.panels[side]
	if row := b93CursorOn(t, p, name, 20, rows); row != 5 || p.cursor != 25 || p.offset != 20 {
		t.Fatalf("Ausgangslage: Cursor %d, Versatz %d, Zeile %d", p.cursor, p.offset, row)
	}
}

// b93AssertRow prüft: Name unter dem Cursor, Bildschirmzeile (row < 0 = nicht
// prüfen), Versatz in [0, len-rows] und Cursor sichtbar.
func b93AssertRow(t *testing.T, label string, m AppModel, side int, name string, row int) {
	t.Helper()
	p := &m.fm.panels[side]
	rows := m.fmVisibleRows()
	if got := b93CursorName(p); got != name {
		t.Errorf("%s: Cursor auf %q, erwartet %q", label, got, name)
	}
	if p.offset < 0 || p.offset > max(len(p.entries)-rows, 0) {
		t.Errorf("%s: Versatz %d bei %d Einträgen, %d Zeilen", label, p.offset, len(p.entries), rows)
	}
	if p.cursor < p.offset || p.cursor >= p.offset+rows {
		t.Errorf("%s: Cursor %d nicht sichtbar (Versatz %d, %d Zeilen)", label, p.cursor, p.offset, rows)
	}
	if row >= 0 && p.cursor-p.offset != row {
		t.Errorf("%s: Bildschirmzeile %d, erwartet %d (Cursor %d, Versatz %d)", label, p.cursor-p.offset, row, p.cursor, p.offset)
	}
}

// --- reine Funktionen ---

// TestScreenRow - screenRow liefert cursor minus angezeigtem Versatz, begrenzt
// auf [0, rows-1]; ein veralteter Versatz (Cursor außerhalb des Fensters, kleineres
// Fenster) zählt nicht; Randfälle: leere Liste, rows 0 oder negativ.
func TestScreenRow(t *testing.T) {
	p := b93Panel(b93Numbered(40)...)
	cases := []struct {
		label                string
		cursor, offset, rows int
		want                 int
	}{
		{"mittendrin", 25, 20, 10, 5},
		{"oben", 3, 0, 10, 3},
		{"letzte Zeile", 29, 20, 10, 9},
		{"Versatz zu klein (Cursor unter dem Fenster)", 35, 20, 10, 9},
		{"Versatz zu groß (Cursor über dem Fenster)", 5, 20, 10, 0},
		{"Fenster kleiner geworden", 25, 20, 3, 2},
		{"ein Zeile Fenster", 25, 20, 1, 0},
		{"rows 0 gilt als 1", 25, 20, 0, 0},
		{"rows negativ gilt als 1", 25, 20, -4, 0},
		{"Liste passt ganz ins Fenster", 5, 7, 100, 5},
	}
	for _, c := range cases {
		p.cursor, p.offset = c.cursor, c.offset
		if got := p.screenRow(c.rows); got != c.want {
			t.Errorf("%s: screenRow = %d, erwartet %d", c.label, got, c.want)
		}
	}
	empty := &filePanel{}
	if got := empty.screenRow(10); got != 0 {
		t.Errorf("leere Liste: %d, erwartet 0", got)
	}
}

// TestKeepScreenRow - keepScreenRow setzt den Versatz so, dass der Cursor in
// der gewünschten Zeile steht, soweit das mit Versatz in [0, len-rows] geht;
// eine gemerkte Zeile ab rows wird auf rows-1 begrenzt (Fenster ist kleiner
// geworden); der Cursor bleibt immer sichtbar.
func TestKeepScreenRow(t *testing.T) {
	cases := []struct {
		label                     string
		length, cursor, row, rows int
		wantOffset                int
	}{
		{"Zeile 5 mittendrin", 41, 25, 5, 10, 20},
		{"Zeile 0", 41, 25, 0, 10, 25},
		{"nahe am Anfang: Zeile geht nicht", 41, 2, 5, 10, 0},
		{"am Ende: Versatz stößt an len-rows", 41, 40, 5, 10, 31},
		{"Liste kürzer als das Fenster", 6, 4, 3, 10, 0},
		{"gemerkte Zeile 9 bei Fenster mit 5 Zeilen", 41, 30, 9, 5, 26},
		{"gemerkte Zeile 5 bei Fenster mit 5 Zeilen", 41, 30, 5, 5, 26},
		{"negative Zeile", 41, 25, -3, 10, 25},
		{"rows 0", 41, 25, 5, 0, 25},
		{"leere Liste", 0, 0, 5, 10, 0},
	}
	for _, c := range cases {
		p := b93Panel(b93Numbered(c.length)...)
		p.cursor, p.offset = c.cursor, 0
		p.keepScreenRow(c.row, c.rows)
		if p.offset != c.wantOffset {
			t.Errorf("%s: Versatz %d, erwartet %d", c.label, p.offset, c.wantOffset)
		}
		rows := max(c.rows, 1)
		if c.length > 0 && (p.cursor < p.offset || p.cursor >= p.offset+rows) {
			t.Errorf("%s: Cursor %d nicht sichtbar (Versatz %d, %d Zeilen)", c.label, p.cursor, p.offset, rows)
		}
	}
}

// --- Neuladen mit Fokus ---

// b93Reload stellt ein fmDirLoadedMsg desselben Pfads mit Fokus zu (die
// Liste kommt frisch aus dem Dateisystem).
func b93Reload(t *testing.T, m AppModel, side int, fsys remoteFS, focus string, fallback int) AppModel {
	t.Helper()
	p := m.fm.panels[side]
	entries, err := readPanelDir(fsys, p.path)
	if err != nil {
		t.Fatal(err)
	}
	m, _ = b93Send(t, m, fmDirLoadedMsg{session: m.fm.session, side: side, path: p.path, entries: entries, focus: focus, fallback: fallback})
	return m
}

// TestReloadKeepsScreenRow - (1) fmDirLoadedMsg desselben Pfads mit
// Fokus = Cursorname: Zeile 5 bleibt, auch wenn davor Einträge dazukommen oder
// wegfallen.
func TestReloadKeepsScreenRow(t *testing.T) {
	m, left, _ := b93RowModel(t)
	m = b93Reload(t, m, 0, left, "f24", 25)
	b93AssertRow(t, "unverändert", m, 0, "f24", 5)
	b93Add(left.memFS, "a1")
	b93Add(left.memFS, "a2")
	m = b93Reload(t, m, 0, left, "f24", 25)
	b93AssertRow(t, "2 davor dazu", m, 0, "f24", 5)
	b93Del(left.memFS, "a1")
	b93Del(left.memFS, "a2")
	b93Del(left.memFS, "f00")
	b93Del(left.memFS, "f01")
	b93Del(left.memFS, "f02")
	m = b93Reload(t, m, 0, left, "f24", 25)
	b93AssertRow(t, "3 davor weg", m, 0, "f24", 5)
	// Das andere Fenster bleibt unberührt
	b93AssertRow(t, "rechts", m, 1, "g24", 5)
}

// TestReloadAfterCopyKeepsScreenRow - F5: Das Zielfenster wird neu gelesen; die
// kopierte Datei sortiert VOR den Cursor (f10 vor g00): Cursor bleibt auf g24
// und in Zeile 5.
func TestReloadAfterCopyKeepsScreenRow(t *testing.T) {
	m, _, right := b93RowModel(t)
	m.fm.active = 0
	m = cursorTo(t, m, "f10")
	m = pressRun(t, m, "f5")
	if m.fm.dialog != fmDialogCopyConfirm {
		t.Fatalf("Dialog = %v", m.fm.dialog)
	}
	m = pressRun(t, m, "enter")
	if right.node("/srv/b/f10") == nil {
		t.Fatal("f10 nicht kopiert")
	}
	if got := entryNames(m.fm.panels[1]); len(got) != 42 || got[1] != "f10" {
		t.Fatalf("Zielfenster nicht neu gelesen: %v", got[:min(len(got), 4)])
	}
	b93AssertRow(t, "F5 Ziel", m, 1, "g24", 5)
}

// TestReloadAfterMoveKeepsScreenRow - F6: Ziel UND Quelle werden neu gelesen.
// Das Ziel hält Name und Zeile; in der Quelle fehlt der Fokus (verschoben): die
// Ersatzposition bleibt auf demselben Index, die Zeile bleibt.
func TestReloadAfterMoveKeepsScreenRow(t *testing.T) {
	m, left, right := b93RowModel(t)
	m.fm.active = 0
	b93RowPlace(t, &m, 0, "f24")
	m = cursorTo(t, m, "f24")
	m = pressRun(t, m, "f6")
	if m.fm.dialog != fmDialogCopyConfirm {
		t.Fatalf("Dialog = %v", m.fm.dialog)
	}
	m = pressRun(t, m, "enter")
	if right.node("/srv/b/f24") == nil || left.node("/home/a/f24") != nil {
		t.Fatal("f24 nicht verschoben")
	}
	b93AssertRow(t, "F6 Ziel", m, 1, "g24", 5)
	b93AssertRow(t, "F6 Quelle (Ersatzposition)", m, 0, "f25", 5)
}

// TestReloadAfterDeleteKeepsScreenRow - F8: Eine markierte Datei VOR dem
// Cursor wird gelöscht; der Cursor bleibt auf seiner Datei (Index sinkt um 1)
// und in Zeile 5.
func TestReloadAfterDeleteKeepsScreenRow(t *testing.T) {
	m, left, _ := b93RowModel(t)
	m.fm.active = 0
	m.fm.panels[0].entries[1].marked = true // f00
	if m.fm.panels[0].entries[1].name != "f00" {
		t.Fatal("Ausgangslage")
	}
	m = pressRun(t, m, "f8")
	if m.fm.dialog != fmDialogDeleteConfirm {
		t.Fatalf("Dialog = %v", m.fm.dialog)
	}
	m = pressRun(t, m, "j")
	if left.node("/home/a/f00") != nil {
		t.Fatal("f00 nicht gelöscht")
	}
	b93AssertRow(t, "F8", m, 0, "f24", 5)
	if m.fm.panels[0].cursor != 24 || m.fm.panels[0].offset != 19 {
		t.Errorf("Cursor %d, Versatz %d, erwartet 24/19", m.fm.panels[0].cursor, m.fm.panels[0].offset)
	}
}

// TestReloadAfterEditorSaveKeepsScreenRow - F4: Nach dem Speichern liest
// closeFMEditor das Fenster neu; zwischenzeitlich sind Dateien vor dem Cursor
// dazugekommen: Cursor bleibt auf seiner Datei, Zeile 5.
func TestReloadAfterEditorSaveKeepsScreenRow(t *testing.T) {
	m, left, _ := b93RowModel(t)
	m.fm.active = 0
	b93Add(left.memFS, "a1")
	b93Add(left.memFS, "a2")
	m.fm.editing = true
	m.fm.edit.savedOnce = true
	updated, cmd := m.closeFMEditor()
	m = updated.(AppModel)
	if m.fm.editing || cmd == nil {
		t.Fatalf("Editor %v, Kommando %v", m.fm.editing, cmd != nil)
	}
	m = runCmd(t, m, cmd)
	if len(m.fm.panels[0].entries) != 43 {
		t.Fatalf("Fenster nicht neu gelesen: %d Einträge", len(m.fm.panels[0].entries))
	}
	b93AssertRow(t, "F4 speichern", m, 0, "f24", 5)
	// Ohne Speichern: kein Neuladen
	m.fm.editing, m.fm.edit.savedOnce = true, false
	if _, cmd := m.closeFMEditor(); cmd != nil {
		t.Error("Editor ohne Speichern liest neu")
	}
}

// TestReloadMissingFocusKeepsRowWherePossible - (2) Der Fokus fehlt (Datei
// verschwunden): die Ersatzposition gilt, die Zeile bleibt soweit möglich; ist
// die Ersatzposition hinter dem Ende, geht der Cursor auf den letzten Eintrag
// und bleibt sichtbar.
func TestReloadMissingFocusKeepsRowWherePossible(t *testing.T) {
	m, left, _ := b93RowModel(t)
	b93Del(left.memFS, "f24")
	m = b93Reload(t, m, 0, left, "f24", 25)
	b93AssertRow(t, "Fokus fehlt", m, 0, "f25", 5)
	// Ersatzposition ganz oben: Zeile 5 geht nicht, Cursor sichtbar
	b93RowPlace(t, &m, 0, "f25")
	m = b93Reload(t, m, 0, left, "f24", 2)
	b93AssertRow(t, "Ersatz oben", m, 0, "f01", -1)
	// Ersatzposition weit hinter dem Ende
	b93RowPlace(t, &m, 0, "f25")
	m = b93Reload(t, m, 0, left, "weg", 500)
	b93AssertRow(t, "Ersatz hinter dem Ende", m, 0, "f39", -1)
	if p := m.fm.panels[0]; p.cursor != len(p.entries)-1 {
		t.Errorf("Cursor %d, erwartet letzter Eintrag %d", p.cursor, len(p.entries)-1)
	}
	// Negative Ersatzposition: kein Absturz, Cursor am Anfang
	b93RowPlace(t, &m, 0, "f25")
	m = b93Reload(t, m, 0, left, "weg", -7)
	b93AssertRow(t, "negativer Ersatz", m, 0, "..", -1)
}

// TestMkdirFarAboveMovesCursor - (3) F7 legt ein Verzeichnis weit oben an
// (Verzeichnisse sortieren vor Dateien): der Cursor geht auf das neue
// Verzeichnis, der Versatz bleibt in [0, len-rows] und der Cursor sichtbar
// (Zeile 5 geht hier nicht).
func TestMkdirFarAboveMovesCursor(t *testing.T) {
	m, left, _ := b93RowModel(t)
	m.fm.active = 0
	m = press(t, m, "f7")
	if m.fm.dialog != fmDialogMkdir {
		t.Fatalf("Dialog = %v", m.fm.dialog)
	}
	m = typeText(t, m, "a-neu")
	m = pressRun(t, m, "enter")
	if left.node("/home/a/a-neu") == nil {
		t.Fatal("Verzeichnis nicht angelegt")
	}
	b93AssertRow(t, "F7 oben", m, 0, "a-neu", 1)
	if p := m.fm.panels[0]; p.offset != 0 {
		t.Errorf("Versatz %d, erwartet 0", p.offset)
	}
}

// b93DirModel öffnet links 20 Verzeichnisse d00..d19 und 20 Dateien
// f00..f19 (41 Einträge mit ".."), Terminalhöhe 17.
func b93DirModel(t *testing.T) (AppModel, *b93AutoFS) {
	t.Helper()
	left := &b93AutoFS{memFS: newMemFS("/home/a")}
	for i := 0; i < 20; i++ {
		b93AddDir(left.memFS, fmt.Sprintf("d%02d", i))
		b93Add(left.memFS, fmt.Sprintf("f%02d", i))
	}
	m := b93OpenConn(t, &b93Connector{left: left, right: &b93AutoFS{memFS: newMemFS("/srv/b")}})
	m.termHeight = b93RowHeight
	return m, left
}

// TestMkdirBelowKeepsScreenRow - (4) Das neue Verzeichnis sortiert WEITER UNTEN
// als der bisherige Cursor: der Cursor geht darauf und steht in derselben
// Bildschirmzeile wie vorher.
func TestMkdirBelowKeepsScreenRow(t *testing.T) {
	m, left := b93DirModel(t)
	m.fm.active = 0
	rows := m.fmVisibleRows()
	row := b93CursorOn(t, &m.fm.panels[0], "d05", 2, rows)
	if row != 4 {
		t.Fatalf("Ausgangszeile %d, erwartet 4", row)
	}
	m = press(t, m, "f7")
	m = typeText(t, m, "d10a")
	m = pressRun(t, m, "enter")
	if left.node("/home/a/d10a") == nil {
		t.Fatal("Verzeichnis nicht angelegt")
	}
	b93AssertRow(t, "F7 unten", m, 0, "d10a", 4)
	if m.fm.panels[0].cursor != 12 || m.fm.panels[0].offset != 8 {
		t.Errorf("Cursor %d, Versatz %d, erwartet 12/8", m.fm.panels[0].cursor, m.fm.panels[0].offset)
	}
}

// TestReloadShorterListClampsOffset - (5) Die Liste wird kürzer, der Versatz
// stieße an len-rows: er wird begrenzt, der Cursor bleibt sichtbar und auf
// seinem Namen.
func TestReloadShorterListClampsOffset(t *testing.T) {
	m, left, _ := b93RowModel(t)
	for i := 12; i < 40; i++ {
		b93Del(left.memFS, fmt.Sprintf("f%02d", i))
	}
	// 12 Dateien + ".." = 13 Einträge, 10 Zeilen: Versatz höchstens 3
	m = b93Reload(t, m, 0, left, "f10", 11)
	b93AssertRow(t, "kürzere Liste", m, 0, "f10", -1)
	p := m.fm.panels[0]
	if len(p.entries) != 13 || p.offset != 3 {
		t.Errorf("%d Einträge, Versatz %d, erwartet 13/3", len(p.entries), p.offset)
	}
	// Liste kürzer als das Fenster: Versatz 0
	for i := 5; i < 12; i++ {
		b93Del(left.memFS, fmt.Sprintf("f%02d", i))
	}
	m = b93Reload(t, m, 0, left, "f03", 4)
	b93AssertRow(t, "Liste passt ins Fenster", m, 0, "f03", 4)
	if m.fm.panels[0].offset != 0 {
		t.Errorf("Versatz %d, erwartet 0", m.fm.panels[0].offset)
	}
}

// TestNavigationKeepsOldBehaviour - (6) Verzeichniswechsel (Enter, "..")
// bleiben unverändert: Beim Betreten steht der Cursor oben (Versatz 0), beim
// Zurückgehen auf dem Verzeichnis, mit dem kleinsten Versatz, der den Cursor
// zeigt (die Zeile des früheren Fensters wird NICHT übernommen).
func TestNavigationKeepsOldBehaviour(t *testing.T) {
	m, left := b93DirModel(t)
	m.fm.active = 0
	left.addFile("/home/a/d15/inhalt.txt", "x", 0o644, copyTestTime)
	rows := m.fmVisibleRows()
	b93CursorOn(t, &m.fm.panels[0], "d15", 5, rows)
	m = pressRun(t, m, "enter")
	p := m.fm.panels[0]
	if p.path != "/home/a/d15" || p.cursor != 0 || p.offset != 0 {
		t.Fatalf("nach Enter: %q, Cursor %d, Versatz %d", p.path, p.cursor, p.offset)
	}
	m = pressRun(t, m, "enter") // ".."
	p = m.fm.panels[0]
	if p.path != "/home/a" || b93CursorName(&p) != "d15" {
		t.Fatalf("nach \"..\": %q, Cursor auf %q", p.path, b93CursorName(&p))
	}
	// Index von d15 ist 16; kleinster Versatz, der ihn zeigt: 16-10+1 = 7
	if p.cursor != 16 || p.offset != 7 {
		t.Errorf("Cursor %d, Versatz %d, erwartet 16/7 (wie bisher)", p.cursor, p.offset)
	}
	// Strg+R nach dem Zurückgehen: gleiche Zeile wie jetzt
	row := p.screenRow(rows)
	m = pressRun(t, m, "ctrl+r")
	b93AssertRow(t, "Strg+R", m, 0, "d15", row)
}

// TestScreenRowWindowShrunk - (7) Das Fenster ist kleiner geworden, der
// Versatz stammt noch vom großen: Die Zeile wird auf rows-1 begrenzt, der
// Cursor bleibt sichtbar; beim Neuladen auf kleinem Fenster stimmen Name und
// Sichtbarkeit.
func TestScreenRowWindowShrunk(t *testing.T) {
	m, left, _ := b93RowModel(t)
	m.termHeight = 10 // 3 Zeilen
	if rows := m.fmVisibleRows(); rows != 3 {
		t.Fatalf("fmVisibleRows = %d, erwartet 3", rows)
	}
	p := &m.fm.panels[0]
	if row := p.screenRow(3); row != 2 {
		t.Errorf("screenRow = %d, erwartet 2 (rows-1)", row)
	}
	m = b93Reload(t, m, 0, left, "f24", 25)
	b93AssertRow(t, "kleines Fenster", m, 0, "f24", 2)
	// Und die Ansicht füllt den Bildschirm
	assertScreenSize(t, m)
}

// TestReloadAfterPasswordReconnectKeepsScreenRow - (8) Neuladen nach dem
// Passwort-Neuverbinden (derselbe Pfad): Name und Bildschirmzeile bleiben,
// auch wenn die neue Verbindung davor mehr Einträge zeigt.
func TestReloadAfterPasswordReconnectKeepsScreenRow(t *testing.T) {
	left, fresh := b93RowTree("/home/a", "f", 40), b93RowTree("/home/a", "f", 40)
	b93Add(fresh.memFS, "a1")
	b93Add(fresh.memFS, "a2")
	conn := &b93Connector{left: left, right: b93RowTree("/srv/b", "g", 40)}
	conn.reScript = func(password string) (remoteFS, error) {
		if password == "" {
			return nil, authFailure
		}
		return fresh, nil
	}
	m := b93OpenConn(t, conn)
	m.termHeight = b93RowHeight
	b93RowPlace(t, &m, 0, "f24")
	left.lost.Store(true)
	m = pressRun(t, m, "ctrl+r")
	if m.fm.dialog != fmDialogReconnect {
		t.Fatalf("Dialog = %v (Meldung %q)", m.fm.dialog, m.fm.message)
	}
	b93AssertRow(t, "vor dem Passwort", m, 0, "f24", 5)
	m = typeText(t, m, "geheim")
	m = pressRun(t, m, "enter")
	if m.fm.panels[0].fs != remoteFS(fresh) {
		t.Fatal("neue Verbindung nicht im Fenster")
	}
	if len(m.fm.panels[0].entries) != 43 {
		t.Fatalf("%d Einträge, erwartet 43", len(m.fm.panels[0].entries))
	}
	b93AssertRow(t, "nach dem Neuverbinden", m, 0, "f24", 5)
	if !strings.Contains(m.fm.message, m.fm.panels[0].conn.Name) {
		t.Errorf("Meldung = %q", m.fm.message)
	}
}
