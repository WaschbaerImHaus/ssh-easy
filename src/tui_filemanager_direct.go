// Paket main - Datei-Manager: Oberfläche der Direktübertragung (Build 94, T5;
// Schwelle Build 95)
//
// Nach der Bestätigung von F5/F6 (Enter) gilt:
//   - Sind nicht beide Fenster Exec-fähige Server (Lokaler PC beteiligt)
//     oder hing Exec schon, startet das Kopieren sofort über lokal wie
//     bisher (eine Logzeile).
//   - Gleiches Konto: Die Vorprüfung (prepareDirect) läuft VOR dem Start im
//     Hintergrund mit Wartedialog (fmDialogDirectCheck, höchstens
//     directCheckTimeout, Esc bricht den ganzen Vorgang ab). Bestanden:
//     Start direkt auf dem Server, OHNE Hinweis (kein Schlüssel verlässt
//     den PC), unabhängig von der Größe. Gescheitert: sofort über lokal;
//     Fortschritt und Ergebnis nennen den kurzen Grund.
//   - Server 1 -> Server 2 (Build 95, Nutzerwunsch „das Fenster stört“):
//     Das Kopieren startet sofort mit einem Gate (fmCopyState.directGate)
//     und erfasst zuerst. Unter der Schwelle (directPromptMinFiles Dateien
//     und directPromptMinBytes Bytes, filemanager_direct_offer.go) läuft es
//     still über lokal weiter - keine Vorprüfung, kein Hinweis, kein Agent.
//     Ab der Schwelle meldet es directOffer; erst dann laufen Wartedialog
//     und Vorprüfung wie oben, das Ergebnis geht als Antwort ans Gate
//     (fmDirectProceed), Abbruch über fmDirectCancel.
//   - Vorprüfung bestanden bei Server 1 -> Server 2: Risikohinweis (fmDialogDirectRisk)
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
// @date   2026-12-09 14:37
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
// Server; gescheitert = über lokal mit Grund (Start bzw. Antwort am Gate,
// fmDirectProceed).
//
// @param m - Modell
// @return tea.Model - Modell
// @return tea.Cmd - Folgekommando
// @date   2026-12-09 14:37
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
			return m.fmDirectProceed(msg.plan, directOK)
		}
		m.fm.copy.directPlan = msg.plan
		m.fm.dialog = fmDialogDirectRisk
		return m, nil
	}
	msg.plan.discard()
	m.fm.copy.directReason = msg.reason
	return m.fmDirectProceed(nil, msg.reason)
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

// fmStartCopy wird nach der Bestätigung aufgerufen: feststehender Grund =
// sofort über lokal; gleiches Konto = Vorprüfung vor dem Start; Server 1 ->
// Server 2 = Start mit Gate, die Schwelle entscheidet erst nach dem
// Erfassen (Build 95, awaitDirect).
//
// @return tea.Model - Modell mit Warte- bzw. Fortschrittsdialog
// @return tea.Cmd - Vorprüfung bzw. Warten auf die erste Meldung
// @date   2026-12-09 14:37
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
	if !in.sameAccount {
		// Server 1 -> Server 2: erst erfassen, dann entscheiden. Puffer 1:
		// Die Oberfläche antwortet genau einmal und blockiert nie
		m.fm.copy.directGate = make(chan directAnswer, 1)
		return m.fmLaunchCopy(nil)
	}
	return m.fmStartDirectCheck(in)
}

