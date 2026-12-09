// Paket main - Tests der Oberfläche für Rückfragen ohne Stillstand und der
// Weg-Anzeige (Build 94, Teil T11; Plan research/plan-build94.md Abschnitt
// 9 und 10)
//
// Geprüft wird:
//   - während der Rückfrage wartet KEIN Kommando am Ereigniskanal; ein
//     Zeitgeber (fmCopyRefreshMsg) holt den Stand aus copyProgressBox
//   - veraltete Zeitgeber (andere Rückfrage, Sitzung, Dialog, Ansicht) enden
//     ohne Folgekommando
//   - Darstellung der Rückfrage („Danach warten noch N …“, alle Tasten bei
//     kleinem Terminal) in allen Farbmodi und Größen
//   - Weg-Zeile des Fortschritts (copyRouteLocal in DE und EN, keine bei
//     copyRouteNone), transferRouteFor, setRoute
//   - Esc, das sich mit einer Rückfrage kreuzt
//
// Der Zeitgeber wird nie mit seiner echten Dauer ausgeführt:
// fmCopyQuestionRefresh wird verkürzt und zurückgesetzt (Cleanup).
//
// @author Kurt Ingwer
// @date   2026-12-07 13:14
package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// --- Hilfen ---

// cfExec führt ein Kommando aus, höchstens 10 s. Ein Kommando, das länger
// wartet, ist hier ein Fehler (es wartet dann am Ereigniskanal).
//
// @param t - Test
// @param cmd - Kommando
// @return tea.Msg - Nachricht des Kommandos
// @date   2026-12-07 13:14
func cfExec(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	select {
	case msg := <-ch:
		return msg
	case <-time.After(10 * time.Second):
		t.Fatal("Kommando lieferte innerhalb von 10 s nichts (wartet es am Ereigniskanal?)")
	}
	return nil
}

// cfFastRefresh verkürzt den Zeitgeber der offenen Rückfrage (Cleanup stellt
// den Wert wieder her), damit ein ausgeführtes Tick-Kommando nicht 200 ms
// wartet.
//
// @param t - Test
// @date   2026-12-07 13:14
func cfFastRefresh(t *testing.T) {
	t.Helper()
	old := fmCopyQuestionRefresh
	fmCopyQuestionRefresh = time.Millisecond
	t.Cleanup(func() { fmCopyQuestionRefresh = old })
}

// cfUIDrive speist die Meldungen des Kopiervorgangs ins Modell, bis eine
// Rückfrage offen ist oder der Vorgang endet. Liefert das Modell und das
// Folgekommando des letzten Updates (bei offener Rückfrage: der Zeitgeber).
//
// @param t - Test
// @param m - Modell
// @param cmd - erstes Kommando (waitCopyEvent)
// @return AppModel - Modell
// @return tea.Cmd - Folgekommando
// @date   2026-12-07 13:14
func cfUIDrive(t *testing.T, m AppModel, cmd tea.Cmd) (AppModel, tea.Cmd) {
	t.Helper()
	for i := 0; i < 5000 && cmd != nil; i++ {
		msg := cfExec(t, cmd)
		ev, ok := msg.(fmCopyEventMsg)
		if !ok {
			t.Fatalf("unerwartete Nachricht %T", msg)
		}
		updated, follow := m.Update(ev)
		m = updated.(AppModel)
		cmd = follow
		if m.fm.dialog == fmDialogOverwrite || m.fm.dialog == fmDialogNone {
			return m, cmd
		}
	}
	t.Fatal("weder Rückfrage noch Ende")
	return m, nil
}

// cfUIStart öffnet den Datei-Manager mit src links und dst rechts, wählt
// name, startet F5 und liefert Modell und erstes Kommando.
//
// @param t - Test
// @param src - Quelle (links)
// @param dst - Ziel (rechts)
// @param name - zu kopierender Eintrag
// @return AppModel - Modell mit Fortschrittsdialog
// @return tea.Cmd - erstes Kommando
// @date   2026-12-07 13:14
func cfUIStart(t *testing.T, src, dst *memFS, name string) (AppModel, tea.Cmd) {
	t.Helper()
	m := openCopyManager(t, src, dst)
	m = cursorTo(t, m, name)
	m = pressRun(t, m, "f5")
	if m.fm.dialog != fmDialogCopyConfirm {
		t.Fatalf("Dialog %v, erwartet Bestätigung", m.fm.dialog)
	}
	updated, cmd := m.Update(keyMsgFor("enter"))
	m = updated.(AppModel)
	if m.fm.dialog != fmDialogCopying || cmd == nil {
		t.Fatalf("Dialog %v, Kommando %v - erwartet Fortschritt", m.fm.dialog, cmd != nil)
	}
	return m, cmd
}

