// Paket main - Tests: gebündeltes mkdir, Gegenproben per Lstat und Besitzer (Build 92)
//
// Ergänzt filemanager_dirbatch_test.go um die Sicherungen nach dem mkdir-Befehl
// (runDirBatch, fallbackDirBatch, fallbackDir in filemanager_dirbatch.go):
//   - Vorher: Lstat auf das neue oberste Verzeichnis X; nur ein echtes Verzeichnis
//     mit genau 0700 (privateRealDir) wird gebündelt. Sonst kein Bündel: alles geht
//     über SFTP (Mkdir), ohne etwas zu übernehmen.
//   - Nach Exit 0 prüft ein Lstat das letzte Verzeichnis. Fehlt es oder ist es keins
//     (Datei, Symlink), sah mkdir einen anderen Baum: Rückfall ohne Übernahme,
//     mkdir für die Verbindung (disableBulk) und den Lauf (batchOff) gesperrt.
//   - Nach Exit != 0 übernimmt der Rückfall ein vorhandenes Verzeichnis nur, wenn es
//     genau 0700 hat UND denselben Besitzer wie X (UID aus *sftp.FileStat). Sonst
//     meldet Mkdir "existiert", sein Inhalt wird übersprungen.
//   - buildDirBatch: Bei ungewöhnlichen Pfaden landen die Mitglieder in batchSkip
//     (genau eine Logzeile, auch über mehrere Ebenen); bei errDirBatchTooLarge nicht
//     (ein kleinerer Teilbaum darin darf noch).
//   - adoptBatchDir merkt den Namen (assigned): README (Bündel) und readme (Datei)
//     treffen sich beim Lstat.
//
// Besitzer und Rechte liefert der Fake über bulkFS.lstatMap (withOwners, modeInfo).
//
// @author Kurt Ingwer
// @date   2026-11-30 13:03
package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// treeSetup hält Quelle (/home/a) und Ziel (/srv/b) der Bündel-Tests samt den
// relativen Namen je Baum.
type treeSetup struct {
	src, dst *memFS
	rels     map[string][]string
}

// newTreeSetup legt je Name einen Baum an: name -> Anzahl der Verzeichnisse.
func newTreeSetup(trees map[string]int) *treeSetup {
	ts := &treeSetup{src: newMemFS("/home/a"), dst: newMemFS("/srv/b"), rels: map[string][]string{}}
	for name, n := range trees {
		ts.rels[name] = addDirBatchTree(ts.src, "/home/a/"+name, n)
	}
	return ts
}

// assertAll prüft jeden Baum am Ziel vollständig (Rechte der Quelle, Dateien).
func (ts *treeSetup) assertAll(t *testing.T, label string) {
	t.Helper()
	for name, rels := range ts.rels {
		assertDirBatchResult(t, label+" "+name, ts.dst, "/home/a/"+name, "/srv/b/"+name, rels)
	}
}

