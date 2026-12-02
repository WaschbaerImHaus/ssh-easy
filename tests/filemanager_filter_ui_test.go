// Paket main - Tests: Listenfilter, Auswahl per Muster und unterste
// Rahmenzeile in der Oberfläche (Build 93, Teil 4)
//
// Nutzerwunsch 2026-11-30: "ein dateifilter für die auflistung wäre schön.
// auch einer für das auswählen." Geprüft über AppModel.Update und View:
//   - Filter: Menü Links/Rechts -> "Filter ...", Eingabefeld (q, j, k sind
//     normale Zeichen), Enter übernimmt, leer hebt auf, Esc bricht ab,
//     ungültiges Muster: Dialog bleibt offen, alter Filter bleibt
//   - Filter bleibt nach Verzeichniswechsel und Strg+R; wirkt je Fenster
//   - SICHERHEIT: Markierungen ausgeblendeter Einträge entfallen, "*", F5 und
//     F8 sehen nur Sichtbares (echtes Löschen/Kopieren gegen memFS)
//   - "+" / "-": nur Dateien, "/" am Ende nur Verzeichnisse, ".." nie,
//     "Keine passenden Einträge", Vorbelegung mit dem letzten Muster
//   - Rahmenzeile unten: "Filter: *.jpg (2/5)" links, freier Platz rechts,
//     genau fensterbreit (alle Farbmodi, kleine Terminals, CJK,
//     Einzelfenster), schmal -> Platz fällt weg und der Filter hat Vorrang,
//     Filtername wird bereinigt
//
// @author Kurt Ingwer
// @date   2026-12-02 13:12
package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// b93UIModel öffnet den Datei-Manager mit b93Tree() links und leerem Ziel
// rechts (memFS, damit Kopieren und Löschen echt laufen).
func b93UIModel(t *testing.T) (AppModel, *memFS, *memFS) {
	t.Helper()
	src, dst := b93Tree(), newMemFS("/srv/b")
	return openCopyManager(t, src, dst), src, dst
}

// b93SetFilter öffnet den Filterdialog von Hand, tippt das Muster und
// bestätigt (ohne Blink-Kommandos).
func b93SetFilter(t *testing.T, m AppModel, side int, pattern string) AppModel {
	t.Helper()
	updated, _ := m.fmOpenFilterDialog(side)
	m = updated.(AppModel)
	if m.fm.dialog != fmDialogFilter {
		t.Fatalf("Filterdialog nicht offen: %v", m.fm.dialog)
	}
	// Vorbelegung löschen
	for range m.fm.patternInput.Value() {
		m = b93Press(t, m, "backspace")
	}
	m = typeText(t, m, pattern)
	m = press(t, m, "enter")
	return m
}

// --- Filterdialog ---

// TestFilterMenuEntryOpensDialog - Menü Links und Menü Rechts haben den
// Eintrag "Filter ..." und öffnen den Dialog für das jeweilige Fenster.
func TestFilterMenuEntryOpensDialog(t *testing.T) {
	m, _, _ := b93UIModel(t)
	label := m.tr(txtFMMenuFilter)
	for _, menu := range []struct{ index, side int }{{0, 0}, {3, 1}} {
		found := false
		for _, item := range m.fmMenus()[menu.index].items {
			if m.tr(item.label) == label && item.action == fmActFilter {
				found = true
			}
		}
		if !found {
			t.Errorf("Menü %d ohne Eintrag %q", menu.index, label)
		}
	}
	d := menuChoose(t, m, 0, label)
	if d.fm.dialog != fmDialogFilter || d.fm.patternSide != 0 || d.fm.menuOpen {
		t.Errorf("links: Dialog %v, Seite %d, Menü offen %v", d.fm.dialog, d.fm.patternSide, d.fm.menuOpen)
	}
	d = menuChoose(t, m, 3, label)
	if d.fm.dialog != fmDialogFilter || d.fm.patternSide != 1 {
		t.Errorf("rechts: Dialog %v, Seite %d", d.fm.dialog, d.fm.patternSide)
	}
	text := stripANSI(d.View())
	if !strings.Contains(text, m.tr(txtFMFilterTitle)) {
		t.Errorf("Dialogtitel fehlt:\n%s", text)
	}
}

// TestFilterAppliesToChosenSideOnly - Der Filter des rechten Menüs gilt nur
// für das rechte Fenster, auch wenn links aktiv ist.
func TestFilterAppliesToChosenSideOnly(t *testing.T) {
	m, _, dst := b93UIModel(t)
	dst.addFile("/srv/b/x.jpg", "x", 0o644, copyTestTime)
	dst.addFile("/srv/b/y.txt", "x", 0o644, copyTestTime)
	m.fm.active = 1
	m = pressRun(t, m, "ctrl+r")
	m.fm.active = 0
	m = b93SetFilter(t, m, 1, "*.jpg")
	if m.fm.panels[1].filter == nil || m.fm.panels[0].filter != nil {
		t.Fatalf("Filter links %v, rechts %v", m.fm.panels[0].filter, m.fm.panels[1].filter)
	}
	if got := strings.Join(entryNames(m.fm.panels[1]), ","); got != "..,x.jpg" {
		t.Errorf("rechts sichtbar = %s", got)
	}
	if got := b93LeftNames(m); got != "..,projekt,a.jpg,b.txt,notiz.txt,zeta.txt" {
		t.Errorf("links verändert: %s", got)
	}
}

