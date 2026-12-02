// Paket main - Datei-Manager (MC-Modus): automatisches Neueinlesen und
// Abfrage des freien Platzes (Build 93)
//
// Nutzerwunsch 2026-11-30: "je nach verbindungsgeschwindigkeit und
// verzeichnisgröße periodisch die dateiliste aktualisieren ohne die
// position des cursors zu verändern." Schalter "Automatisch neu einlesen"
// im Menü Optionen, Standard an (Nutzerentscheidung 2026-12-01; gespeichert
// als AppConfig.FileManagerAutoRefreshOff).
//
// Ablauf je Fenster (beide Fenster, im Ein-Fenster-Modus das eine):
//   - Eine Kette von Zeitgebern (fmAutoTickMsg) mit Generationsnummer
//     (fmAutoState.tickGen). Gestartet wird sie, wenn die Fensteransicht
//     erscheint (fmAutoArmMsg) bzw. der Schalter eingeschaltet wird; eine
//     neue Kette macht die alte ungültig. Nach dem Schließen des
//     Datei-Managers (neue Sitzungsnummer) gibt es keinen Tick mehr.
//   - Intervall: 10 x gemessene Lesedauer d (ReadDir + Symlink-Prüfung),
//     mindestens 5 s, höchstens 60 s. d > 15 s: für dieses Verzeichnis aus,
//     bis es von Hand eingelesen wird. Der nächste Tick wird erst geplant,
//     wenn das Ergebnis da ist.
//   - Pause, solange ein Dialog, Menü, Betrachter oder Editor offen ist
//     oder das Fenster von Hand eingelesen wird: Der Tick tut dann nichts
//     und plant sich neu - spätestens ein Intervall nach dem Schließen
//     wird wieder gelesen.
//   - Eigenes Lesekommando OHNE Neuverbinden und ohne Passwortdialog
//     (fmReadPanelCmd verbindet neu und darf hier nicht benutzt werden).
//     Abriss: einmal "Verbindung unterbrochen", danach ruht das
//     Neueinlesen für das Fenster bis zum nächsten Einlesen von Hand
//     (Strg+R/Enter verbinden wie bisher). Andere Lesefehler: einmal eine
//     Meldung, die alte Liste bleibt, kein Verzeichniswechsel.
//   - panel.loading wird NICHT gesetzt (sonst wären Enter/F3-F8 gesperrt);
//     stattdessen trägt jedes Einlesen eine Nummer (readSeq). Ergebnisse
//     mit älterer Nummer, anderem Pfad oder während einer Pause werden
//     verworfen.
//   - Erfolg: Cursorregel (applyRefresh), Filter, Abfrage des freien
//     Platzes. Keine Meldung wird gelöscht, nichts in die Konfiguration
//     geschrieben (rememberFMPath entfällt).
//
// Testbarkeit: Der Start der Kette ist ein sofort fertiges Kommando
// (fmAutoArmMsg). Erst dessen Verarbeitung plant den ersten Zeitgeber -
// Testhelfer, die Kommandos synchron ausführen und unbekannte Nachrichten
// verwerfen, warten so nie auf einen Zeitgeber.
//
// Routing: Alle Nachrichten dieser Datei erfüllen fmAsyncMsg; tui.go
// leitet sie mit einem einzigen Fall weiter.
//
// @author Kurt Ingwer
// @date   2026-12-02 19:15
package main