// TestBulkMkdirOtherTreeFallsBackOnce - mkdir meldet Exit 0, aber SFTP sieht das
// zuletzt angelegte Verzeichnis nicht (anderer Baum) oder als Datei/Symlink: Alles
// wird per SFTP angelegt (nichts übernommen), mkdir ist für die Verbindung UND für
// den Lauf gesperrt - der zweite Baum desselben Laufs und ein späterer Lauf auf
// derselben Verbindung bekommen kein Bündel. Damit der erste Bündel-Lauf sicher
// vor dem zweiten Baum endet, hat der zweite einen Namen mit Nicht-ASCII-Zeichen
// ("bäum2"): dafür wartet targetInfo auf alle laufenden Aufträge (inflight), auch
// auf das Bündel des ersten Baums. Bei einer
// untergeschobenen Datei bzw. einem Symlink am letzten Pfad gibt es genau einen
// Fehler (errTargetTypeMismatch), nichts darunter und nichts im Ziel des Links.
// Gegenprobe: ein ehrliches mkdir bündelt beide Bäume.
func TestBulkMkdirOtherTreeFallsBackOnce(t *testing.T) {
	cases := []struct {
		name string
		// run ist der erste mkdir-Aufruf; last ist der letzte Pfad des Befehls
		run         func(ts *treeSetup, b *bulkFS, last string) error
		wantBundles int
		wantFail    string // Pfad des einzigen erwarteten Fehlers ("" = keiner)
	}{
		{"anderer Baum: nichts angelegt", func(ts *treeSetup, b *bulkFS, last string) error { return nil }, 1, ""},
		{"letztes Verzeichnis ist eine Datei", func(ts *treeSetup, b *bulkFS, last string) error {
			ts.dst.mu.Lock()
			ts.dst.nodes[last] = &memNode{mode: 0o644, data: []byte("untergeschoben")}
			ts.dst.mu.Unlock()
			return nil
		}, 1, "plant"},
		{"letztes Verzeichnis ist ein Symlink", func(ts *treeSetup, b *bulkFS, last string) error {
			ts.dst.mu.Lock()
			ts.dst.nodes[last] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/srv/fremd"}
			ts.dst.mu.Unlock()
			return nil
		}, 1, "plant"},
		{"Gegenprobe: ehrliches mkdir", nil, 2, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts := newTreeSetup(map[string]int{"baum": 10, "bäum2": 9})
			ts.dst.addFile("/srv/fremd/vorhanden.txt", "fremd", 0o644, copyTestTime)
			s := newSmartBulkFS(ts.dst)
			s.lstatMap = withOwners(sameOwner)
			planted := ""
			if c.run != nil {
				var once atomic.Bool
				s.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
					if once.CompareAndSwap(false, true) {
						if c.wantFail != "" {
							planted = paths[len(paths)-1]
						}
						return c.run(ts, s.bulkFS, paths[len(paths)-1])
					}
					return s.emulate(cmd, paths)
				}
			}
			res, lg := bulkCopyRun(t, context.Background(), ts.src, s, "/srv/b", false, "baum", "bäum2")
			runs := len(s.runsOf(bulkMakeDirs))
			if runs != c.wantBundles {
				t.Errorf("mkdir-Aufrufe im Lauf = %d, erwartet %d", runs, c.wantBundles)
			}
			if got := s.isDisabled(bulkMakeDirs); got != (c.wantBundles == 1) {
				t.Errorf("mkdir für die Verbindung gesperrt = %v, erwartet %v", got, c.wantBundles == 1)
			}
			if c.wantFail == "" {
				if len(res.failures) != 0 {
					t.Errorf("Fehler: %s", failureErrors(res.failures))
				}
				ts.assertAll(t, c.name)
			} else {
				if len(res.failures) != 1 || res.failures[0].path != planted || !errors.Is(res.failures[0].err, errTargetTypeMismatch) {
					t.Fatalf("Fehler = %q, erwartet genau einen errTargetTypeMismatch für %s", failureErrors(res.failures), planted)
				}
				n := ts.dst.node(planted)
				if n == nil || n.mode.IsDir() {
					t.Errorf("untergeschobener Eintrag %s verändert: %+v", planted, n)
				}
				for _, k := range memKeys(ts.dst) {
					if strings.HasPrefix(k, planted+"/") {
						t.Errorf("Inhalt unter dem untergeschobenen Eintrag: %s", k)
					}
					if strings.HasPrefix(k, "/srv/fremd/") && k != "/srv/fremd/vorhanden.txt" {
						t.Errorf("Inhalt im Ziel des Links: %s", k)
					}
				}
			}
			if c.wantBundles == 1 && logLines(lg, "mkdir sieht einen anderen Baum als SFTP") != 1 {
				t.Errorf("Protokoll ohne genau eine Zeile zum anderen Baum: %q", lg.text())
			}
			// Ein späterer Lauf auf derselben Verbindung: bei gesperrtem mkdir kein
			// Bündel mehr (der Fake wird nicht einmal gefragt), sonst wieder eins
			src2 := newMemFS("/home/a")
			rels3 := addDirBatchTree(src2, "/home/a/baum3", 10)
			asked := s.availCount(bulkMakeDirs)
			res3, _ := bulkCopyRun(t, context.Background(), src2, s, "/srv/b", false, "baum3")
			if len(res3.failures) != 0 {
				t.Errorf("späterer Lauf: Fehler %s", failureErrors(res3.failures))
			}
			assertDirBatchResult(t, "später", ts.dst, "/home/a/baum3", "/srv/b/baum3", rels3)
			if c.wantBundles == 1 {
				if got := len(s.runsOf(bulkMakeDirs)); got != 1 {
					t.Errorf("mkdir-Aufrufe nach dem späteren Lauf = %d, erwartet weiter 1", got)
				}
				if s.availCount(bulkMakeDirs) != asked {
					t.Error("der gesperrte Befehl wurde noch einmal gefragt")
				}
			} else if got := len(s.runsOf(bulkMakeDirs)); got != 3 {
				t.Errorf("Gegenprobe: mkdir-Aufrufe nach dem späteren Lauf = %d, erwartet 3", got)
			}
		})
	}
}

