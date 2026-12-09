// Paket main - Tests: Ablauf der Direktübertragung in runCopy (Build 94, T6)
//
// Prüft runDirect (filemanager_direct_run.go) mit dem Fake-Server aus
// filemanager_direct_fake_test.go: Dateiliste, Aufteilen nach obersten
// Einträgen, Gegenprobe, Verschieben (F6), Rechte der Verzeichnisse, Abbruch
// mit Esc und Rückfall auf den Weg über lokal. Der simulierte rsync kopiert
// die gelisteten Einträge samt Inhalt (Verzeichnisse rekursiv): Steht ein
// Verzeichnis mit unsicherem Inhalt fälschlich als Ganzes in der Liste, landet
// der unsichere Eintrag am Ziel und der Test schlägt an.
//
// @author Kurt Ingwer
// @date   2026-12-08 16:20
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// dxChmodFS merkt die Reihenfolge der Chmod-Aufrufe am Ziel.
type dxChmodFS struct {
	*memFS
	cmu   sync.Mutex
	order []string
}

// Chmod zeichnet den Aufruf auf und reicht ihn weiter.
func (c *dxChmodFS) Chmod(p string, mode os.FileMode) error {
	c.cmu.Lock()
	c.order = append(c.order, p)
	c.cmu.Unlock()
	return c.memFS.Chmod(p, mode)
}

// dxJobGone wartet, bis der Auftragsordner (samt allem Namensgleichen) weg ist.
func dxJobGone(t *testing.T, m *memFS, plan *directPlan) {
	t.Helper()
	dxWait(t, "Auftragsordner gelöscht", func() bool { return !dxHas(m, plan.jobDir) })
	for p := range m.nodes {
		if strings.Contains(p, directJobPrefix) {
			t.Errorf("Rest des Auftragsordners: %s", p)
		}
	}
}

// dxSortedList liefert die Namen der Dateiliste eines rsync-Aufrufs sortiert.
func dxSortedList(c dxCall) []string {
	out := append([]string(nil), c.list...)
	sort.Strings(out)
	return out
}

// dxNoConflict ist die Antwort, wenn keine Rückfrage kommen darf (der Zähler
// wird vom Aufrufer über res.conflicts geprüft).
func dxNoConflict(string) copyConflictAnswer { return copyAnswerAbort }

