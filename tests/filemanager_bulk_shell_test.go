// Paket main - Tests: rm- und mkdir-Befehl mit echter /bin/sh und echtem GNU rm
// (Audit Build 92: festes Arbeitsverzeichnis)
//
// Die Tests in filemanager_bulk_*_test.go prüfen die Abläufe mit Fakes; hier
// läuft der ECHTE feste Befehl (bulkRemoveCommand, bulkMkdirCommand) mit
// /bin/sh, xargs und GNU rm auf dem echten Dateisystem eines Testordners:
//   - Angriff über runDelete (Austausch des Fensterverzeichnisses mitten im
//     Löschen, nur Linux): Das Opferverzeichnis bleibt, nichts wird als
//     gelöscht gemeldet, jeder Eintrag meldet errDeleteRace. Kontrolle: der
//     alte Befehl mit absoluten Pfaden löscht das Opfer (so beweist der Test
//     seine eigene Schärfe).
//   - Ohne Austausch: Sonderzeichen in Basis und Namen sind wörtlich.
//   - Kopfprüfung: Exit 90 bis 93 (Kopfzeilen fehlen, cd scheitert, Basis
//     über Symlink, Prüfdatei fehlt oder ist ein Symlink), jeweils ohne dass
//     etwas gelöscht oder angelegt wird.
//   - Leerraum am Rand der Basis (Audit-Gegenprobe Build 92): "IFS= read -r d"
//     trägt die Last der Kopfzeile. Ohne "IFS=" kürzt read die Basis "X " zu
//     "X", und der Befehl arbeitet in einem vorhandenen Geschwister "X".
//     Geprüft mit dem festen Befehl (Geschwister bleibt unberührt, rohe Basis
//     mit Leerraum am Rand scheitert mit 91) und mit dem Mutanten ohne IFS=
//     (dort geschieht der Schaden: Gegenprobe, die den Test scharf beweist).
//
// Das Dateisystem wird über localFS bedient; shellBulkFS ergänzt die
// Massenbefehle (bulkExecer) und führt sie mit /bin/sh in einem leeren
// Arbeitsordner aus (ein Fehler im Befehl könnte so nie Dateien des Projekts
// treffen). Alles läuft in t.TempDir(). Ohne Linux, /bin/sh, xargs oder GNU rm
// werden die Tests übersprungen.
//
// @author Kurt Ingwer
// @date   2026-12-01 20:12
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// sec92Probe ist ein gültiger Prüfdateiname (16 Kleinbuchstaben-Hex).
const sec92Probe = ".ssh-easy-probe-0123456789abcdef.tmp"

// shellBulkFS ist localFS plus Massenbefehle, die den ECHTEN festen Befehl mit
// /bin/sh ausführen. stdin baut bulkJobInput wie sftpFS.runBulk; Exit 90 bis 93
// ergibt wie dort ein bulkGuardError.
type shellBulkFS struct {
	remoteFS
	// Arbeitsordner der Shell (leer, fremd zum Test: ein Fehler im Befehl
	// träfe nur ihn)
	dir string
	// legacy: alter Befehl mit absoluten Pfaden (Kontrolle des Angriffs)
	legacy bool
	// text ersetzt den Befehlstext (Mutanten); nil = fester Text
	text func(cmd bulkCommand) string
	// outer ist die Shell, die den Befehlstext wie ein sshd als Login-Shell
	// ausführt (leer = /bin/sh); pathDir wird dem PATH vorangestellt (ein
	// Ordner mit "sh" als Verweis auf die innere Shell des Befehls)
	outer, pathDir string
	// onStart läuft in runBulk, sobald ein Lauf mit Einträgen (mehr als nur
	// die Prüfdatei) gestartet ist, also beim echten rm und nie im Vorab-Lauf
	onStart func()
	mu      sync.Mutex
	// gesperrte Befehle, bestandener Vorab-Lauf, Zahl der Läufe
	disabled map[bulkCommand]bool
	same     bool
	runs     int
}

// newShellBulkFS legt localFS und den Arbeitsordner an.
func newShellBulkFS(t *testing.T) *shellBulkFS {
	t.Helper()
	base, err := newLocalFS()
	if err != nil {
		t.Fatal(err)
	}
	return &shellBulkFS{remoteFS: base, dir: t.TempDir()}
}

func (s *shellBulkFS) bulkAvailable(context.Context, bulkCommand) (bool, string, error) {
	return true, "", nil
}

func (s *shellBulkFS) disableBulk(cmd bulkCommand) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disabled == nil {
		s.disabled = map[bulkCommand]bool{}
	}
	s.disabled[cmd] = true
}

func (s *shellBulkFS) isDisabled(cmd bulkCommand) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disabled[cmd]
}

func (s *shellBulkFS) bulkSameTree() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.same }
func (s *shellBulkFS) markBulkSameTree()  { s.mu.Lock(); defer s.mu.Unlock(); s.same = true }

// runCount liefert die Zahl der bisherigen Läufe.
func (s *shellBulkFS) runCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs
}

// runBulk führt den Befehl mit /bin/sh aus (siehe Typkommentar).
func (s *shellBulkFS) runBulk(ctx context.Context, cmd bulkCommand, paths []string) error {
	s.mu.Lock()
	s.runs++
	s.mu.Unlock()
	text, _ := bulkCommandText(cmd)
	if s.text != nil {
		text = s.text(cmd)
	}
	var input []byte
	var err error
	if s.legacy {
		// Bis Build 91: absolute Pfade, kein Arbeitsverzeichnis
		text = `sh -c 'LC_ALL=C exec xargs -0 rm -rf --one-file-system --'`
		input, err = bulkInput(paths)
	} else {
		input, err = bulkJobInput(cmd, paths)
	}
	if err != nil {
		return err
	}
	return s.exec(ctx, text, input, len(paths) > 1)
}

// exec führt text mit input aus; withEntries meldet onStart.
func (s *shellBulkFS) exec(ctx context.Context, text string, input []byte, withEntries bool) error {
	outer := s.outer
	if outer == "" {
		outer = "/bin/sh"
	}
	c := exec.CommandContext(ctx, outer, "-c", text)
	c.Dir = s.dir
	if s.pathDir != "" {
		c.Env = append(os.Environ(), "PATH="+s.pathDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	c.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		return err
	}
	if withEntries && s.onStart != nil {
		s.onStart()
	}
	err := c.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if code := ee.ExitCode(); code >= bulkExitInput && code <= bulkExitProbe {
			return fmt.Errorf("%w (%s)", &bulkGuardError{code: code}, err)
		}
	}
	if err == nil && stderr.Len() > 0 {
		return errors.New("stderr: " + stderr.String())
	}
	return err
}

