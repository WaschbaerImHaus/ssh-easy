// Paket main - Tests: Gegenprobe, Änderungszeit, Esc nach rsync und Anzeige
// der Gegenprobe beim Direktweg (Build 94, Review-Fixes 2026-12-08)
//
// Prüft: veraltete Pläne (directPlan.matches), Wiederholung und Lstat-
// Ersatz bei gescheitertem ReadDir, fehlende Verzeichnisse ohne Lstat-
// Flut, untergeschobene Symlinks als Elternverzeichnis (Kette), Nachsetzen
// der Änderungszeit per SFTP (und deren Zählung bei Fehlern), Rechte der
// Verzeichnisse nach Esc, Esc während der Gegenprobe, Fortschrittsanzeige der
// Gegenprobe in allen 41 Sprachen und das Verwerfen später Ergebnisse einer
// älteren Vorprüfung (F5, Esc, F5).
//
// @author Kurt Ingwer
// @date   2026-12-09 15:05
package main

import (
	"context"
	"errors"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// dxFlakyFS ist ein Ziel, dessen ReadDir und Chtimes gezielt scheitern, das
// Lstat zählt und Symlinks in Vorfahren wie ein echter Server auflöst
// (follow). Alle Felder werden vor dem Start gesetzt.
type dxFlakyFS struct {
	*memFS
	mu sync.Mutex
	// failLeft - Pfad -> Zahl der noch scheiternden ReadDir-Aufrufe (-1 = immer)
	failLeft  map[string]int
	readCalls map[string]int
	// chtimesErr - Fehler für jedes Chtimes
	chtimesErr error
	// chtimesPaths - alle Chtimes-Pfade (auch gescheiterte)
	chtimesPaths []string
	// onReadDir - Haken vor jedem ReadDir
	onReadDir func(p string)
	// follow - ReadDir/Lstat lösen Symlinks im Elternpfad auf
	follow bool
	// lstats - alle Lstat-Pfade in Reihenfolge; mkdirSeen - nach dem ersten Mkdir
	lstats    []string
	mkdirSeen bool
	lstatN    atomic.Int64
}

// ReadDir scheitert je nach failLeft, folgt bei follow auch dem letzten Symlink.
func (f *dxFlakyFS) ReadDir(p string) ([]os.FileInfo, error) {
	if f.onReadDir != nil {
		f.onReadDir(p)
	}
	f.mu.Lock()
	if f.readCalls == nil {
		f.readCalls = map[string]int{}
	}
	f.readCalls[p]++
	if left := f.failLeft[p]; left != 0 {
		if left > 0 {
			f.failLeft[p]--
		}
		f.mu.Unlock()
		return nil, errors.New("permission denied (test)")
	}
	f.mu.Unlock()
	if f.follow {
		real, err := f.memFS.RealPath(p)
		if err != nil {
			return nil, os.ErrNotExist
		}
		p = real
	}
	return f.memFS.ReadDir(p)
}

// Lstat zählt den Aufruf; bei follow wird der Elternpfad aufgelöst.
func (f *dxFlakyFS) Lstat(p string) (os.FileInfo, error) {
	f.lstatN.Add(1)
	f.mu.Lock()
	f.lstats = append(f.lstats, p)
	f.mu.Unlock()
	if f.follow {
		dir, err := f.memFS.RealPath(path.Dir(p))
		if err != nil {
			return nil, os.ErrNotExist
		}
		p = path.Join(dir, path.Base(p))
	}
	return f.memFS.Lstat(p)
}

// Mkdir merkt, dass der Weg über lokal zu schreiben begann.
func (f *dxFlakyFS) Mkdir(p string) error {
	f.mu.Lock()
	f.mkdirSeen = true
	f.mu.Unlock()
	return f.memFS.Mkdir(p)
}

// Chmod folgt bei follow wie SFTP-setstat allen Symlinks im Pfad.
func (f *dxFlakyFS) Chmod(p string, mode os.FileMode) error {
	if f.follow {
		if real, err := f.memFS.RealPath(p); err == nil {
			p = real
		}
	}
	return f.memFS.Chmod(p, mode)
}

// Chtimes merkt den Pfad und scheitert bei chtimesErr.
func (f *dxFlakyFS) Chtimes(p string, a, m time.Time) error {
	f.mu.Lock()
	f.chtimesPaths = append(f.chtimesPaths, p)
	f.mu.Unlock()
	if f.chtimesErr != nil {
		return f.chtimesErr
	}
	return f.memFS.Chtimes(p, a, m)
}

// dxPerm prüft die Rechte eines Knotens im memFS.
func dxPerm(t *testing.T, m *memFS, want map[string]fs.FileMode) {
	t.Helper()
	for p, mode := range want {
		if n := m.node(p); n == nil || n.mode.Perm() != mode {
			t.Errorf("%s = %+v, erwartet Rechte %o", p, n, mode)
		}
	}
}

// TestDirectRunStalePlanGoesLocal prüft directPlan.matches: Gehört der Plan
// zu anderen Verzeichnissen als der Auftrag (spätes Ergebnis einer älteren
// Vorprüfung), startet nichts über rsync: alles läuft über lokal, genau eine
// Logzeile nennt den Grund, der Auftragsordner ist gelöscht. Ein passender
// Plan (und ein Plan mit nur anderem Quellordner) läuft nur bei Gleichheit
// beider Verzeichnisse direkt.
func TestDirectRunStalePlanGoesLocal(t *testing.T) {
	for _, tc := range []struct {
		name           string
		srcDir, dstDir string
		direct         bool
	}{
		{"passend", "/home/a", "/srv/b", true},
		{"anderes Ziel", "/home/a", "/srv/anders", false},
		{"andere Quelle", "/home/x", "/srv/b", false},
		{"leere Verzeichnisse", "", "", false},
		{"Ziel mit Schrägstrich am Ende", "/home/a", "/srv/b/", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDXFixture()
			plan := f.plan(t, directModeRemote)
			plan.srcDir, plan.dstDir = tc.srcDir, tc.dstDir
			res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
			if tc.direct {
				if res.res.directFiles == 0 || len(f.src.rsyncCalls()) != 1 {
					t.Errorf("passender Plan lief nicht direkt: %+v\n%s", res.res, f.log.text())
				}
				dxJobGone(t, f.srcMem, plan)
				return
			}
			if n := len(f.src.rsyncCalls()); n != 0 {
				t.Fatalf("rsync-Aufrufe = %d, erwartet 0", n)
			}
			if res.res.directFiles != 0 || res.res.files != 5 || res.res.directReason != directGuardFailed {
				t.Errorf("directFiles/files/directReason = %d/%d/%v, erwartet 0/5/directGuardFailed", res.res.directFiles, res.res.files, res.res.directReason)
			}
			if lines := f.log.containing("anderen Verzeichnissen"); len(lines) != 1 {
				t.Errorf("Logzeilen = %v, erwartet genau eine zum fremden Plan", lines)
			}
			if got, ok := f.dstMem.content("/srv/b/notiz.txt"); !ok || got != "hallo" {
				t.Errorf("notiz.txt = %q (da: %v), erwartet über lokal kopiert", got, ok)
			}
			dxJobGone(t, f.srcMem, plan)
		})
	}
	// matches einzeln, auch mit nil
	var none *directPlan
	if none.matches("/a", "/b") {
		t.Errorf("nil-Plan passt zu einem Auftrag")
	}
}

