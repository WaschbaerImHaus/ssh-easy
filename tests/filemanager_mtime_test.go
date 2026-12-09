// Paket main - Tests: Änderungszeit beim Kopieren und Verschieben (Build 94)
//
// Nutzermeldung 2026-12-08: „beim kopieren wird nicht die zeit von der datei
// mitgenommen. es steht einfach nur die uhrzeit da zu der die datei kopiert
// wurde.“ Ursachen und Fixes (Produktivcode):
//   - Fehler von Chmod/Chtimes wurden still verworfen (setAttributes liefert
//     sie jetzt, noteAttrFailure zählt sie, logAttrFailures schreibt höchstens
//     zwei Logzeilen, copyResult.attrFailures trägt die Zahl).
//   - Am Ziel schon vorhandene Verzeichnisse (mergedDirs) behielten die Zeit
//     des letzten Schreibens; finishDirs setzt jetzt ihre Zeit (nie die
//     Rechte), ebenenweise von innen nach außen.
//   - Liegen gebliebene Temp-Dateien werden VOR finishDirs gelöscht (jedes
//     Löschen ändert die Zeit des Elternverzeichnisses).
//
// Grundlage ist memFS mit Testuhr: Anlegen, Umbenennen und Löschen setzen die
// Zeit des Elternverzeichnisses, wie ein echtes Dateisystem. Dazu Fehler-
// einstellungen (chmodErr, chtimesErr, onChtimes) und Aufrufzähler (callCount).
//
// Die Oberfläche (Hinweis in der Meldung, Fortschrittsnummer) steht in
// filemanager_mtime_ui_test.go, der Test mit echtem sshd in
// filemanager_mtime_e2e_test.go.
//
// @author Kurt Ingwer
// @date   2026-12-08 16:20
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --- Hilfen ---

// mtLog sammelt die Logzeilen eines Laufs (logf wird aus mehreren
// Goroutinen gerufen).
type mtLog struct {
	mu    sync.Mutex
	lines []string
}

// logf nimmt eine Logzeile entgegen (Signatur von copyRequest.logf).
//
// @param format - Format
// @param args - Werte
func (l *mtLog) logf(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// matching liefert alle Zeilen, die sub enthalten.
//
// @param sub - Suchtext
// @return []string - passende Zeilen
func (l *mtLog) matching(sub string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			out = append(out, line)
		}
	}
	return out
}

// mtTime liefert eine Quellzeit; verschiedene i ergeben verschiedene Zeiten
// (i darf negativ sein: ältere Zeit).
//
// @param i - Nummer
// @return time.Time - Zeit im Jahr 2024
func mtTime(i int) time.Time {
	return time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC).Add(time.Duration(i) * time.Hour)
}

// mtSetDir setzt Rechte und Zeit eines vorhandenen Verzeichnisses.
//
// @param m - Dateisystem
// @param p - Pfad
// @param perm - Rechte
// @param mt - Änderungszeit
func mtSetDir(m *memFS, p string, perm fs.FileMode, mt time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.nodes[p]
	n.mode = fs.ModeDir | perm
	n.modTime = mt
}