// TestBulkMkdirLastDirectoryWithSymlinkFlagIsNotTrusted - Meldet der Server für das
// zuletzt angelegte Verzeichnis zugleich "Verzeichnis" und "Symlink" (ein
// unsinniger, aber möglicher Wert eines feindlichen Servers), gilt das nicht als
// echtes Verzeichnis: Der Lstat nach Exit 0 prüft die Art ausdrücklich und sperrt
// mkdir für Lauf und Verbindung. Gegenprobe: dasselbe mkdir mit ehrlichem Lstat
// bleibt freigegeben.
func TestBulkMkdirLastDirectoryWithSymlinkFlagIsNotTrusted(t *testing.T) {
	for _, lie := range []bool{true, false} {
		ts := newTreeSetup(map[string]int{"baum": 10})
		s := newSmartBulkFS(ts.dst)
		var weird atomic.Value
		weird.Store("")
		s.lstatMap = func(p string, info os.FileInfo, err error) (os.FileInfo, error) {
			if err == nil && lie && p == weird.Load().(string) {
				return modeInfo{info, fs.ModeDir | fs.ModeSymlink | 0o700}, nil
			}
			return withOwners(sameOwner)(p, info, err)
		}
		s.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
			weird.Store(paths[len(paths)-1])
			return s.emulate(cmd, paths)
		}
		_, lg := bulkCopyRun(t, context.Background(), ts.src, s, "/srv/b", false, "baum")
		if got := s.isDisabled(bulkMakeDirs); got != lie {
			t.Errorf("Verzeichnis und Symlink zugleich (%v): mkdir gesperrt = %v, erwartet %v", lie, got, lie)
		}
		if got := lg.has("mkdir sieht einen anderen Baum als SFTP"); got != lie {
			t.Errorf("Verzeichnis und Symlink zugleich (%v): Protokoll %q", lie, lg.text())
		}
	}
}

