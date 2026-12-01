// Paket main - Datei-Manager (MC-Modus): Betrachter (F3)
//
// F3 auf einer Datei öffnet einen bildschirmfüllenden Betrachter wie im mc.
// Die Datei wird per SFTP geladen (höchstens fmViewMaxBytes, sonst gekürzt
// mit Hinweis). Der Inhalt kommt vom Server und ist nicht vertrauenswürdig:
// Steuerzeichen und unsichtbare Formatzeichen werden zu "?", Tabs zu
// Leerzeichen - so kann eine Datei das Terminal nicht steuern.
//
// Tasten wie im mc-Betrachter (unten als F-Tasten-Leiste): F1 Hilfe,
// F2 Zeilenumbruch an/aus (ohne Umbruch ←/→ waagerecht), F3/F10 Beenden,
// F4 Hex/Text, F5 Gehe zu (Zeile bzw. Offset), F6 Suchen mit regulärem
// Ausdruck, F7 Suchen, n weitersuchen, F9 lokal mit dem Standardprogramm
// öffnen (filemanager_open.go); dazu ↑/↓, Bild↑/Bild↓, Pos1/Ende,
// q und Esc. Binärdaten (NUL-Bytes) erscheinen automatisch als Hex-Ansicht.
// Reguläre Ausdrücke nutzen Gos RE2 (lineare Laufzeit, kein Hängen durch
// bösartige Muster).
//
// Aufbereiten der Zeilen (prepareViewLine, zellsichere Anzeige) läuft im
// Lade-Befehl, nicht im Update: bei 16 MiB dauerte es bis zu 3 s, Esc
// wirkte solange nicht. Esc bricht das Aufbereiten ab (fmViewer.stop).
// Gesucht wird in den Rohzeilen (fmViewer.raw), angezeigt werden die
// bereinigten (fmViewer.lines) - sonst fände "कि" nichts, weil die
// Anzeige daraus "क?" macht.
//
// @author Kurt Ingwer
// @date   2026-12-01 16:05
package main

