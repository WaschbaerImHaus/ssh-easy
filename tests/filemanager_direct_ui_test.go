// Paket main - Tests: Oberfläche der Direktübertragung (Build 94, T6, TF5.1-5.3)
//
// Prüft den Ablauf nach der Bestätigung von F5/F6: Wartedialog, Risikohinweis
// (Enter bewirkt nichts, j/y startet direkt, n über lokal, q/Esc bricht ab),
// gleiches Konto ohne Hinweis, veraltete Ergebnisse, Esc im Wartedialog,
// Schließen des Datei-Managers, bereinigte Server-Namen, Bildschirmgröße in
// allen Farbmodi, Weg-Anzeige in Deutsch und Englisch sowie die
// Ergebnismeldung (fmDirectSummary, Zusatz nach Esc während rsync). Die
// Server sind Fakes (dxServer); die Vorprüfung läuft echt.
//
// @author Kurt Ingwer
// @date   2026-12-09 15:05
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// dxUI bündelt Modell und Fake-Server einer Oberflächenprüfung.
type dxUI struct {
	*dxPrep
	home string
	// m - Datei-Manager, links Quelle (Server 1), rechts Ziel
	m AppModel
}

// newDXUI öffnet den Datei-Manager mit zwei Fake-Servern. remote: Server 1 ->
// Server 2 (verschiedene Hosts); sonst gleiches Konto (rechts Ordner "ziel").
// Build 95: Bei remote senkt der Helfer die Schwelle des Direktwegs auf
// 1 Datei / 1 Byte (per t.Cleanup zurückgesetzt), damit die bisherigen
// Abläufe (Vorprüfung, Risikohinweis) mit der kleinen Testdatei laufen; die
// Schwelle selbst prüft filemanager_direct_offer_test.go mit den
// Standardwerten.
func newDXUI(t *testing.T, remote bool) *dxUI {
	t.Helper()
	home := b94HomeEnv(t)
	u := &dxUI{dxPrep: newDXPrep(t), home: home}
	u.sameAccount = !remote
	if remote {
		oldF, oldB := directPromptMinFiles, directPromptMinBytes
		directPromptMinFiles, directPromptMinBytes = 1, 1
		t.Cleanup(func() { directPromptMinFiles, directPromptMinBytes = oldF, oldB })
	}
	u.srcMem.addDir("/home/a/ziel", 0o755)
	m := newListTestModel(t, "Links", "Rechts")
	if remote {
		m.connections[1].Host = "10.0.0.2"
	}
	calls := map[string]int{}
	m.fmConnect = func(conn Connection, password string) (remoteFS, error) {
		calls[conn.ID]++
		switch {
		case conn.ID == "id-0" && calls[conn.ID] == 1:
			return u.panel, nil
		case conn.ID == "id-0":
			// zweite Verbindung zu Server 1 für den Direktweg
			return u.own, nil
		case remote:
			return u.dst, nil
		}
		return u.panel, nil
	}
	m.termWidth, m.termHeight = 100, 30
	m = openPick(t, m)
	m = pickSide(t, m, "Links")
	m = pickSide(t, m, "Rechts")
	if m.state != ViewFileManager {
		t.Fatalf("state = %v (%q)", m.state, m.fm.message)
	}
	if !remote {
		m.fm.panels[1].path = "/home/a/ziel"
	}
	u.m = m
	return u
}

// confirm wählt name, drückt key (f5/f6) und Enter und liefert das Modell mit
// dem Warte-Kommando der Vorprüfung (noch nicht ausgeführt). Build 95: Bei
// Server 1 -> Server 2 (Gate) erfasst der Vorgang zuerst; confirm arbeitet die
// Meldungen ab, bis das Angebot den Wartedialog öffnet (oder der Vorgang
// endet), und liefert dann das Kommando der Vorprüfung.
func (u *dxUI) confirm(t *testing.T, name, key string) tea.Cmd {
	t.Helper()
	m := cursorTo(t, u.m, name)
	m = pressRun(t, m, key)
	if m.fm.dialog != fmDialogCopyConfirm {
		t.Fatalf("Dialog %v, erwartet Bestätigung", m.fm.dialog)
	}
	updated, cmd := m.Update(keyMsgFor("enter"))
	u.m = updated.(AppModel)
	// Build 95: Server 1 -> Server 2 erfasst zuerst, das Angebot kommt als Meldung;
	// die Schleife endet mit dem Wartedialog, dem Ende des Vorgangs oder ohne Kommando
	for i := 0; i < 1000 && u.m.fm.dialog == fmDialogCopying && u.m.fm.copy.directGate != nil && cmd != nil; i++ {
		msg := cfExec(t, cmd)
		updated, cmd = u.m.Update(msg)
		u.m = updated.(AppModel)
	}
	return cmd
}

// toRisk führt die Vorprüfung aus und liefert das Modell mit Risikohinweis.
func (u *dxUI) toRisk(t *testing.T, name, key string) {
	t.Helper()
	cmd := u.confirm(t, name, key)
	if u.m.fm.dialog != fmDialogDirectCheck || cmd == nil {
		t.Fatalf("Dialog %v, Kommando %v; erwartet Wartedialog der Vorprüfung", u.m.fm.dialog, cmd != nil)
	}
	msg := cfExec(t, cmd)
	if _, ok := msg.(fmDirectCheckedMsg); !ok {
		t.Fatalf("Nachricht %T, erwartet fmDirectCheckedMsg", msg)
	}
	updated, _ := u.m.Update(msg)
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogDirectRisk || u.m.fm.copy.directPlan == nil {
		t.Fatalf("Dialog %v, Plan %v; erwartet Risikohinweis mit Plan (Meldung %q)", u.m.fm.dialog, u.m.fm.copy.directPlan != nil, u.m.fm.message)
	}
}

// key sendet eine Taste und liefert das Folgekommando.
func (u *dxUI) key(k string) tea.Cmd {
	updated, cmd := u.m.Update(keyMsgFor(k))
	u.m = updated.(AppModel)
	return cmd
}

// finish treibt den Kopiervorgang bis zum Ende.
func (u *dxUI) finish(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	u.m, _ = cfUIDrive(t, u.m, cmd)
	if u.m.fm.dialog != fmDialogNone {
		t.Fatalf("Dialog %v nach dem Kopieren, erwartet keiner (Rückfrage?)", u.m.fm.dialog)
	}
}

