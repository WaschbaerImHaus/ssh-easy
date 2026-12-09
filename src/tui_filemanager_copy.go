// Paket main - Datei-Manager (MC-Modus): Kopieren (F5), Verschieben (F6)
// und Dialoge
//
// F5 kopiert die markierten Einträge des aktiven Fensters (ohne Markierung
// den Eintrag unter dem Cursor) in das aktuelle Verzeichnis des anderen
// Fensters; F6 verschiebt sie (gleicher Ablauf, fmCopyState.move, danach
// werden beide Fenster neu gelesen). Ablauf in Dialogen wie im mc:
//  1. Bestätigung (Enter = kopieren, Esc/q = abbrechen)
//  2. Fortschritt (Esc = abbrechen; F10 und alle anderen Tasten ruhen)
//  3. Rückfrage, wenn ein Ziel schon existiert (j/n/a/k/u/g, Esc)
//
// Das eigentliche Kopieren läuft als Goroutine (runCopy, filemanager_copy.go)
// und meldet sich über einen Kanal. Es wartet höchstens ein Kommando
// (waitCopyEvent) auf die nächste Meldung.
//
// Rückfrage ohne Stillstand (Build 94, filemanager_conflict.go): Während die
// Rückfrage offen ist, kopiert runCopy im Hintergrund weiter. Am Kanal
// wartet dann KEIN Kommando (sonst gäbe es nach der Antwort zwei Leser, und
// Testhelfer, die Kommandos synchron ausführen, blieben hängen). Stattdessen
// holt ein Zeitgeber (fmCopyRefreshMsg, alle fmCopyQuestionRefresh) den
// Stand aus copyProgressBox; die Rückfrage zeigt ihn mit Balken und der
// Zahl weiterer Rückfragen. Nach der Antwort übernimmt wieder waitCopyEvent.
//
// Der Fortschritt nennt den Weg der Daten („über lokal“ / „über remote“,
// Build 94). Vor dem Start prüft fmStartCopy den Direktweg
// (tui_filemanager_direct.go): Wartedialog, Risikohinweis.
//
// @author Kurt Ingwer
// @date   2026-12-08 16:15
package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// fmDialog ist der gerade offene Dialog des Datei-Managers.
type fmDialog int

const (
	// fmDialogNone - kein Dialog
	fmDialogNone fmDialog = iota
	// fmDialogCopyConfirm - "N Einträge nach … kopieren?"
	fmDialogCopyConfirm
	// fmDialogCopying - Fortschritt
	fmDialogCopying
	// fmDialogOverwrite - "Ziel existiert bereits"
	fmDialogOverwrite
	// fmDialogMkdir - Name des neuen Verzeichnisses (F7)
	fmDialogMkdir
	// fmDialogDeleteConfirm - "… löschen?" (F8)
	fmDialogDeleteConfirm
	// fmDialogDeleting - Fortschritt des Löschens
	fmDialogDeleting
	// fmDialogTheme - Optionen -> Aussehen (Farbmodus)
	fmDialogTheme
	// fmDialogExtensions - Optionen -> Endungen für F9
	fmDialogExtensions
	// fmDialogExtRisk - kräftiger Risikohinweis zu riskanten Endungen
	fmDialogExtRisk
	// fmDialogExtDelete - Endung aus der Liste entfernen? (j/y, n)
	fmDialogExtDelete
	// fmDialogReconnect - Passwort für das Neu-Verbinden nach einem
	// Verbindungsabriss (tui_filemanager_reconnect.go)
	fmDialogReconnect
	// fmDialogFilter - Listenfilter eines Fensters (Build 93,
	// tui_filemanager_filter.go)
	fmDialogFilter
	// fmDialogSelectGroup / fmDialogUnselectGroup - Auswahl per Muster
	// ("+" / "-", Build 93)
	fmDialogSelectGroup
	fmDialogUnselectGroup
	// fmDialogDirectCheck - Vorprüfung der Direktübertragung läuft (Build 94,
	// tui_filemanager_direct.go)
	fmDialogDirectCheck
	// fmDialogDirectRisk - Risikohinweis vor der Direktübertragung (j/y, n, q/Esc)
	fmDialogDirectRisk
)

// Höchstbreite der Dialoge in Zeichen
const fmDialogMaxWidth = 64

// fmCopyEventMsg überbringt eine Meldung des Kopiervorgangs.
type fmCopyEventMsg struct {
	session int
	event   copyEvent
}

// fmCopyQuestionRefresh - so oft holt die offene Rückfrage den Fortschritt
// des weiterlaufenden Kopierens ab (Variable, damit Tests sie ändern können)
var fmCopyQuestionRefresh = 200 * time.Millisecond

// fmCopyRefreshMsg ist der Zeitgeber der offenen Rückfrage (Build 94). Er
// trägt Sitzung und Nummer der Rückfrage; ältere Zeitgeber verfallen.
type fmCopyRefreshMsg struct {
	session  int
	question int
}