// TestBulkMkdirAdoptsOnlyPrivateOwnDirectories - Nach einem Fehler von mkdir
// (Exit != 0) übernimmt der Rückfall ein vorhandenes Verzeichnis NUR bei genau 0700
// und derselben UID wie X (der Fake liefert *sftp.FileStat in Sys()). Abgelehnt, mit
// genau dem Fehler des Servers ("existiert") und übersprungenem Inhalt:
//   - Rechte 0755 (auch 0770, 0600: nicht genau 0700),
//   - andere UID,
//   - keine UID (Sys() leer),
//   - X selbst hat keine UID, oder die Verzeichnisse haben eine andere UID als X
//     (dann wird keins übernommen).
//
// Gegenprobe: 0700 und gleiche UID werden übernommen (keine Fehler, kein Mkdir).
func TestBulkMkdirAdoptsOnlyPrivateOwnDirectories(t *testing.T) {
	const x = "/srv/b/baum"
	cases := []struct {
		name string
		// tweak ändert das Ziel nach dem (vollständigen) mkdir, owner liefert die UID je Pfad
		tweak func(dst *memFS)
		owner func(p string) (uint32, bool)
		// failing: Pfade, für die genau ein Fehler erwartet wird
		failing []string
	}{
		{"Gegenprobe: 0700, gleiche UID", func(dst *memFS) {}, sameOwner, nil},
		{"Rechte 0755", func(dst *memFS) { dst.nodes[x+"/d01"].mode = fs.ModeDir | 0o755 }, sameOwner, []string{x + "/d01"}},
		{"Rechte 0770", func(dst *memFS) { dst.nodes[x+"/d02"].mode = fs.ModeDir | 0o770 }, sameOwner, []string{x + "/d02"}},
		{"Rechte 0600", func(dst *memFS) { dst.nodes[x+"/d03"].mode = fs.ModeDir | 0o600 }, sameOwner, []string{x + "/d03"}},
		{"andere UID", func(dst *memFS) {}, func(p string) (uint32, bool) {
			if p == x+"/d01" {
				return 2000, true
			}
			return 1000, true
		}, []string{x + "/d01"}},
		{"keine UID", func(dst *memFS) {}, func(p string) (uint32, bool) {
			if p == x+"/e01" {
				return 0, false
			}
			return 1000, true
		}, []string{x + "/e01"}},
		// X gehört UID 0: Der Nullwert einer fehlenden UID dürfte nie "gleicher
		// Besitzer" heißen
		{"X gehört UID 0, Verzeichnis ohne UID", func(dst *memFS) {}, func(p string) (uint32, bool) {
			return 0, p != x+"/e03"
		}, []string{x + "/e03"}},
		{"UID 0 wie root ist eine UID wie jede andere", func(dst *memFS) {}, func(p string) (uint32, bool) {
			if p == x+"/e02" {
				return 0, true
			}
			return 1000, true
		}, []string{x + "/e02"}},
		// UID 0 der Verzeichnisse = der Nullwert der unbekannten UID von X: Ohne
		// Prüfung von "UID bekannt" würde alles übernommen
		{"X ohne UID: nichts wird übernommen", func(dst *memFS) {}, func(p string) (uint32, bool) {
			return 0, p != x
		}, []string{x + "/Bücher", x + "/d01", x + "/d02", x + "/d03", x + "/e01", x + "/e02", x + "/e03", x + "/e04"}},
		{"alle Verzeichnisse anderer Besitzer als X", func(dst *memFS) {}, func(p string) (uint32, bool) {
			if p == x {
				return 1000, true
			}
			return 2000, true
		}, []string{x + "/Bücher", x + "/d01", x + "/d02", x + "/d03", x + "/e01", x + "/e02", x + "/e03", x + "/e04"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts := newTreeSetup(map[string]int{"baum": 12})
			b := newBulkFS(ts.dst)
			b.lstatMap = withOwners(c.owner)
			b.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
				// mkdir legt alles an und meldet trotzdem einen Fehler
				_ = b.emulate(cmd, paths)
				ts.dst.mu.Lock()
				c.tweak(ts.dst)
				ts.dst.mu.Unlock()
				return errors.New("exit status 123")
			}
			res, _ := bulkCopyRun(t, context.Background(), ts.src, b, "/srv/b", false, "baum")
			got := map[string]error{}
			for _, f := range res.failures {
				got[f.path] = f.err
			}
			if len(got) != len(res.failures) || len(got) != len(c.failing) {
				t.Errorf("Fehler = %q, erwartet genau %d für %q", failureErrors(res.failures), len(c.failing), c.failing)
			}
			for _, p := range c.failing {
				if err, ok := got[p]; !ok || !errors.Is(err, os.ErrExist) {
					t.Errorf("Fehler für %s = %v, erwartet \"existiert\" (nicht übernommen)", p, err)
				}
				// Der Inhalt eines nicht übernommenen Verzeichnisses wird übersprungen
				if _, ok := ts.dst.content(p + "/datei.txt"); ok {
					t.Errorf("Datei in %s geschrieben, obwohl das Verzeichnis nicht übernommen wurde", p)
				}
			}
			if len(c.failing) == 0 {
				if n := int(b.mkdirCalls.Load()); n != 1 {
					t.Errorf("%d Mkdir über SFTP, erwartet 1 (nur X): alles wurde übernommen", n)
				}
				ts.assertAll(t, c.name)
			}
		})
	}
}