// TestFilterDialogKeys - Im Feld sind q, j, k, +, - und * normale Zeichen
// (q ist sonst überall Abbruch); Enter übernimmt; die Vorbelegung ist der
// aktuelle Filter; leere Eingabe + Enter hebt ihn auf; Esc bricht ab und
// lässt den alten Filter.
func TestFilterDialogKeys(t *testing.T) {
	m, _, _ := b93UIModel(t)
	updated, _ := m.fmOpenFilterDialog(0)
	m = updated.(AppModel)
	m = typeText(t, m, "q*jk+-.jpg")
	if m.state != ViewFileManager || m.fm.dialog != fmDialogFilter {
		t.Fatalf("q im Feld beendet etwas: state %v, Dialog %v", m.state, m.fm.dialog)
	}
	if got := m.fm.patternInput.Value(); got != "q*jk+-.jpg" {
		t.Errorf("Feld = %q", got)
	}
	m = b93Press(t, m, "esc")
	if m.fm.dialog != fmDialogNone || m.fm.panels[0].filter != nil {
		t.Errorf("Esc: Dialog %v, Filter %v", m.fm.dialog, m.fm.panels[0].filter)
	}
	// Filter setzen, wieder öffnen: vorbelegt
	m = b93SetFilter(t, m, 0, "*.jpg")
	if m.fm.panels[0].filterText != "*.jpg" || m.fm.dialog != fmDialogNone {
		t.Fatalf("Filter = %q, Dialog %v", m.fm.panels[0].filterText, m.fm.dialog)
	}
	updated, _ = m.fmOpenFilterDialog(0)
	m = updated.(AppModel)
	if got := m.fm.patternInput.Value(); got != "*.jpg" {
		t.Errorf("Vorbelegung = %q, erwartet *.jpg", got)
	}
	// Esc lässt den alten Filter
	m = typeText(t, m, "xyz")
	m = b93Press(t, m, "esc")
	if m.fm.panels[0].filterText != "*.jpg" {
		t.Errorf("Esc hat den Filter verändert: %q", m.fm.panels[0].filterText)
	}
	// Leere Eingabe hebt auf
	m = b93SetFilter(t, m, 0, "")
	if m.fm.panels[0].filter != nil || m.fm.panels[0].filterText != "" || len(m.fm.panels[0].entries) != 6 {
		t.Errorf("Filter nicht aufgehoben: %q, %d Einträge", m.fm.panels[0].filterText, len(m.fm.panels[0].entries))
	}
}

// TestFilterInvalidPatternKeepsDialogAndOldFilter - ungültiges Muster:
// Meldung "Ungültiges Muster", der Dialog bleibt zum Korrigieren offen, der
// alte Filter bleibt unverändert; nach der Korrektur gilt der neue.
func TestFilterInvalidPatternKeepsDialogAndOldFilter(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93SetFilter(t, m, 0, "*.jpg")
	before := b93LeftNames(m)
	updated, _ := m.fmOpenFilterDialog(0)
	m = updated.(AppModel)
	m = typeText(t, m, "[")
	m = press(t, m, "enter")
	if m.fm.dialog != fmDialogFilter {
		t.Fatalf("Dialog nach ungültigem Muster: %v", m.fm.dialog)
	}
	if want := fmt.Sprintf(m.tr(txtFMBadPattern), "*.jpg["); m.fm.message != want {
		t.Errorf("Meldung = %q, erwartet %q", m.fm.message, want)
	}
	if m.fm.panels[0].filterText != "*.jpg" || b93LeftNames(m) != before {
		t.Errorf("alter Filter verändert: %q / %s", m.fm.panels[0].filterText, b93LeftNames(m))
	}
	if text := stripANSI(m.View()); !strings.Contains(text, "Ungültiges Muster") {
		t.Errorf("Meldung nicht sichtbar:\n%s", text)
	}
	// Korrigieren: Backspace entfernt "[", dann ";*.txt"
	m = b93Press(t, m, "backspace")
	m = typeText(t, m, ";*.txt")
	m = press(t, m, "enter")
	if m.fm.dialog != fmDialogNone || m.fm.message != "" {
		t.Errorf("nach Korrektur: Dialog %v, Meldung %q", m.fm.dialog, m.fm.message)
	}
	if got := b93LeftNames(m); got != "..,projekt,a.jpg,b.txt,notiz.txt,zeta.txt" {
		t.Errorf("*.jpg;*.txt: %s", got)
	}
}

