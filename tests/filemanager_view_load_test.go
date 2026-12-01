// Paket main - Tests für das Laden und Suchen im F3-Betrachter (Build 92)
//
// Prüft tui_filemanager_view.go nach dem Umbau, bei dem das Aufbereiten der
// Zeilen aus dem Update in den Lade-Befehl wanderte:
//   - Das Kommando von fmOpenViewer liefert Zeilen, Rohzeilen und die
//     breiteste Zeile; handleFMViewLoaded übernimmt sie nur (nichts selbst
//     berechnen), verwirft aber veraltete Ergebnisse (Sitzung, Nummer,
//     geschlossener Betrachter).
//   - Esc, q, F3 und F10 setzen während des Ladens stop; splitViewLines
//     bricht dann ab (Prüfung alle 256 Zeilen).
//   - maxWidth ist die breiteste aufbereitete Zeile.
//   - Die Suche läuft erst in den Rohzeilen, dann in der Anzeigezeile
//     (matchViewLine, lowerToOriginalOffset): "क\u093f" wird in der Anzeige zu
//     "क?" und wäre sonst nie zu finden.
//
// Unsichtbare und schwer lesbare Zeichen stehen nur als \u-Escape im
// Quelltext (source_hygiene_test.go).
//
// @author Kurt Ingwer
// @date   2026-12-01 16:30
package main

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// --- Hilfen ---

// vlOpenPending öffnet den Betrachter für eine Datei (F3), führt das
// Lade-Kommando aber NICHT aus: Der Test entscheidet, wann die Nachricht
// eintrifft.
func vlOpenPending(t *testing.T, files map[string]string, name string) (AppModel, tea.Cmd) {
	t.Helper()
	m, _ := openViewManager(t, files)
	m.termWidth, m.termHeight = 80, 24
	m = cursorTo(t, m, name)
	return vlKey(t, m, "f3")
}

// vlKey sendet eine Taste (inkl. F-Tasten) ohne das Folgekommando
// auszuführen (Blink-Kommandos der Eingabezeile würden je 0,5 s warten).
func vlKey(t *testing.T, m AppModel, key string) (AppModel, tea.Cmd) {
	t.Helper()
	updated, cmd := m.Update(fmKey(key))
	return updated.(AppModel), cmd
}

// vlLoad führt das Lade-Kommando aus und liefert die Nachricht.
func vlLoad(t *testing.T, cmd tea.Cmd) fmViewLoadedMsg {
	t.Helper()
	if cmd == nil {
		t.Fatal("F3 lieferte kein Lade-Kommando")
	}
	msg, ok := cmd().(fmViewLoadedMsg)
	if !ok {
		t.Fatalf("Lade-Kommando lieferte %T, erwartet fmViewLoadedMsg", msg)
	}
	return msg
}

// vlDeliver liefert eine Nachricht an das Modell.
func vlDeliver(m AppModel, msg tea.Msg) AppModel {
	updated, _ := m.Update(msg)
	return updated.(AppModel)
}

// vlOpen öffnet den Betrachter vollständig (Kommando ausgeführt, Ergebnis
// übernommen) mit fester Bildschirmgröße.
func vlOpen(t *testing.T, text string, width, height int) AppModel {
	t.Helper()
	m, cmd := vlOpenPending(t, map[string]string{"t.txt": text}, "t.txt")
	m.termWidth, m.termHeight = width, height
	m = vlDeliver(m, vlLoad(t, cmd))
	if !m.fm.viewing || m.fm.view.loading {
		t.Fatalf("Betrachter nicht geladen: viewing=%v loading=%v", m.fm.viewing, m.fm.view.loading)
	}
	return m
}

// vlSearch sucht im offenen Betrachter (key = "f7" Text, "f6" regulärer
// Ausdruck). Getippt wird Zeichen für Zeichen (press, nicht pressRun).
func vlSearch(t *testing.T, m AppModel, key, query string) AppModel {
	t.Helper()
	m, _ = vlKey(t, m, key)
	m = typeText(t, m, query)
	if got := m.fm.view.input.Value(); got != query {
		t.Fatalf("Eingabefeld enthält %+q, getippt wurde %+q", got, query)
	}
	return press(t, m, "enter")
}

// vlLines liefert einen Text aus n Füllzeilen, der Zielzeile und drei
// weiteren Füllzeilen. Die Zielzeile hat den Index n.
func vlLines(n int, target string) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "f\u00fcller %02d\n", i)
	}
	b.WriteString(target + "\n")
	b.WriteString("ende 1\nende 2\nende 3\n")
	return b.String()
}