// applyFM übernimmt den Fortschritt aus copyProgressBox, solange genau diese
// Rückfrage offen ist, und stellt den nächsten Zeitgeber. Sonst (Antwort
// gegeben, Datei-Manager zu, neue Rückfrage) endet die Kette.
//
// @param m - Modell
// @return tea.Model - Modell mit aktuellem Fortschritt
// @return tea.Cmd - nächster Zeitgeber oder nil
// @date   2026-12-07 12:56
func (msg fmCopyRefreshMsg) applyFM(m AppModel) (tea.Model, tea.Cmd) {
	if m.state != ViewFileManager || msg.session != m.fm.session ||
		m.fm.dialog != fmDialogOverwrite || msg.question != m.fm.copy.question {
		return m, nil
	}
	if p, ok := m.fm.copy.progressBox.load(); ok {
		m.fm.copy.copyProgress = p
	}
	return m, m.fmCopyRefreshCmd()
}

// fmCopyRefreshCmd stellt den Zeitgeber der offenen Rückfrage.
//
// @return tea.Cmd - liefert nach fmCopyQuestionRefresh ein fmCopyRefreshMsg
// @date   2026-12-07 12:56
func (m AppModel) fmCopyRefreshCmd() tea.Cmd {
	msg := fmCopyRefreshMsg{session: m.fm.session, question: m.fm.copy.question}
	return tea.Tick(fmCopyQuestionRefresh, func(time.Time) tea.Msg { return msg })
}

// fmCopyState ist der Zustand eines Kopiervorgangs in der Oberfläche.
type fmCopyState struct {
	// Zu kopierende Namen und Quellseite
	names  []string
	source int
	// Verschieben statt kopieren (F6)
	move bool
	// Letzter gemeldeter Fortschritt
	copyProgress copyProgress
	// Offene Rückfrage
	conflictPath string
	conflictInfo copyConflictInfo
	// Nummer der Rückfrage (Build 94): Zeitgeber älterer Rückfragen verfallen
	question int
	// Esc im Fortschritt gedrückt (Build 94): Eine Rückfrage, die sich mit dem
	// Abbruch kreuzt, wird ohne Dialog mit "abbrechen" beantwortet
	cancelling bool
	// Letzter Fortschritt zum Abholen während einer Rückfrage (Build 94)
	progressBox *copyProgressBox
	// Abbruch, Ereignis- und Antwortkanal der laufenden Kopie
	cancel  context.CancelFunc
	events  chan copyEvent
	answers chan copyConflictAnswer
	// Direktübertragung (Build 94, tui_filemanager_direct.go): Nummer und
	// Abbruch der laufenden Vorprüfung, Plan bis zur Antwort im
	// Risikohinweis, Grund, warum über lokal kopiert wird
	directCheck  int
	directCancel context.CancelFunc
	directPlan   *directPlan
	directReason directReason
	// Gate des Direktwegs Server 1 -> Server 2 (Build 95): Der Vorgang
	// wartet nach dem Erfassen ab der Schwelle auf genau eine Antwort
	// (nil = gleiches Konto bzw. feststehender Grund, kein Gate)
	directGate chan directAnswer
}

// fmSelection liefert die zu bearbeitenden Namen des aktiven Fensters:
// alle markierten, sonst den Eintrag unter dem Cursor (nie "..").
//
// @return []string - Namen (leer = nichts gewählt)
// @date   2026-10-21 21:03
func (m AppModel) fmSelection() []string {
	panel := m.fm.panels[m.fm.active]
	var names []string
	for _, e := range panel.entries {
		if e.marked {
			names = append(names, e.name)
		}
	}
	if len(names) > 0 {
		return names
	}
	if entry, ok := panel.current(); ok && !entry.parent {
		return []string{entry.name}
	}
	return nil
}

// fmOpenCopyConfirm öffnet nach F5 (bzw. F6) die Bestätigung.
//
// @param move - true = verschieben (F6)
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - kein Folgekommando
// @date   2026-10-22 05:17
func (m AppModel) fmOpenCopyConfirm(move bool) (tea.Model, tea.Cmd) {
	source := m.fm.active
	target := m.fm.panels[1-source]
	if m.fm.panels[source].loading || target.loading || target.fs == nil || m.fm.panels[source].fs == nil {
		return m, nil
	}
	// Windows-Laufwerksliste: weder Quelle noch Ziel (F5 auf "C:" würde ein
	// ganzes Laufwerk kopieren, F6 es danach löschen)
	if m.fmInDriveList(source) || m.fmInDriveList(1-source) {
		m.fm.message = m.tr(txtFMDriveList)
		return m, nil
	}
	names := m.fmSelection()
	if len(names) == 0 {
		m.fm.message = m.tr(txtFMNothingSelected)
		return m, nil
	}
	m.fm.copy = fmCopyState{names: names, source: source, move: move}
	m.fm.dialog = fmDialogCopyConfirm
	return m, nil
}

