// Paket main - Tests für den Schnellweg und die Ränder der zellgenauen
// Anzeige (Build 92)
//
// Ergänzt filemanager_display_test.go (Tabelle, alle Ansichten) um:
//   - die Schnellweg-Tabelle displayFastRanges: jedes Zeichen sicher, in
//     lipgloss und im Terminal gleich breit und mit nichts davor, danach
//     oder mit sich selbst gebündelt (Gegenprobe: ein Zeichen mit anderer
//     Breite, z. B. U+25FD, muss den Test scheitern lassen);
//   - displaySafeTextWidth: reine Schnellweg-Texte kommen unverändert zurück;
//   - übrig gebliebene Anfangslaute (L-Jamo) und Devanagari-Virama;
//   - guardDisplayEdges: Texte, die sich mit der Vorlage davor oder dahinter
//     bündeln würden (「%s」, „%s“, क%s, %sक, %s를 삭제);
//   - eine Zufallsprüfung mit festem Seed über Indisch, Thai, Jamo, Emoji,
//     Akzente und Halbbreite.
//
// Als Maßstab dient ein vom Produktivcode unabhängiges wcwidth-Modell
// (wcwidthCells / dfModelWidth: Mn, Me und Cf 0 Zellen, sonst
// runewidth.Condition{EastAsianWidth: false}); der Test prüft den Code so
// nicht nur gegen sich selbst.
//
// Unsichtbare und schwer lesbare Zeichen stehen nur als \u-Escape im
// Quelltext (source_hygiene_test.go).
//
// @author Kurt Ingwer
// @date   2026-12-01 16:45
package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
)

// dfModelCond - Breiten ohne "Ambiguous = breit" (unabhängig vom Produktivcode)
var dfModelCond = &runewidth.Condition{EastAsianWidth: false}

// dfModelWidth ist die Terminalbreite eines Zeichens im wcwidth-Modell des
// Tests: Mn, Me, Cf = 0, sonst runewidth ohne "Ambiguous = breit".
func dfModelWidth(r rune) int {
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) {
		return 0
	}
	return max(dfModelCond.RuneWidth(r), 0)
}

// dfTemplates sind Vorlagen, in die ein bereinigter Name gesetzt wird:
// Klammern, Anführungszeichen, ein indischer Konsonant davor bzw. dahinter
// (Ligatur-Regel GB9c) und ein koreanischer Satz (Silbe hinter dem Namen).
var dfTemplates = []string{
	"\u300c%s\u300d",
	"\u201e%s\u201c",
	"\u0915%s",
	"%s\u0915",
	"%s\ub97c \uc0ad\uc81c",
}

// dfCheckWidths prüft einen fertigen Text: lipgloss, das wcwidth-Modell und
// terminalTextWidth rechnen gleich. Liefert false bei einer Abweichung.
func dfCheckWidths(t *testing.T, what, text string) bool {
	t.Helper()
	lib, model, term := ansi.StringWidth(text), wcwidthCells(text), terminalTextWidth(text)
	if lib != model || lib != term {
		t.Errorf("%s %+q: lipgloss %d, wcwidth-Modell %d, terminalTextWidth %d", what, text, lib, model, term)
		return false
	}
	return true
}

// dfCheckTemplates prüft den Text allein und in allen Vorlagen.
func dfCheckTemplates(t *testing.T, name, safe string) bool {
	t.Helper()
	ok := dfCheckWidths(t, name+" allein", safe)
	for _, tpl := range dfTemplates {
		ok = dfCheckWidths(t, fmt.Sprintf("%s in %q", name, tpl), fmt.Sprintf(tpl, safe)) && ok
	}
	return ok
}

// --- Test 5: Schnellweg-Tabelle ---

