// Paket main - Tests: KILL-Prüfung, Gesamtfrist und abgeschalteter find-Schnellweg
// bei den Massenbefehlen (Build 92)
//
// Vor dem ersten rm einer Verbindung prüft probeBulkKill, ob Signal KILL einen
// Befehl auf genau diesem Weg beendet (bulkKillProbeCommand). Nur ein Ende mit
// exit-signal "KILL" gibt rm frei (bulkKillVerdict); mkdir wartet nur auf die
// Versionsprüfung und braucht die KILL-Prüfung nicht. Beide Schritte teilen sich
// EINE Frist (bulkProbeTimeout). Ist der find-Schnellweg der Verbindung
// abgeschaltet (fastScanDisabled), wird gar nicht geprüft.
//
// Der Testserver (filemanager_sftpfs_test.go) spielt die KILL-Prüfung in sechs
// Modi: (a) exit-signal KILL, (b) Signal ignoriert, (c) sofort Exit 0, (c2) Exit 0
// erst nach dem Signal, (d) exit-signal TERM, (e) Exit-Code 137. Dazu ein
// Quelltexttest, der die festen Zahlen und Befehlstexte festhält.
//
// @author Kurt Ingwer
// @date   2026-12-08 22:40
package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestSFTPFSBulkKillProbeModes - Nur ein Ende der KILL-Prüfung mit exit-signal
// "KILL" gibt rm frei; jedes andere Ende sperrt rm, und mkdir bleibt in ALLEN
// Modi frei. Angriffs- und Fehlerfälle: Der Server ignoriert das Signal (Esc
// ließe rm weiterlaufen), endet sofort oder erst nach dem Signal mit Exit 0
// (ForceCommand lehnt Signale ab), endet mit TERM oder mit der Zahl 137 statt
// mit Signal KILL. Ganzer Weg: Beim Löschen schickt der Server nur im Modus (a)
// einen rm (Vorab-Lauf und echter Lauf), sonst nichts, und der Baum ist in jedem
// Modus weg; beim Kopieren legt in jedem Modus EIN mkdir-Befehl die
// Verzeichnisse an. Die KILL-Prüfung läuft je Verbindung genau einmal (je
// Verbindung nur EINE Prüfung; bei ignoriertem Signal mit zwei Versuchen,
// Fix 2026-12-08), und das Protokoll nennt den Grund genau einmal.
func TestSFTPFSBulkKillProbeModes(t *testing.T) {
	cases := []struct {
		name    string
		mode    sftpKillMode
		wantRm  bool
		wantLog []string
	}{
		{"(a) exit-signal KILL", sftpKillSignal, true, []string{"KILL-Prüfung bestanden"}},
		{"(b) Signal ignoriert", sftpKillIgnore, false, []string{"Signal KILL ohne Wirkung"}},
		// Der Server beendet den Befehl vor dem Signal: Entweder scheitert das
		// Senden, oder das Ende ist normal - rm bleibt in beiden Fällen gesperrt
		{"(c) sofort Exit 0", sftpKillExitNow, false, []string{"Signal nicht gesendet", "endete normal trotz KILL"}},
		{"(c2) Exit 0 nach dem Signal", sftpKillExitOnSignal, false, []string{"endete normal trotz KILL"}},
		{"(d) exit-signal TERM", sftpKillTerm, false, []string{"Signal TERM statt KILL"}},
		{"(e) Exit-Code 137 statt Signal", sftpKillExitCode, false, []string{"Exit-Code 137 statt Signal KILL"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBulkServer(t)
			// Der Server ignoriert das Signal: nicht 2 s warten
			bulkKillProbeWait = 300 * time.Millisecond
			b.srv.killMode.Store(int32(c.mode))
			ctx := context.Background()
			// mkdir wartet nur auf die Versionsprüfung und ist in jedem Modus frei
			if ok, _, err := b.fsys.bulkAvailable(ctx, bulkMakeDirs); !ok || err != nil {
				t.Errorf("mkdir frei = %v, %v - erwartet true (unabhängig von der KILL-Prüfung)", ok, err)
			}
			ok, note, err := b.fsys.bulkAvailable(ctx, bulkRemoveTree)
			if err != nil || ok != c.wantRm {
				t.Errorf("rm frei = %v, %v - erwartet %v", ok, err, c.wantRm)
			}
			found := false
			for _, want := range c.wantLog {
				found = found || strings.Contains(note, want)
			}
			if !found {
				t.Errorf("Zeile der KILL-Prüfung %q enthält keinen von %q", note, c.wantLog)
			}
			if c.wantRm == strings.Contains(note, "Löschen per rm aus") {
				t.Errorf("Zeile %q passt nicht zum Ergebnis (rm frei: %v)", note, c.wantRm)
			}
			// Ganzer Weg: Löschen (ein Baum) und Kopieren (zehn Verzeichnisse)
			bulkWrite(t, filepath.Join(b.win, "weg", "unten", "x.txt"), "x")
			res, lg := b.deleteNames(t, ctx, "weg")
			if len(res.failures) != 0 || bulkExists(filepath.Join(b.win, "weg")) {
				t.Errorf("Löschen: Fehler %s, Baum da: %v", failureErrors(res.failures), bulkExists(filepath.Join(b.win, "weg")))
			}
			wantRuns := 0
			if c.wantRm {
				wantRuns = 2
			}
			if got := len(b.srv.bulkRunsOf(bulkRemoveCommand)); got != wantRuns {
				t.Errorf("rm-Aufrufe = %d, erwartet %d", got, wantRuns)
			}
			if c.wantRm != (res.bulk == 1) {
				t.Errorf("bulk = %d bei rm frei = %v", res.bulk, c.wantRm)
			}
			// Die Zeile der KILL-Prüfung kam schon mit dem direkten Aufruf oben
			// (einmal je Verbindung): Sie steht nicht noch einmal im Protokoll
			if logLines(lg, "KILL") != 0 {
				t.Errorf("KILL-Zeile wiederholt: %q", lg.text())
			}
			cp, _, rels := b.copyTree(t, 10, filepath.Join(b.win, "ziel"))
			if len(cp.failures) != 0 {
				t.Fatalf("Kopieren: %s", failureErrors(cp.failures))
			}
			if got := len(b.srv.bulkRunsOf(bulkMkdirCommand)); got != 1 {
				t.Errorf("mkdir-Aufrufe = %d, erwartet 1 (in jedem Modus)", got)
			}
			assertRealTree(t, c.name, filepath.Join(b.win, "ziel", "baum"), rels)
			// Fix 2026-12-08: Ein Server, der das Signal ohne Wirkung lässt, bekommt
			// einen zweiten Versuch (bulkKillProbeAttempts); jede eindeutige Antwort
			// (alle anderen Modi) wird nicht wiederholt
			wantKill := int32(1)
			if c.mode == sftpKillIgnore {
				wantKill = 2
			}
			if n := b.srv.killProbeCount.Load(); n != wantKill {
				t.Errorf("%d KILL-Prüfungen, erwartet %d", n, wantKill)
			}
			if n := b.srv.probeCount.Load(); n != 1 {
				t.Errorf("%d Prüfungen, erwartet 1", n)
			}
		})
	}
}