// fmLaunchCopy startet den Kopiervorgang im Hintergrund (Build 94: nach
// der Vorprüfung des Direktwegs, fmStartCopy in tui_filemanager_direct.go).
//
// Mit fmCopyState.directGate (Build 95) entscheidet der Vorgang nach dem
// Erfassen über die Schwelle des Direktwegs.
//
// @param plan - Plan der Direktübertragung (nil = alles über lokal)
// @return tea.Model - Modell mit Fortschrittsdialog
// @return tea.Cmd - wartet auf die erste Meldung
// @date   2026-12-09 14:37
func (m AppModel) fmLaunchCopy(plan *directPlan) (tea.Model, tea.Cmd) {
	src := m.fm.panels[m.fm.copy.source]
	dst := m.fm.panels[1-m.fm.copy.source]
	ctx, cancel := context.WithCancel(context.Background())
	m.fm.copy.cancel = cancel
	m.fm.copy.events = make(chan copyEvent, 64)
	m.fm.copy.answers = make(chan copyConflictAnswer, 1)
	m.fm.copy.copyProgress = copyProgress{scanning: true, route: transferRouteFor(src.fs, dst.fs)}
	m.fm.copy.progressBox = &copyProgressBox{}
	sameHost := fmSameHost(src.conn, dst.conn)
	req := copyRequest{
		src: src.fs, dst: dst.fs,
		srcDir: src.path, dstDir: dst.path,
		names:    m.fm.copy.names,
		sameHost: sameHost,
		// Gleicher Host, Port und Benutzer (Nutzerentscheidung Build 90,
		// auch zwei verschiedene Einträge): F6 darf auf dem Server
		// umbenennen statt kopieren; die Prüfdatei (renameReachesTarget)
		// sichert zusätzlich ab. Anderer Benutzer: kopieren (Besitzer, Rechte)
		sameAccount: fmSameAccount(src.conn, dst.conn),
		move:        m.fm.copy.move,
		// Vom Server auf den PC: Dateien als heruntergeladen kennzeichnen,
		// nur Symlinks innerhalb des kopierten Verzeichnisses
		markDownloads: fmShouldMarkDownloads(src.fs, dst.fs),
		safeLinksOnly: fmUntrustedToLocal(src.fs, dst.fs),
		// Fortschritt für die Anzeige während einer Rückfrage (Build 94)
		progressBox: m.fm.copy.progressBox,
		// Direktübertragung (Build 94); runCopy räumt den Plan auf
		direct: plan,
	}
	if m.fm.copy.directGate != nil {
		// Server 1 -> Server 2 (Build 95): Entscheidung erst nach dem
		// Erfassen (awaitDirect)
		req.directGate = m.fm.copy.directGate
	}
	// Entfernte liegen gebliebene Temp-Dateien ins Log (Build 82)
	if m.sshManager != nil && m.sshManager.logger != nil {
		req.logf = m.sshManager.logger.Info
	}
	go runCopy(ctx, req, m.fm.copy.events, m.fm.copy.answers)
	m.fm.dialog = fmDialogCopying
	return m, m.waitCopyEvent()
}

// fmSameHost prüft, ob zwei Verbindungen auf denselben Server zeigen:
// Host ohne Groß-/Kleinschreibung und ohne Leerraum am Rand, gleicher Port.
//
// @param a - erste Verbindung
// @param b - zweite Verbindung
// @return bool - true = derselbe Server
// @date   2026-11-15 15:03
func fmSameHost(a, b Connection) bool {
	return strings.EqualFold(strings.TrimSpace(a.Host), strings.TrimSpace(b.Host)) && a.Port == b.Port
}

// fmSameAccount prüft, ob zwei Fenster dasselbe Konto nutzen: derselbe
// Server (fmSameHost) und derselbe Benutzer (genau gleich, ohne Leerraum
// am Rand). Der Lokale PC zählt nur mit sich selbst als dasselbe Konto.
//
// @param a - erste Verbindung
// @param b - zweite Verbindung
// @return bool - true = dasselbe Konto (Umbenennen beim Verschieben erlaubt)
// @date   2026-11-15 15:03
func fmSameAccount(a, b Connection) bool {
	if a.ID == fmLocalConnID || b.ID == fmLocalConnID {
		return a.ID == b.ID
	}
	if strings.TrimSpace(a.Host) == "" || strings.TrimSpace(a.User) == "" {
		return false
	}
	return fmSameHost(a, b) && strings.TrimSpace(a.User) == strings.TrimSpace(b.User)
}

// waitCopyEvent wartet auf die nächste Meldung des Kopiervorgangs.
//
// @return tea.Cmd - Kommando, das fmCopyEventMsg liefert
// @date   2026-10-21 21:03
func (m AppModel) waitCopyEvent() tea.Cmd {
	events := m.fm.copy.events
	session := m.fm.session
	return func() tea.Msg {
		return fmCopyEventMsg{session: session, event: <-events}
	}
}