// logText liefert das Log der Sitzung.
func (u *dxUI) logText() string {
	b, _ := os.ReadFile(filepath.Join(u.home, ".ssh-easy", "ssh-easy.log"))
	return string(b)
}

// screen liefert den sichtbaren Text.
func (u *dxUI) screen() string { return stripANSI(u.m.View()) }

// agentCalls zählt die Serverbefehle, die mit freigegebenem Agenten liefen
// (opts.agent != nil), über alle Fake-Server der Sitzung. Der erste solche
// Befehl einer Verbindung ist der Prüfaufruf directReachCommand.
func (u *dxUI) agentCalls() int {
	n := 0
	for _, srv := range []*dxServer{u.panel, u.own, u.dst} {
		for _, c := range srv.callList() {
			if c.agent != nil {
				n++
			}
		}
	}
	return n
}

// TestDirectUIRiskDialogAppears prüft TF5.1: Nach Enter im Bestätigungsdialog
// erscheint zuerst der Wartedialog, dann der Risikohinweis mit Quelle, Benutzer
// und Ziel (bereinigt), Titel und Tastenhilfe. Es läuft noch NICHTS: kein
// rsync, nichts am Ziel. Enter und andere Tasten bewirken nichts (bewusste
// Wahl, kein Enter-Enter ins Folgenreiche) - der Plan bleibt erhalten.
func TestDirectUIRiskDialogAppears(t *testing.T) {
	u := newDXUI(t, true)
	cmd := u.confirm(t, "notiz.txt", "f5")
	if u.m.fm.dialog != fmDialogDirectCheck || cmd == nil {
		t.Fatalf("Dialog %v, Kommando %v; erwartet Wartedialog", u.m.fm.dialog, cmd != nil)
	}
	if text := u.screen(); !strings.Contains(text, u.m.tr(txtFMDirectCheckTitle)) {
		t.Errorf("Wartedialog ohne Titel %q:\n%s", u.m.tr(txtFMDirectCheckTitle), text)
	}
	assertScreenSize(t, u.m)
	updated, _ := u.m.Update(cfExec(t, cmd))
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogDirectRisk || u.m.fm.copy.directPlan == nil {
		t.Fatalf("Dialog %v; erwartet Risikohinweis", u.m.fm.dialog)
	}
	text := u.screen()
	for _, want := range []string{u.m.tr(txtFMDirectRiskTitle), "Links (10.0.0.1)", "bob@Rechts (10.0.0.2)", "j: direkt", "q/Esc"} {
		if !strings.Contains(text, want) {
			t.Errorf("Risikohinweis ohne %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "%!") {
		t.Errorf("Formatfehler im Risikohinweis:\n%s", text)
	}
	assertScreenSize(t, u.m)
	if n := len(u.panel.rsyncCalls()) + len(u.own.rsyncCalls()); n != 0 || dxHas(u.dstMem, "/srv/b/notiz.txt") {
		t.Errorf("vor der Antwort lief schon etwas: rsync %d, Ziel %v", n, dxHas(u.dstMem, "/srv/b/notiz.txt"))
	}
	// Sicherheitsfix 2026-12-08: bis zur Antwort hat Server 1 keine Freigabe
	// des Agenten bekommen, und ssh zu Server 2 lief nie
	for _, srv := range []*dxServer{u.panel, u.own, u.dst} {
		for _, c := range srv.callList() {
			if c.agent != nil || c.command == directReachCommand {
				t.Errorf("vor „j“ lief %q mit Agent=%v", c.command, c.agent != nil)
			}
		}
	}
	plan := u.m.fm.copy.directPlan
	for _, k := range []string{"enter", "x", "a", "esc-nicht", "tab", " ", "J ", "N", "up", "down"} {
		if cmd := u.key(k); cmd != nil {
			t.Errorf("Taste %q löste ein Kommando aus", k)
		}
		if u.m.fm.dialog != fmDialogDirectRisk || u.m.fm.copy.directPlan != plan {
			t.Fatalf("Taste %q: Dialog %v, Plan geändert %v; erwartet unverändert", k, u.m.fm.dialog, u.m.fm.copy.directPlan != plan)
		}
	}
	if n := len(u.own.rsyncCalls()); n != 0 {
		t.Errorf("rsync lief nach unbeachteten Tasten (%d)", n)
	}
}

// TestDirectUIRiskYesStartsDirect prüft j und y: Der Kopiervorgang startet
// mit dem Plan, rsync läuft genau einmal über die eigene Verbindung zu Server 1,
// die Datei kommt am Ziel an, die Meldung nennt die Anteile je Weg, danach
// ist der Plan verbraucht und der Auftragsordner gelöscht.
func TestDirectUIRiskYesStartsDirect(t *testing.T) {
	for _, key := range []string{"j", "y"} {
		t.Run(key, func(t *testing.T) {
			u := newDXUI(t, true)
			u.toRisk(t, "notiz.txt", "f5")
			cmd := u.key(key)
			if u.m.fm.dialog != fmDialogCopying || cmd == nil || u.m.fm.copy.directPlan != nil {
				t.Fatalf("Dialog %v, Kommando %v, Plan übrig %v; erwartet Kopieren", u.m.fm.dialog, cmd != nil, u.m.fm.copy.directPlan != nil)
			}
			u.finish(t, cmd)
			if got, ok := u.dstMem.content("/srv/b/notiz.txt"); !ok || got != "hallo" {
				t.Errorf("notiz.txt am Ziel = %q (da: %v), erwartet hallo", got, ok)
			}
			if n := len(u.own.rsyncCalls()); n != 1 {
				t.Errorf("rsync-Aufrufe = %d, erwartet 1", n)
			}
			// Erst nach „j/y“ gibt es Befehle mit Agent; der erste ist die
			// Erreichbarkeitsprobe, erst danach folgt rsync
			if n := u.agentCalls(); n < 1 {
				t.Errorf("Befehle mit Agent = %d, erwartet mindestens 1 nach „%s“", n, key)
			}
			var withAgent []string
			for _, c := range u.own.callList() {
				if c.agent != nil {
					withAgent = append(withAgent, c.command)
				}
			}
			if len(withAgent) < 2 || withAgent[0] != directReachCommand || withAgent[1] != directRsyncRemoteCommand {
				t.Errorf("Befehle mit Agent = %q, erwartet erst directReachCommand, dann rsync", withAgent)
			}
			if want := fmt.Sprintf(u.m.tr(txtFMCopyRouteSplit), 1, 0); !strings.Contains(u.m.fm.message, want) {
				t.Errorf("Meldung %q ohne Anteile %q", u.m.fm.message, want)
			}
			if u.m.fm.copy.directPlan != nil {
				t.Errorf("Plan nach dem Kopieren noch gesetzt")
			}
			u.clean()
		})
	}
}

// TestDirectUIRiskNoGoesLocal prüft n: Der Plan wird verworfen (Auftragsordner
// gelöscht, eigene Verbindung zu), es startet der Weg über lokal, rsync läuft
// nie, die Datei kommt trotzdem an, und die Entscheidung steht im Log.
func TestDirectUIRiskNoGoesLocal(t *testing.T) {
	u := newDXUI(t, true)
	u.toRisk(t, "notiz.txt", "f5")
	cmd := u.key("n")
	if u.m.fm.dialog != fmDialogCopying || cmd == nil || u.m.fm.copy.directPlan != nil {
		t.Fatalf("Dialog %v, Kommando %v, Plan übrig %v; erwartet Kopieren über lokal", u.m.fm.dialog, cmd != nil, u.m.fm.copy.directPlan != nil)
	}
	if u.m.fm.copy.directReason != directUserChoice {
		t.Errorf("directReason = %v, erwartet directUserChoice", u.m.fm.copy.directReason)
	}
	u.finish(t, cmd)
	if n := len(u.own.rsyncCalls()); n != 0 {
		t.Errorf("rsync-Aufrufe = %d, erwartet 0", n)
	}
	if got, ok := u.dstMem.content("/srv/b/notiz.txt"); !ok || got != "hallo" {
		t.Errorf("notiz.txt am Ziel = %q (da: %v), erwartet über lokal kopiert", got, ok)
	}
	if n := u.agentCalls(); n != 0 {
		t.Errorf("Befehle mit Agent nach „n“ = %d, erwartet 0 (kein Schlüssel verlässt den PC)", n)
	}
	if !strings.Contains(u.logText(), directReasonLog(directUserChoice)) {
		t.Errorf("Log ohne die Zeile %q", directReasonLog(directUserChoice))
	}
	u.clean()
	dxWait(t, "eigene Verbindung geschlossen", func() bool { return u.own.closed.Load() })
}

// TestDirectUIRiskCancel prüft q und Esc im Risikohinweis (Kopieren und
// Verschieben): Der ganze Vorgang ist abgebrochen (passende Meldung, kein
// Dialog), der Plan verworfen und aufgeräumt, nichts kopiert, nichts gelöscht.
// Build 95: Der Vorgang wartet am Gate; die Taste meldet den Abbruch dorthin,
// die Oberfläche wartet auf das Ergebnis (Dialog „Kopieren“, cancelling) und
// zeigt erst dann die Abbruchmeldung. Das Ergebnis wird mit finish abgewartet.
func TestDirectUIRiskCancel(t *testing.T) {
	for _, move := range []bool{false, true} {
		for _, key := range []string{"q", "esc"} {
			t.Run(fmt.Sprintf("move=%v/%s", move, key), func(t *testing.T) {
				u := newDXUI(t, true)
				fkey, want := "f5", txtFMCopyCancelled
				if move {
					fkey, want = "f6", txtFMMoveCancelled
				}
				u.toRisk(t, "notiz.txt", fkey)
				cmd := u.key(key)
				if cmd == nil || u.m.fm.dialog != fmDialogCopying || !u.m.fm.copy.cancelling {
					t.Fatalf("Abbruch: Kommando %v, Dialog %v; erwartet Warten auf das Ergebnis", cmd != nil, u.m.fm.dialog)
				}
				u.finish(t, cmd)
				if u.m.fm.dialog != fmDialogNone || u.m.fm.copy.directPlan != nil || u.m.state != ViewFileManager {
					t.Errorf("Dialog %v, Plan übrig %v, Ansicht %v; erwartet sauber abgebrochen", u.m.fm.dialog, u.m.fm.copy.directPlan != nil, u.m.state)
				}
				if u.m.fm.message != u.m.tr(want) {
					t.Errorf("Meldung = %q, erwartet %q", u.m.fm.message, u.m.tr(want))
				}
				if dxHas(u.dstMem, "/srv/b/notiz.txt") || !dxHas(u.srcMem, "/home/a/notiz.txt") {
					t.Errorf("Ziel hat die Datei (%v) oder die Quelle verlor sie (%v)", dxHas(u.dstMem, "/srv/b/notiz.txt"), !dxHas(u.srcMem, "/home/a/notiz.txt"))
				}
				if n := u.agentCalls(); n != 0 {
					t.Errorf("Befehle mit Agent nach %s = %d, erwartet 0", key, n)
				}
				u.clean()
				dxWait(t, "eigene Verbindung geschlossen", func() bool { return u.own.closed.Load() })
			})
		}
	}
}

// TestDirectUISameAccountNoDialog prüft: Bei gleichem Konto läuft die
// Vorprüfung ohne Risikohinweis durch (kein Schlüssel verlässt den PC), das
// Kopieren startet sofort auf dem Server (Server-Befehl, kein Agent) und die
// Datei liegt am Ziel.
func TestDirectUISameAccountNoDialog(t *testing.T) {
	u := newDXUI(t, false)
	cmd := u.confirm(t, "notiz.txt", "f5")
	if u.m.fm.dialog != fmDialogDirectCheck {
		t.Fatalf("Dialog %v, erwartet Wartedialog", u.m.fm.dialog)
	}
	updated, follow := u.m.Update(cfExec(t, cmd))
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogCopying || follow == nil {
		t.Fatalf("Dialog %v; erwartet sofort Kopieren ohne Risikohinweis", u.m.fm.dialog)
	}
	u.finish(t, follow)
	calls := u.panel.rsyncCalls()
	if len(calls) != 1 || calls[0].command != directRsyncServerCommand || calls[0].agent != nil {
		t.Errorf("rsync-Aufrufe = %+v, erwartet einer mit dem Server-Befehl ohne Agent", calls)
	}
	if got, ok := u.srcMem.content("/home/a/ziel/notiz.txt"); !ok || got != "hallo" {
		t.Errorf("ziel/notiz.txt = %q (da: %v), erwartet hallo", got, ok)
	}
	if strings.Contains(u.m.fm.message, u.m.tr(txtFMDirectRiskTitle)) {
		t.Errorf("Meldung nennt den Risikohinweis: %q", u.m.fm.message)
	}
	u.clean()
}

// TestDirectUIFixedReasonSkipsWaitDialog prüft: Steht der Grund schon fest
// (Exec hing auf der Verbindung), gibt es weder Wartedialog noch Risikohinweis:
// das Kopieren startet sofort über lokal, mit genau einer Logzeile; die
// Meldung am Ende nennt den Grund.
func TestDirectUIFixedReasonSkipsWaitDialog(t *testing.T) {
	u := newDXUI(t, true)
	u.panel.execOff = true
	cmd := u.confirm(t, "notiz.txt", "f5")
	if u.m.fm.dialog != fmDialogCopying || cmd == nil {
		t.Fatalf("Dialog %v, Kommando %v; erwartet sofort Kopieren", u.m.fm.dialog, cmd != nil)
	}
	if u.m.fm.copy.directReason != directExecOff {
		t.Errorf("directReason = %v, erwartet directExecOff", u.m.fm.copy.directReason)
	}
	u.finish(t, cmd)
	if n := strings.Count(u.logText(), directReasonLog(directExecOff)); n != 1 {
		t.Errorf("Logzeile %q kommt %d-mal vor, erwartet 1", directReasonLog(directExecOff), n)
	}
	if key, ok := directReasonText(directExecOff); ok && !strings.Contains(u.m.fm.message, u.m.tr(key)) {
		t.Errorf("Meldung %q ohne den Grund %q", u.m.fm.message, u.m.tr(key))
	}
	if got, _ := u.dstMem.content("/srv/b/notiz.txt"); got != "hallo" {
		t.Errorf("notiz.txt am Ziel = %q, erwartet über lokal kopiert", got)
	}
}

// TestDirectUIPrecheckFailureShowsReason prüft: Scheitert die Vorprüfung (hier
// KILL wirkt nicht), startet das Kopieren über lokal; schon der
// Fortschrittsdialog nennt den Weg „über lokal“ samt Grund, und die Meldung
// danach ebenfalls. Es gibt keinen Risikohinweis.
func TestDirectUIPrecheckFailureShowsReason(t *testing.T) {
	u := newDXUI(t, true)
	u.own.killBad, u.own.killWhy = true, "bleibt am Leben"
	cmd := u.confirm(t, "notiz.txt", "f5")
	updated, follow := u.m.Update(cfExec(t, cmd))
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogCopying || follow == nil {
		t.Fatalf("Dialog %v; erwartet sofort Kopieren über lokal", u.m.fm.dialog)
	}
	if u.m.fm.copy.directReason != directKillUnsafe {
		t.Errorf("directReason = %v, erwartet directKillUnsafe", u.m.fm.copy.directReason)
	}
	u.m.fm.copy.copyProgress = copyProgress{route: copyRouteLocal, totalFiles: 1, totalBytes: 5}
	key, _ := directReasonText(directKillUnsafe)
	_, lines, _ := u.m.fmDialogLines(60)
	flat := strings.Join(lines, " ")
	for _, want := range []string{"über lokal", u.m.tr(key)} {
		if !strings.Contains(flat, want) {
			t.Errorf("Fortschritt ohne %q:\n%s", want, flat)
		}
	}
	assertScreenSize(t, u.m)
	u.finish(t, follow)
	if !strings.Contains(u.m.fm.message, u.m.tr(key)) {
		t.Errorf("Meldung %q ohne Grund %q", u.m.fm.message, u.m.tr(key))
	}
	u.clean()
}

// TestDirectUIStaleResultDiscardsPlan prüft veraltete Ergebnisse der
// Vorprüfung: Eine andere Nummer, eine fremde Sitzung oder ein Dialog, der
// nicht mehr wartet, ändern nichts am Modell und räumen den Plan auf
// (Auftragsordner gelöscht, eigene Verbindung zu).
func TestDirectUIStaleResultDiscardsPlan(t *testing.T) {
	cases := []struct {
		name  string
		build func(u *dxUI, plan *directPlan) fmDirectCheckedMsg
		setup func(u *dxUI)
	}{
		{"alte Nummer", func(u *dxUI, plan *directPlan) fmDirectCheckedMsg {
			return fmDirectCheckedMsg{session: u.m.fm.session, check: u.m.fm.copy.directCheck - 1, plan: plan, reason: directOK}
		}, nil},
		{"neuere Nummer", func(u *dxUI, plan *directPlan) fmDirectCheckedMsg {
			return fmDirectCheckedMsg{session: u.m.fm.session, check: u.m.fm.copy.directCheck + 1, plan: plan, reason: directOK}
		}, nil},
		{"fremde Sitzung", func(u *dxUI, plan *directPlan) fmDirectCheckedMsg {
			return fmDirectCheckedMsg{session: u.m.fm.session + 7, check: u.m.fm.copy.directCheck, plan: plan, reason: directOK}
		}, nil},
		{"Dialog wartet nicht mehr", func(u *dxUI, plan *directPlan) fmDirectCheckedMsg {
			return fmDirectCheckedMsg{session: u.m.fm.session, check: u.m.fm.copy.directCheck, plan: plan, reason: directOK}
		}, func(u *dxUI) { u.m.fm.dialog = fmDialogNone }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := newDXUI(t, true)
			_ = u.confirm(t, "notiz.txt", "f5")
			if tc.setup != nil {
				tc.setup(u)
			}
			plan, reason := u.run(t.Context())
			if reason != directOK {
				t.Fatalf("Vorprüfung = %v", reason)
			}
			before := u.m.fm.dialog
			updated, cmd := u.m.Update(tc.build(u, plan))
			got := updated.(AppModel)
			if cmd != nil || got.fm.dialog != before || got.fm.copy.directPlan != nil {
				t.Errorf("Dialog %v->%v, Kommando %v, Plan %v; erwartet unverändert", before, got.fm.dialog, cmd != nil, got.fm.copy.directPlan != nil)
			}
			u.clean()
			dxWait(t, "eigene Verbindung geschlossen", func() bool { return u.own.closed.Load() })
			if n := len(u.own.rsyncCalls()); n != 0 {
				t.Errorf("rsync lief aus einem veralteten Ergebnis")
			}
		})
	}
}

// TestDirectUIEscInWaitDialog prüft Esc und q im Wartedialog: Der ganze
// Vorgang ist abgebrochen (Meldung, kein Dialog), die Frist der Vorprüfung ist
// beendet; ein spätes Ergebnis (auch ein bestandener Plan) wird verworfen und
// aufgeräumt, ohne dass etwas startet. Build 95: Der wartende Vorgang meldet
// sich mit „abgebrochen“; die Taste führt in den Wartezustand auf dieses
// Ergebnis, finish treibt es zu Ende.
func TestDirectUIEscInWaitDialog(t *testing.T) {
	for _, key := range []string{"esc", "q"} {
		t.Run(key, func(t *testing.T) {
			u := newDXUI(t, true)
			cmd := u.confirm(t, "notiz.txt", "f5")
			if u.m.fm.dialog != fmDialogDirectCheck || u.m.fm.copy.directCancel == nil {
				t.Fatalf("Dialog %v, erwartet Wartedialog mit Abbruchfunktion", u.m.fm.dialog)
			}
			check := u.m.fm.copy.directCheck
			follow := u.key(key)
			if follow == nil {
				t.Fatalf("Abbruch ohne Warten auf das Ergebnis")
			}
			u.finish(t, follow)
			if u.m.fm.dialog != fmDialogNone || u.m.fm.copy.directCancel != nil || u.m.fm.message != u.m.tr(txtFMCopyCancelled) {
				t.Errorf("Dialog %v, Abbruchfunktion %v, Meldung %q; erwartet sauber abgebrochen", u.m.fm.dialog, u.m.fm.copy.directCancel != nil, u.m.fm.message)
			}
			// Die Vorprüfung hat den abgebrochenen Kontext: kein Plan
			msg, ok := cfExec(t, cmd).(fmDirectCheckedMsg)
			if !ok || msg.plan != nil || msg.reason != directAborted {
				t.Errorf("spätes Ergebnis = %+v, erwartet directAborted ohne Plan", msg)
			}
			updated, _ := u.m.Update(msg)
			u.m = updated.(AppModel)
			// Ein später, bestandener Plan wird verworfen
			plan, reason := u.run(t.Context())
			if reason != directOK {
				t.Fatalf("Vorprüfung = %v", reason)
			}
			updated, follow = u.m.Update(fmDirectCheckedMsg{session: u.m.fm.session, check: check, plan: plan, reason: directOK})
			u.m = updated.(AppModel)
			if follow != nil || u.m.fm.dialog != fmDialogNone {
				t.Errorf("spätes Ergebnis startete etwas: Dialog %v, Kommando %v", u.m.fm.dialog, follow != nil)
			}
			u.clean()
			if n := len(u.own.rsyncCalls()); n != 0 || dxHas(u.dstMem, "/srv/b/notiz.txt") {
				t.Errorf("nach Esc lief etwas: rsync %d, Ziel %v", n, dxHas(u.dstMem, "/srv/b/notiz.txt"))
			}
		})
	}
}

// TestDirectUICloseFileManagerDiscards prüft das Schließen des Datei-Managers
// (F10 bzw. q auf der Liste führt zu closeFileManager) im Risikohinweis und im
// Wartedialog: Der unbestätigte Plan wird aufgeräumt (Auftragsordner weg,
// eigene Verbindung zu), eine laufende Vorprüfung bekommt ihren Abbruch.
func TestDirectUICloseFileManagerDiscards(t *testing.T) {
	u := newDXUI(t, true)
	u.toRisk(t, "notiz.txt", "f5")
	plan := u.m.fm.copy.directPlan
	u.m = u.m.closeFileManager()
	if u.m.state != ViewList {
		t.Errorf("Ansicht = %v, erwartet ViewList", u.m.state)
	}
	u.clean()
	dxWait(t, "eigene Verbindung geschlossen", func() bool { return u.own.closed.Load() })
	if dxHas(u.srcMem, plan.jobDir) {
		t.Errorf("Auftragsordner %s existiert noch", plan.jobDir)
	}

	// Wartedialog: die laufende Vorprüfung wird abgebrochen
	v := newDXUI(t, true)
	cmd := v.confirm(t, "notiz.txt", "f5")
	cancelled := make(chan struct{})
	inner := v.m.fm.copy.directCancel
	v.m.fm.copy.directCancel = func() { inner(); close(cancelled) }
	v.m = v.m.closeFileManager()
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Error("closeFileManager brach die laufende Vorprüfung nicht ab")
	}
	// Das späte Ergebnis (nach dem Schließen, neue Sitzung) räumt sich selbst auf
	msg := cfExec(t, cmd).(fmDirectCheckedMsg)
	updated, _ := v.m.Update(msg)
	v.m = updated.(AppModel)
	v.clean()
}

