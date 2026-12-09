// Paket main - Tests: Rechte nach dem Direktweg (rsync Exit 23), Build 94, Fix 2026-12-08
//
// Kann rsync -t die Änderungszeit am Ziel nicht setzen (Exit 23 "failed to set
// times"), wendet es auch die Rechte nicht mehr an: die Dateien blieben still
// auf den Temp-Rechten 0600. applyDirectResult vergleicht darum in der
// Gegenprobe Änderungszeit UND Rechte (directTimeDiffers, directPermDiffers)
// und setzt Abweichendes per SFTP nach (fixDirectAttrs, vorher nur
// fixDirectTimes). Rechte = Quelle ohne Sonderbits (wie setAttributes beim Weg
// über lokal). Oberste Einträge werden vor dem Nachsetzen frisch per Lstat
// geprüft (SFTP-setstat folgt Symlinks; Tausch gegen einen Symlink). Symlinks
// bekommen nie ein chmod.
//
// Die Tests laufen gegen den Fake-Server aus filemanager_direct_fake_test.go
// (dxFixture); "tamper" verändert das Ziel nach dem simulierten rsync.
//
// @author Kurt Ingwer
// @date   2026-12-08 22:40
package main

import (
	"context"
	"io/fs"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// TestDirectRunPermFixedAfterExit23 - rsync endete mit Exit 23: Zeit falsch
// (42) UND Rechte 0600 bei drei Dateien. Erwartet: Alle drei bekommen Quellzeit
// und Quellrechte (main.go/x.go 0644, run.sh 0755, also NICHT die Rechte der
// Temp-Datei), nichts wird neu kopiert (keine Rückfrage, Weg bleibt remote,
// directFiles 4 = drei Dateien plus Symlink), kein Fehler. Das Protokoll nennt
// die Abweichung genau einmal. Der Symlink "aktuell" bekommt nie ein chmod
// (setstat folgte dem Link auf die Zieldatei).
func TestDirectRunPermFixedAfterExit23(t *testing.T) {
	f := newDXFixture()
	f.src.tamper = func(d *memFS) {
		for _, p := range []string{"/srv/b/projekt/main.go", "/srv/b/projekt/run.sh", "/srv/b/projekt/lib/x.go"} {
			d.nodes[p].modTime = time.Unix(42, 0)
			d.nodes[p].mode = 0o600
		}
	}
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt"), dxNoConflict)
	want := map[string]fs.FileMode{
		"/srv/b/projekt/main.go":  0o644,
		"/srv/b/projekt/run.sh":   0o755,
		"/srv/b/projekt/lib/x.go": 0o644,
	}
	for p, perm := range want {
		n := f.dstMem.node(p)
		if n == nil || n.mode.Perm() != perm || !n.modTime.Equal(copyTestTime) {
			t.Errorf("%s = %+v, erwartet Rechte %o und Quellzeit", p, n, perm)
		}
	}
	if res.res.attrFailures != 0 || res.res.directFiles != 4 || len(res.conflicts) != 0 || len(res.res.failures) != 0 {
		t.Errorf("Ergebnis attrFailures=%d directFiles=%d Rückfragen=%v Fehler=%v, erwartet 0/4/keine/keine",
			res.res.attrFailures, res.res.directFiles, res.conflicts, res.res.failures)
	}
	if res.lastRoute() != copyRouteRemote {
		t.Errorf("letzter Weg = %v, erwartet copyRouteRemote (nichts neu kopiert)", res.lastRoute())
	}
	if lines := f.log.containing("Änderungszeit bei 3 Dateien, Rechte bei 3 Dateien"); len(lines) != 1 {
		t.Errorf("Zeile zum Nachsetzen %d Mal im Protokoll, erwartet 1:\n%s", len(lines), f.log.text())
	}
	if n := f.dstMem.callCount("chmod", "/srv/b/projekt/aktuell"); n != 0 {
		t.Errorf("chmod auf den Symlink aktuell: %d Aufrufe, erwartet 0", n)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunPermOnlyFixed - Nur die Rechte einer Datei weichen ab (run.sh
// 0600, Zeit stimmt): genau EIN chmod und KEIN Chtimes auf diese Datei (die
// Zeit wird nicht unnötig angefasst), die Zeile nennt "Änderungszeit bei 0
// Dateien, Rechte bei 1 Dateien". Normalfall (alles stimmt): keine
// "nachgesetzt"-Zeile und kein chmod auf irgendeine Datei - der Fix darf den
// Regelfall nicht verlangsamen. Gegenstück dazu: Nur die Zeit weicht ab (kein
// chmod, ein Chtimes).
func TestDirectRunPermOnlyFixed(t *testing.T) {
	t.Run("nur Rechte", func(t *testing.T) {
		f := newDXFixture()
		f.src.tamper = func(d *memFS) { d.nodes["/srv/b/projekt/run.sh"].mode = 0o600 }
		plan := f.plan(t, directModeRemote)
		res := dxRunCopy(t, context.Background(), f.request(plan, "projekt"), dxNoConflict)
		if n := f.dstMem.node("/srv/b/projekt/run.sh"); n == nil || n.mode.Perm() != 0o755 {
			t.Errorf("run.sh = %+v, erwartet 0755", n)
		}
		if n := f.dstMem.callCount("chmod", "/srv/b/projekt/run.sh"); n != 1 {
			t.Errorf("chmod auf run.sh: %d, erwartet 1", n)
		}
		if n := f.dstMem.callCount("chtimes", "/srv/b/projekt/run.sh"); n != 0 {
			t.Errorf("Chtimes auf run.sh: %d, erwartet 0 (Zeit stimmte)", n)
		}
		if lines := f.log.containing("Änderungszeit bei 0 Dateien, Rechte bei 1 Dateien"); len(lines) != 1 {
			t.Errorf("Zeile nicht genau einmal:\n%s", f.log.text())
		}
		if res.res.attrFailures != 0 || res.res.directFiles != 4 || len(res.conflicts) != 0 {
			t.Errorf("Ergebnis %+v, Rückfragen %v", res.res, res.conflicts)
		}
		dxJobGone(t, f.srcMem, plan)
	})
	t.Run("nur Zeit", func(t *testing.T) {
		f := newDXFixture()
		f.src.tamper = func(d *memFS) { d.nodes["/srv/b/projekt/main.go"].modTime = time.Unix(42, 0) }
		plan := f.plan(t, directModeRemote)
		dxRunCopy(t, context.Background(), f.request(plan, "projekt"), dxNoConflict)
		if n := f.dstMem.callCount("chmod", "/srv/b/projekt/main.go"); n != 0 {
			t.Errorf("chmod auf main.go: %d, erwartet 0 (Rechte stimmten)", n)
		}
		if n := f.dstMem.callCount("chtimes", "/srv/b/projekt/main.go"); n != 1 {
			t.Errorf("Chtimes auf main.go: %d, erwartet 1", n)
		}
		if lines := f.log.containing("Änderungszeit bei 1 Dateien, Rechte bei 0 Dateien"); len(lines) != 1 {
			t.Errorf("Zeile nicht genau einmal:\n%s", f.log.text())
		}
		dxJobGone(t, f.srcMem, plan)
	})
	t.Run("Normalfall", func(t *testing.T) {
		f := newDXFixture()
		plan := f.plan(t, directModeRemote)
		dxRunCopy(t, context.Background(), f.request(plan, "projekt"), dxNoConflict)
		if lines := f.log.containing("nachgesetzt"); len(lines) != 0 {
			t.Errorf("Zeile zum Nachsetzen ohne Abweichung: %v", lines)
		}
		for _, p := range []string{"/srv/b/projekt/main.go", "/srv/b/projekt/run.sh", "/srv/b/projekt/lib/x.go"} {
			if n := f.dstMem.callCount("chmod", p); n != 0 {
				t.Errorf("chmod auf %s: %d, erwartet 0 ohne Abweichung", p, n)
			}
			if n := f.dstMem.callCount("chtimes", p); n != 0 {
				t.Errorf("Chtimes auf %s: %d, erwartet 0 ohne Abweichung", p, n)
			}
		}
		dxJobGone(t, f.srcMem, plan)
	})
}

// TestDirectRunSetuidStripped - Die Quelldatei run.sh hat 0755 mit setuid und
// setgid. Der Weg über lokal überträgt nie Sonderbits (setAttributes setzt nur
// Mode().Perm()), rsync -p nähme sie mit: Am Ziel steht in beiden Wegen
// dasselbe, nämlich 0755 OHNE setuid, setgid und Sticky (Sicherheit: ein
// kopiertes setuid-Programm darf auf dem zweiten Server nicht mit fremden
// Rechten laufen). Der Fake-rsync kopiert die Rechte samt Sonderbits, die
// Gegenprobe erkennt die Abweichung und setzt nur die rwx-Bits.
func TestDirectRunSetuidStripped(t *testing.T) {
	f := newDXFixture()
	f.srcMem.nodes["/home/a/projekt/run.sh"].mode = 0o755 | fs.ModeSetuid | fs.ModeSetgid
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt"), dxNoConflict)
	n := f.dstMem.node("/srv/b/projekt/run.sh")
	if n == nil {
		t.Fatal("run.sh fehlt am Ziel")
	}
	if n.mode&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 || n.mode.Perm() != 0o755 {
		t.Errorf("run.sh am Ziel = %v, erwartet 0755 ohne Sonderbits", n.mode)
	}
	if res.res.attrFailures != 0 || len(res.conflicts) != 0 {
		t.Errorf("Ergebnis %+v, Rückfragen %v", res.res, res.conflicts)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunPermFixFailsCounted - Das Ziel verweigert chmod
// (ErrPermission), run.sh hat nach rsync 0600. Das Nachsetzen scheitert: Die
// Datei zählt als attrFailures (kein Datenverlust, die Datei ist angekommen),
// kein Eintrag in failures, directFiles bleibt 4. Insgesamt 3 attrFailures:
// run.sh plus die zwei Verzeichnisse, deren Rechte finishDirs ebenfalls per
// chmod setzt (projekt, lib) - die Verweigerung trifft jeden chmod.
func TestDirectRunPermFixFailsCounted(t *testing.T) {
	f := newDXFixture()
	f.src.tamper = func(d *memFS) { d.nodes["/srv/b/projekt/run.sh"].mode = 0o600 }
	f.dstMem.chmodErr = os.ErrPermission
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt"), dxNoConflict)
	if res.res.attrFailures != 3 || len(res.res.failures) != 0 || res.res.directFiles != 4 {
		t.Errorf("attrFailures=%d failures=%v directFiles=%d, erwartet 3/keine/4",
			res.res.attrFailures, res.res.failures, res.res.directFiles)
	}
	dxJobGone(t, f.srcMem, plan)
}

// dxSwapLstatFS meldet für einen Pfad nach dem Tausch einen Symlink (wie ein
// Angreifer, der im beschreibbaren Zielverzeichnis die Datei durch einen Link
// ersetzt) und zählt die Lstat-Aufrufe auf diesen Pfad. Alles andere reicht
// es an das memFS durch.
type dxSwapLstatFS struct {
	*memFS
	target  string
	swapped atomic.Bool
	lstats  atomic.Int32
}

// Lstat liefert für den Pfad nach dem Tausch einen Symlink.
func (z *dxSwapLstatFS) Lstat(p string) (os.FileInfo, error) {
	if p == z.target {
		z.lstats.Add(1)
		if z.swapped.Load() {
			return fakeFileInfo{name: "notiz.txt", mode: fs.ModeSymlink | 0o777}, nil
		}
	}
	return z.memFS.Lstat(p)
}

// TestDirectRunTopLevelSwapNotChmodded - Angriff: Die oberste Datei notiz.txt
// (Quelle 0600) kommt mit abweichenden Rechten (0644) an; bis zum Nachsetzen
// ist sie am Ziel durch einen Symlink ersetzt. SFTP-setstat folgte dem Link,
// ein chmod träfe eine fremde Datei: fixDirectAttrs prüft oberste Einträge
// frisch per Lstat und fasst nichts an (0 chmod auf den Pfad), zählt aber
// attrFailures 1 (nicht übernommen); directFiles bleibt 1. Gegenprobe ohne
// Tausch: Rechte werden gesetzt (0600), kein Fehler, und es gab mindestens
// eine frische Lstat-Abfrage auf den Pfad (die Prüfung läuft wirklich).
func TestDirectRunTopLevelSwapNotChmodded(t *testing.T) {
	const target = "/srv/b/notiz.txt"
	f := newDXFixture()
	w := &dxSwapLstatFS{memFS: f.dstMem, target: target}
	f.src.tamper = func(d *memFS) {
		d.nodes[target].mode = 0o644
		// Tausch erst nach rsync und Gegenprobe-Vorbereitung
		w.swapped.Store(true)
	}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "notiz.txt")
	req.dst = w
	res := dxRunCopy(t, context.Background(), req, dxNoConflict)
	if n := f.dstMem.callCount("chmod", target); n != 0 {
		t.Errorf("chmod trotz Tausch gegen einen Symlink: %d Aufrufe, erwartet 0", n)
	}
	if n := f.dstMem.callCount("chtimes", target); n != 0 {
		t.Errorf("Chtimes trotz Tausch: %d Aufrufe, erwartet 0", n)
	}
	if res.res.attrFailures != 1 || res.res.directFiles != 1 {
		t.Errorf("attrFailures=%d directFiles=%d, erwartet 1/1 (%+v)", res.res.attrFailures, res.res.directFiles, res.res)
	}
	if w.lstats.Load() < 1 {
		t.Error("keine frische Lstat-Prüfung des obersten Eintrags")
	}

	// Gegenprobe ohne Tausch: Rechte werden gesetzt, frisch geprüft
	g := newDXFixture()
	g.src.tamper = func(d *memFS) { d.nodes[target].mode = 0o644 }
	gp := g.plan(t, directModeRemote)
	resG := dxRunCopy(t, context.Background(), g.request(gp, "notiz.txt"), dxNoConflict)
	if n := g.dstMem.node(target); n == nil || n.mode.Perm() != 0o600 || resG.res.attrFailures != 0 {
		t.Errorf("ohne Tausch: notiz.txt = %+v, attrFailures %d, erwartet 0600 und 0", n, resG.res.attrFailures)
	}
	if g.dstMem.callCount("lstat", target) < 1 {
		t.Error("ohne Tausch: keine frische Lstat-Prüfung des obersten Eintrags")
	}
	dxJobGone(t, f.srcMem, plan)
	dxJobGone(t, g.srcMem, gp)
}