// TestSFTPFSBulkKillProbeLogOncePerConnection - Das Protokoll des Löschens nennt
// die KILL-Prüfung genau einmal, auch wenn sie scheitert, und beim ersten Löschen
// (nicht schon beim Kopieren, das rm gar nicht fragt): Der Hinweis zur Prüfung
// kommt vom ersten Aufruf, der rm braucht. Gegenstück zum direkten Aufruf oben.
func TestSFTPFSBulkKillProbeLogOncePerConnection(t *testing.T) {
	b := newBulkServer(t)
	bulkKillProbeWait = 200 * time.Millisecond
	b.srv.killMode.Store(int32(sftpKillIgnore))
	bulkWrite(t, filepath.Join(b.win, "eins", "x.txt"), "1")
	bulkWrite(t, filepath.Join(b.win, "zwei", "y.txt"), "2")
	// Kopieren zuerst: fragt nur mkdir, die KILL-Zeile erscheint noch nicht
	_, lgCopy, _ := b.copyTree(t, 10, filepath.Join(b.win, "ziel"))
	if logLines(lgCopy, "Löschen per rm aus") != 0 {
		t.Errorf("KILL-Zeile schon beim Kopieren: %q", lgCopy.text())
	}
	_, lg1 := b.deleteNames(t, context.Background(), "eins")
	_, lg2 := b.deleteNames(t, context.Background(), "zwei")
	if logLines(lg1, "Löschen per rm aus") != 1 || logLines(lg2, "Löschen per rm aus") != 0 {
		t.Errorf("KILL-Zeile nicht genau einmal: %q / %q", lg1.text(), lg2.text())
	}
	if n := len(b.srv.bulkRunsOf(bulkRemoveCommand)); n != 0 {
		t.Errorf("%d rm-Aufrufe trotz fehlgeschlagener KILL-Prüfung", n)
	}
	// Signal ignoriert: beide Versuche der KILL-Prüfung, aber nur EINE Logzeile
	if n := b.srv.killProbeCount.Load(); n != 2 {
		t.Errorf("%d KILL-Prüfungen, erwartet 2 (zwei Versuche bei ignoriertem Signal)", n)
	}
}

