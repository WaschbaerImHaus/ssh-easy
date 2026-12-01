// Paket main - Tests für die zellgenaue Anzeige fremder Texte (Build 92)
//
// Prüft filemanager_display.go (displaySafeText, unsafeDisplayRune,
// fitDisplayCells) über sanitizeFileName und in allen Ansichten des
// Datei-Managers:
//   - Tabelle der Umbauten und der unveränderten Namen (Fehler 3: Zeichen
//     mit schwankender Breite ließen Zeilen im Terminal umbrechen).
//   - Jede Zeile jeder Ansicht ist in der Rechnung von lipgloss UND in der
//     eines wcwidth-Terminals (gnome-terminal, conhost) genau termWidth
//     Zellen breit, der Bildschirm genau termHeight Zeilen hoch.
//
// Unsichtbare und schwer lesbare Zeichen stehen nur als \u-Escape im Quelltext
// (source_hygiene_test.go).
//
// @author Kurt Ingwer
// @date   2026-11-30 13:20
package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
)

// --- Test 7: Tabelle ---

// TestSanitizeFileNameDisplayTable prüft die Umbauten und die unveränderten
// Namen. Ersetzt wird jedes Zeichen mit schwankender Breite durch genau ein
// "?", ä/ü/ß, Akzente, Rahmenzeichen, CJK und ZWNJ (Persisch) bleiben.
func TestSanitizeFileNameDisplayTable(t *testing.T) {
	cases := []struct{ name, in, want string }{
		// Ersetzt
		{"Familie (ZWJ-Folge)", "fam\U0001F468\u200d\U0001F469\u200d\U0001F467.txt", "fam\U0001F468?\U0001F469?\U0001F467.txt"},
		{"Herz mit Emoji-Selektor", "herz\u2764\ufe0f.txt", "herz\u2764?.txt"},
		{"Flagge (zwei Flaggenzeichen)", "flagge\U0001F1E9\U0001F1EA.txt", "flagge??.txt"},
		{"einzelnes Flaggenzeichen", "ri\U0001F1E9.txt", "ri?.txt"},
		{"Hautfarbe", "daumen\U0001F44D\U0001F3FD.txt", "daumen\U0001F44D?.txt"},
		// U+20E3 (umschließendes Zeichen, Mn/Me) ist überall 0 Zellen breit und bleibt
		{"Tastenkappe", "key#\ufe0f\u20e3.txt", "key#?\u20e3.txt"},
		{"Devanagari Vokalzeichen", "\u0915\u093f", "\u0915?"},
		// Virama: ZWNJ dahinter statt "?" (Ligatur getrennt, alle Zeichen lesbar)
		{"Devanagari Virama", "\u0928\u092e\u0938\u094d\u0924\u0947", "\u0928\u092e\u0938\u094d\u200c\u0924\u0947"},
		{"halbbreites Kana mit Dakuten", "kana\uff76\uff9e.txt", "kana\uff76?.txt"},
		{"Zeilentrenner U+2028", "zeile\u2028trenner", "zeile?trenner"},
		{"Absatztrenner U+2029", "a\u2029b", "a?b"},
		{"privates Zeichen", "\ue000", "?"},
		{"nicht vergeben", "a\U000e0080b", "a?b"},
		{"ungültiges UTF-8", "a\xffb\xc3", "a?b?"},
		{"Steuerzeichen-Mix", "a\tb\rc\x1b[2Jd\u0085e\u202ef\u200fg\u00adh\u200bi", "a?b?c?[2Jd?e?f?g?h?i"},
		// Zerlegt bzw. zusammengesetzt, aber lesbar
		{"Thai SARA AM wird zerlegt", "\u0e01\u0e33", "\u0e01\u0e4d\u0e32"},
		{"Lao AM wird zerlegt", "\u0e81\u0eb3", "\u0e81\u0ecd\u0eb2"},
		{"Hangul-Jamo L+V+T wird Silbe", "\u1100\u1161\u11a8", "\uac01"},
		{"Hangul-Jamo L+V wird Silbe", "\u1100\u1161", "\uac00"},
		// Unverändert
		{"Umlaute, Akzente, Griechisch, Kyrillisch", "Grüße \u00e9\u00e8 \u03b1\u03b2 \u043f\u0440\u0438\u0432\u0435\u0442.txt", "Grüße \u00e9\u00e8 \u03b1\u03b2 \u043f\u0440\u0438\u0432\u0435\u0442.txt"},
		{"zerlegtes e + Akzent", "cafe\u0301", "cafe\u0301"},
		{"persisch mit ZWNJ", "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645", "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645"},
		{"Ambiguous-Zeichen", "\u00a7\u00b0\u2460\u216b", "\u00a7\u00b0\u2460\u216b"},
		{"Rahmenzeichen", "\u2500\u2502\u250c", "\u2500\u2502\u250c"},
		{"CJK", "\u4e2d\u6587\u540d\u5b57.txt", "\u4e2d\u6587\u540d\u5b57.txt"},
		{"Emoji einzeln", "\U0001F468.txt", "\U0001F468.txt"},
		{"Leerzeichen-Name", "     ", "     "},
		{"leer", "", ""},
		{"ASCII", "normal-1_2.txt", "normal-1_2.txt"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := sanitizeFileName(c.in)
			if got != c.want {
				t.Errorf("sanitizeFileName(%q) = %q, erwartet %q", c.in, got, c.want)
			}
			// Gilt für jedes Ergebnis: stabil (zweites Bereinigen ändert nichts)
			if again := sanitizeFileName(got); again != got {
				t.Errorf("zweites sanitizeFileName(%q) = %q, erwartet unverändert", got, again)
			}
		})
	}
}