// --- Test 1: Lade-Kommando liefert die aufbereiteten Zeilen ---

// TestViewerLoadCmdDeliversPreparedLines prüft: Das Kommando von
// fmOpenViewer bereitet Zeilen, Rohzeilen und breiteste Zeile auf (die
// Rohzeile behält CR und Tab, die Anzeigezeile nicht), handleFMViewLoaded
// übernimmt genau das. Gegenprobe: dieselbe Nachricht ohne Zeilen ergibt
// einen leeren Betrachter - das Update rechnet nichts selbst nach.
func TestViewerLoadCmdDeliversPreparedLines(t *testing.T) {
	// Zeile 1: Tab (Spalte 2 -> 6 Leerzeichen) und CRLF; Zeile 3: CJK (Breite 6)
	content := "ab\tc\r\nde\n\u65e5\u672c\u8a9e\n"
	m, cmd := vlOpenPending(t, map[string]string{"x.txt": content}, "x.txt")
	if !m.fm.viewing || !m.fm.view.loading || m.fm.view.stop == nil {
		t.Fatalf("nach F3: viewing=%v loading=%v stop=%v", m.fm.viewing, m.fm.view.loading, m.fm.view.stop)
	}
	msg := vlLoad(t, cmd)
	if msg.err != nil {
		t.Fatalf("Fehler: %v", msg.err)
	}
	wantRaw := []string{"ab\tc\r", "de", "\u65e5\u672c\u8a9e"}
	wantLines := []string{"ab      c", "de", "\u65e5\u672c\u8a9e"}
	if fmt.Sprintf("%q", msg.raw) != fmt.Sprintf("%q", wantRaw) {
		t.Errorf("raw = %q, erwartet %q", msg.raw, wantRaw)
	}
	if fmt.Sprintf("%q", msg.lines) != fmt.Sprintf("%q", wantLines) {
		t.Errorf("lines = %q, erwartet %q", msg.lines, wantLines)
	}
	if msg.maxWidth != 9 {
		t.Errorf("maxWidth = %d, erwartet 9 (\"ab\" + 6 Leerzeichen + \"c\")", msg.maxWidth)
	}

	// Übernehmen
	got := vlDeliver(m, msg)
	v := got.fm.view
	if v.loading || !got.fm.viewing {
		t.Fatalf("nach dem Ergebnis: loading=%v viewing=%v", v.loading, got.fm.viewing)
	}
	if fmt.Sprintf("%q|%q|%d", v.lines, v.raw, v.maxWidth) != fmt.Sprintf("%q|%q|%d", wantLines, wantRaw, 9) {
		t.Errorf("übernommen: lines=%q raw=%q maxWidth=%d", v.lines, v.raw, v.maxWidth)
	}
	if text := viewText(got); !strings.Contains(text, "ab      c") || !strings.Contains(text, "\u65e5\u672c\u8a9e") {
		t.Errorf("Inhalt fehlt:\n%s", text)
	}
	assertScreenSize(t, got)

	// Gegenprobe: Nachricht ohne Zeilen -> der Betrachter zeigt nichts
	empty := msg
	empty.lines, empty.raw, empty.maxWidth = nil, nil, 0
	blank := vlDeliver(m, empty)
	if blank.fm.view.loading || len(blank.fm.view.lines) != 0 || blank.fm.view.maxWidth != 0 {
		t.Errorf("Nachricht ohne Zeilen: loading=%v lines=%q maxWidth=%d, erwartet leer",
			blank.fm.view.loading, blank.fm.view.lines, blank.fm.view.maxWidth)
	}
	if text := viewText(blank); strings.Contains(text, "ab      c") || strings.Contains(text, "\u65e5\u672c\u8a9e") {
		t.Errorf("Betrachter ohne Zeilen zeigt trotzdem Inhalt:\n%s", text)
	}
	assertScreenSize(t, blank)
	// Auch jede Taste darf mit leerer Zeilenliste nicht abstürzen
	for _, key := range []string{"down", "up", "pgdown", "pgup", "end", "home", "right", "left", "f2", "f5", "f7", "f6"} {
		blank, _ = vlKey(t, blank, key)
		if key == "f5" || key == "f6" || key == "f7" {
			blank = press(t, blank, "enter") // leere Eingabe schließt die Zeile
		}
		blank.View()
	}
}