// TestDisplayFastRangesTable prüft die Tabelle displayFastRanges: aufsteigend
// und ohne Überlappung, und für JEDES Zeichen darin: nicht unsafeDisplayRune;
// ansi.StringWidth, terminalRuneWidth, das unabhängige Modell und die Tabelle
// nennen dieselbe Breite; die Graphem-Zerlegung trennt es von "一" davor und
// danach und von sich selbst (r+一, 一+r, r+r). Ein Zeichen, das sich bündelt
// oder anders breit ist, würde ungeprüft angezeigt und Zeilen verschieben.
func TestDisplayFastRangesTable(t *testing.T) {
	const wide = "\u4e00"
	if len(displayFastRanges) == 0 {
		t.Fatal("Tabelle leer")
	}
	prev := rune(-1)
	checked, failures := 0, 0
	report := func(format string, args ...any) {
		failures++
		if failures <= 30 {
			t.Errorf(format, args...)
		}
	}
	for i, rg := range displayFastRanges {
		if rg.lo > rg.hi {
			t.Fatalf("Bereich %d: lo U+%04X > hi U+%04X", i, rg.lo, rg.hi)
		}
		if rg.lo <= prev {
			t.Fatalf("Bereich %d (U+%04X-U+%04X) nicht aufsteigend oder überlappt (vorher bis U+%04X)", i, rg.lo, rg.hi, prev)
		}
		if rg.width != 1 && rg.width != 2 {
			t.Fatalf("Bereich %d: Breite %d", i, rg.width)
		}
		prev = rg.hi
		for r := rg.lo; r <= rg.hi; r++ {
			checked++
			s := string(r)
			if !utf8.ValidString(s) || r == utf8.RuneError {
				report("U+%04X ist kein gültiges Zeichen", r)
				continue
			}
			if unsafeDisplayRune(r) {
				report("U+%04X in der Tabelle, aber unsafeDisplayRune", r)
			}
			if got := ansi.StringWidth(s); got != rg.width {
				report("U+%04X: ansi.StringWidth %d, Tabelle %d", r, got, rg.width)
			}
			if got := terminalRuneWidth(r); got != rg.width {
				report("U+%04X: terminalRuneWidth %d, Tabelle %d", r, got, rg.width)
			}
			if got := dfModelWidth(r); got != rg.width {
				report("U+%04X: wcwidth-Modell %d, Tabelle %d", r, got, rg.width)
			}
			if got := displayFastWidth(r); got != rg.width {
				report("U+%04X: displayFastWidth %d, Tabelle %d", r, got, rg.width)
			}
			for _, c := range []struct{ text, want, name string }{
				{s + wide, s, "r+\u4e00"}, {wide + s, wide, "\u4e00+r"}, {s + s, s, "r+r"},
			} {
				if cluster, _ := ansi.FirstGraphemeCluster(c.text, ansi.GraphemeWidth); cluster != c.want {
					report("U+%04X bündelt sich (%s): erster Cluster %+q, erwartet %+q", r, c.name, cluster, c.want)
				}
			}
		}
	}
	if failures > 30 {
		t.Errorf("... insgesamt %d Abweichungen", failures)
	}
	if checked < 40000 {
		t.Errorf("nur %d Zeichen geprüft, erwartet über 40000 (Tabelle gekürzt?)", checked)
	}
}

// TestDisplayFastWidthOutsideTable prüft, dass displayFastWidth außerhalb der
// Tabelle 0 liefert (gegen eine einfache lineare Suche): Steuerzeichen, DEL,
// C1, U+FFFD, Ersatzhälften, die Lücken der Tabelle und alles hinter U+FF60.
func TestDisplayFastWidthOutsideTable(t *testing.T) {
	linear := func(r rune) int {
		for _, rg := range displayFastRanges {
			if r >= rg.lo && r <= rg.hi {
				return rg.width
			}
		}
		return 0
	}
	for r := rune(-2); r < 0x30000; r++ {
		want := linear(r)
		if r >= 0x20 && r < 0x7f {
			want = 1
		}
		if got := displayFastWidth(r); got != want {
			t.Fatalf("displayFastWidth(U+%04X) = %d, erwartet %d", r, got, want)
		}
	}
	for _, r := range []rune{0, 0x09, 0x0a, 0x0d, 0x1b, 0x1f, 0x7f, 0x80, 0x9f, 0xad, 0xfffd, 0xd800, 0xdfff, 0x10ffff, 0x110000, 0x25fd, 0x25fe, 0x2630, 0x20e3, 0x200c, 0x200d} {
		if got := displayFastWidth(r); got != 0 {
			t.Errorf("displayFastWidth(U+%04X) = %d, erwartet 0", r, got)
		}
	}
	// Die Ränder der Tabelle selbst
	for _, c := range []struct {
		r rune
		w int
	}{{0x20, 1}, {0x7e, 1}, {0xa0, 1}, {0xac, 1}, {0xae, 1}, {0x4e00, 2}, {0x9fff, 2}, {0xac00, 2}, {0xd7a3, 2}, {0xff01, 2}, {0xff60, 2}, {0x25ff, 1}, {0x303f, 1}} {
		if got := displayFastWidth(c.r); got != c.w {
			t.Errorf("displayFastWidth(U+%04X) = %d, erwartet %d", c.r, got, c.w)
		}
	}
}

