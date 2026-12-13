// Tests für den Hinweis auf der Statusseite (Build 96): Nach einer
// Terminal-Sitzung, in der das Kopieren vom Server (OSC 52) an einem fehlenden
// Zwischenablage-Werkzeug scheiterte (Linux ohne xclip, xsel, wl-clipboard),
// zeigt die Statusseite einen roten Hinweis. Plattformneutral.
//
// Prüft:
//   - terminalDoneMsg{clipboardHint} zeigt bzw. unterdrückt den Hinweis
//   - jede Taste auf der Statusseite löscht ihn; Größenänderung nicht
//   - sshConnectedMsg und sshKeyRemovedMsg löschen ihn
//   - Alt+F4 beendet weiterhin (auch mit Hinweis)
//   - Umbruch in allen 41 Sprachen, nie breiter als das Fenster
//   - Höhenbegrenzung: Tastenhilfe bleibt sichtbar, der Hinweis wird mit "…" gekürzt
//
// @author Kurt Ingwer
// @date   2026-12-13 14:00

package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// clipStatusModel baut ein verbundenes Modell in der Statusansicht.
//
// @param t - Testkontext
// @param lang - Sprache der Oberfläche
// @param tunnels - Anzahl aktiver Tunnel
// @param width - Fensterbreite (0 = keine Größenmeldung)
// @param height - Fensterhöhe
// @return AppModel - Modell in ViewStatus
// @date   2026-12-13 14:00
func clipStatusModel(t *testing.T, lang Language, tunnels, width, height int) AppModel {
	t.Helper()
	m := newListTestModel(t, "Server")
	for i := 0; i < tunnels; i++ {
		m.connections[0].Tunnels = append(m.connections[0].Tunnels, TunnelConfig{LocalPort: 8080 + i, RemotePort: 80 + i, Enabled: true})
	}
	markConnected(m, m.connections[0], nil)
	m.activeID = m.connections[0].ID
	m.state = ViewStatus
	m.language = lang
	m.lang = GetTranslations(lang)
	if width > 0 {
		updated, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: height})
		m = updated.(AppModel)
	}
	return m
}

// clipDone sendet das Ende einer Terminal-Sitzung mit oder ohne Hinweis.
//
// @param m - Modell
// @param hint - clipboardHint der Nachricht
// @return AppModel - Modell danach
// @date   2026-12-13 14:00
func clipDone(m AppModel, hint bool) AppModel {
	updated, _ := m.Update(terminalDoneMsg{clipboardHint: hint})
	return updated.(AppModel)
}

// clipDoneWayland sendet das Ende einer Terminal-Sitzung mit Hinweis für
// reines Wayland (clipboardHint und clipboardHintWayland).
//
// @param m - Modell
// @return AppModel - Modell danach
// @date   2026-12-13 14:30
func clipDoneWayland(m AppModel) AppModel {
	updated, _ := m.Update(terminalDoneMsg{clipboardHint: true, clipboardHintWayland: true})
	return updated.(AppModel)
}