// TestViewerLoadCmdBinaryOpensHex prüft: Binärdaten (NUL) öffnen als Hex,
// auch wenn das Lade-Kommando Zeilen mitbringt.
func TestViewerLoadCmdBinaryOpensHex(t *testing.T) {
	m, cmd := vlOpenPending(t, map[string]string{"b.bin": "\x00\x01abc\n\xff"}, "b.bin")
	m = vlDeliver(m, vlLoad(t, cmd))
	if !m.fm.view.hex {
		t.Fatal("Binärdatei nicht als Hex geöffnet")
	}
	if text := viewText(m); !strings.Contains(text, "00000000  00 01 61 62 63 0a ff") {
		t.Errorf("Hex-Zeile fehlt:\n%s", text)
	}
	assertScreenSize(t, m)
}

// TestViewerLoadErrorSkipsPreparation prüft: Bei einem Lesefehler liefert
// das Kommando keine Zeilen und der Betrachter schließt mit Meldung.
func TestViewerLoadErrorSkipsPreparation(t *testing.T) {
	m, cmd := vlOpenPending(t, map[string]string{"weg.txt": "x"}, "weg.txt")
	// Leserecht verschwindet zwischen Liste und Öffnen
	fs := m.fm.panels[m.fm.active].fs.(*memFS)
	fs.denied = map[string]bool{"/home/a/weg.txt": true}
	msg := vlLoad(t, cmd)
	if msg.err == nil || msg.lines != nil || msg.raw != nil {
		t.Fatalf("Fehlerfall: err=%v lines=%q raw=%q", msg.err, msg.lines, msg.raw)
	}
	m = vlDeliver(m, msg)
	if m.fm.viewing || m.fm.message == "" {
		t.Errorf("viewing=%v message=%q, erwartet geschlossen mit Meldung", m.fm.viewing, m.fm.message)
	}
}

// --- Test 2: Esc während des Ladens ---

// TestViewerEscWhileLoadingStopsPreparation prüft für Esc, q, F3 und F10:
// Beenden während des Ladens setzt den geteilten Abbruch (stop), das noch
// laufende Kommando liefert dann keine Zeilen, und ihre Nachricht wird
// verworfen (Betrachter bleibt geschlossen, keine Meldung). Gegenprobe: ohne
// stop.Store bliebe stop leer und das Kommando bereitete 16 MiB umsonst auf.
func TestViewerEscWhileLoadingStopsPreparation(t *testing.T) {
	text := vlLines(600, "ziel")
	for _, key := range []string{"esc", "q", "f3", "f10"} {
		t.Run(key, func(t *testing.T) {
			m, cmd := vlOpenPending(t, map[string]string{"t.txt": text}, "t.txt")
			stop := m.fm.view.stop
			if stop == nil || stop.Load() {
				t.Fatalf("stop vor dem Beenden: %v", stop)
			}
			m, _ = vlKey(t, m, key)
			if !stop.Load() {
				t.Fatalf("%s während des Ladens setzte stop nicht", key)
			}
			if m.fm.viewing || m.state != ViewFileManager {
				t.Errorf("viewing=%v state=%v, erwartet zurück in den Fenstern", m.fm.viewing, m.state)
			}
			// Das Kommando läuft weiter und bricht ab
			msg := vlLoad(t, cmd)
			if msg.err != nil || msg.lines != nil || msg.raw != nil || msg.maxWidth != 0 {
				t.Errorf("nach stop: err=%v lines=%d raw=%d maxWidth=%d, erwartet keine Zeilen",
					msg.err, len(msg.lines), len(msg.raw), msg.maxWidth)
			}
			after := vlDeliver(m, msg)
			if after.fm.viewing || after.fm.view.lines != nil || after.fm.message != "" || after.fm.view.loading {
				t.Errorf("verspätete Nachricht wirkte: viewing=%v lines=%d message=%q loading=%v",
					after.fm.viewing, len(after.fm.view.lines), after.fm.message, after.fm.view.loading)
			}
		})
	}
}