// --- Test 6: Schnellweg liefert unverändert ---

// TestDisplaySafeTextWidthFastPathUnchanged prüft: Texte nur aus
// Schnellweg-Zeichen kommen unverändert zurück, die Breite ist genau
// ansi.StringWidth (und die des wcwidth-Modells); fastDisplayWidth lehnt
// alles andere ab (Steuerzeichen, DEL, ungültiges UTF-8, U+FFFD, Akzente,
// Zeichen mit schwankender Breite).
func TestDisplaySafeTextWidthFastPathUnchanged(t *testing.T) {
	fast := []string{
		"", " ", "normal-1_2.txt", "Grüße aus München",
		"\u043f\u0440\u0438\u0432\u0435\u0442 \u03b1\u03b2\u03b3", "\u4e2d\u6587\u540d\u5b57.txt",
		"\u30c6\u30b9\u30c8\u3042\u3044\u3046", "\uc548\ub155\ud558\uc138\uc694", "\u2500\u2502\u250c",
		"\uff21\uff22\uff23", "\u00a7\u00b0 \u00e9\u00e8", "\u3000\u300c\u300d",
	}
	// Dazu Zufallstexte aus der Tabelle (fester Seed)
	rng := rand.New(rand.NewPCG(7, 11))
	for i := 0; i < 300; i++ {
		var b strings.Builder
		for n := rng.IntN(12); n >= 0; n-- {
			rg := displayFastRanges[rng.IntN(len(displayFastRanges))]
			b.WriteRune(rg.lo + rune(rng.IntN(int(rg.hi-rg.lo)+1)))
		}
		fast = append(fast, b.String())
	}
	for _, s := range fast {
		got, width := displaySafeTextWidth(s)
		if got != s {
			t.Errorf("Schnellweg änderte %+q zu %+q", s, got)
		}
		if lib := ansi.StringWidth(s); width != lib || width != wcwidthCells(s) {
			t.Errorf("%+q: Breite %d, lipgloss %d, wcwidth-Modell %d", s, width, lib, wcwidthCells(s))
		}
		if fw, ok := fastDisplayWidth(s); !ok || fw != width {
			t.Errorf("fastDisplayWidth(%+q) = %d, %v, erwartet %d, true", s, fw, ok, width)
		}
		if displaySafeText(s) != s {
			t.Errorf("displaySafeText(%+q) geändert", s)
		}
	}
	slow := []string{
		"a\tb", "a\x00b", "\x7f", "a\x1bb", "\x85", "\xff", "ab\xc3", "\ufffd", "a\u0301", "\u00ad", "\u2764", "\u25fd", "\u2630",
		"\u0915", "\u0e01", "\u200d", "\u200c", "\u202e", "\ufe0f", "\U0001F468", "\uff76", "\uff9e", "\u3099", "\ue000", "\u1100",
		"\u2028", "\u0483", "\u20e3",
	}
	for _, s := range slow {
		if w, ok := fastDisplayWidth(s); ok {
			t.Errorf("fastDisplayWidth(%+q) = %d, true, erwartet false", s, w)
		}
		// Der langsame Weg liefert trotzdem eine Breite, die zum Ergebnis passt
		got, width := displaySafeTextWidth(s)
		if width != ansi.StringWidth(got) || width != wcwidthCells(got) {
			t.Errorf("displaySafeTextWidth(%+q) = %+q, %d: lipgloss %d, wcwidth-Modell %d", s, got, width, ansi.StringWidth(got), wcwidthCells(got))
		}
		if !utf8.ValidString(got) {
			t.Errorf("Ergebnis für %+q ist kein gültiges UTF-8: %+q", s, got)
		}
	}
}