// TestSFTPFSBulkProbeSharesOneDeadline - Versionsprüfung und KILL-Prüfung teilen
// sich EINE Frist (bulkProbeTimeout). Die Versionsantwort kommt verzögert, danach
// ignoriert der Server das Signal und die KILL-Wartezeit wäre länger als der
// Rest der Frist: Die ganze Prüfung endet trotzdem nach höchstens bulkProbeTimeout
// (nicht erst nach Verzögerung plus KILL-Wartezeit). mkdir ist schon nach der
// Versionsprüfung frei, also lange vor dem Ende der KILL-Prüfung (bulk.done ist
// dann noch offen); rm bleibt gesperrt, das Protokoll nennt das Zeitlimit.
func TestSFTPFSBulkProbeSharesOneDeadline(t *testing.T) {
	b := newBulkServer(t)
	const delay = 600 * time.Millisecond
	bulkProbeTimeout = 1500 * time.Millisecond
	// Länger als die Frist: nur die gemeinsame Frist kann die Prüfung beenden
	bulkKillProbeWait = 10 * time.Second
	b.srv.probeDelay.Store(int64(delay))
	b.srv.killMode.Store(int32(sftpKillIgnore))
	ctx := context.Background()
	start := time.Now()
	ok, _, err := b.fsys.bulkAvailable(ctx, bulkMakeDirs)
	mkdirAfter := time.Since(start)
	if !ok || err != nil {
		t.Fatalf("mkdir frei = %v, %v", ok, err)
	}
	select {
	case <-b.fsys.bulk.done:
		t.Error("die ganze Prüfung war schon fertig, als mkdir frei wurde (mkdir wartete auf die KILL-Prüfung)")
	default:
	}
	if mkdirAfter < delay*8/10 || mkdirAfter > bulkProbeTimeout*8/10 {
		t.Errorf("mkdir nach %v frei, erwartet etwa die Verzögerung %v (deutlich vor der Frist %v)", mkdirAfter, delay, bulkProbeTimeout)
	}
	okRm, note, err := b.fsys.bulkAvailable(ctx, bulkRemoveTree)
	total := time.Since(start)
	if okRm || err != nil {
		t.Errorf("rm frei = %v, %v - erwartet false", okRm, err)
	}
	if total < bulkProbeTimeout*8/10 {
		t.Errorf("Prüfung nach %v fertig, erwartet erst am Ende der Frist %v (der Server ignoriert das Signal)", total, bulkProbeTimeout)
	}
	// Mit einer eigenen Frist für die KILL-Prüfung dauerte es Verzögerung + Frist
	// (2,1 s), mit der geteilten Frist nur die Frist (1,5 s) plus etwas Schlupf
	if total > bulkProbeTimeout+400*time.Millisecond {
		t.Errorf("Prüfung dauerte %v, erlaubt sind höchstens bulkProbeTimeout %v (Frist nicht geteilt?)", total, bulkProbeTimeout)
	}
	if !strings.Contains(note, "Zeitlimit der KILL-Prüfung") {
		t.Errorf("Zeile der KILL-Prüfung ohne Zeitlimit: %q", note)
	}
	// Nach dem Zeitlimit kehrt die Prüfung zurück, ohne auf ihre Hilfs-Goroutine
	// zu warten: Die liest bulkKillProbeWait und schließt ihren Kanal erst danach.
	// Damit das Zurücksetzen der Variable unter -race geordnet nach diesem Lesen
	// kommt, wartet der Test, bis der Server den geschlossenen Kanal sieht, und
	// tauscht danach noch eine SFTP-Anfrage über dieselbe Verbindung aus.
	if !sftpWaitUntil(5*time.Second, func() bool { return b.srv.killProbeEnded.Load() == 1 }) {
		t.Fatal("der Server sieht den Kanal der KILL-Prüfung nicht geschlossen")
	}
	if _, err := b.fsys.Lstat(filepath.ToSlash(b.win)); err != nil {
		t.Errorf("Verbindung nach der KILL-Prüfung unbrauchbar: %v", err)
	}
}