// handleFMCopyEvent verarbeitet eine Meldung des Kopiervorgangs. Bei einer
// Rückfrage endet das Warten am Kanal; bis zur Antwort holt ein Zeitgeber
// den weiterlaufenden Fortschritt (Build 94). Fortschrittsmeldungen, die
// älter sind als der angezeigte Stand (copyProgress.seq), werden verworfen
// (2026-12-08). Ein Angebot des Direktwegs (directOffer, Build 95) öffnet
// die Vorprüfung (fmDirectOffered).
//
// @param msg - Meldung
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - nächstes Warten, Zeitgeber, Vorprüfung bzw. Neuladen des Zielfensters
// @date   2026-12-09 14:37
func (m AppModel) handleFMCopyEvent(msg fmCopyEventMsg) (tea.Model, tea.Cmd) {
	if msg.session != m.fm.session || m.state != ViewFileManager {
		return m, nil
	}
	event := msg.event
	switch {
	case event.progress != nil:
		// Ältere Stände verwerfen (2026-12-08): Während einer Rückfrage
		// kam der Stand aus copyProgressBox, im Kanal warten danach noch
		// ältere Meldungen - sonst spränge der Balken zurück
		if event.progress.seq >= m.fm.copy.copyProgress.seq {
			m.fm.copy.copyProgress = *event.progress
		}
		return m, m.waitCopyEvent()
	case event.conflict != "":
		if m.fm.copy.cancelling {
			// Rückfrage kreuzte sich mit Esc: nicht mehr anzeigen, der
			// Vorgang meldet sich gleich mit "abgebrochen" (nie blockieren)
			select {
			case m.fm.copy.answers <- copyAnswerAbort:
			default:
			}
			return m, m.waitCopyEvent()
		}
		m.fm.dialog = fmDialogOverwrite
		m.fm.copy.conflictPath = event.conflict
		m.fm.copy.conflictInfo = event.conflictInfo
		m.fm.copy.question++
		return m, m.fmCopyRefreshCmd()
	case event.directOffer != nil:
		// Auftrag über der Schwelle (Build 95): Vorprüfung und Hinweis;
		// bis zur Antwort am Gate wartet niemand am Kanal
		return m.fmDirectOffered()
	case event.result != nil:
		return m.fmFinishCopy(*event.result)
	}
	return m, m.waitCopyEvent()
}

// fmFinishCopy schließt den Dialog, meldet das Ergebnis und liest das
// Zielfenster neu ein. Beim Kopieren wird die Markierung vollständig
// kopierter Einträge aufgehoben; beim Verschieben wird auch die Quelle neu
// gelesen, nicht vollständig verschobene Einträge bleiben markiert.
// Konnte das Ziel Zeit/Rechte nicht setzen, hängt ein Hinweis mit der
// Anzahl an (attrFailures, seit 2026-12-08; auch nach Abbruch).
//
// @param result - Ergebnis
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Neuladen der Fenster
// @date   2026-12-08 11:26
func (m AppModel) fmFinishCopy(result copyResult) (tea.Model, tea.Cmd) {
	if m.fm.copy.cancel != nil {
		m.fm.copy.cancel()
	}
	m.fm.dialog = fmDialogNone
	cancelled, errorsText, doneText := txtFMCopyCancelled, txtFMCopyErrors, txtFMCopyDone
	if m.fm.copy.move {
		cancelled, errorsText, doneText = txtFMMoveCancelled, txtFMMoveErrors, txtFMMoveDone
	}
	switch {
	case result.cancelled:
		m.fm.message = m.tr(cancelled)
		if result.directInterrupted {
			// Esc während rsync (Build 94): ehrlich sagen, dass schon
			// Übertragenes am Ziel liegt (gezählt wird nicht)
			m.fm.message += " · " + m.tr(txtFMDirectCancelledKept)
		}
	case len(result.failures) > 0:
		m.fm.message = fmt.Sprintf(m.tr(errorsText), len(result.failures), m.fmDescribeFailure(result.failures[0]))
	case m.fm.copy.move && result.renamed > 0:
		// Mit Umbenennen verschoben: Dateizahl und Größe sagen nichts (es
		// wurde nichts übertragen) - die obersten Einträge nennen, auch wenn
		// ein Teil kopiert wurde
		if len(result.copiedNames) == 1 {
			m.fm.message = fmt.Sprintf(m.tr(txtFMMoveDoneOne), sanitizeFileName(result.copiedNames[0]))
		} else {
			m.fm.message = fmt.Sprintf(m.tr(txtFMMoveDoneEntries), len(result.copiedNames))
		}
	default:
		m.fm.message = fmt.Sprintf(m.tr(doneText), result.files, formatSizeWithUnit(result.bytes))
	}
	if !result.cancelled {
		// Anteile je Weg und Grund für „über lokal“ (Build 94)
		m.fm.message += m.fmDirectSummary(result)
	}
	if result.attrFailures > 0 {
		// Zeit/Rechte vom Ziel verweigert (Bugfix 2026-12-08): kein
		// Fehler, die Daten sind kopiert - aber nicht mehr still
		m.fm.message += " · " + fmt.Sprintf(m.tr(txtFMCopyAttrFailed), result.attrFailures)
	}

	// Zielfenster neu einlesen, Cursor auf dem bisherigen Eintrag lassen
	source := m.fm.copy.source
	focus, cursor := m.fmPanelFocus(1 - source)
	reloadTarget := m.fmReloadPanel(1-source, focus, cursor, m.fmRemainingMarks(1-source, nil))
	if m.fm.copy.move {
		// Quelle hat sich verändert: ebenfalls neu einlesen
		focus, cursor = m.fmPanelFocus(source)
		reloadSource := m.fmReloadPanel(source, focus, cursor, m.fmRemainingMarks(source, result.copiedNames))
		return m, tea.Batch(reloadTarget, reloadSource)
	}

	// Markierung der vollständig kopierten Einträge aufheben
	panel := &m.fm.panels[source]
	copied := map[string]bool{}
	for _, name := range result.copiedNames {
		copied[name] = true
	}
	for i := range panel.entries {
		if copied[panel.entries[i].name] {
			panel.entries[i].marked = false
		}
	}
	return m, reloadTarget
}