// --- Test 12: L-Jamo ---

// TestSanitizeFileNameLeftoverLeadingJamo prüft: Ein übrig gebliebener
// Anfangslaut (L-Jamo, U+1100-U+115F, U+A960-U+A97F) wird "?", weil er sich
// mit einer FOLGENDEN Silbe bündelt - auch mit einer, die erst die
// Übersetzung hinter dem Namen setzt ("%s를 삭제": lipgloss 10, Terminal 12
// Zellen). Anfangslaut + Vokal wird dagegen zur Silbe. Gegenprobe: ohne die
// Regel bliebe "abc" + U+1100 stehen und der Satz wäre im Terminal breiter.
func TestSanitizeFileNameLeftoverLeadingJamo(t *testing.T) {
	const suffix = "\ub97c \uc0ad\uc81c" // "\ub97c \uc0ad\uc81c"
	cases := []struct{ name, in, want string }{
		{"am Ende", "abc\u1100", "abc?"},
		{"allein", "\u1100", "?"},
		{"zwei", "\u1100\u1100", "??"},
		{"letzter Anfangslaut", "x\u115f", "x?"},
		{"Erweiterung A", "\ua960x", "?x"},
		{"Erweiterung A Ende", "x\ua97c", "x?"},
		{"zusammengesetzt bleibt Silbe", "\u1100\u1161", "\uac00"},
		{"Silbe, dann Anfangslaut", "\u1100\u1161\u1100", "\uac00?"},
		{"vor einer fertigen Silbe", "\u1100\uac00", "?\uac00"},
		{"Silbe mit Schlusslaut", "\u1100\u1161\u11a8", "\uac01"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := sanitizeFileName(c.in)
			if got != c.want {
				t.Errorf("sanitizeFileName(%+q) = %+q, erwartet %+q", c.in, got, c.want)
			}
			dfCheckWidths(t, "Ergebnis", got)
			dfCheckWidths(t, "Ergebnis + Satz", got+suffix)
			dfCheckWidths(t, "Satz + Ergebnis", suffix+got)
			// Vorlagen mit dem NAMEN und der Silbe dahinter
			dfCheckTemplates(t, c.name, got)
		})
	}
	// Die Zahl der Zellen im Satz selbst (Silben je 2 Zellen)
	if got, want := ansi.StringWidth(sanitizeFileName("abc\u1100")+suffix), 3+1+2+1+2+2; got != want {
		t.Errorf("Breite von \"abc?\" + Satz = %d, erwartet %d", got, want)
	}
}

// --- Test 13: Devanagari-Virama ---

// TestSanitizeFileNameDevanagariZWNJ prüft: Das Virama (U+094D) bündelt
// Konsonanten zu einer Ligatur, die lipgloss anders breit rechnet als ein
// wcwidth-Terminal. Statt "?" setzt die Anzeige einen ZWNJ hinter das
// Virama (alle Zeichen bleiben lesbar, ZWNJ hat überall 0 Zellen); Vokalzeichen
// (Mc) werden "?". Die Breite ist in lipgloss und im Modell gleich.
func TestSanitizeFileNameDevanagariZWNJ(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"\u0928\u092e\u0938\u094d\u0924\u0947", "\u0928\u092e\u0938\u094d\u0924\u0947", "\u0928\u092e\u0938\u094d\u200c\u0924\u0947"},
		{"\u0939\u093f\u0928\u094d\u0926\u0940", "\u0939\u093f\u0928\u094d\u0926\u0940", "\u0939?\u0928\u094d\u200c\u0926?"},
		{"\u0928\u094d am Ende", "\u0928\u094d", "\u0928\u094d\u200c"},
		{"Virama allein", "\u094d", "\u094d"},
		{"Virama vor Konsonant", "\u094d\u0915", "\u094d?"},
		{"zwei Ligaturen", "\u0915\u094d\u0937 \u0924\u094d\u0930", "\u0915\u094d\u200c\u0937 \u0924\u094d\u200c\u0930"},
		{"Virama mit ASCII dahinter", "\u0915\u094dx", "\u0915\u094dx"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := sanitizeFileName(c.in)
			if got != c.want {
				t.Errorf("sanitizeFileName(%+q) = %+q, erwartet %+q", c.in, got, c.want)
			}
			dfCheckTemplates(t, c.name, got)
			if again := sanitizeFileName(got); again != got {
				t.Errorf("zweites sanitizeFileName(%+q) = %+q, erwartet unverändert", got, again)
			}
		})
	}
}

