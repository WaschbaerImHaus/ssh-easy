// Paket main - Tests: Massenbefehle (rm, mkdir) gegen den SSH/SFTP-Server im
// Testprozess (Build 92)
//
// Der Server aus filemanager_sftpfs_test.go erkennt die festen Befehle exakt
// (Prüfung, KILL-Prüfung, rm, mkdir, find). Die Prüfung liefert eine wählbare
// Ausgabe (GNU, uutils, BusyBox, Cygwin) oder hängt; die KILL-Prüfung endet
// wahlweise auf KILL, gar nicht, sofort, mit TERM, ...; rm und mkdir laufen
// wirklich mit /bin/sh und xargs, aber nur für Pfade unterhalb des
// Testverzeichnisses. Modi: hängt, Exit 1 ohne Ausführung, Exit 1 nach
// Ausführung, stderr mit Steuerzeichen bei Exit 0.
//
// Beim Löschen läuft vor dem ersten echten rm einer Verbindung ein Vorab-Lauf
// (rm nur mit einer Prüfdatei); der Server sieht darum je erstem Löschen zwei
// rm-Aufrufe, danach einen. Der letzte Pfad jedes rm-Aufrufs ist die Prüfdatei.
//
// Geprüft wird der ganze Weg über sftpFS: bulkAvailable, probeBulk, execFixed,
// runBulk, dazu runDelete und runCopy. Tests, die rm oder mkdir wirklich
// brauchen, werden ohne GNU rm bzw. xargs übersprungen. Hintergrund-Goroutinen
// (Prüfung, Exec-Kanäle) werden vor dem Zurücksetzen der Paketvariablen
// abgewartet.
//
// @author Kurt Ingwer
// @date   2026-12-01 19:52
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// bulkBackgroundMarks sind die Namen der Goroutinen, die Massenbefehle im
// Hintergrund hinterlassen können (Prüfung, Exec-Kanal samt KILL).
//
// "bulkAvailable.func1" ist die Goroutine der Prüfung, bevor sie zum ersten
// Mal gelaufen ist (noch ohne probeBulk im Stack): Ohne diese Marke läse sie
// bulkProbeTimeout womöglich erst nach dem Zurücksetzen (Rennen unter -race).
//
// Dazu kommt das Entfernen der Prüfdatei nach Esc (removeBulkProbe, auch in
// den Hüllen der "go"-Anweisungen von bulkDelete und verifyBulkTree).
var bulkBackgroundMarks = []string{"execFixed", "probeBulk", "bulkAvailable.func1", "removeBulkProbe", "bulkDelete.gowrap", "verifyBulkTree.gowrap"}

// bulkBackground zählt diese Goroutinen.
func bulkBackground() int { return budgetBackgroundCount(bulkBackgroundMarks...) }

// bulkSetup sichert die Paketvariablen der Massenbefehle und wartet im
// Aufräumen, bis keine Hintergrund-Goroutine mehr läuft, BEVOR die Variablen
// zurückgeschrieben werden. Zuerst aufrufen: t.Cleanup läuft rückwärts, alle
// später angemeldeten Aufräumer (Verbindung schließen) laufen davor.
func bulkSetup(t *testing.T) {
	t.Helper()
	sftpWaitUntil(5*time.Second, func() bool { return bulkBackground() == 0 })
	baseline := bulkBackground()
	bulkKeepVars(t)
	t.Cleanup(func() {
		if !sftpWaitUntil(10*time.Second, func() bool { return bulkBackground() <= baseline }) {
			t.Errorf("Hintergrund-Goroutinen noch aktiv: %d (vorher %d)", bulkBackground(), baseline)
		}
	})
}

// bulkRequireGNU überspringt den Test ohne GNU rm und xargs (die Befehle
// laufen wirklich im Testserver).
func bulkRequireGNU(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("xargs"); err != nil {
		t.Skip("xargs nicht gefunden")
	}
	out, err := exec.Command("rm", "--version").Output()
	if err != nil || !strings.HasPrefix(string(out), "rm (GNU coreutils)") {
		t.Skip("rm nicht aus GNU coreutils")
	}
}

// bulkServer ist ein Testserver mit verbundenem sftpFS und einem Arbeitsordner.
type bulkServer struct {
	srv  *sftpTestServer
	fsys *sftpFS
	// win ist ein leerer Ordner im Testverzeichnis des Servers
	win string
}

// newBulkServer startet Server und Verbindung (ohne Keepalive-Rauschen).
func newBulkServer(t *testing.T) *bulkServer {
	t.Helper()
	bulkRequireGNU(t)
	bulkSetup(t)
	srv := startSFTPTestServer(t)
	// Läuft NACH dem Schließen der Verbindung (früher angemeldet als dialSFTPFS)
	// und stellt die Ordnung her, die der Rennen-Wächter braucht: Die Prüfung
	// liest bulkProbeTimeout in einer eigenen Goroutine. Wer wartet, bis sie
	// fertig ist (once, done), sieht ihr Lesen vor dem Zurücksetzen der Variable;
	// das Zählen der Goroutinen allein stellt für den Wächter keine Ordnung her.
	var fsys *sftpFS
	t.Cleanup(func() {
		if fsys == nil {
			return
		}
		fsys.bulk.once.Do(func() {})
		if fsys.bulk.done != nil {
			<-fsys.bulk.done
		}
	})
	fsys, _ = dialSFTPFS(t, srv, time.Hour, time.Hour)
	win := filepath.Join(srv.root, "win")
	if err := os.MkdirAll(win, 0o755); err != nil {
		t.Fatal(err)
	}
	return &bulkServer{srv: srv, fsys: fsys, win: win}
}

// bulkWrite legt eine Datei samt Verzeichnissen an.
func bulkWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// bulkExists meldet, ob der Pfad (ohne Links zu folgen) existiert.
func bulkExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// deleteNames löscht per runDelete im Ordner win des Servers (nur aus der
// Test-Goroutine; hängt der Lauf, bricht der Test ab).
func (b *bulkServer) deleteNames(t *testing.T, ctx context.Context, names ...string) (deleteResult, *budgetLog) {
	t.Helper()
	return bulkDeleteRunIn(t, ctx, b.fsys, filepath.ToSlash(b.win), names...)
}

