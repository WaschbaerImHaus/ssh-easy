// Paket main - Datei-Manager (MC-Modus): zellsichere Anzeige fremder Texte
//
// Dateinamen, Pfade und Fehlertexte vom Server landen in Zeilen fester
// Breite (Fenster, Dialoge, Statuszeile). Lipgloss misst Breiten mit
// Graphem-Bündelung (Unicode-Cluster, z. B. Familie aus drei Emoji mit
// U+200D-Verbindern = 1 Cluster, 2 Zellen).
// Viele Terminals bündeln aber nicht oder anders:
//   - gnome-terminal (VTE, Linux Mint) und conhost zählen je Zeichen
//     (wcwidth): dieselbe Familie = 6 Zellen, Herz U+2764 + U+FE0F = 1 Zelle,
//     U+0915 U+093F (Vokalzeichen) = 2 Zellen, U+FF76 U+FF9E = 2 Zellen;
//   - tmux 3.6/Windows Terminal bündeln, aber z. B. Daumen + Hautfarbe
//     (U+1F44D U+1F3FD) = 4 bzw. Tastenkappe "#" U+FE0F U+20E3 = 2 Zellen,
//     wo lipgloss 2 bzw. 1 rechnet.
//
// Ist eine Zeile im Terminal breiter als berechnet, bricht sie um, der
// Bildschirm rollt und der untere Teil rutscht nach oben; ist sie schmaler,
// verschiebt sich der Rest der Zeile (Fehler 3, Build 92).
//
// Deshalb ersetzt die Anzeige (nie die Dateioperation!) jedes Zeichen,
// dessen Breite nicht eindeutig ist, durch "?". Übrig bleiben nur Zeichen,
// für die lipgloss und ein wcwidth-Terminal dieselbe Breite rechnen.
//
// Bewusst NICHT ersetzt: Zeichen mit East-Asian-Width "Ambiguous". Dazu
// gehören ä, ü, ß, é, Griechisch und die Rahmenzeichen selbst; alle
// gängigen Terminals zeigen sie in der Standardeinstellung 1 Zelle breit.
// Ein Terminal mit "Ambiguous = breit" zerlegt ohnehin jeden Rahmen.
//
// Tempo (F3-Betrachter, bis 16 MiB): Texte nur aus Zeichen der Tabelle
// displayFastRanges (Latein, Griechisch, Kyrillisch, Satz- und
// Rahmenzeichen, CJK, Kana, Hangul-Silben) brauchen keine Messung mit
// lipgloss; alles andere wird Cluster für Cluster geprüft und nur ein
// abweichender Cluster Zeichen für Zeichen repariert.
//
// @author Kurt Ingwer
// @date   2026-12-01 16:05
package main

import (
	"sort"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
)

// displayWidthCond - Breiten ohne "Ambiguous = breit", unabhängig von
// LANG/RUNEWIDTH_EASTASIAN (runewidth.DefaultCondition liest die Umgebung).
var displayWidthCond = &runewidth.Condition{EastAsianWidth: false}

// displayClusterWindow - so viele vorherige Zeichen prüft die genaue
// Prüfung (fitDisplayCells) mit; ein Cluster ohne Joiner, Emoji-Folgen und
// Flaggen ist praktisch nie länger (Basis + Akzente).
const displayClusterWindow = 8