// --- Test 14: Ränder ---

// TestSanitizeFileNameEdgesInTemplates prüft guardDisplayEdges: Ein
// Vokalzeichen oder halbbreites Zeichen am Anfang wird "?"; ein
// Konsonant-Virama am Ende bekommt ZWNJ. In allen Vorlagen (Klammern,
// Anführungszeichen, क davor und dahinter, koreanische Silbe dahinter)
// rechnen lipgloss und das wcwidth-Modell gleich - auch bei einem
// Malayalam-Virama (U+0D4D) am Anfang. Gegenprobe: ohne guardDisplayEdges
// bündelt sich "क" + "\u093f" bzw. "ﾞ" mit dem Zeichen davor.
func TestSanitizeFileNameEdgesInTemplates(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"Vokalzeichen am Anfang", "\u093fabc", "?abc"},
		{"Dakuten am Anfang", "\uff9ex", "?x"},
		{"Handakuten am Anfang", "\uff9fx", "?x"},
		{"Malayalam-Virama am Anfang", "\u0d4dabc", "\u0d4dabc"},
		{"Malayalam-Virama + Konsonant", "\u0d4d\u0d15", "\u0d4d?"},
		{"Devanagari-Virama am Anfang", "\u094d\u0915", "\u094d?"},
		{"Konsonant + Virama am Ende", "\u0915\u094d", "\u0915\u094d\u200c"},
		{"Virama + ZWNJ am Ende", "\u0915\u094d\u200c", "\u0915\u094d\u200c"},
		{"Bengali-Virama am Ende", "\u0995\u09cd", "\u0995\u09cd\u200c"},
		{"Tamil-Pulli am Ende", "\u0b95\u0bcd", "\u0b95\u0bcd"},
		{"Akzent am Anfang", "\u0301a", "\u0301a"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := sanitizeFileName(c.in)
			if c.want != "" && got != c.want {
				t.Errorf("sanitizeFileName(%+q) = %+q, erwartet %+q", c.in, got, c.want)
			}
			dfCheckTemplates(t, c.name, got)
		})
	}
}

// --- Test 15: Zufallsprüfung ---

// dfAlphabets sind die Zeichengruppen der Zufallsprüfung.
var dfAlphabets = [][]rune{
	// Devanagari: Konsonanten, Vokalzeichen (Mc/Mn), Virama, Nukta, Ziffern
	[]rune("\u0915\u0916\u0917\u0928\u092e\u0938\u0924\u0939\u0926\u0930\u093e\u093f\u0940\u0941\u0947\u094d\u094d\u093c\u0902\u0903\u0966"),
	// Bengali, Tamil, Malayalam (Virama/Pulli), Gujarati, Telugu
	[]rune("\u0995\u09cd\u09be\u09bf\u0b95\u0bcd\u0bbf\u0d15\u0d4d\u0d4e\u0d3e\u0a95\u0acd\u0c15\u0c4d"),
	// Thai und Lao: Buchstaben, Tonzeichen, SARA AM, Vokale
	[]rune("\u0e01\u0e02\u0e17\u0e48\u0e49\u0e33\u0e31\u0e34\u0e38\u0e3a\u0e81\u0eb3\u0ec8"),
	// Hangul-Jamo (L, V, T, Erweiterungen) und fertige Silben
	[]rune("\u1100\u1112\u115f\u1161\u1175\u11a8\u11ff\ua960\ua97c\ud7b0\ud7c6\ud7cb\ud7fb\uac00\ud55c\uae00"),
	// Emoji: Mensch, ZWJ, Selektor, Hautfarbe, Flaggenzeichen, Tastenkappe, Herz
	[]rune("\U0001F468\U0001F469\U0001F600\u200d\ufe0f\ufe0e\U0001F3FD\U0001F1E9\U0001F1EA\u20e3\u2764\u2600\u25fd"),
	// Akzente und Verbindungszeichen
	[]rune("a\u0301\u0308e\u0327\u0483\u20d0\u200c\u0345"),
	// Halbbreite, Vollbreite, CJK, Kana
	[]rune("\uff76\uff9e\uff9f\uff71\uff21\u65e5\u672c\u3042\u30ab\u3099\u309a"),
	// Format- und Steuerzeichen, Trenner, Prepend
	[]rune("\u00ad\u200b\u202e\u2028\u2029\u0600\u06dd\u070f\u0d4e\x1b\x7f\u0085"),
	// ASCII und Umlaute
	[]rune("abcXYZ019 ._-äüß"),
}