// deleteNamesErr wie deleteNames, aber ohne t.Fatal und damit aus jeder
// Goroutine nutzbar (ok = false: der Lauf hing, t.Errorf ist gemeldet).
func (b *bulkServer) deleteNamesErr(t *testing.T, ctx context.Context, names ...string) (deleteResult, *budgetLog, bool) {
	t.Helper()
	return bulkDeleteRunInErr(t, ctx, b.fsys, filepath.ToSlash(b.win), names...)
}

// copyTree kopiert den Baum "baum" mit n Verzeichnissen aus einem memFS in den
// Ordner dst des Servers und liefert Ergebnis, Protokoll und die relativen Namen.
func (b *bulkServer) copyTree(t *testing.T, n int, dst string) (copyResult, *budgetLog, []string) {
	t.Helper()
	src := newMemFS("/home/a")
	rels := addDirBatchTree(src, "/home/a/baum", n)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	res, lg := bulkCopyRun(t, context.Background(), src, b.fsys, filepath.ToSlash(dst), false, "baum")
	return res, lg, rels
}

// assertRealTree prüft den echten Zielbaum (Rechte wie in der Quelle, Inhalt).
func assertRealTree(t *testing.T, label, dstRoot string, rels []string) {
	t.Helper()
	st, err := os.Stat(dstRoot)
	if err != nil || st.Mode().Perm() != 0o750 {
		t.Errorf("%s: Wurzel %s: %v, %v", label, dstRoot, st, err)
	}
	for i, rel := range rels {
		p := filepath.Join(dstRoot, rel)
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() {
			t.Errorf("%s: %s: %v", label, rel, err)
			continue
		}
		if want := dirBatchModes[i%len(dirBatchModes)]; st.Mode().Perm() != want {
			t.Errorf("%s: Rechte von %s = %o, erwartet %o", label, rel, st.Mode().Perm(), want)
		}
		if got, err := os.ReadFile(filepath.Join(p, "datei.txt")); err != nil || string(got) != "inhalt:"+rel {
			t.Errorf("%s: %s/datei.txt = %q, %v", label, rel, got, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dstRoot, "wurzel.txt")); err != nil || string(got) != "wurzel" {
		t.Errorf("%s: wurzel.txt = %q, %v", label, got, err)
	}
}

// logLines zählt die Protokollzeilen mit dem Text.
func logLines(lg *budgetLog, sub string) int {
	n := 0
	for _, l := range strings.Split(lg.text(), "\n") {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// TestSFTPFSBulkDeleteRealTree - (a) Echtes Löschen: Ein Baum mit Unterordnern,
// einer Datei mit führendem "-" und einem Symlink NACH AUSSEN darin, dazu eine
// Datei und ein Symlink auf oberster Ebene. Der Server sieht ZWEI rm-Aufrufe:
// den Vorab-Lauf (nur die Prüfdatei) und den echten rm, der die echten Einträge
// in der Reihenfolge der Namen löscht (nie der oberste Symlink) und die
// Prüfdatei als LETZTEN Pfad trägt. Beide Prüfdateien liegen im Fensterordner,
// sind beim Start des Befehls leer und 0600 und danach weg. Beide Symlinks
// verschwinden als Links, das Ziel außerhalb und seine Datei bleiben. Je eine
// Prüfung und KILL-Prüfung, kein mkdir.
func TestSFTPFSBulkDeleteRealTree(t *testing.T) {
	b := newBulkServer(t)
	outside := t.TempDir()
	bulkWrite(t, filepath.Join(outside, "wichtig.txt"), "bleibt")
	bulkWrite(t, filepath.Join(b.win, "baum", "a.txt"), "a")
	bulkWrite(t, filepath.Join(b.win, "baum", "unten", "b.txt"), "b")
	bulkWrite(t, filepath.Join(b.win, "baum", "unten", "tief", "-rf"), "c")
	if err := os.Symlink(outside, filepath.Join(b.win, "baum", "hinaus")); err != nil {
		t.Fatal(err)
	}
	bulkWrite(t, filepath.Join(b.win, "datei.txt"), "d")
	bulkWrite(t, filepath.Join(b.win, "-n"), "e")
	if err := os.Symlink(outside, filepath.Join(b.win, "lnk")); err != nil {
		t.Fatal(err)
	}
	result, lg := b.deleteNames(t, context.Background(), "baum", "datei.txt", "lnk", "-n")
	if len(result.failures) != 0 || result.cancelled {
		t.Fatalf("Fehler: %s", failureErrors(result.failures))
	}
	for _, name := range []string{"baum", "datei.txt", "lnk", "-n"} {
		if bulkExists(filepath.Join(b.win, name)) {
			t.Errorf("%s noch da", name)
		}
	}
	if got, err := os.ReadFile(filepath.Join(outside, "wichtig.txt")); err != nil || string(got) != "bleibt" {
		t.Errorf("Ziel des Symlinks angetastet: %q, %v", got, err)
	}
	if result.bulk != 3 {
		t.Errorf("bulk = %d, erwartet 3 (baum, datei.txt, -n; der Symlink ging über SFTP)", result.bulk)
	}
	if want := []string{"baum", "datei.txt", "lnk", "-n"}; !reflect.DeepEqual(result.deletedNames, want) {
		t.Errorf("deletedNames = %q", result.deletedNames)
	}
	runs := b.srv.bulkRunsOf(bulkRemoveCommand)
	if len(runs) != 2 || runs[0].refused || runs[1].refused {
		t.Fatalf("rm-Aufrufe = %+v, erwartet Vorab-Lauf und echter Lauf", runs)
	}
	w := filepath.ToSlash(b.win)
	pre, actual := runs[0], runs[1]
	if len(pre.paths) != 1 || !isBulkProbePath(pre.paths[0]) || path.Dir(pre.paths[0]) != w {
		t.Errorf("Vorab-Lauf: Pfade %q, erwartet nur die Prüfdatei in %s", pre.paths, w)
	}
	list, probe, ok := splitProbe(actual.paths)
	if !ok || path.Dir(probe) != w {
		t.Fatalf("echter Lauf: letzter Pfad ist keine Prüfdatei in %s: %q", w, actual.paths)
	}
	if want := []string{w + "/baum", w + "/datei.txt", w + "/-n"}; !reflect.DeepEqual(list, want) {
		t.Errorf("Pfade an rm = %q, erwartet %q", list, want)
	}
	if len(pre.paths) == 1 && probe == pre.paths[0] {
		t.Error("Vorab-Lauf und echter Lauf nutzen dieselbe Prüfdatei")
	}
	for _, r := range runs {
		if !r.lastFound || r.lastMode != 0o600 || r.lastSize != 0 {
			t.Errorf("Prüfdatei beim Start von rm: gefunden %v, Rechte %v, Größe %d - erwartet leere reguläre Datei 0600", r.lastFound, r.lastMode, r.lastSize)
		}
	}
	for _, p := range []string{pre.paths[0], probe} {
		if bulkExists(p) {
			t.Errorf("Prüfdatei %s geblieben", p)
		}
	}
	if n := b.srv.probeCount.Load(); n != 1 {
		t.Errorf("%d Prüfungen, erwartet 1", n)
	}
	if n := b.srv.killProbeCount.Load(); n != 1 {
		t.Errorf("%d KILL-Prüfungen, erwartet 1", n)
	}
	if n := len(b.srv.bulkRunsOf(bulkMkdirCommand)); n != 0 {
		t.Errorf("%d mkdir-Aufrufe beim Löschen", n)
	}
	if !lg.has("rm für 3 Einträge") || logLines(lg, "Massenbefehle per Exec an") != 1 || logLines(lg, "KILL-Prüfung bestanden") != 1 {
		t.Errorf("Protokoll: %q", lg.text())
	}
}

// TestSFTPFSBulkDeleteSecondDeleteSkipsProbe - (h) Ein zweites Löschen auf
// derselben Verbindung prüft nicht noch einmal (Ergebnis gemerkt, Hinweis nur
// einmal im Protokoll) und wiederholt auch den Vorab-Lauf nicht (sftpFS merkt
// den bestandenen Vorab-Lauf): Es gibt 3 rm-Aufrufe (Vorab-Lauf + echter Lauf,
// dann nur ein echter Lauf) und genau eine KILL-Prüfung; ein Kopieren danach
// auch keine neue Prüfung.
func TestSFTPFSBulkDeleteSecondDeleteSkipsProbe(t *testing.T) {
	b := newBulkServer(t)
	bulkWrite(t, filepath.Join(b.win, "eins", "x.txt"), "1")
	bulkWrite(t, filepath.Join(b.win, "zwei", "y.txt"), "2")
	_, lg1 := b.deleteNames(t, context.Background(), "eins")
	res2, lg2 := b.deleteNames(t, context.Background(), "zwei")
	if res2.bulk != 1 || len(res2.failures) != 0 {
		t.Errorf("zweites Löschen: bulk %d, Fehler %s", res2.bulk, failureErrors(res2.failures))
	}
	if n := b.srv.probeCount.Load(); n != 1 {
		t.Errorf("%d Prüfungen nach zwei Löschvorgängen, erwartet 1", n)
	}
	if n := b.srv.killProbeCount.Load(); n != 1 {
		t.Errorf("%d KILL-Prüfungen nach zwei Löschvorgängen, erwartet 1", n)
	}
	runs := b.srv.bulkRunsOf(bulkRemoveCommand)
	if len(runs) != 3 {
		t.Fatalf("%d rm-Aufrufe, erwartet 3 (Vorab-Lauf, echter Lauf, echter Lauf)", len(runs))
	}
	if len(runs[0].paths) != 1 || len(runs[1].paths) != 2 || len(runs[2].paths) != 2 {
		t.Errorf("Pfade je Aufruf: %d, %d, %d - erwartet 1, 2, 2 (Eintrag und Prüfdatei)", len(runs[0].paths), len(runs[1].paths), len(runs[2].paths))
	}
	if logLines(lg1, "Massenbefehle per Exec") != 1 || logLines(lg2, "Massenbefehle per Exec") != 0 {
		t.Errorf("Hinweis nicht genau einmal: %q / %q", lg1.text(), lg2.text())
	}
	if logLines(lg1, "Vorab-Lauf") != 1 || logLines(lg2, "Vorab-Lauf") != 0 {
		t.Errorf("Vorab-Lauf nicht genau einmal gemeldet: %q / %q", lg1.text(), lg2.text())
	}
	res, lg3, rels := b.copyTree(t, 10, filepath.Join(b.win, "ziel"))
	if len(res.failures) != 0 {
		t.Fatalf("Kopieren: %s", failureErrors(res.failures))
	}
	if n := b.srv.probeCount.Load(); n != 1 {
		t.Errorf("%d Prüfungen nach dem Kopieren, erwartet 1", n)
	}
	if lg3.has("Massenbefehle per Exec an") {
		t.Errorf("Hinweis zum dritten Mal: %q", lg3.text())
	}
	assertRealTree(t, "nach Löschen", filepath.Join(b.win, "ziel", "baum"), rels)
}

// TestSFTPFSBulkDeleteLockedDirectoryKeepsTodaysErrors - (b) Ein Verzeichnis ohne
// Rechte im Baum: rm scheitert dort (Exit 1, stderr); danach prüft Lstat, der Baum
// steht noch, und der heutige Weg liefert die Einzelfehler. Verglichen mit einem
// zweiten, identischen Baum bei abgeschaltetem bulkEnabled: dieselben Fehler
// (Pfade und Texte), dieselben gelöschten Namen, dieselben Reste.
func TestSFTPFSBulkDeleteLockedDirectoryKeepsTodaysErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("als root gibt es kein Verzeichnis ohne Rechte")
	}
	b := newBulkServer(t)
	build := func(dir string) {
		bulkWrite(t, filepath.Join(dir, "baum", "frei.txt"), "f")
		bulkWrite(t, filepath.Join(dir, "baum", "unten", "g.txt"), "g")
		bulkWrite(t, filepath.Join(dir, "baum", "gesperrt", "geheim.txt"), "s")
		locked := filepath.Join(dir, "baum", "gesperrt")
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	}
	withBulk, without := filepath.Join(b.win, "mit"), filepath.Join(b.win, "ohne")
	build(withBulk)
	build(without)
	resA, lgA := bulkDeleteRunIn(t, context.Background(), b.fsys, filepath.ToSlash(withBulk), "baum")
	if len(b.srv.bulkRunsOf(bulkRemoveCommand)) != 2 {
		t.Fatalf("rm-Aufrufe = %d, erwartet 2 (Vorab-Lauf und echter Lauf)", len(b.srv.bulkRunsOf(bulkRemoveCommand)))
	}
	bulkEnabled = false
	resB, _ := bulkDeleteRunIn(t, context.Background(), b.fsys, filepath.ToSlash(without), "baum")
	norm := func(r deleteResult, dir string) string {
		return strings.ReplaceAll(failureErrors(r.failures), filepath.ToSlash(dir), "DIR")
	}
	if got, want := norm(resA, withBulk), norm(resB, without); got != want || got == "" {
		t.Errorf("Fehler mit rm %q, ohne rm %q", got, want)
	}
	if resA.bulk != 0 {
		t.Errorf("bulk = %d, erwartet 0 (der Baum steht noch)", resA.bulk)
	}
	if !reflect.DeepEqual(resA.deletedNames, resB.deletedNames) {
		t.Errorf("gelöscht mit rm %q, ohne %q", resA.deletedNames, resB.deletedNames)
	}
	rest := func(dir string) []string {
		var names []string
		entries, _ := os.ReadDir(filepath.Join(dir, "baum"))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		return names
	}
	if !reflect.DeepEqual(rest(withBulk), rest(without)) || !reflect.DeepEqual(rest(without), []string{"gesperrt"}) {
		t.Errorf("Reste mit rm %q, ohne %q, erwartet [gesperrt]", rest(withBulk), rest(without))
	}
	if !lgA.has("rm unvollständig") {
		t.Errorf("Protokoll ohne Hinweis auf den Fehler von rm: %q", lgA.text())
	}
}

// TestSFTPFSBulkDeleteHangingRmEscReturnsQuickly - (c) Der echte rm hängt (der
// Vorab-Lauf lief normal; der Server liest die Pfade, antwortet nie), Esc: Die
// Rückkehr dauert unter einer Sekunde, das Ergebnis ist abgebrochen, nichts wurde
// gelöscht, und im Hintergrund bekommt der rm-Kanal das Signal KILL (und wird
// geschlossen; das KILL der KILL-Prüfung zählt nicht). Die Prüfdatei wird im
// Hintergrund entfernt. Die Verbindung bleibt benutzbar.
func TestSFTPFSBulkDeleteHangingRmEscReturnsQuickly(t *testing.T) {
	b := newBulkServer(t)
	b.srv.bulkMode.Store(int32(sftpBulkHang))
	// Der erste rm (Vorab-Lauf) läuft normal, danach hängt der echte
	b.srv.bulkNormalRuns.Store(1)
	bulkWrite(t, filepath.Join(b.win, "baum", "x.txt"), "x")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan deleteResult, 1)
	go func() {
		// Fremde Goroutine: ...Err meldet per t.Errorf, nie per t.Fatal
		res, _, _ := b.deleteNamesErr(t, ctx, "baum")
		done <- res
	}()
	// Zwei Starts: Vorab-Lauf, dann der echte rm
	for i := 0; i < 2; i++ {
		select {
		case cmd := <-b.srv.bulkStarted:
			if cmd != bulkRemoveCommand {
				t.Fatalf("gestarteter Befehl = %q", cmd)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("rm wurde nicht gestartet (Start %d von 2)", i+1)
		}
	}
	begin := time.Now()
	cancel()
	select {
	case res := <-done:
		if !res.cancelled || len(res.failures) != 0 || res.bulk != 0 {
			t.Errorf("Ergebnis: abgebrochen %v, bulk %d, Fehler %s", res.cancelled, res.bulk, failureErrors(res.failures))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runDelete hängt nach Esc")
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Rückkehr nach Esc dauerte %v", d)
	}
	if !bulkExists(filepath.Join(b.win, "baum", "x.txt")) {
		t.Error("nach Esc gelöscht")
	}
	if !sftpWaitUntil(5*time.Second, func() bool { return contains(b.srv.signalsSeenFor(bulkRemoveCommand), "KILL") }) {
		t.Errorf("rm-Kanal bekam kein KILL: %q", b.srv.signalsSeenFor(bulkRemoveCommand))
	}
	// Die Prüfdatei des echten Laufs wird im Hintergrund entfernt
	if !sftpWaitUntil(5*time.Second, func() bool { return !bulkHasProbe(b.win) }) {
		t.Error("Prüfdatei nach Esc nicht entfernt")
	}
	if _, err := b.fsys.Lstat(filepath.ToSlash(b.win)); err != nil {
		t.Errorf("Verbindung nach Esc unbrauchbar: %v", err)
	}
}

// bulkHasProbe meldet, ob im Ordner eine Prüfdatei liegt.
func bulkHasProbe(dir string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), copyProbePrefix) {
			return true
		}
	}
	return false
}