// TestSFTPFSBulkSkippedWhenFastScanDisabled - Ist der find-Schnellweg der
// Verbindung abgeschaltet (Exec hing dort schon), wird nicht geprüft: kein
// Exec-Kanal, keine Prüfung, keine KILL-Prüfung, kein rm, kein mkdir, und die
// Goroutine der Prüfung startet nie (bulk.done bleibt nil). Genau EINE Logzeile
// je Verbindung, egal wie oft und mit welchem Befehl gefragt wird; Löschen und
// Kopieren gehen vollständig über SFTP.
func TestSFTPFSBulkSkippedWhenFastScanDisabled(t *testing.T) {
	b := newBulkServer(t)
	b.fsys.disableFastScanForSession()
	opens := b.srv.sessionOpens.Load()
	bulkWrite(t, filepath.Join(b.win, "eins", "x.txt"), "1")
	bulkWrite(t, filepath.Join(b.win, "zwei", "y.txt"), "2")
	ctx := context.Background()
	// Direkt am sftpFS: die erste Antwort trägt die Zeile, jede weitere nicht
	ok, note, err := b.fsys.bulkAvailable(ctx, bulkRemoveTree)
	if ok || err != nil || !strings.Contains(note, "find-Schnellweg") {
		t.Errorf("erste Antwort: %v, %q, %v - erwartet false mit Zeile zum find-Schnellweg", ok, note, err)
	}
	for _, cmd := range []bulkCommand{bulkMakeDirs, bulkRemoveTree, bulkMakeDirs} {
		if ok, note, err := b.fsys.bulkAvailable(ctx, cmd); ok || note != "" || err != nil {
			t.Errorf("weitere Antwort für %d: %v, %q, %v - erwartet false ohne Zeile", cmd, ok, note, err)
		}
	}
	if b.fsys.bulk.done != nil || b.fsys.bulk.versionDone != nil {
		t.Error("die Prüfung wurde trotz abgeschaltetem Schnellweg gestartet")
	}
	// Ganzer Weg: Löschen und Kopieren, alles über SFTP, keine Zeile mehr
	res1, lg1 := b.deleteNames(t, ctx, "eins")
	res2, lg2 := b.deleteNames(t, ctx, "zwei")
	cp, lg3, rels := b.copyTree(t, 10, filepath.Join(b.win, "ziel"))
	if len(res1.failures) != 0 || len(res2.failures) != 0 || len(cp.failures) != 0 || res1.bulk != 0 || res2.bulk != 0 {
		t.Errorf("Fehler %s %s %s, bulk %d %d", failureErrors(res1.failures), failureErrors(res2.failures), failureErrors(cp.failures), res1.bulk, res2.bulk)
	}
	if bulkExists(filepath.Join(b.win, "eins")) || bulkExists(filepath.Join(b.win, "zwei")) {
		t.Error("nicht über SFTP gelöscht")
	}
	assertRealTree(t, "SFTP-Weg", filepath.Join(b.win, "ziel", "baum"), rels)
	if n := logLines(lg1, "find-Schnellweg") + logLines(lg2, "find-Schnellweg") + logLines(lg3, "find-Schnellweg"); n != 0 {
		t.Errorf("Zeile zum find-Schnellweg noch %d Mal im Protokoll (schon beim direkten Aufruf gemeldet)", n)
	}
	if b.srv.probeCount.Load() != 0 || b.srv.killProbeCount.Load() != 0 || len(b.srv.bulkRunsOf("")) != 0 {
		t.Errorf("Prüfungen %d, KILL-Prüfungen %d, Massenbefehle %d", b.srv.probeCount.Load(), b.srv.killProbeCount.Load(), len(b.srv.bulkRunsOf("")))
	}
	if n := b.srv.sessionOpens.Load(); n != opens {
		t.Errorf("%d Exec-Kanäle geöffnet (SFTP-Kanäle zählen nicht mit)", n-opens)
	}
}

