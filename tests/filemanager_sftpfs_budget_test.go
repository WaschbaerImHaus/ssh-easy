// Paket main - Tests: find-Fehlversuche und Lebendprüfung gegen einen echten SSH-Server im Testprozess (Build 92)
//
// Ergänzt filemanager_fastscan_budget_test.go (Fakes) um den echten Weg:
// sftpFS.checkConnectionAlive sendet keepalive@openssh.com mit Antwort an den
// Testserver aus filemanager_sftpfs_test.go (Server auf 127.0.0.1:0).
//   - Antwortet der Server (auch mit Ablehnung: Reply(false) heißt "lebt"), zählt
//     ein hängender exec als Fehlversuch; das Neuverbinden (neuer Dial) lässt
//     find einmal neu versuchen, der nächste Fehlschlag schaltet für die
//     Sitzung ab.
//   - Eine blockierte Leitung (Server friert ein) und ein Server, der die
//     Anfrage nie beantwortet, gelten als Netzabriss und zählen nicht.
//   - Eine geschlossene oder verlorene Verbindung meldet einen Fehler (tot),
//     ohne Client "nicht prüfbar".
//
// @author Kurt Ingwer
// @date   2026-11-16 22:48
package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// budgetCopyProj kopiert "proj" vom sftpFS in ein frisches lokales Zielverzeichnis
// (wie sftpCopyProj) und schreibt das Protokoll in lg, damit auch Zeilen
// der Bewertung im Hintergrund abgewartet werden können.
func budgetCopyProj(t *testing.T, fsys *sftpFS, srcRoot string, lg *budgetLog) (copyResult, string) {
	t.Helper()
	dst, dstDir := newLocalTestFS(t)
	var logMu sync.Mutex
	req := copyRequest{
		src: fsys, dst: dst, srcDir: srcRoot, dstDir: filepath.ToSlash(dstDir), names: []string{"proj"},
		logf: func(format string, args ...interface{}) {
			logMu.Lock()
			defer logMu.Unlock()
			lg.add(fmt.Sprintf(format, args...))
		},
	}
	res, _ := runCopySync(t, context.Background(), req, noConflicts(t))
	return res, dstDir
}

// budgetRequireFind überspringt den Test ohne find mit -printf (z. B. BusyBox).
func budgetRequireFind(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("find"); err != nil {
		t.Skip("find nicht gefunden")
	}
	if out, err := exec.Command("find", ".", "-maxdepth", "0", "-printf", "%y").Output(); err != nil || string(out) != "d" {
		t.Skip("find ohne -printf")
	}
}