// TestBulkMkdirNeverAdoptsAfterExitZero - Nach Exit 0, aber fehlendem letzten
// Verzeichnis (anderer Baum) übernimmt der Rückfall NIE ein vorhandenes
// Verzeichnis, auch nicht mit 0700 und gleicher UID (adopt = false: was SFTP
// vorfindet, hat unser mkdir nicht angelegt). Jedes vorhandene oberste Verzeichnis
// scheitert mit "existiert"; das fehlende wird angelegt.
func TestBulkMkdirNeverAdoptsAfterExitZero(t *testing.T) {
	ts := newTreeSetup(map[string]int{"baum": 12})
	b := newBulkFS(ts.dst)
	b.lstatMap = withOwners(sameOwner)
	b.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
		_ = b.emulate(cmd, paths)
		// Das letzte Verzeichnis (e04) sieht SFTP nicht
		ts.dst.mu.Lock()
		delete(ts.dst.nodes, paths[len(paths)-1])
		ts.dst.mu.Unlock()
		return nil
	}
	res, lg := bulkCopyRun(t, context.Background(), ts.src, b, "/srv/b", false, "baum")
	const x = "/srv/b/baum"
	// Vorhanden und nicht übernommen: die sieben obersten außer e04
	want := []string{x + "/Bücher", x + "/d01", x + "/d02", x + "/d03", x + "/e01", x + "/e02", x + "/e03"}
	got := map[string]bool{}
	for _, f := range res.failures {
		got[f.path] = true
		if !errors.Is(f.err, os.ErrExist) {
			t.Errorf("Fehler für %s = %v, erwartet \"existiert\"", f.path, f.err)
		}
	}
	if len(res.failures) != len(want) {
		t.Errorf("Fehler = %q, erwartet genau %q", failureErrors(res.failures), want)
	}
	for _, p := range want {
		if !got[p] {
			t.Errorf("kein Fehler für %s: nach Exit 0 übernommen?", p)
		}
	}
	if n := ts.dst.node(x + "/e04"); n == nil || !n.mode.IsDir() {
		t.Error("das fehlende Verzeichnis wurde nicht angelegt")
	}
	if !lg.has("mkdir sieht einen anderen Baum als SFTP") {
		t.Errorf("Protokoll: %q", lg.text())
	}
}

// TestBulkMkdirRootNotPrivateMeansNoBundle - Ist X nach dem Anlegen kein echtes
// Verzeichnis mit genau 0700 (Rechte 0755/0770/0600, Symlink, Lstat-Fehler:
// startDirJob übergeht einen gescheiterten chmod, oder ein Symlink wurde
// untergeschoben), gibt es kein Bündel: kein mkdir-Aufruf, jedes Verzeichnis legt
// SFTP einzeln an (Mkdir je Verzeichnis), die Kopie gelingt vollständig mit den
// Rechten der Quelle, das Protokoll nennt den Grund. Auch ein vorab (zwischen
// Anlegen und Prüfung) darunter angelegtes Verzeichnis wird nicht übernommen
// (Fehler "existiert"). Gegenprobe: X mit 0700 wird gebündelt.
func TestBulkMkdirRootNotPrivateMeansNoBundle(t *testing.T) {
	const x = "/srv/b/baum"
	cases := []struct {
		name     string
		view     func(info os.FileInfo) (os.FileInfo, error)
		wantRuns int
	}{
		{"Gegenprobe: 0700", func(i os.FileInfo) (os.FileInfo, error) { return i, nil }, 1},
		{"Rechte 0755", func(i os.FileInfo) (os.FileInfo, error) { return modeInfo{i, fs.ModeDir | 0o755}, nil }, 0},
		{"Rechte 0770", func(i os.FileInfo) (os.FileInfo, error) { return modeInfo{i, fs.ModeDir | 0o770}, nil }, 0},
		{"Rechte 0600", func(i os.FileInfo) (os.FileInfo, error) { return modeInfo{i, fs.ModeDir | 0o600}, nil }, 0},
		{"Symlink", func(i os.FileInfo) (os.FileInfo, error) { return modeInfo{i, fs.ModeSymlink | 0o777}, nil }, 0},
		{"Datei", func(i os.FileInfo) (os.FileInfo, error) { return modeInfo{i, 0o700}, nil }, 0},
		{"Lstat-Fehler", func(i os.FileInfo) (os.FileInfo, error) { return nil, errors.New("input/output error") }, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts := newTreeSetup(map[string]int{"baum": 10})
			b := newBulkFS(ts.dst)
			var planted atomic.Bool
			b.lstatMap = func(p string, info os.FileInfo, err error) (os.FileInfo, error) {
				if p != x || err != nil {
					return withOwners(sameOwner)(p, info, err)
				}
				if c.wantRuns == 0 && planted.CompareAndSwap(false, true) {
					// Zwischen Anlegen und Prüfung steht darunter schon etwas
					ts.dst.mu.Lock()
					ts.dst.nodes[x+"/d01"] = &memNode{mode: fs.ModeDir | 0o700, modTime: copyTestTime}
					ts.dst.mu.Unlock()
				}
				view, viewErr := c.view(info)
				if viewErr != nil {
					return nil, viewErr
				}
				return withOwners(sameOwner)(p, view, nil)
			}
			res, lg := bulkCopyRun(t, context.Background(), ts.src, b, "/srv/b", false, "baum")
			if n := len(b.runsOf(bulkMakeDirs)); n != c.wantRuns {
				t.Errorf("mkdir-Aufrufe = %d, erwartet %d", n, c.wantRuns)
			}
			if c.wantRuns == 1 {
				if len(res.failures) != 0 {
					t.Errorf("Fehler: %s", failureErrors(res.failures))
				}
				ts.assertAll(t, c.name)
				return
			}
			if !lg.has("nicht nachweislich 0700") {
				t.Errorf("Protokoll ohne Grund: %q", lg.text())
			}
			// Das untergeschobene d01 wird nicht übernommen: genau dieser eine Fehler
			if len(res.failures) != 1 || res.failures[0].path != x+"/d01" || !errors.Is(res.failures[0].err, os.ErrExist) {
				t.Errorf("Fehler = %q, erwartet genau einen \"existiert\" für %s/d01", failureErrors(res.failures), x)
			}
			// Alle anderen kamen per Mkdir an: X, der gescheiterte Versuch für d01,
			// sieben weitere Verzeichnisse - und nichts unter d01 (d01/tief,
			// d01/tief/tiefer, ihre Dateien)
			if n := int(b.mkdirCalls.Load()); n != 1+1+7 {
				t.Errorf("%d Mkdir über SFTP, erwartet %d (X, d01 und sieben Verzeichnisse ohne den Rest des d01-Teilbaums)", n, 1+1+7)
			}
			for _, k := range memKeys(ts.dst) {
				if strings.HasPrefix(k, x+"/d01/") {
					t.Errorf("Inhalt unter dem nicht übernommenen d01: %s", k)
				}
			}
			if got, ok := ts.dst.content(x + "/d02/datei.txt"); !ok || got != "inhalt:d02" {
				t.Errorf("d02/datei.txt = %q, %v", got, ok)
			}
		})
	}
}