// clipViewLines liefert die Zeilen der Ansicht ohne Farbcodes und ohne die
// Leerzeichen am Zeilenende (der Hilfestil füllt die erste Zeile seines
// oberen Randes mit Leerzeichen auf; Bubbletea schneidet sie an der
// Fensterbreite ab).
//
// @param m - Modell
// @return []string - Zeilen
// @date   2026-12-13 14:00
func clipViewLines(m AppModel) []string {
	lines := strings.Split(stripANSI(m.View()), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return lines
}

// clipExtraLines liefert die Zeilen, die mit Hinweis zusätzlich zur Ansicht
// ohne Hinweis dastehen (Mengenvergleich, Reihenfolge bleibt).
//
// @param base - Zeilen ohne Hinweis
// @param with - Zeilen mit Hinweis
// @return []string - zusätzliche Zeilen (inkl. der Leerzeile als Abstand)
// @date   2026-12-13 14:00
func clipExtraLines(base, with []string) []string {
	count := map[string]int{}
	for _, l := range base {
		count[l]++
	}
	var extra []string
	for _, l := range with {
		if count[l] > 0 {
			count[l]--
			continue
		}
		extra = append(extra, l)
	}
	return extra
}

// clipSquash entfernt alle Leerzeichen: Vergleich des umbrochenen Textes mit
// dem Original, auch für Sprachen ohne Wortabstände.
//
// @param s - Text
// @return string - Text ohne Leerraum
// @date   2026-12-13 14:00
func clipSquash(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// clipIsQuit meldet, ob ein Kommando tea.Quit ist.
//
// @param cmd - Kommando (nil erlaubt)
// @return bool - true = ergibt tea.QuitMsg
// @date   2026-12-13 14:00
func clipIsQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

// TestClipboardNoticeShownAfterTerminal prüft: terminalDoneMsg mit
// clipboardHint zeigt den deutschen Hinweis zwischen Info-Box und Tastenhilfe
// (Reihenfolge der Zeilen), die Ansicht ist die Statusseite, und die Meldung
// "Terminal beendet" bleibt. Auch bei einem Fehler der Sitzung.
func TestClipboardNoticeShownAfterTerminal(t *testing.T) {
	m := clipStatusModel(t, LangDeutsch, 1, 100, 40)
	m = clipDone(m, true)
	if m.state != ViewStatus {
		t.Fatalf("Ansicht %v, erwartet ViewStatus", m.state)
	}
	want := m.tr(txtClipboardToolMissing)
	if want == "" || m.statusNotice != want {
		t.Fatalf("statusNotice = %q, erwartet %q", m.statusNotice, want)
	}
	lines := clipViewLines(m)
	box, notice, help := -1, -1, -1
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "╰"):
			box = i
		case strings.Contains(l, "xclip, xsel"):
			notice = i
		case strings.Contains(l, "t:Terminal"):
			help = i
		}
	}
	if box < 0 || notice < 0 || help < 0 || !(box < notice && notice < help) {
		t.Errorf("Reihenfolge Box/Hinweis/Hilfe falsch (%d/%d/%d):\n%s", box, notice, help, strings.Join(lines, "\n"))
	}
	if m.successMsg != m.lang.TerminalDone {
		t.Errorf("successMsg = %q, erwartet %q", m.successMsg, m.lang.TerminalDone)
	}
	// Auch wenn die Sitzung mit Fehler endete
	m2 := clipStatusModel(t, LangDeutsch, 0, 100, 40)
	updated, _ := m2.Update(terminalDoneMsg{err: errors.New("Verbindung weg"), clipboardHint: true})
	m2 = updated.(AppModel)
	if m2.statusNotice == "" || m2.errorMsg == "" {
		t.Errorf("Hinweis %q / Fehler %q: beide erwartet", m2.statusNotice, m2.errorMsg)
	}
}

// TestClipboardNoticeAbsentWithoutHint prüft: Ohne clipboardHint (Normalfall,
// Werkzeug da oder nie kopiert) bleibt die Statusseite unverändert und enthält
// keinen Hinweis. Eine zweite Sitzung ohne Hinweis löscht den Hinweis der ersten.
func TestClipboardNoticeAbsentWithoutHint(t *testing.T) {
	m := clipStatusModel(t, LangDeutsch, 1, 100, 40)
	base := clipViewLines(m)
	m = clipDone(m, false)
	if m.statusNotice != "" {
		t.Fatalf("statusNotice = %q, erwartet leer", m.statusNotice)
	}
	if strings.Contains(strings.Join(clipViewLines(m), "\n"), "xclip") {
		t.Error("Ansicht nennt xclip ohne Hinweis")
	}
	if extra := clipExtraLines(base, clipViewLines(m)); len(extra) != 0 {
		t.Errorf("Ansicht verändert sich ohne Hinweis: %q", extra)
	}
	m = clipDone(m, true)
	if m.statusNotice == "" {
		t.Fatal("Hinweis erwartet")
	}
	m = clipDone(m, false)
	if m.statusNotice != "" {
		t.Errorf("zweite Sitzung ohne Hinweis muss ihn löschen: %q", m.statusNotice)
	}
}