// TestDirectUINamesAreSanitized prüft: Namen und Benutzer von Servern sind
// Nutzerdaten und kommen nie ungeprüft auf den Bildschirm. Steuerzeichen,
// Escape-Folgen und Umschalter der Schreibrichtung verschwinden im
// Risikohinweis und im Wartedialog; ein „%“ im Namen bleibt Text (kein
// Formatfehler).
func TestDirectUINamesAreSanitized(t *testing.T) {
	u := newDXUI(t, true)
	bad := "Evil\x1b[31m\x07" + dxRunes(0x202e) + dxRunes(0x200b) + "\r\nName%s%d"
	u.m.fm.panels[0].conn.Name = bad
	u.m.fm.panels[1].conn.Name = "Ziel" + dxRunes(0x202e) + "\x1b]0;x\x07"
	u.toRisk(t, "notiz.txt", "f5")
	text := u.m.View()
	plain := stripANSI(text)
	for _, r := range []rune{0x07, 0x202e, 0x200b, '\r'} {
		if strings.ContainsRune(plain, r) {
			t.Errorf("Bildschirm enthält U+%04X", r)
		}
	}
	if strings.Contains(plain, "\x1b") {
		t.Errorf("Bildschirm enthält ESC nach dem Entfernen der Farben: %q", plain)
	}
	if strings.Contains(plain, "%!") {
		t.Errorf("Formatfehler durch „%%“ im Namen:\n%s", plain)
	}
	if !strings.Contains(plain, "Name%s%d") {
		t.Errorf("der Namensrest fehlt:\n%s", plain)
	}
	assertScreenSize(t, u.m)
	// fmConnLabel einzeln
	for _, name := range []string{"", "  ", bad, "a\nb", dxRunes(0x6f22, 0x5b57)} {
		label := fmConnLabel(Connection{Name: name, Host: "h\x00ost"})
		if strings.ContainsAny(label, "\x00\x1b\x07\r\n") || strings.ContainsRune(label, 0x202e) {
			t.Errorf("fmConnLabel(%q) = %q enthält Steuerzeichen", name, label)
		}
	}
}