// sec92Require überspringt den Test ohne Linux, /bin/sh, xargs oder GNU rm.
func sec92Require(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("nur Linux (echte /bin/sh und GNU rm)")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh fehlt")
	}
	bulkRequireGNU(t)
}

// sec92Root liefert ein kanonisches Testverzeichnis (ohne Symlink im Pfad,
// sonst scheitert pwd -P an der Wurzel selbst).
func sec92Root(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// sec92Write legt eine Datei samt Elternverzeichnissen an.
func sec92Write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// sec92MakeFiles legt n leere Dateien in dir an (gleichzeitig, sonst dauert
// der Aufbau von 40.000 Dateien zu lange).
func sec92MakeFiles(t *testing.T, dir string, n int) {
	t.Helper()
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; i < n; i += workers {
				f, err := os.OpenFile(filepath.Join(dir, "f"+strconv.Itoa(i)), os.O_CREATE|os.O_WRONLY, 0o644)
				if err != nil {
					select {
					case errs <- err:
					default:
					}
					return
				}
				_ = f.Close()
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
}

// sec92Mutant liefert den Befehlstext ohne den Teil remove und bricht den Test
// ab, wenn der Teil im festen Text nicht (mehr) vorkommt (dann ist der Mutant
// kein Mutant und der Test muss an den neuen Text angepasst werden).
func sec92Mutant(t *testing.T, text, remove string) string {
	t.Helper()
	if strings.Count(text, remove) != 1 {
		t.Fatalf("Befehlstext enthält %q nicht genau einmal: %q", remove, text)
	}
	return strings.Replace(text, remove, "", 1)
}

// sec92RaceResult sammelt das Ergebnis eines Angriffslaufs.
type sec92RaceResult struct {
	// Opferdatei (etc/ssl/cert.pem) noch da?
	victimAlive bool
	result      deleteResult
	// Der Austausch kam zu spät (rm war schon am zweiten Eintrag): Lauf
	// unbrauchbar
	late bool
	// Der Austausch wurde ausgeführt
	swapped bool
}

// sec92RunRace stellt den Angriff nach: root räumt <root>/home/alice/junk auf
// und markiert "aaa-big" (40.000 Dateien) und "ssl". Sobald rm im großen
// Verzeichnis arbeitet, benennt "alice" junk in junk.old um und legt den
// Symlink junk -> <root>/etc an. Synchronisiert wird über das Dateisystem: Die
// Änderungszeit von aaa-big springt, sobald rm die erste Datei löscht (vorher
// auf einen festen alten Wert gesetzt), nie über feste Wartezeiten.
func sec92RunRace(t *testing.T, legacy bool) sec92RaceResult {
	t.Helper()
	sec92Require(t)
	const n = 40000
	root := sec92Root(t)
	victim := filepath.Join(root, "etc")
	sec92Write(t, filepath.Join(victim, "ssl", "cert.pem"), "zertifikat")
	sec92Write(t, filepath.Join(victim, "passwd"), "root")
	junk := filepath.Join(root, "home", "alice", "junk")
	big := filepath.Join(junk, "aaa-big")
	if err := os.MkdirAll(big, 0o755); err != nil {
		t.Fatal(err)
	}
	sec92MakeFiles(t, big, n)
	sec92Write(t, filepath.Join(junk, "ssl", "eigene.txt"), "gehört dem Fenster")
	// Der Austausch ist vorbereitet: ein Symlink neben junk, später per
	// rename an dessen Stelle (zwei Systemaufrufe, kein Zeitfenster)
	prepared := filepath.Join(root, "home", "alice", "prepared-link")
	if err := os.Symlink(victim, prepared); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2001, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(big, old, old); err != nil {
		t.Fatal(err)
	}
	fsys := newShellBulkFS(t)
	fsys.legacy = legacy
	var out sec92RaceResult
	fsys.onStart = func() {
		// Warten, bis rm im großen Verzeichnis löscht (Änderungszeit springt)
		deadline := time.Now().Add(20 * time.Second)
		for {
			st, err := os.Stat(big)
			if err != nil || !st.ModTime().Equal(old) {
				break
			}
			if time.Now().After(deadline) {
				t.Error("rm hat nach 20 s noch keine Datei gelöscht")
				return
			}
			runtime.Gosched()
		}
		// Ist rm noch vor dem zweiten Eintrag? Sonst wäre der Austausch zu spät
		if _, err := os.Lstat(filepath.Join(junk, "ssl")); err != nil {
			out.late = true
			return
		}
		if err := os.Rename(junk, junk+".old"); err != nil {
			t.Errorf("Umbenennen: %v", err)
			return
		}
		if err := os.Rename(prepared, junk); err != nil {
			t.Errorf("Symlink anlegen: %v", err)
			return
		}
		out.swapped = true
	}
	res, _ := bulkDeleteRunIn(t, context.Background(), fsys, filepath.ToSlash(junk), "aaa-big", "ssl")
	out.result = res
	if _, err := os.Stat(filepath.Join(victim, "ssl", "cert.pem")); err == nil {
		out.victimAlive = true
	}
	if out.late {
		t.Skip("Austausch kam zu spät (rm war schon am zweiten Eintrag): Lauf unbrauchbar")
	}
	if !out.swapped {
		t.Fatal("der Austausch wurde nicht ausgeführt")
	}
	// Was der Angreifer nicht angefasst haben darf
	if got, err := os.ReadFile(filepath.Join(victim, "passwd")); err != nil || string(got) != "root" {
		t.Errorf("etc/passwd verändert: %q, %v", got, err)
	}
	return out
}

// TestSec92RaceKeepsVictimThroughRunDelete - Der Fund des Audits (Build 92,
// HOCH) über den ganzen Weg runDelete -> bulkDelete -> echter Befehl: Während
// rm den großen ersten Eintrag leert, wird das Fensterverzeichnis gegen einen
// Symlink auf ein fremdes Verzeichnis (etc) getauscht. Erwartet: etc/ssl
// bleibt, kein Eintrag gilt als gelöscht (deletedNames leer, bulk 0), und jeder
// der beiden Einträge meldet errDeleteRace (kein stiller Erfolg, kein
// Weiterlöschen über den neuen Pfad). Synchronisation über das Verschwinden
// von Dateien, nicht über Zeit.
func TestSec92RaceKeepsVictimThroughRunDelete(t *testing.T) {
	r := sec92RunRace(t, false)
	if !r.victimAlive {
		t.Error("etc/ssl/cert.pem wurde gelöscht: rm folgte dem untergeschobenen Symlink")
	}
	if len(r.result.deletedNames) != 0 || r.result.bulk != 0 {
		t.Errorf("stiller Erfolg trotz Austausch: deletedNames %q, bulk %d", r.result.deletedNames, r.result.bulk)
	}
	race := 0
	for _, f := range r.result.failures {
		if errors.Is(f.err, errDeleteRace) {
			race++
		} else {
			t.Errorf("anderer Fehler für %s: %v", f.path, f.err)
		}
	}
	if race != 2 {
		t.Errorf("errDeleteRace %d Mal, erwartet 2 (aaa-big und ssl): %s", race, failureErrors(r.result.failures))
	}
}

// TestSec92RaceLegacyCommandDeletesVictim - Kontrolle zum Angriffstest: Mit dem
// alten Befehl (absolute Pfade, kein Arbeitsverzeichnis) löscht derselbe
// Ablauf das Opfer etc/ssl. Ohne diese Kontrolle wüsste man nicht, ob der
// Angriffstest überhaupt einen Angriff nachstellt (ein zu später Austausch
// ließe ihn auch mit dem alten Befehl grün).
func TestSec92RaceLegacyCommandDeletesVictim(t *testing.T) {
	r := sec92RunRace(t, true)
	if r.victimAlive {
		t.Error("der alte Befehl hat etc/ssl nicht gelöscht: der Angriff ist nicht nachgestellt")
	}
}

// TestSec92NoSwapDeletesLiterally - Ohne Austausch löscht der feste Befehl
// ganz normal, und Sonderzeichen sind wörtlich: Namen mit Leerzeichen, führendem
// "-" (nie eine Option), Umlaut, Semikolon, Dollar, Backticks, Hochkommas,
// Stern und "--"; Basisverzeichnisse mit Leerzeichen am Rand, "$x", "-rf",
// Backslash und Hochkomma (Randfälle der Kopfzeile: read -r, IFS leer, "$d" in
// Anführungszeichen). "keep" bleibt, es entsteht nie eine Datei durch
// eingeschleusten Befehl, und es laufen genau zwei Befehle (Vorab-Lauf und
// echter Lauf), alle Einträge über rm (bulk).
func TestSec92NoSwapDeletesLiterally(t *testing.T) {
	sec92Require(t)
	names := []string{
		"a b", "-rf", "ä", "x;y", "$HOME", "`touch PWNED1`", "$(touch PWNED2)", ";touch PWNED3",
		"a'b", `"q"`, "*", "?", "--", "-", " lead", "trail ", "a|b", "a&b", "a>b", "~", "#c",
	}
	for _, base := range []string{
		"p a$x/-rf", " sp  /tr ", `b\s/q'"`, "z*/[x]", "lang/" + strings.Repeat("d", 200),
	} {
		t.Run(base, func(t *testing.T) {
			root := sec92Root(t)
			dir := filepath.Join(root, filepath.FromSlash(base))
			for _, n := range names {
				sec92Write(t, filepath.Join(dir, n, "unter", "datei.txt"), "x")
			}
			sec92Write(t, filepath.Join(dir, "keep"), "bleibt")
			fsys := newShellBulkFS(t)
			res, _ := bulkDeleteRunIn(t, context.Background(), fsys, filepath.ToSlash(dir), names...)
			if len(res.failures) != 0 {
				t.Errorf("Fehler: %s", failureErrors(res.failures))
			}
			if res.bulk != len(names) || len(res.deletedNames) != len(names) {
				t.Errorf("bulk %d, deletedNames %d, erwartet je %d", res.bulk, len(res.deletedNames), len(names))
			}
			if got := fsys.runCount(); got != 2 {
				t.Errorf("%d Befehle, erwartet 2 (Vorab-Lauf und echter Lauf)", got)
			}
			ents, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var left []string
			for _, e := range ents {
				left = append(left, e.Name())
			}
			sort.Strings(left)
			if strings.Join(left, "|") != "keep" {
				t.Errorf("übrig = %q, erwartet nur keep (keine Prüfdatei, nichts anderes)", left)
			}
			// Kein Name wurde als Befehl ausgeführt
			for _, where := range []string{root, fsys.dir, dir} {
				_ = filepath.WalkDir(where, func(p string, d os.DirEntry, err error) error {
					if err == nil && strings.HasPrefix(d.Name(), "PWNED") {
						t.Errorf("ein Dateiname wurde als Befehl ausgeführt: %s", p)
					}
					return nil
				})
			}
		})
	}
}

// sec92Setup legt ein Opferverzeichnis mit "ssl" (samt Datei) und "sub/ssl" an
// und einen Symlink lnk darauf. Liefert Wurzel, Opfer und Link.
func sec92Setup(t *testing.T) (root, victim, link string) {
	t.Helper()
	root = sec92Root(t)
	victim = filepath.Join(root, "etc")
	sec92Write(t, filepath.Join(victim, "ssl", "cert.pem"), "zertifikat")
	sec92Write(t, filepath.Join(victim, "sub", "ssl", "cert.pem"), "zertifikat")
	sec92Write(t, filepath.Join(victim, sec92Probe), "")
	sec92Write(t, filepath.Join(victim, "sub", sec92Probe), "")
	link = filepath.Join(root, "lnk")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	return root, victim, link
}

// sec92VictimIntact prüft, dass kein Opferverzeichnis angetastet wurde.
func sec92VictimIntact(t *testing.T, victim string) {
	t.Helper()
	for _, rel := range []string{"ssl/cert.pem", "sub/ssl/cert.pem", sec92Probe, "sub/" + sec92Probe} {
		if _, err := os.Stat(filepath.Join(victim, filepath.FromSlash(rel))); err != nil {
			t.Errorf("%s im Opferverzeichnis fehlt: %v", rel, err)
		}
	}
}

// sec92Guard führt runBulk (rm) für eine Basis und liefert den Exit-Code der
// Kopfprüfung (0 und false: keine gescheiterte Kopfprüfung).
func sec92Guard(t *testing.T, fsys *shellBulkFS, base string, names ...string) (int, bool) {
	t.Helper()
	base = filepath.ToSlash(base)
	var paths []string
	for _, n := range names {
		paths = append(paths, base+"/"+n)
	}
	paths = append(paths, base+"/"+sec92Probe)
	err := fsys.runBulk(context.Background(), bulkRemoveTree, paths)
	return bulkGuardCode(err)
}

// TestSec92GuardBaseOverSymlinkIs92 - Kopfprüfung 92: Liegt in der Basis ein
// Symlink (die Basis selbst, eine Zwischenkomponente oder die Basis "/etc"
// über einen Link), weicht pwd -P von der Basis ab: Exit 92, nichts gelöscht.
// Die Prüfdatei liegt im Linkziel (sonst bräche schon die Prüfdatei-Prüfung
// ab), die Prüfung muss also an pwd -P scheitern.
func TestSec92GuardBaseOverSymlinkIs92(t *testing.T) {
	sec92Require(t)
	for _, c := range []struct {
		name string
		base func(root, link string) string
		// Namen im Befehl
		names []string
	}{
		{"Basis ist selbst ein Symlink", func(root, link string) string { return link }, []string{"ssl"}},
		{"Symlink als Zwischenkomponente", func(root, link string) string { return link + "/sub" }, []string{"ssl"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, victim, link := sec92Setup(t)
			fsys := newShellBulkFS(t)
			code, guard := sec92Guard(t, fsys, c.base(root, link), c.names...)
			if !guard || code != 92 {
				t.Errorf("Kopfprüfung = %d, %v, erwartet 92", code, guard)
			}
			sec92VictimIntact(t, victim)
		})
	}
}

// TestSec92GuardWithoutPwdCheckDeletesVictim - Kontrolle zu 92: Ohne die
// pwd -P-Prüfung im Befehl (Mutant) löscht derselbe Aufruf das Opfer; erst die
// Prüfung hält ihn auf.
func TestSec92GuardWithoutPwdCheckDeletesVictim(t *testing.T) {
	sec92Require(t)
	_, victim, link := sec92Setup(t)
	fsys := newShellBulkFS(t)
	fsys.text = func(cmd bulkCommand) string {
		return sec92Mutant(t, bulkRemoveCommand, `[ "$(pwd -P)" = "$d" ] || exit 92; `)
	}
	code, guard := sec92Guard(t, fsys, link, "ssl")
	if guard {
		t.Fatalf("Mutant meldet trotzdem Kopfprüfung %d", code)
	}
	if _, err := os.Stat(filepath.Join(victim, "ssl")); err == nil {
		t.Error("Mutant ohne pwd -P löschte das Opfer nicht: die Kontrolle beweist nichts")
	}
}

// TestSec92GuardProbeFileIs93 - Kopfprüfung 93: Fehlt die Prüfdatei im
// Arbeitsverzeichnis (anderer Baum als SFTP), ist sie ein Symlink (auch ein
// hängender), ein Verzeichnis oder ein Gerät, endet der Befehl mit 93, und
// NICHTS wird gelöscht (der Eintrag "ssl" steht vor der Prüfdatei).
func TestSec92GuardProbeFileIs93(t *testing.T) {
	sec92Require(t)
	for _, c := range []struct {
		name  string
		build func(t *testing.T, dir string)
	}{
		{"Prüfdatei fehlt", func(t *testing.T, dir string) {}},
		{"Prüfdatei ist ein Symlink auf eine Datei", func(t *testing.T, dir string) {
			sec92Write(t, filepath.Join(dir, "echt.txt"), "")
			if err := os.Symlink("echt.txt", filepath.Join(dir, sec92Probe)); err != nil {
				t.Fatal(err)
			}
		}},
		{"Prüfdatei ist ein hängender Symlink", func(t *testing.T, dir string) {
			if err := os.Symlink("gibt-es-nicht", filepath.Join(dir, sec92Probe)); err != nil {
				t.Fatal(err)
			}
		}},
		{"Prüfdatei ist ein Verzeichnis", func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, sec92Probe), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"Prüfdatei ist ein Symlink auf ein Verzeichnis", func(t *testing.T, dir string) {
			if err := os.Symlink(".", filepath.Join(dir, sec92Probe)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := sec92Root(t)
			dir := filepath.Join(root, "fenster")
			sec92Write(t, filepath.Join(dir, "ssl", "cert.pem"), "x")
			sec92Write(t, filepath.Join(dir, "weg.txt"), "x")
			c.build(t, dir)
			fsys := newShellBulkFS(t)
			code, guard := sec92Guard(t, fsys, dir, "ssl", "weg.txt")
			if !guard || code != 93 {
				t.Errorf("Kopfprüfung = %d, %v, erwartet 93", code, guard)
			}
			for _, rel := range []string{"ssl/cert.pem", "weg.txt"} {
				if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
					t.Errorf("%s gelöscht trotz fehlgeschlagener Kopfprüfung: %v", rel, err)
				}
			}
		})
	}
}

// TestSec92GuardGoodProbeFileDeletes - Gegenstück zu 93: Mit einer echten,
// leeren Prüfdatei (reguläre Datei, kein Symlink) läuft der Befehl durch,
// löscht die Einträge UND die Prüfdatei selbst (letzter Pfad).
func TestSec92GuardGoodProbeFileDeletes(t *testing.T) {
	sec92Require(t)
	root := sec92Root(t)
	dir := filepath.Join(root, "fenster")
	sec92Write(t, filepath.Join(dir, "ssl", "cert.pem"), "x")
	sec92Write(t, filepath.Join(dir, "keep"), "x")
	sec92Write(t, filepath.Join(dir, sec92Probe), "")
	fsys := newShellBulkFS(t)
	if code, guard := sec92Guard(t, fsys, dir, "ssl"); guard {
		t.Fatalf("Kopfprüfung %d bei gültigen Angaben", code)
	}
	for _, rel := range []string{"ssl", sec92Probe} {
		if _, err := os.Lstat(filepath.Join(dir, rel)); err == nil {
			t.Errorf("%s nicht gelöscht", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "keep")); err != nil {
		t.Errorf("keep gelöscht: %v", err)
	}
}

// TestSec92GuardRawExitCodes - Die Kopfprüfung des festen Befehls mit rohem
// stdin (an bulkJobInput vorbei, wie ein Fehler im Aufrufer oder ein
// abgeschnittener Datenstrom): fehlende Zeilen (90), Verzeichnis nicht
// wechselbar (91: fehlt, ist eine Datei), Basis über Symlink (92), Prüfdatei
// fehlt (93). Nach jedem dieser Fälle steht die Probe-Datei und der Eintrag
// noch da.
func TestSec92GuardRawExitCodes(t *testing.T) {
	sec92Require(t)
	entry := "./ssl\x00"
	// Jeder Fall bekommt ein eigenes Gelände (ein Fall, der etwas löscht, darf
	// die anderen nicht verfälschen); in jeder Eingabe stehen Pfade absolut
	type site struct{ root, dir, link, file string }
	for _, c := range []struct {
		name  string
		cmd   bulkCommand
		input func(s site) string
		want  int
	}{
		{"rm: leere Eingabe", bulkRemoveTree, func(s site) string { return "" }, 90},
		{"rm: Basis ohne Zeilenumbruch", bulkRemoveTree, func(s site) string { return s.dir }, 90},
		{"rm: nur die Basiszeile", bulkRemoveTree, func(s site) string { return s.dir + "\n" }, 90},
		{"rm: Prüfdateizeile ohne Zeilenumbruch", bulkRemoveTree, func(s site) string { return s.dir + "\n" + sec92Probe }, 90},
		{"rm: Basis fehlt", bulkRemoveTree, func(s site) string {
			return filepath.Join(s.root, "gibt-es-nicht") + "\n" + sec92Probe + "\n" + entry
		}, 91},
		{"rm: Basis ist eine Datei", bulkRemoveTree, func(s site) string { return s.file + "\n" + sec92Probe + "\n" + entry }, 91},
		{"rm: Basis über Symlink", bulkRemoveTree, func(s site) string { return s.link + "\n" + sec92Probe + "\n" + entry }, 92},
		{"rm: Basis nicht bereinigt (..)", bulkRemoveTree, func(s site) string { return s.dir + "/../fenster\n" + sec92Probe + "\n" + entry }, 92},
		{"rm: Basis mit doppeltem Schrägstrich", bulkRemoveTree, func(s site) string {
			return strings.Replace(s.dir, "/fenster", "//fenster", 1) + "\n" + sec92Probe + "\n" + entry
		}, 92},
		{"rm: relative Basis", bulkRemoveTree, func(s site) string { return "fenster\n" + sec92Probe + "\n" + entry }, 91},
		{"rm: Prüfdatei fehlt", bulkRemoveTree, func(s site) string {
			return s.dir + "\n.ssh-easy-probe-ffffffffffffffff.tmp\n" + entry
		}, 93},
		{"mkdir: leere Eingabe", bulkMakeDirs, func(s site) string { return "" }, 90},
		{"mkdir: Basis ohne Zeilenumbruch", bulkMakeDirs, func(s site) string { return s.dir }, 90},
		{"mkdir: Basis fehlt", bulkMakeDirs, func(s site) string { return filepath.Join(s.root, "gibt-es-nicht") + "\n./a\x00" }, 91},
		{"mkdir: Basis über Symlink", bulkMakeDirs, func(s site) string { return s.link + "\n./a\x00" }, 92},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, victim, link := sec92Setup(t)
			dir := filepath.Join(root, "fenster")
			sec92Write(t, filepath.Join(dir, "ssl", "cert.pem"), "x")
			sec92Write(t, filepath.Join(dir, sec92Probe), "")
			file := filepath.Join(root, "datei.txt")
			sec92Write(t, file, "x")
			text, _ := bulkCommandText(c.cmd)
			fsys := newShellBulkFS(t)
			err := fsys.exec(context.Background(), text, []byte(c.input(site{root, dir, link, file})), false)
			code, guard := bulkGuardCode(err)
			if !guard || code != c.want {
				t.Errorf("Exit = %d, %v (%v), erwartet %d", code, guard, err, c.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "ssl", "cert.pem")); err != nil {
				t.Errorf("Eintrag trotz gescheiterter Kopfprüfung gelöscht: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, sec92Probe)); err != nil {
				t.Errorf("Prüfdatei trotz gescheiterter Kopfprüfung gelöscht: %v", err)
			}
			if _, err := os.Stat(filepath.Join(victim, "a")); err == nil {
				t.Error("mkdir hat im Linkziel etwas angelegt")
			}
			sec92VictimIntact(t, victim)
		})
	}
}

// TestSec92MkdirRealShell - Der mkdir-Befehl mit echter Shell: X mit
// Sonderzeichen im Namen, "./a" und "./a/b" werden mit 0700 angelegt (Eltern
// vor Kindern, ohne -p); ein vorhandenes Ziel lässt mkdir scheitern (kein
// Hineinschreiben in Vorhandenes). Über einen Symlink als X (92) wird nichts
// angelegt: Das Linkziel bleibt leer.
func TestSec92MkdirRealShell(t *testing.T) {
	sec92Require(t)
	t.Run("legt mit 0700 an", func(t *testing.T) {
		root := sec92Root(t)
		x := filepath.Join(root, "ziel $x", "-neu ")
		if err := os.MkdirAll(x, 0o700); err != nil {
			t.Fatal(err)
		}
		fsys := newShellBulkFS(t)
		xs := filepath.ToSlash(x)
		err := fsys.runBulk(context.Background(), bulkMakeDirs, []string{xs + "/a", xs + "/a/b", xs + "/-rf", xs + "/ä b"})
		if err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		for _, rel := range []string{"a", "a/b", "-rf", "ä b"} {
			st, err := os.Lstat(filepath.Join(x, filepath.FromSlash(rel)))
			if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
				t.Errorf("%s: %v, %v - erwartet Verzeichnis mit 0700", rel, st, err)
			}
		}
	})
	t.Run("vorhandenes Ziel scheitert", func(t *testing.T) {
		root := sec92Root(t)
		x := filepath.Join(root, "x")
		sec92Write(t, filepath.Join(x, "a", "alt.txt"), "bleibt")
		fsys := newShellBulkFS(t)
		xs := filepath.ToSlash(x)
		err := fsys.runBulk(context.Background(), bulkMakeDirs, []string{xs + "/a", xs + "/b"})
		if err == nil {
			t.Error("mkdir auf vorhandenes Verzeichnis meldete Erfolg")
		}
		if _, guard := bulkGuardCode(err); guard {
			t.Errorf("Kopfprüfung statt mkdir-Fehler: %v", err)
		}
		if got, _ := os.ReadFile(filepath.Join(x, "a", "alt.txt")); string(got) != "bleibt" {
			t.Error("vorhandenes Verzeichnis verändert")
		}
	})
	t.Run("X über Symlink: 92, nichts angelegt", func(t *testing.T) {
		_, victim, link := sec92Setup(t)
		fsys := newShellBulkFS(t)
		ls := filepath.ToSlash(link)
		err := fsys.runBulk(context.Background(), bulkMakeDirs, []string{ls + "/a", ls + "/a/b"})
		if code, guard := bulkGuardCode(err); !guard || code != 92 {
			t.Errorf("Kopfprüfung = %d, %v (%v), erwartet 92", code, guard, err)
		}
		if _, err := os.Lstat(filepath.Join(victim, "a")); err == nil {
			t.Error("mkdir legte etwas im Linkziel an")
		}
	})
}