// TestClipboardNoticeClearedByEveryKey prüft: JEDE Taste auf der Statusseite
// löscht den Hinweis - auch Tasten ohne Wirkung, Pfeiltasten, Esc, Enter und
// Tasten mit Wirkung (q, x, t ohne Verbindung, r ohne Schlüssel).
func TestClipboardNoticeClearedByEveryKey(t *testing.T) {
	keys := []string{"a", "z", "1", " ", "enter", "esc", "tab", "up", "down", "left", "right", "pgup", "pgdown", "home", "end", "q", "x", "t", "r", "j", "y", "n"}
	for _, key := range keys {
		m := clipStatusModel(t, LangDeutsch, 0, 100, 40)
		m = clipDone(m, true)
		if m.statusNotice == "" {
			t.Fatalf("%q: Hinweis fehlt vor dem Tastendruck", key)
		}
		m = press(t, m, key)
		if m.statusNotice != "" {
			t.Errorf("Taste %q löscht den Hinweis nicht: %q", key, m.statusNotice)
		}
	}
	// Auch mit offener Rückfrage "Schlüssel entfernen?" und für Sondertasten
	for _, msg := range []tea.KeyMsg{
		{Type: tea.KeyBackspace}, {Type: tea.KeyDelete}, {Type: tea.KeyF1}, {Type: tea.KeyCtrlA},
		{Type: tea.KeyRunes, Runes: []rune("ä")},
	} {
		m := clipDone(clipStatusModel(t, LangDeutsch, 0, 100, 40), true)
		updated, _ := m.Update(msg)
		if updated.(AppModel).statusNotice != "" {
			t.Errorf("Taste %q löscht den Hinweis nicht", msg.String())
		}
	}
	m := newKeyStatusModel(t)
	m = clipDone(m, true)
	m = press(t, m, "r")
	if m.statusNotice != "" || !m.confirmKeyRemove {
		t.Errorf("r mit Schlüssel: Hinweis %q, Rückfrage %v", m.statusNotice, m.confirmKeyRemove)
	}
	if strings.Contains(stripANSI(m.View()), "xclip") {
		t.Error("die Rückfrage zeigt noch den Hinweis")
	}
	m = press(t, m, "n")
	if m.statusNotice != "" {
		t.Error("der Hinweis darf nach dem Abbruch der Rückfrage nicht wiederkehren")
	}
}

// TestClipboardNoticeSurvivesResize prüft: Eine Größenänderung ist keine Taste
// und löscht den Hinweis nicht. Randfall: Direkt nach dem Terminal stellt die
// Konsole oft ihre Größe wieder her und meldet sie sofort - der Hinweis würde
// sonst ungesehen verschwinden.
func TestClipboardNoticeSurvivesResize(t *testing.T) {
	m := clipDone(clipStatusModel(t, LangDeutsch, 0, 100, 40), true)
	for _, size := range [][2]int{{100, 40}, {90, 30}, {40, 12}, {20, 8}} {
		updated, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m = updated.(AppModel)
		if m.statusNotice == "" {
			t.Fatalf("Größenänderung %v hat den Hinweis gelöscht", size)
		}
	}
}