// TestSanitizeFileNameWidthMatchesTerminal prüft für jedes Ergebnis der
// Tabelle und für ein Raster aus Zeichen: Die Breite nach lipgloss ist die
// Breite eines wcwidth-Terminals (Unterschied = Zeilenumbruch im Terminal).
func TestSanitizeFileNameWidthMatchesTerminal(t *testing.T) {
	inputs := []string{}
	for _, n := range displayProblemNames() {
		inputs = append(inputs, n.name)
	}
	// Zeichen einzeln und hinter einem Buchstaben, dazu die Kombination mit
	// jedem Zeichen des Rasters davor und danach
	grid := []rune{'a', 0x0301, 0x093f, 0x094d, 0x0e33, 0x0e48, 0x200d, 0x200c, 0xfe0f, 0x1f3fd,
		0x1f1e9, 0x20e3, 0xff76, 0xff9e, 0x1100, 0x1161, 0x11a8, 0x4e2d, 0x1f468, 0x2764, 0x0d4e, 0x2028}
	for _, a := range grid {
		for _, b := range grid {
			inputs = append(inputs, string([]rune{a, b}), "x"+string([]rune{a, b})+"y")
		}
	}
	for _, in := range inputs {
		got := sanitizeFileName(in)
		if lib, term := ansi.StringWidth(got), wcwidthCells(got); lib != term {
			t.Errorf("sanitizeFileName(%+q) = %+q: lipgloss %d Zellen, wcwidth %d", in, got, lib, term)
		}
	}
}

// --- Test 6: alle Ansichten, alle Größen ---

// displayName ist ein Problemname mit Kurzbezeichnung.
type displayName struct{ key, name string }