// TestBulkMkdirRootBecomesSymlinkAfterCreation - X wird zwischen dem Anlegen und
// der Prüfung durch einen Symlink ersetzt (Angriff: Bündel würde in fremdem Ort
// anlegen): kein Bündel, kein mkdir-Aufruf, und weder X noch sein Ziel bekommen
// Inhalt über den Link (Fremdes bleibt unberührt). Die Kopie meldet Fehler statt
// still ins Fremde zu schreiben.
func TestBulkMkdirRootBecomesSymlinkAfterCreation(t *testing.T) {
	ts := newTreeSetup(map[string]int{"baum": 10})
	ts.dst.addFile("/srv/fremd/vorhanden.txt", "fremd", 0o644, copyTestTime)
	b := newBulkFS(ts.dst)
	var swapped atomic.Bool
	b.lstatMap = func(p string, info os.FileInfo, err error) (os.FileInfo, error) {
		if p == "/srv/b/baum" && err == nil && swapped.CompareAndSwap(false, true) {
			ts.dst.mu.Lock()
			ts.dst.nodes[p] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/srv/fremd"}
			ts.dst.mu.Unlock()
			// Der Lstat sieht schon den Symlink
			return ts.dst.Lstat(p)
		}
		return info, err
	}
	res, _ := bulkCopyRun(t, context.Background(), ts.src, b, "/srv/b", false, "baum")
	if n := len(b.runsOf(bulkMakeDirs)); n != 0 {
		t.Errorf("%d mkdir-Aufrufe trotz Symlink an X", n)
	}
	if len(res.failures) == 0 {
		t.Error("die Kopie gelang still, obwohl X ein Symlink ist")
	}
	for _, k := range memKeys(ts.dst) {
		if strings.HasPrefix(k, "/srv/fremd/") && k != "/srv/fremd/vorhanden.txt" {
			t.Errorf("Inhalt im fremden Ziel des Links: %s", k)
		}
	}
	if got, _ := ts.dst.content("/srv/fremd/vorhanden.txt"); got != "fremd" {
		t.Errorf("fremde Datei verändert: %q", got)
	}
}

