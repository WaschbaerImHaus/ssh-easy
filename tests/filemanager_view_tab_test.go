// Paket main - Tests für Tabstopps und Umbruch im F3-Betrachter (Build 92)
//
// Prüft prepareViewLine/prepareViewLineWidth (Tabs zu Leerzeichen) und
// segmentLine (Umbruch) mit der Spaltenbreite des Terminals (wcwidth,
// cachedTerminalWidth) statt runewidth.RuneWidth: runewidth zählt Thai-Tonzeichen
// (U+0E48) als 1, das Terminal als 0. Nach "\u0e01\u0e48\tx" stand das x sonst in
// Spalte 7 statt 8 (der Tabstopp kam eine Zelle zu früh).
//
// Gemessen wird mit wcwidthCells (filemanager_display_test.go), also
// unabhängig von der Produktivfunktion. Sonderzeichen stehen nur als
// \u-Escape im Quelltext (source_hygiene_test.go).
//
// @author Kurt Ingwer
// @date   2026-12-01 19:54
package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// viewTabColumn liefert die Anzeigespalte (0-basiert, in Terminalzellen),
// in der das erste "x" einer aufbereiteten Zeile steht; -1 ohne "x".
func viewTabColumn(prepared string) int {
	i := strings.IndexByte(prepared, 'x')
	if i < 0 {
		return -1
	}
	return wcwidthCells(prepared[:i])
}

// TestPrepareViewLineTabStopsTerminalWidth prüft, dass Tabs auf den nächsten
// Achter-Tabstopp gehen, gemessen wie das Terminal. Randfälle: Thai-Tonzeichen
// (Breite 0, der Fehlerfall), zerlegtes und zusammengesetztes \u00e9, CJK (Breite 2),
// Zeile genau 7 und 8 Zellen lang (Tab springt 1 bzw. 8 Zellen), Tab am Anfang.
func TestPrepareViewLineTabStopsTerminalWidth(t *testing.T) {
	cases := []struct {
		name, line string
		wantColumn int
	}{
		{"Thai mit Tonzeichen (Fehlerfall)", "\u0e01\u0e48\tx", 8},
		{"Thai, zwei Tonzeichen", "\u0e01\u0e48\u0e01\u0e49\tx", 8},
		{"Thai, Zeile aus 7 Zellen mit Tonzeichen", "\u0e01\u0e48\u0e01\u0e49\u0e01\u0e4a\u0e01\u0e4b\u0e01\u0e48\u0e01\u0e49\u0e01\u0e4a\tx", 8},
		{"Thai, 8 Zellen mit Tonzeichen springt weiter", "\u0e01\u0e48\u0e01\u0e49\u0e01\u0e4a\u0e01\u0e4b\u0e01\u0e48\u0e01\u0e49\u0e01\u0e4a\u0e01\tx", 16},
		{"\u00e9 zusammengesetzt", "\u00e9\tx", 8},
		{"\u00e9 zerlegt (kombinierender Akzent)", "e\u0301\tx", 8},
		{"zwei ASCII-Zeichen", "ab\tx", 8},
		{"Tab am Anfang", "\tx", 8},
		{"CJK (Breite 2)", "\u6f22\tx", 8},
		{"drei CJK (Breite 6)", "\u6f22\u5b57\u8a9e\tx", 8},
		{"7 Zellen: Tab springt nur 1", "1234567\tx", 8},
		{"8 Zellen: Tab springt volle 8", "12345678\tx", 16},
		{"zwei Tabs", "\t\tx", 16},
		{"Tab, dann Thai, dann Tab", "\t\u0e01\u0e48\tx", 16},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := prepareViewLine(c.line)
			if strings.Contains(got, "\t") {
				t.Fatalf("prepareViewLine(%+q) = %+q enthält noch einen Tab", c.line, got)
			}
			if col := viewTabColumn(got); col != c.wantColumn {
				t.Errorf("prepareViewLine(%+q) = %+q: x in Spalte %d, erwartet %d", c.line, got, col, c.wantColumn)
			}
		})
	}
}

// TestPrepareViewLineWidthMatchesTerminal prüft, dass die zweite Rückgabe
// (Breite in Zellen) zur Terminalmessung der aufbereiteten Zeile passt - auch
// nach Tabs hinter Thai-Tonzeichen (Breitenrechnung und Tabstopp müssen
// dieselbe Messung benutzen, sonst stimmt die Spalte der Suche nicht).
func TestPrepareViewLineWidthMatchesTerminal(t *testing.T) {
	for _, line := range []string{
		"\u0e01\u0e48\tx",
		"\u0e01\u0e48\u0e01\u0e49\tabc\tx",
		"\u6f22\tx\t\u0e01\u0e48",
		"e\u0301\tx",
		"1234567\tx",
		"",
		"\t",
	} {
		text, width := prepareViewLineWidth(line)
		if want := wcwidthCells(text); width != want {
			t.Errorf("prepareViewLineWidth(%+q) = (%+q, %d), Terminalbreite %d", line, text, width, want)
		}
	}
}