// cfQuestionModel baut ein Modell mit offener Rückfrage von Hand (ohne
// laufenden Kopiervorgang): Stand p, Rückfrage Nummer question.
//
// @param t - Test
// @param p - Fortschritt
// @param question - Nummer der Rückfrage
// @return AppModel - Modell mit Rückfrage
// @date   2026-12-07 13:14
func cfQuestionModel(t *testing.T, p copyProgress, question int) AppModel {
	t.Helper()
	m := openCopyManager(t, newCopySource(), newMemFS("/srv/b"))
	m.fm.copy = fmCopyState{
		names: []string{"viele"}, source: 0, copyProgress: p, question: question,
		conflictPath: "/srv/b/viele/datei-003.txt",
		conflictInfo: copyConflictInfo{srcSize: 8, dstSize: 3, srcTime: copyTestTime, dstTime: copyTestTime.Add(-time.Hour)},
		progressBox:  &copyProgressBox{},
	}
	m.fm.dialog = fmDialogOverwrite
	return m
}

// --- Fall 10: kein Kommando am Kanal, Zeitgeber ---

// TestConflictUIOpenQuestionHasNoChannelReader - Zeigt die Oberfläche eine
// Rückfrage, wartet kein Kommando am Ereigniskanal (sonst gäbe es nach der
// Antwort zwei Leser): Das Folgekommando ist der Zeitgeber (fmCopyRefreshMsg
// mit Sitzung und Nummer der Rückfrage), nicht waitCopyEvent. Nach der
// Antwort wartet wieder genau ein Kommando am Kanal, und der Vorgang endet
// mit dem überschriebenen Ziel.
func TestConflictUIOpenQuestionHasNoChannelReader(t *testing.T) {
	cfFastRefresh(t)
	src := manyFilesSource(30)
	dst := newMemFS("/srv/b")
	dst.addDir("/srv/b/viele", 0o755)
	dst.addFile(cfName(3), "alt", 0o644, copyTestTime)
	m, cmd := cfUIStart(t, src, dst, "viele")
	m, follow := cfUIDrive(t, m, cmd)
	if m.fm.dialog != fmDialogOverwrite {
		t.Fatalf("Dialog %v, erwartet Rückfrage", m.fm.dialog)
	}
	if follow == nil {
		t.Fatal("kein Folgekommando: der Zeitgeber fehlt")
	}
	if m.fm.copy.question != 1 {
		t.Errorf("Nummer der Rückfrage = %d, erwartet 1", m.fm.copy.question)
	}
	msg := cfExec(t, follow)
	tick, ok := msg.(fmCopyRefreshMsg)
	if !ok {
		t.Fatalf("Folgekommando liefert %T, erwartet fmCopyRefreshMsg (am Kanal wartet niemand)", msg)
	}
	if tick.session != m.fm.session || tick.question != m.fm.copy.question {
		t.Errorf("Zeitgeber %+v, erwartet Sitzung %d und Rückfrage %d", tick, m.fm.session, m.fm.copy.question)
	}
	// Das Kopieren im Hintergrund lief weiter
	cfWaitNew(t, dst, "/srv/b/viele", 29)
	if got, _ := dst.content(cfName(3)); got != "alt" {
		t.Errorf("Konfliktziel vor der Antwort verändert: %q", got)
	}

	// Antwort: wieder genau ein Leser am Kanal
	updated, next := m.Update(keyMsgFor("j"))
	m = updated.(AppModel)
	if next == nil || m.fm.dialog != fmDialogCopying {
		t.Fatalf("nach „j“: Dialog %v, Kommando %v", m.fm.dialog, next != nil)
	}
	m = runCmd(t, m, next)
	if m.fm.dialog != fmDialogNone {
		t.Fatalf("Dialog %v nach dem Ende", m.fm.dialog)
	}
	if got, _ := dst.content(cfName(3)); got != "Inhalt 3" {
		t.Errorf("datei-003 = %q, erwartet überschrieben", got)
	}
	if want := fmt.Sprintf(m.tr(txtFMCopyDone), 30, formatSizeWithUnit(int64(cfSumSizes(30)))); m.fm.message != want {
		t.Errorf("Meldung = %q, erwartet %q", m.fm.message, want)
	}
}

// cfSumSizes liefert die Gesamtgröße von manyFilesSource(n) („Inhalt i“).
//
// @param n - Zahl der Dateien
// @return int - Bytes
// @date   2026-12-07 13:14
func cfSumSizes(n int) int {
	total := 0
	for i := 0; i < n; i++ {
		total += len(fmt.Sprintf("Inhalt %d", i))
	}
	return total
}