// unsafeDisplayRune meldet Zeichen, die nie unverändert angezeigt werden:
// Steuerzeichen (auch C1), Format- und unsichtbare Zeichen (U+202E
// Richtungsumkehr, ZWSP, U+00AD, ZWJ ...), Zeilen-/Absatztrenner,
// Variationsselektoren (U+FE0F), Hautfarben-Modifikatoren, Regionalflaggen,
// Hangul-Jamo (Anfangs-, Vokal- und Schlusslaute, soweit composeHangul
// sie nicht zu einer Silbe zusammensetzen konnte), Prepend-Zeichen
// (verbinden sich mit dem FOLGENDEN Zeichen), private und nicht vergebene
// Zeichen.
// Bleibt erlaubt: ZWNJ (U+200C, persische Schrift; überall 0 Zellen breit).
//
// Ein übrig gebliebener Anfangslaut (L-Jamo) bündelt sich mit einer
// FOLGENDEN Silbe - auch mit einer, die erst die Übersetzung hinter "%s"
// setzt (koreanisch "%s를 삭제": lipgloss 10, Terminal 12 Zellen).
//
// @param r - Zeichen (nach composeHangul)
// @return bool - true = als "?" anzeigen
// @date   2026-12-01 16:05
func unsafeDisplayRune(r rune) bool {
	switch {
	case r == '\u200c':
		return false
	case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.In(r, unicode.Zl, unicode.Zp):
		return true
	case unicode.Is(unicode.Variation_Selector, r), unicode.Is(unicode.Regional_Indicator, r):
		return true
	case r >= 0x1F3FB && r <= 0x1F3FF:
		// Hautfarben-Modifikatoren (Emoji_Modifier)
		return true
	case (r >= 0x1160 && r <= 0x11FF) || (r >= 0xD7B0 && r <= 0xD7FF):
		// Hangul-Vokal- und Schlussjamo: bündeln sich mit dem Anfangslaut
		return true
	case (r >= 0x1100 && r <= 0x115F) || (r >= 0xA960 && r <= 0xA97F):
		// Hangul-Anfangslaute ohne Vokal: bündeln sich mit der nächsten Silbe
		return true
	case isPrependLetter(r):
		return true
	}
	// Nicht vergeben, privat oder Ersatzhälfte: Breite unbekannt
	return !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Zs)
}

// isPrependLetter meldet Buchstaben mit Grapheme_Cluster_Break=Prepend
// (Unicode 17, ohne die Formatzeichen, die ohnehin ersetzt werden). Sie
// bilden mit dem folgenden Zeichen einen Cluster.
//
// @param r - Zeichen
// @return bool - true bei Prepend-Buchstaben
// @date   2026-11-30 12:47
func isPrependLetter(r rune) bool {
	switch {
	case r == 0x0D4E, r == 0x111C2, r == 0x111C3, r == 0x1193F, r == 0x11941, r == 0x11A3A,
		r >= 0x11A84 && r <= 0x11A89, r == 0x11D46, r == 0x11F02:
		return true
	}
	return false
}

// terminalRuneWidth liefert die Breite eines Zeichens, wie ein Terminal
// ohne Graphem-Bündelung sie rechnet (wcwidth): Akzente/kombinierende
// Zeichen und Formatzeichen 0, breite Zeichen (CJK, Emoji) 2, sonst 1.
// runewidth allein genügt nicht: Es zählt z. B. Thai-Tonzeichen (U+0E48)
// als 1.
//
// @param r - Zeichen (bereits durch unsafeDisplayRune geprüft)
// @return int - Zellen
// @date   2026-11-30 12:47
func terminalRuneWidth(r rune) int {
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) {
		return 0
	}
	return max(displayWidthCond.RuneWidth(r), 0)
}

// displayRuneUnsafe - Bit in displayRuneTable: unsafeDisplayRune
const displayRuneUnsafe = 0x80

// displayRuneTable merkt sich für die Basisebene (U+0000-U+FFFF)
// terminalRuneWidth und unsafeDisplayRune (einmal berechnet, ca. 64 KiB).
// Beide Prüfungen gehen sonst durch mehrere Unicode-Tabellen und machten
// bei 16 MiB Hindi im F3-Betrachter einen großen Teil der Zeit aus.
var displayRuneTable struct {
	once sync.Once
	info [0x10000]uint8
}