// TestFilterInvalidPatternMessageSanitized - Angriff: Das ungültige Muster
// enthält Steuerzeichen; die Meldung darf keine rohen Escape-Folgen
// enthalten (Eingabe kann aus der Zwischenablage kommen).
func TestFilterInvalidPatternMessageSanitized(t *testing.T) {
	m, _, _ := b93UIModel(t)
	updated, _ := m.fmOpenFilterDialog(0)
	m = updated.(AppModel)
	m.fm.patternInput.SetValue("[\x1b[2J\x07\u202e")
	m = press(t, m, "enter")
	if strings.ContainsAny(m.fm.message, "\x1b\x07\u202e") {
		t.Errorf("Meldung mit Steuerzeichen: %q", m.fm.message)
	}
	if m.fm.dialog != fmDialogFilter {
		t.Errorf("Dialog = %v", m.fm.dialog)
	}
}

// TestFilterPatternLengthLimited - Randfall: Eine überlange Eingabe wird auf
// fmPatternMaxLength Zeichen begrenzt (kein unbegrenztes Muster).
func TestFilterPatternLengthLimited(t *testing.T) {
	m, _, _ := b93UIModel(t)
	updated, _ := m.fmOpenFilterDialog(0)
	m = updated.(AppModel)
	m = typeText(t, m, strings.Repeat("a", fmPatternMaxLength+40))
	if got := len([]rune(m.fm.patternInput.Value())); got != fmPatternMaxLength {
		t.Errorf("Länge = %d, erwartet %d", got, fmPatternMaxLength)
	}
}

// TestFilterWithoutPanel - Der Filterdialog öffnet sich nicht für ein
// nicht verbundenes Fenster (Einzelfenster-Modus, rechts) und nicht für eine
// ungültige Seite.
func TestFilterWithoutPanel(t *testing.T) {
	b93Fast(t)
	m := openSingleManagerWith(t, newConnectRecorder().connect)
	for _, side := range []int{1, -1, 5} {
		updated, cmd := m.fmOpenFilterDialog(side)
		d := updated.(AppModel)
		if d.fm.dialog != fmDialogNone || cmd != nil {
			t.Errorf("Seite %d: Dialog %v", side, d.fm.dialog)
		}
	}
}

// --- Filter im Gebrauch ---

// TestFilterSurvivesNavigation - Der Filter gilt bis zum Schließen des
// Datei-Managers, auch nach Verzeichniswechsel, "..", Strg+R und Tab; er
// wird nicht gespeichert (neuer Datei-Manager = kein Filter).
func TestFilterSurvivesNavigation(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93SetFilter(t, m, 0, "*.go")
	if got := b93LeftNames(m); got != "..,projekt" {
		t.Fatalf("sichtbar = %s", got)
	}
	m = cursorTo(t, m, "projekt")
	m = pressRun(t, m, "enter")
	if m.fm.panels[0].path != "/home/a/projekt" || m.fm.panels[0].filterText != "*.go" {
		t.Fatalf("Pfad %q, Filter %q", m.fm.panels[0].path, m.fm.panels[0].filterText)
	}
	if got := b93LeftNames(m); got != "..,main.go" {
		t.Errorf("projekt: %s", got)
	}
	m = pressRun(t, m, "ctrl+r")
	if got := b93LeftNames(m); got != "..,main.go" || m.fm.panels[0].filterText != "*.go" {
		t.Errorf("nach Strg+R: %s / %q", got, m.fm.panels[0].filterText)
	}
	m = cursorTo(t, m, "..")
	m = pressRun(t, m, "enter")
	if m.fm.panels[0].path != "/home/a" || b93LeftNames(m) != "..,projekt" || b93CursorName(&m.fm.panels[0]) != "projekt" {
		t.Errorf("zurück: %q %s, Cursor %q", m.fm.panels[0].path, b93LeftNames(m), b93CursorName(&m.fm.panels[0]))
	}
	m = pressRun(t, m, "tab")
	m = pressRun(t, m, "tab")
	if m.fm.panels[0].filterText != "*.go" {
		t.Error("Filter nach Tab verloren")
	}
	// Schließen und neu öffnen: kein Filter
	m = press(t, m, "f10")
	m, _, _ = openMenuAfterReopen(t, m)
	if m.fm.panels[0].filter != nil || m.fm.panels[0].filterText != "" {
		t.Errorf("Filter nach erneutem Öffnen: %q", m.fm.panels[0].filterText)
	}
}