// mtNode liefert Rechte und Zeit eines Eintrags (Test schlägt fehl, wenn er fehlt).
//
// @param t - Test
// @param m - Dateisystem
// @param p - Pfad
// @return *memNode - Kopie des Eintrags
func mtNode(t *testing.T, m *memFS, p string) memNode {
	t.Helper()
	n := m.node(p)
	if n == nil {
		t.Fatalf("%s fehlt", p)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return *n
}

// mtReq baut den üblichen Auftrag /home/a -> /srv/b mit Log.
//
// @param src - Quelle
// @param dst - Ziel
// @param lg - Log (nil = keines)
// @param names - zu kopierende Namen
// @return copyRequest - Auftrag
func mtReq(src, dst remoteFS, lg *mtLog, names ...string) copyRequest {
	req := copyRequest{src: src, dst: dst, srcDir: "/home/a", dstDir: "/srv/b", names: names}
	if lg != nil {
		req.logf = lg.logf
	}
	return req
}

// mtOverwriteAll beantwortet jede Rückfrage mit „alle überschreiben“.
//
// @return copyConflictAnswer - Antwort
func mtOverwriteAll(string) copyConflictAnswer { return copyAnswerOverwriteAll }

// mtEqualTime prüft, dass ein Eintrag genau die erwartete Zeit trägt.
//
// @param t - Test
// @param m - Dateisystem
// @param p - Pfad
// @param want - erwartete Zeit
func mtEqualTime(t *testing.T, m *memFS, p string, want time.Time) {
	t.Helper()
	if got := mtNode(t, m, p).modTime; !got.Equal(want) {
		t.Errorf("%s: Zeit %v, erwartet %v", p, got, want)
	}
}

// --- 1: Kopieren in einen vorhandenen Baum ---

// TestCopyIntoExistingTreeKeepsDirTimes - Das Ziel hat a und a/b schon; kopiert
// werden a/b/x.txt und a/c/y.txt. Vorhandene Verzeichnisse (a, a/b) tragen
// danach die Zeit der Quelle (vorher die der letzten Änderung, Nutzermeldung),
// aber ihre Rechte bleiben unverändert: Es sind nicht unsere Verzeichnisse,
// also kein Chmod darauf (Gegenprobe: das neue Verzeichnis a/c bekommt Rechte
// UND Zeit). Eigene Dateien im Ziel bleiben unberührt.
func TestCopyIntoExistingTreeKeepsDirTimes(t *testing.T) {
	src := newMemFS("/home/a")
	src.addFile("/home/a/a/b/x.txt", "x", 0o644, copyTestTime)
	src.addFile("/home/a/a/c/y.txt", "y", 0o644, copyTestTime)
	mtSetDir(src, "/home/a/a", 0o750, mtTime(1))
	mtSetDir(src, "/home/a/a/b", 0o751, mtTime(2))
	mtSetDir(src, "/home/a/a/c", 0o752, mtTime(3))

	dst := newMemFS("/srv/b")
	dst.addFile("/srv/b/a/b/eigen.txt", "bleibt", 0o644, mtTime(-9))
	mtSetDir(dst, "/srv/b/a", 0o711, mtTime(-50))
	mtSetDir(dst, "/srv/b/a/b", 0o711, mtTime(-51))

	lg := &mtLog{}
	res, _ := runCopySync(t, context.Background(), mtReq(src, dst, lg, "a"), noConflicts(t))
	if len(res.failures) != 0 || res.cancelled || res.attrFailures != 0 {
		t.Fatalf("Fehler %v, abgebrochen %v, attrFailures %d", res.failures, res.cancelled, res.attrFailures)
	}
	assertNoTempFiles(t, dst)

	mtEqualTime(t, dst, "/srv/b/a", mtTime(1))
	mtEqualTime(t, dst, "/srv/b/a/b", mtTime(2))
	for _, p := range []string{"/srv/b/a", "/srv/b/a/b"} {
		if perm := mtNode(t, dst, p).mode.Perm(); perm != 0o711 {
			t.Errorf("%s: Rechte %v, erwartet unverändert 0711", p, perm)
		}
		if n := dst.callCount("chmod", p); n != 0 {
			t.Errorf("%s: %d Chmod-Aufrufe auf ein vorhandenes Verzeichnis", p, n)
		}
		if n := dst.callCount("chtimes", p); n != 1 {
			t.Errorf("%s: %d Chtimes-Aufrufe, erwartet genau 1", p, n)
		}
	}
	// Gegenprobe: das neue Verzeichnis bekommt Rechte und Zeit der Quelle
	c := mtNode(t, dst, "/srv/b/a/c")
	if c.mode.Perm() != 0o752 || !c.modTime.Equal(mtTime(3)) {
		t.Errorf("a/c: Rechte %v / Zeit %v, erwartet 0752 / %v", c.mode.Perm(), c.modTime, mtTime(3))
	}
	if got, _ := dst.content("/srv/b/a/b/eigen.txt"); got != "bleibt" {
		t.Error("eigene Datei im Ziel verändert")
	}
	for p, want := range map[string]string{"/srv/b/a/b/x.txt": "x", "/srv/b/a/c/y.txt": "y"} {
		if got, _ := dst.content(p); got != want {
			t.Errorf("%s = %q, erwartet %q", p, got, want)
		}
		mtEqualTime(t, dst, p, copyTestTime)
	}
	if lines := lg.matching("Zeit/Rechte"); len(lines) != 0 {
		t.Errorf("Logzeilen ohne Fehler: %v", lines)
	}
}

// --- 2: F6 abbrechen, dann erneut ---

// TestMoveCancelThenRerunDirTimes - Nutzerfall: F6 in einen teils vorhandenen
// Baum, Esc mittendrin, danach F6 noch einmal. Nach dem Abbruch fasst der Lauf
// vorhandene Verzeichnisse nicht an (ihr Inhalt ist nur teilweise kopiert, die
// Zeit der Quelle wäre irreführend; Esc soll schnell wirken). Der zweite Lauf
// setzt dann Dateizeiten (Quellzeit) und Verzeichniszeiten (Zeit der Quelle
// beim zweiten Erfassen - nach dem ersten Lauf trägt die Quelle schon die Zeit
// des Löschens, das ist die dokumentierte Grenze).
func TestMoveCancelThenRerunDirTimes(t *testing.T) {
	const dirs, files = 6, 30
	src := newMemFS("/home/a")
	src.addDir("/home/a/proj", 0o755)
	mtSetDir(src, "/home/a/proj", 0o755, mtTime(10))
	for d := 0; d < dirs; d++ {
		dir := fmt.Sprintf("/home/a/proj/d%d", d)
		for f := 0; f < files; f++ {
			src.addFile(fmt.Sprintf("%s/f%02d", dir, f), fmt.Sprintf("d%d-f%d", d, f), 0o644, copyTestTime)
		}
		mtSetDir(src, dir, 0o755, mtTime(11+d))
	}
	dst := newMemFS("/srv/b")
	dst.addFile("/srv/b/proj/d0/eigen", "bleibt", 0o644, mtTime(-9))
	mtSetDir(dst, "/srv/b/proj", 0o711, mtTime(-50))
	mtSetDir(dst, "/srv/b/proj/d0", 0o711, mtTime(-51))

	// Lauf 1: nach dem vierten gelöschten Quelleintrag abbrechen
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var removed atomic.Int32
	src.onRemove = func() {
		if removed.Add(1) == 4 {
			cancel()
		}
	}
	req := mtReq(src, dst, nil, "proj")
	req.move = true
	first, _ := runCopySync(t, ctx, req, mtOverwriteAll)
	src.onRemove = nil
	if !first.cancelled {
		t.Fatalf("Lauf 1 nicht abgebrochen (gelöscht: %d, Dateien %d)", removed.Load(), first.files)
	}
	for _, p := range []string{"/srv/b/proj", "/srv/b/proj/d0"} {
		if n := dst.callCount("chtimes", p); n != 0 {
			t.Errorf("nach dem Abbruch %d Chtimes-Aufrufe auf das vorhandene Verzeichnis %s", n, p)
		}
		if n := dst.callCount("chmod", p); n != 0 {
			t.Errorf("nach dem Abbruch %d Chmod-Aufrufe auf %s", n, p)
		}
	}

	// Stand der Quelle vor dem zweiten Erfassen merken
	want := map[string]time.Time{}
	for _, rel := range []string{"proj", "proj/d0", "proj/d1", "proj/d2", "proj/d3", "proj/d4", "proj/d5"} {
		if n := src.node("/home/a/" + rel); n != nil {
			want["/srv/b/"+rel] = n.modTime
		}
	}
	if len(want) != dirs+1 {
		t.Fatalf("Quellverzeichnisse nach dem Abbruch: %d, erwartet %d", len(want), dirs+1)
	}

	// Lauf 2: vollständig
	second, _ := runCopySync(t, context.Background(), req, mtOverwriteAll)
	if second.cancelled || len(second.failures) != 0 || second.attrFailures != 0 {
		t.Fatalf("Lauf 2: abgebrochen %v, Fehler %v, attrFailures %d", second.cancelled, second.failures, second.attrFailures)
	}
	assertNoTempFiles(t, dst)
	for p, w := range want {
		mtEqualTime(t, dst, p, w)
	}
	for _, p := range []string{"/srv/b/proj", "/srv/b/proj/d0"} {
		if perm := mtNode(t, dst, p).mode.Perm(); perm != 0o711 {
			t.Errorf("%s: Rechte %v, erwartet unverändert 0711", p, perm)
		}
	}
	for d := 0; d < dirs; d++ {
		for f := 0; f < files; f++ {
			p := fmt.Sprintf("/srv/b/proj/d%d/f%02d", d, f)
			if got, ok := dst.content(p); !ok || got != fmt.Sprintf("d%d-f%d", d, f) {
				t.Fatalf("%s = %q/%v", p, got, ok)
			}
			mtEqualTime(t, dst, p, copyTestTime)
		}
	}
	if got, _ := dst.content("/srv/b/proj/d0/eigen"); got != "bleibt" {
		t.Error("eigene Datei im Ziel verändert")
	}
	if src.node("/home/a/proj") != nil {
		t.Error("Quellverzeichnis nach dem Verschieben noch da")
	}
}

// --- 3 und 4: Fehler beim Setzen werden gezählt, nicht still verworfen ---

// TestCopyAttrFailuresCounted - Verweigert das Ziel Zeit und/oder Rechte
// (Hoster, NAS, sftp-server -P setstat), ist das kein Kopierfehler: Daten und
// Namen sind vollständig, aber copyResult.attrFailures zählt jeden Eintrag
// einmal (3 Dateien + 2 neue Verzeichnisse; der Symlink hat keine Zeit), auch
// wenn nur Chmod ODER nur Chtimes scheitert. Ins Log kommt genau eine Zeile
// mit dem ersten Pfad und eine Summenzeile.
func TestCopyAttrFailuresCounted(t *testing.T) {
	cases := []struct {
		name  string
		setup func(m *memFS)
	}{
		{"beides verboten", func(m *memFS) { m.noAttrs = true }},
		{"nur Chtimes", func(m *memFS) { m.chtimesErr = errors.New("setstat refused") }},
		{"nur Chmod", func(m *memFS) { m.chmodErr = errors.New("chmod refused") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src, dst := newCopySource(), newMemFS("/srv/b")
			c.setup(dst)
			lg := &mtLog{}
			res, _ := runCopySync(t, context.Background(), mtReq(src, dst, lg, "projekt"), noConflicts(t))
			if len(res.failures) != 0 || res.cancelled {
				t.Fatalf("Fehler %v, abgebrochen %v", res.failures, res.cancelled)
			}
			if res.attrFailures != 5 {
				t.Errorf("attrFailures = %d, erwartet 5 (3 Dateien + 2 Verzeichnisse)", res.attrFailures)
			}
			if res.files != 4 || strings.Join(res.copiedNames, ",") != "projekt" {
				t.Errorf("files %d, copiedNames %v - die Daten müssen vollständig gelten", res.files, res.copiedNames)
			}
			if got, _ := dst.content("/srv/b/projekt/lib/x.go"); got != "x" {
				t.Error("Daten fehlen")
			}
			assertNoTempFiles(t, dst)
			lines := lg.matching("Zeit/Rechte")
			if len(lines) != 2 {
				t.Fatalf("%d Logzeilen mit Zeit/Rechte, erwartet 2: %q", len(lines), lines)
			}
			single, sum := "", ""
			for _, l := range lines {
				if strings.Contains(l, "nicht übernommen: /srv/b/projekt") {
					single = l
				}
				if strings.Contains(l, "5 Einträgen") {
					sum = l
				}
			}
			if single == "" || sum == "" {
				t.Errorf("Einzel- oder Summenzeile fehlt: %q", lines)
			}
		})
	}
}

// TestCopyAttrFailuresLogBounded - Bei 1000 Dateien, deren Zeit das Ziel
// verweigert, bleiben es genau zwei Logzeilen (erster Fehler + Summe), nicht
// tausend (Log-Flut bei 300.000 Dateien). Pfad und Fehlertext sind nicht
// vertrauenswürdig: Der Dateiname trägt ein Bidi-Steuerzeichen (U+202E, kein
// Steuerzeichen im Sinne von safeCopyName, wird also kopiert), der Fehlertext
// ein ESC-Zeichen, einen Zeilenumbruch und U+202E. In der Logzeile darf nichts
// davon ankommen.
func TestCopyAttrFailuresLogBounded(t *testing.T) {
	const n = 1000
	rlo, esc := string(rune(0x202e)), string(rune(0x1b))
	src := newMemFS("/home/a")
	src.addDir("/home/a/viele", 0o755)
	mtSetDir(src, "/home/a/viele", 0o755, mtTime(1))
	for i := 0; i < n; i++ {
		src.addFile(fmt.Sprintf("/home/a/viele/f%04d%stxt", i, rlo), "x", 0o644, copyTestTime)
	}
	dst := newMemFS("/srv/b")
	dst.chtimesErr = errors.New("verweigert " + esc + "[31mrot\nzweite Zeile" + rlo + "Ende\r")

	lg := &mtLog{}
	res, _ := runCopySync(t, context.Background(), mtReq(src, dst, lg, "viele"), noConflicts(t))
	if len(res.failures) != 0 || res.files != n {
		t.Fatalf("Fehler %d, Dateien %d von %d", len(res.failures), res.files, n)
	}
	if res.attrFailures != n+1 {
		t.Errorf("attrFailures = %d, erwartet %d (Dateien + Verzeichnis)", res.attrFailures, n+1)
	}
	lines := lg.matching("Zeit/Rechte")
	if len(lines) != 2 {
		t.Fatalf("%d Logzeilen mit Zeit/Rechte, erwartet genau 2", len(lines))
	}
	for _, l := range lines {
		for _, r := range l {
			if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x202e {
				t.Errorf("unbereinigtes Zeichen U+%04X in der Logzeile %q", r, l)
			}
		}
	}
	if !strings.Contains(lines[0]+lines[1], fmt.Sprintf("%d Einträgen", n+1)) {
		t.Errorf("Summenzeile mit %d fehlt: %q", n+1, lines)
	}
}

// --- 5: Reihenfolge Aufräumen vor Zeit setzen ---

// TestStaleTempRemovedBeforeDirTimes - Eine liegen gebliebene Temp-Datei in
// einem vorhandenen Zielverzeichnis wird gelöscht; das Löschen ändert die Zeit
// des Verzeichnisses. Es muss VOR dem Setzen der Verzeichniszeit geschehen,
// sonst trägt das Verzeichnis nach dem Kopieren die Löschzeit statt der der
// Quelle.
func TestStaleTempRemovedBeforeDirTimes(t *testing.T) {
	src, dst := newCopySource(), newMemFS("/srv/b")
	stale := "/srv/b/projekt/.ssh-easy-copy-0123456789abcdef.tmp"
	dst.addFile(stale, "halb", 0o600, time.Now().Add(-48*time.Hour))
	lg := &mtLog{}
	res, _ := runCopySync(t, context.Background(), mtReq(src, dst, lg, "projekt"), noConflicts(t))
	if len(res.failures) != 0 {
		t.Fatalf("Fehler: %v", res.failures)
	}
	if dst.node(stale) != nil {
		t.Fatal("liegen gebliebene Temp-Datei nicht gelöscht")
	}
	if len(lg.matching("Temp-Datei entfernt")) != 1 {
		t.Errorf("Log ohne Eintrag zum Löschen: %q", lg.lines)
	}
	mtEqualTime(t, dst, "/srv/b/projekt", copyTestTime)
	mtEqualTime(t, dst, "/srv/b/projekt/lib", src.node("/home/a/projekt/lib").modTime)
	assertNoTempFiles(t, dst)
}

// --- 6: späte Antwort auf eine Rückfrage ---

// TestLateConflictAnswerParentTime - Eine Rückfrage wartet, alle anderen
// Dateien sind längst kopiert. Erst die Antwort „überschreiben“ ersetzt die
// Datei und ändert damit die Zeit des Elternverzeichnisses. Dessen Zeit wird
// erst danach gesetzt (finishDirs läuft nach dem Auflöser der Warteschlange):
// am Ende trägt es die Zeit der Quelle, nicht die der späten Ersetzung.
func TestLateConflictAnswerParentTime(t *testing.T) {
	src, dst := cfFixture(6, []int{2}, "alt")
	c := cfStart(t, cfReq(src, dst, "viele"))
	if got := c.nextPath(); got != cfName(2) {
		t.Fatalf("Rückfrage für %s, erwartet %s", got, cfName(2))
	}
	others := func() bool {
		for i := 0; i < 6; i++ {
			if _, ok := dst.content(cfName(i)); i != 2 && !ok {
				return false
			}
		}
		return true
	}
	if !cfPoll(t, 10*time.Second, others) {
		t.Fatal("die übrigen Dateien wurden nicht trotz offener Rückfrage kopiert")
	}
	c.assertRunning()
	// Vorher: Das Verzeichnis trägt die Zeit der letzten Änderung, noch nicht die der Quelle
	if before := mtNode(t, dst, "/srv/b/viele").modTime; before.Equal(copyTestTime) {
		t.Fatalf("Testaufbau: Verzeichniszeit schon %v", before)
	}
	c.answer(copyAnswerOverwrite)
	res := c.result()
	if len(res.failures) != 0 || res.attrFailures != 0 {
		t.Fatalf("Fehler %v, attrFailures %d", res.failures, res.attrFailures)
	}
	if got, _ := dst.content(cfName(2)); got != "Inhalt 2" {
		t.Errorf("Datei 2 = %q, erwartet überschrieben", got)
	}
	mtEqualTime(t, dst, "/srv/b/viele", copyTestTime)
}

// --- 7 bis 10: vorhandene Verzeichnisse zwischen Lauf und finishDirs ---

// mtStaleName ist eine liegen gebliebene Temp-Datei; ihr Löschen läuft in
// removeStaleTemps NACH dem Kopieren und VOR finishDirs - der Haken dafür,
// das Ziel in genau diesem Fenster zu verändern.
const mtStaleName = ".ssh-easy-copy-0123456789abcdef.tmp"

// mtMergedFixture baut Quelle (newCopySource) und ein Ziel, in dem projekt und
// projekt/lib schon vorhanden sind, dazu die Temp-Datei als Auslöser. hook
// läuft beim Löschen der Temp-Datei (genau einmal).
//
// @param hook - Änderung am Ziel im Fenster zwischen Kopieren und finishDirs
// @return *memFS - Quelle
// @return *memFS - Ziel
func mtMergedFixture(hook func(dst *memFS)) (*memFS, *memFS) {
	src, dst := newCopySource(), newMemFS("/srv/b")
	dst.addDir("/srv/b/projekt/lib", 0o755)
	mtSetDir(dst, "/srv/b/projekt", 0o755, mtTime(-40))
	mtSetDir(dst, "/srv/b/projekt/lib", 0o755, mtTime(-41))
	dst.addFile("/srv/b/projekt/"+mtStaleName, "halb", 0o600, time.Now().Add(-48*time.Hour))
	var once sync.Once
	dst.onRemove = func() { once.Do(func() { hook(dst) }) }
	return src, dst
}

// TestMergedDirReplacedBySymlinkNotTouched - Zwischen dem Kopieren und
// finishDirs ersetzt jemand das vorhandene Verzeichnis projekt/lib durch einen
// Symlink auf ein fremdes Verzeichnis (Angriff: setstat folgt Symlinks, die
// Zeit des Ziels würde verändert). finishDir prüft vor dem Setzen frisch per
// Lstat: kein Chtimes und kein Chmod auf den Pfad, das fremde Verzeichnis
// bleibt unverändert, und es ist kein Fehler (kein attrFailure). Das andere
// vorhandene Verzeichnis (projekt) wird weiter bearbeitet.
func TestMergedDirReplacedBySymlinkNotTouched(t *testing.T) {
	foreign := mtTime(-77)
	src, dst := mtMergedFixture(func(d *memFS) {
		d.mu.Lock()
		d.nodes["/srv/b/projekt/lib"] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/home/fremd"}
		d.mu.Unlock()
	})
	dst.addDir("/home/fremd", 0o700)
	mtSetDir(dst, "/home/fremd", 0o700, foreign)

	res, _ := runCopySync(t, context.Background(), mtReq(src, dst, nil, "projekt"), noConflicts(t))
	if len(res.failures) != 0 || res.attrFailures != 0 {
		t.Fatalf("Fehler %v, attrFailures %d - ein untergeschobener Link ist kein Fehler", res.failures, res.attrFailures)
	}
	if n := dst.callCount("chtimes", "/srv/b/projekt/lib"); n != 0 {
		t.Errorf("%d Chtimes-Aufrufe auf den Pfad, an dem jetzt ein Symlink steht", n)
	}
	if n := dst.callCount("chmod", "/srv/b/projekt/lib"); n != 0 {
		t.Errorf("%d Chmod-Aufrufe auf den Symlink-Pfad", n)
	}
	f := mtNode(t, dst, "/home/fremd")
	if !f.modTime.Equal(foreign) || f.mode.Perm() != 0o700 {
		t.Errorf("fremdes Verzeichnis verändert: Zeit %v, Rechte %v", f.modTime, f.mode.Perm())
	}
	if mtNode(t, dst, "/srv/b/projekt/lib").mode&fs.ModeSymlink == 0 {
		t.Error("der Symlink wurde ersetzt")
	}
	// Gegenprobe: das unveränderte vorhandene Verzeichnis bekommt seine Zeit
	mtEqualTime(t, dst, "/srv/b/projekt", copyTestTime)
	if dst.node("/srv/b/projekt/"+mtStaleName) != nil {
		t.Error("Testaufbau: Temp-Datei nicht gelöscht, der Haken lief nicht")
	}
}

// TestMergedDirVanishedNoAttrFailure - Das vorhandene Verzeichnis
// projekt/lib verschwindet zwischen dem Kopieren und finishDirs (jemand
// löscht es). Der Lstat meldet „nicht vorhanden“: still übergehen, weder
// Kopierfehler noch attrFailure, kein Chtimes, der Eintrag gilt als kopiert.
func TestMergedDirVanishedNoAttrFailure(t *testing.T) {
	src, dst := mtMergedFixture(func(d *memFS) {
		d.mu.Lock()
		delete(d.nodes, "/srv/b/projekt/lib/x.go")
		delete(d.nodes, "/srv/b/projekt/lib")
		d.mu.Unlock()
	})
	lg := &mtLog{}
	res, _ := runCopySync(t, context.Background(), mtReq(src, dst, lg, "projekt"), noConflicts(t))
	if len(res.failures) != 0 || res.attrFailures != 0 {
		t.Fatalf("Fehler %v, attrFailures %d", res.failures, res.attrFailures)
	}
	if strings.Join(res.copiedNames, ",") != "projekt" {
		t.Errorf("copiedNames = %v, erwartet projekt", res.copiedNames)
	}
	if n := dst.callCount("chtimes", "/srv/b/projekt/lib"); n != 0 {
		t.Errorf("%d Chtimes-Aufrufe auf ein verschwundenes Verzeichnis", n)
	}
	if dst.node("/srv/b/projekt/lib") != nil {
		t.Error("Verzeichnis ist wieder da")
	}
	if lines := lg.matching("Zeit/Rechte"); len(lines) != 0 {
		t.Errorf("Logzeilen: %q", lines)
	}
	mtEqualTime(t, dst, "/srv/b/projekt", copyTestTime)
}

// TestMergedDirUnderFailedParentSkipped - Scheitert das Anlegen eines neuen
// Elternverzeichnisses, wird darunter nichts angefasst: weder Lstat noch
// Chtimes noch Chmod. Zwei Teile:
//   - Ende zu Ende: Mkdir von projekt wird verweigert.
//   - Zustand von Hand: Ein vorhandenes (zusammengeführtes) Verzeichnis hängt am
//     gescheiterten Auftrag des Elternverzeichnisses bzw. liegt unter einem
//     übersprungenen Verzeichnis; dort kann inzwischen ein fremder Ordner
//     liegen (Sicherheitsaudit Build 81). Gegenprobe im selben Aufbau: Mit
//     gelungenem Auftrag wird die Zeit gesetzt (der Aufbau erreicht den Code).
func TestMergedDirUnderFailedParentSkipped(t *testing.T) {
	t.Run("Mkdir verweigert", func(t *testing.T) {
		src, dst := newCopySource(), newMemFS("/srv/b")
		dst.denied["/srv/b"] = true
		res, _ := runCopySync(t, context.Background(), mtReq(src, dst, nil, "projekt"), noConflicts(t))
		if len(res.failures) != 1 || !errors.Is(res.failures[0].err, os.ErrPermission) {
			t.Fatalf("Fehler %v, erwartet genau einen (Mkdir verweigert)", res.failures)
		}
		if len(res.copiedNames) != 0 {
			t.Errorf("copiedNames = %v", res.copiedNames)
		}
		for _, op := range []string{"lstat", "chtimes", "chmod"} {
			if n := dst.callsUnder(op, "/srv/b/projekt"); n != 0 {
				t.Errorf("%d %s-Aufrufe unterhalb des gescheiterten Verzeichnisses", n, op)
			}
		}
		if dst.node("/srv/b/projekt") != nil {
			t.Error("Verzeichnis trotz verweigertem Mkdir da")
		}
	})

	// build legt einen Lauf von Hand an: vorhandenes Verzeichnis a/b, Quelle trägt mtTime(5)
	build := func(t *testing.T) (*copyRun, *memFS) {
		t.Helper()
		dst := newMemFS("/srv/b")
		dst.addDir("/srv/b/a/b", 0o755)
		mtSetDir(dst, "/srv/b/a/b", 0o755, mtTime(-5))
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		run, stop := newCopyRun(ctx, mtReq(newMemFS("/home/a"), dst, nil, "a"), make(chan copyEvent, 16), make(chan copyConflictAnswer, 1))
		t.Cleanup(stop)
		node := copyNode{rel: "a/b", top: "a", info: fakeFileInfo{name: "b", mode: fs.ModeDir | 0o755, modTime: mtTime(5)}}
		run.mergedDirs = []finishDir{{node: node, merged: true}}
		return run, dst
	}
	failedJob := func() *dirJob {
		j := &dirJob{done: make(chan struct{})}
		close(j.done)
		return j
	}
	assertUntouched := func(t *testing.T, run *copyRun, dst *memFS) {
		t.Helper()
		for _, op := range []string{"lstat", "chtimes", "chmod"} {
			if n := dst.callCount(op, "/srv/b/a/b"); n != 0 {
				t.Errorf("%d %s-Aufrufe unter einem gescheiterten Elternverzeichnis", n, op)
			}
		}
		if run.result.attrFailures != 0 || len(run.result.failures) != 0 {
			t.Errorf("attrFailures %d, Fehler %v", run.result.attrFailures, run.result.failures)
		}
		mtEqualTime(t, dst, "/srv/b/a/b", mtTime(-5))
	}

	t.Run("Auftrag des Elternverzeichnisses gescheitert", func(t *testing.T) {
		run, dst := build(t)
		run.dirJobs["a"] = failedJob()
		run.dirJobs["a/b"] = run.dirJobs["a"] // geerbt, wie copyDir es tut
		run.finishDirs()
		assertUntouched(t, run, dst)
	})
	t.Run("unter übersprungenem Verzeichnis", func(t *testing.T) {
		run, dst := build(t)
		run.skipDirs["a"] = true
		run.finishDirs()
		assertUntouched(t, run, dst)
	})
	t.Run("Gegenprobe: ohne Fehler wird die Zeit gesetzt", func(t *testing.T) {
		run, dst := build(t)
		run.finishDirs()
		mtEqualTime(t, dst, "/srv/b/a/b", mtTime(5))
		if n := dst.callCount("chtimes", "/srv/b/a/b"); n != 1 {
			t.Errorf("%d Chtimes-Aufrufe, erwartet 1", n)
		}
	})
}

// mtLostFS meldet eine verlorene Verbindung (wie sftpFS nach watchConnection).
type mtLostFS struct {
	*memFS
	lost atomic.Bool
}

func (l *mtLostFS) connectionLost() bool { return l.lost.Load() }

// TestFinishDirsConnectionLost - Reißt die Verbindung zum Ziel beim Setzen
// der Zeit ab (erstes Verzeichnis, a/b/c), ist das ein echter Fehler: genau
// ein connectionLostError für dieses Verzeichnis, der oberste Eintrag gilt als
// unvollständig. Für die darüber liegenden Verzeichnisse (a/b, a) wird nicht
// noch einmal angefragt und kein weiterer Einzelfehler gesammelt, auch kein
// attrFailure.
func TestFinishDirsConnectionLost(t *testing.T) {
	src := newMemFS("/home/a")
	src.addFile("/home/a/a/b/c/f.txt", "f", 0o644, copyTestTime)
	// Zeiten der Quelle verschieden von denen des Ziels, sonst entfiele das
	// Setzen („Zeit stimmt schon“) und die Prüfung unten wäre leer
	mtSetDir(src, "/home/a/a", 0o755, mtTime(1))
	mtSetDir(src, "/home/a/a/b", 0o755, mtTime(2))
	mtSetDir(src, "/home/a/a/b/c", 0o755, mtTime(3))
	dst := &mtLostFS{memFS: newMemFS("/srv/b")}
	dst.addDir("/srv/b/a/b/c", 0o755)
	mtSetDir(dst.memFS, "/srv/b/a", 0o755, mtTime(-1))
	mtSetDir(dst.memFS, "/srv/b/a/b", 0o755, mtTime(-2))
	mtSetDir(dst.memFS, "/srv/b/a/b/c", 0o755, mtTime(-3))
	dst.onChtimes = func(p string) error {
		if p == "/srv/b/a/b/c" {
			dst.lost.Store(true)
			return errors.New("EOF")
		}
		return nil
	}
	res, _ := runCopySync(t, context.Background(), mtReq(src, dst, nil, "a"), noConflicts(t))
	if len(res.failures) != 1 {
		t.Fatalf("%d Fehler %v, erwartet genau 1", len(res.failures), res.failures)
	}
	f := res.failures[0]
	var lostErr *connectionLostError
	if !errors.Is(f.err, errConnectionLost) || !errors.As(f.err, &lostErr) || f.path != "/srv/b/a/b/c" {
		t.Errorf("Fehler %v bei %s, erwartet connectionLostError bei /srv/b/a/b/c", f.err, f.path)
	}
	if len(res.copiedNames) != 0 {
		t.Errorf("copiedNames = %v, der Eintrag gilt als unvollständig", res.copiedNames)
	}
	if res.attrFailures != 0 {
		t.Errorf("attrFailures = %d, erwartet 0", res.attrFailures)
	}
	for _, p := range []string{"/srv/b/a/b", "/srv/b/a"} {
		if n := dst.callCount("chtimes", p); n != 0 {
			t.Errorf("%s: %d Chtimes-Aufrufe trotz verlorener Verbindung", p, n)
		}
	}
}

// --- 12: Fortschrittsnummer ---

// mtCollect führt runCopy aus und sammelt ALLE Fortschrittsmeldungen in der
// Reihenfolge des Kanals (Kanal so groß, dass keine verworfen wird).
//
// @param t - Test
// @param req - Auftrag
// @param answer - Antwort auf Rückfragen
// @return []copyProgress - Meldungen
// @return copyResult - Ergebnis
func mtCollect(t *testing.T, req copyRequest, answer copyConflictAnswer) ([]copyProgress, copyResult) {
	t.Helper()
	events := make(chan copyEvent, 8192)
	answers := make(chan copyConflictAnswer, 1)
	go runCopy(context.Background(), req, events, answers)
	var progress []copyProgress
	timeout := time.After(20 * time.Second)
	for {
		select {
		case ev := <-events:
			switch {
			case ev.progress != nil:
				progress = append(progress, *ev.progress)
			case ev.conflict != "":
				answers <- answer
			case ev.result != nil:
				return progress, *ev.result
			}
		case <-timeout:
			t.Fatal("runCopy hängt")
		}
	}
}

// TestCopyProgressSeqMonotonic - Jede Fortschrittsmeldung eines Laufs trägt
// eine laufende Nummer, streng steigend ab 1 (ohne Lücke, solange der Kanal
// nichts verwirft); sie läuft auch durch Rückfragen und das Ende weiter. Der
// Stand in copyProgressBox (für die Oberfläche während einer Rückfrage) ist der
// der letzten Meldung. Ohne die Nummer könnte die Oberfläche alte Meldungen
// aus dem Kanal nicht von neuen unterscheiden (Balken spränge zurück).
func TestCopyProgressSeqMonotonic(t *testing.T) {
	for _, withConflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("Rückfrage=%v", withConflict), func(t *testing.T) {
			var conflicts []int
			if withConflict {
				conflicts = []int{1, 7, 20}
			}
			src, dst := cfFixture(30, conflicts, "alt")
			box := &copyProgressBox{}
			req := cfReq(src, dst, "viele")
			req.progressBox = box
			progress, res := mtCollect(t, req, copyAnswerOverwrite)
			if len(res.failures) != 0 {
				t.Fatalf("Fehler: %v", res.failures)
			}
			if len(progress) < 2 {
				t.Fatalf("nur %d Meldungen", len(progress))
			}
			for i, p := range progress {
				if p.seq != uint64(i+1) {
					t.Fatalf("Meldung %d trägt seq %d, erwartet %d (streng steigend ab 1)", i, p.seq, i+1)
				}
			}
			last := progress[len(progress)-1]
			stored, ok := box.load()
			if !ok || stored.seq != last.seq || stored.doneFiles != last.doneFiles {
				t.Errorf("Box: seq %d / %d Dateien (gesetzt %v), letzte Meldung: seq %d / %d Dateien",
					stored.seq, stored.doneFiles, ok, last.seq, last.doneFiles)
			}
		})
	}
}