// TestViewerLateResultAfterCloseIsDropped prüft: Hat das Kommando schon
// fertig aufbereitet und der Nutzer schließt erst danach (Nachricht ist
// unterwegs), wird die volle Nachricht verworfen.
func TestViewerLateResultAfterCloseIsDropped(t *testing.T) {
	m, cmd := vlOpenPending(t, map[string]string{"t.txt": vlLines(10, "ziel")}, "t.txt")
	msg := vlLoad(t, cmd)
	if len(msg.lines) == 0 {
		t.Fatal("Kommando lieferte keine Zeilen")
	}
	m, _ = vlKey(t, m, "esc")
	m = vlDeliver(m, msg)
	if m.fm.viewing || m.fm.view.lines != nil || m.fm.view.stop != nil {
		t.Errorf("volle Nachricht nach dem Schließen: viewing=%v lines=%d", m.fm.viewing, len(m.fm.view.lines))
	}
	assertScreenSize(t, m)
}

// TestSplitViewLinesStop prüft splitViewLines unmittelbar: gesetzter
// Abbruch -> nichts (auch bei einer einzigen Zeile, da schon Zeile 0
// geprüft wird); kein oder ungesetzter Abbruch -> alles; ein Abbruch
// mitten im Lauf liefert entweder nichts oder alles, nie einen Rest.
func TestSplitViewLinesStop(t *testing.T) {
	var big strings.Builder
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&big, "zeile %d\n", i)
	}
	data := []byte(big.String())

	set := new(atomic.Bool)
	set.Store(true)
	for _, d := range [][]byte{data, []byte("eine"), nil} {
		raw, lines, width := splitViewLines(d, set)
		if raw != nil || lines != nil || width != 0 {
			t.Errorf("gesetzter Abbruch (%d Bytes): raw=%d lines=%d width=%d, erwartet nil/nil/0", len(d), len(raw), len(lines), width)
		}
	}
	for name, stop := range map[string]*atomic.Bool{"nil": nil, "ungesetzt": new(atomic.Bool)} {
		raw, lines, width := splitViewLines(data, stop)
		if len(raw) != 1000 || len(lines) != 1000 || width != len("zeile 999") {
			t.Errorf("%s: raw=%d lines=%d width=%d, erwartet 1000/1000/9", name, len(raw), len(lines), width)
		}
	}

	// Abbruch mitten im Lauf (Hindi: langsamer Weg, damit der Lauf dauert)
	var slow strings.Builder
	for i := 0; i < 20000; i++ {
		slow.WriteString("\u0928\u092e\u0938\u094d\u0924\u0947 \u0939\u093f\u0928\u094d\u0926\u0940\n")
	}
	mid := new(atomic.Bool)
	go func() {
		time.Sleep(time.Millisecond)
		mid.Store(true)
	}()
	raw, lines, width := splitViewLines([]byte(slow.String()), mid)
	switch {
	case raw == nil && lines == nil && width == 0:
	case len(raw) == 20000 && len(lines) == 20000 && width > 0:
	default:
		t.Errorf("Abbruch mitten im Lauf: raw=%d lines=%d width=%d, erwartet nichts oder alles", len(raw), len(lines), width)
	}
}

// --- Test 3: veraltete Nachricht ---

// TestViewerStaleMessagesAreDropped prüft: Nach Schließen und Öffnen einer
// anderen Datei (neue Nummer) wirkt die Nachricht der ersten nicht - weder
// solange die zweite noch lädt (sie bleibt "loading") noch danach. Auch
// eine Nachricht mit falscher Sitzung wird verworfen. Gegenprobe: ohne die
// Prüfung der Nummer überschriebe die alte Nachricht die neue Datei.
func TestViewerStaleMessagesAreDropped(t *testing.T) {
	m, _ := openViewManager(t, map[string]string{"a.txt": "AAA\nA2", "b.txt": "BBB\nB2"})
	m.termWidth, m.termHeight = 80, 24
	m = cursorTo(t, m, "a.txt")
	m, cmdA := vlKey(t, m, "f3")
	msgA := vlLoad(t, cmdA)
	m, _ = vlKey(t, m, "q")
	m = cursorTo(t, m, "b.txt")
	m, cmdB := vlKey(t, m, "f3")

	// Alte Nachricht, während b noch lädt
	m = vlDeliver(m, msgA)
	if !m.fm.view.loading || len(m.fm.view.lines) != 0 {
		t.Fatalf("alte Nachricht wirkte während des Ladens: loading=%v lines=%q", m.fm.view.loading, m.fm.view.lines)
	}
	// Falsche Sitzung
	msgB := vlLoad(t, cmdB)
	wrongSession := msgB
	wrongSession.session++
	wrongSession.lines, wrongSession.raw = []string{"SESSION"}, []string{"SESSION"}
	m = vlDeliver(m, wrongSession)
	if !m.fm.view.loading {
		t.Fatal("Nachricht fremder Sitzung wirkte")
	}
	// Richtige Nachricht
	m = vlDeliver(m, msgB)
	if text := viewText(m); !strings.Contains(text, "BBB") || strings.Contains(text, "AAA") || strings.Contains(text, "SESSION") {
		t.Fatalf("b nicht angezeigt:\n%s", text)
	}
	// Dieselbe Nachricht ein zweites Mal (b ist fertig, loading = false):
	// wirkt nicht mehr, auch nicht mit anderem Inhalt
	again := msgB
	again.lines, again.raw = []string{"DOPPELT"}, []string{"DOPPELT"}
	m = vlDeliver(m, again)
	if text := viewText(m); strings.Contains(text, "DOPPELT") || !strings.Contains(text, "BBB") {
		t.Errorf("zweite Nachricht derselben Nummer wirkte:\n%s", text)
	}
	// Alte Nachricht nachträglich (b ist fertig)
	m = vlDeliver(m, msgA)
	if text := viewText(m); !strings.Contains(text, "BBB") || strings.Contains(text, "AAA") {
		t.Errorf("alte Nachricht überschrieb b:\n%s", text)
	}
}