// TestFilterSecurityMarksAndF8 - SICHERHEIT: alles markieren, dann Filter:
// Markierungen ausgeblendeter Dateien entfallen, und F8 löscht wirklich nur
// das Sichtbare. Die ausgeblendeten Dateien bleiben auf dem Server.
func TestFilterSecurityMarksAndF8(t *testing.T) {
	m, src, _ := b93UIModel(t)
	m = pressRun(t, m, "*")
	if n := len(markedNames(m.fm.panels[0])); n != 5 {
		t.Fatalf("%d markiert, erwartet 5", n)
	}
	m = b93SetFilter(t, m, 0, "*.jpg")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "projekt,a.jpg" {
		t.Fatalf("markiert nach Filter = %s", got)
	}
	m = pressRun(t, m, "f8")
	if m.fm.dialog != fmDialogDeleteConfirm || !strings.Contains(stripANSI(m.View()), "2 Einträge löschen?") {
		t.Fatalf("Löschdialog:\n%s", stripANSI(m.View()))
	}
	m = pressRun(t, m, "j")
	for _, gone := range []string{"/home/a/a.jpg", "/home/a/projekt"} {
		if src.node(gone) != nil {
			t.Errorf("%s nicht gelöscht", gone)
		}
	}
	for _, kept := range []string{"/home/a/b.txt", "/home/a/notiz.txt", "/home/a/zeta.txt"} {
		if src.node(kept) == nil {
			t.Errorf("%s gelöscht, obwohl vom Filter ausgeblendet", kept)
		}
	}
}

// TestFilterSecurityInvertAndCopy - "*" kehrt nur Sichtbares um, F5 kopiert
// nur Sichtbares; ohne Markierung kopiert F5 den Eintrag unter dem Cursor.
func TestFilterSecurityInvertAndCopy(t *testing.T) {
	m, _, dst := b93UIModel(t)
	m = b93SetFilter(t, m, 0, "*.jpg")
	m = pressRun(t, m, "*")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "projekt,a.jpg" {
		t.Fatalf("* unter Filter markiert %s", got)
	}
	m = pressRun(t, m, "f5")
	if !strings.Contains(stripANSI(m.View()), "2") {
		t.Error("Kopierdialog nennt nicht die 2 sichtbaren Einträge")
	}
	m = pressRun(t, m, "enter")
	for _, want := range []string{"/srv/b/a.jpg", "/srv/b/projekt/main.go"} {
		if dst.node(want) == nil {
			t.Errorf("%s nicht kopiert", want)
		}
	}
	for _, hidden := range []string{"/srv/b/b.txt", "/srv/b/notiz.txt", "/srv/b/zeta.txt"} {
		if dst.node(hidden) != nil {
			t.Errorf("%s kopiert, obwohl vom Filter ausgeblendet", hidden)
		}
	}
	// Filter weg: die ausgeblendeten Dateien waren nie markiert
	m = b93SetFilter(t, m, 0, "")
	if got := markedNames(m.fm.panels[0]); len(got) != 0 {
		t.Errorf("nach dem Kopieren/Aufheben markiert: %v", got)
	}
}

// TestFilterInfoLineCountsVisibleOnly - Die Infozeile "N markiert" zählt nur
// sichtbare markierte Einträge (die unsichtbaren haben ihre Markierung
// verloren).
func TestFilterInfoLineCountsVisibleOnly(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = pressRun(t, m, "*")
	m = b93SetFilter(t, m, 0, "*.jpg")
	text := stripANSI(m.View())
	if !strings.Contains(text, "2 markiert") || strings.Contains(text, "5 markiert") {
		t.Errorf("Infozeile:\n%s", text)
	}
}

// TestFilterReloadFocus - Fund des Sicherheits-Audits (behoben in Build 93,
// siehe TestApplyListingFocusRespectsFilter): Nach F7/F5/F6/F8 wird das
// Fenster mit Fokus-Name neu geladen (fmDirLoadedMsg.focus). Unter dem Filter
// *.txt auf [.., projekt/, a.jpg, b.txt, notiz.txt, zeta.txt] muss der Cursor
// auf zeta.txt stehen (Index 4 der sichtbaren Liste, 5 der vollen). Ein
// falscher Cursor ist gefährlich: F8 träfe einen anderen Eintrag, als der
// Nutzer sieht.
func TestFilterReloadFocus(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93SetFilter(t, m, 0, "*.txt")
	p := m.fm.panels[0]
	updated, _ := m.Update(fmDirLoadedMsg{session: m.fm.session, side: 0, path: p.path, entries: p.all, focus: "zeta.txt", fallback: 0})
	m = updated.(AppModel)
	if got := b93CursorName(&m.fm.panels[0]); got != "zeta.txt" {
		t.Errorf("Cursor auf %q (Index %d von %d), erwartet zeta.txt", got, m.fm.panels[0].cursor, len(m.fm.panels[0].entries))
	}
}

// --- Auswahl per Muster ---

// b93Group öffnet "+" bzw. "-", ersetzt die Vorbelegung durch das Muster und
// bestätigt.
func b93Group(t *testing.T, m AppModel, key, pattern string) AppModel {
	t.Helper()
	m = press(t, m, key)
	want := fmDialogSelectGroup
	if key == "-" {
		want = fmDialogUnselectGroup
	}
	if m.fm.dialog != want {
		t.Fatalf("%s öffnet Dialog %v, erwartet %v", key, m.fm.dialog, want)
	}
	for range m.fm.patternInput.Value() {
		m = b93Press(t, m, "backspace")
	}
	m = typeText(t, m, pattern)
	return press(t, m, "enter")
}