// --- 14: setAttributes ---

// TestSetAttributesReturnsErrors - setAttributes gibt die Fehler von Chmod und
// Chtimes zurück (vorher still verworfen): errors.Is findet jeden einzelnen,
// bei beiden Fehlern beide; ohne Fehler nil. Beide Aufrufe werden auch dann
// gemacht, wenn der andere scheitert (ein verweigertes chmod darf die Zeit
// nicht verhindern und umgekehrt).
func TestSetAttributesReturnsErrors(t *testing.T) {
	errMode, errTime := errors.New("chmod kaputt"), errors.New("chtimes kaputt")
	cases := []struct {
		name         string
		chmod, times error
	}{
		{"kein Fehler", nil, nil},
		{"nur Chmod", errMode, nil},
		{"nur Chtimes", nil, errTime},
		{"beide", errMode, errTime},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fsys := newMemFS("/srv")
			fsys.addFile("/srv/f", "x", 0o600, mtTime(-1))
			fsys.chmodErr, fsys.chtimesErr = c.chmod, c.times
			err := setAttributes(fsys, "/srv/f", 0o640, mtTime(3))
			if c.chmod == nil && c.times == nil {
				if err != nil {
					t.Fatalf("Fehler %v, erwartet nil", err)
				}
				n := mtNode(t, fsys, "/srv/f")
				if n.mode.Perm() != 0o640 || !n.modTime.Equal(mtTime(3)) {
					t.Errorf("Rechte %v / Zeit %v nicht gesetzt", n.mode.Perm(), n.modTime)
				}
				return
			}
			if err == nil {
				t.Fatal("kein Fehler zurückgegeben")
			}
			if got := errors.Is(err, errMode); got != (c.chmod != nil) {
				t.Errorf("errors.Is(Chmod-Fehler) = %v", got)
			}
			if got := errors.Is(err, errTime); got != (c.times != nil) {
				t.Errorf("errors.Is(Chtimes-Fehler) = %v", got)
			}
			if fsys.callCount("chmod", "/srv/f") != 1 || fsys.callCount("chtimes", "/srv/f") != 1 {
				t.Errorf("Aufrufe chmod %d, chtimes %d - beide müssen laufen",
					fsys.callCount("chmod", "/srv/f"), fsys.callCount("chtimes", "/srv/f"))
			}
		})
	}
}
