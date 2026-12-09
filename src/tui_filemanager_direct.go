// Paket main - Datei-Manager: Oberfläche der Direktübertragung (Build 94, T5)
//
// Nach der Bestätigung von F5/F6 (Enter) gilt:
//   - Sind nicht beide Fenster Exec-fähige Server (Lokaler PC beteiligt)
//     oder hing Exec schon, startet das Kopieren sofort über lokal wie
//     bisher (eine Logzeile).
//   - Sonst läuft die Vorprüfung (prepareDirect) im Hintergrund mit
//     Wartedialog (fmDialogDirectCheck, höchstens directCheckTimeout, Esc
//     bricht den ganzen Vorgang ab). Scheitert eine Bedingung, startet das
//     Kopieren sofort über lokal; Fortschritt und Ergebnis nennen den
//     kurzen Grund.
//   - Bestanden bei gleichem Konto: Start direkt auf dem Server, OHNE
//     Hinweis (kein Schlüssel verlässt den PC).
//   - Bestanden bei Server 1 -> Server 2: Risikohinweis (fmDialogDirectRisk)
//     vor JEDEM Start, nichts wird gespeichert. j/y = direkt, n = über
//     diesen PC, q/Esc = abbrechen; Enter bewirkt nichts (kein Enter-Enter
//     ins Folgenreiche). Server-Namen nur bereinigt (sanitizeFileName ->
//     displaySafeText).
//   - Sicherheitsfix 2026-12-08: Bis zum Hinweis hat Server 1 KEINE
//     Freigabe des Agenten bekommen (die Vorprüfung läuft ohne Agent).
//     Probeverbindung und rsync mit Freigabe startet erst runCopy nach
//     „j“/„y“; bei „n“, „q“ oder Esc bekommt Server 1 nie eine. Der
//     Hinweis nennt Quelle, Benutzer und Ziel und sagt deutlich, dass Root
//     oder Programme des Kontos auf der Quelle sich am Ziel dauerhaften
//     Zugang einrichten können.
//
// Ein Plan, der nicht mehr gebraucht wird (Esc, n, veraltetes Ergebnis,
// Datei-Manager geschlossen), wird im Hintergrund aufgeräumt (discard:
// Auftragsordner auf Server 1 löschen, eigene Verbindung schließen).
//
// Routing: fmDirectCheckedMsg erfüllt fmAsyncMsg (tui_filemanager_auto.go),
// tui.go braucht keinen eigenen Fall.
//
// Veraltete Ergebnisse (Fix 2026-12-08): Die Nummer der Vorprüfung zählt je
// Sitzung nur hoch (fileManager.directCheckSeq); zusätzlich trägt der Plan
// Quell- und Zielverzeichnis, runCopy verwirft ihn bei Abweichung.
//
// @author Kurt Ingwer
// @date   2026-12-08 16:15
package main

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// fmDirectCheckedMsg meldet das Ergebnis der Vorprüfung.
type fmDirectCheckedMsg struct {
	// session - Sitzung des Datei-Managers
	session int
	// check - Nummer der Vorprüfung (ältere Ergebnisse verfallen)
	check int
	// plan - Plan bei directOK (sonst nil)
	plan *directPlan
	// reason - Ergebnis
	reason directReason
}

// applyFM übernimmt das Ergebnis der Vorprüfung: veraltet = Plan
// aufräumen; bestanden = Risikohinweis bzw. (gleiches Konto) Start auf dem
// Server; gescheitert = Start über lokal mit Grund.
//
// @param m - Modell
// @return tea.Model - Modell
// @return tea.Cmd - Folgekommando
// @date   2026-12-07 13:20
func (msg fmDirectCheckedMsg) applyFM(m AppModel) (tea.Model, tea.Cmd) {
	if m.state != ViewFileManager || msg.session != m.fm.session ||
		m.fm.dialog != fmDialogDirectCheck || msg.check != m.fm.copy.directCheck {
		msg.plan.discard()
		return m, nil
	}
	if m.fm.copy.directCancel != nil {
		m.fm.copy.directCancel()
		m.fm.copy.directCancel = nil
	}
	if msg.reason == directOK && msg.plan != nil {
		if msg.plan.mode == directModeServer {
			return m.fmLaunchCopy(msg.plan)
		}
		m.fm.copy.directPlan = msg.plan
		m.fm.dialog = fmDialogDirectRisk
		return m, nil
	}
	msg.plan.discard()
	m.fm.copy.directReason = msg.reason
	return m.fmLaunchCopy(nil)
}