// TestConflictUIRefreshAdoptsProgress - fmCopyRefreshMsg übernimmt den Stand
// aus copyProgressBox (Zähler, Weg, wartende Rückfragen) und stellt den
// nächsten Zeitgeber. Liegt noch nichts in der Box, bleibt der alte Stand,
// die Kette läuft trotzdem weiter.
func TestConflictUIRefreshAdoptsProgress(t *testing.T) {
	cfFastRefresh(t)
	m := cfQuestionModel(t, copyProgress{doneFiles: 1, totalFiles: 9}, 4)

	// Leere Box: Stand bleibt, Zeitgeber läuft weiter
	updated, cmd := m.Update(fmCopyRefreshMsg{session: m.fm.session, question: 4})
	m = updated.(AppModel)
	if m.fm.copy.copyProgress.doneFiles != 1 || cmd == nil {
		t.Errorf("leere Box: doneFiles %d, Kommando %v; erwartet 1 und ein Kommando", m.fm.copy.copyProgress.doneFiles, cmd != nil)
	}

	want := copyProgress{doneFiles: 27, totalFiles: 30, doneBytes: 270, totalBytes: 300, queuedConflicts: 2, route: copyRouteLocal, current: "/home/a/viele/x"}
	m.fm.copy.progressBox.store(want)
	updated, cmd = m.Update(fmCopyRefreshMsg{session: m.fm.session, question: 4})
	m = updated.(AppModel)
	if m.fm.copy.copyProgress != want {
		t.Errorf("Stand = %+v, erwartet %+v", m.fm.copy.copyProgress, want)
	}
	if m.fm.dialog != fmDialogOverwrite {
		t.Errorf("Dialog %v, die Rückfrage muss offen bleiben", m.fm.dialog)
	}
	if cmd == nil {
		t.Fatal("kein nächster Zeitgeber")
	}
	next, ok := cfExec(t, cmd).(fmCopyRefreshMsg)
	if !ok || next.question != 4 || next.session != m.fm.session {
		t.Errorf("nächster Zeitgeber = %+v, erwartet Rückfrage 4 derselben Sitzung", next)
	}
}

// TestConflictUIStaleRefreshEnds - Ein veralteter Zeitgeber ändert nichts und
// stellt keinen neuen: andere (ältere) Rückfrage, andere Sitzung, Dialog nicht
// mehr die Rückfrage (beantwortet, Fortschritt, geschlossen), Ansicht nicht
// mehr der Datei-Manager. Sonst liefen Ketten von Zeitgebern weiter oder ein
// alter Zeitgeber überschriebe den Stand einer neuen Rückfrage.
func TestConflictUIStaleRefreshEnds(t *testing.T) {
	stored := copyProgress{doneFiles: 99, totalFiles: 100}
	cases := []struct {
		name string
		prep func(m *AppModel) fmCopyRefreshMsg
	}{
		{"ältere Rückfrage", func(m *AppModel) fmCopyRefreshMsg {
			return fmCopyRefreshMsg{session: m.fm.session, question: 1}
		}},
		{"jüngere Rückfrage", func(m *AppModel) fmCopyRefreshMsg {
			return fmCopyRefreshMsg{session: m.fm.session, question: 3}
		}},
		{"andere Sitzung", func(m *AppModel) fmCopyRefreshMsg {
			return fmCopyRefreshMsg{session: m.fm.session + 1, question: 2}
		}},
		{"Dialog Fortschritt", func(m *AppModel) fmCopyRefreshMsg {
			m.fm.dialog = fmDialogCopying
			return fmCopyRefreshMsg{session: m.fm.session, question: 2}
		}},
		{"Dialog zu", func(m *AppModel) fmCopyRefreshMsg {
			m.fm.dialog = fmDialogNone
			return fmCopyRefreshMsg{session: m.fm.session, question: 2}
		}},
		{"Datei-Manager geschlossen", func(m *AppModel) fmCopyRefreshMsg {
			m.state = ViewFMPick
			return fmCopyRefreshMsg{session: m.fm.session, question: 2}
		}},
	}
	for _, c := range cases {
		m := cfQuestionModel(t, copyProgress{doneFiles: 1, totalFiles: 9}, 2)
		m.fm.copy.progressBox.store(stored)
		msg := c.prep(&m)
		updated, cmd := m.Update(msg)
		got := updated.(AppModel)
		if cmd != nil {
			t.Errorf("%s: Folgekommando gestellt, die Kette muss enden", c.name)
		}
		if got.fm.copy.copyProgress.doneFiles != 1 {
			t.Errorf("%s: veralteter Zeitgeber änderte den Stand: %+v", c.name, got.fm.copy.copyProgress)
		}
	}
}