// displayProblemNames liefert die Namen, bei denen Terminals verschieden
// rechnen (und ein paar harmlose zur Gegenprobe).
func displayProblemNames() []displayName {
	return []displayName{
		{"familie", "fam\U0001F468\u200d\U0001F469\u200d\U0001F467.txt"},
		{"herz-fe0f", "herz\u2764\ufe0f.txt"},
		{"hautfarbe", "daumen\U0001F44D\U0001F3FD.txt"},
		{"flagge", "flagge\U0001F1E9\U0001F1EA.txt"},
		{"flaggenzeichen", "ri\U0001F1E9.txt"},
		{"tastenkappe", "key#\ufe0f\u20e3.txt"},
		{"devanagari", "hindi\u0915\u093f.txt"},
		{"kana-halbbreit", "kana\uff76\uff9e.txt"},
		{"zeilentrenner", "zeile\u2028trenner.txt"},
		{"regenbogenflagge", "regen\U0001F3F3\ufe0f\u200d\U0001F308.txt"},
		{"thai", "thai\u0e17\u0e35\u0e48.txt"},
		{"thai-sara-am", "thai\u0e01\u0e33.txt"},
		{"cjk", "\u4e2d\u6587\u540d\u5b57.txt"},
		{"mehrdeutig", "\u00a7\u00b0\u2460\u216b.txt"},
		{"nur-leerzeichen", "     "},
		{"lang-300", strings.Repeat("x", 300) + ".txt"},
		{"lang-familien", strings.Repeat("\U0001F468\u200d\U0001F469\u200d\U0001F467", 40) + ".txt"},
		{"lang-cjk", strings.Repeat("\u4e2d", 150) + ".txt"},
		{"steuerzeichen", "a\tb\rc\x1b[2Jd\u0085e\u202ef\u200fg\u00adh\u200bi.txt"},
		{"hangul-jamo", "hangul\u1100\u1161\u11a8.txt"},
		{"zerlegtes-e", "cafe\u0301.txt"},
		{"persisch-zwnj", "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645.txt"},
		{"umlaute", "Grüße.txt"},
	}
}

// wcwidthCells zählt die Zellen eines Textes wie ein Terminal ohne
// Graphem-Bündelung (gnome-terminal/VTE, conhost): kombinierende Zeichen
// (Mn, Me) und Formatzeichen (Cf) 0, sonst runewidth ohne "Ambiguous = breit".
func wcwidthCells(s string) int {
	cond := &runewidth.Condition{EastAsianWidth: false}
	n := 0
	for _, r := range ansi.Strip(s) {
		if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) {
			continue
		}
		n += cond.RuneWidth(r)
	}
	return n
}

// checkDisplayScreen prüft eine Ansicht und liefert die Zahl der Abweichungen
// (jede wird mit t.Errorf gemeldet): Zeilenzahl, Breite nach lipgloss,
// Breite nach wcwidth, keine Tabs/CR/U+2028.
func checkDisplayScreen(t *testing.T, view, key string, m AppModel) int {
	t.Helper()
	bad := 0
	lines := strings.Split(m.View(), "\n")
	if len(lines) != m.termHeight {
		t.Errorf("%s/%s %dx%d: %d Zeilen, erwartet %d", view, key, m.termWidth, m.termHeight, len(lines), m.termHeight)
		bad++
	}
	for i, l := range lines {
		lib, term := ansi.StringWidth(l), wcwidthCells(l)
		if lib != m.termWidth || term != m.termWidth {
			t.Errorf("%s/%s %dx%d Zeile %d: lipgloss %d, wcwidth %d, erwartet %d: %q",
				view, key, m.termWidth, m.termHeight, i, lib, term, m.termWidth, strings.TrimRight(ansi.Strip(l), " "))
			bad++
		}
		if strings.ContainsAny(l, "\t\r\u2028\u2029") {
			t.Errorf("%s/%s %dx%d Zeile %d enthält Tab, CR oder Zeilentrenner: %q", view, key, m.termWidth, m.termHeight, i, l)
			bad++
		}
	}
	return bad
}