// displayRuneInfo liefert terminalRuneWidth und unsafeDisplayRune eines
// Zeichens (Basisebene aus displayRuneTable, sonst direkt berechnet).
//
// @param r - Zeichen
// @return int - Terminalbreite (0-2)
// @return bool - true = unsicher (als "?" anzeigen)
// @date   2026-12-01 16:05
func displayRuneInfo(r rune) (int, bool) {
	if r < 0 || r > 0xFFFF {
		return terminalRuneWidth(r), unsafeDisplayRune(r)
	}
	displayRuneTable.once.Do(func() {
		for c := range displayRuneTable.info {
			info := uint8(min(terminalRuneWidth(rune(c)), 2))
			if unsafeDisplayRune(rune(c)) {
				info |= displayRuneUnsafe
			}
			displayRuneTable.info[c] = info
		}
	})
	info := displayRuneTable.info[r]
	return int(info &^ displayRuneUnsafe), info&displayRuneUnsafe != 0
}

// cachedTerminalWidth wie terminalRuneWidth, über displayRuneTable.
//
// @param r - Zeichen
// @return int - Zellen
// @date   2026-12-01 16:05
func cachedTerminalWidth(r rune) int {
	width, _ := displayRuneInfo(r)
	return width
}

// composeHangul setzt Hangul-Jamo (Anfangslaut + Vokal [+ Schlusslaut])
// zu einer Silbe zusammen, wie macOS sie in Dateinamen zerlegt ablegt
// (NFD). So bleiben koreanische Namen lesbar, statt dass Vokal- und
// Schlussjamo als "?" erscheinen.
//
// @param runes - Zeichen (werden in place verkürzt)
// @return []rune - Zeichen mit zusammengesetzten Silben
// @date   2026-11-30 12:47
func composeHangul(runes []rune) []rune {
	const (
		sBase, lBase, vBase, tBase     = 0xAC00, 0x1100, 0x1161, 0x11A7
		lCount, vCount, tCount         = 19, 21, 28
		lastL, lastV, firstT, lastTPos = lBase + lCount - 1, vBase + vCount - 1, tBase + 1, tBase + tCount - 1
	)
	out := runes[:0]
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r >= lBase && r <= lastL && i+1 < len(runes) && runes[i+1] >= vBase && runes[i+1] <= lastV {
			s := sBase + ((r-lBase)*vCount+(runes[i+1]-vBase))*tCount
			i++
			if i+1 < len(runes) && runes[i+1] >= firstT && runes[i+1] <= lastTPos {
				s += runes[i+1] - tBase
				i++
			}
			r = s
		}
		out = append(out, r)
	}
	return out
}

// splitSaraAm zerlegt Thai SARA AM (U+0E33) und Lao AM (U+0EB3) in ihre
// zwei Bestandteile (Nikhahit + SARA AA, wie NFKD). Das sieht gleich aus,
// hat aber in allen Terminals dieselbe Breite; als ein Zeichen bündelt
// lipgloss es mit dem Buchstaben davor (1 Zelle statt 2).
//
// @param runes - Zeichen
// @return []rune - Zeichen mit zerlegtem SARA AM
// @date   2026-11-30 12:47
func splitSaraAm(runes []rune) []rune {
	n := 0
	for _, r := range runes {
		if r == 0x0E33 || r == 0x0EB3 {
			n++
		}
	}
	if n == 0 {
		return runes
	}
	out := make([]rune, 0, len(runes)+n)
	for _, r := range runes {
		switch r {
		case 0x0E33:
			out = append(out, 0x0E4D, 0x0E32)
		case 0x0EB3:
			out = append(out, 0x0ECD, 0x0EB2)
		default:
			out = append(out, r)
		}
	}
	return out
}

// displayZWNJ - Bindehemmer U+200C (überall 0 Zellen breit, sonst unsichtbar)
const displayZWNJ = '\u200c'

// displayFastRange ist ein Bereich von Zeichen, die in jedem Zusammenhang
// einen eigenen Cluster bilden und für lipgloss und Terminal gleich breit
// sind.
type displayFastRange struct {
	lo, hi rune
	width  int
}