// TestDirectRunRemoteHappyPath prüft den Normalfall Server 1 -> Server 2:
// Der Plan läuft mit EINEM rsync-Aufruf (Befehl mit Agent), die Liste nennt
// nur die obersten Einträge (der Scan fand nichts Unsicheres, rsync -r nimmt
// den Inhalt mit), Gegenprobe belegt alles, Zähler und Weg stimmen, die
// Freigabe war beim Start offen und nach der ersten Ausgabe zu, und der
// Auftragsordner ist danach gelöscht. Dateien und Rechte der Verzeichnisse
// sind wie in der Quelle (rsync legt 0700 an, finishDirs stellt zurück).
func TestDirectRunRemoteHappyPath(t *testing.T) {
	f := newDXFixture()
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)

	if res.res.cancelled || len(res.res.failures) != 0 || len(res.conflicts) != 0 {
		t.Fatalf("Ergebnis = %+v, Rückfragen %v; erwartet fehlerfrei ohne Rückfrage", res.res, res.conflicts)
	}
	if res.res.files != 5 || res.res.bytes != 27 || res.res.directFiles != 5 || res.res.directBytes != 27 {
		t.Errorf("files/bytes/directFiles/directBytes = %d/%d/%d/%d, erwartet 5/27/5/27", res.res.files, res.res.bytes, res.res.directFiles, res.res.directBytes)
	}
	if res.res.directReason != directOK || res.res.directInterrupted {
		t.Errorf("directReason = %v, interrupted = %v; erwartet kein Ausfall", res.res.directReason, res.res.directInterrupted)
	}
	calls := f.src.rsyncCalls()
	if len(calls) != 1 {
		t.Fatalf("rsync-Aufrufe = %d, erwartet genau 1", len(calls))
	}
	c := calls[0]
	if c.command != directRsyncRemoteCommand {
		t.Errorf("Befehl = %q, erwartet den Remote-Befehl", c.command)
	}
	if want := plan.jobDir + "\n/home/a\n/srv/b\n"; c.input != want {
		t.Errorf("stdin = %q, erwartet %q", c.input, want)
	}
	if got := dxSortedList(c); strings.Join(got, "|") != "notiz.txt|projekt" {
		t.Errorf("Dateiliste = %q, erwartet nur die obersten Einträge notiz.txt und projekt", got)
	}
	if c.agent == nil || !c.agentOpenAtStart || !c.agentOpenBeforeOutput || !c.agentClosedAfterFirstOutput || !c.agent.Closed() {
		t.Errorf("Agent: gesetzt=%v offen beim Start=%v offen vor Ausgabe=%v zu nach erster Ausgabe=%v am Ende zu=%v; erwartet true/true/true/true/true",
			c.agent != nil, c.agentOpenAtStart, c.agentOpenBeforeOutput, c.agentClosedAfterFirstOutput, c.agent != nil && c.agent.Closed())
	}
	if got := res.lastRoute(); got != copyRouteRemote {
		t.Errorf("letzter Weg = %v, erwartet copyRouteRemote", got)
	}
	// Sicherheitsfix 2026-12-08: Die Probeverbindung mit Freigabe läuft erst
	// im Kopiervorgang (nach „j“), VOR rsync, mit eigener Freigabe
	probes := f.src.callsOf(directReachCommand)
	if len(probes) != 1 || probes[0].agent == nil || !probes[0].agentOpenAtStart || probes[0].input != plan.jobDir+"\n" {
		t.Fatalf("Probeverbindung = %+v, erwartet ein Aufruf mit offener Freigabe und dem Auftragsordner", probes)
	}
	if probes[0].agent == c.agent || !probes[0].agent.Closed() {
		t.Errorf("Probe teilt die Freigabe mit rsync (%v) oder ließ sie offen (zu: %v)", probes[0].agent == c.agent, probes[0].agent.Closed())
	}
	all := f.src.callList()
	probeAt, rsyncAt := -1, -1
	for i, call := range all {
		switch call.command {
		case directReachCommand:
			probeAt = i
		case directRsyncRemoteCommand:
			rsyncAt = i
		}
	}
	if probeAt < 0 || rsyncAt < 0 || probeAt > rsyncAt {
		t.Errorf("Reihenfolge Probe/rsync = %d/%d, erwartet Probe zuerst", probeAt, rsyncAt)
	}
	for p, want := range map[string]string{
		"/srv/b/notiz.txt": "hallo", "/srv/b/projekt/main.go": "package main",
		"/srv/b/projekt/run.sh": "#!/bin/sh", "/srv/b/projekt/lib/x.go": "x",
	} {
		if got, ok := f.dstMem.content(p); !ok || got != want {
			t.Errorf("%s = %q (da: %v), erwartet %q", p, got, ok, want)
		}
	}
	if n := f.dstMem.node("/srv/b/projekt/aktuell"); n == nil || n.mode&fs.ModeSymlink == 0 || n.target != "main.go" {
		t.Errorf("Symlink aktuell = %+v, erwartet Symlink auf main.go", n)
	}
	// rsync legt 0700 an: die Originalrechte kommen erst von finishDirs
	if n := f.dstMem.node("/srv/b/projekt"); n == nil || n.mode.Perm() != 0o750 || !n.modTime.Equal(copyTestTime) {
		t.Errorf("projekt = %+v, erwartet Rechte 0750 und die Zeit der Quelle", n)
	}
	if n := f.dstMem.node("/srv/b/projekt/lib"); n == nil || n.mode.Perm() != 0o755 {
		t.Errorf("projekt/lib = %+v, erwartet Rechte 0755", n)
	}
	if lines := f.log.containing("Gegenprobe - 7 Einträge in Ordnung, 0 abweichend"); len(lines) != 1 {
		t.Errorf("Log ohne Zeile zur Gegenprobe (7 in Ordnung):\n%s", f.log.text())
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunServerMode prüft die Kopie auf dem Server bei gleichem Konto:
// fester Befehl ohne Agent, Weg copyRouteServer, Quelle bleibt beim Kopieren
// unverändert, Ziel im selben Dateisystem.
func TestDirectRunServerMode(t *testing.T) {
	mem := newCopySource()
	mem.addDir("/home/a/kopie", 0o755)
	srv := newDXServer(mem, nil)
	logs := &dxLog{}
	job, err := createDirectJobDir(srv, mem.home)
	if err != nil {
		t.Fatal(err)
	}
	plan := &directPlan{mode: directModeServer, server: srv, jobDir: job, srcBase: "/home/a", srcDir: "/home/a", dstDir: "/home/a/kopie", logf: logs.add}
	req := copyRequest{src: srv, dst: srv, srcDir: "/home/a", dstDir: "/home/a/kopie", names: []string{"projekt", "notiz.txt"},
		sameHost: true, sameAccount: true, direct: plan, logf: logs.add}
	res := dxRunCopy(t, context.Background(), req, nil)

	if res.res.directFiles != 5 || res.res.files != 5 || len(res.res.failures) != 0 || len(res.conflicts) != 0 {
		t.Fatalf("Ergebnis = %+v, Rückfragen %v; erwartet 5 Dateien über den Server", res.res, res.conflicts)
	}
	calls := srv.rsyncCalls()
	if len(calls) != 1 || calls[0].command != directRsyncServerCommand || calls[0].agent != nil {
		t.Fatalf("rsync-Aufrufe = %+v, erwartet einer mit dem Server-Befehl ohne Agent", calls)
	}
	if got := res.lastRoute(); got != copyRouteServer {
		t.Errorf("letzter Weg = %v, erwartet copyRouteServer", got)
	}
	if n := len(srv.callsOf(directReachCommand)); n != 0 {
		t.Errorf("Probeverbindung bei gleichem Konto (%d), erwartet keine", n)
	}
	if got, ok := mem.content("/home/a/kopie/projekt/lib/x.go"); !ok || got != "x" {
		t.Errorf("kopie/projekt/lib/x.go = %q (da: %v), erwartet x", got, ok)
	}
	if got, ok := mem.content("/home/a/projekt/main.go"); !ok || got != "package main" {
		t.Errorf("Quelle main.go = %q (da: %v), erwartet unverändert", got, ok)
	}
	dxJobGone(t, mem, plan)
}

// TestDirectRunExistingTargetsGoLocal prüft das Aufteilen nach obersten
// Einträgen: Existiert das Ziel eines Eintrags schon, läuft NUR dieser über
// lokal (mit der gewohnten Rückfrage), der Rest geht über rsync. Der Weg wechselt
// auf „über lokal“; die Datei steht nie in der rsync-Liste. Sind alle Ziele
// schon da, startet rsync gar nicht.
func TestDirectRunExistingTargetsGoLocal(t *testing.T) {
	f := newDXFixture()
	f.dstMem.addFile("/srv/b/notiz.txt", "alt-und-länger", 0o600, copyTestTime)
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), func(string) copyConflictAnswer { return copyAnswerOverwrite })

	if len(res.conflicts) != 1 || res.conflicts[0] != "/srv/b/notiz.txt" {
		t.Errorf("Rückfragen = %v, erwartet genau /srv/b/notiz.txt", res.conflicts)
	}
	calls := f.src.rsyncCalls()
	if len(calls) != 1 || strings.Join(dxSortedList(calls[0]), "|") != "projekt" {
		t.Fatalf("rsync-Aufrufe = %+v, erwartet einer mit nur projekt in der Liste", calls)
	}
	if got, _ := f.dstMem.content("/srv/b/notiz.txt"); got != "hallo" {
		t.Errorf("notiz.txt = %q, erwartet überschrieben mit hallo", got)
	}
	if res.res.files != 5 || res.res.directFiles != 4 {
		t.Errorf("files/directFiles = %d/%d, erwartet 5/4 (eine Datei über lokal)", res.res.files, res.res.directFiles)
	}
	if res.lastRoute() != copyRouteLocal {
		t.Errorf("letzter Weg = %v, erwartet copyRouteLocal nach dem Teil-Rückfall", res.lastRoute())
	}
	dxJobGone(t, f.srcMem, plan)

	// Alle Ziele vorhanden: kein rsync, kein Wechsel zu „über remote“
	g := newDXFixture()
	g.dstMem.addFile("/srv/b/notiz.txt", "x", 0o600, copyTestTime)
	g.dstMem.addDir("/srv/b/projekt", 0o755)
	plan2 := g.plan(t, directModeRemote)
	res2 := dxRunCopy(t, context.Background(), g.request(plan2, "projekt", "notiz.txt"), func(string) copyConflictAnswer { return copyAnswerOverwrite })
	if n := len(g.src.rsyncCalls()); n != 0 {
		t.Errorf("rsync-Aufrufe = %d, erwartet 0 (alle Ziele existieren)", n)
	}
	for _, r := range res2.routes() {
		if r == copyRouteRemote {
			t.Errorf("Weg-Folge %v enthält copyRouteRemote, erwartet nie", res2.routes())
		}
	}
	if res2.res.directFiles != 0 || res2.res.files != 5 {
		t.Errorf("files/directFiles = %d/%d, erwartet 5/0", res2.res.files, res2.res.directFiles)
	}
	dxJobGone(t, g.srcMem, plan2)
}

