// Paket main - Datei-Manager (MC-Modus): Dialoge für Listenfilter und
// Auswahl per Muster, unterste Rahmenzeile (Build 93)
//
//   - Filter: Menü Links/Rechts (F9) -> "Filter …" (keine eigene Taste).
//     Enter übernimmt, leere Eingabe + Enter hebt den Filter auf, Esc
//     bricht ab, "q" ist ein normales Zeichen. Ein ungültiges Muster
//     meldet "Ungültiges Muster", der alte Filter bleibt und der Dialog
//     offen (zum Korrigieren).
//   - "+" Gruppe auswählen, "-" Gruppe abwählen (auch im Menü Datei neben
//     "*"): nur Dateien; Muster mit "/" am Ende nur Verzeichnisse
//     (Nutzerentscheidung 2026-12-01). ".." und Ausgeblendetes werden nie
//     markiert; ohne Treffer "Keine passenden Einträge". In der
//     Windows-Laufwerksliste wirkungslos.
//   - Unterste Rahmenzeile eines Fensters: links "Filter: *.jpg (12/340)",
//     rechts der freie Platz " 9.3G/19G (47%) ". Der Filter hat Vorrang;
//     passt nicht beides, fällt der freie Platz weg. Jede Zeile bleibt
//     genau fensterbreit (auch mit breiten Zeichen).
//
// Musterregeln und Fachlogik: filemanager_filter.go.
//
// @author Kurt Ingwer
// @date   2026-12-01 20:20
package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// newPatternInput legt das Eingabefeld für Muster an (mit Vorbelegung,
// Cursor am Ende, Fokus).
//
// @param value - Vorbelegung
// @return textinput.Model - Feld
// @date   2026-12-01 20:20
func newPatternInput(value string) textinput.Model {
	input := textinput.New()
	input.Prompt = ""
	input.CharLimit = fmPatternMaxLength
	input.SetValue(value)
	input.CursorEnd()
	input.Focus()
	return input
}

// fmOpenFilterDialog öffnet den Filter eines Fensters (vorbelegt mit dem
// aktuellen Filter).
//
// @param side - Seite (Menü Links/Rechts bzw. Fenster)
// @return tea.Model - Modell mit Dialog
// @return tea.Cmd - Cursor-Blinken
// @date   2026-12-01 20:20
func (m AppModel) fmOpenFilterDialog(side int) (tea.Model, tea.Cmd) {
	if side < 0 || side >= len(m.fm.panels) || m.fm.panels[side].fs == nil {
		return m, nil
	}
	m.fm.patternSide = side
	m.fm.patternInput = newPatternInput(m.fm.panels[side].filterText)
	m.fm.dialog = fmDialogFilter
	return m, textinput.Blink
}

// fmOpenGroupDialog öffnet "Gruppe auswählen" (mark=true, Taste "+") bzw.
// "Gruppe abwählen" (Taste "-") für das aktive Fenster. Vorbelegt ist das
// zuletzt benutzte Muster, anfangs "*" (wie im mc).
//
// @param mark - true = markieren, false = Markierung aufheben
// @return tea.Model - Modell mit Dialog
// @return tea.Cmd - Cursor-Blinken
// @date   2026-12-01 20:20
func (m AppModel) fmOpenGroupDialog(mark bool) (tea.Model, tea.Cmd) {
	side := m.fm.active
	if m.fm.panels[side].fs == nil {
		return m, nil
	}
	if m.fmInDriveList(side) {
		// Laufwerke sind keine Dateien: "+" bzw. "-" wirkt hier nicht
		m.fm.message = m.tr(txtFMDriveList)
		return m, nil
	}
	value := m.fm.selectPattern
	if value == "" {
		value = "*"
	}
	m.fm.patternSide = side
	m.fm.patternInput = newPatternInput(value)
	m.fm.dialog = fmDialogUnselectGroup
	if mark {
		m.fm.dialog = fmDialogSelectGroup
	}
	return m, textinput.Blink
}

// handleFMPatternKeys verarbeitet Tasten in den Musterdialogen. Esc
// bricht ab, Enter übernimmt; alle anderen Tasten (auch "q", "j", "k")
// gehen ins Feld.
//
// @param msg - Tastendruck
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - Folgekommando des Felds
// @date   2026-12-01 20:20
func (m AppModel) handleFMPatternKeys(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.fm.dialog = fmDialogNone
		m.fm.message = ""
		return m, nil
	case tea.KeyEnter:
		return m.fmSubmitPattern()
	}
	m.fm.message = ""
	var cmd tea.Cmd
	m.fm.patternInput, cmd = m.fm.patternInput.Update(msg)
	return m, cmd
}