// displayFastRanges - Zeichen für den Schnellweg (aufsteigend, ohne
// Überlappung). Geprüft mit runewidth v0.0.19, displaywidth v0.9.0 und
// uax29 v2.5.0 (Gos Unicode-Tabellen): jedes Zeichen ist sicher
// (unsafeDisplayRune), hat dieselbe Breite für ansi.StringWidth und
// terminalRuneWidth und bündelt sich weder mit einem Zeichen davor noch
// danach noch mit sich selbst. Lücken = nicht vergebene, kombinierende
// oder abweichend breite Zeichen (z. B. U+00AD, U+0483-U+0489, U+2028-U+202F,
// U+302A-U+302F, U+3099/U+309A, U+25FD/U+25FE (Emoji-Darstellung, 2 Zellen),
// U+2600-U+26FF: Trigramme U+2630 sind für lipgloss 2, für das Terminal
// 1 Zelle breit).
// Nach einer Aktualisierung von lipgloss/ansi oder runewidth muss der
// Test der Tabelle erneut laufen.
var displayFastRanges = []displayFastRange{
	{0x0020, 0x007E, 1}, {0x00A0, 0x00AC, 1}, {0x00AE, 0x02FF, 1},
	{0x0370, 0x0377, 1}, {0x037A, 0x037F, 1}, {0x0384, 0x038A, 1}, {0x038C, 0x038C, 1},
	{0x038E, 0x03A1, 1}, {0x03A3, 0x0482, 1}, {0x048A, 0x052F, 1},
	{0x1E00, 0x1EFF, 1}, {0x2010, 0x2027, 1}, {0x2030, 0x205E, 1},
	{0x20A0, 0x20C0, 1}, {0x2100, 0x218B, 1}, {0x2190, 0x22FF, 1},
	{0x2460, 0x24FF, 1}, {0x2500, 0x25FC, 1}, {0x25FF, 0x25FF, 1},
	{0x3000, 0x3029, 2}, {0x3030, 0x303E, 2}, {0x303F, 0x303F, 1},
	{0x3041, 0x3096, 2}, {0x309B, 0x30FF, 2},
	{0x3400, 0x4DBF, 2}, {0x4E00, 0x9FFF, 2}, {0xAC00, 0xD7A3, 2}, {0xFF01, 0xFF60, 2},
}

// displayFastWidth liefert die Breite eines Zeichens aus displayFastRanges.
//
// @param r - Zeichen
// @return int - Zellen (1 oder 2); 0 = nicht im Schnellweg
// @date   2026-12-01 16:05
func displayFastWidth(r rune) int {
	if r >= 0x20 && r < 0x7f {
		return 1
	}
	i := sort.Search(len(displayFastRanges), func(i int) bool { return displayFastRanges[i].hi >= r })
	if i < len(displayFastRanges) && displayFastRanges[i].lo <= r {
		return displayFastRanges[i].width
	}
	return 0
}

// fastDisplayWidth prüft, ob ein Text nur aus Zeichen des Schnellwegs
// besteht (dann ist er unverändert anzeigbar) und liefert seine Breite.
// Ungültiges UTF-8 und U+FFFD fallen heraus.
//
// @param s - Text
// @return int - Breite in Zellen (nur bei ok gültig)
// @return bool - true = Schnellweg
// @date   2026-12-01 16:05
func fastDisplayWidth(s string) (int, bool) {
	width := 0
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			if b < 0x20 || b == 0x7f {
				return 0, false
			}
			width++
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		w := displayFastWidth(r)
		if w == 0 {
			return 0, false
		}
		width += w
		i += size
	}
	return width, true
}