// TestBulkMkdirSkipsMembersWithOneLogLine - Ungewöhnliche Pfade (hier ein
// Zielverzeichnis mit Zeilenumbruch im Namen: validBulkPath lehnt es ab) lassen
// buildDirBatch scheitern. Die Mitglieder landen in batchSkip: Auch jeder
// Teilbaum darin (mehrere Ebenen, jeweils mit mindestens 8 Verzeichnissen) wird
// nicht erneut geprüft und nicht erneut protokolliert - genau EINE Logzeile
// "Pfade ungewöhnlich". Alles kommt per SFTP an, ohne mkdir-Aufruf.
func TestBulkMkdirSkipsMembersWithOneLogLine(t *testing.T) {
	const dstDir = "/srv/b\nx"
	src := newMemFS("/home/a")
	// Drei Ebenen: baum (neu) > ebene1 (9 Verzeichnisse darunter) > ebene2 (8 darunter)
	for i := 0; i < 8; i++ {
		src.addFile("/home/a/baum/ebene1/ebene2/z"+string(rune('a'+i))+"/datei.txt", "z", 0o644, copyTestTime)
	}
	src.addFile("/home/a/baum/ebene1/y/datei.txt", "y", 0o644, copyTestTime)
	dst := newMemFS("/srv/b")
	dst.mkdirAll(dstDir)
	b := newBulkFS(dst)
	res, lg := bulkCopyRun(t, context.Background(), src, b, dstDir, false, "baum")
	if len(res.failures) != 0 {
		t.Fatalf("Fehler: %s", failureErrors(res.failures))
	}
	if n := len(b.runsOf(bulkMakeDirs)); n != 0 {
		t.Errorf("%d mkdir-Aufrufe trotz ungewöhnlichem Pfad", n)
	}
	if n := logLines(lg, "Pfade ungewöhnlich"); n != 1 {
		t.Errorf("%d Logzeilen zu ungewöhnlichen Pfaden, erwartet genau 1: %q", n, lg.text())
	}
	for _, rel := range []string{"baum", "baum/ebene1", "baum/ebene1/ebene2", "baum/ebene1/ebene2/zh", "baum/ebene1/y"} {
		if n := dst.node(dstDir + "/" + rel); n == nil || !n.mode.IsDir() {
			t.Errorf("%s fehlt am Ziel", rel)
		}
	}
	if got, ok := dst.content(dstDir + "/baum/ebene1/ebene2/zh/datei.txt"); !ok || got != "z" {
		t.Errorf("tiefste Datei: %q, %v", got, ok)
	}
}

// TestBulkMkdirTooLargeStillBundlesSmallerSubtree - Überschreiten die Pfade des
// ganzen neuen Teilbaums bulkMaxInputBytes (errDirBatchTooLarge), werden die
// Mitglieder NICHT in batchSkip gemerkt: Ein kleinerer Teilbaum darunter, der in
// die Grenze passt, wird noch gebündelt. Die Grenze liegt genau auf der Größe des
// kleineren Teilbaums (passt noch), der größere (mit den Geschwistern) passt nicht.
func TestBulkMkdirTooLargeStillBundlesSmallerSubtree(t *testing.T) {
	bulkKeepVars(t)
	src := newMemFS("/home/a")
	src.addDir("/home/a/baum", 0o750)
	// Kleiner Teilbaum: baum/grp mit 9 Verzeichnissen; Geschwister: o00 bis o08
	small := 0
	for i := 0; i < 9; i++ {
		rel := "grp/g0" + string(rune('0'+i))
		src.addFile("/home/a/baum/"+rel+"/datei.txt", "g", 0o644, copyTestTime)
		small += len("/srv/b/baum/"+rel) + 1
		src.addFile("/home/a/baum/o0"+string(rune('0'+i))+"/datei.txt", "o", 0o644, copyTestTime)
	}
	dst := newMemFS("/srv/b")
	b := newBulkFS(dst)
	bulkMaxInputBytes = small
	res, lg := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
	if len(res.failures) != 0 {
		t.Fatalf("Fehler: %s", failureErrors(res.failures))
	}
	runs := b.runsOf(bulkMakeDirs)
	if len(runs) != 1 || len(runs[0]) != 9 {
		t.Fatalf("mkdir-Aufrufe = %q, erwartet einer mit 9 Pfaden (nur baum/grp)", runs)
	}
	assertParentsFirst(t, runs[0], "/srv/b/baum/grp")
	if n := logLines(lg, "zu viele Daten"); n != 1 {
		t.Errorf("%d Zeilen zu zu vielen Daten, erwartet 1 (für den ganzen Baum): %q", n, lg.text())
	}
	// X (baum), grp und die neun Geschwister per Mkdir, die neun g0N im Bündel
	if n := int(b.mkdirCalls.Load()); n != 1+1+9 {
		t.Errorf("%d Mkdir über SFTP, erwartet %d", n, 1+1+9)
	}
	for i := 0; i < 9; i++ {
		for _, p := range []string{"/srv/b/baum/grp/g0" + string(rune('0'+i)), "/srv/b/baum/o0" + string(rune('0'+i))} {
			if n := dst.node(p); n == nil || !n.mode.IsDir() {
				t.Errorf("%s fehlt", p)
			}
		}
	}
}