// TestConflictUITwoQuestionsInARow - Zwei Rückfragen nacheinander: die Nummer
// zählt hoch, der Zeitgeber der ersten ist bei der zweiten veraltet (endet
// ohne Folgekommando und ohne Wirkung), der der zweiten läuft.
func TestConflictUITwoQuestionsInARow(t *testing.T) {
	cfFastRefresh(t)
	src := manyFilesSource(12)
	dst := newMemFS("/srv/b")
	dst.addDir("/srv/b/viele", 0o755)
	dst.addFile(cfName(2), "alt", 0o644, copyTestTime)
	dst.addFile(cfName(6), "alt", 0o644, copyTestTime)
	m, cmd := cfUIStart(t, src, dst, "viele")
	m, follow := cfUIDrive(t, m, cmd)
	if m.fm.dialog != fmDialogOverwrite || m.fm.copy.question != 1 || m.fm.copy.conflictPath != cfName(2) {
		t.Fatalf("erste Rückfrage: Dialog %v, Nummer %d, Pfad %q", m.fm.dialog, m.fm.copy.question, m.fm.copy.conflictPath)
	}
	oldTick, ok := cfExec(t, follow).(fmCopyRefreshMsg)
	if !ok {
		t.Fatal("Zeitgeber der ersten Rückfrage fehlt")
	}

	updated, next := m.Update(keyMsgFor("n"))
	m = updated.(AppModel)
	m, follow = cfUIDrive(t, m, next)
	if m.fm.dialog != fmDialogOverwrite || m.fm.copy.question != 2 || m.fm.copy.conflictPath != cfName(6) {
		t.Fatalf("zweite Rückfrage: Dialog %v, Nummer %d, Pfad %q", m.fm.dialog, m.fm.copy.question, m.fm.copy.conflictPath)
	}
	m.fm.copy.progressBox.store(copyProgress{doneFiles: 11, totalFiles: 12})
	before := m.fm.copy.copyProgress
	updated, stale := m.Update(oldTick)
	if stale != nil {
		t.Error("Zeitgeber der ersten Rückfrage stellt bei der zweiten ein Folgekommando")
	}
	if got := updated.(AppModel).fm.copy.copyProgress; got != before {
		t.Errorf("Zeitgeber der ersten Rückfrage hat den Stand der zweiten verändert: %+v -> %+v", before, got)
	}
	cur, ok := cfExec(t, follow).(fmCopyRefreshMsg)
	if !ok || cur.question != 2 {
		t.Errorf("Zeitgeber der zweiten Rückfrage = %+v", cur)
	}
	updated, next = m.Update(keyMsgFor("n"))
	m = runCmd(t, updated.(AppModel), next)
	if m.fm.dialog != fmDialogNone {
		t.Errorf("Dialog %v nach der zweiten Antwort, erwartet Ende", m.fm.dialog)
	}
}

// TestConflictUIRefreshMsgNotInFileManagerMsgs - Der Zeitgeber gehört
// absichtlich NICHT zu isFileManagerMsg: runCmd würde ihn sonst im Kreis
// weiterlaufen lassen, und jeder Test mit Rückfrage hinge am Zeitgeber.
func TestConflictUIRefreshMsgNotInFileManagerMsgs(t *testing.T) {
	if isFileManagerMsg(fmCopyRefreshMsg{}) {
		t.Error("fmCopyRefreshMsg gilt als Datei-Manager-Nachricht (Endlosschleife in runCmd)")
	}
}

// --- Darstellung ---

// TestConflictUIQuestionScreen - Die Rückfrage zeigt Fortschritt, Weg und
// „Danach warten noch N weitere Rückfragen“: bei 80x24 vollständig (Deutsch
// und Englisch, Zahlen aus dem Stand), bei 40x12 gehen die Tasten vor (alle
// Wörter der Tastenhilfe stehen auf dem Bildschirm, die Zusatzzeilen
// entfallen). Ohne wartende Rückfragen fehlt die Zeile.
func TestConflictUIQuestionScreen(t *testing.T) {
	p := copyProgress{doneFiles: 27, totalFiles: 30, doneBytes: 270, totalBytes: 300, queuedConflicts: 2, route: copyRouteLocal}
	for _, lang := range []Language{LangDeutsch, LangEnglish} {
		m := cfQuestionModel(t, p, 1)
		m.language, m.lang = lang, GetTranslations(lang)
		queued := fmt.Sprintf(m.tr(txtFMOverwriteQueued), 2)
		counter := fmt.Sprintf(m.tr(txtFMCopyProgress), 27, 30, formatSizeWithUnit(270), formatSizeWithUnit(300))

		m.termWidth, m.termHeight = 80, 24
		text := stripANSI(m.View())
		for _, want := range []string{queued, counter, "datei-003.txt"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s 80x24: Rückfrage ohne %q:\n%s", lang, want, text)
			}
		}
		assertScreenSize(t, m)

		m.termWidth, m.termHeight = 40, 12
		text = stripANSI(m.View())
		for _, word := range strings.Fields(m.tr(txtFMOverwriteHelp)) {
			if !strings.Contains(text, word) {
				t.Errorf("%s 40x12: Taste/Wort %q der Tastenhilfe fehlt:\n%s", lang, word, text)
			}
		}
		assertScreenSize(t, m)

		m.termWidth, m.termHeight = 80, 24
		m.fm.copy.copyProgress.queuedConflicts = 0
		// Der Text steht vor oder nach der Zahl (je nach Sprache): den längeren Teil suchen
		parts := strings.SplitN(m.tr(txtFMOverwriteQueued), "%d", 2)
		fixed := parts[0]
		if len(parts[1]) > len(fixed) {
			fixed = parts[1]
		}
		if text = stripANSI(m.View()); strings.Contains(text, strings.TrimSpace(fixed)) {
			t.Errorf("%s: Zeile „weitere Rückfragen“ trotz 0 Wartender:\n%s", lang, text)
		}
	}
}