// terminalTextWidth summiert die Terminalbreiten (terminalRuneWidth).
//
// @param s - Text
// @return int - Zellen in einem wcwidth-Terminal
// @date   2026-12-01 16:05
func terminalTextWidth(s string) int {
	width := 0
	for _, r := range s {
		width += cachedTerminalWidth(r)
	}
	return width
}

// fitDisplayCells stellt sicher, dass lipgloss (ansi.StringWidth) für den
// Text dieselbe Breite rechnet wie ein wcwidth-Terminal. Der Text wird so
// zerlegt wie in ansi.StringWidth (ASCII einzeln, sonst Graphem-Cluster);
// ein Cluster mit gleicher Breite bleibt unverändert. Nur ein abweichender
// Cluster wird Zeichen für Zeichen repariert (fitDisplayRune). Fängt z. B.
// Vokalzeichen (Mc) indischer Schriften, Konsonanten-Ligaturen mit Virama
// und halbbreite Kana-Zeichen ab.
// Bis Build 92 (erste Fassung) wurde bei abweichender Gesamtbreite die
// ganze Zeile Zeichen für Zeichen geprüft - bei 16 MiB Hindi 3 s. Zwei
// Abweichungen, die sich aufheben (+1/-1), sah die Gesamtprüfung nicht.
// Jeder veränderte Text wird am Ende nachgemessen (verifiedDisplayText).
//
// @param runes - Zeichen ohne unsichere Zeichen (unsafeDisplayRune)
// @return string - Text mit eindeutiger Breite
// @return int - seine Breite in Zellen (= ansi.StringWidth)
// @date   2026-12-01 16:05
func fitDisplayCells(runes []rune) (string, int) {
	text := string(runes)
	out := make([]rune, 0, len(runes)+2)
	width, repaired := 0, false
	for i := 0; i < len(text); {
		if b := text[i]; b < utf8.RuneSelf {
			// Druckbares ASCII (Steuerzeichen sind schon "?"): 1 Zelle
			out = append(out, rune(b))
			width++
			i++
			continue
		}
		cluster, w := ansi.FirstGraphemeCluster(text[i:], ansi.GraphemeWidth)
		i += len(cluster)
		if w == terminalTextWidth(cluster) {
			for _, r := range cluster {
				out = append(out, r)
			}
			width += w
			continue
		}
		repaired = true
		start := len(out)
		for _, r := range cluster {
			out = fitDisplayRune(out, start, r)
		}
	}
	if guardDisplayEdges(&out) {
		repaired = true
	}
	if !repaired {
		// Unverändert: die Summe der Cluster ist genau ansi.StringWidth
		return text, width
	}
	if fitted, w, ok := verifiedDisplayText(out); ok {
		return fitted, w
	}
	// Rückfall 1: wie bis zur ersten Fassung Zeichen für Zeichen über den
	// ganzen Text
	out = out[:0]
	for _, r := range runes {
		out = fitDisplayRune(out, 0, r)
	}
	guardDisplayEdges(&out)
	if fitted, w, ok := verifiedDisplayText(out); ok {
		return fitted, w
	}
	// Rückfall 2 (nie beobachtet): nur ASCII bleibt, alles andere wird "?"
	for i, r := range runes {
		if r >= utf8.RuneSelf {
			runes[i] = '?'
		}
	}
	return string(runes), len(runes)
}