import (
	"bytes"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// fmViewMaxBytes - höchstens so viel wird geladen (Variable für Tests).
var fmViewMaxBytes int64 = 16 << 20

// fmViewTabWidth - Tabulatorabstand in der Textansicht
const fmViewTabWidth = 8

// fmViewScrollStep - so viele Zeichen springen ←/→ ohne Umbruch
const fmViewScrollStep = 8

// fmPrompt ist die gerade offene Eingabezeile des Betrachters.
type fmPrompt int

const (
	// fmPromptNone - keine Eingabe offen
	fmPromptNone fmPrompt = iota
	// fmPromptGoto - Gehe zu Zeile/Offset (F5)
	fmPromptGoto
	// fmPromptSearch - Suchen (F7)
	fmPromptSearch
	// fmPromptRegex - Suchen mit regulärem Ausdruck (F6)
	fmPromptRegex
)

// fmViewer ist der Zustand des Betrachters.
type fmViewer struct {
	// Anzeigename (user@host:/pfad) und Dateiname (bereinigt)
	title, name string
	// Originalname, Pfad und Dateisystem (für F9 "mit Standardprogramm öffnen")
	rawName, remotePath string
	fs                  remoteFS
	// Geladene Bytes und ob die Datei länger war
	data      []byte
	truncated bool
	// Dateigröße laut Server
	size int64
	// Aufbereitete Textzeilen (Anzeige), dieselben Zeilen roh (Suche) und
	// die breiteste Zeile (Zellen)
	lines    []string
	raw      []string
	maxWidth int
	// Läuft das Laden noch? stop bricht das Aufbereiten im Lade-Befehl ab
	// (Esc), wird mit ihm geteilt
	loading bool
	stop    *atomic.Bool
	// Hex-Ansicht bzw. Zeilenumbruch
	hex, wrap bool
	// Textansicht: erste sichtbare Zeile und Umbruchstück darin
	top, topSub int
	// Textansicht ohne Umbruch: waagerechte Verschiebung in Zellen
	left int
	// Hex-Ansicht: erste sichtbare Zeile
	hexTop int
	// Offene Eingabezeile und ihr Feld; inputFresh = Vorbelegung noch
	// unberührt (das erste getippte Zeichen ersetzt sie, wie im mc)
	prompt     fmPrompt
	input      textinput.Model
	inputFresh bool
	// Letzte Suche (Text bzw. regulärer Ausdruck) und letzter Treffer
	// (Zeile in der Textansicht, Byte in der Hex-Ansicht; -1 = keiner)
	query       string
	regex       bool
	matchLine   int
	matchOffset int
	// Meldung in der unteren Zeile (bis zum nächsten Tastendruck)
	message string
	// Hilfe (F1) sichtbar?
	showHelp bool
	// F9 bei riskanter Endung: Rückfrage offen, lokaler Name und Endung
	confirmOpen  bool
	confirmLocal string
	confirmExt   string
}

// fmViewLoadedMsg überbringt die geladene und schon aufbereitete Datei.
type fmViewLoadedMsg struct {
	session, seq int
	data         []byte
	size         int64
	truncated    bool
	err          error
	// Aufbereitete Zeilen (Anzeige), Rohzeilen (Suche), breiteste Zeile
	lines, raw []string
	maxWidth   int
}

// fmOpenViewer öffnet den Betrachter für den Eintrag unter dem Cursor.
// Verzeichnisse und ".." verhalten sich wie Enter (wie im mc).
//
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Laden im Hintergrund
// @date   2026-10-21 21:36
func (m AppModel) fmOpenViewer() (tea.Model, tea.Cmd) {
	panel := m.fm.panels[m.fm.active]
	entry, ok := panel.current()
	if !ok || panel.fs == nil || panel.loading {
		return m, nil
	}
	if entry.dir {
		return m.fmEnter()
	}
	filePath := path.Join(panel.path, entry.name)
	m.fm.viewSeq++
	m.fm.viewing = true
	stop := new(atomic.Bool)
	m.fm.view = fmViewer{
		title:       panel.location(filePath),
		name:        sanitizeFileName(entry.name),
		rawName:     entry.name,
		remotePath:  filePath,
		fs:          panel.fs,
		loading:     true,
		stop:        stop,
		wrap:        true,
		matchLine:   -1,
		matchOffset: -1,
	}
	fsys, session, seq := panel.fs, m.fm.session, m.fm.viewSeq
	return m, func() tea.Msg {
		msg := loadViewData(fsys, filePath, session, seq)
		if msg.err == nil {
			// Aufbereiten hier (Goroutine des Befehls), nicht im Update
			msg.raw, msg.lines, msg.maxWidth = splitViewLines(msg.data, stop)
		}
		return msg
	}
}

// loadViewData liest eine Datei bis zur Größengrenze.
//
// @param fsys - Dateisystem
// @param filePath - Pfad (Symlinks auf Dateien werden beim Öffnen verfolgt)
// @param session - Sitzungsnummer
// @param seq - Nummer des Betrachters
// @return fmViewLoadedMsg - Ergebnis
// @date   2026-10-21 21:24
func loadViewData(fsys remoteFS, filePath string, session, seq int) fmViewLoadedMsg {
	msg := fmViewLoadedMsg{session: session, seq: seq}
	reader, err := fsys.OpenRead(filePath)
	if err != nil {
		msg.err = err
		return msg
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, fmViewMaxBytes+1))
	if err != nil {
		msg.err = err
		return msg
	}
	if int64(len(data)) > fmViewMaxBytes {
		data = data[:fmViewMaxBytes]
		msg.truncated = true
	}
	msg.data = data
	msg.size = int64(len(data))
	if info, err := fsys.Stat(filePath); err == nil && info.Size() >= 0 {
		msg.size = info.Size()
	}
	return msg
}

// handleFMViewLoaded übernimmt die geladene, schon aufbereitete Datei
// (Zeilen und Breite kommen aus dem Lade-Befehl). Ergebnisse eines
// geschlossenen oder älteren Betrachters werden verworfen.
//
// @param msg - Ergebnis
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - kein Folgekommando
// @date   2026-12-01 16:05
func (m AppModel) handleFMViewLoaded(msg fmViewLoadedMsg) (tea.Model, tea.Cmd) {
	if msg.session != m.fm.session || msg.seq != m.fm.viewSeq || !m.fm.viewing || !m.fm.view.loading {
		return m, nil
	}
	if msg.err != nil {
		m.fm.viewing = false
		m.fm.message = fmt.Sprintf(m.tr(txtFMErrView), m.fm.view.name, sanitizeFileName(msg.err.Error()))
		m.fm.view = fmViewer{}
		return m, nil
	}
	v := &m.fm.view
	v.loading = false
	v.data = msg.data
	v.size = msg.size
	v.truncated = msg.truncated
	v.hex = looksBinary(msg.data)
	v.lines, v.raw, v.maxWidth = msg.lines, msg.raw, msg.maxWidth
	return m, nil
}