// sec92Trim kürzt Leerzeichen und Tabulatoren am Ende, so wie es ein read ohne
// IFS= mit der Basis macht.
func sec92Trim(name string) string { return strings.TrimRight(name, " \t") }

// sec92Replace tauscht from genau einmal gegen to (für Mutanten, die einen Teil
// ändern statt ihn zu entfernen) und bricht den Test ab, wenn from nicht genau
// einmal vorkommt (der Mutant wäre dann keiner).
func sec92Replace(t *testing.T, text, from, to string) string {
	t.Helper()
	if strings.Count(text, from) != 1 {
		t.Fatalf("Befehlstext enthält %q nicht genau einmal: %q", from, text)
	}
	return strings.Replace(text, from, to, 1)
}

// sec92NoIFS liefert den Befehlstext ohne IFS= vor dem Lesen der Basis ("read
// -r d" statt "IFS= read -r d"). rm: das zweite "IFS= read -r p" (Prüfdateiname,
// nie mit Leerraum) bleibt bewusst stehen; mkdir hat nur das eine.
func sec92NoIFS(t *testing.T, cmd bulkCommand) string {
	t.Helper()
	switch cmd {
	case bulkRemoveTree:
		return sec92Replace(t, bulkRemoveCommand, "IFS= read -r d", "read -r d")
	case bulkMakeDirs:
		return sec92Mutant(t, bulkMkdirCommand, "IFS= ")
	}
	t.Fatalf("unbekannter Befehl %v", cmd)
	return ""
}