// TestGroupSelectFilesOnly - "+": nur Dateien (auch Symlinks auf Dateien),
// Verzeichnisse nur mit "/" am Ende, ".." nie.
func TestGroupSelectFilesOnly(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93Group(t, m, "+", "*.txt")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "b.txt,notiz.txt,zeta.txt" {
		t.Errorf("*.txt markiert %s", got)
	}
	if m.fm.dialog != fmDialogNone || m.fm.message != "" {
		t.Errorf("Dialog %v, Meldung %q", m.fm.dialog, m.fm.message)
	}
	// "*" markiert alle Dateien, aber kein Verzeichnis und nie ".."
	m = b93Group(t, m, "+", "*")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "a.jpg,b.txt,notiz.txt,zeta.txt" {
		t.Errorf("* markiert %s (projekt darf nicht dabei sein)", got)
	}
	// "/" markiert Verzeichnisse
	m = b93Group(t, m, "+", "/")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "projekt,a.jpg,b.txt,notiz.txt,zeta.txt" {
		t.Errorf("/ markiert %s", got)
	}
	for _, e := range m.fm.panels[0].entries {
		if e.parent && e.marked {
			t.Error("\"..\" markiert")
		}
	}
}

// TestGroupUnselect - "-" hebt nur die Treffer auf.
func TestGroupUnselect(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = pressRun(t, m, "*")
	m = b93Group(t, m, "-", "*.txt")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "projekt,a.jpg" {
		t.Errorf("nach \"- *.txt\": %s", got)
	}
	m = b93Group(t, m, "-", "pro*/")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "a.jpg" {
		t.Errorf("nach \"- pro*/\": %s", got)
	}
}

// TestGroupNoMatchesAndEmpty - ohne Treffer "Keine passenden Einträge";
// leere oder nur aus Leerzeichen bestehende Eingabe tut nichts und meldet
// nichts.
func TestGroupNoMatchesAndEmpty(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93Group(t, m, "+", "*.zip")
	if m.fm.message != m.tr(txtFMNoMatches) || len(markedNames(m.fm.panels[0])) != 0 {
		t.Errorf("Meldung %q, markiert %v", m.fm.message, markedNames(m.fm.panels[0]))
	}
	if m.fm.dialog != fmDialogNone {
		t.Errorf("Dialog = %v", m.fm.dialog)
	}
	for _, in := range []string{"", "   ", ";"} {
		m.fm.message = ""
		m = b93Group(t, m, "+", in)
		if m.fm.message != "" || len(markedNames(m.fm.panels[0])) != 0 || m.fm.dialog != fmDialogNone {
			t.Errorf("Eingabe %q: Meldung %q, markiert %v, Dialog %v", in, m.fm.message, markedNames(m.fm.panels[0]), m.fm.dialog)
		}
	}
}

// TestGroupDialogKeysAndPrefill - Vorbelegung "*" (wie im mc), danach das
// zuletzt benutzte Muster; q, j, k, + und - sind im Feld normale Zeichen;
// Esc bricht ab ohne Wirkung; ein ungültiges Muster lässt den Dialog offen und
// markiert nichts.
func TestGroupDialogKeysAndPrefill(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = press(t, m, "+")
	if got := m.fm.patternInput.Value(); got != "*" {
		t.Errorf("Vorbelegung = %q, erwartet *", got)
	}
	m = typeText(t, m, "qjk+-")
	if m.state != ViewFileManager || m.fm.dialog != fmDialogSelectGroup || m.fm.patternInput.Value() != "*qjk+-" {
		t.Errorf("Feld %q, Dialog %v, state %v", m.fm.patternInput.Value(), m.fm.dialog, m.state)
	}
	m = b93Press(t, m, "esc")
	if m.fm.dialog != fmDialogNone || len(markedNames(m.fm.panels[0])) != 0 {
		t.Errorf("Esc: Dialog %v, markiert %v", m.fm.dialog, markedNames(m.fm.panels[0]))
	}
	m = b93Group(t, m, "+", "*.txt")
	m = press(t, m, "-")
	if got := m.fm.patternInput.Value(); got != "*.txt" {
		t.Errorf("Vorbelegung nach Benutzung = %q, erwartet *.txt", got)
	}
	m = b93Press(t, m, "esc")
	// Ungültiges Muster
	m = press(t, m, "+")
	for range m.fm.patternInput.Value() {
		m = b93Press(t, m, "backspace")
	}
	m = typeText(t, m, "[a-")
	before := len(markedNames(m.fm.panels[0]))
	m = press(t, m, "enter")
	if m.fm.dialog != fmDialogSelectGroup || !strings.Contains(m.fm.message, "[a-") || len(markedNames(m.fm.panels[0])) != before {
		t.Errorf("ungültig: Dialog %v, Meldung %q, markiert %d", m.fm.dialog, m.fm.message, len(markedNames(m.fm.panels[0])))
	}
}