// handleFMViewerKeys verarbeitet Tasten im Betrachter. Beenden während des
// Ladens bricht das Aufbereiten im Lade-Befehl ab.
//
// @param msg - Tastendruck
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Folgekommando (Cursor-Blinken der Eingabezeile)
// @date   2026-12-01 16:05
func (m AppModel) handleFMViewerKeys(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	v := &m.fm.view
	// Rückfrage "wirklich lokal öffnen?": nur j/y öffnet (Enter nicht)
	if v.confirmOpen {
		switch msg.String() {
		case "j", "y":
			v.confirmOpen = false
			return m.fmStartOpenExternal(v.confirmLocal)
		case "n", "esc", "q":
			v.confirmOpen = false
		}
		return m, nil
	}
	// Hilfe: eine beliebige Taste schließt sie
	if v.showHelp {
		v.showHelp = false
		return m, nil
	}
	if v.prompt != fmPromptNone {
		return m.handleFMViewerPrompt(msg)
	}
	v.message = ""
	switch msg.String() {
	case "q", "esc", "f3", "f10":
		if v.stop != nil {
			v.stop.Store(true)
		}
		m.fm.viewing = false
		m.fm.view = fmViewer{}
		return m, nil
	}
	if v.loading {
		return m, nil
	}
	width, height := m.fmScreenSize()
	rows := max(height-2, 1)
	switch msg.String() {
	case "f1":
		v.showHelp = true
	case "f2":
		v.wrap = !v.wrap
		v.topSub, v.left = 0, 0
	case "f4":
		v.hex = !v.hex
	case "f5":
		return m, v.openPrompt(fmPromptGoto)
	case "f6":
		return m, v.openPrompt(fmPromptRegex)
	case "f7":
		return m, v.openPrompt(fmPromptSearch)
	case "f9":
		return m.fmOpenExternal()
	case "n":
		if v.query != "" {
			v.search(width, true, m.tr)
		}
	case "up", "k":
		v.scroll(-1, width, rows)
	case "down", "j":
		v.scroll(1, width, rows)
	case "pgup":
		v.scroll(-rows, width, rows)
	case "pgdown":
		v.scroll(rows, width, rows)
	case "home":
		v.top, v.topSub, v.left, v.hexTop = 0, 0, 0, 0
	case "end":
		v.toEnd(width, rows)
	case "left":
		v.left = max(v.left-fmViewScrollStep, 0)
	case "right":
		if !v.wrap && !v.hex {
			v.left = min(v.left+fmViewScrollStep, max(v.maxWidth-width, 0))
		}
	}
	return m, nil
}

// fmOpenExternalMsg meldet das Ergebnis von F9 (herunterladen + öffnen).
type fmOpenExternalMsg struct {
	session, seq int
	err          error
}

// fmOpenExternal lädt die angezeigte Datei herunter und öffnet sie mit dem
// Standardprogramm des Rechners (siehe filemanager_open.go). Ausführbare
// Typen und zu große Dateien werden abgelehnt.
//
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Herunterladen + Öffnen im Hintergrund
// @date   2026-10-22 00:37
func (m AppModel) fmOpenExternal() (tea.Model, tea.Cmd) {
	v := &m.fm.view
	if v.fs == nil {
		return m, nil
	}
	if v.size > fmOpenMaxBytes {
		v.message = fmt.Sprintf(m.tr(txtFMOpenTooLarge), formatSizeWithUnit(fmOpenMaxBytes))
		return m, nil
	}
	local := localOpenName(v.rawName)
	ext, blocked := blockedOpenExtension(local, m.fmOpenAllowed())
	if blocked {
		// Ohne Endung den Namen nennen, sonst die Endung
		if ext == "" || ext == "." {
			ext = v.name
		}
		v.message = fmt.Sprintf(m.tr(txtFMOpenBlocked), sanitizeFileName(ext))
		return m, nil
	}
	if !allowedOpenExtensions[ext] {
		// Selbst erlaubte, riskante Endung: vor dem Öffnen nachfragen
		v.confirmOpen, v.confirmLocal, v.confirmExt = true, local, ext
		return m, nil
	}
	return m.fmStartOpenExternal(local)
}

// fmStartOpenExternal lädt die Datei herunter und öffnet sie (nach allen
// Prüfungen bzw. der Bestätigung der Rückfrage).
//
// @param local - sicherer lokaler Name
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Herunterladen + Öffnen im Hintergrund
// @date   2026-10-22 07:50
func (m AppModel) fmStartOpenExternal(local string) (tea.Model, tea.Cmd) {
	v := &m.fm.view
	v.message = fmt.Sprintf(m.tr(txtFMOpenDownloading), v.name)
	fsys, remotePath, session, seq := v.fs, v.remotePath, m.fm.session, m.fm.viewSeq
	return m, func() tea.Msg {
		path, err := downloadForOpen(fsys, remotePath, local)
		if err == nil {
			err = externalOpener(path)
		}
		return fmOpenExternalMsg{session: session, seq: seq, err: err}
	}
}