// fmDirectInput beschreibt den bestätigten Auftrag für die Vorprüfung.
//
// @return directInput - Auftrag
// @date   2026-12-07 13:20
func (m AppModel) fmDirectInput() directInput {
	src := m.fm.panels[m.fm.copy.source]
	dst := m.fm.panels[1-m.fm.copy.source]
	in := directInput{
		src: src.fs, dst: dst.fs,
		srcConn: src.conn, dstConn: dst.conn,
		srcDir: src.path, dstDir: dst.path,
		sameAccount: fmSameAccount(src.conn, dst.conn),
	}
	if connect := m.fmConnect; connect != nil {
		// Eigene neue Verbindung zu Server 1, nur Auto-Anmeldung (nie ein
		// Passwort abfragen oder speichern)
		in.connect = func(conn Connection) (remoteFS, error) { return connect(conn, "") }
	}
	if m.sshManager != nil && m.sshManager.logger != nil {
		in.logf = m.sshManager.logger.Info
	}
	return in
}

// fmStartCopy wird nach der Bestätigung aufgerufen: Vorprüfung des
// Direktwegs, wo sie in Frage kommt, sonst sofort über lokal. Die Nummer
// der Vorprüfung kommt aus fileManager.directCheckSeq (Fix 2026-12-08).
//
// @return tea.Model - Modell mit Warte- bzw. Fortschrittsdialog
// @return tea.Cmd - Vorprüfung bzw. Warten auf die erste Meldung
// @date   2026-12-08 16:15
func (m AppModel) fmStartCopy() (tea.Model, tea.Cmd) {
	in := m.fmDirectInput()
	reason := decideDirect(staticDirectFacts(in))
	if reason != directPending {
		// Feststehender Grund (Lokaler PC, Exec hing): genau eine Logzeile
		if in.logf != nil {
			in.logf("%s", directReasonLog(reason))
		}
		m.fm.copy.directReason = reason
		return m.fmLaunchCopy(nil)
	}
	ctx, cancel := context.WithTimeout(context.Background(), directCheckTimeout)
	// Nummer aus dem Sitzungszähler (nie zurückgesetzt, Fix 2026-12-08):
	// F5 -> Esc -> F5 bekommt eine neue Nummer, das späte Ergebnis der
	// ersten Vorprüfung verfällt
	m.fm.directCheckSeq++
	m.fm.copy.directCheck = m.fm.directCheckSeq
	m.fm.copy.directCancel = cancel
	m.fm.dialog = fmDialogDirectCheck
	msg := fmDirectCheckedMsg{session: m.fm.session, check: m.fm.copy.directCheck}
	return m, func() tea.Msg {
		msg.plan, msg.reason = prepareDirect(ctx, in)
		return msg
	}
}

// handleFMDirectKeys verarbeitet Tasten im Wartedialog und im
// Risikohinweis.
//
// @param key - Taste
// @return tea.Model - Modell
// @return tea.Cmd - Folgekommando
// @date   2026-12-07 13:20
func (m AppModel) handleFMDirectKeys(key string) (tea.Model, tea.Cmd) {
	switch m.fm.dialog {
	case fmDialogDirectCheck:
		if key == "esc" || key == "q" {
			// Ganzen Vorgang abbrechen; das späte Ergebnis räumt sich selbst auf
			if m.fm.copy.directCancel != nil {
				m.fm.copy.directCancel()
				m.fm.copy.directCancel = nil
			}
			return m.fmDirectAbort(), nil
		}
	case fmDialogDirectRisk:
		switch key {
		case "j", "y":
			plan := m.fm.copy.directPlan
			m.fm.copy.directPlan = nil
			return m.fmLaunchCopy(plan)
		case "n":
			m.fm.copy.directPlan.discard()
			m.fm.copy.directPlan = nil
			if m.sshManager != nil && m.sshManager.logger != nil {
				m.sshManager.logger.Info("%s", directReasonLog(directUserChoice))
			}
			m.fm.copy.directReason = directUserChoice
			return m.fmLaunchCopy(nil)
		case "q", "esc":
			m.fm.copy.directPlan.discard()
			m.fm.copy.directPlan = nil
			return m.fmDirectAbort(), nil
		}
		// Enter und alle anderen Tasten: nichts (bewusste Wahl)
	}
	return m, nil
}

// fmDirectAbort schließt den Dialog mit der Meldung „abgebrochen“.
//
// @return AppModel - Modell
// @date   2026-12-07 13:20
func (m AppModel) fmDirectAbort() AppModel {
	m.fm.dialog = fmDialogNone
	if m.fm.copy.move {
		m.fm.message = m.tr(txtFMMoveCancelled)
	} else {
		m.fm.message = m.tr(txtFMCopyCancelled)
	}
	return m
}