// TestViewerStaleMessageSameFileReopened prüft: Dieselbe Datei erneut zu
// öffnen vergibt eine neue Nummer; die Nachricht des ersten Öffnens wird
// verworfen, die des zweiten gilt.
func TestViewerStaleMessageSameFileReopened(t *testing.T) {
	m, cmd1 := vlOpenPending(t, map[string]string{"a.txt": "alt\nneu"}, "a.txt")
	msg1 := vlLoad(t, cmd1)
	msg1.lines = []string{"VERALTET"}
	m, _ = vlKey(t, m, "q")
	m, cmd2 := vlKey(t, m, "f3")
	m = vlDeliver(m, msg1)
	if !m.fm.view.loading {
		t.Fatal("Nachricht des ersten Öffnens wirkte")
	}
	m = vlDeliver(m, vlLoad(t, cmd2))
	if text := viewText(m); strings.Contains(text, "VERALTET") || !strings.Contains(text, "alt") {
		t.Errorf("falscher Inhalt:\n%s", text)
	}
}

// --- Test 4: maxWidth ---

// TestSplitViewLinesMaxWidthIsWidestLine prüft für gemischte Inhalte: Das
// dritte Ergebnis ist genau die größte Breite der aufbereiteten Zeilen
// (lipgloss UND ein unabhängiges wcwidth-Modell), Roh- und Anzeigezeilen
// sind gleich viele, ein abschließender Umbruch erzeugt keine leere
// Schlusszeile.
func TestSplitViewLinesMaxWidthIsWidestLine(t *testing.T) {
	cases := []struct {
		name, text string
		wantLines  int
		wantWidth  int // 0 = nur gegen die Zeilen prüfen
	}{
		{"leer", "", 1, 0},
		{"nur Umbruch", "\n", 1, 0},
		{"zwei Umbrüche", "a\n\n", 2, 1},
		{"ASCII", "hello\nworld wide\nx\n", 3, 10},
		{"deutsch", "Gr\u00fc\u00dfe aus M\u00fcnchen\nkurz\n", 2, 17},
		{"CJK", "\u65e5\u672c\u8a9e\u30c6\u30b9\u30c8\nab\n", 2, 12},
		{"Thai", "\u0e2a\u0e27\u0e31\u0e2a\u0e14\u0e35\n\u0e2a\u0e33\u0e19\u0e27\u0e19\n", 2, 0},
		{"Hindi", "\u0928\u092e\u0938\u094d\u0924\u0947 \u0915\u093f\u0924\u093e\u092c\n\u0939\u093f\u0928\u094d\u0926\u0940\n", 2, 0},
		{"Emoji", "\U0001F600 x\n\U0001F468\u200d\U0001F469\u200d\U0001F467 und mehr\n\u2764\ufe0f\n", 3, 0},
		{"Tabs", "a\tb\t\tc\n\u65e5\tx\n", 2, 25},
		{"CRLF", "abc\r\nde\r\n", 2, 3},
		{"gemischt", "ascii\nGr\u00fc\u00dfe\n\u65e5\u672c\u8a9e\n\u0e2a\u0e33\n\u0928\u092e\u0938\u094d\u0924\u0947\n\U0001F600\n\tTab\n", 7, 0},
		{"Steuerzeichen", "a\x1b[2Jb\x07\n\u202e\u200b\n", 2, 0},
		{"ungültiges UTF-8", "\xff\xfe\xfd\nab\n", 2, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, lines, width := splitViewLines([]byte(c.text), nil)
			if len(raw) != c.wantLines || len(lines) != c.wantLines {
				t.Fatalf("raw=%d lines=%d, erwartet je %d", len(raw), len(lines), c.wantLines)
			}
			widest := 0
			for i, line := range lines {
				lib, term := ansi.StringWidth(line), wcwidthCells(line)
				if lib != term {
					t.Errorf("Zeile %d %+q: lipgloss %d, wcwidth %d", i, line, lib, term)
				}
				widest = max(widest, lib)
			}
			if width != widest {
				t.Errorf("maxWidth = %d, breiteste Zeile hat %d Zellen", width, widest)
			}
			if c.wantWidth != 0 && width != c.wantWidth {
				t.Errorf("maxWidth = %d, erwartet %d", width, c.wantWidth)
			}
		})
	}
}