// handleFMOpenExternal zeigt das Ergebnis von F9 an.
//
// @param msg - Ergebnis
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - kein Folgekommando
// @date   2026-10-22 00:37
func (m AppModel) handleFMOpenExternal(msg fmOpenExternalMsg) (tea.Model, tea.Cmd) {
	if msg.session != m.fm.session || msg.seq != m.fm.viewSeq || !m.fm.viewing {
		return m, nil
	}
	v := &m.fm.view
	switch {
	case msg.err == errOpenTooLarge:
		v.message = fmt.Sprintf(m.tr(txtFMOpenTooLarge), formatSizeWithUnit(fmOpenMaxBytes))
	case msg.err != nil:
		v.message = fmt.Sprintf(m.tr(txtFMErrOpen), v.name, sanitizeFileName(msg.err.Error()))
	default:
		v.message = fmt.Sprintf(m.tr(txtFMOpenDone), v.name)
	}
	return m, nil
}

// openPrompt öffnet eine Eingabezeile (Suchen ist mit dem letzten Begriff
// vorbelegt, wie im mc).
//
// @param kind - Art der Eingabe
// @return tea.Cmd - Cursor-Blinken
// @date   2026-10-21 21:36
func (v *fmViewer) openPrompt(kind fmPrompt) tea.Cmd {
	v.prompt = kind
	v.input = textinput.New()
	v.input.Prompt = ""
	v.input.CharLimit = 256
	v.inputFresh = false
	if kind != fmPromptGoto && v.query != "" && v.regex == (kind == fmPromptRegex) {
		v.input.SetValue(v.query)
		v.inputFresh = true
	}
	v.input.Focus()
	return textinput.Blink
}

// handleFMViewerPrompt verarbeitet Tasten in der Eingabezeile: Enter führt
// aus, Esc bricht ab (q ist hier ein normales Zeichen).
//
// @param msg - Tastendruck
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Folgekommando der Eingabezeile
// @date   2026-10-21 21:36
func (m AppModel) handleFMViewerPrompt(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	v := &m.fm.view
	switch msg.String() {
	case "esc":
		v.prompt = fmPromptNone
		return m, nil
	case "enter":
		kind, value := v.prompt, strings.TrimSpace(v.input.Value())
		v.prompt = fmPromptNone
		if value == "" {
			return m, nil
		}
		width, _ := m.fmScreenSize()
		if kind == fmPromptGoto {
			v.gotoPosition(value, width, m.tr)
			return m, nil
		}
		v.query, v.regex = value, kind == fmPromptRegex
		v.matchLine, v.matchOffset = -1, -1
		v.search(width, false, m.tr)
		return m, nil
	}
	// Erstes getipptes Zeichen bzw. Rücktaste ersetzt die Vorbelegung
	if v.inputFresh && (msg.Type == tea.KeyRunes || msg.Type == tea.KeyBackspace) {
		v.input.SetValue("")
		if msg.Type == tea.KeyBackspace {
			v.inputFresh = false
			return m, nil
		}
	}
	v.inputFresh = false
	var cmd tea.Cmd
	v.input, cmd = v.input.Update(msg)
	return m, cmd
}

// gotoPosition springt zu einer Zeile (Text) bzw. einem Offset (Hex,
// dezimal oder mit 0x).
//
// @param value - Eingabe
// @param width - Bildschirmbreite
// @param tr - Übersetzungsfunktion
// @date   2026-10-21 21:36
func (v *fmViewer) gotoPosition(value string, width int, tr func(textKey) string) {
	if v.hex {
		offset, err := strconv.ParseInt(value, 0, 64)
		if err != nil || offset < 0 {
			v.message = fmt.Sprintf(tr(txtFMBadNumber), sanitizeFileName(value))
			return
		}
		v.hexTop = int(min(offset, int64(len(v.data)))) / hexBytesPerRow(width)
		return
	}
	line, err := strconv.Atoi(value)
	if err != nil || line < 1 {
		v.message = fmt.Sprintf(tr(txtFMBadNumber), sanitizeFileName(value))
		return
	}
	v.top, v.topSub = min(line-1, max(len(v.lines)-1, 0)), 0
}