// TestClipboardNoticeClearedByConnectAndKeyRemoved prüft: Eine neue
// Verbindung (sshConnectedMsg) und das Entfernen des Schlüssels
// (sshKeyRemovedMsg) löschen einen alten Hinweis. Er gilt nur für die
// Sitzung davor.
func TestClipboardNoticeClearedByConnectAndKeyRemoved(t *testing.T) {
	m := clipDone(clipStatusModel(t, LangDeutsch, 0, 100, 40), true)
	updated, _ := m.Update(sshConnectedMsg{id: m.connections[0].ID})
	if got := updated.(AppModel); got.statusNotice != "" || got.state != ViewStatus {
		t.Errorf("sshConnectedMsg: Hinweis %q, Ansicht %v", got.statusNotice, got.state)
	}
	// Auch für unbekannte ID (frühe Rückkehr im Handler)
	updated, _ = m.Update(sshConnectedMsg{id: "gibt-es-nicht"})
	if got := updated.(AppModel); got.statusNotice != "" {
		t.Errorf("sshConnectedMsg (unbekannte ID): Hinweis %q", got.statusNotice)
	}
	updated, _ = m.Update(sshKeyRemovedMsg{connID: m.connections[0].ID})
	if got := updated.(AppModel); got.statusNotice != "" {
		t.Errorf("sshKeyRemovedMsg: Hinweis %q", got.statusNotice)
	}
	updated, _ = m.Update(sshKeyRemovedMsg{connID: m.connections[0].ID, err: errors.New("Fehler")})
	if got := updated.(AppModel); got.statusNotice != "" {
		t.Errorf("sshKeyRemovedMsg mit Fehler: Hinweis %q", got.statusNotice)
	}
}

// TestClipboardNoticeAltF4StillQuits prüft: Alt+F4 beendet weiterhin. Mitten
// in der Sitzung (errAltF4Quit, auch umhüllt und mit gesetztem Hinweis) ergibt
// terminalDoneMsg tea.Quit und KEINEN Hinweis; als Taste auf der Statusseite
// mit sichtbarem Hinweis ebenso. Ein anderer Fehler beendet nicht.
func TestClipboardNoticeAltF4StillQuits(t *testing.T) {
	m := clipStatusModel(t, LangDeutsch, 0, 100, 40)
	for _, hint := range []bool{false, true} {
		for _, err := range []error{errAltF4Quit, fmt.Errorf("umhüllt: %w", errAltF4Quit)} {
			updated, cmd := m.Update(terminalDoneMsg{err: err, clipboardHint: hint})
			if !clipIsQuit(cmd) {
				t.Errorf("err=%v hint=%v: erwartet tea.Quit", err, hint)
			}
			if updated.(AppModel).statusNotice != "" {
				t.Errorf("err=%v hint=%v: beim Beenden darf kein Hinweis entstehen", err, hint)
			}
		}
	}
	_, cmd := m.Update(terminalDoneMsg{err: errors.New("anderer Fehler"), clipboardHint: true})
	if clipIsQuit(cmd) {
		t.Error("ein anderer Fehler darf nicht beenden")
	}
	_, cmd = m.Update(terminalDoneMsg{clipboardHint: true})
	if clipIsQuit(cmd) {
		t.Error("normales Ende mit Hinweis darf nicht beenden")
	}
	// Als Taste, mit sichtbarem Hinweis
	shown := clipDone(m, true)
	_, cmd = shown.Update(tea.KeyMsg{Type: tea.KeyF4, Alt: true})
	if !clipIsQuit(cmd) {
		t.Error("Alt+F4 mit sichtbarem Hinweis muss beenden")
	}
	_, cmd = shown.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !clipIsQuit(cmd) {
		t.Error("Strg+C mit sichtbarem Hinweis muss beenden")
	}
}

// TestClipboardNoticeWrapAllLanguages prüft den Umbruch in allen 41 Sprachen
// bei 30x24 sowie 20x24 und 12x24 (kleine Terminals): Jede zusätzliche Zeile
// ist höchstens so breit wie das Fenster (zellgenau, auch CJK und Thai), es
// gibt mindestens eine Textzeile, und die Zeilen der Ansicht sind sonst
// unverändert. Ohne Tunnel, damit auch Höhe 24 reicht.
func TestClipboardNoticeWrapAllLanguages(t *testing.T) {
	if len(AvailableLanguages) != 41 {
		t.Fatalf("%d Sprachen, erwartet 41", len(AvailableLanguages))
	}
	for _, width := range []int{30, 20, 12} {
		for _, opt := range AvailableLanguages {
			base := clipStatusModel(t, opt.Code, 0, width, 24)
			shown := clipDone(base, true)
			clipCheckWrapped(t, base, shown, width, string(opt.Code))
			shown = clipDoneWayland(base)
			clipCheckWrapped(t, base, shown, width, string(opt.Code)+"/Wayland")
		}
	}
}