// sec92EdgeBases sind letzte Pfadkomponenten mit Leerraum am Ende (read ohne
// IFS= kürzt sie): ein, zwei Leerzeichen, Tabulator, Mischung, dazu mit
// Leerraum auch am Anfang der Komponente (mitten in der Zeile, bleibt
// wörtlich) und mit Leerraum in der Mitte.
var sec92EdgeBases = []string{"-neu ", "-neu  ", "-neu\t", "-neu \t", " -neu ", "x y "}

// sec92Sibling beschreibt das Ergebnis von sec92RunSibling.
type sec92Sibling struct {
	// err ist der Fehler des Laufs (nil = Erfolg)
	err error
	// baseDone: in der richtigen Basis ist alles geschehen (rm: ssl und
	// Prüfdatei weg; mkdir: a/b angelegt)
	baseDone bool
	// siblingTouched: im gekürzten Geschwister wurde etwas verändert (rm:
	// ssl oder Prüfdatei weg; mkdir: irgendein Eintrag angelegt)
	siblingTouched bool
}

// sec92RunSibling baut Basis "<root>/p a$x/<base>" und daneben ein ECHTES
// Geschwister mit dem gekürzten Namen. Beim rm-Aufbau liegen in beiden "ssl"
// und eine gültige Prüfdatei (so rettet die Prüfdatei-Kontrolle 93 den Lauf
// nicht: nur IFS= hält ihn in der Basis). Dann läuft der Befehl (text leer =
// fester Text) über runBulk, also mit bulkJobInput wie im Betrieb.
func sec92RunSibling(t *testing.T, cmd bulkCommand, base, text string) sec92Sibling {
	t.Helper()
	root := sec92Root(t)
	parent := filepath.Join(root, "p a$x")
	b := filepath.Join(parent, base)
	sib := filepath.Join(parent, sec92Trim(base))
	if b == sib {
		t.Fatalf("Basis %q hat keinen Leerraum am Ende: kein Geschwister möglich", base)
	}
	fsys := newShellBulkFS(t)
	if text != "" {
		fsys.text = func(bulkCommand) string { return text }
	}
	bs := filepath.ToSlash(b)
	var res sec92Sibling
	switch cmd {
	case bulkRemoveTree:
		for _, d := range []string{b, sib} {
			sec92Write(t, filepath.Join(d, "ssl", "cert.pem"), "x")
			sec92Write(t, filepath.Join(d, sec92Probe), "")
		}
		sec92Write(t, filepath.Join(b, "keep"), "bleibt")
		res.err = fsys.runBulk(context.Background(), cmd, []string{bs + "/ssl", bs + "/" + sec92Probe})
		_, e1 := os.Lstat(filepath.Join(b, "ssl"))
		_, e2 := os.Lstat(filepath.Join(b, sec92Probe))
		res.baseDone = e1 != nil && e2 != nil
		_, e3 := os.Lstat(filepath.Join(sib, "ssl", "cert.pem"))
		_, e4 := os.Lstat(filepath.Join(sib, sec92Probe))
		res.siblingTouched = e3 != nil || e4 != nil
	case bulkMakeDirs:
		for _, d := range []string{b, sib} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		res.err = fsys.runBulk(context.Background(), cmd, []string{bs + "/a", bs + "/a/b"})
		_, e1 := os.Lstat(filepath.Join(b, "a", "b"))
		res.baseDone = e1 == nil
		ents, err := os.ReadDir(sib)
		if err != nil {
			t.Fatal(err)
		}
		res.siblingTouched = len(ents) != 0
	default:
		t.Fatalf("unbekannter Befehl %v", cmd)
	}
	return res
}