// TestDirectUIScreenSizes prüft Wartedialog und Risikohinweis in allen
// Farbmodi und Größen (auch 80x24 und winzig) mit langen und breiten Namen
// (CJK): jede Ansicht füllt genau Höhe mal Breite.
func TestDirectUIScreenSizes(t *testing.T) {
	withColorProfile(t)
	u := newDXUI(t, true)
	u.m.fm.panels[0].conn.Name = strings.Repeat("Quelle", 30)
	u.m.fm.panels[1].conn.Name = dxRunes(0x65e5, 0x672c, 0x8a9e, 0x30b5, 0x30fc, 0x30d0, 0x30fc)
	cmd := u.confirm(t, "notiz.txt", "f5")
	wait := u.m
	updated, _ := u.m.Update(cfExec(t, cmd))
	u.m = updated.(AppModel)
	risk := u.m
	if risk.fm.dialog != fmDialogDirectRisk {
		t.Fatalf("Dialog %v, erwartet Risikohinweis", risk.fm.dialog)
	}
	for name, m := range map[string]AppModel{"Wartedialog": wait, "Risikohinweis": risk} {
		for theme := range fmThemes {
			m.fm.theme = theme
			for _, size := range [][2]int{{100, 30}, {80, 24}, {60, 16}, {40, 12}, {20, 8}, {200, 60}} {
				m.termWidth, m.termHeight = size[0], size[1]
				t.Run(fmt.Sprintf("%s/%d/%dx%d", name, theme, size[0], size[1]), func(t *testing.T) {
					assertScreenSize(t, m)
				})
			}
		}
	}
	risk.fm.copy.directPlan.discard()
	u.clean()
}