// TestDirectVerifyReadDirRetry prüft: Scheitert ReadDir der Gegenprobe EINMAL
// (kurzer Fehler), wird es wiederholt - zwei Aufrufe für das Verzeichnis, alles
// bleibt direkt, keine Rückfrage, keine Fehlermeldung, nichts läuft über lokal.
func TestDirectVerifyReadDirRetry(t *testing.T) {
	f := newDXFixture()
	flaky := &dxFlakyFS{memFS: f.dstMem, failLeft: map[string]int{"/srv/b/projekt": 1}}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt")
	req.dst = flaky
	res := dxRunCopy(t, context.Background(), req, dxNoConflict)
	if len(res.conflicts) != 0 || len(res.res.failures) != 0 || res.res.directFiles != 4 || res.res.files != 4 {
		t.Errorf("Ergebnis %+v, Rückfragen %v; erwartet 4 Dateien direkt ohne Rückfrage\n%s", res.res, res.conflicts, f.log.text())
	}
	if n := flaky.readCalls["/srv/b/projekt"]; n != 2 {
		t.Errorf("ReadDir-Aufrufe für projekt = %d, erwartet genau 2 (einmal wiederholt)", n)
	}
	if lines := f.log.containing("nicht lesbar"); len(lines) != 0 {
		t.Errorf("Logzeile zu nicht lesbaren Verzeichnissen trotz Wiederholung: %v", lines)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectVerifyLstatFallback prüft: Scheitert ReadDir dauerhaft (Rechte),
// prüft Lstat die Einträge einzeln. Der Teilbaum fällt nicht über lokal
// zurück (keine Überschreib-Rückfrage-Flut), alle Dateien zählen direkt, die
// Verzeichnisse bekommen ihre Rechte (nicht dauerhaft 0700), und genau eine
// Logzeile nennt die nicht lesbaren Verzeichnisse. Im F6-Fall wird die Quelle
// gelöscht, weil Lstat die Dateien belegt hat.
func TestDirectVerifyLstatFallback(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{false: "kopieren", true: "verschieben"}[move], func(t *testing.T) {
			f := newDXFixture()
			flaky := &dxFlakyFS{memFS: f.dstMem, failLeft: map[string]int{"/srv/b/projekt": -1}}
			plan := f.plan(t, directModeRemote)
			req := f.request(plan, "projekt")
			req.dst = flaky
			req.move = move
			res := dxRunCopy(t, context.Background(), req, dxNoConflict)
			if len(res.conflicts) != 0 || len(res.res.failures) != 0 || res.res.directFiles != 4 {
				t.Errorf("Ergebnis %+v, Rückfragen %v; erwartet 4 Dateien direkt ohne Rückfrage\n%s", res.res, res.conflicts, f.log.text())
			}
			dxPerm(t, f.dstMem, map[string]fs.FileMode{"/srv/b/projekt": 0o750, "/srv/b/projekt/lib": 0o755})
			if lines := f.log.containing("nicht lesbar"); len(lines) != 1 {
				t.Errorf("Logzeilen zu „nicht lesbar“ = %v, erwartet genau eine", lines)
			}
			if flaky.lstatN.Load() == 0 {
				t.Errorf("Lstat nie aufgerufen, erwartet als Ersatz für das ReadDir")
			}
			if move && dxHas(f.srcMem, "/home/a/projekt/main.go") {
				t.Errorf("F6: main.go in der Quelle erhalten, obwohl Lstat es belegt hat")
			}
			dxJobGone(t, f.srcMem, plan)
		})
	}
}