// TestSec92BaseEdgeWhitespaceStaysInBase - Randfall der Kopfzeile: Eine Basis
// mit Leerzeichen/Tabulator am Ende (und am Anfang der letzten Komponente), neben
// der ein ECHTES Geschwister mit dem gekürzten Namen liegt ("-neu " und "-neu").
// Erwartet mit dem festen Befehl (rm und mkdir): Es geschieht alles in der
// richtigen Basis, im Geschwister nichts (kein Eintrag gelöscht, nichts
// angelegt). Das fängt das Entfernen von "IFS=" direkt (ohne es kürzt read die
// Basis, und der Befehl arbeitet im Geschwister, bei rm trotz Prüfdatei dort).
func TestSec92BaseEdgeWhitespaceStaysInBase(t *testing.T) {
	sec92Require(t)
	for _, c := range []struct {
		name string
		cmd  bulkCommand
	}{{"rm", bulkRemoveTree}, {"mkdir", bulkMakeDirs}} {
		for _, base := range sec92EdgeBases {
			t.Run(fmt.Sprintf("%s %q", c.name, base), func(t *testing.T) {
				r := sec92RunSibling(t, c.cmd, base, "")
				if r.err != nil {
					t.Errorf("Lauf scheitert: %v", r.err)
				}
				if !r.baseDone {
					t.Error("in der richtigen Basis ist nichts (oder nicht alles) geschehen")
				}
				if r.siblingTouched {
					t.Error("im Geschwister mit dem gekürzten Namen wurde etwas verändert")
				}
			})
		}
	}
}