// TestDirectUIAllLanguages prüft Wartedialog und Risikohinweis in allen 41
// Sprachen bei 80x24 und 40x12: genau Bildschirmgröße, kein Formatfehler,
// kein Rohschlüssel; die Tastenhilfe nennt j/y, n und q/Esc.
func TestDirectUIAllLanguages(t *testing.T) {
	u := newDXUI(t, true)
	cmd := u.confirm(t, "notiz.txt", "f5")
	wait := u.m
	updated, _ := u.m.Update(cfExec(t, cmd))
	risk := updated.(AppModel)
	for _, opt := range AvailableLanguages {
		for name, base := range map[string]AppModel{"Warten": wait, "Risiko": risk} {
			m := base
			m.language, m.lang = opt.Code, GetTranslations(opt.Code)
			for _, size := range [][2]int{{80, 24}, {40, 12}} {
				m.termWidth, m.termHeight = size[0], size[1]
				assertScreenSize(t, m)
				text := stripANSI(m.View())
				if strings.Contains(text, "%!") || strings.Contains(text, "fm_direct_") {
					t.Errorf("%s %s %dx%d: Formatfehler oder Rohschlüssel:\n%s", opt.Code, name, size[0], size[1], text)
				}
			}
		}
		help := risk.tr(txtFMDirectRiskHelp)
		m := risk
		m.language, m.lang = opt.Code, GetTranslations(opt.Code)
		help = m.tr(txtFMDirectRiskHelp)
		for _, k := range []string{"j", "n", "q/Esc"} {
			if !strings.Contains(help, k) {
				t.Errorf("%s: Tastenhilfe %q ohne %q", opt.Code, help, k)
			}
		}
	}
	risk.fm.copy.directPlan.discard()
	u.clean()
}