// TestSFTPFSBulkFastScanDisabledLogsExactlyOnce - Über den ganzen Weg (ohne
// vorherigen direkten Aufruf) steht die Zeile zum abgeschalteten find-Schnellweg
// genau einmal im Protokoll des ersten Löschens, nicht im zweiten Löschen und
// nicht beim Kopieren.
func TestSFTPFSBulkFastScanDisabledLogsExactlyOnce(t *testing.T) {
	b := newBulkServer(t)
	b.fsys.disableFastScanForSession()
	bulkWrite(t, filepath.Join(b.win, "eins", "x.txt"), "1")
	bulkWrite(t, filepath.Join(b.win, "zwei", "y.txt"), "2")
	_, lg1 := b.deleteNames(t, context.Background(), "eins")
	_, lg2 := b.deleteNames(t, context.Background(), "zwei")
	_, lg3, _ := b.copyTree(t, 10, filepath.Join(b.win, "ziel"))
	if logLines(lg1, "find-Schnellweg") != 1 || logLines(lg2, "find-Schnellweg") != 0 || logLines(lg3, "find-Schnellweg") != 0 {
		t.Errorf("Zeile nicht genau einmal: %q / %q / %q", lg1.text(), lg2.text(), lg3.text())
	}
	if b.srv.probeCount.Load() != 0 {
		t.Errorf("%d Prüfungen trotz abgeschaltetem Schnellweg", b.srv.probeCount.Load())
	}
}