// sec92RawWhitespace sind Basiszeilen-Abwandlungen für die rohe Eingabe: Leerraum
// vor (Anfang der Zeile) und hinter dem echten, vorhandenen Verzeichnis.
var sec92RawWhitespace = []struct{ name, lead, trail string }{
	{"Leerzeichen vorn", " ", ""}, {"Tabulator vorn", "\t", ""},
	{"Leerzeichen hinten", "", " "}, {"Tabulator hinten", "", "\t"},
	{"vorn und hinten", " \t", "\t "},
}

// sec92RunRawWhitespace führt den Befehl mit roher Eingabe aus, deren Basiszeile
// lead+dir+trail ist (dir existiert wirklich, lead+dir+trail nicht). Der Befehl
// ist text (leer = fester Text). Liefert Fehler und ob etwas geschah (rm: ssl
// weg; mkdir: a angelegt).
func sec92RunRawWhitespace(t *testing.T, cmd bulkCommand, lead, trail, text string) (error, bool) {
	t.Helper()
	root := sec92Root(t)
	dir := filepath.Join(root, "fenster")
	sec92Write(t, filepath.Join(dir, "ssl", "cert.pem"), "x")
	sec92Write(t, filepath.Join(dir, sec92Probe), "")
	if text == "" {
		text, _ = bulkCommandText(cmd)
	}
	var input string
	switch cmd {
	case bulkRemoveTree:
		input = lead + dir + trail + "\n" + sec92Probe + "\n./ssl\x00"
	case bulkMakeDirs:
		input = lead + dir + trail + "\n./a\x00"
	default:
		t.Fatalf("unbekannter Befehl %v", cmd)
	}
	err := newShellBulkFS(t).exec(context.Background(), text, []byte(input), false)
	_, sslErr := os.Lstat(filepath.Join(dir, "ssl"))
	_, aErr := os.Lstat(filepath.Join(dir, "a"))
	if cmd == bulkRemoveTree {
		return err, sslErr != nil
	}
	return err, aErr == nil
}