// TestSFTPFSBudgetHangingExecCountsRetriesAndStops - Fall 12: Der Server
// nimmt exec an und beantwortet es nie, antwortet aber auf den Keepalive
// (keepalive@openssh.com, Reply(false) = lebt). Erste Verbindung: Leerlauf, der
// Lauf geht per SFTP vollständig weiter, Zähler 1 ("Fehlversuch 1 von 2 ...
// Verbindung antwortet"), der Server sah die Lebendprüfung. Neu verbunden
// (neuer Dial, inheritFastScanOff): Die zweite Verbindung versucht find wieder
// (exec-Zähler am Server 2), der zweite Fehlschlag schaltet ab (Zähler 2, "bis
// Sitzungsende"); die dritte Verbindung öffnet keinen exec-Kanal mehr und kopiert
// vollständig per SFTP. Nie wird die lebende Verbindung getrennt.
func TestSFTPFSBudgetHangingExecCountsRetriesAndStops(t *testing.T) {
	budgetSetup(t)
	fastScanIdleTimeout = 250 * time.Millisecond
	fastScanAbortGrace = 150 * time.Millisecond
	srv := startSFTPTestServer(t)
	sftpHangTree(t, srv.root)
	srv.execMode.Store(int32(sftpExecNoReply))

	a, _ := dialSFTPFS(t, srv, 100*time.Millisecond, 10*time.Second)
	lg1 := &budgetLog{}
	res, dstDir := budgetCopyProj(t, a, srv.root, lg1)
	sftpAssertFullCopy(t, "erste Verbindung", res, srv.root, dstDir)
	if n := srv.execOpened.Load(); n != 1 {
		t.Fatalf("exec-Anfragen am Server: %d, erwartet 1 (find nicht versucht); Protokoll %q", n, lg1.text())
	}
	budget := a.scanFailureBudget()
	budgetNote(budget)
	budgetWaitCounts(t, budget, 1, 0)
	if !lg1.waitFor("Fehlversuch 1 von 2", 5*time.Second) || !lg1.has("Verbindung antwortet") || !lg1.has("nach dem Neuverbinden neuer Versuch") {
		t.Errorf("Protokoll der ersten Verbindung: %q", lg1.text())
	}
	if srv.opensshKeepalives.Load() < 1 {
		t.Error("der Server sah keine Lebendprüfung (keepalive@openssh.com)")
	}
	if !a.fastScanDisabled() {
		t.Error("erste Verbindung nicht abgeschaltet")
	}
	if a.connectionLost() {
		t.Error("lebende Verbindung getrennt")
	}

	// Neuverbinden: neuer Versuch mit find
	b, _ := dialSFTPFS(t, srv, 100*time.Millisecond, 10*time.Second)
	inheritFastScanOff(a, b)
	if b.fastScanDisabled() {
		t.Fatal("zweite Verbindung nach einem Fehlversuch abgeschaltet")
	}
	if b.scanFailureBudget() != budget {
		t.Error("zweite Verbindung trägt ein anderes Budget")
	}
	lg2 := &budgetLog{}
	res2, dstDir2 := budgetCopyProj(t, b, srv.root, lg2)
	sftpAssertFullCopy(t, "zweite Verbindung", res2, srv.root, dstDir2)
	if n := srv.execOpened.Load(); n != 2 {
		t.Fatalf("exec-Anfragen am Server: %d, erwartet 2 (find nicht neu versucht); Protokoll %q", n, lg2.text())
	}
	budgetWaitCounts(t, budget, 2, 0)
	if !lg2.waitFor("Fehlversuch 2 von 2", 5*time.Second) || !lg2.has("bis Sitzungsende") {
		t.Errorf("Protokoll der zweiten Verbindung: %q", lg2.text())
	}
	if !b.fastScanDisabled() {
		t.Error("zweite Verbindung nicht abgeschaltet")
	}

	// Noch ein Neuverbinden: aus, kein exec mehr
	c, _ := dialSFTPFS(t, srv, 100*time.Millisecond, 10*time.Second)
	inheritFastScanOff(b, c)
	if !c.fastScanDisabled() {
		t.Fatal("dritte Verbindung nach zwei Fehlversuchen nicht abgeschaltet")
	}
	lg3 := &budgetLog{}
	res3, dstDir3 := budgetCopyProj(t, c, srv.root, lg3)
	sftpAssertFullCopy(t, "dritte Verbindung", res3, srv.root, dstDir3)
	if n := srv.execOpened.Load(); n != 2 {
		t.Errorf("dritte Verbindung öffnete einen exec-Kanal (%d exec-Anfragen)", n)
	}
	if !lg3.has("Schnellweg für diese Verbindung abgeschaltet") {
		t.Errorf("Protokoll der dritten Verbindung: %q", lg3.text())
	}
	budgetWaitCounts(t, budget, 2, 0)
	for name, fsys := range map[string]*sftpFS{"erste": a, "zweite": b, "dritte": c} {
		if fsys.connectionLost() {
			t.Errorf("%s Verbindung getrennt", name)
		}
	}
}