// displayViews rendert die sieben Ansichten für einen Namen und prüft sie.
func displayViews(t *testing.T, n displayName, width, height int) {
	t.Helper()
	src, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
	src.addFile("/srv/a/"+n.name, "inhalt", 0o644, time.Now())
	m := openCopyManager(t, src, dst)
	m.termWidth, m.termHeight = width, height
	m = cursorTo(t, m, n.name)
	// 1. Fenster (Liste und Infozeile)
	checkDisplayScreen(t, "fenster", n.key, m)
	// 2. Statusmeldung (wie nach F7)
	m.fm.message = fmt.Sprintf(m.tr(txtFMMkdirDone), sanitizeFileName(n.name))
	checkDisplayScreen(t, "meldung", n.key, m)
	m.fm.message = ""
	// 3. Kopier-Rückfrage
	m.fm.copy.names, m.fm.copy.source = []string{n.name}, 0
	m.fm.dialog = fmDialogCopyConfirm
	checkDisplayScreen(t, "rueckfrage", n.key, m)
	// 4. Fortschritt
	m.fm.dialog = fmDialogCopying
	m.fm.copy.copyProgress = copyProgress{current: "/srv/a/" + n.name, totalFiles: 1, totalBytes: 6}
	checkDisplayScreen(t, "fortschritt", n.key, m)
	// 5. Überschreiben
	m.fm.dialog = fmDialogOverwrite
	m.fm.copy.conflictPath = "/srv/b/" + n.name
	checkDisplayScreen(t, "ueberschreiben", n.key, m)
	// 6. Löschen-Rückfrage
	m.fm.dialog = fmDialogDeleteConfirm
	m.fm.del.names = []string{n.name}
	checkDisplayScreen(t, "loeschfrage", n.key, m)
	// 7. Löschfortschritt
	m.fm.dialog = fmDialogDeleting
	m.fm.del.progress = deleteProgress{current: "/srv/a/" + n.name}
	checkDisplayScreen(t, "loeschfortschritt", n.key, m)
}

// TestDisplayProblemNamesFitEveryView prüft alle Problemnamen in 80x24,
// 120x30 und 40x12 über alle sieben Ansichten: Jede Zeile hat genau
// termWidth Zellen (lipgloss und wcwidth), der Bildschirm genau termHeight
// Zeilen. Ohne displaySafeText laufen Zeilen im Terminal über oder bleiben
// kürzer, und der Rest der Zeile verschiebt sich.
func TestDisplayProblemNamesFitEveryView(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 30}, {40, 12}} {
		for _, n := range displayProblemNames() {
			t.Run(fmt.Sprintf("%dx%d/%s", size[0], size[1], n.key), func(t *testing.T) {
				displayViews(t, n, size[0], size[1])
			})
		}
	}
}

// TestDisplayProblemNamesFitEveryTheme prüft dieselben Ansichten in allen
// Farbmodi mit Farbausgabe (Farbcodes dürfen keine Breite verändern) in der
// mittleren und der kleinen Größe.
func TestDisplayProblemNamesFitEveryTheme(t *testing.T) {
	withColorProfile(t)
	for theme := range fmThemes {
		for _, size := range [][2]int{{80, 24}, {40, 12}} {
			for _, n := range displayProblemNames() {
				src, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
				src.addFile("/srv/a/"+n.name, "inhalt", 0o644, time.Now())
				m := openCopyManager(t, src, dst)
				m.fm.theme = theme
				m.termWidth, m.termHeight = size[0], size[1]
				m = cursorTo(t, m, n.name)
				checkDisplayScreen(t, fmt.Sprintf("theme%d-fenster", theme), n.key, m)
				m.fm.copy.names, m.fm.copy.source = []string{n.name}, 0
				m.fm.dialog = fmDialogCopying
				m.fm.copy.copyProgress = copyProgress{current: "/srv/a/" + n.name, totalFiles: 1, totalBytes: 6}
				checkDisplayScreen(t, fmt.Sprintf("theme%d-fortschritt", theme), n.key, m)
			}
		}
	}
}