// contains meldet, ob die Liste den Wert enthält.
func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// TestSFTPFSBulkDeleteEscDuringHangingProbe - Hängt die Prüfung und kommt Esc, ist
// das Löschen sofort abgebrochen (die Prüfung läuft im Hintergrund weiter und
// endet mit ihrem Zeitlimit), nichts wurde gelöscht, es gibt keinen rm-Aufruf.
func TestSFTPFSBulkDeleteEscDuringHangingProbe(t *testing.T) {
	b := newBulkServer(t)
	bulkProbeTimeout = 2 * time.Second
	b.srv.probeHang.Store(true)
	bulkWrite(t, filepath.Join(b.win, "baum", "x.txt"), "x")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan deleteResult, 1)
	go func() {
		// Fremde Goroutine: ...Err meldet per t.Errorf, nie per t.Fatal
		res, _, _ := b.deleteNamesErr(t, ctx, "baum")
		done <- res
	}()
	if !sftpWaitUntil(5*time.Second, func() bool { return b.srv.probeCount.Load() == 1 }) {
		t.Fatal("Prüfung nicht gestartet")
	}
	begin := time.Now()
	cancel()
	select {
	case res := <-done:
		if !res.cancelled {
			t.Error("nicht als abgebrochen gemeldet")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runDelete hängt nach Esc")
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Rückkehr nach Esc dauerte %v", d)
	}
	if n := len(b.srv.bulkRunsOf("")); n != 0 {
		t.Errorf("%d Massenbefehle trotz Esc in der Prüfung", n)
	}
	if !bulkExists(filepath.Join(b.win, "baum", "x.txt")) {
		t.Error("nach Esc gelöscht")
	}
}