// TestSFTPFSBudgetFrozenLineIsNetworkDrop - Fall 12, Variante: Eine blockierte
// Leitung (der Server friert nach dem exec ein: keine Antwort, kein Close)
// gilt als Netzabriss und zählt NICHT als Fehlversuch. Die Prüffrist liegt
// vor der Schonfrist, damit das Ergebnis vor dem eigenen Trennen feststeht. Danach
// verbindet ein neuer Dial neu: find wird wieder versucht und liefert diesmal
// (echtes find, Server gesund) vollständig, Weg find, Zähler unverändert 0/1.
// Gegenprobe: wantReply false bei SendRequest (dann "lebt" die Leitung sofort).
func TestSFTPFSBudgetFrozenLineIsNetworkDrop(t *testing.T) {
	budgetRequireFind(t)
	budgetSetup(t)
	fastScanIdleTimeout = 250 * time.Millisecond
	fastScanLiveTimeout = 400 * time.Millisecond
	fastScanAbortGrace = 1500 * time.Millisecond
	srv := startSFTPTestServer(t)
	sftpHangTree(t, srv.root)
	srv.execMode.Store(int32(sftpExecSilent))

	a, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
	lg1 := &budgetLog{}
	res, _ := budgetCopyProj(t, a, srv.root, lg1)
	// Der Server fror nach dem exec ein: das Trennen nach der Schonfrist beendet den Lauf
	if len(res.failures) == 0 {
		t.Errorf("kein Fehler trotz eingefrorener Leitung; Protokoll %q", lg1.text())
	}
	budget := a.scanFailureBudget()
	budgetNote(budget)
	budgetWaitCounts(t, budget, 0, 1)
	if !lg1.waitFor("Netzabriss 1 von 3", 5*time.Second) || !lg1.has("zählt nicht als Fehlversuch") {
		t.Errorf("Protokoll: %q", lg1.text())
	}
	if lg1.has("Fehlversuch 1 von") {
		t.Errorf("Protokoll meldet einen Fehlversuch: %q", lg1.text())
	}
	if !sftpWaitLost(a, 5*time.Second) {
		t.Error("die eingefrorene Verbindung wurde nie getrennt (Schonfrist nicht erreicht: Test prüft die Reihenfolge nicht)")
	}
	if !a.fastScanDisabled() {
		t.Error("aktuelle Verbindung nach dem Netzabriss nicht abgeschaltet")
	}
	budgetWaitCounts(t, budget, 0, 1)

	// Neu verbinden, Server wieder gesund: find wird neu versucht und klappt
	srv.execMode.Store(int32(sftpExecReal))
	b, _ := dialSFTPFS(t, srv, 100*time.Millisecond, 10*time.Second)
	inheritFastScanOff(a, b)
	if b.fastScanDisabled() {
		t.Fatal("neue Verbindung nach einem Netzabriss abgeschaltet")
	}
	lg2 := &budgetLog{}
	res2, dstDir2 := budgetCopyProj(t, b, srv.root, lg2)
	sftpAssertFullCopy(t, "neue Verbindung", res2, srv.root, dstDir2)
	if !lg2.has("Erfassen über find (") {
		t.Errorf("find nicht genutzt; Protokoll %q", lg2.text())
	}
	if b.fastScanDisabled() {
		t.Error("neue Verbindung ohne Anlass abgeschaltet")
	}
	budgetWaitCounts(t, budget, 0, 1)
}

// TestSFTPFSBudgetUnansweredKeepaliveIsNetworkDrop - Fall 12, Variante: Der
// Server nimmt exec an, beantwortet es nie UND beantwortet keepalive@openssh.com
// nie (aber die Verbindung ist offen, SFTP läuft): keine Antwort binnen
// fastScanLiveTimeout gilt als Netzabriss. Der Lauf geht per SFTP vollständig
// weiter, Zähler 0/1, der Server sah die Anfrage.
func TestSFTPFSBudgetUnansweredKeepaliveIsNetworkDrop(t *testing.T) {
	budgetSetup(t)
	fastScanIdleTimeout = 250 * time.Millisecond
	fastScanAbortGrace = 1500 * time.Millisecond
	fastScanLiveTimeout = 300 * time.Millisecond
	srv := startSFTPTestServer(t)
	sftpHangTree(t, srv.root)
	srv.execMode.Store(int32(sftpExecNoReply))
	srv.answerOpenSSH.Store(false)

	a, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
	lg := &budgetLog{}
	res, dstDir := budgetCopyProj(t, a, srv.root, lg)
	sftpAssertFullCopy(t, "Lauf", res, srv.root, dstDir)
	budgetNote(a.scanFailureBudget())
	budgetWaitCounts(t, a.scanFailureBudget(), 0, 1)
	if !lg.waitFor("Netzabriss 1 von 3", 5*time.Second) {
		t.Errorf("Protokoll: %q", lg.text())
	}
	if srv.opensshKeepalives.Load() < 1 {
		t.Error("der Server sah keine Lebendprüfung")
	}
	if !a.fastScanDisabled() {
		t.Error("Verbindung nicht abgeschaltet")
	}
}