// fmDescribeFailure formuliert einen Kopierfehler für die Meldung.
//
// @param f - Fehler
// @return string - Text (bereinigt, ohne Steuerzeichen)
// @date   2026-10-26 21:15
func (m AppModel) fmDescribeFailure(f copyFailure) string {
	p := sanitizeFileName(f.path)
	switch {
	case errors.Is(f.err, errTargetTypeMismatch):
		return fmt.Sprintf(m.tr(txtFMErrTargetType), p)
	case errors.Is(f.err, errSameFile):
		return fmt.Sprintf(m.tr(txtFMErrSameFile), p)
	case errors.Is(f.err, errMoveCheckFailed):
		return fmt.Sprintf(m.tr(txtFMErrMoveCheck), p)
	case errors.Is(f.err, errUnsafeName):
		return fmt.Sprintf(m.tr(txtFMErrUnsafeName), p)
	case errors.Is(f.err, errCannotProtect):
		return fmt.Sprintf(m.tr(txtFMErrCannotProtect), p)
	case errors.Is(f.err, errCopyLimit):
		return fmt.Sprintf(m.tr(txtFMErrCopyLimit), p, copyMaxEntries, copyMaxDepth)
	case errors.Is(f.err, errMoveIntoItself):
		return fmt.Sprintf(m.tr(txtFMErrIntoItself), p)
	case errors.Is(f.err, errDeleteRace):
		return fmt.Sprintf(m.tr(txtFMErrDeleteRace), p)
	case errors.Is(f.err, errUnsafeSymlink):
		return fmt.Sprintf(m.tr(txtFMErrUnsafeLink), p)
	case errors.Is(f.err, errConnectionLost):
		return fmt.Sprintf(m.tr(txtFMErrConnectionLost), p)
	}
	return p + ": " + sanitizeFileName(f.err.Error())
}

// handleFMDialogKeys verarbeitet Tasten, solange ein Dialog offen ist.
// Alle übrigen Tasten (auch F10) ruhen.
//
// @param msg - Tastendruck
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Folgekommando
// @date   2026-12-07 12:56
func (m AppModel) handleFMDialogKeys(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch m.fm.dialog {
	case fmDialogMkdir:
		return m.handleFMMkdirKeys(msg)
	case fmDialogReconnect:
		return m.handleFMReconnectKeys(msg)
	case fmDialogFilter, fmDialogSelectGroup, fmDialogUnselectGroup:
		return m.handleFMPatternKeys(msg)
	case fmDialogDeleteConfirm, fmDialogDeleting:
		return m.handleFMDeleteKeys(key)
	case fmDialogTheme, fmDialogExtensions, fmDialogExtRisk, fmDialogExtDelete:
		return m.handleFMOptionKeys(msg)
	case fmDialogDirectCheck, fmDialogDirectRisk:
		return m.handleFMDirectKeys(key)
	case fmDialogCopyConfirm:
		switch key {
		case "enter":
			return m.fmStartCopy()
		case "esc", "q":
			m.fm.dialog = fmDialogNone
		}
	case fmDialogCopying:
		if key == "esc" && m.fm.copy.cancel != nil {
			// Die Kopie meldet sich mit "abgebrochen" zurück; das wartende
			// Kommando holt diese Meldung ab
			m.fm.copy.cancelling = true
			m.fm.copy.cancel()
		}
	case fmDialogOverwrite:
		answers := map[string]copyConflictAnswer{
			"j": copyAnswerOverwrite, "y": copyAnswerOverwrite,
			"n":   copyAnswerSkip,
			"a":   copyAnswerOverwriteAll,
			"k":   copyAnswerSkipAll,
			"u":   copyAnswerOverwriteNewer,
			"g":   copyAnswerOverwriteLarger,
			"esc": copyAnswerAbort,
		}
		answer, ok := answers[key]
		if !ok {
			return m, nil
		}
		m.fm.copy.answers <- answer
		if answer == copyAnswerAbort {
			m.fm.copy.cancel()
		}
		m.fm.dialog = fmDialogCopying
		// Während der Rückfrage wartete niemand am Kanal: jetzt wieder genau
		// ein Kommando (der Zeitgeber verfällt, weil der Dialog zu ist)
		return m, m.waitCopyEvent()
	}
	return m, nil
}

// --- Darstellung der Dialoge ---