// clipCheckWrapped prüft die zusätzlichen Zeilen eines Hinweises: nicht
// breiter als das Fenster, mindestens eine Textzeile, eingerückt.
//
// @param t - Testkontext
// @param base - Modell ohne Hinweis
// @param shown - Modell mit Hinweis
// @param width - Fensterbreite
// @param label - Beschriftung für Meldungen (Sprache, ggf. "/Wayland")
// @date   2026-12-13 14:30
func clipCheckWrapped(t *testing.T, base, shown AppModel, width int, label string) {
	t.Helper()
	if shown.statusNotice == "" {
		t.Errorf("%s: Hinweistext leer", label)
		return
	}
	extra := clipExtraLines(clipViewLines(base), clipViewLines(shown))
	text := 0
	for _, l := range extra {
		if w := ansi.StringWidth(l); w > width {
			t.Errorf("%s bei Breite %d: Zeile %q ist %d Zellen breit", label, width, l, w)
		}
		if strings.TrimSpace(l) != "" {
			text++
			// Die Hinweiszeilen sind eingerückt wie die übrigen Meldungen
			if !strings.HasPrefix(l, "  ") {
				t.Errorf("%s: Zeile %q ohne Einrückung", label, l)
			}
		}
	}
	if text == 0 {
		t.Errorf("%s bei Breite %d: keine Hinweiszeile sichtbar", label, width)
	}
}

// TestClipboardNoticeFullTextWhenRoom prüft: Reicht der Platz, steht der
// Hinweis in jeder der 41 Sprachen vollständig da (Wörter nur umbrochen,
// nichts gekürzt, kein "…"), inklusive des Befehls (xclip- bzw. wl-clipboard-Text).
func TestClipboardNoticeFullTextWhenRoom(t *testing.T) {
	for _, opt := range AvailableLanguages {
		base := clipStatusModel(t, opt.Code, 0, 100, 50)
		shown := clipDone(base, true)
		extra := clipExtraLines(clipViewLines(base), clipViewLines(shown))
		joined := clipSquash(strings.Join(extra, " "))
		if joined != clipSquash(shown.statusNotice) {
			t.Errorf("%s: Hinweis unvollständig:\n  gezeigt %q\n  erwartet %q", opt.Code, joined, clipSquash(shown.statusNotice))
		}
		if strings.Contains(joined, "\u2026") && !strings.Contains(shown.statusNotice, "\u2026") {
			t.Errorf("%s: unerwartet gekürzt", opt.Code)
		}
	}
}