// TestViewerMaxWidthSurvivesLoad prüft: maxWidth der Nachricht erreicht den
// Betrachter und begrenzt dort das waagerechte Scrollen (ohne Umbruch).
func TestViewerMaxWidthSurvivesLoad(t *testing.T) {
	m := vlOpen(t, strings.Repeat("x", 100)+"\u65e5\n", 40, 12)
	if m.fm.view.maxWidth != 102 {
		t.Fatalf("maxWidth = %d, erwartet 102", m.fm.view.maxWidth)
	}
	m, _ = vlKey(t, m, "f2") // Umbruch aus
	for i := 0; i < 40; i++ {
		m, _ = vlKey(t, m, "right")
	}
	if want := 102 - 40; m.fm.view.left != want {
		t.Errorf("left = %d, erwartet %d (maxWidth - Breite)", m.fm.view.left, want)
	}
	assertScreenSize(t, m)
}

// --- Test 7: Suche in Roh- und Anzeigezeile ---

// TestViewerSearchFindsRawText prüft: Was in der Anzeige verändert wird,
// findet die Suche trotzdem über die Rohzeile (Zeile der Zielzeile, kein
// "nicht gefunden"). Gegenprobe: Suche nur in den Anzeigezeilen findet
// "क\u093f", "สำ" und "❤\ufe0f" nicht.
func TestViewerSearchFindsRawText(t *testing.T) {
	cases := []struct {
		name, line, key, query string
	}{
		{"Devanagari Vokalzeichen", "kategorie \u0915\u093f x", "f7", "\u0915\u093f"},
		{"Thai SARA AM", "wort \u0e2a\u0e33\u0e19\u0e27\u0e19", "f7", "\u0e2a\u0e33"},
		{"Herz mit Emoji-Selektor", "ich \u2764\ufe0f dich", "f7", "\u2764\ufe0f"},
		{"Hangul in NFD-Daten", "\u1112\u1161\u11ab\u1100\u1173\u11af", "f7", "\ud55c\uae00"},
		{"Hangul NFD mit Jamo gesucht", "x \u1112\u1161\u11ab y", "f7", "\u1112\u1161\u11ab"},
		{"Regex mit Punkt", "ab \u0915\u093f cd", "f6", "\u0915."},
		{"Regex nur in Rohzeile", "ab \u0915\u093f cd", "f6", `\x{0915}\x{093f}`},
		{"Regex Thai", "ab \u0e2a\u0e33 cd", "f6", `\x{0e33}`},
		{"ohne Groß-/Kleinschreibung", "Das ist ZEILE sieben", "f7", "zeile"},
		{"Anzeigezeile: ? für Steuerzeichen", "a\u202eb", "f7", "a?b"},
		{"Anzeigezeile: Tab als Leerzeichen", "x\ty", "f7", "x" + strings.Repeat(" ", 7) + "y"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := vlOpen(t, vlLines(5, c.line), 80, 24)
			m = vlSearch(t, m, c.key, c.query)
			if m.fm.view.message != "" {
				t.Fatalf("Meldung %q, erwartet Treffer", m.fm.view.message)
			}
			if m.fm.view.matchLine != 5 || m.fm.view.top != 5 {
				t.Errorf("matchLine=%d top=%d, erwartet 5/5", m.fm.view.matchLine, m.fm.view.top)
			}
			assertScreenSize(t, m)
		})
	}
}