// TestConflictUIQuestionAllThemesAndSizes - Die Rückfrage füllt in jedem
// Farbmodus und jeder Größe (auch winzig) genau den Bildschirm, mit und ohne
// wartende Rückfragen, mit und ohne Weg, bei langem Pfad und breiten Zeichen.
func TestConflictUIQuestionAllThemesAndSizes(t *testing.T) {
	withColorProfile(t)
	variants := []copyProgress{
		{doneFiles: 27, totalFiles: 30, doneBytes: 270, totalBytes: 300, queuedConflicts: 2, route: copyRouteLocal},
		{doneFiles: 0, totalFiles: 0, queuedConflicts: 99999, route: copyRouteLocal},
		{doneFiles: 5, totalFiles: 5, route: copyRouteNone},
	}
	paths := []string{"/srv/b/viele/datei-003.txt", "/srv/b/" + strings.Repeat("lang", 60), "/srv/b/\u65e5\u672c\u8a9e/\u30d5\u30a1\u30a4\u30eb"}
	for _, p := range variants {
		for _, path := range paths {
			m := cfQuestionModel(t, p, 1)
			m.fm.copy.conflictPath = path
			for theme := range fmThemes {
				m.fm.theme = theme
				for _, size := range [][2]int{{100, 30}, {80, 24}, {40, 12}, {20, 8}, {200, 60}} {
					m.termWidth, m.termHeight = size[0], size[1]
					assertScreenSize(t, m)
				}
			}
		}
	}
}

// TestConflictUIQuestionAllLanguages - In allen 41 Sprachen füllt die
// Rückfrage (mit Weg-Zeile und wartenden Rückfragen) bei 80x24 und 40x12
// genau den Bildschirm, ohne Formatfehler („%!“) und ohne Rohschlüssel.
func TestConflictUIQuestionAllLanguages(t *testing.T) {
	p := copyProgress{doneFiles: 27, totalFiles: 30, doneBytes: 270, totalBytes: 300, queuedConflicts: 2, route: copyRouteLocal}
	for _, opt := range AvailableLanguages {
		m := cfQuestionModel(t, p, 1)
		m.language, m.lang = opt.Code, GetTranslations(opt.Code)
		for _, size := range [][2]int{{80, 24}, {40, 12}} {
			m.termWidth, m.termHeight = size[0], size[1]
			assertScreenSize(t, m)
			text := stripANSI(m.View())
			if strings.Contains(text, "%!") || strings.Contains(text, string(txtFMOverwriteQueued)) {
				t.Errorf("%s %dx%d: Formatfehler oder Rohschlüssel:\n%s", opt.Code, size[0], size[1], text)
			}
		}
		if q := m.tr(txtFMOverwriteQueued); q == "" || !strings.Contains(q, "%d") || q == string(txtFMOverwriteQueued) {
			t.Errorf("%s: Text „weitere Rückfragen“ = %q", opt.Code, q)
		}
	}
}

// --- Fall 10, Zusammenspiel: echter Ablauf mit mehreren Rückfragen ---