// TestDirectRunUnclearTargetGoesLocal prüft: Scheitert die Prüfung des Ziels
// mit einem anderen Fehler als „nicht vorhanden“ (hier: Zugriff verweigert),
// gilt das Ziel als unklar und der Eintrag läuft über lokal - nie blind über
// rsync, das ein vorhandenes Ziel überschreiben könnte.
func TestDirectRunUnclearTargetGoesLocal(t *testing.T) {
	f := newDXFixture()
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt", "notiz.txt")
	req.dst = &dxLstatErrFS{memFS: f.dstMem, bad: "/srv/b/notiz.txt"}
	res := dxRunCopy(t, context.Background(), req, func(string) copyConflictAnswer { return copyAnswerSkip })

	calls := f.src.rsyncCalls()
	if len(calls) != 1 || strings.Join(dxSortedList(calls[0]), "|") != "projekt" {
		t.Fatalf("rsync-Aufrufe = %+v, erwartet einer mit nur projekt", calls)
	}
	if _, ok := f.dstMem.content("/srv/b/notiz.txt"); ok && res.res.directFiles > 4 {
		t.Errorf("notiz.txt lief über rsync trotz unklarem Ziel")
	}
	dxJobGone(t, f.srcMem, plan)
}

// dxLstatErrFS lässt Lstat für einen Pfad mit „Zugriff verweigert“ scheitern.
type dxLstatErrFS struct {
	*memFS
	bad string
}

// Lstat meldet für bad einen Rechtefehler.
func (d *dxLstatErrFS) Lstat(p string) (os.FileInfo, error) {
	if p == d.bad {
		return nil, fs.ErrPermission
	}
	return d.memFS.Lstat(p)
}

// TestDirectRunSameServerTargetInsideSource prüft den Randfall gleicher
// Server: Liegt das Ziel in der Quelle selbst (Kopie von projekt nach
// projekt/lib), darf der Eintrag nie über rsync laufen - das meldet der Weg
// über lokal (in sich selbst).
func TestDirectRunSameServerTargetInsideSource(t *testing.T) {
	mem := newCopySource()
	srv := newDXServer(mem, nil)
	logs := &dxLog{}
	job, err := createDirectJobDir(srv, mem.home)
	if err != nil {
		t.Fatal(err)
	}
	plan := &directPlan{mode: directModeServer, server: srv, jobDir: job, srcBase: "/home/a", srcDir: "/home/a", dstDir: "/home/a/projekt/lib", logf: logs.add}
	req := copyRequest{src: srv, dst: srv, srcDir: "/home/a", dstDir: "/home/a/projekt/lib", names: []string{"projekt"},
		sameHost: true, sameAccount: true, direct: plan, logf: logs.add}
	res := dxRunCopy(t, context.Background(), req, func(string) copyConflictAnswer { return copyAnswerSkip })
	if n := len(srv.rsyncCalls()); n != 0 {
		t.Errorf("rsync-Aufrufe = %d, erwartet 0 (Ziel liegt in der Quelle)", n)
	}
	if res.res.directFiles != 0 {
		t.Errorf("directFiles = %d, erwartet 0", res.res.directFiles)
	}
	dxJobGone(t, mem, plan)
}

// TestDirectRunVerificationRedoesDeviations prüft die Gegenprobe über die
// eigene Verbindung zum Ziel: Fehlt eine Datei, hat sie die falsche Größe
// oder ist aus dem Symlink eine Datei geworden, geht GENAU dieser Eintrag
// über lokal (Rückfrage bei vorhandenem Ziel, Antwort „überschreiben“) und
// zählt nicht als direkt übertragen. Exit-Code und Ausgabe von rsync
// entscheiden nichts: der Fehlercode ist hier 0.
func TestDirectRunVerificationRedoesDeviations(t *testing.T) {
	cases := []struct {
		name     string
		tamper   func(dst *memFS)
		conflict bool
		check    func(t *testing.T, dst *memFS)
	}{
		{"Datei fehlt", func(d *memFS) { delete(d.nodes, "/srv/b/projekt/main.go") }, false,
			func(t *testing.T, d *memFS) {
				if got, ok := d.content("/srv/b/projekt/main.go"); !ok || got != "package main" {
					t.Errorf("main.go = %q (da: %v), erwartet nachkopiert", got, ok)
				}
			}},
		{"falsche Größe", func(d *memFS) { d.nodes["/srv/b/projekt/main.go"].data = []byte("kurz") }, true,
			func(t *testing.T, d *memFS) {
				if got, _ := d.content("/srv/b/projekt/main.go"); got != "package main" {
					t.Errorf("main.go = %q, erwartet neu kopiert", got)
				}
			}},
		{"Symlink wurde Datei", func(d *memFS) {
			d.nodes["/srv/b/projekt/aktuell"] = &memNode{mode: 0o644, data: []byte("main.go")}
		}, true,
			func(t *testing.T, d *memFS) {
				if n := d.node("/srv/b/projekt/aktuell"); n == nil || n.mode&fs.ModeSymlink == 0 {
					t.Errorf("aktuell = %+v, erwartet wieder ein Symlink", n)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDXFixture()
			f.src.tamper = tc.tamper
			plan := f.plan(t, directModeRemote)
			res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), func(string) copyConflictAnswer { return copyAnswerOverwrite })
			if (len(res.conflicts) > 0) != tc.conflict {
				t.Errorf("Rückfragen = %v, erwartet Rückfrage: %v", res.conflicts, tc.conflict)
			}
			if res.res.files != 5 || res.res.directFiles != 4 || len(res.res.failures) != 0 {
				t.Errorf("files/directFiles/Fehler = %d/%d/%v, erwartet 5/4/keine", res.res.files, res.res.directFiles, res.res.failures)
			}
			if res.lastRoute() != copyRouteLocal {
				t.Errorf("letzter Weg = %v, erwartet copyRouteLocal", res.lastRoute())
			}
			if lines := f.log.containing("1 abweichend"); len(lines) != 1 {
				t.Errorf("Log ohne „1 abweichend“:\n%s", f.log.text())
			}
			tc.check(t, f.dstMem)
			dxJobGone(t, f.srcMem, plan)
		})
	}
}