// TestSFTPFSBulkHangingProbeFallsBackToSFTP - (d) Die Prüfung hängt (kein Ende,
// bulkProbeTimeout verkürzt): Nach dem Zeitlimit läuft alles über SFTP
// vollständig (Löschen und Kopieren, kein rm, kein mkdir), das Protokoll hat
// GENAU eine Zeile zur Prüfung, und weder das zweite Löschen noch das Kopieren
// prüfen oder melden noch einmal.
func TestSFTPFSBulkHangingProbeFallsBackToSFTP(t *testing.T) {
	b := newBulkServer(t)
	bulkProbeTimeout = 300 * time.Millisecond
	b.srv.probeHang.Store(true)
	bulkWrite(t, filepath.Join(b.win, "baum", "unten", "x.txt"), "x")
	bulkWrite(t, filepath.Join(b.win, "zwei", "y.txt"), "y")
	begin := time.Now()
	res, lg := b.deleteNames(t, context.Background(), "baum")
	if d := time.Since(begin); d < 250*time.Millisecond || d > 8*time.Second {
		t.Errorf("Löschen dauerte %v, erwartet etwa das Zeitlimit der Prüfung", d)
	}
	if len(res.failures) != 0 || res.bulk != 0 || bulkExists(filepath.Join(b.win, "baum")) {
		t.Errorf("bulk %d, Fehler %s, Baum da: %v", res.bulk, failureErrors(res.failures), bulkExists(filepath.Join(b.win, "baum")))
	}
	if n := logLines(lg, "Massenbefehle per Exec aus"); n != 1 {
		t.Errorf("%d Protokollzeilen zur Prüfung, erwartet genau 1: %q", n, lg.text())
	}
	if !lg.has("deadline") {
		t.Errorf("Zeile ohne Grund (Zeitlimit): %q", lg.text())
	}
	res2, lg2 := b.deleteNames(t, context.Background(), "zwei")
	if len(res2.failures) != 0 || bulkExists(filepath.Join(b.win, "zwei")) {
		t.Errorf("zweites Löschen: Fehler %s", failureErrors(res2.failures))
	}
	cp, lg3, rels := b.copyTree(t, 10, filepath.Join(b.win, "ziel"))
	if len(cp.failures) != 0 {
		t.Fatalf("Kopieren: %s", failureErrors(cp.failures))
	}
	assertRealTree(t, "SFTP-Weg", filepath.Join(b.win, "ziel", "baum"), rels)
	if logLines(lg2, "Massenbefehle per Exec") != 0 || logLines(lg3, "Massenbefehle per Exec") != 0 {
		t.Errorf("Hinweis wiederholt: %q / %q", lg2.text(), lg3.text())
	}
	if n := b.srv.probeCount.Load(); n != 1 {
		t.Errorf("%d Prüfungen, erwartet 1", n)
	}
	if n := len(b.srv.bulkRunsOf("")); n != 0 {
		t.Errorf("%d Massenbefehle trotz hängender Prüfung", n)
	}
}