// fmDialogLines liefert Titel, Textzeilen und Tastenhilfe des offenen Dialogs.
//
// @param inner - Innenbreite des Dialogs
// @return string - Titel
// @return []string - Inhalt (je Zeile höchstens inner breit)
// @return string - Tastenhilfe (wird umbrochen)
// @date   2026-12-08 16:15
func (m AppModel) fmDialogLines(inner int) (string, []string, string) {
	c := m.fm.copy
	title, confirmOne, confirmMany, confirmHelp := txtFMCopyTitle, txtFMCopyConfirmOne, txtFMCopyConfirmMany, txtFMConfirmHelp
	if c.move {
		title, confirmOne, confirmMany, confirmHelp = txtFMMoveTitle, txtFMMoveConfirmOne, txtFMMoveConfirmMany, txtFMMoveConfirmHelp
	}
	switch m.fm.dialog {
	case fmDialogMkdir, fmDialogDeleteConfirm, fmDialogDeleting:
		return m.fmOpsDialogLines(inner)
	case fmDialogTheme, fmDialogExtensions, fmDialogExtRisk, fmDialogExtDelete:
		return m.fmOptionDialogLines(inner)
	case fmDialogReconnect:
		return m.fmReconnectDialogLines(inner)
	case fmDialogFilter, fmDialogSelectGroup, fmDialogUnselectGroup:
		return m.fmPatternDialogLines(inner)
	case fmDialogDirectCheck, fmDialogDirectRisk:
		return m.fmDirectDialogLines(inner)
	case fmDialogCopyConfirm:
		target := m.fm.panels[1-c.source].title()
		text := fmt.Sprintf(m.tr(confirmMany), len(c.names), target)
		if len(c.names) == 1 {
			text = fmt.Sprintf(m.tr(confirmOne), sanitizeFileName(c.names[0]), target)
		}
		return m.tr(title), wrapText(text, inner), m.tr(confirmHelp)
	case fmDialogCopying:
		p := c.copyProgress
		if p.scanning {
			// Dateien UND Verzeichnisse zählen: bei vielen leeren
			// Verzeichnissen stünde die Dateizahl sonst scheinbar still
			return m.tr(title), wrapText(fmt.Sprintf(m.tr(txtFMCopyScanned), p.totalFiles, p.totalDirs), inner), m.tr(txtFMCancelHelp)
		}
		if p.removingDirs {
			// Verschieben: leere Quellverzeichnisse werden gelöscht
			lines := append(wrapText(fmt.Sprintf(m.tr(txtFMMoveCleanup), p.removedDirs, p.removeTotal), inner),
				progressBar(int64(p.removedDirs), int64(p.removeTotal), max(inner-5, 0))+fmt.Sprintf(" %3d%%", fmPercent(int64(p.removedDirs), int64(p.removeTotal))))
			return m.tr(title), lines, m.tr(txtFMCancelHelp)
		}
		if p.verifying {
			// Gegenprobe des Direktwegs (2026-12-08): Weg, geprüfte von
			// gesamten Verzeichnissen, Balken - sonst stünde der Dialog bei
			// 30.000 Verzeichnissen bis zu einer Minute still auf 100 %
			lines := append(m.fmRouteLines(p.route, inner), wrapText(fmt.Sprintf(m.tr(txtFMDirectVerifying), p.verifiedDirs, p.verifyTotal), inner)...)
			lines = append(lines, progressBar(int64(p.verifiedDirs), int64(p.verifyTotal), max(inner-5, 0))+fmt.Sprintf(" %3d%%", fmPercent(int64(p.verifiedDirs), int64(p.verifyTotal))))
			return m.tr(title), lines, m.tr(txtFMCancelHelp)
		}
		// Weg der Daten (Build 94), darunter laufende Datei (bzw. „Server
		// erstellt die Dateiliste“), Zähler, Balken
		current := fitWidthLeft(sanitizeFileName(p.current), inner)
		if p.listing && p.current == "" {
			current = fitWidthLeft(m.tr(txtFMCopyRouteListing), inner)
		}
		lines := append(m.fmRouteLines(p.route, inner), current)
		lines = append(lines, m.fmProgressLines(p, inner)...)
		return m.tr(title), lines, m.tr(txtFMCancelHelp)
	case fmDialogOverwrite:
		lines := wrapText(sanitizeFileName(c.conflictPath), inner)
		if len(lines) > 2 {
			// Lange Pfade: das Ende ist wichtiger als der Anfang
			lines = []string{fitWidthLeft(sanitizeFileName(c.conflictPath), inner)}
		}
		info := c.conflictInfo
		// Beschriftungen und Größen gleich breit, damit die Werte untereinanderstehen
		srcLabel, dstLabel := m.tr(txtFMSource), m.tr(txtFMTarget)
		labelWidth := max(ansi.StringWidth(srcLabel), ansi.StringWidth(dstLabel))
		srcSize, dstSize := formatSizeWithUnit(info.srcSize), formatSizeWithUnit(info.dstSize)
		sizeWidth := max(len(srcSize), len(dstSize))
		lines = append(lines,
			fitWidth(srcLabel, labelWidth)+" "+fitRight(srcSize, sizeWidth)+"  "+formatFMTime(info.srcTime),
			fitWidth(dstLabel, labelWidth)+" "+fitRight(dstSize, sizeWidth)+"  "+formatFMTime(info.dstTime),
		)
		// Im Hintergrund wird weiterkopiert (Build 94): Stand und Zahl der
		// danach wartenden Rückfragen - aber nur, wenn der Kasten samt
		// Tastenhilfe dann noch auf den Bildschirm passt (die Tasten sind
		// wichtiger; renderDialogBoxWith kürzt sonst ausgerechnet die Hilfe)
		help := m.tr(txtFMOverwriteHelp)
		extra := append([]string{""}, m.fmProgressLines(c.copyProgress, inner)...)
		if n := c.copyProgress.queuedConflicts; n > 0 {
			extra = append(extra, wrapText(fmt.Sprintf(m.tr(txtFMOverwriteQueued), n), inner)...)
		}
		// Rahmen oben/unten, Inhalt, Leerzeile vor der Hilfe, Hilfe
		needed := 2 + len(lines) + len(extra) + 1 + len(wrapHelp(help, inner))
		if m.termHeight <= 0 || needed <= m.termHeight {
			lines = append(lines, extra...)
		}
		return m.tr(txtFMOverwriteTitle), lines, help
	}
	return "", nil, ""
}