// fmDirectDiscard räumt beim Schließen des Datei-Managers eine laufende
// Vorprüfung und einen unbestätigten Plan auf.
//
// @date   2026-12-07 13:20
func (m AppModel) fmDirectDiscard() {
	if m.fm.copy.directCancel != nil {
		m.fm.copy.directCancel()
	}
	m.fm.copy.directPlan.discard()
}

// fmConnLabel liefert den Anzeigenamen einer Verbindung: Name (Host),
// bereinigt (Server-Namen sind Nutzerdaten, aber nie ungeprüft anzeigen).
//
// @param conn - Verbindung
// @return string - bereinigter Name
// @date   2026-12-07 13:20
func fmConnLabel(conn Connection) string {
	name, host := strings.TrimSpace(conn.Name), strings.TrimSpace(conn.Host)
	label := name
	switch {
	case name == "":
		label = host
	case host != "" && !strings.EqualFold(name, host):
		label = name + " (" + host + ")"
	}
	return sanitizeFileName(label)
}

// fmDirectDialogLines liefert Titel, Zeilen und Tastenhilfe des Wartedialogs
// bzw. des Risikohinweises. Der Hinweis setzt Quelle, Benutzer und Ziel
// bereinigt ein (Reihenfolge der drei %s in txtFMDirectRiskText).
//
// @param inner - Innenbreite
// @return string - Titel
// @return []string - Zeilen
// @return string - Tastenhilfe
// @date   2026-12-08 11:30
func (m AppModel) fmDirectDialogLines(inner int) (string, []string, string) {
	src := m.fm.panels[m.fm.copy.source]
	dst := m.fm.panels[1-m.fm.copy.source]
	user := dst.conn.User
	if p := m.fm.copy.directPlan; p != nil && p.target != nil {
		user = p.target.User
	}
	srcLabel, dstLabel := fmConnLabel(src.conn), fmConnLabel(dst.conn)
	userLabel := sanitizeFileName(strings.TrimSpace(user))
	who := []string{
		fitWidth(m.tr(txtFMSource)+" "+srcLabel, inner),
		fitWidth(m.tr(txtFMTarget)+" "+userLabel+"@"+dstLabel, inner),
	}
	if m.fm.dialog == fmDialogDirectRisk {
		lines := append(who, "")
		// Namen sind Argumente, nie Format: ein "%" im Namen bleibt Text
		text := fmt.Sprintf(m.tr(txtFMDirectRiskText), srcLabel, userLabel, dstLabel)
		lines = append(lines, wrapText(text, inner)...)
		return m.tr(txtFMDirectRiskTitle), lines, m.tr(txtFMDirectRiskHelp)
	}
	lines := append(wrapText(m.tr(txtFMDirectChecking), inner), "")
	lines = append(lines, who...)
	return m.tr(txtFMDirectCheckTitle), lines, m.tr(txtFMCancelHelp)
}

// fmDirectReasonLines liefert die Zeile „Direktweg nicht möglich: …“ für
// den Fortschritt (nur für anzeigbare Gründe).
//
// @param reason - Grund
// @param inner - Innenbreite
// @return []string - umbrochener Text oder nil
// @date   2026-12-07 13:20
func (m AppModel) fmDirectReasonLines(reason directReason, inner int) []string {
	key, ok := directReasonText(reason)
	if !ok {
		return nil
	}
	return wrapText(fmt.Sprintf(m.tr(txtFMDirectFallback), m.tr(key)), inner)
}

// fmDirectSummary liefert den Zusatz der Ergebnismeldung: Anteile je Weg
// und ggf. der Grund, warum nicht (ganz) direkt übertragen wurde.
//
// @param result - Ergebnis
// @return string - " · …" oder ""
// @date   2026-12-07 13:20
func (m AppModel) fmDirectSummary(result copyResult) string {
	var parts []string
	if result.directFiles > 0 {
		parts = append(parts, fmt.Sprintf(m.tr(txtFMCopyRouteSplit), result.directFiles, max(result.files-result.directFiles, 0)))
	}
	reason := m.fm.copy.directReason
	if result.directReason != directOK {
		reason = result.directReason
	}
	if key, ok := directReasonText(reason); ok {
		parts = append(parts, fmt.Sprintf(m.tr(txtFMDirectFallback), m.tr(key)))
	}
	if len(parts) == 0 {
		return ""
	}
	return " · " + strings.Join(parts, " · ")
}