// TestSegmentLineThaiNeverExceedsTarget prüft den Umbruch von Thai-Text mit
// Tonzeichen (Breite 0) in vielen Zielbreiten: kein Stück ist nach
// Terminalmessung breiter als das Ziel (sonst läuft die Zeile über), die
// Stücke ergeben zusammengesetzt genau das Original (kein Verlust, keine
// Lücke, keine Verdopplung) und jedes Stück außer dem letzten ist so voll
// wie möglich (mit runewidth wäre es zu früh umgebrochen, weil dort das
// Tonzeichen eine Zelle kostet). Zeichen werden nie geteilt (gültiges UTF-8).
func TestSegmentLineThaiNeverExceedsTarget(t *testing.T) {
	texts := map[string]string{
		"nur Thai mit Tonzeichen": "\u0e2a\u0e27\u0e31\u0e2a\u0e14\u0e35\u0e04\u0e23\u0e31\u0e1a\u0e17\u0e48\u0e32\u0e19\u0e44\u0e21\u0e48\u0e43\u0e0a\u0e48\u0e1c\u0e39\u0e49\u0e43\u0e0a\u0e49\u0e17\u0e35\u0e48\u0e19\u0e35\u0e48\u0e01\u0e48\u0e01\u0e49\u0e01\u0e4a\u0e01\u0e4b",
		"Thai gemischt mit ASCII": "abc \u0e01\u0e48\u0e01\u0e49 def \u0e01\u0e4a\u0e01\u0e4b ghi \u0e01\u0e48\u0e01\u0e49\u0e01\u0e4a\u0e01\u0e4b jkl",
		"Thai mit CJK":            "\u0e01\u0e48\u6f22\u0e01\u0e49\u5b57\u0e01\u0e4a\u8a9e\u0e01\u0e4b\u0e01\u0e48\u0e01\u0e49",
	}
	for name, text := range texts {
		for target := 2; target <= 40; target++ {
			segments := segmentLine(text, target)
			if got := strings.Join(segments, ""); got != text {
				t.Fatalf("%s, Ziel %d: zusammengesetzt %+q, erwartet %+q", name, target, got, text)
			}
			for i, seg := range segments {
				if !utf8.ValidString(seg) {
					t.Errorf("%s, Ziel %d: Stück %d ist kein gültiges UTF-8: %+q", name, target, i, seg)
				}
				if seg == "" && len(segments) > 1 {
					t.Errorf("%s, Ziel %d: leeres Stück %d", name, target, i)
				}
				if w := wcwidthCells(seg); w > target {
					t.Errorf("%s, Ziel %d: Stück %d %+q ist %d Zellen breit", name, target, i, seg, w)
				}
				if i+1 < len(segments) {
					next, _ := utf8.DecodeRuneInString(segments[i+1])
					if w := wcwidthCells(seg) + wcwidthCells(string(next)); w <= target {
						t.Errorf("%s, Ziel %d: Stück %d %+q zu früh umgebrochen (mit nächstem Zeichen %d <= %d)", name, target, i, seg, w, target)
					}
				}
			}
		}
	}
}

// TestSegmentLineEdgeCases prüft Randfälle des Umbruchs: leere Zeile ergibt
// ein leeres Stück, Ziel <= 0 bricht nicht um, eine Zeile, die genau passt,
// bleibt ein Stück (auch mit Tonzeichen, deren Breite 0 ist), ein breites
// Zeichen wird nie geteilt.
func TestSegmentLineEdgeCases(t *testing.T) {
	if got := segmentLine("", 10); len(got) != 1 || got[0] != "" {
		t.Errorf("leere Zeile: %+q, erwartet ein leeres Stück", got)
	}
	long := strings.Repeat("\u0e01\u0e48", 50)
	for _, target := range []int{0, -1} {
		if got := segmentLine(long, target); len(got) != 1 || got[0] != long {
			t.Errorf("Ziel %d: %d Stücke, erwartet 1 unverändert", target, len(got))
		}
	}
	// 50 Grundzeichen + 50 Tonzeichen = 50 Zellen: passt in Ziel 50 genau.
	if got := segmentLine(long, 50); len(got) != 1 {
		t.Errorf("genau passende Thai-Zeile: %d Stücke, erwartet 1", len(got))
	}
	if got := segmentLine(long, 49); len(got) != 2 || strings.Join(got, "") != long {
		t.Errorf("eine Zelle zu schmal: %d Stücke, erwartet 2 ohne Verlust", len(got))
	}
	// Breite Zeichen (2 Zellen) in Ziel 3: nie geteilt, 1 Zeichen je Stück.
	cjk := "\u6f22\u5b57\u8a9e"
	got := segmentLine(cjk, 3)
	if len(got) != 3 || strings.Join(got, "") != cjk {
		t.Errorf("CJK in Ziel 3: %+q, erwartet 3 Stücke ohne Verlust", got)
	}
}