// TestViewerSearchNotFoundAndNext prüft: Unbekanntes meldet "nicht
// gefunden" und lässt die Position; n springt von Treffer zu Treffer über
// Roh- UND Anzeigetreffer und meldet am Ende wieder "nicht gefunden".
func TestViewerSearchNotFoundAndNext(t *testing.T) {
	text := "eins\n\u0915\u093f a\nzwei\nb \u0915\u093f\ndrei\n"
	m := vlOpen(t, text, 80, 24)
	m = vlSearch(t, m, "f7", "gibtsnicht")
	if want := fmt.Sprintf(m.tr(txtFMNotFound), "gibtsnicht"); m.fm.view.message != want || m.fm.view.matchLine != -1 || m.fm.view.top != 0 {
		t.Errorf("message=%q matchLine=%d top=%d", m.fm.view.message, m.fm.view.matchLine, m.fm.view.top)
	}
	m = vlSearch(t, m, "f7", "\u0915\u093f")
	if m.fm.view.matchLine != 1 {
		t.Fatalf("erster Treffer in Zeile %d, erwartet 1", m.fm.view.matchLine)
	}
	m = press(t, m, "n")
	if m.fm.view.matchLine != 3 {
		t.Errorf("zweiter Treffer in Zeile %d, erwartet 3", m.fm.view.matchLine)
	}
	m = press(t, m, "n")
	if want := fmt.Sprintf(m.tr(txtFMNotFound), sanitizeFileName("\u0915\u093f")); m.fm.view.message != want {
		t.Errorf("nach dem letzten Treffer: %q, erwartet %q", m.fm.view.message, want)
	}
	if m.fm.view.matchLine != 3 {
		t.Errorf("Treffer wanderte auf Zeile %d", m.fm.view.matchLine)
	}
}

// TestViewerSearchBadRegexAndHex prüft zwei Randfälle: ein ungültiger
// regulärer Ausdruck meldet sich ohne Absturz, und in der Hex-Ansicht wird
// weiter in den Rohdaten gesucht (Byte-Offset, kein Zeilenindex).
func TestViewerSearchBadRegexAndHex(t *testing.T) {
	m := vlOpen(t, "abc\ndef\n", 80, 24)
	m = vlSearch(t, m, "f6", "(")
	if m.fm.view.message == "" {
		t.Errorf("keine Meldung bei ungültigem Ausdruck")
	}
	m, _ = vlKey(t, m, "f4") // Hex
	m = vlSearch(t, m, "f7", "def")
	if m.fm.view.matchOffset != 4 {
		t.Errorf("Hex-Treffer bei %d, erwartet 4", m.fm.view.matchOffset)
	}
}

// --- Test 8: Spalte ohne Umbruch ---

// TestViewerSearchColumnWithoutWrap prüft die waagerechte Verschiebung
// nach einem Treffer ohne Umbruch: left = min(Spalte - Breite/3,
// maxWidth - Breite), nicht unter 0. Die Spalte zählt Zellen der
// bereinigten Zeile vor dem Treffer (nicht Bytes der Rohzeile).
func TestViewerSearchColumnWithoutWrap(t *testing.T) {
	const ki = "\u0915\u093f"
	cases := []struct {
		name, line string
		want       int
	}{
		// "क?" hat 2 Zellen: maxWidth 202, Spalte 200 -> min(200-26, 202-80)
		{"Treffer am Ende", strings.Repeat("x", 200) + ki, 122},
		{"Treffer in der Mitte", strings.Repeat("x", 100) + ki + strings.Repeat("x", 100), 74},
		{"Treffer am Anfang", ki + strings.Repeat("x", 200), 0},
		{"Treffer sichtbar", strings.Repeat("x", 10) + ki + strings.Repeat("x", 200), 0},
		// 30 CJK (60 Zellen, 90 Bytes) + 20 x: Spalte 80, nicht Byte 110
		{"CJK davor: Zellen statt Bytes", strings.Repeat("\u65e5", 30) + strings.Repeat("x", 20) + ki + strings.Repeat("x", 100), 54},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := vlOpen(t, c.line+"\n", 80, 24)
			m, _ = vlKey(t, m, "f2") // Umbruch aus
			m = vlSearch(t, m, "f7", ki)
			if m.fm.view.message != "" {
				t.Fatalf("Meldung %q, erwartet Treffer", m.fm.view.message)
			}
			if m.fm.view.left != c.want {
				t.Errorf("left = %d, erwartet %d (maxWidth %d)", m.fm.view.left, c.want, m.fm.view.maxWidth)
			}
			assertScreenSize(t, m)
		})
	}
}