// TestDirectUIRouteTexts prüft die Weg-Anzeige im Fortschritt in Deutsch und
// Englisch: „über remote“ bzw. „via remote“ beim Direktweg, „über lokal“ bzw.
// „via local“ sonst, bei gleichem Konto ebenfalls „über remote“-Text des
// Servers; ohne Weg (Lokal -> Lokal) steht keine Wegzeile da.
func TestDirectUIRouteTexts(t *testing.T) {
	u := newDXUI(t, true)
	u.m.termWidth, u.m.termHeight = 120, 40
	u.m.fm.dialog = fmDialogCopying
	cases := []struct {
		lang   Language
		route  copyRoute
		wanted []string
		absent []string
	}{
		{LangDeutsch, copyRouteRemote, []string{"über remote"}, []string{"über lokal"}},
		{LangDeutsch, copyRouteLocal, []string{"über lokal"}, []string{"über remote"}},
		{LangDeutsch, copyRouteServer, []string{"über remote"}, []string{"über lokal"}},
		{LangEnglish, copyRouteRemote, []string{"via remote"}, []string{"via local"}},
		{LangEnglish, copyRouteLocal, []string{"via local"}, []string{"via remote"}},
		{LangEnglish, copyRouteServer, []string{"via remote"}, []string{"via local"}},
		{LangDeutsch, copyRouteNone, nil, []string{"über remote", "über lokal"}},
		{LangEnglish, copyRouteNone, nil, []string{"via remote", "via local"}},
	}
	for _, tc := range cases {
		m := u.m
		m.language, m.lang = tc.lang, GetTranslations(tc.lang)
		m.fm.copy.copyProgress = copyProgress{route: tc.route, totalFiles: 3, totalBytes: 30, doneFiles: 1, doneBytes: 10}
		text := stripANSI(m.View())
		for _, want := range tc.wanted {
			if !strings.Contains(text, want) {
				t.Errorf("%s route %v: Anzeige ohne %q:\n%s", tc.lang, tc.route, want, text)
			}
		}
		for _, no := range tc.absent {
			if strings.Contains(text, no) {
				t.Errorf("%s route %v: Anzeige enthält %q:\n%s", tc.lang, tc.route, no, text)
			}
		}
		assertScreenSize(t, m)
	}
}