// TestBulkProbeConstantsInSource - Quelltexttest (Kommentare entfernt) und
// Laufzeitwerte halten die Zahlen und Befehlstexte der Prüfung fest:
//   - bulkProbeTimeout ist 5 s, bulkKillProbeWait 2 s und nie länger als die
//     Gesamtfrist;
//   - der KILL-Prüfbefehl ist ein fester, rohes Textliteral (kein Zusammensetzen
//     aus Daten) `sh -c 'exec sleep 30'`, und er schläft länger als die ganze
//     Prüfung dauern darf: Er endet nie von selbst innerhalb der Frist, ein Ende
//     zeigt also die Wirkung des Signals;
//   - probeBulk legt EINE Frist an und reicht sie an beide Schritte weiter, und
//     die Versionsprüfung ist beendet (versionDone), bevor die KILL-Prüfung
//     beginnt; mkdir wartet in bulkAvailable nur auf versionDone;
//   - rm ist nur frei, wenn die KILL-Prüfung bestanden ist (rmKill).
func TestBulkProbeConstantsInSource(t *testing.T) {
	if bulkProbeTimeout != 5*time.Second {
		t.Errorf("bulkProbeTimeout = %v, erwartet 5s", bulkProbeTimeout)
	}
	if bulkKillProbeWait != 2*time.Second {
		t.Errorf("bulkKillProbeWait = %v, erwartet 2s", bulkKillProbeWait)
	}
	if bulkKillProbeWait > bulkProbeTimeout {
		t.Errorf("bulkKillProbeWait %v ist länger als die Gesamtfrist %v", bulkKillProbeWait, bulkProbeTimeout)
	}
	if bulkKillProbeCommand != "sh -c 'exec sleep 30'" {
		t.Errorf("bulkKillProbeCommand = %q", bulkKillProbeCommand)
	}
	m := regexp.MustCompile(`sleep (\d+)'`).FindStringSubmatch(bulkKillProbeCommand)
	if m == nil {
		t.Fatalf("keine Schlafdauer im KILL-Prüfbefehl %q", bulkKillProbeCommand)
	}
	if secs, _ := strconv.Atoi(m[1]); time.Duration(secs)*time.Second <= bulkProbeTimeout {
		t.Errorf("Prüfbefehl schläft %s s, nicht länger als die Frist %v", m[1], bulkProbeTimeout)
	}
	raw, err := os.ReadFile("filemanager_exec.go")
	if err != nil {
		t.Fatal(err)
	}
	src := stripGoComments(string(raw))
	for _, want := range []string{
		"bulkProbeTimeout = 5 * time.Second",
		"bulkKillProbeWait = 2 * time.Second",
		"bulkKillProbeCommand = `sh -c 'exec sleep 30'`",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Quelltext ohne %q", want)
		}
	}
	// Der Prüfbefehl ist ein einzelnes rohes Literal, nie zusammengesetzt
	if !regexp.MustCompile("(?m)^\\s*bulkKillProbeCommand = `[^`]*`\\s*$").MatchString(src) {
		t.Error("bulkKillProbeCommand ist kein einzelnes rohes Textliteral")
	}
	probe, ok := funcBodyByLine(src, "func (s *sftpFS) probeBulk() {")
	if !ok {
		t.Fatal("probeBulk nicht gefunden")
	}
	if n := strings.Count(probe, "context.WithTimeout("); n != 1 {
		t.Errorf("probeBulk legt %d Fristen an, erwartet genau 1 (gemeinsame Frist)", n)
	}
	iVersions, iDone, iKill := strings.Index(probe, "s.probeBulkVersions(ctx)"), strings.Index(probe, "close(s.bulk.versionDone)"), strings.Index(probe, "s.probeBulkKill(ctx)")
	if iVersions < 0 || iDone < 0 || iKill < 0 || !(iVersions < iDone && iDone < iKill) {
		t.Errorf("Reihenfolge in probeBulk: Versionen %d, versionDone %d, KILL-Prüfung %d - erwartet in dieser Reihenfolge, mit derselben Frist ctx", iVersions, iDone, iKill)
	}
	avail, ok := funcBodyByLine(src, "func (s *sftpFS) bulkAvailable(")
	if !ok {
		t.Fatal("bulkAvailable nicht gefunden")
	}
	if !regexp.MustCompile(`(?s)if cmd == bulkMakeDirs \{\s*wait = s\.bulk\.versionDone\s*\}`).MatchString(avail) {
		t.Error("mkdir wartet in bulkAvailable nicht nur auf versionDone")
	}
	if !strings.Contains(avail, "s.bulk.rm && s.bulk.rmKill && !s.bulk.rmOff.Load()") {
		t.Error("rm ist nicht an die bestandene KILL-Prüfung (rmKill) gebunden")
	}
	if !strings.Contains(avail, "s.fastScanDisabled()") {
		t.Error("bulkAvailable prüft fastScanDisabled nicht")
	}
	verdict, ok := funcBodyByLine(src, "func bulkKillVerdict(")
	if !ok || !strings.Contains(verdict, `exitErr.Signal() == "KILL"`) {
		t.Error("bulkKillVerdict gibt rm nicht nur bei Signal KILL frei")
	}
}