// --- Test 9: lowerToOriginalOffset ---

// TestLowerToOriginalOffset prüft die Rückrechnung von Positionen im
// Kleinbuchstaben-Text: "Ⱥ" (U+023A, 2 Bytes) wird zu U+2C65 (3 Bytes),
// ungültiges UTF-8 zu U+FFFD (3 Bytes je Byte). Ohne Umrechnung läge der
// Treffer hinter dem echten Ort (oder mitten in einem Zeichen).
func TestLowerToOriginalOffset(t *testing.T) {
	cases := []struct {
		name, line, query string
		wantByte          int
		wantColumn        int // Zellen der bereinigten Zeile vor dem Treffer
	}{
		{"A-Strich davor", "\u023a\u023a\u023a ziel", "ziel", 7, 4},
		{"A-Strich, Großschreibung", "\u023a\u023a\u023a ZIEL", "ziel", 7, 4},
		{"ungültiges UTF-8 davor", "\xff\xfe ziel", "ziel", 3, 3},
		{"beides", "\xff\u023a\xfe ziel", "ziel", 5, 4},
		{"Treffer am Anfang", "ziel", "ziel", 0, 0},
		{"Treffer am Anfang nach A-Strich", "\u023a", "\u2c65", 0, 0},
		{"Treffer ist das Sonderzeichen selbst", "ab\u023acd", "cd", 4, 3},
		{"nicht vorhanden", "\u023a\u023a", "ziel", -1, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if strings.Contains(c.line, "\u023a") && len(strings.ToLower(c.line)) == len(c.line) {
				t.Fatal("Voraussetzung: ToLower ändert die Länge")
			}
			got := findInLine(c.line, nil, strings.ToLower(c.query))
			if got != c.wantByte {
				t.Fatalf("findInLine(%+q, %q) = %d, erwartet %d", c.line, c.query, got, c.wantByte)
			}
			if got < 0 {
				return
			}
			if _, column := prepareViewLineWidth(c.line[:got]); column != c.wantColumn {
				t.Errorf("Spalte = %d, erwartet %d", column, c.wantColumn)
			}
		})
	}
	// Direkt: Grenzen der Rückrechnung
	if got := lowerToOriginalOffset("abc", 99); got != 3 {
		t.Errorf("hinter dem Ende: %d, erwartet 3 (Länge)", got)
	}
	if got := lowerToOriginalOffset("", 0); got != 0 {
		t.Errorf("leerer Text: %d, erwartet 0", got)
	}
}

// TestViewerSearchColumnAfterSpecialCase prüft den Weg über die Oberfläche:
// "ȺȺȺ ziel" mit der Suche "ziel" liegt in Spalte 4 (nicht 7 oder 8);
// dahinter steht viel Text, damit left die Spalte sichtbar macht. Ebenso
// mit ungültigem UTF-8 vor dem Treffer.
func TestViewerSearchColumnAfterSpecialCase(t *testing.T) {
	for _, c := range []struct {
		name, prefix string
		column       int
	}{
		{"A-Strich", "\u023a\u023a\u023a ", 4},
		{"ungültiges UTF-8", "\xff\xfe ", 3},
		{"beides", "\xff\u023a\xfe ", 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Zeile so lang, dass left = Spalte - Breite/3 nur für Spalten
			// >= 27 greift; also mit viel Text davor sichtbar machen
			line := strings.Repeat("\u023a", 100) + c.prefix + "ziel" + strings.Repeat("y", 100)
			m := vlOpen(t, line+"\n", 80, 24)
			m, _ = vlKey(t, m, "f2")
			m = vlSearch(t, m, "f7", "ziel")
			column := 100 + c.column
			want := min(column-80/3, m.fm.view.maxWidth-80)
			if m.fm.view.message != "" || m.fm.view.left != want {
				t.Errorf("message=%q left=%d, erwartet %d (Spalte %d)", m.fm.view.message, m.fm.view.left, want, column)
			}
		})
	}
}