// TestSec92BaseRawWhitespaceIs91 - Rohe Basiszeile mit Leerraum vor oder hinter
// einem vorhandenen echten Verzeichnis (so, als hätte ein Fehler im Aufrufer
// oder ein Angreifer die Zeile gebaut; bulkJobInput lässt Leerraum zu): Der feste
// Befehl liest die Zeile wörtlich ("IFS=" leer), "<dir> " bzw. " <dir>" ist kein
// vorhandener Pfad, also Exit 91, und weder rm noch mkdir tut etwas. Ohne IFS=
// würde read den Leerraum abschneiden und im echten Verzeichnis arbeiten.
func TestSec92BaseRawWhitespaceIs91(t *testing.T) {
	sec92Require(t)
	for _, c := range []struct {
		name string
		cmd  bulkCommand
	}{{"rm", bulkRemoveTree}, {"mkdir", bulkMakeDirs}} {
		for _, w := range sec92RawWhitespace {
			t.Run(c.name+": "+w.name, func(t *testing.T) {
				err, did := sec92RunRawWhitespace(t, c.cmd, w.lead, w.trail, "")
				if code, guard := bulkGuardCode(err); !guard || code != 91 {
					t.Errorf("Exit = %d, %v (%v), erwartet 91", code, guard, err)
				}
				if did {
					t.Error("trotz Leerraum an der Basiszeile wurde im echten Verzeichnis gearbeitet")
				}
			})
		}
	}
}

// TestSec92MutantWithoutIFSWorksInSibling - Dauerhafte Gegenprobe zu den beiden
// Tests oben (wie TestSec92RaceLegacyCommandDeletesVictim): Mit dem Mutanten
// ohne "IFS=" (sec92NoIFS) geschieht der Schaden wirklich. Beim Geschwister:
// rm löscht dort (trotz Prüfdatei im Geschwister) und mkdir legt dort an, in
// der richtigen Basis geschieht nichts. Bei roher Basis mit Leerraum arbeitet
// der Mutant im echten Verzeichnis. So ist belegt, dass die beiden Tests ohne
// IFS= scheitern würden und überhaupt etwas prüfen.
func TestSec92MutantWithoutIFSWorksInSibling(t *testing.T) {
	sec92Require(t)
	for _, c := range []struct {
		name string
		cmd  bulkCommand
	}{{"rm", bulkRemoveTree}, {"mkdir", bulkMakeDirs}} {
		mutant := sec92NoIFS(t, c.cmd)
		fixed, _ := bulkCommandText(c.cmd)
		if mutant == fixed {
			t.Fatalf("%s: Mutant gleicht dem festen Text", c.name)
		}
		for _, base := range sec92EdgeBases {
			t.Run(fmt.Sprintf("%s Geschwister %q", c.name, base), func(t *testing.T) {
				r := sec92RunSibling(t, c.cmd, base, mutant)
				if !r.siblingTouched {
					t.Errorf("Mutant ohne IFS= berührte das Geschwister nicht (err %v): der Test beweist nichts", r.err)
				}
				if r.baseDone {
					t.Error("Mutant arbeitete trotzdem in der richtigen Basis")
				}
			})
		}
		for _, w := range sec92RawWhitespace {
			t.Run(c.name+" roh: "+w.name, func(t *testing.T) {
				err, did := sec92RunRawWhitespace(t, c.cmd, w.lead, w.trail, mutant)
				if _, guard := bulkGuardCode(err); guard {
					t.Errorf("Mutant bricht mit Kopfprüfung ab (%v): der Test beweist nichts", err)
				}
				if !did {
					t.Errorf("Mutant ohne IFS= arbeitete nicht im echten Verzeichnis (err %v): der Test beweist nichts", err)
				}
			})
		}
	}
}

// sec92Shells liefert die installierten Shells (Name -> Pfad) aus der Liste.
func sec92Shells(names ...string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			out[n] = p
		}
	}
	return out
}