// fitDisplayRune hängt r an out an, wenn es die Breite nach lipgloss um
// genau seine Terminalbreite erhöht (gemessen ab from, höchstens
// displayClusterWindow Zeichen zurück: Vor dem Anfang des Clusters liegt
// eine Clustergrenze, die das Reparieren nicht verschiebt - es ersetzt nur
// durch "?" bzw. fügt ZWNJ hinter einem Akzent ein). Sonst, wenn davor ein
// Akzent (Mn) des Clusters steht:
//  1. ZWNJ zwischen Akzent und r trennt die Ligatur (Devanagari
//     "न्द" -> "न्" ZWNJ "द"): alle Zeichen bleiben lesbar, die Breite ist
//     überall gleich (ZWNJ 0 Zellen, Virama 0 Zellen wie jeder Akzent);
//  2. den Akzent durch "?" ersetzen, r bleibt;
//
// und sonst wird r zu "?".
//
// @param out - bisherige Zeichen
// @param from - Anfang des Clusters in out (Fenster beginnt frühestens hier)
// @param r - nächstes Zeichen
// @return []rune - out mit r bzw. Ersatz
// @date   2026-12-01 16:05
func fitDisplayRune(out []rune, from int, r rune) []rune {
	if addsTerminalWidth(out[from:], r) {
		return append(out, r)
	}
	last := len(out) - 1
	if last < from || !unicode.Is(unicode.Mn, out[last]) {
		return append(out, '?')
	}
	if addsTerminalWidth(out[from:], displayZWNJ) {
		joined := append(out, displayZWNJ)
		if addsTerminalWidth(joined[from:], r) {
			return append(joined, r)
		}
	}
	prev := out[last]
	out[last] = '?'
	if addsTerminalWidth(out[from:], r) {
		return append(out, r)
	}
	out[last] = prev
	return append(out, '?')
}

// guardDisplayEdges verhindert, dass sich der Text mit dem bündelt, was
// eine Übersetzung direkt davor oder dahinter setzt (z. B. 「%s」, „%s“,
// Hindi "क%s"). Geprüft wird mit Probezeichen (displayEdgeProbes):
//   - Anfang: Hängt sich der Textanfang an das Probezeichen davor und
//     verliert dabei Breite (Vokalzeichen Mc, halbbreites U+FF9E, ein
//     Virama vor einem Konsonanten), wird das letzte betroffene Zeichen "?".
//   - Ende: Bündelt sich ein Konsonant dahinter mit dem Textende (Virama,
//     ggf. mit Akzenten dahinter), kommt ein ZWNJ ans Ende; reicht das
//     nicht, wird das letzte Zeichen "?".
//
// ASCII davor oder dahinter bündelt sich in ansi.StringWidth nie.
// Übrige Fälle sind schon ersetzt (Prepend, ZWJ, Regionalflaggen, Jamo).
//
// @param out - Zeichen (werden ggf. geändert)
// @return bool - true = geändert
// @date   2026-12-01 16:05
func guardDisplayEdges(out *[]rune) bool {
	runes := *out
	changed := false
	for _, probe := range displayEdgeProbes {
		// Höchstens so oft, wie es Zeichen gibt (jede Runde ersetzt eins)
		for range len(runes) {
			if len(runes) == 0 || runes[0] < utf8.RuneSelf {
				break
			}
			cluster, width := ansi.FirstGraphemeCluster(probe+string(runes), ansi.GraphemeWidth)
			joined := cluster[len(probe):]
			if joined == "" || width == terminalTextWidth(cluster) {
				break
			}
			runes[utf8.RuneCountInString(joined)-1] = '?'
			changed = true
		}
	}
	for range 2 {
		tail := displayMarkTail(runes)
		if tail == "" || ansi.StringWidth(tail+displayEdgeProbes[1]) == ansi.StringWidth(tail)+1 {
			break
		}
		changed = true
		if runes[len(runes)-1] != displayZWNJ {
			// 1. Versuch: ZWNJ trennt die Ligatur, alles bleibt lesbar
			runes = append(runes, displayZWNJ)
			continue
		}
		// 2. Versuch: die Akzente am Ende werden "?" (endet sicher)
		for j := len(runes) - 2; j >= 0 && (runes[j] == displayZWNJ || unicode.In(runes[j], unicode.Mn, unicode.Me)); j-- {
			runes[j] = '?'
		}
	}
	*out = runes
	return changed
}