// TestGroupOnlyVisibleUnderFilter - SICHERHEIT: "+" unter einem Filter
// markiert nur Sichtbares; die Treffer unter den ausgeblendeten Dateien
// bleiben unmarkiert (auch nach Aufheben des Filters).
func TestGroupOnlyVisibleUnderFilter(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93SetFilter(t, m, 0, "*.jpg;*.zeta")
	m = b93Group(t, m, "+", "*")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "a.jpg" {
		t.Errorf("markiert %s", got)
	}
	m = b93SetFilter(t, m, 0, "")
	if got := strings.Join(markedNames(m.fm.panels[0]), ","); got != "a.jpg" {
		t.Errorf("nach Aufheben des Filters markiert %s, erwartet nur a.jpg", got)
	}
}

// TestGroupMenuEntries - Menü Datei: "Gruppe auswählen (+)" und "Gruppe
// abwählen (-)" neben "*", beide öffnen ihren Dialog für das AKTIVE Fenster.
func TestGroupMenuEntries(t *testing.T) {
	m, _, _ := b93UIModel(t)
	keys := map[fmMenuAction]string{}
	for _, item := range m.fmMenus()[1].items {
		keys[item.action] = item.key
	}
	if keys[fmActSelectGroup] != "+" || keys[fmActUnselectGroup] != "-" || keys[fmActInvert] != "*" {
		t.Errorf("Tasten im Menü Datei: %v", keys)
	}
	d := menuChoose(t, m, 1, m.tr(txtFMMenuSelectGroup))
	if d.fm.dialog != fmDialogSelectGroup || d.fm.patternSide != d.fm.active {
		t.Errorf("Dialog %v, Seite %d", d.fm.dialog, d.fm.patternSide)
	}
	d = menuChoose(t, m, 1, m.tr(txtFMMenuUnselectGroup))
	if d.fm.dialog != fmDialogUnselectGroup {
		t.Errorf("Dialog %v", d.fm.dialog)
	}
}

// --- Rahmenzeile ---

// b93Inner liefert die Innenbreite eines linken Fensters bei 100 Spalten.
func b93Inner(m AppModel) int { return m.termWidth/2 - 2 }

// TestBottomBorderPlain - ohne Filter und ohne Platz bleibt die Zeile die
// alte durchgezogene Linie.
func TestBottomBorderPlain(t *testing.T) {
	m, _, _ := b93UIModel(t)
	st := fmThemeStyles(0)
	for _, inner := range []int{0, 1, 2, 10, 48} {
		got := stripANSI(m.renderFMBottomBorder(m.fm.panels[0], st, inner))
		if want := "└" + strings.Repeat("─", inner) + "┘"; got != want {
			t.Errorf("inner %d: %q, erwartet %q", inner, got, want)
		}
	}
}

// TestBottomBorderFilterAndSpace - links Filter mit Zählung, rechts der
// freie Platz; genau inner+2 Zellen; Rahmenstriche am Rand und zwischen den
// Texten.
func TestBottomBorderFilterAndSpace(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93SetFilter(t, m, 0, "*.jpg")
	p := &m.fm.panels[0]
	p.space.value, p.space.ok, p.space.path = fmSpace{free: 5 << 30, total: 10 << 30, percent: 50}, true, p.path
	st := fmThemeStyles(0)
	inner := b93Inner(m)
	line := stripANSI(m.renderFMBottomBorder(*p, st, inner))
	want := "└─ Filter: *.jpg (2/5) " + strings.Repeat("─", inner-2-len(" Filter: *.jpg (2/5) ")-len(" 5.0G/10G (50%) ")) + " 5.0G/10G (50%) ─┘"
	if line != want {
		t.Errorf("Zeile:\n%q\nerwartet:\n%q", line, want)
	}
	if w := lipgloss.Width(m.renderFMBottomBorder(*p, st, inner)); w != inner+2 {
		t.Errorf("Breite %d, erwartet %d", w, inner+2)
	}
	// Nur Platz
	m = b93SetFilter(t, m, 0, "")
	p = &m.fm.panels[0]
	line = stripANSI(m.renderFMBottomBorder(*p, st, inner))
	if !strings.HasSuffix(line, " 5.0G/10G (50%) ─┘") || strings.Contains(line, "Filter") || !strings.HasPrefix(line, "└─") {
		t.Errorf("nur Platz: %q", line)
	}
	// Platz eines anderen Pfads wird nicht angezeigt
	p.space.path = "/anderswo"
	if line = stripANSI(m.renderFMBottomBorder(*p, st, inner)); strings.Contains(line, "5.0G") {
		t.Errorf("Platz eines anderen Pfads angezeigt: %q", line)
	}
	p.space.path, p.space.ok = p.path, false
	if line = stripANSI(m.renderFMBottomBorder(*p, st, inner)); strings.Contains(line, "5.0G") {
		t.Errorf("Platz trotz ok=false: %q", line)
	}
}