// fmSubmitPattern übernimmt die Eingabe des offenen Musterdialogs.
//
// @return tea.Model - Aktualisiertes Modell
// @return tea.Cmd - kein Folgekommando
// @date   2026-12-01 20:20
func (m AppModel) fmSubmitPattern() (tea.Model, tea.Cmd) {
	text := m.fm.patternInput.Value()
	pattern, err := compileFMPattern(text)
	if err != nil {
		// Dialog bleibt offen, der bisherige Zustand bleibt unverändert
		m.fm.message = fmt.Sprintf(m.tr(txtFMBadPattern), sanitizeFileName(strings.TrimSpace(text)))
		return m, nil
	}
	side := m.fm.patternSide
	if side < 0 || side >= len(m.fm.panels) {
		side = m.fm.active
	}
	panel := &m.fm.panels[side]
	dialog := m.fm.dialog
	m.fm.dialog = fmDialogNone
	m.fm.message = ""
	if dialog == fmDialogFilter {
		// Leere Eingabe (pattern nil) hebt den Filter auf
		panel.setFilter(strings.TrimSpace(text), pattern, m.fmVisibleRows())
		return m, nil
	}
	if pattern == nil {
		// Leere Auswahl: nichts zu tun
		return m, nil
	}
	m.fm.selectPattern = text
	if panel.markByPattern(pattern, dialog == fmDialogSelectGroup) == 0 {
		m.fm.message = m.tr(txtFMNoMatches)
	}
	return m, nil
}

// fmPatternDialogLines liefert Titel, Inhalt und Tastenhilfe der
// Musterdialoge.
//
// @param inner - Innenbreite des Dialogs
// @return string - Titel
// @return []string - Inhalt
// @return string - Tastenhilfe
// @date   2026-12-01 20:20
func (m AppModel) fmPatternDialogLines(inner int) (string, []string, string) {
	title, prompt := txtFMFilterTitle, txtFMFilterPrompt
	switch m.fm.dialog {
	case fmDialogSelectGroup:
		title, prompt = txtFMMenuSelectGroup, txtFMSelectPrompt
	case fmDialogUnselectGroup:
		title, prompt = txtFMMenuUnselectGroup, txtFMUnselectPrompt
	}
	input := m.fm.patternInput
	input.Width = max(inner-1, 1)
	lines := append(wrapText(m.tr(prompt), inner), input.View())
	return m.tr(title), lines, m.tr(txtFMPatternHelp)
}

// fmBottomTexts liefert die Texte der untersten Rahmenzeile: links den
// Filter, rechts den freien Platz (jeweils mit Leerzeichen eingefasst).
// Am Rand bleibt je ein Rahmenstrich; zwischen beiden mindestens einer.
// Passt nicht beides, fällt der freie Platz weg; ein zu langer Filter wird
// gekürzt.
//
// @param panel - Fenster
// @param inner - Innenbreite des Fensters
// @return string - linker Text ("" = keiner)
// @return string - rechter Text ("" = keiner)
// @date   2026-12-01 20:20
func (m AppModel) fmBottomTexts(panel filePanel, inner int) (string, string) {
	avail := inner - 2
	if avail < 1 {
		return "", ""
	}
	left, right := "", ""
	if panel.filter != nil {
		visible, total := panel.filterCounts()
		left = " " + fmt.Sprintf(m.tr(txtFMFilterInfo), sanitizeFileName(panel.filterText), visible, total) + " "
	}
	if panel.space.ok && panel.space.path == panel.path {
		right = " " + panel.space.value.text() + " "
	}
	if ansi.StringWidth(left) > avail {
		left = fitWidth(left, avail)
	}
	gap := 0
	if left != "" {
		gap = 1
	}
	if ansi.StringWidth(left)+gap+ansi.StringWidth(right) > avail {
		right = ""
	}
	return left, right
}

// renderFMBottomBorder rendert die unterste Rahmenzeile eines Fensters
// (genau inner+2 Zellen breit) mit Filter und freiem Platz.
//
// @param panel - Fenster
// @param st - Stile des Farbmodus
// @param inner - Innenbreite
// @return string - Zeile
// @date   2026-12-01 20:20
func (m AppModel) renderFMBottomBorder(panel filePanel, st fmStyles, inner int) string {
	left, right := m.fmBottomTexts(panel, inner)
	if left == "" && right == "" {
		return st.frame.Render("└" + strings.Repeat("─", max(inner, 0)) + "┘")
	}
	fill := inner - 2 - ansi.StringWidth(left) - ansi.StringWidth(right)
	return st.frame.Render("└─" + left + strings.Repeat("─", max(fill, 0)) + right + "─┘")
}