// TestSFTPFSBulkMkdirRealTree - (e) Echtes mkdir: Ein Baum mit 12 Verzeichnissen
// (Nicht-ASCII-Name, Verschachtelung) kommt per EINEM mkdir-Befehl an, Eltern vor
// Kindern, ohne X; Dateien und Inhalte stimmen, und die Rechte am Ende sind die
// der Quelle (nicht 0700 vom Anlegen, unabhängig von der umask des Servers).
func TestSFTPFSBulkMkdirRealTree(t *testing.T) {
	b := newBulkServer(t)
	res, lg, rels := b.copyTree(t, 12, filepath.Join(b.win, "ziel"))
	if len(res.failures) != 0 || res.cancelled {
		t.Fatalf("Fehler: %s", failureErrors(res.failures))
	}
	runs := b.srv.bulkRunsOf(bulkMkdirCommand)
	if len(runs) != 1 || runs[0].refused || len(runs[0].paths) != 12 {
		t.Fatalf("mkdir-Aufrufe = %+v", runs)
	}
	assertParentsFirst(t, runs[0].paths, filepath.ToSlash(filepath.Join(b.win, "ziel", "baum")))
	assertRealTree(t, "echt", filepath.Join(b.win, "ziel", "baum"), rels)
	if n := len(b.srv.bulkRunsOf(bulkRemoveCommand)); n != 0 {
		t.Errorf("%d rm-Aufrufe beim Kopieren", n)
	}
	if !lg.has("mkdir für 12 Verzeichnisse") {
		t.Errorf("Protokoll: %q", lg.text())
	}
}

// TestSFTPFSBulkMkdirFallbackModes - (f) Rückfall in allen Fehlermodi des
// Servers: "Exit 1 ohne Ausführung" (nichts angelegt), "Exit 1 nach Ausführung"
// (alles angelegt, aber Fehler gemeldet) und stderr bei Exit 0 mit
// Steuerzeichen (nichts angelegt). Immer: alles da, keine Fehler, Rechte wie in
// der Quelle; der Befehl lief genau einmal; das Protokoll nennt den Rückfall,
// ohne Steuerzeichen vom Server.
func TestSFTPFSBulkMkdirFallbackModes(t *testing.T) {
	for _, c := range []struct {
		name string
		mode sftpBulkMode
	}{
		{"Exit 1 ohne Ausführung", sftpBulkFailBefore},
		{"Exit 1 nach Ausführung", sftpBulkFailAfter},
		{"stderr bei Exit 0", sftpBulkStderr},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBulkServer(t)
			b.srv.bulkMode.Store(int32(c.mode))
			res, lg, rels := b.copyTree(t, 12, filepath.Join(b.win, "ziel"))
			if len(res.failures) != 0 || res.cancelled {
				t.Fatalf("Fehler: %s", failureErrors(res.failures))
			}
			if n := len(b.srv.bulkRunsOf(bulkMkdirCommand)); n != 1 {
				t.Errorf("mkdir-Aufrufe = %d, erwartet 1", n)
			}
			assertRealTree(t, c.name, filepath.Join(b.win, "ziel", "baum"), rels)
			if !lg.has("mkdir unvollständig") {
				t.Errorf("Protokoll ohne Rückfall: %q", lg.text())
			}
			if strings.ContainsAny(lg.text(), "\x1b\x07") {
				t.Errorf("Steuerzeichen vom Server im Protokoll: %q", lg.text())
			}
		})
	}
}