// fmProgressLines liefert Zählerzeile und Balken des Kopierfortschritts
// (Fortschrittsdialog und Rückfrage, Build 94).
//
// @param p - Stand
// @param inner - Innenbreite des Dialogs
// @return []string - zwei Zeilen
// @date   2026-12-07 12:56
func (m AppModel) fmProgressLines(p copyProgress, inner int) []string {
	done, total := p.doneBytes, p.totalBytes
	if total == 0 {
		done, total = int64(p.doneFiles), int64(p.totalFiles)
	}
	return []string{
		fmt.Sprintf(m.tr(txtFMCopyProgress), p.doneFiles, p.totalFiles, formatSizeWithUnit(p.doneBytes), formatSizeWithUnit(p.totalBytes)),
		progressBar(done, total, max(inner-5, 0)) + fmt.Sprintf(" %3d%%", fmPercent(done, total)),
	}
}

// fmRouteLines liefert die Zeile(n) „Weg: …“ des Fortschritts (Build 94);
// ohne Weg (Lokal -> Lokal) keine. Über lokal zwischen zwei Servern folgt
// der kurze Grund, warum nicht direkt (fmDirectReasonLines).
//
// @param route - Weg der Daten
// @param inner - Innenbreite des Dialogs
// @return []string - umbrochener Text oder nil
// @date   2026-12-07 13:20
func (m AppModel) fmRouteLines(route copyRoute, inner int) []string {
	switch route {
	case copyRouteLocal:
		return append(wrapText(m.tr(txtFMCopyRouteLocal), inner), m.fmDirectReasonLines(m.fm.copy.directReason, inner)...)
	case copyRouteRemote:
		return wrapText(m.tr(txtFMCopyRouteRemote), inner)
	case copyRouteServer:
		return wrapText(m.tr(txtFMCopyRouteServer), inner)
	}
	return nil
}

// fmPercent liefert den Anteil done/total in Prozent (0-100; total 0 = 100).
// Kommazahl statt done*100: kein Überlauf bei absurden Größen.
//
// @param done - erledigt
// @param total - gesamt
// @return int - Prozent
// @date   2026-11-13 09:08
func fmPercent(done, total int64) int {
	if total <= 0 {
		return 100
	}
	return int(math.Min(math.Max(float64(done)/float64(total), 0), 1) * 100)
}

// renderFMDialogBox rendert den offenen Dialog als Kasten.
//
// @param st - Stile des Farbmodus
// @param width - Bildschirmbreite
// @param height - Bildschirmhöhe
// @return []string - Zeilen des Kastens (alle gleich breit)
// @return int - Breite des Kastens
// @date   2026-10-21 21:03
func (m AppModel) renderFMDialogBox(st fmStyles, width, height int) ([]string, int) {
	boxWidth := dialogBoxWidth(width)
	inner := max(boxWidth-4, 1)
	title, content, help := m.fmDialogLines(inner)
	if m.fm.dialog == fmDialogExtRisk || m.fm.dialog == fmDialogDirectRisk {
		// Warnung: Kasten in der Meldungsfarbe (klassisch weiß auf rot)
		return renderDialogBoxWith(st.message, st.message, boxWidth, height, title, content, help), boxWidth
	}
	return renderDialogBox(st, boxWidth, height, title, content, help), boxWidth
}

// dialogBoxWidth liefert die Breite eines Dialogkastens für die Bildschirmbreite.
//
// @param width - Bildschirmbreite
// @return int - Kastenbreite
// @date   2026-10-21 21:35
func dialogBoxWidth(width int) int {
	boxWidth := min(width-4, fmDialogMaxWidth)
	if boxWidth < 12 {
		boxWidth = min(width, 12)
	}
	return boxWidth
}

// renderDialogBox zeichnet einen Dialogkasten (Rahmen mit Titel, Inhalt,
// Leerzeile, umbrochene Tastenhilfe). Zu hohe Kästen werden gekürzt.
//
// @param st - Stile des Farbmodus
// @param boxWidth - Breite des Kastens
// @param height - Bildschirmhöhe
// @param title - Titel
// @param content - Inhaltszeilen (höchstens boxWidth-4 breit)
// @param help - Tastenhilfe
// @return []string - Zeilen des Kastens
// @date   2026-10-21 21:35
func renderDialogBox(st fmStyles, boxWidth, height int, title string, content []string, help string) []string {
	return renderDialogBoxWith(st.dialog, st.dialogTitle, boxWidth, height, title, content, help)
}

// renderDialogBoxWith zeichnet einen Dialogkasten mit eigenen Stilen
// (z. B. Warnung in der Meldungsfarbe).
//
// @param box - Stil von Rahmen und Inhalt
// @param titleStyle - Stil des Titels
// @param boxWidth - Breite des Kastens
// @param height - Bildschirmhöhe
// @param title - Titel
// @param content - Inhaltszeilen
// @param help - Tastenhilfe
// @return []string - Zeilen des Kastens
// @date   2026-10-22 07:50
func renderDialogBoxWith(box, titleStyle lipgloss.Style, boxWidth, height int, title string, content []string, help string) []string {
	inner := max(boxWidth-4, 1)
	row := func(text string) string {
		return box.Render("│ " + fitWidth(text, inner) + " │")
	}
	titleText := fitWidthLeft(" "+title+" ", max(boxWidth-2, 0))
	fill := max(boxWidth-2-ansi.StringWidth(titleText), 0)
	lines := []string{box.Render("┌"+strings.Repeat("─", fill/2)) + titleStyle.Render(titleText) +
		box.Render(strings.Repeat("─", fill-fill/2)+"┐")}
	for _, line := range content {
		lines = append(lines, row(line))
	}
	lines = append(lines, row(""))
	for _, line := range wrapHelp(help, inner) {
		lines = append(lines, row(line))
	}
	lines = append(lines, box.Render("└"+strings.Repeat("─", max(boxWidth-2, 0))+"┘"))

	// Zu hoch für das Terminal: Mitte kürzen, Rahmen behalten
	if len(lines) > height && height >= 2 {
		lines = append(lines[:height-1], lines[len(lines)-1])
	}
	return lines
}