// TestDirectVerifyMissingDirNoLstatFlood prüft: Fehlt ein Zielverzeichnis
// (ReadDir ErrNotExist), fehlt alles darin - die Gegenprobe fragt die Kinder
// NICHT einzeln per Lstat ab (bei 30.000 Verzeichnissen eine Flut), und die
// Kinder laufen über lokal. Gezählt wird jeder Lstat unterhalb des
// fehlenden Verzeichnisses bis der Weg über lokal zu schreiben beginnt.
func TestDirectVerifyMissingDirNoLstatFlood(t *testing.T) {
	f := newDXFixture()
	f.srcMem.addFile("/home/a/projekt/lib/y.go", "y", 0o644, copyTestTime)
	f.src.tamper = func(d *memFS) {
		delete(d.nodes, "/srv/b/projekt/lib/x.go")
		delete(d.nodes, "/srv/b/projekt/lib/y.go")
		delete(d.nodes, "/srv/b/projekt/lib")
	}
	flaky := &dxFlakyFS{memFS: f.dstMem}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt")
	req.dst = flaky
	res := dxRunCopy(t, context.Background(), req, func(string) copyConflictAnswer { return copyAnswerSkip })
	flaky.mu.Lock()
	var flood []string
	for _, p := range flaky.lstats {
		if strings.HasPrefix(p, "/srv/b/projekt/lib/") {
			flood = append(flood, p)
		}
	}
	// Vor dem ersten Mkdir des Wegs über lokal darf kein Kind abgefragt sein
	early := 0
	for _, p := range flaky.lstats {
		if p == "/srv/b/projekt/lib" {
			break
		}
		if strings.HasPrefix(p, "/srv/b/projekt/lib/") {
			early++
		}
	}
	flaky.mu.Unlock()
	if early != 0 {
		t.Errorf("%d Lstat-Aufrufe für Kinder des fehlenden Verzeichnisses vor dessen Anlegen: %v", early, flood)
	}
	for _, p := range []string{"/srv/b/projekt/lib/x.go", "/srv/b/projekt/lib/y.go"} {
		if !dxHas(f.dstMem, p) {
			t.Errorf("%s fehlt am Ziel, erwartet über lokal nachkopiert", p)
		}
	}
	if res.res.directFiles != 3 || res.res.files != 5 {
		t.Errorf("directFiles/files = %d/%d, erwartet 3/5 (lib mit zwei Dateien über lokal)", res.res.directFiles, res.res.files)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectVerifyChainSymlinkParent prüft die Kette: Wird ein Zielverzeichnis
// nach rsync durch einen Symlink auf ein anderes Verzeichnis mit passenden
// Dateien ersetzt, belegt NICHTS darunter (ReadDir und Lstat folgen dem
// Symlink, die Datei dort wäre sonst „richtig“). Bei F6 und „Überspringen“
// bleibt die Quelle der Dateien darunter erhalten, und sie zählen nicht direkt.
func TestDirectVerifyChainSymlinkParent(t *testing.T) {
	f := newDXFixture()
	f.dstMem.addFile("/srv/b/fremd/x.go", "x", 0o644, copyTestTime)
	f.src.tamper = func(d *memFS) {
		delete(d.nodes, "/srv/b/projekt/lib/x.go")
		delete(d.nodes, "/srv/b/projekt/lib")
		d.nodes["/srv/b/projekt/lib"] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/srv/b/fremd"}
	}
	flaky := &dxFlakyFS{memFS: f.dstMem, follow: true}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt")
	req.dst = flaky
	req.move = true
	res := dxRunCopy(t, context.Background(), req, func(string) copyConflictAnswer { return copyAnswerSkip })
	if !dxHas(f.srcMem, "/home/a/projekt/lib/x.go") {
		t.Errorf("Quelle lib/x.go gelöscht, obwohl sie nur über einen Symlink „belegt“ schien")
	}
	if res.res.directFiles != 3 {
		t.Errorf("directFiles = %d, erwartet 3 (x.go unter dem Symlink zählt nicht)", res.res.directFiles)
	}
	if n := f.dstMem.node("/srv/b/projekt/lib"); n == nil || n.mode&fs.ModeSymlink == 0 {
		t.Errorf("der untergeschobene Symlink wurde verändert: %+v", n)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunMtimeFixed prüft: Weicht die Änderungszeit einer angekommenen
// Datei ab (rsync konnte sie nicht setzen), setzt die Gegenprobe sie per SFTP
// nach, ohne neu zu kopieren: Zeit gleich der Quelle, keine Rückfrage, nichts
// über lokal, keine Attributfehler, genau eine Logzeile. Gleiche Zeiten lösen
// nichts aus (keine Logzeile im Normalfall).
func TestDirectRunMtimeFixed(t *testing.T) {
	f := newDXFixture()
	f.src.tamper = func(d *memFS) { d.nodes["/srv/b/projekt/main.go"].modTime = time.Unix(42, 0) }
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt"), dxNoConflict)
	if n := f.dstMem.node("/srv/b/projekt/main.go"); n == nil || !n.modTime.Equal(copyTestTime) {
		t.Errorf("main.go = %+v, erwartet Zeit der Quelle", n)
	}
	if res.res.attrFailures != 0 || res.res.directFiles != 4 || len(res.conflicts) != 0 || res.lastRoute() != copyRouteRemote {
		t.Errorf("Ergebnis %+v, Rückfragen %v, Weg %v", res.res, res.conflicts, res.lastRoute())
	}
	if lines := f.log.containing("Änderungszeit bei 1 Dateien"); len(lines) != 1 {
		t.Errorf("Logzeilen = %v, erwartet genau eine zur Zeit", lines)
	}
	dxJobGone(t, f.srcMem, plan)

	g := newDXFixture()
	planG := g.plan(t, directModeRemote)
	dxRunCopy(t, context.Background(), g.request(planG, "projekt"), dxNoConflict)
	if lines := g.log.containing("Änderungszeit"); len(lines) != 0 {
		t.Errorf("Zeitkorrektur ohne Abweichung: %v", lines)
	}
}

// TestDirectRunMtimeFixFailsCounted prüft: Scheitert Chtimes am Ziel (z. B.
// eingeschränkter Hoster), zählt jeder Fehlschlag als Attributfehler: die Datei
// plus die zwei Verzeichnisse von finishDirs ergeben 3 - kein Fehler im
// Ergebnis, keine Rückfrage. F6 löscht die Quelle trotzdem (Inhalt ist belegt).
func TestDirectRunMtimeFixFailsCounted(t *testing.T) {
	f := newDXFixture()
	f.src.tamper = func(d *memFS) { d.nodes["/srv/b/projekt/main.go"].modTime = time.Unix(42, 0) }
	flaky := &dxFlakyFS{memFS: f.dstMem, chtimesErr: errors.New("setstat denied")}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt")
	req.dst = flaky
	req.move = true
	res := dxRunCopy(t, context.Background(), req, dxNoConflict)
	if res.res.attrFailures != 3 || res.res.directFiles != 4 || len(res.res.failures) != 0 || len(res.conflicts) != 0 {
		t.Errorf("Ergebnis %+v, Rückfragen %v; erwartet attrFailures 3, 4 direkt, keine Fehler\n%s", res.res, res.conflicts, f.log.text())
	}
	if dxHas(f.srcMem, "/home/a/projekt/main.go") {
		t.Errorf("F6: Quelle main.go erhalten, obwohl die Datei belegt ist (nur die Zeit scheiterte)")
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunMtimeSymlinkSkipped prüft: Bei einem Symlink mit abweichender
// Zeit setzt die Gegenprobe keine Zeit (SFTP-setstat folgte dem Link und
// änderte das Ziel des Links). Chtimes wird nie für den Link aufgerufen.
func TestDirectRunMtimeSymlinkSkipped(t *testing.T) {
	f := newDXFixture()
	f.srcMem.nodes["/home/a/projekt/aktuell"].modTime = copyTestTime
	f.src.tamper = func(d *memFS) { d.nodes["/srv/b/projekt/aktuell"].modTime = time.Unix(42, 0) }
	flaky := &dxFlakyFS{memFS: f.dstMem}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt")
	req.dst = flaky
	res := dxRunCopy(t, context.Background(), req, dxNoConflict)
	for _, p := range flaky.chtimesPaths {
		if strings.HasSuffix(p, "/aktuell") {
			t.Errorf("Chtimes für den Symlink %s aufgerufen", p)
		}
	}
	if res.res.directFiles != 4 || res.res.attrFailures != 0 {
		t.Errorf("Ergebnis %+v, erwartet 4 direkt ohne Attributfehler", res.res)
	}
	dxJobGone(t, f.srcMem, plan)
}

// escFixture baut eine Quelle mit tiefem Baum (lib/tief mit 0705) und lässt
// den simulierten rsync nach dem Anlegen alles mit 0700 zurück und Esc
// auslösen. Liefert Fixture, Kontext und cancel.
func escFixture(t *testing.T, tamper func(d *memFS)) (*dxFixture, context.Context, context.CancelFunc) {
	t.Helper()
	f := newDXFixture()
	f.srcMem.addFile("/home/a/projekt/lib/tief/y.txt", "y", 0o644, copyTestTime)
	f.srcMem.nodes["/home/a/projekt/lib/tief"].mode = fs.ModeDir | 0o705
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f.src.tamper = func(d *memFS) {
		if tamper != nil {
			tamper(d)
		}
		cancel()
	}
	return f, ctx, cancel
}

// TestDirectRunEscAfterRsyncFixesDirPerms prüft: Esc, nachdem rsync die
// Verzeichnisse mit 0700 angelegt hat: Sie bekommen trotzdem ihre Rechte
// (0750/0755/0705 statt dauerhaft 0700), der Vorgang gilt als abgebrochen und
// „Übertragenes bleibt“ (directInterrupted), nichts wird gezählt und nichts
// nachkopiert.
func TestDirectRunEscAfterRsyncFixesDirPerms(t *testing.T) {
	f, ctx, _ := escFixture(t, func(d *memFS) { delete(d.nodes, "/srv/b/projekt/lib/tief/y.txt") })
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, ctx, f.request(plan, "projekt"), nil)
	if !res.res.cancelled || !res.res.directInterrupted || res.res.directFiles != 0 || res.res.files != 0 {
		t.Errorf("Ergebnis %+v, erwartet abgebrochen, unterbrochen, nichts gezählt", res.res)
	}
	dxPerm(t, f.dstMem, map[string]fs.FileMode{"/srv/b/projekt": 0o750, "/srv/b/projekt/lib": 0o755, "/srv/b/projekt/lib/tief": 0o705})
	if dxHas(f.dstMem, "/srv/b/projekt/lib/tief/y.txt") {
		t.Errorf("y.txt am Ziel: nach Esc wird nichts nachkopiert")
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunEscSymlinkNotFollowed prüft: Wird ein von rsync angelegtes
// Verzeichnis nach Esc durch einen Symlink auf ein fremdes Verzeichnis ersetzt,
// bekommt das Linkziel KEINE neuen Rechte (Lstat statt Stat, nur echte
// Verzeichnisse): geheim bleibt bei 0711.
func TestDirectRunEscSymlinkNotFollowed(t *testing.T) {
	f, ctx, _ := escFixture(t, func(d *memFS) {
		for _, p := range []string{"/srv/b/projekt/lib/tief/y.txt", "/srv/b/projekt/lib/tief", "/srv/b/projekt/lib/x.go", "/srv/b/projekt/lib"} {
			delete(d.nodes, p)
		}
		d.nodes["/srv/b/projekt/lib"] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/srv/b/geheim"}
	})
	// geheim enthält gleichnamige Verzeichnisse: Wer dem Symlink in lib folgt,
	// träfe geheim/tief (Quelle: 0705) - es muss bei 0711 bleiben
	f.dstMem.addDir("/srv/b/geheim", 0o711)
	f.dstMem.addDir("/srv/b/geheim/tief", 0o711)
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt")
	req.dst = &dxFlakyFS{memFS: f.dstMem, follow: true}
	dxRunCopy(t, ctx, req, nil)
	dxPerm(t, f.dstMem, map[string]fs.FileMode{"/srv/b/geheim": 0o711, "/srv/b/geheim/tief": 0o711, "/srv/b/projekt": 0o750})
}

// TestDirectRunEscDuringVerify prüft Esc mitten in der Gegenprobe (im ReadDir):
// abgebrochen und unterbrochen (der Hinweis „Übertragenes bleibt“ fehlte früher),
// nichts gezählt, Rechte der Verzeichnisse gesetzt, nichts über lokal, keine
// Rückfrage.
func TestDirectRunEscDuringVerify(t *testing.T) {
	f := newDXFixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	flaky := &dxFlakyFS{memFS: f.dstMem, onReadDir: func(string) { cancel() }}
	plan := f.plan(t, directModeRemote)
	req := f.request(plan, "projekt", "notiz.txt")
	req.dst = flaky
	req.move = true
	res := dxRunCopy(t, ctx, req, nil)
	if !res.res.cancelled || !res.res.directInterrupted || res.res.directFiles != 0 || len(res.conflicts) != 0 {
		t.Errorf("Ergebnis %+v, Rückfragen %v; erwartet abgebrochen und unterbrochen", res.res, res.conflicts)
	}
	dxPerm(t, f.dstMem, map[string]fs.FileMode{"/srv/b/projekt": 0o750, "/srv/b/projekt/lib": 0o755})
	if !dxHas(f.srcMem, "/home/a/notiz.txt") || !dxHas(f.srcMem, "/home/a/projekt/main.go") {
		t.Errorf("F6 nach Esc in der Gegenprobe: Quelle gelöscht")
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunVerifyProgress prüft die Anzeige der Gegenprobe: Mindestens eine
// Meldung hat verifying, verifyTotal ist die Zahl der Elternverzeichnisse (hier
// 3: Wurzel, projekt, projekt/lib), der Zähler nie größer, die letzte Meldung
// hat verifying aus (die Anzeige bleibt nicht hängen), auch nach Esc.
func TestDirectRunVerifyProgress(t *testing.T) {
	f := newDXFixture()
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "projekt", "notiz.txt"), nil)
	saw := false
	for _, p := range res.progress {
		if p.verifying {
			saw = true
			if p.verifyTotal != 3 || p.verifiedDirs > p.verifyTotal || p.verifiedDirs < 0 {
				t.Errorf("Gegenprobe %d/%d, erwartet Gesamtzahl 3", p.verifiedDirs, p.verifyTotal)
			}
		}
	}
	if !saw {
		t.Errorf("keine Meldung mit verifying")
	}
	if len(res.progress) == 0 || res.progress[len(res.progress)-1].verifying {
		t.Errorf("letzte Meldung hat verifying noch an")
	}
	dxJobGone(t, f.srcMem, plan)

	// Esc in der Gegenprobe: Anzeige aus
	g := newDXFixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	flaky := &dxFlakyFS{memFS: g.dstMem, onReadDir: func(string) { cancel() }}
	planG := g.plan(t, directModeRemote)
	req := g.request(planG, "projekt")
	req.dst = flaky
	res2 := dxRunCopy(t, ctx, req, nil)
	if n := len(res2.progress); n > 0 && res2.progress[n-1].verifying {
		t.Errorf("nach Esc blieb verifying an")
	}
	dxJobGone(t, g.srcMem, planG)
}

// TestCopyDialogVerifyingAllLanguages prüft den Fortschrittsdialog der
// Gegenprobe in allen 41 Sprachen und mehreren Zahlen (0, mitten, voll, riesig,
// Gesamtzahl 0): Titel, Weg-Zeile, Text mit beiden Zahlen, Balken mit Prozent;
// keine Zeile breiter als die Innenbreite (Zellbreite, auch CJK und arabisch),
// kein Formatfehler, kein Rohschlüssel; ganze Ansicht in Bildschirmgröße.
func TestCopyDialogVerifyingAllLanguages(t *testing.T) {
	counts := [][2]int{{0, 30000}, {7, 30000}, {30000, 30000}, {0, 0}, {1234567, 9876543}}
	for _, opt := range AvailableLanguages {
		for _, c := range counts {
			m := AppModel{}
			m.language = opt.Code
			m.state = ViewFileManager
			m.fm.dialog = fmDialogCopying
			m.fm.copy.copyProgress = copyProgress{route: copyRouteRemote, verifying: true, verifiedDirs: c[0], verifyTotal: c[1]}
			// Breit genug ohne Umbruch: der Text mit beiden Zahlen steht da
			_, wide, _ := m.fmDialogLines(400)
			if want := fmt.Sprintf(extraText(opt.Code, txtFMDirectVerifying), c[0], c[1]); !strings.Contains(strings.Join(wide, "\n"), want) {
				t.Errorf("%s %v: Dialog ohne %q:\n%s", opt.Code, c, want, strings.Join(wide, "\n"))
			}
			for _, inner := range []int{60, 30, 12} {
				_, lines, help := m.fmDialogLines(inner)
				joined := strings.Join(lines, "\n")
				if strings.Contains(joined, "%!") || strings.Contains(joined, "fm_direct_") {
					t.Errorf("%s %v: Formatfehler oder Rohschlüssel: %q", opt.Code, c, joined)
				}
				if !strings.Contains(joined, "%") {
					t.Errorf("%s %v: kein Prozentwert im Balken: %q", opt.Code, c, joined)
				}
				for _, l := range lines {
					if w := lipgloss.Width(l); w > inner {
						t.Errorf("%s %v inner %d: Zeile %q hat Breite %d", opt.Code, c, inner, l, w)
					}
				}
				if help == "" {
					t.Errorf("%s: Tastenhilfe leer", opt.Code)
				}
			}
		}
	}
}

// TestDirectStaleCheckAfterEscIgnored prüft das Verwerfen später Ergebnisse
// (UI): F5, Esc, F5 - die Vorprüfung der ERSTEN Runde liefert verspätet
// directOK samt Plan, bekommt aber eine alte Nummer (Zähler der Sitzung, nie
// zurückgesetzt): Das Modell bleibt im Wartedialog der zweiten Runde, der Plan
// wird aufgeräumt, es startet nichts. Erst das Ergebnis der zweiten Runde führt
// zum Risikohinweis. Gegenprobe im Code: setzt man den Zähler in fmCopyState
// zurück, trügen beide Runden dieselbe Nummer und der Test würde rot.
// Build 95: Esc im Wartedialog meldet den Abbruch an den wartenden Vorgang;
// dessen Ergebnis (abgebrochen, danach Neuladen der Fenster) wird abgearbeitet,
// bevor die zweite Runde beginnt.
func TestDirectStaleCheckAfterEscIgnored(t *testing.T) {
	u := newDXUI(t, true)
	cmd1 := u.confirm(t, "notiz.txt", "f5")
	if u.m.fm.dialog != fmDialogDirectCheck || cmd1 == nil {
		t.Fatalf("erste Runde: Dialog %v", u.m.fm.dialog)
	}
	first := u.m.fm.copy.directCheck
	late := cfExec(t, cmd1) // die erste Vorprüfung läuft zu Ende, noch nicht zugestellt
	if _, ok := late.(fmDirectCheckedMsg); !ok {
		t.Fatalf("Nachricht %T", late)
	}
	var reload tea.Cmd
	u.m, reload = cfUIDrive(t, u.m, u.key("esc"))
	u.m = runCmd(t, u.m, reload)
	if u.m.fm.dialog != fmDialogNone {
		t.Fatalf("nach Esc Dialog %v", u.m.fm.dialog)
	}
	cmd2 := u.confirm(t, "notiz.txt", "f5")
	if u.m.fm.dialog != fmDialogDirectCheck || cmd2 == nil {
		t.Fatalf("zweite Runde: Dialog %v", u.m.fm.dialog)
	}
	if u.m.fm.copy.directCheck == first {
		t.Fatalf("beide Runden tragen die Nummer %d", first)
	}
	// Das späte Ergebnis der ersten Runde trifft ein
	updated, follow := u.m.Update(late)
	u.m = updated.(AppModel)
	if follow != nil || u.m.fm.dialog != fmDialogDirectCheck || u.m.fm.copy.directPlan != nil {
		t.Errorf("spätes Ergebnis: Dialog %v, Kommando %v, Plan %v; erwartet Wartedialog unverändert", u.m.fm.dialog, follow != nil, u.m.fm.copy.directPlan != nil)
	}
	// Das Ergebnis der zweiten Runde gilt
	updated, _ = u.m.Update(cfExec(t, cmd2))
	u.m = updated.(AppModel)
	if u.m.fm.dialog != fmDialogDirectRisk || u.m.fm.copy.directPlan == nil {
		t.Fatalf("zweite Runde: Dialog %v, Plan %v; erwartet Risikohinweis", u.m.fm.dialog, u.m.fm.copy.directPlan != nil)
	}
	if n := len(u.own.rsyncCalls()); n != 0 {
		t.Errorf("rsync lief aus einem verspäteten Ergebnis (%d)", n)
	}
	u.m.fm.copy.directPlan.discard()
	u.clean()
}