// TestSFTPFSBulkDeleteServerNoiseIsNotTrusted - Meldet der Server Exit 0 mit
// stderr (inklusive Steuerzeichen) oder Exit 1 ohne etwas zu löschen, geht das
// Löschen über SFTP vollständig weiter; die Meldung des Servers erscheint nie in
// den Fehlern der Oberfläche und im Protokoll nur bereinigt. Zwei Zeitpunkte:
//   - im ECHTEN Lauf (der Vorab-Lauf lief normal): "rm unvollständig", Rest über
//     SFTP; die liegen gebliebene Prüfdatei wird entfernt;
//   - schon im Vorab-Lauf: Er besteht nicht (die Prüfdatei ist noch da), also gibt
//     es keinen echten rm-Aufruf (nur einen Aufruf insgesamt), und rm ist für die
//     Verbindung gesperrt (ein zweites Löschen schickt gar nichts mehr).
func TestSFTPFSBulkDeleteServerNoiseIsNotTrusted(t *testing.T) {
	for _, mode := range []sftpBulkMode{sftpBulkStderr, sftpBulkFailBefore} {
		for _, preRunNormal := range []bool{true, false} {
			t.Run(fmt.Sprintf("Modus %d, Vorab-Lauf normal %v", mode, preRunNormal), func(t *testing.T) {
				b := newBulkServer(t)
				b.srv.bulkMode.Store(int32(mode))
				if preRunNormal {
					b.srv.bulkNormalRuns.Store(1)
				}
				bulkWrite(t, filepath.Join(b.win, "baum", "unten", "x.txt"), "x")
				bulkWrite(t, filepath.Join(b.win, "datei.txt"), "d")
				res, lg := b.deleteNames(t, context.Background(), "baum", "datei.txt")
				if len(res.failures) != 0 || res.bulk != 0 {
					t.Errorf("Fehler %s, bulk %d", failureErrors(res.failures), res.bulk)
				}
				if bulkExists(filepath.Join(b.win, "baum")) || bulkExists(filepath.Join(b.win, "datei.txt")) {
					t.Error("nicht über SFTP gelöscht")
				}
				if bulkHasProbe(b.win) {
					t.Error("Prüfdatei geblieben")
				}
				if strings.ContainsAny(lg.text(), "\x1b\x07") {
					t.Errorf("Steuerzeichen vom Server im Protokoll: %q", lg.text())
				}
				want := "rm unvollständig"
				runs := len(b.srv.bulkRunsOf(bulkRemoveCommand))
				if preRunNormal {
					if runs != 2 {
						t.Errorf("%d rm-Aufrufe, erwartet 2 (Vorab-Lauf und echter Lauf)", runs)
					}
				} else {
					want = "Vorab-Lauf: rm sieht nicht nachweislich denselben Baum"
					if runs != 1 {
						t.Errorf("%d rm-Aufrufe, erwartet 1 (nur der gescheiterte Vorab-Lauf)", runs)
					}
					// Gesperrt: ein zweites Löschen schickt keinen rm mehr
					bulkWrite(t, filepath.Join(b.win, "zwei", "y.txt"), "y")
					res2, _ := b.deleteNames(t, context.Background(), "zwei")
					if len(res2.failures) != 0 || bulkExists(filepath.Join(b.win, "zwei")) {
						t.Errorf("zweites Löschen: Fehler %s", failureErrors(res2.failures))
					}
					if n := len(b.srv.bulkRunsOf(bulkRemoveCommand)); n != 1 {
						t.Errorf("%d rm-Aufrufe nach dem zweiten Löschen, erwartet weiter 1 (rm gesperrt)", n)
					}
				}
				if !lg.has(want) {
					t.Errorf("Protokoll ohne %q: %q", want, lg.text())
				}
				for _, name := range res.deletedNames {
					if strings.Contains(name, "boom") {
						t.Errorf("Servertext in den Namen: %q", name)
					}
				}
			})
		}
	}
}

// TestSFTPFSBulkProbeOutputsDecideCommands - Tabelle: Welche Prüfausgabe welche
// Befehle freigibt, am Ende des ganzen Weges. Je Fall wird ein Baum gelöscht und
// ein Baum mit 10 Verzeichnissen kopiert: rm bzw. mkdir laufen nur, wenn die
// Ausgabe sie freigibt (GNU rm; mkdir GNU oder uutils), sonst geht alles über
// SFTP; das Ergebnis ist immer vollständig, es gibt genau eine Prüfung.
// Fälle (g): nur rm frei (GNU rm, BusyBox mkdir) -> F5 ohne mkdir-Befehl; uutils
// rm nicht frei; BusyBox und Cygwin geben nichts frei.
func TestSFTPFSBulkProbeOutputsDecideCommands(t *testing.T) {
	cases := []struct {
		name         string
		probe        string
		wantRm, wanM int
	}{
		{"GNU", sftpProbeGNU, 1, 1},
		{"GNU rm, uutils mkdir (Ubuntu 26.04)", sftpProbeMixed, 1, 1},
		{"nur rm frei (GNU rm, BusyBox mkdir)", sftpProbeRmOnly, 1, 0},
		{"uutils rm nicht frei, mkdir frei", sftpProbeUutils, 0, 1},
		{"BusyBox", sftpProbeBusyBox, 0, 0},
		{"Cygwin", sftpProbeCygwin, 0, 0},
		{"leere Ausgabe", "", 0, 0},
		{"Müll", "\x1b[2J???\n", 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBulkServer(t)
			b.srv.probeOut.Store(c.probe)
			bulkWrite(t, filepath.Join(b.win, "weg", "unten", "x.txt"), "x")
			res, _ := b.deleteNames(t, context.Background(), "weg")
			if len(res.failures) != 0 || bulkExists(filepath.Join(b.win, "weg")) {
				t.Errorf("Löschen: Fehler %s", failureErrors(res.failures))
			}
			cp, _, rels := b.copyTree(t, 10, filepath.Join(b.win, "ziel"))
			if len(cp.failures) != 0 {
				t.Fatalf("Kopieren: %s", failureErrors(cp.failures))
			}
			assertRealTree(t, c.name, filepath.Join(b.win, "ziel", "baum"), rels)
			// Je rm: Vorab-Lauf und echter Lauf
			if got := len(b.srv.bulkRunsOf(bulkRemoveCommand)); got != 2*c.wantRm {
				t.Errorf("rm-Aufrufe = %d, erwartet %d", got, 2*c.wantRm)
			}
			// Die KILL-Prüfung läuft nur, wenn rm in Frage kommt
			if got := int(b.srv.killProbeCount.Load()); got != c.wantRm {
				t.Errorf("KILL-Prüfungen = %d, erwartet %d", got, c.wantRm)
			}
			if got := len(b.srv.bulkRunsOf(bulkMkdirCommand)); got != c.wanM {
				t.Errorf("mkdir-Aufrufe = %d, erwartet %d", got, c.wanM)
			}
			if (c.wantRm == 1) != (res.bulk == 1) {
				t.Errorf("bulk = %d bei rm-Aufrufen %d", res.bulk, c.wantRm)
			}
			if n := b.srv.probeCount.Load(); n != 1 {
				t.Errorf("%d Prüfungen, erwartet 1", n)
			}
		})
	}
}