// TestConflictUIFlowShowsBackgroundProgress - Echter Ablauf: drei Konflikte
// unter 30 Dateien. Während die erste Rückfrage offen ist, kopiert der
// Hintergrund die übrigen 27; ein Zeitgeber holt den Stand (27 Dateien, zwei
// weitere Rückfragen), die Anzeige nennt ihn. „a“ beantwortet alle.
func TestConflictUIFlowShowsBackgroundProgress(t *testing.T) {
	cfFastRefresh(t)
	src := manyFilesSource(30)
	dst := newMemFS("/srv/b")
	dst.addDir("/srv/b/viele", 0o755)
	for _, i := range []int{3, 7, 9} {
		dst.addFile(cfName(i), "alt", 0o644, copyTestTime)
	}
	m, cmd := cfUIStart(t, src, dst, "viele")
	m, _ = cfUIDrive(t, m, cmd)
	if m.fm.dialog != fmDialogOverwrite || m.fm.copy.conflictPath != cfName(3) {
		t.Fatalf("Dialog %v, Rückfrage %q", m.fm.dialog, m.fm.copy.conflictPath)
	}
	cfWaitNew(t, dst, "/srv/b/viele", 27)
	box := m.fm.copy.progressBox
	if !cfPoll(t, 5*time.Second, func() bool {
		p, ok := box.load()
		return ok && p.queuedConflicts == 2 && p.doneFiles >= 27
	}) {
		p, _ := box.load()
		t.Fatalf("Stand in der Box = %+v, erwartet 27 erledigt und 2 wartend", p)
	}
	updated, follow := m.Update(fmCopyRefreshMsg{session: m.fm.session, question: m.fm.copy.question})
	m = updated.(AppModel)
	if follow == nil {
		t.Fatal("kein Folgezeitgeber")
	}
	if m.fm.copy.copyProgress.queuedConflicts != 2 || m.fm.copy.copyProgress.doneFiles < 27 {
		t.Errorf("Stand der Oberfläche = %+v", m.fm.copy.copyProgress)
	}
	m.termWidth, m.termHeight = 80, 24
	if text := stripANSI(m.View()); !strings.Contains(text, fmt.Sprintf(m.tr(txtFMOverwriteQueued), 2)) {
		t.Errorf("Rückfrage ohne „weitere Rückfragen“:\n%s", text)
	}
	assertScreenSize(t, m)

	updated, next := m.Update(keyMsgFor("a"))
	m = runCmd(t, updated.(AppModel), next)
	if m.fm.dialog != fmDialogNone {
		t.Fatalf("Dialog %v nach „a“, erwartet Ende (keine weitere Rückfrage)", m.fm.dialog)
	}
	if cfNewCount(dst, "/srv/b/viele") != 30 {
		t.Errorf("am Ziel %d Dateien, erwartet 30", cfNewCount(dst, "/srv/b/viele"))
	}
}

// --- Fall 11: Weg-Anzeige ---

// TestRouteLineInProgressDialog - Der Fortschritt nennt den Weg: bei
// copyRouteLocal die Zeile „Weg: über lokal …“ (Deutsch und Englisch), bei
// copyRouteNone (Lokal -> Lokal) keine. Der Bildschirm bleibt in jeder Größe
// und jedem Farbmodus exakt gefüllt.
func TestRouteLineInProgressDialog(t *testing.T) {
	withColorProfile(t)
	for _, lang := range []Language{LangDeutsch, LangEnglish} {
		for _, route := range []copyRoute{copyRouteLocal, copyRouteNone} {
			p := copyProgress{current: "/home/a/datei.txt", doneFiles: 3, totalFiles: 7, doneBytes: 300, totalBytes: 700, route: route}
			m := progressDialogModel(t, false, p)
			m.language, m.lang = lang, GetTranslations(lang)
			m.termWidth, m.termHeight = 100, 30
			routeText := m.tr(txtFMCopyRouteLocal)
			text := stripANSI(m.View())
			if has := strings.Contains(text, routeText); has != (route == copyRouteLocal) {
				t.Errorf("%s, Weg %d: Weg-Zeile %q vorhanden = %v:\n%s", lang, route, routeText, has, text)
			}
			prefix := strings.SplitN(routeText, ":", 2)[0] + ":"
			if has := strings.Contains(text, prefix); has != (route == copyRouteLocal) {
				t.Errorf("%s, Weg %d: Beginn %q vorhanden = %v", lang, route, prefix, has)
			}
			for theme := range fmThemes {
				m.fm.theme = theme
				for _, size := range [][2]int{{100, 30}, {80, 24}, {40, 12}, {20, 8}} {
					m.termWidth, m.termHeight = size[0], size[1]
					assertScreenSize(t, m)
				}
			}
		}
	}
	// Die beiden Sprachen unterscheiden sich wirklich
	de, en := fileManagerTranslations[LangDeutsch][txtFMCopyRouteLocal], fileManagerTranslations[LangEnglish][txtFMCopyRouteLocal]
	if de == "" || en == "" || de == en {
		t.Errorf("Weg-Text Deutsch %q / Englisch %q", de, en)
	}
}

// TestRouteLineAllLanguages - In allen 41 Sprachen ist die Weg-Zeile
// übersetzt, ohne Platzhalter, und der Fortschritt füllt auch bei kleinem
// Terminal genau den Bildschirm.
func TestRouteLineAllLanguages(t *testing.T) {
	p := copyProgress{current: "/home/a/datei.txt", doneFiles: 3, totalFiles: 7, doneBytes: 300, totalBytes: 700, route: copyRouteLocal}
	for _, opt := range AvailableLanguages {
		m := progressDialogModel(t, false, p)
		m.language, m.lang = opt.Code, GetTranslations(opt.Code)
		text := m.tr(txtFMCopyRouteLocal)
		if text == "" || text == string(txtFMCopyRouteLocal) || strings.Contains(text, "%") {
			t.Errorf("%s: Weg-Text %q", opt.Code, text)
		}
		for _, size := range [][2]int{{80, 24}, {40, 12}, {20, 8}} {
			m.termWidth, m.termHeight = size[0], size[1]
			assertScreenSize(t, m)
		}
	}
}