// displayEdgeProbes - Probezeichen für guardDisplayEdges: ein neutrales
// breites Zeichen (CJK "eins") und ein Konsonant mit
// Indic_Conjunct_Break=Consonant (Devanagari KA; Ligaturen nach Unicode-Regel
// GB9c verbinden Konsonanten auch über Schriftgrenzen hinweg).
var displayEdgeProbes = []string{"\u4e00", "\u0915"}

// displayMarkTail liefert das Textende ab dem letzten Zeichen, das kein
// Akzent (Mn/Me) und kein ZWNJ ist - nur dort kann sich ein folgender
// Konsonant anhängen (Konsonant, Virama, Akzente). Ohne Akzent am Ende "".
//
// @param runes - Zeichen
// @return string - Textende oder ""
// @date   2026-12-01 16:05
func displayMarkTail(runes []rune) string {
	i := len(runes) - 1
	for i >= 0 && (runes[i] == displayZWNJ || unicode.In(runes[i], unicode.Mn, unicode.Me)) {
		i--
	}
	if i == len(runes)-1 {
		return ""
	}
	return string(runes[max(i, 0):])
}

// verifiedDisplayText misst einen veränderten Text nach: lipgloss und
// Terminal müssen genau dieselbe Breite rechnen.
//
// @param out - Zeichen
// @return string - Text
// @return int - Breite in Zellen
// @return bool - true = Breiten gleich
// @date   2026-12-01 16:05
func verifiedDisplayText(out []rune) (string, int, bool) {
	text := string(out)
	width := ansi.StringWidth(text)
	return text, width, width == terminalTextWidth(text)
}

// addsTerminalWidth prüft, ob r die Breite nach lipgloss (im Zusammenhang
// mit den letzten displayClusterWindow Zeichen) um genau seine
// Terminalbreite erhöht.
//
// @param out - bisherige Zeichen
// @param r - nächstes Zeichen
// @return bool - true = Breiten stimmen überein
// @date   2026-12-01 16:05
func addsTerminalWidth(out []rune, r rune) bool {
	window := string(out[max(len(out)-displayClusterWindow, 0):])
	return ansi.StringWidth(window+string(r))-ansi.StringWidth(window) == cachedTerminalWidth(r)
}

// displaySafeText macht einen nicht vertrauenswürdigen Text gefahrlos und
// zellgenau anzeigbar (Kern von sanitizeFileName); siehe
// displaySafeTextWidth.
//
// @param s - Text vom Server
// @return string - anzeigbarer Text
// @date   2026-12-01 16:05
func displaySafeText(s string) string {
	text, _ := displaySafeTextWidth(s)
	return text
}

// displaySafeTextWidth wie displaySafeText, liefert zusätzlich die Breite
// (= ansi.StringWidth des Ergebnisses; der Betrachter spart sich so eine
// zweite Messung). Ungültiges UTF-8 und unsichere Zeichen -> "?",
// Hangul-Jamo zusammensetzen, Breite prüfen. Ersetzte Zeichen werden je
// ein "?"; Hangul-Jamo werden zu Silben, Thai/Lao SARA AM zu zwei Zeichen
// (splitSaraAm); zwischen Virama und Konsonant kann ein ZWNJ hinzukommen
// (fitDisplayRune, guardDisplayEdges).
//
// @param s - Text vom Server
// @return string - anzeigbarer Text
// @return int - Breite in Zellen
// @date   2026-12-01 16:05
func displaySafeTextWidth(s string) (string, int) {
	if width, ok := fastDisplayWidth(s); ok {
		// Häufigster Fall (ASCII, Umlaute, Kyrillisch, CJK): unverändert
		return s, width
	}
	runes := make([]rune, 0, len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == utf8.RuneError && size <= 1 {
			r = '?'
		}
		runes = append(runes, r)
	}
	runes = splitSaraAm(composeHangul(runes))
	for i, r := range runes {
		if _, unsafe := displayRuneInfo(r); unsafe {
			runes[i] = '?'
		}
	}
	return fitDisplayCells(runes)
}