// TestDirectRunExitCodeDecidesNothing prüft: rsync meldet Exit 23 (Teilfehler)
// oder 12, hat aber alles richtig übertragen - die Gegenprobe zählt, nicht
// der Code. Umgekehrt hat rsync mit Exit 0 nichts geliefert (Ziel leer): alles
// geht über lokal und kommt an.
func TestDirectRunExitCodeDecidesNothing(t *testing.T) {
	for _, code := range []int{23, 12} {
		f := newDXFixture()
		f.src.rsyncErr = dxExit(code)
		plan := f.plan(t, directModeRemote)
		res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
		if res.res.directFiles != 5 || len(res.conflicts) != 0 {
			t.Errorf("Exit %d: directFiles = %d, Rückfragen %v; erwartet 5 ohne Rückfrage", code, res.res.directFiles, res.conflicts)
		}
		dxJobGone(t, f.srcMem, plan)
	}

	f := newDXFixture()
	f.src.tamper = func(d *memFS) {
		for p := range d.nodes {
			if p != "/" && p != "/srv" && p != "/srv/b" {
				delete(d.nodes, p)
			}
		}
	}
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
	if res.res.directFiles != 0 || res.res.files != 5 || len(res.res.failures) != 0 {
		t.Errorf("Exit 0 ohne Daten: files/directFiles/Fehler = %d/%d/%v, erwartet 5/0/keine", res.res.files, res.res.directFiles, res.res.failures)
	}
	if got, ok := f.dstMem.content("/srv/b/projekt/lib/x.go"); !ok || got != "x" {
		t.Errorf("x.go = %q (da: %v), erwartet über lokal nachkopiert", got, ok)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunNothingRanFallsBackAll prüft den Ausfall zur Laufzeit: Die
// Kopfprüfung des Befehls scheitert (Exit 90, 91, 92) oder der Server nimmt
// die Agent-Weiterleitung nicht an. Dann lief rsync nie: Grund
// directGuardFailed fürs Ergebnis, alles geht über lokal und kommt an, kein
// Eintrag zählt als direkt übertragen.
func TestDirectRunNothingRanFallsBackAll(t *testing.T) {
	errs := map[string]error{
		"Exit 90": dxExit(90), "Exit 91": dxExit(91), "Exit 92": dxExit(92),
		"Agent abgelehnt": ErrAgentForwardingDenied, "Agent belegt": ErrAgentGrantBusy,
	}
	for name, e := range errs {
		t.Run(name, func(t *testing.T) {
			f := newDXFixture()
			f.src.handler = func(ctx context.Context, command string, input []byte, opts directRunOptions) (bool, error) {
				if command == directRsyncRemoteCommand {
					return true, e
				}
				return false, nil
			}
			plan := f.plan(t, directModeRemote)
			res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
			if res.res.directReason != directGuardFailed || res.res.directFiles != 0 {
				t.Errorf("directReason/directFiles = %v/%d, erwartet directGuardFailed/0", res.res.directReason, res.res.directFiles)
			}
			if res.res.files != 5 || len(res.res.failures) != 0 {
				t.Errorf("files/Fehler = %d/%v, erwartet 5/keine", res.res.files, res.res.failures)
			}
			if res.lastRoute() != copyRouteLocal {
				t.Errorf("letzter Weg = %v, erwartet copyRouteLocal", res.lastRoute())
			}
			dxJobGone(t, f.srcMem, plan)
		})
	}
}

// TestDirectRunExitCodesOutsideGuardRange prüft die Grenze der Kopfprüf-Codes: Ein
// Exit-Code 95 oder 1 gehört NICHT dazu - rsync lief, also entscheidet die
// Gegenprobe (hier ist alles angekommen).
func TestDirectRunExitCodesOutsideGuardRange(t *testing.T) {
	for _, code := range []int{1, 89, 95} {
		f := newDXFixture()
		f.src.rsyncErr = dxExit(code)
		plan := f.plan(t, directModeRemote)
		res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
		if res.res.directReason == directGuardFailed || res.res.directFiles != 5 {
			t.Errorf("Exit %d: directReason/directFiles = %v/%d, erwartet kein Ausfall und 5", code, res.res.directReason, res.res.directFiles)
		}
		dxJobGone(t, f.srcMem, plan)
	}
}

// TestDirectRunUnsafeDirNeverListedWhole prüft den Kern der Listenregel: Ein
// Verzeichnis mit unsicherem Inhalt (Name mit Steuerzeichen, unlesbares
// Unterverzeichnis) steht nie als Ganzes in der Liste. Der Simulator kopiert
// ein gelistetes Verzeichnis samt Inhalt - der unsichere Name dürfte sonst am
// Ziel auftauchen. Die sicheren Geschwister kommen einzeln mit.
func TestDirectRunUnsafeDirNeverListedWhole(t *testing.T) {
	bad := "boese" + string(rune(1)) + "name"
	cases := []struct {
		name  string
		setup func(m *memFS)
		// listed - erwartete Liste (sortiert)
		listed string
		// absent - Pfade, die am Ziel nicht existieren dürfen
		absent []string
		// present - Pfade, die am Ziel existieren müssen
		present []string
	}{
		{"Steuerzeichen im Namen", func(m *memFS) { m.addFile("/home/a/projekt/lib/"+bad, "x", 0o644, copyTestTime) },
			"notiz.txt|projekt/aktuell|projekt/lib/x.go|projekt/main.go|projekt/run.sh",
			[]string{"/srv/b/projekt/lib/" + bad}, []string{"/srv/b/projekt/lib/x.go", "/srv/b/projekt/main.go"}},
		{"Verzeichnis nicht lesbar", func(m *memFS) {
			m.addFile("/home/a/projekt/geheim/a.txt", "a", 0o644, copyTestTime)
			m.denied["/home/a/projekt/geheim"] = true
		},
			// lib ist ein sauberes Geschwister: es darf als Ganzes in die Liste
			"notiz.txt|projekt/aktuell|projekt/lib|projekt/main.go|projekt/run.sh",
			[]string{"/srv/b/projekt/geheim/a.txt"}, []string{"/srv/b/projekt/lib/x.go"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDXFixture()
			tc.setup(f.srcMem)
			plan := f.plan(t, directModeRemote)
			res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), func(string) copyConflictAnswer { return copyAnswerSkip })
			calls := f.src.rsyncCalls()
			if len(calls) != 1 {
				t.Fatalf("rsync-Aufrufe = %d, erwartet 1", len(calls))
			}
			if got := strings.Join(dxSortedList(calls[0]), "|"); got != tc.listed {
				t.Errorf("Dateiliste = %q, erwartet %q (kein unsicheres Verzeichnis als Ganzes)", got, tc.listed)
			}
			for _, p := range tc.absent {
				if dxHas(f.dstMem, p) {
					t.Errorf("%q liegt am Ziel, darf nie über rsync kommen", p)
				}
			}
			for _, p := range tc.present {
				if !dxHas(f.dstMem, p) {
					t.Errorf("%q fehlt am Ziel", p)
				}
			}
			if len(res.res.failures) == 0 {
				t.Errorf("keine Fehlermeldung für den unsicheren Eintrag")
			}
			// Auch die Zwischenverzeichnisse bekommen am Ende ihre Rechte
			if n := f.dstMem.node("/srv/b/projekt"); n == nil || n.mode.Perm() != 0o750 {
				t.Errorf("projekt = %+v, erwartet Rechte 0750 (auch bei Einzelnamen)", n)
			}
			dxJobGone(t, f.srcMem, plan)
		})
	}
}