// fmStartDirectCheck startet die Vorprüfung mit Wartedialog. Die Nummer der
// Vorprüfung kommt aus fileManager.directCheckSeq (Fix 2026-12-08).
//
// @param in - Auftrag
// @return tea.Model - Modell mit Wartedialog
// @return tea.Cmd - Vorprüfung
// @date   2026-12-09 14:37
func (m AppModel) fmStartDirectCheck(in directInput) (tea.Model, tea.Cmd) {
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
// Risikohinweis (mit Gate: Antwort an den wartenden Vorgang, Build 95).
//
// @param key - Taste
// @return tea.Model - Modell
// @return tea.Cmd - Folgekommando
// @date   2026-12-09 14:37
func (m AppModel) handleFMDirectKeys(key string) (tea.Model, tea.Cmd) {
	switch m.fm.dialog {
	case fmDialogDirectCheck:
		if key == "esc" || key == "q" {
			// Ganzen Vorgang abbrechen; das späte Ergebnis räumt sich selbst auf
			if m.fm.copy.directCancel != nil {
				m.fm.copy.directCancel()
				m.fm.copy.directCancel = nil
			}
			return m.fmDirectCancel()
		}
	case fmDialogDirectRisk:
		switch key {
		case "j", "y":
			plan := m.fm.copy.directPlan
			m.fm.copy.directPlan = nil
			return m.fmDirectProceed(plan, directOK)
		case "n":
			m.fm.copy.directPlan.discard()
			m.fm.copy.directPlan = nil
			if m.sshManager != nil && m.sshManager.logger != nil {
				m.sshManager.logger.Info("%s", directReasonLog(directUserChoice))
			}
			m.fm.copy.directReason = directUserChoice
			return m.fmDirectProceed(nil, directUserChoice)
		case "q", "esc":
			m.fm.copy.directPlan.discard()
			m.fm.copy.directPlan = nil
			return m.fmDirectCancel()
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

// fmDirectOffered verarbeitet das Angebot des wartenden Vorgangs (Auftrag
// über der Schwelle, Build 95): Vorprüfung mit Wartedialog starten. Kreuzt
// sich das Angebot mit Esc im Fortschritt, antwortet es sofort mit Abbruch.
//
// @return tea.Model - Modell
// @return tea.Cmd - Vorprüfung bzw. Warten auf die nächste Meldung
// @date   2026-12-09 14:37
func (m AppModel) fmDirectOffered() (tea.Model, tea.Cmd) {
	if m.fm.copy.directGate == nil {
		// Kann nicht vorkommen (Angebot nur mit Gate): weiter warten
		return m, m.waitCopyEvent()
	}
	if m.fm.copy.cancelling {
		m.fmDirectAnswer(directAnswer{abort: true})
		return m, m.waitCopyEvent()
	}
	return m.fmStartDirectCheck(m.fmDirectInput())
}

// fmDirectAnswer gibt dem wartenden Vorgang seine Antwort, ohne je zu
// blockieren (Puffer 1). Ist der Puffer schon belegt, wird ein Plan
// aufgeräumt statt verloren.
//
// @param answer - Antwort
// @date   2026-12-09 14:37
func (m AppModel) fmDirectAnswer(answer directAnswer) {
	select {
	case m.fm.copy.directGate <- answer:
	default:
		answer.plan.discard()
	}
}

// fmDirectProceed setzt nach Vorprüfung bzw. Risikohinweis fort: ohne Gate
// startet das Kopieren (bisheriger Ablauf), mit Gate bekommt der wartende
// Vorgang Plan bzw. Grund, und der Fortschritt übernimmt wieder.
//
// @param plan - Plan (nil = über lokal)
// @param reason - Grund für „über lokal“ (directOK = keiner)
// @return tea.Model - Modell mit Fortschrittsdialog
// @return tea.Cmd - Warten auf die nächste Meldung
// @date   2026-12-09 14:37
func (m AppModel) fmDirectProceed(plan *directPlan, reason directReason) (tea.Model, tea.Cmd) {
	if m.fm.copy.directGate == nil {
		return m.fmLaunchCopy(plan)
	}
	m.fmDirectAnswer(directAnswer{plan: plan, reason: reason})
	m.fm.dialog = fmDialogCopying
	return m, m.waitCopyEvent()
}

// fmDirectCancel bricht im Warte- oder Hinweisdialog den ganzen Vorgang ab:
// ohne Gate sofort (fmDirectAbort), mit Gate über den wartenden Vorgang -
// er meldet sich mit „abgebrochen“ (fmFinishCopy), nichts wurde kopiert.
//
// @return tea.Model - Modell
// @return tea.Cmd - nil bzw. Warten auf das Ergebnis
// @date   2026-12-09 14:37
func (m AppModel) fmDirectCancel() (tea.Model, tea.Cmd) {
	if m.fm.copy.directGate == nil {
		return m.fmDirectAbort(), nil
	}
	m.fmDirectAnswer(directAnswer{abort: true})
	if m.fm.copy.cancel != nil {
		m.fm.copy.cancel()
	}
	m.fm.copy.cancelling = true
	m.fm.dialog = fmDialogCopying
	return m, m.waitCopyEvent()
}

// fmDirectDiscard räumt beim Schließen des Datei-Managers eine laufende
// Vorprüfung und einen unbestätigten Plan auf. Wartet ein Vorgang am Gate
// (Warte- oder Hinweisdialog, Build 95), bekommt er den Abbruch.
//
// @date   2026-12-09 14:37
func (m AppModel) fmDirectDiscard() {
	if m.fm.copy.directCancel != nil {
		m.fm.copy.directCancel()
	}
	m.fm.copy.directPlan.discard()
	if m.fm.copy.directGate != nil && (m.fm.dialog == fmDialogDirectCheck || m.fm.dialog == fmDialogDirectRisk) {
		m.fmDirectAnswer(directAnswer{abort: true})
		if m.fm.copy.cancel != nil {
			m.fm.copy.cancel()
		}
	}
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