// TestClipboardNoticeHeightLimit prüft die Höhenbegrenzung mit 4 Tunneln bei
// 40x16 und weiteren Höhen: Die Ansicht mit Hinweis ist nie höher als
// max(Fensterhöhe, Ansicht ohne Hinweis + 2) (der Hinweis verdrängt nichts und
// wächst nicht über das Fenster), die Tastenhilfe bleibt die letzte Zeile,
// mindestens eine Hinweiszeile bleibt, und wird gekürzt, endet die letzte
// Zeile mit "…" und der gezeigte Text ist ein Anfang des Originals.
func TestClipboardNoticeHeightLimit(t *testing.T) {
	for _, lang := range []Language{LangDeutsch, LangEnglish, LangThai, LangChinese} {
		for _, size := range [][2]int{{40, 16}, {40, 18}, {40, 20}, {40, 24}, {30, 16}, {80, 16}, {80, 24}, {20, 12}} {
			width, height := size[0], size[1]
			base := clipStatusModel(t, lang, 4, width, height)
			baseLines := clipViewLines(base)
			shown := clipDone(base, true)
			lines := clipViewLines(shown)
			limit := height
			if len(baseLines)+2 > limit {
				limit = len(baseLines) + 2
			}
			if len(lines) > limit {
				t.Errorf("%s %dx%d: %d Zeilen, erlaubt höchstens %d", lang, width, height, len(lines), limit)
			}
			if lines[len(lines)-1] != baseLines[len(baseLines)-1] {
				t.Errorf("%s %dx%d: Tastenhilfe nicht mehr unten: %q", lang, width, height, lines[len(lines)-1])
			}
			extra := clipExtraLines(baseLines, lines)
			var text []string
			for _, l := range extra {
				if strings.TrimSpace(l) != "" {
					text = append(text, l)
				}
			}
			if len(text) == 0 {
				t.Errorf("%s %dx%d: keine Hinweiszeile (mindestens eine muss bleiben)", lang, width, height)
				continue
			}
			shownText := clipSquash(strings.Join(text, " "))
			full := clipSquash(shown.statusNotice)
			if shownText != full {
				// gekürzt: letzte Zeile endet mit "…", der Rest ist ein Anfang des Originals
				if !strings.HasSuffix(shownText, "\u2026") {
					t.Errorf("%s %dx%d: gekürzt ohne \"\u2026\": %q", lang, width, height, shownText)
				} else if !strings.HasPrefix(full, strings.TrimSuffix(shownText, "\u2026")) {
					t.Errorf("%s %dx%d: gekürzter Text %q ist kein Anfang von %q", lang, width, height, shownText, full)
				}
			}
			for _, l := range text {
				if ansi.StringWidth(l) > width {
					t.Errorf("%s %dx%d: Zeile %q breiter als das Fenster", lang, width, height, l)
				}
			}
		}
	}
}

// TestClipboardNoticeUnknownSize prüft den Randfall ohne Fenstergröße (vor der
// ersten WindowSizeMsg): Der Hinweis erscheint trotzdem, umbrochen auf 80 Spalten.
func TestClipboardNoticeUnknownSize(t *testing.T) {
	m := clipStatusModel(t, LangEnglish, 1, 0, 0)
	if m.termWidth != 0 || m.termHeight != 0 {
		t.Skipf("Fenstergröße schon gesetzt (%dx%d)", m.termWidth, m.termHeight)
	}
	base := clipViewLines(m)
	shown := clipDone(m, true)
	extra := clipExtraLines(base, clipViewLines(shown))
	if clipSquash(strings.Join(extra, " ")) != clipSquash(shown.statusNotice) {
		t.Errorf("Hinweis unvollständig: %q", extra)
	}
	for _, l := range extra {
		if ansi.StringWidth(l) > 80 {
			t.Errorf("Zeile %q breiter als 80", l)
		}
	}
}