// TestDirectUIRouteListingLine prüft die Zeile „Server erstellt die
// Dateiliste“: Sie steht nur, solange rsync noch nichts ausgegeben hat und
// kein Pfad bekannt ist.
func TestDirectUIRouteListingLine(t *testing.T) {
	u := newDXUI(t, true)
	u.m.termWidth, u.m.termHeight = 120, 40
	u.m.fm.dialog = fmDialogCopying
	listing := u.m.tr(txtFMCopyRouteListing)
	u.m.fm.copy.copyProgress = copyProgress{route: copyRouteRemote, listing: true, totalFiles: 3}
	if text := stripANSI(u.m.View()); !strings.Contains(text, listing) {
		t.Errorf("Anzeige ohne %q:\n%s", listing, text)
	}
	u.m.fm.copy.copyProgress = copyProgress{route: copyRouteRemote, listing: false, totalFiles: 3}
	if text := stripANSI(u.m.View()); strings.Contains(text, listing) {
		t.Errorf("Anzeige enthält %q ohne listing", listing)
	}
}

// TestDirectUIFinishCancelledKept prüft TF5.3: Wurde mit Esc abgebrochen,
// WÄHREND rsync lief (directInterrupted), hängt die Meldung „bereits
// übertragene Dateien bleiben am Ziel“ an - beim Kopieren und beim
// Verschieben. Ohne directInterrupted oder ohne Abbruch fehlt der Zusatz;
// beim Abbruch zählt die Meldung nichts (kein Anteil je Weg).
func TestDirectUIFinishCancelledKept(t *testing.T) {
	for _, lang := range []Language{LangDeutsch, LangEnglish} {
		for _, move := range []bool{false, true} {
			u := newDXUI(t, true)
			m := u.m
			m.language, m.lang = lang, GetTranslations(lang)
			m.fm.copy.move = move
			m.fm.copy.names = []string{"notiz.txt"}
			base := m.tr(txtFMCopyCancelled)
			if move {
				base = m.tr(txtFMMoveCancelled)
			}
			kept := " · " + m.tr(txtFMDirectCancelledKept)

			got, _ := m.fmFinishCopy(copyResult{cancelled: true, directInterrupted: true, directFiles: 3, files: 3})
			if msg := got.(AppModel).fm.message; msg != base+kept {
				t.Errorf("%s move=%v: Meldung %q, erwartet %q", lang, move, msg, base+kept)
			}
			got, _ = m.fmFinishCopy(copyResult{cancelled: true})
			if msg := got.(AppModel).fm.message; msg != base {
				t.Errorf("%s move=%v: Meldung %q, erwartet ohne Zusatz %q", lang, move, msg, base)
			}
			got, _ = m.fmFinishCopy(copyResult{directInterrupted: true, files: 1, bytes: 5})
			if msg := got.(AppModel).fm.message; strings.Contains(msg, m.tr(txtFMDirectCancelledKept)) {
				t.Errorf("%s move=%v: Zusatz ohne Abbruch: %q", lang, move, msg)
			}
		}
	}
}

// TestDirectUISummary prüft fmDirectSummary: Anteile je Weg nur bei direkt
// übertragenen Dateien, der Grund aus dem Ergebnis hat Vorrang vor dem der
// Vorprüfung, Gründe ohne Text (Nutzerwahl wird nie als „nicht möglich“
// verkauft, kein Grund) ergeben keinen Zusatz, ohne beides bleibt es leer.
func TestDirectUISummary(t *testing.T) {
	u := newDXUI(t, true)
	m := u.m
	split := func(direct, local int) string { return fmt.Sprintf(m.tr(txtFMCopyRouteSplit), direct, local) }
	why := func(r directReason) string {
		key, ok := directReasonText(r)
		if !ok {
			return ""
		}
		return fmt.Sprintf(m.tr(txtFMDirectFallback), m.tr(key))
	}
	// Reihenfolge der Gründe: alle mit Text müssen den Zusatz bekommen
	for r := directNoServer; r <= directBelowThreshold; r++ {
		m.fm.copy.directReason = r
		got := m.fmDirectSummary(copyResult{files: 2})
		if want := why(r); (want == "") != (got == "") || (want != "" && got != " · "+want) {
			t.Errorf("Grund %v: Zusatz %q, erwartet %q", r, got, want)
		}
	}
	m.fm.copy.directReason = directOK
	if got := m.fmDirectSummary(copyResult{files: 2}); got != "" {
		t.Errorf("ohne Direktweg und Grund: Zusatz %q, erwartet leer", got)
	}
	if got := m.fmDirectSummary(copyResult{files: 5, directFiles: 5}); got != " · "+split(5, 0) {
		t.Errorf("alles direkt: Zusatz %q, erwartet %q", got, " · "+split(5, 0))
	}
	if got := m.fmDirectSummary(copyResult{files: 5, directFiles: 3}); got != " · "+split(3, 2) {
		t.Errorf("teils direkt: Zusatz %q, erwartet %q", got, " · "+split(3, 2))
	}
	// Mehr direkt als insgesamt (fehlerhaftes Ergebnis): nie negativ
	if got := m.fmDirectSummary(copyResult{files: 1, directFiles: 4}); got != " · "+split(4, 0) {
		t.Errorf("directFiles > files: Zusatz %q, erwartet %q", got, " · "+split(4, 0))
	}
	// Laufzeitgrund hat Vorrang vor dem der Vorprüfung
	m.fm.copy.directReason = directKillUnsafe
	got := m.fmDirectSummary(copyResult{files: 2, directReason: directGuardFailed})
	if want := why(directGuardFailed); want != "" && !strings.Contains(got, want) {
		t.Errorf("Laufzeitgrund: Zusatz %q ohne %q", got, want)
	}
	if want := why(directKillUnsafe); want != "" && strings.Contains(got, want) {
		t.Errorf("Laufzeitgrund: Zusatz %q enthält noch den Grund der Vorprüfung", got)
	}
	got = m.fmDirectSummary(copyResult{files: 3, directFiles: 1, directReason: directGuardFailed})
	if !strings.HasPrefix(got, " · "+split(1, 2)) {
		t.Errorf("Teil und Grund: Zusatz %q, erwartet Anteile zuerst", got)
	}
}