// TestSFTPFSBulkProbeOutputTooLarge - Eine riesige Prüfausgabe (Server will den
// Speicher füllen oder die Prüfung überlisten) schaltet die Massenbefehle ab,
// auch wenn die gültigen Zeilen darin stehen. Alles läuft über SFTP.
func TestSFTPFSBulkProbeOutputTooLarge(t *testing.T) {
	b := newBulkServer(t)
	b.srv.probeOut.Store(sftpProbeGNU + strings.Repeat("x", 3*bulkMaxProbeOutput) + "\n")
	bulkWrite(t, filepath.Join(b.win, "weg", "x.txt"), "x")
	res, lg := b.deleteNames(t, context.Background(), "weg")
	if len(res.failures) != 0 || res.bulk != 0 || bulkExists(filepath.Join(b.win, "weg")) {
		t.Errorf("bulk %d, Fehler %s", res.bulk, failureErrors(res.failures))
	}
	if !lg.has("Prüfausgabe zu groß") {
		t.Errorf("Protokoll: %q", lg.text())
	}
	if n := len(b.srv.bulkRunsOf("")); n != 0 {
		t.Errorf("%d Massenbefehle trotz zu großer Prüfausgabe", n)
	}
}

// TestSFTPFSBulkDisabledNeverProbes - Mit bulkEnabled = false wird weder geprüft
// noch ein Massenbefehl geschickt; Löschen und Kopieren laufen über SFTP.
func TestSFTPFSBulkDisabledNeverProbes(t *testing.T) {
	b := newBulkServer(t)
	bulkEnabled = false
	bulkWrite(t, filepath.Join(b.win, "weg", "x.txt"), "x")
	res, _ := b.deleteNames(t, context.Background(), "weg")
	cp, _, rels := b.copyTree(t, 10, filepath.Join(b.win, "ziel"))
	if len(res.failures) != 0 || len(cp.failures) != 0 || bulkExists(filepath.Join(b.win, "weg")) {
		t.Errorf("Fehler %s %s", failureErrors(res.failures), failureErrors(cp.failures))
	}
	assertRealTree(t, "ohne Bündel", filepath.Join(b.win, "ziel", "baum"), rels)
	// Auch direkt am sftpFS (nicht nur über bulkExecerOf): keine Freigabe, keine Prüfung
	for _, cmd := range []bulkCommand{bulkRemoveTree, bulkMakeDirs} {
		if ok, note, err := b.fsys.bulkAvailable(context.Background(), cmd); ok || note != "" || err != nil {
			t.Errorf("bulkAvailable(%d) bei abgeschaltetem Schalter = %v, %q, %v", cmd, ok, note, err)
		}
	}
	if b.srv.probeCount.Load() != 0 || len(b.srv.bulkRunsOf("")) != 0 {
		t.Errorf("Prüfungen %d, Massenbefehle %d", b.srv.probeCount.Load(), len(b.srv.bulkRunsOf("")))
	}
}

// TestSFTPFSBulkShellMetacharactersAreLiteral - Pfade stehen nie im Befehl,
// sondern NUL-getrennt in stdin: Namen mit Shell-Zeichen, führendem "-", Sternen
// und Anführungszeichen werden unverändert angelegt und wieder gelöscht, ohne
// dass etwas ausgeführt wird (Angriff: ein Dateiname wie $(touch ...) oder `...`
// als Befehlseinschleusung, "-rf" als Option, "*" als Platzhalter).
func TestSFTPFSBulkShellMetacharactersAreLiteral(t *testing.T) {
	b := newBulkServer(t)
	// Ein ausgeführter Name würde "PWNED-bulk" im Arbeitsverzeichnis des
	// Testprozesses (dort läuft der Befehl) anlegen
	const marker = "PWNED-bulk"
	odd := []string{
		"$(touch " + marker + ")", "`touch " + marker + "`", "x'y", "x\"y", ";touch " + marker, "-rf", "--", "-", "*", "?",
		"a b", "[a-z]", "~", "x&y", "x|y", "%s", "{}",
	}
	src := newMemFS("/home/a")
	src.addDir("/home/a/baum", 0o750)
	for _, name := range odd {
		src.addFile("/home/a/baum/"+name+"/datei.txt", "i:"+name, 0o644, copyTestTime)
	}
	ziel := filepath.Join(b.win, "ziel")
	if err := os.MkdirAll(ziel, 0o755); err != nil {
		t.Fatal(err)
	}
	res, _ := bulkCopyRun(t, context.Background(), src, b.fsys, filepath.ToSlash(ziel), false, "baum")
	if len(res.failures) != 0 {
		t.Fatalf("Kopieren: %s", failureErrors(res.failures))
	}
	if runs := b.srv.bulkRunsOf(bulkMkdirCommand); len(runs) != 1 || len(runs[0].paths) != len(odd) {
		t.Fatalf("mkdir-Aufrufe = %+v", runs)
	}
	for _, name := range odd {
		got, err := os.ReadFile(filepath.Join(ziel, "baum", name, "datei.txt"))
		if err != nil || string(got) != "i:"+name {
			t.Errorf("%q: %q, %v", name, got, err)
		}
	}
	del, _ := bulkDeleteRunIn(t, context.Background(), b.fsys, filepath.ToSlash(ziel), "baum")
	if len(del.failures) != 0 || del.bulk != 1 || bulkExists(filepath.Join(ziel, "baum")) {
		t.Errorf("Löschen: bulk %d, Fehler %s", del.bulk, failureErrors(del.failures))
	}
	cwd, _ := os.Getwd()
	for _, dir := range []string{cwd, b.srv.root, b.win, ziel} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.Name() == marker {
				t.Errorf("ein Dateiname wurde als Befehl ausgeführt: %s/%s", dir, marker)
				_ = os.Remove(filepath.Join(dir, marker))
			}
		}
	}
}