// TestClipboardNoticeWaylandText prüft die Auswahl des Textes: {clipboardHint,
// clipboardHintWayland} zeigt den wl-clipboard-Text OHNE "xclip" und "xsel"
// (unter reinem Wayland ohne X-Server wären sie wirkungslos); nur clipboardHint
// zeigt den xclip-Text; clipboardHintWayland ALLEIN zeigt nichts (es gibt
// keinen Hinweis ohne fehlendes Werkzeug); eine Meldung ohne Merkmale leert
// den Hinweis, auch den Wayland-Hinweis.
func TestClipboardNoticeWaylandText(t *testing.T) {
	m := clipStatusModel(t, LangDeutsch, 0, 120, 40)
	xText, wText := m.tr(txtClipboardToolMissing), m.tr(txtClipboardToolMissingWayland)
	if xText == wText || wText == "" || wText == string(txtClipboardToolMissingWayland) {
		t.Fatalf("Texte: %q / %q", xText, wText)
	}
	shown := clipDoneWayland(m)
	if shown.statusNotice != wText {
		t.Fatalf("Wayland: statusNotice = %q, erwartet %q", shown.statusNotice, wText)
	}
	plain := strings.Join(clipViewLines(shown), "\n")
	if !strings.Contains(plain, "wl-clipboard") || strings.Contains(plain, "xclip") || strings.Contains(plain, "xsel") {
		t.Errorf("Wayland-Ansicht nennt falsche Werkzeuge:\n%s", plain)
	}
	if shown = clipDone(m, true); shown.statusNotice != xText || !strings.Contains(strings.Join(clipViewLines(shown), "\n"), "xclip") {
		t.Errorf("nur clipboardHint: statusNotice = %q, erwartet %q", shown.statusNotice, xText)
	}
	updated, _ := m.Update(terminalDoneMsg{clipboardHintWayland: true})
	if got := updated.(AppModel); got.statusNotice != "" {
		t.Errorf("clipboardHintWayland allein darf keinen Hinweis zeigen: %q", got.statusNotice)
	}
	// Eine Meldung ohne Merkmale leert den Hinweis
	for _, shown := range []AppModel{clipDoneWayland(m), clipDone(m, true)} {
		updated, _ := shown.Update(terminalDoneMsg{})
		if got := updated.(AppModel); got.statusNotice != "" {
			t.Errorf("Meldung ohne Merkmale lässt %q stehen", got.statusNotice)
		}
	}
	// Wechsel zwischen den Texten
	shown = clipDoneWayland(m)
	shown = clipDone(shown, true)
	if shown.statusNotice != xText {
		t.Errorf("Wechsel Wayland -> X11: %q", shown.statusNotice)
	}
	// Der Wayland-Hinweis geht mit jeder Taste weg
	shown = press(t, clipDoneWayland(m), "a")
	if shown.statusNotice != "" {
		t.Error("Taste löscht den Wayland-Hinweis nicht")
	}
	// Alt+F4 beendet auch mit Wayland-Hinweis
	updated, cmd := m.Update(terminalDoneMsg{err: errAltF4Quit, clipboardHint: true, clipboardHintWayland: true})
	if !clipIsQuit(cmd) || updated.(AppModel).statusNotice != "" {
		t.Error("Alt+F4 mit Wayland-Merkmalen muss beenden und nichts anzeigen")
	}
}

// TestClipboardNoticeKeyBarVisibleSmallTerminals prüft bei sehr kleinen
// Fenstern (40x12 und 20x8, 4 Tunnel): Die Tastenleiste bleibt die letzte
// Zeile, gleich wie ohne Hinweis, für beide Hinweistexte und mehrere Sprachen;
// vom Hinweis bleibt mindestens eine Zeile, höchstens mit "…" gekürzt.
func TestClipboardNoticeKeyBarVisibleSmallTerminals(t *testing.T) {
	for _, lang := range []Language{LangDeutsch, LangEnglish, LangArabic, LangChinese, LangThai} {
		for _, size := range [][2]int{{40, 12}, {20, 8}} {
			base := clipStatusModel(t, lang, 4, size[0], size[1])
			baseLines := clipViewLines(base)
			for name, shown := range map[string]AppModel{"X11": clipDone(base, true), "Wayland": clipDoneWayland(base)} {
				lines := clipViewLines(shown)
				last := lines[len(lines)-1]
				if last != baseLines[len(baseLines)-1] || !strings.Contains(last, "t:") {
					t.Errorf("%s %v %s: Tastenleiste nicht mehr unten: %q", lang, size, name, last)
				}
				extra := clipExtraLines(baseLines, lines)
				if len(extra) < 2 || len(extra) > 2+max(size[1]-len(baseLines), 0) {
					t.Errorf("%s %v %s: %d zusätzliche Zeilen (Abstand + mindestens eine Hinweiszeile erwartet): %q", lang, size, name, len(extra), extra)
				}
				for _, l := range extra {
					if ansi.StringWidth(l) > size[0] {
						t.Errorf("%s %v %s: Zeile %q breiter als das Fenster", lang, size, name, l)
					}
				}
			}
		}
	}
}