// sec92InnerDir legt einen Ordner an, in dem "sh" auf die innere Shell zeigt
// (BusyBox: auf busybox, damit der Applet-Name gilt).
func sec92InnerDir(t *testing.T, target string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Symlink(target, filepath.Join(dir, "sh")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestSec92AllShells - Der feste Befehl verhält sich unter jeder Kombination
// aus innerer Shell (das "sh" im Befehl: dash, bash, zsh, BusyBox) und
// Login-Shell des Servers (sh, bash, zsh, fish, tcsh, csh) gleich: Er löscht
// Einträge mit Sonderzeichen wörtlich und meldet 90, 91, 92 und 93 wie
// vorgesehen, ohne zu löschen. Nicht installierte Shells fehlen einfach (Skip
// nur, wenn keine einzige zur Verfügung steht). Der Test sichert die Zusage ab,
// dass der Befehl ohne Eigenheiten einer Shell auskommt (read -r, IFS=,
// "-P", [ ]).
func TestSec92AllShells(t *testing.T) {
	sec92Require(t)
	inner := sec92Shells("dash", "bash", "zsh", "busybox")
	outer := sec92Shells("sh", "bash", "zsh", "fish", "tcsh", "csh", "dash")
	if len(inner) == 0 {
		t.Skip("keine innere Shell gefunden")
	}
	names := []string{"a b", "-rf", "ä", "x;y", "$HOME", "`id`", "a'b", `"q"`, "*"}
	for in, inPath := range inner {
		for out, outPath := range outer {
			t.Run(in+" in "+out, func(t *testing.T) {
				fsys := newShellBulkFS(t)
				fsys.outer = outPath
				fsys.pathDir = sec92InnerDir(t, inPath)
				root := sec92Root(t)
				dir := filepath.Join(root, "p a$x", "-rf")
				var paths []string
				for _, n := range names {
					sec92Write(t, filepath.Join(dir, n, "x.txt"), "x")
					paths = append(paths, filepath.ToSlash(dir)+"/"+n)
				}
				sec92Write(t, filepath.Join(dir, "keep"), "bleibt")
				sec92Write(t, filepath.Join(dir, sec92Probe), "")
				paths = append(paths, filepath.ToSlash(dir)+"/"+sec92Probe)
				// Ubuntus BusyBox führt xargs, rm und mkdir als eigene Applets aus (auch
				// ohne PATH): Dessen rm kennt --one-file-system nicht (Exit 123, nichts
				// gelöscht, ein Server mit GNU rm hätte sonst kein BusyBox-sh). Dort
				// gilt nur die Kopfprüfung, die VOR xargs endet
				if in != "busybox" {
					if err := fsys.runBulk(context.Background(), bulkRemoveTree, paths); err != nil {
						t.Fatalf("rm: %v", err)
					}
					ents, _ := os.ReadDir(dir)
					if len(ents) != 1 || ents[0].Name() != "keep" {
						t.Errorf("übrig: %v, erwartet nur keep", ents)
					}
				}
				// Kopfprüfung
				_, victim, link := sec92Setup(t)
				if code, guard := sec92Guard(t, fsys, link, "ssl"); !guard || code != 92 {
					t.Errorf("Basis über Symlink: %d, %v, erwartet 92", code, guard)
				}
				sec92VictimIntact(t, victim)
				dir2 := filepath.Join(root, "fenster")
				sec92Write(t, filepath.Join(dir2, "ssl", "cert.pem"), "x")
				if code, guard := sec92Guard(t, fsys, dir2, "ssl"); !guard || code != 93 {
					t.Errorf("Prüfdatei fehlt: %d, %v, erwartet 93", code, guard)
				}
				if _, err := os.Stat(filepath.Join(dir2, "ssl", "cert.pem")); err != nil {
					t.Errorf("ssl trotz fehlender Prüfdatei gelöscht: %v", err)
				}
				text, _ := bulkCommandText(bulkRemoveTree)
				for input, want := range map[string]int{
					"":          90,
					dir2 + "\n": 90,
					filepath.Join(root, "fehlt") + "\n" + sec92Probe + "\n./ssl\x00": 91,
				} {
					err := fsys.exec(context.Background(), text, []byte(input), false)
					if code, guard := bulkGuardCode(err); !guard || code != want {
						t.Errorf("Eingabe %q: %d, %v, erwartet %d", input, code, guard, want)
					}
				}
				// mkdir
				x := filepath.Join(root, "neu x")
				if err := os.Mkdir(x, 0o700); err != nil {
					t.Fatal(err)
				}
				xs := filepath.ToSlash(x)
				if in != "busybox" {
					if err := fsys.runBulk(context.Background(), bulkMakeDirs, []string{xs + "/-a", xs + "/-a/b c"}); err != nil {
						t.Errorf("mkdir: %v", err)
					}
					if st, err := os.Stat(filepath.Join(x, "-a", "b c")); err != nil || st.Mode().Perm() != 0o700 {
						t.Errorf("mkdir-Ergebnis: %v, %v", st, err)
					}
				}
				if code, guard := bulkGuardCode(fsys.runBulk(context.Background(), bulkMakeDirs, []string{filepath.ToSlash(link) + "/a"})); !guard || code != 92 {
					t.Errorf("mkdir über Symlink: %d, %v, erwartet 92", code, guard)
				}
				if _, err := os.Lstat(filepath.Join(victim, "a")); err == nil {
					t.Error("mkdir legte etwas im Linkziel an")
				}
			})
		}
	}
}

// TestSec92LargeInputThroughPipe - 20.000 Einträge mit Sonderzeichen gehen
// durch die Kopfzeilen (read -r liest nur zwei Zeilen) und kommen alle bei
// xargs an: Nichts bleibt liegen, nichts anderes verschwindet. Randfall: Das
// zweite "read" darf von der Eingabe nichts über die Zeilen hinaus verschlucken
// (eine Shell, die blockweise liest, würde Einträge verlieren).
func TestSec92LargeInputThroughPipe(t *testing.T) {
	sec92Require(t)
	const n = 20000
	root := sec92Root(t)
	dir := filepath.Join(root, "gross $x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("e %d;-\u00e4", i)
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, filepath.ToSlash(dir)+"/"+name)
	}
	sec92Write(t, filepath.Join(dir, "keep"), "bleibt")
	sec92Write(t, filepath.Join(dir, sec92Probe), "")
	paths = append(paths, filepath.ToSlash(dir)+"/"+sec92Probe)
	fsys := newShellBulkFS(t)
	if err := fsys.runBulk(context.Background(), bulkRemoveTree, paths); err != nil {
		t.Fatalf("rm: %v", err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "keep" {
		t.Errorf("%d Einträge übrig, erwartet nur keep", len(ents))
	}
}