// TestSFTPFSCheckConnectionAlive - sftpFS.checkConnectionAlive und startLiveProbe
// gegen den echten Server: Antwort (auch Ablehnung) = lebt, der Server zählt
// jede Anfrage; keine Antwort, eingefrorene Leitung = tot (Frist); geschlossener
// Client = Fehler (tot); nach AbortTreeList (verloren) errConnectionLost OHNE
// Anfrage; ohne SSH-Client und bei nil "nicht prüfbar".
func TestSFTPFSCheckConnectionAlive(t *testing.T) {
	budgetSetup(t)
	fastScanLiveTimeout = 200 * time.Millisecond
	probe := func(t *testing.T, fsys *sftpFS) liveVerdict {
		t.Helper()
		p := startLiveProbe(fsys)
		select {
		case <-p.done:
		case <-time.After(10 * time.Second):
			t.Fatal("Lebendprüfung endet nicht")
		}
		return p.verdict
	}
	t.Run("Antwort mit Ablehnung", func(t *testing.T) {
		srv := startSFTPTestServer(t)
		fsys, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
		if err := fsys.checkConnectionAlive(); err != nil {
			t.Fatalf("checkConnectionAlive: %v", err)
		}
		if n := srv.opensshKeepalives.Load(); n != 1 {
			t.Errorf("Server sah %d Anfragen, erwartet 1", n)
		}
		if v := probe(t, fsys); v != liveAlive {
			t.Errorf("Ergebnis %v, erwartet lebt", v)
		}
	})
	t.Run("keine Antwort", func(t *testing.T) {
		srv := startSFTPTestServer(t)
		srv.answerOpenSSH.Store(false)
		fsys, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
		if v := probe(t, fsys); v != liveDead {
			t.Errorf("Ergebnis %v, erwartet tot", v)
		}
		if srv.opensshKeepalives.Load() != 1 {
			t.Errorf("Server sah %d Anfragen, erwartet 1", srv.opensshKeepalives.Load())
		}
	})
	t.Run("eingefrorene Leitung", func(t *testing.T) {
		srv := startSFTPTestServer(t)
		fsys, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
		srv.freezeAll()
		if v := probe(t, fsys); v != liveDead {
			t.Errorf("Ergebnis %v, erwartet tot", v)
		}
	})
	t.Run("Client geschlossen", func(t *testing.T) {
		srv := startSFTPTestServer(t)
		fsys, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
		_ = fsys.sshClient.Close()
		err := fsys.checkConnectionAlive()
		if err == nil || errors.Is(err, errLiveCheckUnavailable) {
			t.Fatalf("Fehler %v, erwartet ein Verbindungsfehler", err)
		}
		if v := classifyLiveCheck(err, false); v != liveDead {
			t.Errorf("Ergebnis %v, erwartet tot", v)
		}
	})
	t.Run("verloren nach AbortTreeList", func(t *testing.T) {
		srv := startSFTPTestServer(t)
		fsys, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
		fsys.AbortTreeList()
		if !sftpWaitLost(fsys, 5*time.Second) {
			t.Fatal("Verbindung nicht als verloren markiert")
		}
		before := srv.opensshKeepalives.Load()
		if err := fsys.checkConnectionAlive(); !errors.Is(err, errConnectionLost) {
			t.Errorf("Fehler %v, erwartet errConnectionLost", err)
		}
		if srv.opensshKeepalives.Load() != before {
			t.Error("auf einer verlorenen Verbindung wurde noch eine Anfrage gesendet")
		}
	})
	t.Run("ohne Client", func(t *testing.T) {
		if err := (&sftpFS{}).checkConnectionAlive(); !errors.Is(err, errLiveCheckUnavailable) {
			t.Errorf("Fehler %v, erwartet errLiveCheckUnavailable", err)
		}
		var none *sftpFS
		if err := none.checkConnectionAlive(); !errors.Is(err, errLiveCheckUnavailable) {
			t.Errorf("nil-Verbindung: Fehler %v, erwartet errLiveCheckUnavailable", err)
		}
		if v := probe(t, &sftpFS{}); v != liveUnknown {
			t.Errorf("Ergebnis %v, erwartet unklar", v)
		}
	})
}

// TestSFTPFSBudgetInterfaces - sftpFS erfüllt die Schnittstellen, über die der
// Schnellweg zählt (Absicherung gegen Umbenennen: sonst wäre die Lebendprüfung
// stillschweigend "nicht prüfbar" und alles zählte als Fehlversuch).
func TestSFTPFSBudgetInterfaces(t *testing.T) {
	var l treeLister = &sftpFS{}
	if _, ok := l.(connectionLiveChecker); !ok {
		t.Error("sftpFS ist kein connectionLiveChecker")
	}
	if _, ok := l.(fastScanBudgetHolder); !ok {
		t.Error("sftpFS ist kein fastScanBudgetHolder")
	}
	if _, ok := l.(fastScanSwitch); !ok {
		t.Error("sftpFS ist kein fastScanSwitch")
	}
	if _, ok := l.(treeListAborter); !ok {
		t.Error("sftpFS ist kein treeListAborter")
	}
}