// TestSanitizeFileNameRandomizedWidthParity prüft mit festem Seed rund
// 50.000 zufällige Texte (1 bis 10 Zeichen aus gemischten Gruppen, dazu
// ungültiges UTF-8): Das Ergebnis ist gültiges UTF-8 ohne unsichere Zeichen,
// lipgloss, terminalTextWidth und das wcwidth-Modell rechnen für das
// Ergebnis allein UND in allen Vorlagen gleich, displaySafeTextWidth meldet
// die richtige Breite, und ein zweites Bereinigen ändert nichts. Die
// Laufzeit ist auf rund 2,5 s begrenzt (langsamere Läufe, z. B. mit -race,
// prüfen weniger Texte); mindestens 5000 müssen laufen.
func TestSanitizeFileNameRandomizedWidthParity(t *testing.T) {
	const wantTexts, minTexts = 50000, 5000
	rng := rand.New(rand.NewPCG(20261201, 92))
	deadline := time.Now().Add(2500 * time.Millisecond)
	failures := 0
	n := 0
	for ; n < wantTexts; n++ {
		if n >= minTexts && time.Now().After(deadline) {
			break
		}
		var b strings.Builder
		for k := 1 + rng.IntN(10); k > 0; k-- {
			// Meist aus EINER Gruppe pro Zeichen, selten ungültiges UTF-8
			if rng.IntN(60) == 0 {
				b.WriteByte(byte(0x80 + rng.IntN(0x80)))
				continue
			}
			alpha := dfAlphabets[rng.IntN(len(dfAlphabets))]
			b.WriteRune(alpha[rng.IntN(len(alpha))])
		}
		in := b.String()
		safe := sanitizeFileName(in)
		bad := false
		if !utf8.ValidString(safe) {
			t.Errorf("sanitizeFileName(%+q) = %+q ist kein gültiges UTF-8", in, safe)
			bad = true
		}
		for _, r := range safe {
			if r != displayZWNJ && unsafeDisplayRune(r) {
				t.Errorf("sanitizeFileName(%+q) = %+q enthält unsicheres Zeichen U+%04X", in, safe, r)
				bad = true
				break
			}
		}
		if _, w := displaySafeTextWidth(in); w != ansi.StringWidth(safe) {
			t.Errorf("displaySafeTextWidth(%+q) meldet %d, lipgloss rechnet %d für %+q", in, w, ansi.StringWidth(safe), safe)
			bad = true
		}
		if !dfCheckTemplates(t, fmt.Sprintf("Eingabe %+q ->", in), safe) {
			bad = true
		}
		if again := sanitizeFileName(safe); again != safe {
			t.Errorf("zweites sanitizeFileName(%+q) = %+q, erwartet unverändert", safe, again)
			bad = true
		}
		if bad {
			if failures++; failures >= 10 {
				t.Fatalf("Abbruch nach %d fehlerhaften Texten (von %d geprüften)", failures, n+1)
			}
		}
	}
	if n < minTexts {
		t.Fatalf("nur %d Texte geprüft", n)
	}
	t.Logf("%d zufällige Texte geprüft", n)
}