// TestBottomBorderNarrowDropsSpaceFirst - schmal: erst fällt der freie Platz
// weg (Filter hat Vorrang), dann wird der Filter gekürzt; jede Breite von 0
// bis 60 bleibt genau inner+2 Zellen breit.
func TestBottomBorderNarrowDropsSpaceFirst(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93SetFilter(t, m, 0, "*.jpg")
	p := &m.fm.panels[0]
	p.space.value, p.space.ok, p.space.path = fmSpace{free: 5 << 30, total: 10 << 30, percent: 50}, true, p.path
	st := fmThemeStyles(0)
	filter := " Filter: *.jpg (2/5) "
	space := " 5.0G/10G (50%) "
	sawBoth, sawFilterOnly, sawCut := false, false, false
	for inner := 0; inner <= 60; inner++ {
		out := m.renderFMBottomBorder(*p, st, inner)
		if w := lipgloss.Width(out); w != inner+2 {
			t.Errorf("inner %d: Breite %d", inner, w)
		}
		line := stripANSI(out)
		hasFilter, hasSpace := strings.Contains(line, filter), strings.Contains(line, space)
		switch {
		case hasFilter && hasSpace:
			sawBoth = true
		case hasFilter:
			sawFilterOnly = true
		case hasSpace:
			t.Errorf("inner %d: Platz ohne Filter (Filter hat Vorrang): %q", inner, line)
		case strings.Contains(line, "Filter") || strings.Contains(line, "─ F"):
			sawCut = true
		}
		if inner > 0 && !strings.HasPrefix(line, "└") || !strings.HasSuffix(line, "┘") {
			t.Errorf("inner %d: Rand fehlt: %q", inner, line)
		}
	}
	if !sawBoth || !sawFilterOnly || !sawCut {
		t.Errorf("Übergänge nicht alle gesehen: beides %v, nur Filter %v, gekürzt %v", sawBoth, sawFilterOnly, sawCut)
	}
	// Dazwischen mindestens ein Rahmenstrich
	for inner := 0; inner <= 60; inner++ {
		line := stripANSI(m.renderFMBottomBorder(*p, st, inner))
		if strings.Contains(line, filter) && strings.Contains(line, space) && strings.Contains(line, strings.TrimRight(filter, " ")+"  ") {
			t.Errorf("inner %d: Filter und Platz ohne Strich dazwischen: %q", inner, line)
		}
	}
}

// TestBottomBorderWideCharacters - Filtertext mit breiten Zeichen (CJK, Emoji):
// die Zeile bleibt in jeder Breite genau inner+2 Zellen breit (kein halbes
// Zeichen am Rand, kein Überlauf).
func TestBottomBorderWideCharacters(t *testing.T) {
	m, _, _ := b93UIModel(t)
	p := &m.fm.panels[0]
	for _, text := range []string{"日本語*", "*.\U0001F600", "ａｂｃ*", "e\u0301*"} {
		pat, err := compileFMPattern(text)
		if err != nil {
			t.Fatalf("Muster %q: %v", text, err)
		}
		p.setFilter(text, pat, 10)
		p.space.value, p.space.ok, p.space.path = fmSpace{free: 1 << 20, total: 1 << 30, percent: 1}, true, p.path
		st := fmThemeStyles(0)
		for inner := 0; inner <= 70; inner++ {
			out := m.renderFMBottomBorder(*p, st, inner)
			if w := ansi.StringWidth(stripANSI(out)); w != inner+2 {
				t.Errorf("%q, inner %d: Breite %d (%q)", text, inner, w, stripANSI(out))
			}
		}
	}
}

// TestBottomBorderSanitizesFilterText - Angriff: Der Filtertext enthält
// Escape-Folgen, Umlenkzeichen und Steuerzeichen (z. B. aus der
// Zwischenablage). In der Rahmenzeile erscheint nichts davon, die Breite
// stimmt.
func TestBottomBorderSanitizesFilterText(t *testing.T) {
	m, _, _ := b93UIModel(t)
	p := &m.fm.panels[0]
	evil := "*\x1b[2J\x1b]0;x\x07\u202e\u200b\r\n*"
	pat, err := compileFMPattern(evil)
	if err != nil {
		t.Fatalf("Muster: %v", err)
	}
	p.setFilter(evil, pat, 10)
	st := fmThemeStyles(0)
	for _, inner := range []int{12, 30, 48} {
		out := m.renderFMBottomBorder(*p, st, inner)
		plain := stripANSI(out)
		if strings.ContainsAny(plain, "\x1b\x07\r\n\u202e\u200b") {
			t.Errorf("inner %d: Steuerzeichen in %q", inner, plain)
		}
		if w := lipgloss.Width(out); w != inner+2 {
			t.Errorf("inner %d: Breite %d", inner, w)
		}
	}
	m.fm.panels[0] = *p
	if view := m.View(); strings.Contains(view, "\x1b]0;x") || strings.ContainsRune(view, 0x07) {
		t.Error("Escape-Folge des Filtertexts im Bildschirm")
	}
}