// search sucht den letzten Suchbegriff (ohne Groß-/Kleinschreibung) ab der
// aktuellen Position bzw. hinter dem letzten Treffer (next) und zeigt den
// Treffer oben an. In der Hex-Ansicht wird in den Rohdaten gesucht, in der
// Textansicht je Zeile erst roh, dann in der Anzeige (matchViewLine).
//
// @param width - Bildschirmbreite
// @param next - hinter dem letzten Treffer weitersuchen
// @param tr - Übersetzungsfunktion
// @date   2026-12-01 16:05
func (v *fmViewer) search(width int, next bool, tr func(textKey) string) {
	var re *regexp.Regexp
	if v.regex {
		var err error
		if re, err = regexp.Compile("(?i)" + v.query); err != nil {
			v.message = fmt.Sprintf(tr(txtFMBadRegex), sanitizeFileName(err.Error()))
			return
		}
	}
	notFound := fmt.Sprintf(tr(txtFMNotFound), sanitizeFileName(v.query))

	if v.hex {
		start := v.hexTop * hexBytesPerRow(width)
		if next && v.matchOffset >= 0 {
			start = v.matchOffset + 1
		}
		if start >= len(v.data) {
			v.message = notFound
			return
		}
		var index int
		if re != nil {
			loc := re.FindIndex(v.data[start:])
			index = -1
			if loc != nil {
				index = loc[0]
			}
		} else {
			index = bytes.Index(bytes.ToLower(v.data[start:]), bytes.ToLower([]byte(v.query)))
		}
		if index < 0 {
			v.message = notFound
			return
		}
		v.matchOffset = start + index
		v.hexTop = v.matchOffset / hexBytesPerRow(width)
		return
	}

	start := v.top
	if next && v.matchLine >= 0 {
		start = v.matchLine + 1
	}
	lowerQuery := strings.ToLower(v.query)
	for i := start; i < len(v.lines); i++ {
		visual := v.matchViewLine(i, re, lowerQuery)
		if visual < 0 {
			continue
		}
		v.matchLine = i
		v.top, v.topSub = i, 0
		if !v.wrap {
			// Treffer waagerecht sichtbar machen
			v.left = max(0, min(visual-width/3, max(v.maxWidth-width, 0)))
		}
		return
	}
	v.message = notFound
}

// matchViewLine sucht in Zeile i und liefert die Anzeigespalte (Zellen in
// der bereinigten Zeile) des Treffers. Erst in der Rohzeile: Die Anzeige
// ersetzt Zeichen mit uneindeutiger Breite durch "?" ("कि" -> "क?",
// Herz + U+FE0F -> "❤?", Hangul-Jamo werden Silben), dort fände die Suche den
// eingegebenen Text nicht mehr. Die Spalte ergibt sich aus der Breite des
// bereinigten Zeilenanfangs vor dem Treffer. Danach in der Anzeigezeile -
// so finden Leerzeichen weiter auch Tabs, "?" weiter ersetzte Zeichen.
// Hervorgehoben wird ohnehin die ganze Zeile (matchLine).
//
// @param i - Zeilennummer
// @param re - regulärer Ausdruck oder nil (dann lowerQuery)
// @param lowerQuery - Suchbegriff in Kleinbuchstaben
// @return int - Anzeigespalte des Treffers; -1 = kein Treffer
// @date   2026-12-01 16:05
func (v *fmViewer) matchViewLine(i int, re *regexp.Regexp, lowerQuery string) int {
	line := v.lines[i]
	if i < len(v.raw) {
		raw := v.raw[i]
		if column := findInLine(raw, re, lowerQuery); column >= 0 {
			_, visual := prepareViewLineWidth(raw[:column])
			return visual
		}
		if raw == line {
			// Anzeige unverändert (häufigster Fall): nicht zweimal suchen
			return -1
		}
	}
	if column := findInLine(line, re, lowerQuery); column >= 0 {
		return ansi.StringWidth(line[:column])
	}
	return -1
}

// findInLine sucht ohne Groß-/Kleinschreibung (bzw. per regulärem
// Ausdruck) und liefert die Byte-Position im ORIGINAL der Zeile.
//
// @param line - Zeile
// @param re - regulärer Ausdruck oder nil
// @param lowerQuery - Suchbegriff in Kleinbuchstaben
// @return int - Byte-Position; -1 = kein Treffer
// @date   2026-12-01 16:05
func findInLine(line string, re *regexp.Regexp, lowerQuery string) int {
	if re != nil {
		if loc := re.FindStringIndex(line); loc != nil {
			return loc[0]
		}
		return -1
	}
	index := strings.Index(strings.ToLower(line), lowerQuery)
	if index < 0 {
		return -1
	}
	return lowerToOriginalOffset(line, index)
}