// TestSFTPFSRunBulkValidatesBeforeSending - runBulk prüft jeden Pfad selbst, bevor
// etwas an den Server geht: ungültige Pfade (Wurzel, relativ, "..", NUL,
// Zeilenumbruch, leere Liste) ergeben errBulkPath, ein unbekannter Befehl
// errBulkUnsupported; der Server sieht keinen einzigen Befehl. Außerdem
// (Sicherheitsnetz des Testservers): Ein gültiger Pfad außerhalb des
// Testverzeichnisses wird vom Server abgelehnt und nichts ausgeführt.
func TestSFTPFSRunBulkValidatesBeforeSending(t *testing.T) {
	b := newBulkServer(t)
	ctx := context.Background()
	for _, paths := range [][]string{nil, {"/"}, {"relativ"}, {b.win + "/../x"}, {b.win + "/a\x00b"}, {b.win + "/a\nb"}, {b.win + "/ok", "/"}} {
		if err := b.fsys.runBulk(ctx, bulkRemoveTree, paths); !errors.Is(err, errBulkPath) {
			t.Errorf("runBulk(%q) = %v, erwartet errBulkPath", paths, err)
		}
		if err := b.fsys.runBulk(ctx, bulkMakeDirs, paths); !errors.Is(err, errBulkPath) {
			t.Errorf("runBulk mkdir(%q) = %v, erwartet errBulkPath", paths, err)
		}
	}
	if err := b.fsys.runBulk(ctx, bulkCommand(9), []string{b.win + "/x"}); !errors.Is(err, errBulkUnsupported) {
		t.Errorf("unbekannter Befehl: %v", err)
	}
	if n := len(b.srv.bulkRunsOf("")); n != 0 {
		t.Errorf("Server sah %d Befehle trotz ungültiger Pfade", n)
	}
	// Gültig aufgebauter Prüfpfad (sonst lehnt schon bulkJobInput ab), aber
	// außerhalb des Testverzeichnisses: nur der Server kann ihn noch ablehnen
	outside := filepath.Join(t.TempDir(), ".ssh-easy-probe-0123456789abcdef.tmp")
	bulkWrite(t, outside, "bleibt")
	err := b.fsys.runBulk(ctx, bulkRemoveTree, []string{filepath.ToSlash(outside)})
	if err == nil {
		t.Error("Pfad außerhalb des Testverzeichnisses: kein Fehler")
	}
	runs := b.srv.bulkRunsOf(bulkRemoveCommand)
	if len(runs) != 1 || !runs[0].refused {
		t.Errorf("Server hat den Pfad nicht abgelehnt: %+v", runs)
	}
	if got, _ := os.ReadFile(outside); string(got) != "bleibt" {
		t.Error("Datei außerhalb gelöscht")
	}
}

// TestSFTPFSBulkCancelledBeforeStart - Ein schon beendeter Kontext öffnet nie
// einen Kanal: runBulk kehrt sofort mit der Ursache zurück, der Server sieht
// nichts (Randfall Esc kurz vor dem Start).
func TestSFTPFSBulkCancelledBeforeStart(t *testing.T) {
	b := newBulkServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opened := b.srv.sessionOpens.Load()
	if err := b.fsys.runBulk(ctx, bulkRemoveTree, []string{filepath.ToSlash(b.win) + "/.ssh-easy-probe-0123456789abcdef.tmp"}); !errors.Is(err, context.Canceled) {
		t.Errorf("runBulk mit beendetem Kontext = %v", err)
	}
	// Es wird nicht einmal ein Kanal geöffnet (Zahl der Session-Kanäle bleibt)
	if sftpWaitUntil(500*time.Millisecond, func() bool { return b.srv.sessionOpens.Load() != opened }) {
		t.Error("für einen beendeten Kontext wurde ein Kanal geöffnet")
	}
	if ok, _, err := b.fsys.bulkAvailable(ctx, bulkRemoveTree); ok || !errors.Is(err, context.Canceled) {
		t.Errorf("bulkAvailable mit beendetem Kontext = %v, %v", ok, err)
	}
	if n := len(b.srv.bulkRunsOf("")); n != 0 {
		t.Errorf("Server sah %d Befehle", n)
	}
}

// TestSFTPServerKnowsCommandsExactly - Der Testserver führt nur die festen Befehle
// aus und erkennt sie exakt: ein Befehl mit demselben Anfang wie rm, mkdir oder
// find, aber anderem Ende, wird mit 127 abgelehnt und nie ausgeführt. So kann der
// Test-Server kein Werkzeug für fremde Befehle werden (Gegenstück zum früheren
// Präfix "sh -c 'LC_ALL=C exec xargs -0 ").
func TestSFTPServerKnowsCommandsExactly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("nur Unix")
	}
	srv := startSFTPTestServer(t)
	fsys, _ := dialSFTPFS(t, srv, time.Hour, time.Hour)
	marker := filepath.Join(srv.root, "AUSGEFUEHRT")
	for _, command := range []string{
		bulkRemoveCommand + " ; touch " + marker,
		strings.TrimSuffix(bulkRemoveCommand, "'") + " /;touch " + marker + "'",
		"sh -c 'LC_ALL=C exec xargs -0 touch'",
		treeListCommand(3) + " ",
		"sh -c 'LC_ALL=C exec xargs -0 -I\"{}\" touch " + marker + "'",
		"touch " + marker,
		"",
	} {
		session, err := fsys.sshClient.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		err = session.Run(command)
		session.Close()
		var exit interface{ ExitStatus() int }
		if !errors.As(err, &exit) || exit.ExitStatus() != 127 {
			t.Errorf("%q: %v, erwartet Exit 127", command, err)
		}
	}
	if bulkExists(marker) {
		t.Error("ein fremder Befehl wurde ausgeführt")
	}
}