// TestBottomBorderOnScreen - Im echten Bildschirm: "Filter: *.jpg (2/5)" und
// der Platz stehen in der untersten Rahmenzeile des linken Fensters, die
// Zeile ist genau termWidth breit; in allen Farbmodi und Größen (auch 40x12,
// 20x8), mit offenem Filterdialog und offenem Gruppendialog.
func TestBottomBorderOnScreen(t *testing.T) {
	m, _, _ := b93UIModel(t)
	m = b93SetFilter(t, m, 0, "*.jpg")
	p := &m.fm.panels[0]
	p.space.value, p.space.ok, p.space.path = fmSpace{free: 5 << 30, total: 10 << 30, percent: 50}, true, p.path
	m.fm.panels[1].space.value, m.fm.panels[1].space.ok, m.fm.panels[1].space.path = fmSpace{free: 1 << 20, total: 3 << 20, percent: 33}, true, m.fm.panels[1].path
	m.termWidth, m.termHeight = 100, 30
	lines := strings.Split(stripANSI(m.View()), "\n")
	var border string
	for _, line := range lines {
		if strings.HasPrefix(line, "└") {
			border = line
		}
	}
	if !strings.Contains(border, "Filter: *.jpg (2/5)") || !strings.Contains(border, "5.0G/10G (50%)") || !strings.Contains(border, "1.0M/3.0M (33%)") {
		t.Errorf("unterste Rahmenzeile = %q", border)
	}
	for theme := range fmThemes {
		for _, size := range [][2]int{{100, 30}, {81, 24}, {80, 25}, {60, 15}, {40, 12}, {20, 8}, {200, 60}, {10, 5}} {
			d := m
			d.fm.theme = theme
			d.termWidth, d.termHeight = size[0], size[1]
			assertScreenSize(t, d)
			// Filterdialog
			f, _ := d.fmOpenFilterDialog(0)
			assertScreenSize(t, f.(AppModel))
			g, _ := d.fmOpenGroupDialog(true)
			assertScreenSize(t, g.(AppModel))
			// Menü in allen vier Teilen
			for idx := 0; idx < 4; idx++ {
				mm := pressRun(t, d, "f9")
				for i := 0; i < idx; i++ {
					mm = pressRun(t, mm, "right")
				}
				assertScreenSize(t, mm)
			}
		}
	}
}

// TestBottomBorderSingleWindow - Einzelfenster über die ganze Breite: Filter
// und Platz in einer Zeile genau termWidth breit, in allen Größen.
func TestBottomBorderSingleWindow(t *testing.T) {
	b93Fast(t)
	m := openSingleManagerWith(t, newConnectRecorder().connect)
	pat, _ := compileFMPattern("*.txt")
	m.fm.panels[0].setFilter("*.txt", pat, 10)
	m.fm.panels[0].space.value, m.fm.panels[0].space.ok, m.fm.panels[0].space.path = fmSpace{free: 12 << 30, total: 40 << 30, percent: 30}, true, m.fm.panels[0].path
	for theme := range fmThemes {
		for _, size := range [][2]int{{100, 30}, {80, 25}, {40, 12}, {20, 8}, {200, 60}} {
			d := m
			d.fm.theme = theme
			d.termWidth, d.termHeight = size[0], size[1]
			assertScreenSize(t, d)
		}
	}
	m.termWidth, m.termHeight = 100, 30
	text := stripANSI(m.View())
	if !strings.Contains(text, "Filter: *.txt (") || !strings.Contains(text, "12G/40G (30%)") {
		t.Errorf("Einzelfenster ohne Filter oder Platz:\n%s", text)
	}
}

// TestBottomBorderCJKScreen - Der ganze Bildschirm mit CJK-Filter und
// CJK-Dateinamen bleibt in allen Größen genau termWidth x termHeight.
func TestBottomBorderCJKScreen(t *testing.T) {
	src := newMemFS("/home/a")
	src.addFile("/home/a/日本語.txt", "x", 0o644, copyTestTime)
	src.addFile("/home/a/漢字.jpg", "x", 0o644, copyTestTime)
	m := openCopyManager(t, src, newMemFS("/srv/b"))
	pat, _ := compileFMPattern("日本*")
	m.fm.panels[0].setFilter("日本*", pat, 10)
	p := &m.fm.panels[0]
	p.space.value, p.space.ok, p.space.path = fmSpace{free: 7 << 30, total: 9 << 30, percent: 77}, true, p.path
	for theme := range fmThemes {
		for _, size := range [][2]int{{100, 30}, {81, 24}, {79, 20}, {40, 12}, {33, 9}, {20, 8}} {
			d := m
			d.fm.theme = theme
			d.termWidth, d.termHeight = size[0], size[1]
			assertScreenSize(t, d)
		}
	}
}