// lowerToOriginalOffset rechnet eine Byte-Position in strings.ToLower(s)
// auf s zurück. Kleinbuchstaben können anders lang sein (z. B. U+023A
// 2 Bytes -> U+2C65 3 Bytes, ungültiges UTF-8 -> U+FFFD 3 Bytes).
//
// @param s - Original
// @param lowerIndex - Position im Kleinbuchstaben-Text
// @return int - Position in s (am Zeichenanfang)
// @date   2026-12-01 16:05
func lowerToOriginalOffset(s string, lowerIndex int) int {
	lowered := 0
	for i := 0; i < len(s); {
		if lowered >= lowerIndex {
			return i
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r < utf8.RuneSelf {
			lowered++
		} else {
			lowered += utf8.RuneLen(unicode.ToLower(r))
		}
		i += size
	}
	return len(s)
}

// scroll bewegt die Ansicht um delta Bildschirmzeilen; am Ende bleibt die
// letzte Bildschirmseite voll.
//
// @param delta - Zeilen (negativ = nach oben)
// @param width - Bildschirmbreite
// @param rows - sichtbare Zeilen
// @date   2026-10-21 21:24
func (v *fmViewer) scroll(delta, width, rows int) {
	if v.hex {
		total := hexRowCount(len(v.data), hexBytesPerRow(width))
		v.hexTop = min(max(v.hexTop+delta, 0), max(total-rows, 0))
		return
	}
	if !v.wrap {
		v.top = min(max(v.top+delta, 0), max(len(v.lines)-rows, 0))
		v.topSub = 0
		return
	}
	for ; delta < 0; delta++ {
		if v.topSub > 0 {
			v.topSub--
		} else if v.top > 0 {
			v.top--
			v.topSub = len(segmentLine(v.lines[v.top], width)) - 1
		}
	}
	for ; delta > 0 && !v.atEnd(width, rows); delta-- {
		if v.topSub+1 < len(segmentLine(v.lines[v.top], width)) {
			v.topSub++
		} else if v.top+1 < len(v.lines) {
			v.top++
			v.topSub = 0
		}
	}
}

// toEnd springt ans Ende, sodass die letzte Bildschirmseite voll ist.
// Im Umbruch-Modus vom letzten Stück aus rückwärts - nicht Zeile für
// Zeile von vorn (bei großen Dateien zu langsam).
//
// @param width - Bildschirmbreite
// @param rows - sichtbare Zeilen
// @date   2026-10-21 21:24
func (v *fmViewer) toEnd(width, rows int) {
	if v.hex || !v.wrap {
		v.scroll(len(v.data)+len(v.lines)+1, width, rows)
		return
	}
	if len(v.lines) == 0 {
		return
	}
	v.top = len(v.lines) - 1
	v.topSub = len(segmentLine(v.lines[v.top], width)) - 1
	v.scroll(-(rows - 1), width, rows)
}

// atEnd meldet (Umbruch-Modus), ob ab der aktuellen Position höchstens noch
// eine Bildschirmseite folgt.
//
// @date   2026-10-21 21:24
func (v *fmViewer) atEnd(width, rows int) bool {
	remaining := 0
	for i := v.top; i < len(v.lines); i++ {
		segments := len(segmentLine(v.lines[i], width))
		if i == v.top {
			segments -= v.topSub
		}
		remaining += segments
		if remaining > rows {
			return false
		}
	}
	return true
}

// renderFMViewer rendert den Betrachter bildschirmfüllend.
//
// @param s - String-Builder für die Ausgabe
// @date   2026-10-21 21:36
func (m AppModel) renderFMViewer(s *strings.Builder) {
	width, height := m.fmScreenSize()
	st := fmThemeStyles(m.fm.theme)
	v := m.fm.view
	rows := max(height-2, 0)

	// Kopfzeile: Datei, Größe, Position, ggf. Hinweis auf Kürzung
	header := " " + v.title + "  " + formatSizeWithUnit(v.size)
	if !v.loading {
		if v.hex {
			header += fmt.Sprintf("  %08x", v.hexTop*hexBytesPerRow(width))
		} else {
			header += "  " + fmt.Sprintf(m.tr(txtFMViewLine), min(v.top+1, max(len(v.lines), 1)), len(v.lines))
		}
		if v.truncated {
			header += "  " + fmt.Sprintf(m.tr(txtFMViewTruncated), formatSizeWithUnit(int64(len(v.data))))
		}
	}
	lines := []string{st.menu.Render(fitWidth(header, width))}

	// Inhalt; hit[i] = Zeile i gehört zum Suchtreffer (hervorheben)
	var content []string
	var hit []bool
	switch {
	case v.loading:
		content = []string{m.tr(txtFMViewLoading)}
	case v.hex:
		content, hit = v.hexRows(width, rows)
	case v.wrap:
		content, hit = v.wrappedRows(width, rows)
	default:
		for i := v.top; i < len(v.lines) && len(content) < rows; i++ {
			content = append(content, ansi.TruncateLeft(v.lines[i], v.left, ""))
			hit = append(hit, i == v.matchLine)
		}
	}
	for i := 0; i < rows; i++ {
		text, style := "", st.panel
		if i < len(content) {
			text = content[i]
		}
		if i < len(hit) && hit[i] {
			style = st.cursor
		}
		lines = append(lines, style.Render(fitWidth(text, width)))
	}

	// Untere Zeile: Eingabe, Meldung oder F-Tasten-Leiste wie im mc
	switch {
	case v.prompt != fmPromptNone:
		label := map[fmPrompt]string{
			fmPromptGoto:   m.tr(txtFMGotoLine),
			fmPromptSearch: m.tr(txtFMSearchPrompt),
			fmPromptRegex:  m.tr(txtFMRegexPrompt),
		}[v.prompt]
		if v.prompt == fmPromptGoto && v.hex {
			label = m.tr(txtFMGotoOffset)
		}
		lines = append(lines, st.keyLabel.Render(fitWidth(" "+label+v.input.View(), width)))
	case v.message != "":
		lines = append(lines, st.message.Render(fitWidth(" "+v.message, width)))
	default:
		lines = append(lines, renderKeyBar(st, width, strings.Split(m.tr(txtFMViewFKeys), "|")))
	}

	// Rückfrage vor dem Öffnen einer riskanten Endung (Warnfarbe)
	if v.confirmOpen && len(lines) > 2 {
		boxWidth := dialogBoxWidth(width)
		text := fmt.Sprintf(m.tr(txtFMOpenRiskText), v.name, sanitizeFileName(v.confirmExt))
		box := renderDialogBoxWith(st.message, st.message, boxWidth, height, m.tr(txtFMRiskTitle),
			wrapText(text, max(boxWidth-4, 1)), m.tr(txtFMOpenRiskHelp))
		overlayDialog(lines, box, boxWidth, width)
	}
	// Hilfe (F1) als Kasten über dem Inhalt
	if v.showHelp && len(lines) > 2 {
		boxWidth := dialogBoxWidth(width)
		help := strings.Split(m.tr(txtFMViewHelpText), "\n")
		box := renderDialogBox(st, boxWidth, height, m.tr(txtFMHelpTitle), help, m.tr(txtFMHelpClose))
		overlayDialog(lines, box, boxWidth, width)
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	s.WriteString(strings.Join(lines, "\n"))
}

// wrappedRows liefert die sichtbaren Bildschirmzeilen im Umbruch-Modus.
//
// @date   2026-10-21 21:36
func (v fmViewer) wrappedRows(width, rows int) ([]string, []bool) {
	var out []string
	var hit []bool
	for i := v.top; i < len(v.lines) && len(out) < rows; i++ {
		segments := segmentLine(v.lines[i], width)
		start := 0
		if i == v.top {
			start = min(v.topSub, len(segments)-1)
		}
		for _, segment := range segments[start:] {
			if len(out) == rows {
				break
			}
			out = append(out, segment)
			hit = append(hit, i == v.matchLine)
		}
	}
	return out, hit
}

// hexRows liefert die sichtbaren Zeilen der Hex-Ansicht.
//
// @date   2026-10-21 21:36
func (v fmViewer) hexRows(width, rows int) ([]string, []bool) {
	perRow := hexBytesPerRow(width)
	total := hexRowCount(len(v.data), perRow)
	top := min(v.hexTop, max(total-rows, 0))
	var out []string
	var hit []bool
	for row := top; row < total && len(out) < rows; row++ {
		start := row * perRow
		out = append(out, hexLine(v.data[start:min(start+perRow, len(v.data))], start, perRow))
		hit = append(hit, v.matchOffset >= start && v.matchOffset < start+perRow)
	}
	return out, hit
}

// hexBytesPerRow wählt die Bytes pro Hex-Zeile passend zur Breite:
// "OOOOOOOO  hh hh …  ascii" braucht 11 + 4 Zellen je Byte; höchstens 16.
//
// @param width - Bildschirmbreite
// @return int - Bytes pro Zeile (mindestens 1)
// @date   2026-10-21 21:24
func hexBytesPerRow(width int) int {
	return min(max((width-11)/4, 1), 16)
}

// hexRowCount liefert die Zahl der Hex-Zeilen.
//
// @date   2026-10-21 21:24
func hexRowCount(size, perRow int) int {
	return (size + perRow - 1) / perRow
}

// hexLine formatiert eine Hex-Zeile: Offset, Bytes, druckbare Zeichen.
//
// @param chunk - Bytes der Zeile
// @param offset - Position des ersten Bytes
// @param perRow - Bytes pro Zeile (für gleichmäßige Spalten)
// @return string - Zeile
// @date   2026-10-21 21:24
func hexLine(chunk []byte, offset, perRow int) string {
	var hexPart, asciiPart strings.Builder
	for i := 0; i < perRow; i++ {
		if i > 0 {
			hexPart.WriteByte(' ')
		}
		if i < len(chunk) {
			fmt.Fprintf(&hexPart, "%02x", chunk[i])
			if chunk[i] >= 0x20 && chunk[i] < 0x7f {
				asciiPart.WriteByte(chunk[i])
			} else {
				asciiPart.WriteByte('.')
			}
		} else {
			hexPart.WriteString("  ")
		}
	}
	return fmt.Sprintf("%08x  %s  %s", offset, hexPart.String(), asciiPart.String())
}

// fmViewStopCheck - so viele Zeilen bereitet splitViewLines zwischen zwei
// Blicken auf stop auf
const fmViewStopCheck = 256

// splitViewLines zerlegt den Inhalt in Rohzeilen und aufbereitete Zeilen
// und misst die breiteste. Ein abschließender Zeilenumbruch erzeugt keine
// leere letzte Zeile. Läuft im Lade-Befehl (nicht im Update); ist stop
// gesetzt (Betrachter geschlossen), endet es vorzeitig - das Ergebnis wird
// dann ohnehin verworfen.
//
// @param data - Dateiinhalt
// @param stop - Abbruch (nil = nie)
// @return []string - Rohzeilen (für die Suche)
// @return []string - aufbereitete Zeilen (Anzeige)
// @return int - breiteste aufbereitete Zeile in Zellen
// @date   2026-12-01 16:05
func splitViewLines(data []byte, stop *atomic.Bool) ([]string, []string, int) {
	raw := strings.Split(string(data), "\n")
	if len(raw) > 1 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	lines := make([]string, len(raw))
	maxWidth := 0
	for i, line := range raw {
		if stop != nil && i%fmViewStopCheck == 0 && stop.Load() {
			return nil, nil, 0
		}
		var width int
		lines[i], width = prepareViewLineWidth(line)
		maxWidth = max(maxWidth, width)
	}
	return raw, lines, maxWidth
}

// prepareViewLine macht eine Zeile anzeigbar: CR am Ende entfernen, Tabs zu
// Leerzeichen, Steuer- und Formatzeichen zu "?".
//
// @param line - Rohzeile
// @return string - sichere Zeile
// @date   2026-12-01 16:05
func prepareViewLine(line string) string {
	text, _ := prepareViewLineWidth(line)
	return text
}

// prepareViewLineWidth wie prepareViewLine, liefert zusätzlich die Breite
// der sicheren Zeile in Zellen (= ansi.StringWidth).
//
// @param line - Rohzeile
// @return string - sichere Zeile
// @return int - Breite in Zellen
// @date   2026-12-01 18:40
func prepareViewLineWidth(line string) (string, int) {
	line = strings.TrimSuffix(line, "\r")
	if strings.Contains(line, "\t") {
		var out strings.Builder
		column := 0
		for _, r := range line {
			if r == '\t' {
				spaces := fmViewTabWidth - column%fmViewTabWidth
				out.WriteString(strings.Repeat(" ", spaces))
				column += spaces
				continue
			}
			out.WriteRune(r)
			// Terminalbreite (wcwidth) wie displaySafeText, nicht runewidth:
			// runewidth zählt z. B. Thai-Tonzeichen als 1, das Terminal als 0
			column += max(cachedTerminalWidth(r), 0)
		}
		line = out.String()
	}
	return displaySafeTextWidth(line)
}

// segmentLine bricht eine Zeile nach Zellbreite um (breite Zeichen zählen
// doppelt und werden nicht geteilt). Eine leere Zeile ergibt ein leeres Stück.
//
// @param line - aufbereitete Zeile
// @param width - Breite (≤ 0 = nicht umbrechen)
// @return []string - Stücke
// @date   2026-12-01 18:40
func segmentLine(line string, width int) []string {
	if width <= 0 || ansi.StringWidth(line) <= width {
		return []string{line}
	}
	var segments []string
	var current strings.Builder
	used := 0
	for _, r := range line {
		w := cachedTerminalWidth(r)
		if used+w > width && used > 0 {
			segments = append(segments, current.String())
			current.Reset()
			used = 0
		}
		current.WriteRune(r)
		used += w
	}
	return append(segments, current.String())
}

// looksBinary erkennt Binärdaten an NUL-Bytes in den ersten 8 KiB.
//
// @param data - Inhalt
// @return bool - true bei Binärdaten
// @date   2026-10-21 21:24
func looksBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8192)], 0) >= 0
}