// overlayDialog legt den Dialog mittig über die Bildschirmzeilen.
//
// @param lines - Bildschirmzeilen (werden verändert)
// @param box - Zeilen des Kastens
// @param boxWidth - Breite des Kastens
// @param width - Bildschirmbreite
// @date   2026-10-21 21:03
func overlayDialog(lines, box []string, boxWidth, width int) {
	overlayAt(lines, box, boxWidth, max((len(lines)-len(box))/2, 0), max((width-boxWidth)/2, 0), width)
}

// overlayAt legt einen Kasten an eine feste Stelle über die
// Bildschirmzeilen (z. B. aufgeklapptes Menü unter seinem Titel).
//
// @param lines - Bildschirmzeilen (werden verändert)
// @param box - Zeilen des Kastens
// @param boxWidth - Breite des Kastens
// @param top - oberste Zeile
// @param left - linke Spalte
// @param width - Bildschirmbreite
// @date   2026-11-13 09:08
func overlayAt(lines, box []string, boxWidth, top, left, width int) {
	for i, boxLine := range box {
		y := top + i
		if y >= len(lines) {
			break
		}
		before := ansi.Truncate(lines[y], left, "")
		before += strings.Repeat(" ", max(left-ansi.StringWidth(before), 0))
		after := ansi.TruncateLeft(lines[y], left+boxWidth, "")
		if want := ansi.StringWidth(lines[y]) - left - boxWidth; want >= 0 && ansi.StringWidth(after) > want {
			// Breites Zeichen (z. B. CJK) an der rechten Schnittkante: halb
			// vom Kasten verdeckt - durch ein Leerzeichen ersetzen, sonst
			// wird die Zeile eine Spalte zu breit
			after = " " + ansi.TruncateLeft(lines[y], left+boxWidth+1, "")
		}
		line := before + boxLine + after
		// Breite Zeichen an den Schnittkanten: auf volle Breite auffüllen
		line += strings.Repeat(" ", max(width-ansi.StringWidth(line), 0))
		lines[y] = line
	}
}

// wrapText bricht einen Text an Leerzeichen auf die Breite um; zu lange
// Wörter werden hart getrennt.
//
// @param text - Text
// @param width - Höchstbreite
// @return []string - Zeilen
// @date   2026-10-21 21:03
func wrapText(text string, width int) []string {
	if width <= 0 {
		return nil
	}
	var lines []string
	current := ""
	for _, word := range strings.Fields(text) {
		for ansi.StringWidth(word) > width {
			if current != "" {
				lines = append(lines, current)
				current = ""
			}
			part := ansi.Truncate(word, width, "")
			if part == "" {
				// Einzelnes Zeichen breiter als die Zeile: trotzdem weiterkommen
				_, size := utf8.DecodeRuneInString(word)
				part = word[:size]
			}
			lines = append(lines, part)
			word = word[len(part):]
		}
		switch {
		case current == "":
			current = word
		case ansi.StringWidth(current)+1+ansi.StringWidth(word) <= width:
			current += " " + word
		default:
			lines = append(lines, current)
			current = word
		}
	}
	if current != "" {
		lines = append(lines, current)
	}
	return lines
}

// wrapHelp verteilt eine Tastenhilfe ("a: x  b: y  …", Einträge durch zwei
// Leerzeichen getrennt) auf Zeilen, ohne Einträge zu zerreißen.
//
// @param help - Tastenhilfe
// @param width - Höchstbreite
// @return []string - Zeilen
// @date   2026-10-21 21:03
func wrapHelp(help string, width int) []string {
	var lines []string
	current := ""
	for _, item := range strings.Split(strings.TrimSpace(help), "  ") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		switch {
		case current == "":
			current = item
		case ansi.StringWidth(current)+2+ansi.StringWidth(item) <= width:
			current += "  " + item
		default:
			lines = append(lines, current)
			current = item
		}
	}
	if current != "" {
		lines = append(lines, current)
	}
	return lines
}

// progressBar zeichnet einen Fortschrittsbalken aus █ und ░.
//
// @param done - Erledigt
// @param total - Gesamt (0 = fertig)
// @param width - Breite in Zeichen
// @return string - Balken
// @date   2026-10-21 21:03
func progressBar(done, total int64, width int) string {
	if width <= 0 {
		return ""
	}
	filled := width
	if total > 0 {
		// Kommazahl statt done*width: kein Überlauf, Ergebnis immer in [0, width]
		ratio := math.Min(math.Max(float64(done)/float64(total), 0), 1)
		filled = min(max(int(ratio*float64(width)), 0), width)
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}