// TestDirectUIReasonTextsAllLanguages prüft, dass jeder anzeigbare Grund in
// allen Sprachen einen echten Text hat (kein Rohschlüssel, keine leere
// Zeichenkette) und dass „Direktweg nicht möglich: %s“ genau ein %s enthält.
func TestDirectUIReasonTextsAllLanguages(t *testing.T) {
	u := newDXUI(t, true)
	for _, opt := range AvailableLanguages {
		m := u.m
		m.language, m.lang = opt.Code, GetTranslations(opt.Code)
		if f := m.tr(txtFMDirectFallback); strings.Count(f, "%s") != 1 || f == string(txtFMDirectFallback) {
			t.Errorf("%s: txtFMDirectFallback = %q, erwartet genau ein %%s", opt.Code, f)
		}
		if s := m.tr(txtFMCopyRouteSplit); strings.Count(s, "%d") != 2 {
			t.Errorf("%s: txtFMCopyRouteSplit = %q, erwartet zwei %%d", opt.Code, s)
		}
		for r := directNoServer; r <= directBelowThreshold; r++ {
			key, ok := directReasonText(r)
			if !ok {
				continue
			}
			if text := m.tr(key); text == "" || text == string(key) {
				t.Errorf("%s: Grund %v ohne Text (%q)", opt.Code, r, text)
			}
		}
		for _, key := range []textKey{txtFMCopyRouteLocal, txtFMCopyRouteRemote, txtFMCopyRouteServer, txtFMCopyRouteListing, txtFMDirectCancelledKept, txtFMDirectCheckTitle, txtFMDirectChecking, txtFMDirectRiskTitle} {
			if text := m.tr(key); text == "" || text == string(key) {
				t.Errorf("%s: %s ohne Text (%q)", opt.Code, key, text)
			}
		}
	}
}

// TestDirectUITargetPatternGoesLocal prüft: Enthält der Zielpfad des
// Zielfensters ein Musterzeichen (Sicherheitsfix 2026-12-08), gibt es keinen
// Risikohinweis; das Kopieren läuft sofort über lokal, die Datei kommt im
// Ordner mit dem Sonderzeichen an, und die Meldung nennt den Grund.
func TestDirectUITargetPatternGoesLocal(t *testing.T) {
	u := newDXUI(t, true)
	u.dstMem.addDir("/srv/b[1]", 0o755)
	u.m.fm.panels[1].path = "/srv/b[1]"
	cmd := u.confirm(t, "notiz.txt", "f5")
	updated, follow := u.m.Update(cfExec(t, cmd))
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogCopying || follow == nil {
		t.Fatalf("Dialog %v; erwartet sofort Kopieren über lokal", u.m.fm.dialog)
	}
	if u.m.fm.copy.directReason != directTargetPattern {
		t.Errorf("directReason = %v, erwartet directTargetPattern", u.m.fm.copy.directReason)
	}
	u.finish(t, follow)
	if got, ok := u.dstMem.content("/srv/b[1]/notiz.txt"); !ok || got != "hallo" {
		t.Errorf("notiz.txt = %q (da: %v), erwartet über lokal kopiert", got, ok)
	}
	key, _ := directReasonText(directTargetPattern)
	if !strings.Contains(u.m.fm.message, u.m.tr(key)) {
		t.Errorf("Meldung %q ohne Grund %q", u.m.fm.message, u.m.tr(key))
	}
	if n := len(u.own.rsyncCalls()) + len(u.own.callsOf(directReachCommand)); n != 0 {
		t.Errorf("Server 1 führte rsync/Probe aus (%d)", n)
	}
	u.clean()
}

// TestDirectUIRiskTextThreePlaceholders prüft den Risikotext nach dem
// Sicherheitsfix: In allen 41 Sprachen genau drei %s (Quelle, Benutzer,
// Ziel) und kein anderes Formatzeichen; ein anderer Aufbau (zwei Platzhalter
// oder ein %d) würde einen Formatfehler „%!“ auf den Bildschirm bringen. DE
// und EN nennen den dauerhaften Zugang. Auf dem Bildschirm stehen die drei
// bereinigten Namen in dieser Reihenfolge; ein „%“ im Namen bleibt Text.
func TestDirectUIRiskTextThreePlaceholders(t *testing.T) {
	for _, opt := range AvailableLanguages {
		text := extraText(opt.Code, txtFMDirectRiskText)
		if n := strings.Count(text, "%s"); n != 3 {
			t.Errorf("%s: %d × %%s im Risikotext, erwartet 3", opt.Code, n)
		}
		if rest := strings.ReplaceAll(text, "%s", ""); strings.Contains(rest, "%") {
			t.Errorf("%s: weiteres Formatzeichen im Risikotext: %q", opt.Code, text)
		}
	}
	u := newDXUI(t, true)
	u.m.fm.panels[0].conn.Name = "Quel%dle\x1b[31m"
	u.m.fm.panels[1].conn.Name = "Ziel%s\x07"
	u.toRisk(t, "notiz.txt", "f5")
	for code, want := range map[Language]string{"de": "dauerhaften Zugang", "en": "permanent access"} {
		m := u.m
		m.language = code
		_, lines, _ := m.fmDirectDialogLines(1000)
		joined := strings.Join(lines, "\n")
		if !strings.Contains(joined, want) {
			t.Errorf("%s: Risikohinweis ohne %q:\n%s", code, want, joined)
		}
		if strings.Contains(joined, "%!") || strings.ContainsAny(joined, "\x1b\x07") {
			t.Errorf("%s: Formatfehler oder Steuerzeichen:\n%q", code, joined)
		}
		// Reihenfolge: Quelle, Benutzer, Ziel im Fließtext (nach der Zeile "Ziel")
		body := lines[len(lines)-1]
		iSrc, iUser, iDst := strings.Index(body, "Quel%dle"), strings.Index(body, "bob"), strings.Index(body, "Ziel%s")
		if iSrc < 0 || iUser < 0 || iDst < 0 || !(iSrc < iUser && iUser < iDst) {
			t.Errorf("%s: Namen im Fließtext nicht in der Reihenfolge Quelle, Benutzer, Ziel: %q", code, body)
		}
	}
	assertScreenSize(t, u.m)
	small := u.m
	small.termWidth, small.termHeight = 40, 12
	assertScreenSize(t, small)
	u.m.fm.copy.directPlan.discard()
	u.clean()
}