// TestTransferRouteFor - Lokal -> Lokal hat keinen Weg (keine Leitung
// beteiligt); jede Übertragung mit einem Server (in jeder Richtung, auch
// Server -> Server) läuft „über lokal“.
func TestTransferRouteFor(t *testing.T) {
	local1, _ := newLocalTestFS(t)
	local2, _ := newLocalTestFS(t)
	server1, server2 := newMemFS("/a"), newMemFS("/b")
	cases := []struct {
		name     string
		src, dst remoteFS
		want     copyRoute
	}{
		{"lokal -> lokal", local1, local2, copyRouteNone},
		{"lokal -> lokal (dasselbe)", local1, local1, copyRouteNone},
		{"lokal -> Server", local1, server1, copyRouteLocal},
		{"Server -> lokal", server1, local1, copyRouteLocal},
		{"Server -> Server", server1, server2, copyRouteLocal},
		{"Server -> derselbe Server", server1, server1, copyRouteLocal},
	}
	for _, c := range cases {
		if got := transferRouteFor(c.src, c.dst); got != c.want {
			t.Errorf("%s: Weg %d, erwartet %d", c.name, got, c.want)
		}
	}
}

// TestRouteReportedInProgressEvents - runCopy meldet den Weg im Fortschritt:
// Server -> Server „über lokal“, Lokal -> Lokal keinen. setRoute meldet einen
// Wechsel sofort (für den Teil-Rückfall des Direktwegs), dieselbe Angabe
// noch einmal meldet nichts.
func TestRouteReportedInProgressEvents(t *testing.T) {
	routes := func(src, dst remoteFS, srcDir, dstDir string) map[copyRoute]bool {
		events := make(chan copyEvent, 256)
		req := copyRequest{src: src, dst: dst, srcDir: srcDir, dstDir: dstDir, names: []string{"f.txt"}}
		runCopy(context.Background(), req, events, make(chan copyConflictAnswer, 1))
		close(events)
		seen := map[copyRoute]bool{}
		for ev := range events {
			if ev.progress != nil {
				seen[ev.progress.route] = true
			}
		}
		return seen
	}
	srcMem := newMemFS("/home/a")
	srcMem.addFile("/home/a/f.txt", "x", 0o644, copyTestTime)
	if seen := routes(srcMem, newMemFS("/srv/b"), "/home/a", "/srv/b"); !seen[copyRouteLocal] || seen[copyRouteNone] {
		t.Errorf("Server -> Server: gemeldete Wege %v, erwartet nur Local", seen)
	}

	// Echter Lauf auf der Platte; unter Windows heißen die Pfade des lokalen
	// Fensters anders (/C:/...), dort prüft TestTransferRouteFor die Regel
	if runtime.GOOS != "windows" {
		l1, d1 := newLocalTestFS(t)
		l2, d2 := newLocalTestFS(t)
		if err := os.WriteFile(d1+"/f.txt", []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if seen := routes(l1, l2, d1, d2); seen[copyRouteLocal] || len(seen) == 0 {
			t.Errorf("Lokal -> Lokal: gemeldete Wege %v, erwartet nur keinen Weg", seen)
		}
	}

	// setRoute: Wechsel meldet sofort, gleicher Wert nicht
	events := make(chan copyEvent, 16)
	req := copyRequest{src: srcMem, dst: newMemFS("/srv/b"), srcDir: "/home/a", dstDir: "/srv/b", names: []string{"f.txt"}}
	run, cancel := newCopyRun(context.Background(), req, events, make(chan copyConflictAnswer, 1))
	defer cancel()
	run.setRoute(copyRouteLocal)
	if len(events) != 0 {
		t.Error("setRoute mit unverändertem Weg meldet etwas")
	}
	run.setRoute(copyRouteNone)
	select {
	case ev := <-events:
		if ev.progress == nil || ev.progress.route != copyRouteNone {
			t.Errorf("Meldung nach setRoute = %+v", ev)
		}
	default:
		t.Error("setRoute meldet den Wechsel nicht sofort")
	}
}

// --- Fall 12: Esc kreuzt sich mit einer Rückfrage ---

// TestConflictUIEscCrossesQuestion - Drückt der Nutzer Esc im Fortschritt und
// trifft gleichzeitig eine Rückfrage ein, öffnet sie keinen Dialog: Der
// Abbruch ist gesetzt (cancelling), die Rückfrage wird still mit „abbrechen“
// beantwortet (nie blockieren), es wartet wieder ein Kommando am Kanal.
// Gegenprobe: ohne Esc öffnet dieselbe Meldung die Rückfrage.
func TestConflictUIEscCrossesQuestion(t *testing.T) {
	build := func() (AppModel, *int) {
		m := openCopyManager(t, newCopySource(), newMemFS("/srv/b"))
		cancelled := 0
		m.fm.copy = fmCopyState{
			names: []string{"notiz.txt"}, source: 0,
			events:  make(chan copyEvent, 8),
			answers: make(chan copyConflictAnswer, 1),
			cancel:  func() { cancelled++ },
		}
		m.fm.dialog = fmDialogCopying
		return m, &cancelled
	}
	conflict := func(m AppModel) fmCopyEventMsg {
		return fmCopyEventMsg{session: m.fm.session, event: copyEvent{
			conflict:     "/srv/b/notiz.txt",
			conflictInfo: copyConflictInfo{srcSize: 5, dstSize: 3, srcTime: copyTestTime, dstTime: copyTestTime},
		}}
	}

	// Gegenprobe: ohne Esc öffnet die Rückfrage den Dialog
	m, _ := build()
	updated, cmd := m.Update(conflict(m))
	open := updated.(AppModel)
	if open.fm.dialog != fmDialogOverwrite || open.fm.copy.question != 1 || cmd == nil {
		t.Fatalf("ohne Esc: Dialog %v, Nummer %d - erwartet offene Rückfrage", open.fm.dialog, open.fm.copy.question)
	}
	if len(open.fm.copy.answers) != 0 {
		t.Error("ohne Esc wurde die Rückfrage schon beantwortet")
	}

	// Mit Esc
	m, cancelled := build()
	updated, _ = m.Update(fmKey("esc"))
	m = updated.(AppModel)
	if !m.fm.copy.cancelling || *cancelled != 1 {
		t.Fatalf("nach Esc: cancelling %v, cancel %d-mal aufgerufen", m.fm.copy.cancelling, *cancelled)
	}
	updated, cmd = m.Update(conflict(m))
	m = updated.(AppModel)
	if m.fm.dialog == fmDialogOverwrite {
		t.Fatal("Rückfrage nach Esc als Dialog geöffnet")
	}
	if m.fm.copy.question != 0 {
		t.Errorf("Nummer der Rückfrage = %d, erwartet 0 (nie angezeigt)", m.fm.copy.question)
	}
	if cmd == nil {
		t.Error("kein Kommando: das Ergebnis „abgebrochen“ würde nie abgeholt")
	}
	select {
	case a := <-m.fm.copy.answers:
		if a != copyAnswerAbort {
			t.Errorf("Antwort = %v, erwartet abbrechen", a)
		}
	default:
		t.Error("Rückfrage nach Esc nicht beantwortet (der Vorgang bliebe hängen)")
	}
	// Zweite gekreuzte Rückfrage bei schon belegtem Antwortkanal: kein Blockieren
	m.fm.copy.answers <- copyAnswerAbort
	done := make(chan struct{})
	go func() {
		m.Update(conflict(m))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("zweite gekreuzte Rückfrage blockiert die Oberfläche")
	}
}

// TestConflictUIEscCrossesQuestionRealRun - Mit echtem Vorgang: Esc kommt,
// noch bevor irgendeine Meldung verarbeitet wurde, während der Vorgang schon
// auf eine Rückfrage zusteuert. Gleich in welcher Reihenfolge Rückfrage und
// Abbruch eintreffen: Es erscheint nie ein Rückfragedialog, der Vorgang endet
// mit „abgebrochen“, das Ziel bleibt unverändert. Mehrfach (Wettlauf).
func TestConflictUIEscCrossesQuestionRealRun(t *testing.T) {
	cfFastRefresh(t)
	for run := 0; run < 20; run++ {
		src, dst := newCopySource(), newMemFS("/srv/b")
		dst.addFile("/srv/b/notiz.txt", "alt", 0o644, copyTestTime)
		m, cmd := cfUIStart(t, src, dst, "notiz.txt")
		updated, _ := m.Update(fmKey("esc"))
		m = updated.(AppModel)
		for i := 0; i < 100 && cmd != nil; i++ {
			msg := cfExec(t, cmd)
			ev, ok := msg.(fmCopyEventMsg)
			if !ok {
				t.Fatalf("Lauf %d: unerwartete Nachricht %T", run, msg)
			}
			updated, cmd = m.Update(ev)
			m = updated.(AppModel)
			if m.fm.dialog == fmDialogOverwrite {
				t.Fatalf("Lauf %d: Rückfragedialog nach Esc geöffnet", run)
			}
			if m.fm.dialog == fmDialogNone {
				break
			}
		}
		if m.fm.dialog != fmDialogNone {
			t.Fatalf("Lauf %d: Dialog %v, erwartet Ende", run, m.fm.dialog)
		}
		if m.fm.message != m.tr(txtFMCopyCancelled) {
			t.Fatalf("Lauf %d: Meldung %q, erwartet „abgebrochen“", run, m.fm.message)
		}
		if got, _ := dst.content("/srv/b/notiz.txt"); got != "alt" {
			t.Fatalf("Lauf %d: Ziel verändert: %q", run, got)
		}
		assertNoTempFiles(t, dst)
	}
}