// TestDirectRunSpecialFilesNeverListed prüft: Pipes und Gerätedateien stehen
// nie in der Liste (der Simulator überträgt sie wie rsync ohne -D nicht), die
// Gegenprobe sieht sie als fehlend, der Weg über lokal meldet sie als Fehler -
// am Ziel entsteht nichts Neues, der Rest kommt an.
func TestDirectRunSpecialFilesNeverListed(t *testing.T) {
	f := newDXFixture()
	f.srcMem.nodes["/home/a/projekt/pipe"] = &memNode{mode: fs.ModeNamedPipe | 0o644}
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), func(string) copyConflictAnswer { return copyAnswerSkip })
	if dxHas(f.dstMem, "/srv/b/projekt/pipe") {
		t.Errorf("die Pipe liegt am Ziel")
	}
	if len(res.res.failures) != 1 {
		t.Errorf("Fehlermeldungen = %v, erwartet genau eine für die Pipe", res.res.failures)
	}
	if res.res.directFiles != 5 {
		t.Errorf("directFiles = %d, erwartet 5 (alles außer der Pipe)", res.res.directFiles)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunMoveDeletesOnlyVerified prüft F6 (TF4.7): Gelöscht wird in der
// Quelle nur, was die Gegenprobe belegt hat. Bei „falsche Größe“ am Ziel
// bleibt die Quelldatei erhalten, wenn die Rückfrage mit „überspringen“ endet
// (sonst würde der Rückfall über lokal das Löschen verdecken); die übrigen
// Dateien sind weg, das Verzeichnis projekt bleibt, weil noch etwas darin
// liegt. Nie --remove-source-files: Der Simulator löscht nichts selbst.
func TestDirectRunMoveDeletesOnlyVerified(t *testing.T) {
	f := newDXFixture()
	f.src.tamper = func(d *memFS) { d.nodes["/srv/b/projekt/main.go"].data = []byte("kurz") }
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt", "notiz.txt")
	req.move = true
	res := dxRunCopy(t, context.Background(), req, func(string) copyConflictAnswer { return copyAnswerSkip })

	if len(res.conflicts) != 1 {
		t.Errorf("Rückfragen = %v, erwartet genau eine (main.go)", res.conflicts)
	}
	if got, ok := f.srcMem.content("/home/a/projekt/main.go"); !ok || got != "package main" {
		t.Errorf("Quelle main.go = %q (da: %v), erwartet erhalten (nicht belegt)", got, ok)
	}
	for _, p := range []string{"/home/a/notiz.txt", "/home/a/projekt/run.sh", "/home/a/projekt/lib/x.go", "/home/a/projekt/aktuell", "/home/a/projekt/lib"} {
		if dxHas(f.srcMem, p) {
			t.Errorf("Quelle %s existiert noch, erwartet gelöscht (belegt übertragen)", p)
		}
	}
	if !dxHas(f.srcMem, "/home/a/projekt") {
		t.Errorf("Quelle projekt gelöscht, obwohl main.go noch darin liegt")
	}
	if got, _ := f.dstMem.content("/srv/b/projekt/main.go"); got != "kurz" {
		t.Errorf("Ziel main.go = %q, erwartet unverändert (übersprungen)", got)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunMoveFullSuccessRemovesSourceDirs prüft F6 im Normalfall: Alles
// belegt, die Quelle ist leer aufgeräumt (Dateien einzeln, Verzeichnisse
// danach per rmdir), das Ziel vollständig.
func TestDirectRunMoveFullSuccessRemovesSourceDirs(t *testing.T) {
	f := newDXFixture()
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt", "notiz.txt")
	req.move = true
	res := dxRunCopy(t, context.Background(), req, nil)
	if res.res.directFiles != 5 || len(res.res.failures) != 0 || res.res.cancelled {
		t.Fatalf("Ergebnis = %+v, erwartet 5 Dateien ohne Fehler", res.res)
	}
	for _, p := range []string{"/home/a/notiz.txt", "/home/a/projekt"} {
		if dxHas(f.srcMem, p) {
			t.Errorf("Quelle %s existiert noch, erwartet verschoben", p)
		}
	}
	if got, _ := f.dstMem.content("/srv/b/projekt/lib/x.go"); got != "x" {
		t.Errorf("Ziel x.go = %q, erwartet x", got)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunMoveKeepsNewFilesInSourceDir prüft, dass beim Verschieben nur
// leere Verzeichnisse verschwinden: Legt jemand während der Übertragung eine
// neue Datei in die Quelle (der Scan kannte sie nicht), bleiben Datei und
// Verzeichnis erhalten - nichts wird rekursiv gelöscht.
func TestDirectRunMoveKeepsNewFilesInSourceDir(t *testing.T) {
	f := newDXFixture()
	f.src.tamper = func(d *memFS) {
		f.srcMem.mu.Lock()
		defer f.srcMem.mu.Unlock()
		f.srcMem.nodes["/home/a/projekt/lib/neu.txt"] = &memNode{mode: 0o644, data: []byte("neu"), modTime: copyTestTime}
	}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt")
	req.move = true
	res := dxRunCopy(t, context.Background(), req, nil)
	if got, ok := f.srcMem.content("/home/a/projekt/lib/neu.txt"); !ok || got != "neu" {
		t.Errorf("neu.txt = %q (da: %v), erwartet unberührt in der Quelle", got, ok)
	}
	for _, p := range []string{"/home/a/projekt", "/home/a/projekt/lib"} {
		if !dxHas(f.srcMem, p) {
			t.Errorf("Quellverzeichnis %s gelöscht, obwohl es nicht leer ist", p)
		}
	}
	if dxHas(f.srcMem, "/home/a/projekt/main.go") {
		t.Errorf("belegt übertragene Datei main.go liegt noch in der Quelle")
	}
	_ = res
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunRestoresDirPermsDeepestFirst prüft finishDirs für den
// Direktweg (TF4.8): Alle verifizierten Verzeichnisse bekommen die
// Originalrechte zurück (rsync legt 0700 an), die tiefsten zuerst - sonst
// könnte ein Elternverzeichnis ohne x-Bit den Weg zum Kind versperren. Die
// Zeit der Quelle kommt mit.
//
// Sicherheitsfix 2026-12-08: Den allerersten chmod macht nicht finishDirs,
// sondern claimDirectTops (0700 auf das selbst angelegte oberste
// Verzeichnis, VOR rsync). Der Test erwartet ihn vorn und wertet die
// Reihenfolge „tiefste zuerst“ nur für die chmods danach (finishDirs).
func TestDirectRunRestoresDirPermsDeepestFirst(t *testing.T) {
	f := newDXFixture()
	f.srcMem.addFile("/home/a/projekt/lib/tief/y.txt", "y", 0o644, copyTestTime)
	f.srcMem.nodes["/home/a/projekt/lib"].mode = fs.ModeDir | 0o711
	f.srcMem.nodes["/home/a/projekt/lib/tief"].mode = fs.ModeDir | 0o705
	rec := &dxChmodFS{memFS: f.dstMem}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt")
	req.dst = rec
	res := dxRunCopy(t, context.Background(), req, nil)
	if len(res.res.failures) != 0 {
		t.Fatalf("Fehler: %v", res.res.failures)
	}
	want := []string{"/srv/b/projekt/lib/tief", "/srv/b/projekt/lib", "/srv/b/projekt"}
	got := rec.order
	if len(got) == 0 || got[0] != "/srv/b/projekt" {
		t.Fatalf("Chmod-Reihenfolge = %v, erwartet als ersten den Claim-chmod auf /srv/b/projekt", got)
	}
	if got := got[1:]; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Chmod-Reihenfolge nach dem Claim = %v, erwartet %v (tiefste zuerst)", got, want)
	}
	for p, mode := range map[string]fs.FileMode{"/srv/b/projekt": 0o750, "/srv/b/projekt/lib": 0o711, "/srv/b/projekt/lib/tief": 0o705} {
		if n := f.dstMem.node(p); n == nil || n.mode.Perm() != mode {
			t.Errorf("%s = %+v, erwartet Rechte %o", p, n, mode)
		}
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunUnverifiedDirComesBackViaLocal prüft: Ein Verzeichnis, das die
// Gegenprobe nicht belegt (am Ziel gelöscht), kommt am Ende trotzdem korrekt
// an (der Rückfall über lokal legt es an und setzt die Rechte selbst); nur
// seine Datei zählt als über lokal übertragen.
func TestDirectRunUnverifiedDirComesBackViaLocal(t *testing.T) {
	f := newDXFixture()
	f.src.tamper = func(d *memFS) {
		delete(d.nodes, "/srv/b/projekt/lib/x.go")
		delete(d.nodes, "/srv/b/projekt/lib")
	}
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt"), nil)
	if len(res.res.failures) != 0 || len(res.conflicts) != 0 {
		t.Fatalf("Fehler %v, Rückfragen %v; erwartet keine", res.res.failures, res.conflicts)
	}
	if got, ok := f.dstMem.content("/srv/b/projekt/lib/x.go"); !ok || got != "x" {
		t.Errorf("x.go = %q (da: %v), erwartet über lokal nachkopiert", got, ok)
	}
	if n := f.dstMem.node("/srv/b/projekt/lib"); n == nil || n.mode.Perm() != 0o755 {
		t.Errorf("lib = %+v, erwartet Rechte 0755 nach dem Rückfall", n)
	}
	if res.res.directFiles != 3 {
		t.Errorf("directFiles = %d, erwartet 3 (x.go lief über lokal)", res.res.directFiles)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunEscDuringRsync prüft Esc während rsync läuft (TF4.11): Das
// Ergebnis ist „abgebrochen“ mit directInterrupted, es wird nichts nach-
// kopiert, nichts gezählt und beim Verschieben nichts gelöscht. Der
// Auftragsordner bleibt, bis der Befehl wirklich zu Ende ist (endGate), und
// verschwindet danach.
func TestDirectRunEscDuringRsync(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprintf("move=%v", move), func(t *testing.T) {
			f := newDXFixture()
			f.src.hold = true
			f.src.endGate = make(chan struct{})
			plan := f.plan(t, directModeRemote)
			req := f.request(plan, "projekt", "notiz.txt")
			req.move = move
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				<-f.src.started
				cancel()
			}()
			res := dxRunCopy(t, ctx, req, nil)
			if !res.res.cancelled || !res.res.directInterrupted {
				t.Errorf("cancelled/directInterrupted = %v/%v, erwartet true/true", res.res.cancelled, res.res.directInterrupted)
			}
			if res.res.files != 0 || res.res.directFiles != 0 || len(res.res.failures) != 0 {
				t.Errorf("files/directFiles/Fehler = %d/%d/%v, erwartet 0/0/keine", res.res.files, res.res.directFiles, res.res.failures)
			}
			if dxHas(f.dstMem, "/srv/b/notiz.txt") || dxHas(f.dstMem, "/srv/b/projekt") {
				t.Errorf("am Ziel liegt etwas: kein Nachkopieren nach Esc erlaubt")
			}
			for _, p := range []string{"/home/a/notiz.txt", "/home/a/projekt/main.go", "/home/a/projekt/lib/x.go"} {
				if !dxHas(f.srcMem, p) {
					t.Errorf("Quelle %s fehlt nach Esc, erwartet unberührt", p)
				}
			}
			if !dxHas(f.srcMem, plan.jobDir) {
				t.Errorf("Auftragsordner schon vor dem Ende des Befehls gelöscht")
			}
			close(f.src.endGate)
			dxJobGone(t, f.srcMem, plan)
			if n := len(f.src.rsyncCalls()); n != 1 {
				t.Errorf("rsync-Aufrufe = %d, erwartet 1", n)
			}
		})
	}
}

// TestDirectRunEscBeforeStart prüft Esc vor dem Start: Ist der Kontext schon
// beendet, startet rsync nicht, nichts wird kopiert, der Auftragsordner wird
// trotzdem aufgeräumt (der Plan gehört runCopy und wird nie vergessen).
func TestDirectRunEscBeforeStart(t *testing.T) {
	f := newDXFixture()
	plan := f.plan(t, directModeRemote)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := dxRunCopy(t, ctx, f.request(plan, "projekt", "notiz.txt"), nil)
	if !res.res.cancelled {
		t.Errorf("cancelled = false, erwartet true")
	}
	if n := len(f.src.rsyncCalls()); n != 0 {
		t.Errorf("rsync-Aufrufe = %d, erwartet 0", n)
	}
	if dxHas(f.dstMem, "/srv/b/notiz.txt") {
		t.Errorf("am Ziel liegt etwas nach Abbruch vor dem Start")
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunLimitHitCleansUp prüft den Ausstieg über die Grenze beim
// Erfassen: Zu viele Einträge, nichts wird kopiert, rsync startet nicht und
// der Auftragsordner wird aufgeräumt.
func TestDirectRunLimitHitCleansUp(t *testing.T) {
	old := copyMaxEntries
	copyMaxEntries = 2
	defer func() { copyMaxEntries = old }()
	f := newDXFixture()
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), func(string) copyConflictAnswer { return copyAnswerSkip })
	if n := len(f.src.rsyncCalls()); n != 0 {
		t.Errorf("rsync-Aufrufe = %d, erwartet 0 (Grenze erreicht)", n)
	}
	if res.res.files != 0 {
		t.Errorf("files = %d, erwartet 0", res.res.files)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunProgressIsCapped prüft die Deckelung: Meldet rsync absurd
// große Zähler (fehlerhafte oder bösartige Ausgabe), zeigt die Oberfläche
// nie mehr als die erfasste Gesamtmenge. Zahlen stammen aus untrusted Text.
func TestDirectRunProgressIsCapped(t *testing.T) {
	f := newDXFixture()
	f.src.out = func(w io.Writer, names []string, total int64, files int) {
		_, _ = io.WriteString(w, "projekt/main.go\n")
		_, _ = io.WriteString(w, "999,999,999,999,999 100%    1.00MB/s    0:00:01 (xfr#99999, to-chk=0/99999)\r")
	}
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
	for i, p := range res.progress {
		if p.doneBytes > p.totalBytes || p.doneFiles > p.totalFiles {
			t.Fatalf("Fortschritt %d: %d/%d Dateien, %d/%d Bytes; erwartet nie mehr als das Ganze", i, p.doneFiles, p.totalFiles, p.doneBytes, p.totalBytes)
		}
	}
	if res.res.directFiles != 5 {
		t.Errorf("directFiles = %d, erwartet 5", res.res.directFiles)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunNilPlanIsPlainCopy prüft: Ohne Plan läuft alles wie bisher
// über lokal, ohne rsync und ohne Weg „über remote“.
func TestDirectRunNilPlanIsPlainCopy(t *testing.T) {
	f := newDXFixture()
	req := f.request(nil, "projekt", "notiz.txt")
	req.direct = nil
	res := dxRunCopy(t, context.Background(), req, nil)
	if res.res.files != 5 || res.res.directFiles != 0 || len(res.res.failures) != 0 {
		t.Errorf("files/directFiles/Fehler = %d/%d/%v, erwartet 5/0/keine", res.res.files, res.res.directFiles, res.res.failures)
	}
	if n := len(f.src.rsyncCalls()); n != 0 {
		t.Errorf("rsync-Aufrufe = %d, erwartet 0", n)
	}
	for _, r := range res.routes() {
		if r == copyRouteRemote || r == copyRouteServer {
			t.Errorf("Weg-Folge %v enthält einen Direktweg", res.routes())
		}
	}
}

// TestDirectRunLongNamesAndDeepTree prüft Randfälle der Liste: ein langer
// Dateiname (255 Zeichen), Leerzeichen und führender Bindestrich im Namen
// sowie CJK. Alles ist ein einfacher sicherer Name und kommt über rsync an
// (Liste NUL-getrennt, nie über die Kommandozeile).
func TestDirectRunLongNamesAndDeepTree(t *testing.T) {
	f := newDXFixture()
	long := strings.Repeat("a", 255)
	cjk := string(rune(0x6f22)) + string(rune(0x5b57)) + ".txt"
	names := []string{long, "mit leer zeichen.txt", "-minus.txt", cjk}
	for _, n := range names {
		f.srcMem.addFile("/home/a/"+n, "i", 0o644, copyTestTime)
	}
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, names...), nil)
	if res.res.directFiles != len(names) || len(res.res.failures) != 0 {
		t.Fatalf("directFiles/Fehler = %d/%v, erwartet %d/keine", res.res.directFiles, res.res.failures, len(names))
	}
	calls := f.src.rsyncCalls()
	if len(calls) != 1 || len(calls[0].list) != len(names) {
		t.Fatalf("rsync-Aufrufe/Liste = %+v, erwartet einer mit %d Namen", calls, len(names))
	}
	for _, n := range names {
		if !dxHas(f.dstMem, path.Join("/srv/b", n)) {
			t.Errorf("%q fehlt am Ziel", n)
		}
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunErrorsAreWrapped prüft, dass ein fremder Fehler von directRun
// (kein Exit-Code, z. B. Verbindungsabriss) nicht als „nichts lief“ gilt:
// Die Gegenprobe entscheidet, hier stimmt alles - und der Fehlertext kommt
// bereinigt ins Log.
func TestDirectRunErrorsAreWrapped(t *testing.T) {
	f := newDXFixture()
	f.src.rsyncErr = errors.New("verbindung\x1b[31m weg")
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
	if res.res.directReason == directGuardFailed {
		t.Errorf("directReason = directGuardFailed, erwartet kein Ausfall bei einem Verbindungsfehler")
	}
	if res.res.directFiles != 5 {
		t.Errorf("directFiles = %d, erwartet 5 (Gegenprobe zählt)", res.res.directFiles)
	}
	for _, line := range f.log.all() {
		if strings.ContainsRune(line, 0x1b) {
			t.Errorf("Logzeile enthält ESC: %q", line)
		}
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunPlanFinishedOnce prüft, dass der Plan nach dem Lauf genau
// einmal aufgeräumt ist: Auftragsordner weg, eigene Verbindung zu Server 1
// (ownConn) geschlossen; ein zweites discard ändert nichts (kein Absturz).
func TestDirectRunPlanFinishedOnce(t *testing.T) {
	f := newDXFixture()
	plan := f.plan(t, directModeRemote)
	plan.ownConn = true
	_ = dxRunCopy(t, context.Background(), f.request(plan, "notiz.txt"), nil)
	dxJobGone(t, f.srcMem, plan)
	dxWait(t, "eigene Verbindung geschlossen", func() bool { return f.src.closed.Load() })
	plan.discard()
	plan.discard()
	time.Sleep(10 * time.Millisecond)
}

// TestDirectRunReachProbeFailureGoesLocal prüft die Probeverbindung nach „j“
// (Sicherheitsfix 2026-12-08): Lehnt sshd die Weiterleitung ab, ist die
// Freigabe belegt oder erreicht Server 1 den Server 2 nicht, läuft rsync NIE;
// alles geht über lokal und kommt an, das Ergebnis nennt den Grund, das Log
// die bereinigte Einzelheit, der Auftragsordner wird aufgeräumt.
func TestDirectRunReachProbeFailureGoesLocal(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		stderr string
		reason directReason
	}{
		{"Weiterleitung abgelehnt", ErrAgentForwardingDenied, "", directForwardDenied},
		{"Freigabe belegt", ErrAgentGrantBusy, "", directForwardDenied},
		{"Freigabe geschlossen", ErrRestrictedAgentClosed, "", directForwardDenied},
		{"Server 2 unerreichbar", dxExit(255), "ssh: connect to host 10.0.0.2 port 22: Connection refused\r\nHost key verification failed.\x1b[31m\n", directProbeFailed},
		{"Anmeldung abgelehnt", dxExit(1), "Permission denied (publickey).\n", directProbeFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDXFixture()
			f.src.reachErr, f.src.reachStderr = tc.err, tc.stderr
			plan := f.plan(t, directModeRemote)
			res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
			if n := len(f.src.rsyncCalls()); n != 0 {
				t.Errorf("rsync-Aufrufe = %d, erwartet 0 nach gescheiterter Probe", n)
			}
			if res.res.directReason != tc.reason || res.res.directFiles != 0 || res.res.directInterrupted {
				t.Errorf("directReason/directFiles/interrupted = %v/%d/%v, erwartet %v/0/false", res.res.directReason, res.res.directFiles, res.res.directInterrupted, tc.reason)
			}
			if res.res.files != 5 || len(res.res.failures) != 0 || res.res.cancelled {
				t.Errorf("files/Fehler/abgebrochen = %d/%v/%v, erwartet 5/keine/false", res.res.files, res.res.failures, res.res.cancelled)
			}
			if got, ok := f.dstMem.content("/srv/b/projekt/lib/x.go"); !ok || got != "x" {
				t.Errorf("x.go = %q (da: %v), erwartet über lokal kopiert", got, ok)
			}
			if lines := f.log.containing(directReasonLog(tc.reason)); len(lines) != 1 {
				t.Errorf("Logzeilen mit %q: %v, erwartet genau eine", directReasonLog(tc.reason), lines)
			}
			for _, line := range f.log.all() {
				if strings.ContainsAny(line, "\x1b\r\n") {
					t.Errorf("Logzeile enthält Steuerzeichen: %q", line)
				}
			}
			if res.lastRoute() != copyRouteLocal {
				t.Errorf("letzter Weg = %v, erwartet copyRouteLocal", res.lastRoute())
			}
			dxJobGone(t, f.srcMem, plan)
		})
	}
}

// TestDirectRunEscDuringReachProbe prüft Esc während der Probeverbindung:
// Der Vorgang ist abgebrochen, aber NICHT als „während rsync“ (es lief nie
// rsync, also kein directInterrupted), nichts wird kopiert oder gelöscht, und
// der Auftragsordner verschwindet.
func TestDirectRunEscDuringReachProbe(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprintf("move=%v", move), func(t *testing.T) {
			f := newDXFixture()
			started := make(chan struct{})
			f.src.handler = func(ctx context.Context, command string, input []byte, opts directRunOptions) (bool, error) {
				if command != directReachCommand {
					return false, nil
				}
				close(started)
				<-ctx.Done()
				return true, context.Cause(ctx)
			}
			plan := f.plan(t, directModeRemote)
			req := f.request(plan, "projekt", "notiz.txt")
			req.move = move
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				<-started
				cancel()
			}()
			res := dxRunCopy(t, ctx, req, nil)
			if !res.res.cancelled || res.res.directInterrupted {
				t.Errorf("cancelled/directInterrupted = %v/%v, erwartet true/false", res.res.cancelled, res.res.directInterrupted)
			}
			if n := len(f.src.rsyncCalls()); n != 0 {
				t.Errorf("rsync-Aufrufe = %d, erwartet 0", n)
			}
			// Der Abbruch ist kein Fehlschlag der Probe: kein Grund, keine Logzeile dazu
			if res.res.directReason != directOK {
				t.Errorf("directReason = %v, erwartet directOK (Esc ist keine fehlgeschlagene Probe)", res.res.directReason)
			}
			for _, r := range []directReason{directProbeFailed, directForwardDenied} {
				if lines := f.log.containing(directReasonLog(r)); len(lines) != 0 {
					t.Errorf("Logzeilen zu %v nach Esc: %v", r, lines)
				}
			}
			if dxHas(f.dstMem, "/srv/b/notiz.txt") || res.res.files != 0 {
				t.Errorf("nach Esc kopiert: Ziel %v, files %d", dxHas(f.dstMem, "/srv/b/notiz.txt"), res.res.files)
			}
			if !dxHas(f.srcMem, "/home/a/notiz.txt") || !dxHas(f.srcMem, "/home/a/projekt/main.go") {
				t.Errorf("Quelle nach Esc verändert")
			}
			dxJobGone(t, f.srcMem, plan)
		})
	}
}

// TestDirectRunTargetPatternGoesLocal prüft die zweite Sicherung gegen
// Musterzeichen im Zielpfad (Sicherheitsfix 2026-12-08): Selbst wenn die
// Vorprüfung sie nicht ablehnte, startet bei Server 1 -> Server 2 weder die
// Probe noch rsync; alles läuft über lokal in den Ordner mit dem
// Sonderzeichen im Namen. Bei gleichem Konto sind die Zeichen harmlos (der
// Pfad geht nur lokal durch den Server, kein zweiter rsync löst ihn auf).
func TestDirectRunTargetPatternGoesLocal(t *testing.T) {
	for _, dir := range []string{"/srv/b*", "/srv/b?", "/srv/[b]", "/srv/b\\x", "/srv/a*/b", "/srv/b/Season [1]"} {
		t.Run(dir, func(t *testing.T) {
			f := newDXFixture()
			f.dstMem.mkdirAll(dir)
			plan := f.plan(t, directModeRemote)
			req := f.request(plan, "notiz.txt")
			req.dstDir = dir
			plan.dstDir = dir // der Plan gehört zum Auftrag (directPlan.matches)
			res := dxRunCopy(t, context.Background(), req, nil)
			if len(f.src.callList()) != 0 {
				t.Errorf("Server 1 führte Befehle aus: %+v", f.src.callList())
			}
			if res.res.directReason != directTargetPattern || res.res.directFiles != 0 || res.res.files != 1 {
				t.Errorf("directReason/directFiles/files = %v/%d/%d, erwartet directTargetPattern/0/1", res.res.directReason, res.res.directFiles, res.res.files)
			}
			if got, ok := f.dstMem.content(path.Join(dir, "notiz.txt")); !ok || got != "hallo" {
				t.Errorf("notiz.txt in %s = %q (da: %v), erwartet über lokal kopiert", dir, got, ok)
			}
			if lines := f.log.containing(directReasonLog(directTargetPattern)); len(lines) != 1 {
				t.Errorf("Logzeilen = %v, erwartet genau eine mit dem Grund", lines)
			}
			dxJobGone(t, f.srcMem, plan)
		})
	}

	// Gleiches Konto: Musterzeichen sind kein Hindernis
	mem := newCopySource()
	mem.addDir("/home/a/ziel*", 0o755)
	srv := newDXServer(mem, nil)
	logs := &dxLog{}
	job, err := createDirectJobDir(srv, mem.home)
	if err != nil {
		t.Fatal(err)
	}
	plan := &directPlan{mode: directModeServer, server: srv, jobDir: job, srcBase: "/home/a", srcDir: "/home/a", dstDir: "/home/a/ziel*", logf: logs.add}
	req := copyRequest{src: srv, dst: srv, srcDir: "/home/a", dstDir: "/home/a/ziel*", names: []string{"notiz.txt"},
		sameHost: true, sameAccount: true, direct: plan, logf: logs.add}
	res := dxRunCopy(t, context.Background(), req, nil)
	if res.res.directFiles != 1 || res.res.directReason == directTargetPattern {
		t.Errorf("gleiches Konto: directFiles/directReason = %d/%v, erwartet 1 direkt", res.res.directFiles, res.res.directReason)
	}
	dxJobGone(t, mem, plan)
}