import (
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// fmAsyncMsg ist eine Hintergrundnachricht des Datei-Managers, die sich
// selbst auf das Modell anwendet (Build 93). tui.go leitet jede solche
// Nachricht an applyFM weiter.
type fmAsyncMsg interface {
	// applyFM verarbeitet die Nachricht im Modell
	applyFM(m AppModel) (tea.Model, tea.Cmd)
}

// Grenzen des automatischen Neueinlesens (Variablen, damit Tests sie
// verkleinern können)
var (
	// Intervall = fmAutoFactor x Lesedauer, begrenzt auf [min, max]
	fmAutoFactor      = 10
	fmAutoMinInterval = 5 * time.Second
	fmAutoMaxInterval = 60 * time.Second
	// Längere Lesedauer: automatisches Neueinlesen für dieses Verzeichnis aus
	fmAutoMaxRead = 15 * time.Second
)

// fmAutoState ist der Zustand des automatischen Neueinlesens eines Fensters.
type fmAutoState struct {
	// Generation der Zeitgeber-Kette (ältere Ticks werden verworfen)
	tickGen int
	// Nummer des zuletzt gestarteten Einlesens (von Hand oder automatisch)
	readSeq int
	// Nummer des laufenden automatischen Einlesens (0 = keins)
	autoSeq int
	// Gemessene Dauer des letzten Einlesens
	lastRead time.Duration
	// Für dieses Verzeichnis aus (zu langsam oder Verbindung unterbrochen)
	// bis zum nächsten Einlesen von Hand
	off bool
	// Fehler des automatischen Einlesens schon gemeldet (nur einmal)
	errShown bool
}

// fmAutoArmMsg startet die Zeitgeber-Ketten (sofort fertiges Kommando).
type fmAutoArmMsg struct {
	session int
}

// fmAutoTickMsg ist ein Zeitgeber des automatischen Neueinlesens.
type fmAutoTickMsg struct {
	session int
	side    int
	gen     int
}

// fmAutoReadMsg ist das Ergebnis eines automatischen Einlesens.
type fmAutoReadMsg struct {
	session int
	side    int
	gen     int
	seq     int
	path    string
	entries []fmEntry
	err     error
	// Verbindung beim Lesen verloren (bzw. schon vorher als verloren bekannt)
	lost bool
	// Dauer von ReadDir + Symlink-Prüfung
	elapsed time.Duration
}

// fmSpaceMsg ist das Ergebnis einer Abfrage des freien Platzes.
type fmSpaceMsg struct {
	session int
	side    int
	seq     int
	path    string
	space   fmSpace
	ok      bool
	// Verbindungsnummer des Fensters beim Start der Abfrage
	conn int
}

// applyFM leitet die Nachricht an handleFMAutoArm weiter.
func (msg fmAutoArmMsg) applyFM(m AppModel) (tea.Model, tea.Cmd) { return m.handleFMAutoArm(msg) }

// applyFM leitet die Nachricht an handleFMAutoTick weiter.
func (msg fmAutoTickMsg) applyFM(m AppModel) (tea.Model, tea.Cmd) { return m.handleFMAutoTick(msg) }

// applyFM leitet die Nachricht an handleFMAutoRead weiter.
func (msg fmAutoReadMsg) applyFM(m AppModel) (tea.Model, tea.Cmd) { return m.handleFMAutoRead(msg) }

// applyFM leitet die Nachricht an handleFMSpace weiter.
func (msg fmSpaceMsg) applyFM(m AppModel) (tea.Model, tea.Cmd) { return m.handleFMSpace(msg) }

// fmAutoInterval liefert den Abstand zum nächsten automatischen Einlesen:
// fmAutoFactor x Lesedauer, mindestens fmAutoMinInterval, höchstens
// fmAutoMaxInterval.
//
// @param d - gemessene Lesedauer
// @return time.Duration - Intervall
// @date   2026-12-01 20:20
func fmAutoInterval(d time.Duration) time.Duration {
	if d < 0 {
		d = 0
	}
	interval := fmAutoMaxInterval
	// Überlauf vermeiden: nur multiplizieren, wenn das Ergebnis passt
	if d <= fmAutoMaxInterval/time.Duration(max(fmAutoFactor, 1)) {
		interval = d * time.Duration(max(fmAutoFactor, 1))
	}
	return min(max(interval, fmAutoMinInterval), fmAutoMaxInterval)
}

// beginRead vermerkt ein Einlesen von Hand (Enter, Strg+R, Neuladen nach
// Kopieren/Löschen/Anlegen): Das Fenster gilt als ladend, und ein noch
// laufendes automatisches Einlesen ist damit veraltet.
//
// @date   2026-12-01 20:20
func (p *filePanel) beginRead() {
	p.loading = true
	p.auto.readSeq++
}

// noteManualRead übernimmt die Lesedauer eines Einlesens von Hand und
// schaltet das automatische Neueinlesen für das Verzeichnis wieder ein
// (aus bleibt es nur, wenn auch dieses Einlesen zu lange dauerte).
//
// @param elapsed - gemessene Lesedauer
// @date   2026-12-01 20:20
func (p *filePanel) noteManualRead(elapsed time.Duration) {
	p.auto.lastRead = elapsed
	p.auto.off = elapsed > fmAutoMaxRead
	p.auto.errShown = false
}

// fmAutoArmCmd liefert das Kommando, das die Zeitgeber-Ketten startet
// (sofort fertig, ohne zu warten).
//
// @return tea.Cmd - Kommando mit fmAutoArmMsg
// @date   2026-12-01 20:20
func (m AppModel) fmAutoArmCmd() tea.Cmd {
	session := m.fm.session
	return func() tea.Msg { return fmAutoArmMsg{session: session} }
}

// handleFMAutoArm startet für jedes verbundene Fenster eine neue
// Zeitgeber-Kette (ältere Ketten werden dadurch ungültig). Bei
// ausgeschaltetem Schalter oder veralteter Sitzung passiert nichts.
//
// @param msg - Startnachricht
// @return tea.Model - Modell mit neuen Generationsnummern
// @return tea.Cmd - erste Zeitgeber
// @date   2026-12-01 20:20
func (m AppModel) handleFMAutoArm(msg fmAutoArmMsg) (tea.Model, tea.Cmd) {
	if msg.session != m.fm.session || m.fm.autoRefreshOff {
		return m, nil
	}
	var cmds []tea.Cmd
	for side := range m.fm.panels {
		if m.fm.panels[side].fs == nil {
			continue
		}
		m.fm.panels[side].auto.tickGen++
		cmds = append(cmds, m.fmAutoTickCmd(side, m.fm.panels[side].auto.tickGen))
	}
	return m, tea.Batch(cmds...)
}

// fmAutoStop macht alle Zeitgeber-Ketten ungültig (Schalter aus).
//
// @date   2026-12-01 20:20
func (m *AppModel) fmAutoStop() {
	for side := range m.fm.panels {
		m.fm.panels[side].auto.tickGen++
	}
}

// fmAutoTickCmd plant den nächsten Zeitgeber eines Fensters im Abstand
// fmAutoInterval(letzte Lesedauer).
//
// @param side - Seite
// @param gen - Generation der Kette
// @return tea.Cmd - Zeitgeber
// @date   2026-12-01 20:20
func (m AppModel) fmAutoTickCmd(side, gen int) tea.Cmd {
	session := m.fm.session
	interval := fmAutoInterval(m.fm.panels[side].auto.lastRead)
	return tea.Tick(interval, func(time.Time) tea.Msg {
		return fmAutoTickMsg{session: session, side: side, gen: gen}
	})
}

// fmAutoPaused meldet, ob das automatische Neueinlesen eines Fensters
// gerade ruhen muss: andere Ansicht, Dialog (auch Kopieren, Löschen,
// Passwort), Menü, Betrachter, Editor oder ein Einlesen von Hand.
//
// @param side - Seite
// @return bool - true = jetzt nicht lesen
// @date   2026-12-01 20:20
func (m AppModel) fmAutoPaused(side int) bool {
	return m.state != ViewFileManager || m.fm.dialog != fmDialogNone || m.fm.menuOpen ||
		m.fm.viewing || m.fm.editing || m.fm.panels[side].loading
}

// handleFMAutoTick verarbeitet einen Zeitgeber: veraltet (Sitzung,
// Generation) oder Schalter aus -> Kette endet; Pause, "aus" oder noch
// laufendes Lesen -> neu planen; sonst automatisch einlesen (der nächste
// Tick folgt erst nach dem Ergebnis).
//
// @param msg - Zeitgeber
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Lesekommando, neuer Zeitgeber oder nil
// @date   2026-12-01 20:20
func (m AppModel) handleFMAutoTick(msg fmAutoTickMsg) (tea.Model, tea.Cmd) {
	if msg.session != m.fm.session || msg.side < 0 || msg.side >= len(m.fm.panels) || m.fm.autoRefreshOff {
		return m, nil
	}
	panel := &m.fm.panels[msg.side]
	if msg.gen != panel.auto.tickGen || panel.fs == nil {
		return m, nil
	}
	if m.fmAutoPaused(msg.side) || panel.auto.off || panel.auto.autoSeq != 0 {
		return m, m.fmAutoTickCmd(msg.side, msg.gen)
	}
	panel.auto.readSeq++
	panel.auto.autoSeq = panel.auto.readSeq
	return m, m.fmAutoReadCmd(msg.side, msg.gen, panel.auto.readSeq)
}

// fmAutoReadCmd liest das Verzeichnis eines Fensters im Hintergrund -
// ohne Neuverbinden und ohne Passwortdialog. Ist die Verbindung schon als
// verloren bekannt, wird gar nicht gelesen.
//
// @param side - Seite
// @param gen - Generation der Kette
// @param seq - Nummer dieses Einlesens
// @return tea.Cmd - Kommando mit fmAutoReadMsg
// @date   2026-12-01 20:20
func (m AppModel) fmAutoReadCmd(side, gen, seq int) tea.Cmd {
	panel := m.fm.panels[side]
	fsys, dir, session := panel.fs, panel.path, m.fm.session
	return func() tea.Msg {
		msg := fmAutoReadMsg{session: session, side: side, gen: gen, seq: seq, path: dir}
		if fsConnectionLost(fsys) {
			msg.err, msg.lost = errConnectionLost, true
			return msg
		}
		start := time.Now()
		msg.entries, msg.err = readPanelDir(fsys, dir)
		msg.elapsed = time.Since(start)
		if msg.err != nil && fsLostAfter(fsys, msg.err) {
			msg.lost = true
		}
		return msg
	}
}

// handleFMAutoRead übernimmt das Ergebnis eines automatischen Einlesens
// (siehe Dateikopf). Veraltete Ergebnisse (andere Nummer, anderer Pfad,
// Pause) werden verworfen; die Kette läuft weiter, solange ihre
// Generation gültig ist.
//
// @param msg - Ergebnis
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - nächster Zeitgeber und ggf. Platzabfrage
// @date   2026-12-01 20:20
func (m AppModel) handleFMAutoRead(msg fmAutoReadMsg) (tea.Model, tea.Cmd) {
	if msg.session != m.fm.session || msg.side < 0 || msg.side >= len(m.fm.panels) {
		return m, nil
	}
	panel := &m.fm.panels[msg.side]
	if panel.auto.autoSeq == msg.seq {
		panel.auto.autoSeq = 0
	}
	chain := msg.gen == panel.auto.tickGen && !m.fm.autoRefreshOff
	if msg.seq != panel.auto.readSeq || msg.path != panel.path || panel.fs == nil || m.fmAutoPaused(msg.side) {
		return m, m.fmAutoNext(msg.side, msg.gen, chain)
	}
	switch {
	case msg.lost:
		// Kein Neuverbinden: einmal melden, dann ruhen bis Strg+R/Enter
		panel.auto.off = true
		if !panel.auto.errShown {
			panel.auto.errShown = true
			m.fm.message = fmt.Sprintf(m.tr(txtFMAutoConnLost), sanitizeFileName(panel.conn.Name))
		}
		return m, m.fmAutoNext(msg.side, msg.gen, chain)
	case msg.err != nil:
		// Alte Liste bleibt, kein Verzeichniswechsel, nur einmal melden
		if !panel.auto.errShown {
			panel.auto.errShown = true
			m.fm.message = m.fmDirError(msg.path, msg.err)
		}
		return m, m.fmAutoNext(msg.side, msg.gen, chain)
	}
	panel.auto.errShown = false
	panel.auto.lastRead = msg.elapsed
	panel.auto.off = msg.elapsed > fmAutoMaxRead
	panel.applyRefresh(msg.entries, m.fmVisibleRows())
	spaceCmd := m.fmSpaceCmd(msg.side)
	return m, tea.Batch(m.fmAutoNext(msg.side, msg.gen, chain), spaceCmd)
}

// fmAutoNext plant den nächsten Zeitgeber, wenn die Kette noch gilt.
//
// @param side - Seite
// @param gen - Generation
// @param chain - Kette noch gültig?
// @return tea.Cmd - Zeitgeber oder nil
// @date   2026-12-01 20:20
func (m AppModel) fmAutoNext(side, gen int, chain bool) tea.Cmd {
	if !chain {
		return nil
	}
	return m.fmAutoTickCmd(side, gen)
}

// fmSpaceCmd startet die Abfrage des freien Platzes eines Fensters, wenn
// sein Dateisystem das kann und keine Abfrage läuft. In der
// Windows-Laufwerksliste gibt es keine Anzeige.
//
// @param side - Seite
// @return tea.Cmd - Kommando mit fmSpaceMsg oder nil
// @date   2026-12-01 20:20
func (m *AppModel) fmSpaceCmd(side int) tea.Cmd {
	panel := &m.fm.panels[side]
	if panel.fs == nil || panel.space.busy {
		return nil
	}
	if _, ok := panel.fs.(spaceReporter); !ok {
		return nil
	}
	if panelIsDriveList(panel.fs, panel.path) {
		panel.space.clear()
		return nil
	}
	panel.space.busy = true
	panel.space.seq++
	fsys, dir, seq, conn, session := panel.fs, panel.path, panel.space.seq, panel.space.conn, m.fm.session
	return func() tea.Msg {
		space, ok := fmQueryFreeSpace(fsys, dir)
		return fmSpaceMsg{session: session, side: side, seq: seq, path: dir, space: space, ok: ok, conn: conn}
	}
}

// handleFMSpace übernimmt das Ergebnis einer Platzabfrage. Gehört es zu
// einem anderen Pfad (das Fenster hat inzwischen gewechselt) oder zu einer
// alten Verbindung (inzwischen neu verbunden, Review 2026-12-02), wird es
// verworfen und für den aktuellen Stand neu gefragt.
//
// @param msg - Ergebnis
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - neue Abfrage oder nil
// @date   2026-12-02 19:15
func (m AppModel) handleFMSpace(msg fmSpaceMsg) (tea.Model, tea.Cmd) {
	if msg.session != m.fm.session || msg.side < 0 || msg.side >= len(m.fm.panels) {
		return m, nil
	}
	panel := &m.fm.panels[msg.side]
	if msg.seq != panel.space.seq {
		return m, nil
	}
	panel.space.busy = false
	if msg.path != panel.path || msg.conn != panel.space.conn {
		return m, m.fmSpaceCmd(msg.side)
	}
	panel.space.value, panel.space.ok, panel.space.path = msg.space, msg.ok, msg.path
	return m, nil
}