// TestBulkMkdirAdoptBatchDirMarksNameAsAssigned - adoptBatchDir merkt den Namen
// eines Bündel-Verzeichnisses (assigned), wie targetInfo es für jeden Namen tut.
// Liegt im selben Verzeichnis eine Datei "readme" neben dem Verzeichnis "README" des
// Bündels, vergleicht ein Server ohne Unterscheidung von Groß- und Kleinschreibung
// beide: Die Datei fragt darum per Lstat (nach dem Warten auf laufende Aufträge) am
// Ziel nach, statt sich auf die leere Liste des neuen Verzeichnisses zu verlassen.
// Gegenprobe ohne das Verzeichnis README: kein Lstat für "readme" (Liste genügt).
func TestBulkMkdirAdoptBatchDirMarksNameAsAssigned(t *testing.T) {
	build := func(withDir bool) (*bulkFS, *memFS, copyResult) {
		src := newMemFS("/home/a")
		addDirBatchTree(src, "/home/a/baum", 10)
		src.addFile("/home/a/baum/readme", "kleinschrift", 0o644, copyTestTime)
		if withDir {
			src.addFile("/home/a/baum/README/inhalt.txt", "grossschrift", 0o644, copyTestTime)
		}
		dst := newMemFS("/srv/b")
		b := newBulkFS(dst)
		res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
		return b, dst, res
	}
	b, dst, res := build(true)
	if len(res.failures) != 0 {
		t.Fatalf("Fehler: %s", failureErrors(res.failures))
	}
	if len(b.runsOf(bulkMakeDirs)) != 1 {
		t.Fatalf("mkdir-Aufrufe = %d, erwartet 1 (README ist ein Mitglied des Bündels)", len(b.runsOf(bulkMakeDirs)))
	}
	if n := b.lstatCount("/srv/b/baum/readme"); n < 1 {
		t.Errorf("Lstat für readme %d Mal, erwartet mindestens 1 (Name von README ist vorgemerkt)", n)
	}
	if got, ok := dst.content("/srv/b/baum/readme"); !ok || got != "kleinschrift" {
		t.Errorf("readme = %q, %v", got, ok)
	}
	if got, ok := dst.content("/srv/b/baum/README/inhalt.txt"); !ok || got != "grossschrift" {
		t.Errorf("README/inhalt.txt = %q, %v", got, ok)
	}
	// Gegenprobe
	b2, dst2, res2 := build(false)
	if len(res2.failures) != 0 {
		t.Fatalf("Gegenprobe: Fehler: %s", failureErrors(res2.failures))
	}
	if n := b2.lstatCount("/srv/b/baum/readme"); n != 0 {
		t.Errorf("Gegenprobe: Lstat für readme %d Mal, erwartet 0 (kein Namenskonflikt)", n)
	}
	if got, ok := dst2.content("/srv/b/baum/readme"); !ok || got != "kleinschrift" {
		t.Errorf("Gegenprobe: readme = %q, %v", got, ok)
	}
}
