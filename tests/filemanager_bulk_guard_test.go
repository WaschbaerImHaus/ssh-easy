// Paket main - Tests: Kopfprüfung und Eingabeaufbau der Massenbefehle,
// Rückfälle nach gescheiterter Kopfprüfung, Austausch nach rm (Audit Build 92)
//
// Ergänzt filemanager_bulk_shell_test.go (echte Shell) um alles, was sich ohne
// Shell prüfen lässt:
//   - bulkJobInput: exaktes stdin für rm ("Basis", "Prüfdatei", "./name" …) und
//     mkdir, jede Abweichung ist errBulkPath (anderes Elternverzeichnis, letzter
//     Pfad keine Prüfdatei, Größengrenze, Sonderzeichen)
//   - validBulkRel, isBulkProbeName, validBulkBase: Tabellen mit Randfällen
//   - bulkDelete: bulkGuardError 90 bis 93 vom Fake. Rückfall auf SFTP; rm nur
//     bei 92 und 93 für die Verbindung gesperrt
//   - mkdir-Bündel: bulkGuardError vom Fake. Rückfall ohne Übernahme, bei 92
//     und 93 Befehl und Lauf gesperrt
//   - Austausch des Fensterverzeichnisses NACH rm: errDeleteRace je Eintrag,
//     kein stiller Erfolg und keine weiteren Zugriffe über den neuen Pfad
//
// Die Fakes stammen aus filemanager_bulk_delete_test.go (bulkFS, smartBulkFS,
// swapFS) und filemanager_dirbatch_*_test.go.
//
// @author Kurt Ingwer
// @date   2026-12-01 19:52
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// guardErr baut den Fehler, den sftpFS.runBulk bei Exit 90 bis 93 liefert.
func guardErr(code int) error {
	return fmt.Errorf("%w (Process exited with status %d)", &bulkGuardError{code: code}, code)
}

// --- bulkJobInput ---

// TestSec92JobInputExactBytes - Das stdin des rm-Befehls ist EXAKT
// "Basis\nPrüfdatei\n./a\0./Prüfdatei\0" (mkdir: "X\n./a\0./a/b\0"). Jedes Byte
// zählt, weil der feste Befehl es so liest: Zeile 1 (read), Zeile 2 (read),
// danach NUL-getrennte Einträge für xargs -0. Randfälle: Namen mit Leerzeichen
// und führendem "-", nur die Prüfdatei (Vorab-Lauf), Basis "/" (Fenster in der
// Wurzel, "./etc" ist zulässig), tiefe Verschachtelung beim mkdir.
func TestSec92JobInputExactBytes(t *testing.T) {
	const p = sec92Probe
	cases := []struct {
		name  string
		cmd   bulkCommand
		paths []string
		want  string
	}{
		{"rm einfach", bulkRemoveTree, []string{"/home/a/a", "/home/a/" + p},
			"/home/a\n" + p + "\n./a\x00./" + p + "\x00"},
		{"rm mehrere, Leerzeichen und -rf", bulkRemoveTree, []string{"/h/-rf", "/h/a b", "/h/ä", "/h/" + p},
			"/h\n" + p + "\n./-rf\x00./a b\x00./ä\x00./" + p + "\x00"},
		{"rm Vorab-Lauf: nur die Prüfdatei", bulkRemoveTree, []string{"/home/a/" + p},
			"/home/a\n" + p + "\n./" + p + "\x00"},
		{"rm Basis Wurzel mit ./etc", bulkRemoveTree, []string{"/etc", "/" + p},
			"/\n" + p + "\n./etc\x00./" + p + "\x00"},
		{"rm Basis mit Sonderzeichen", bulkRemoveTree, []string{"/p a$x/-rf/s", "/p a$x/-rf/" + p},
			"/p a$x/-rf\n" + p + "\n./s\x00./" + p + "\x00"},
		{"mkdir", bulkMakeDirs, []string{"/srv/X/a", "/srv/X/a/b"},
			"/srv/X\n./a\x00./a/b\x00"},
		{"mkdir Basis Wurzel", bulkMakeDirs, []string{"/a", "/a/b"},
			"/\n./a\x00./a/b\x00"},
		{"mkdir tief und Sonderzeichen", bulkMakeDirs, []string{"/srv/X y/-a", "/srv/X y/-a/b c/d", "/srv/X y/e"},
			"/srv/X y\n./-a\x00./-a/b c/d\x00./e\x00"},
		{"mkdir ein Pfad", bulkMakeDirs, []string{"/srv/X/a"},
			"/srv/X\n./a\x00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := bulkJobInput(c.cmd, c.paths)
			if err != nil {
				t.Fatalf("bulkJobInput = %v", err)
			}
			if string(got) != c.want {
				t.Errorf("stdin = %q\nerwartet %q", got, c.want)
			}
		})
	}
}

// TestSec92JobInputRejects - Jede Abweichung ist errBulkPath, und es entsteht
// keine Eingabe (der Befehl läuft dann nie): rm mit Pfaden aus verschiedenen
// Elternverzeichnissen (auch tiefer oder höher), letzter Pfad ist keine
// Prüfdatei (anderer Name, Großbuchstaben-Hex, 15 oder 17 Zeichen, falsche
// Endung, Prüfdatei nicht zuletzt), Zeilenumbruch, NUL und Wagenrücklauf im
// Namen, Steuerzeichen, Backslash, nicht bereinigte oder relative Pfade, leere
// Liste, Wurzel; mkdir mit Pfaden außerhalb von X (Geschwister, Elternverzeichnis,
// X selbst, Namensvetter "X2" mit gleichem Anfang). Ein unbekannter Befehl ist
// errBulkUnsupported.
func TestSec92JobInputRejects(t *testing.T) {
	const p = sec92Probe
	good := "/home/a/" + p
	cases := []struct {
		name  string
		cmd   bulkCommand
		paths []string
	}{
		{"rm: anderes Elternverzeichnis", bulkRemoveTree, []string{"/home/b/a", good}},
		{"rm: Eintrag tiefer als die Prüfdatei", bulkRemoveTree, []string{"/home/a/x/y", good}},
		{"rm: Eintrag höher als die Prüfdatei", bulkRemoveTree, []string{"/home/x", good}},
		{"rm: erster Pfad ok, zweiter woanders", bulkRemoveTree, []string{"/home/a/a", "/home/b/b", good}},
		{"rm: letzter Pfad keine Prüfdatei", bulkRemoveTree, []string{"/home/a/a", "/home/a/b"}},
		{"rm: nur ein gewöhnlicher Pfad", bulkRemoveTree, []string{"/home/a/a"}},
		{"rm: Prüfdatei nicht zuletzt", bulkRemoveTree, []string{good, "/home/a/a"}},
		{"rm: Großbuchstaben-Hex", bulkRemoveTree, []string{"/home/a/a", "/home/a/.ssh-easy-probe-0123456789ABCDEF.tmp"}},
		{"rm: 15 Hex-Zeichen", bulkRemoveTree, []string{"/home/a/a", "/home/a/.ssh-easy-probe-0123456789abcde.tmp"}},
		{"rm: 17 Hex-Zeichen", bulkRemoveTree, []string{"/home/a/a", "/home/a/.ssh-easy-probe-0123456789abcdef0.tmp"}},
		{"rm: Nicht-Hex g", bulkRemoveTree, []string{"/home/a/a", "/home/a/.ssh-easy-probe-0123456789abcdeg.tmp"}},
		{"rm: Endung .TMP", bulkRemoveTree, []string{"/home/a/a", "/home/a/.ssh-easy-probe-0123456789abcdef.TMP"}},
		{"rm: Endung .tmp2", bulkRemoveTree, []string{"/home/a/a", "/home/a/.ssh-easy-probe-0123456789abcdef.tmp2"}},
		{"rm: Copy-Temp statt Prüfdatei", bulkRemoveTree, []string{"/home/a/a", "/home/a/.ssh-easy-copy-0123456789abcdef.tmp"}},
		{"rm: Prüfdatei ohne Punkt am Anfang", bulkRemoveTree, []string{"/home/a/a", "/home/a/ssh-easy-probe-0123456789abcdef.tmp"}},
		{"rm: Zeilenumbruch im Namen", bulkRemoveTree, []string{"/home/a/a\nb", good}},
		{"rm: Zeilenumbruch in der Prüfdatei", bulkRemoveTree, []string{"/home/a/a", good + "\n"}},
		{"rm: Zeilenumbruch in der Basis", bulkRemoveTree, []string{"/home/a\nb/x", "/home/a\nb/" + p}},
		{"rm: Wagenrücklauf im Namen", bulkRemoveTree, []string{"/home/a/a\rb", good}},
		{"rm: NUL im Namen", bulkRemoveTree, []string{"/home/a/a\x00b", good}},
		{"rm: Steuerzeichen im Namen", bulkRemoveTree, []string{"/home/a/a\x01", good}},
		{"rm: DEL im Namen", bulkRemoveTree, []string{"/home/a/a\x7f", good}},
		{"rm: C1-Steuerzeichen im Namen", bulkRemoveTree, []string{"/home/a/a@NEL@b", good}},
		{"rm: Backslash im Namen", bulkRemoveTree, []string{"/home/a/a\\b", good}},
		{"rm: nicht bereinigt (..)", bulkRemoveTree, []string{"/home/a/../a/x", good}},
		{"rm: nicht bereinigt (.)", bulkRemoveTree, []string{"/home/a/./x", good}},
		{"rm: doppelter Schrägstrich", bulkRemoveTree, []string{"/home/a//x", good}},
		{"rm: Schrägstrich am Ende", bulkRemoveTree, []string{"/home/a/x/", good}},
		{"rm: relativ", bulkRemoveTree, []string{"a", good}},
		{"rm: Wurzel", bulkRemoveTree, []string{"/", good}},
		{"rm: leere Liste", bulkRemoveTree, nil},
		{"rm: leerer Pfad", bulkRemoveTree, []string{"", good}},
		{"mkdir: Geschwister von X", bulkMakeDirs, []string{"/srv/X/a", "/srv/Y/b"}},
		{"mkdir: Namensvetter X2", bulkMakeDirs, []string{"/srv/X/a", "/srv/X2/b"}},
		{"mkdir: Elternverzeichnis von X", bulkMakeDirs, []string{"/srv/X/a", "/srv"}},
		{"mkdir: X selbst", bulkMakeDirs, []string{"/srv/X/a", "/srv/X"}},
		{"mkdir: Wurzel", bulkMakeDirs, []string{"/srv/X/a", "/"}},
		{"mkdir: später tieferes Elternverzeichnis", bulkMakeDirs, []string{"/srv/X/a/b", "/srv/X/c"}},
		{"mkdir: Zeilenumbruch im Namen", bulkMakeDirs, []string{"/srv/X/a", "/srv/X/b\nc"}},
		{"mkdir: Steuerzeichen im Namen", bulkMakeDirs, []string{"/srv/X/a", "/srv/X/b\x1b"}},
		{"mkdir: Backslash im Namen", bulkMakeDirs, []string{"/srv/X/a", "/srv/X/a/b\\c"}},
		{"mkdir: nicht bereinigt", bulkMakeDirs, []string{"/srv/X/a", "/srv/X/a/../../Y/b"}},
		{"mkdir: leere Liste", bulkMakeDirs, nil},
		{"mkdir: relativ", bulkMakeDirs, []string{"a/b"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			paths := make([]string, len(c.paths))
			for i, p := range c.paths {
				paths[i] = strings.ReplaceAll(p, "@NEL@", "\u0085")
			}
			got, err := bulkJobInput(c.cmd, paths)
			if !errors.Is(err, errBulkPath) || got != nil {
				t.Errorf("bulkJobInput(%q) = %q, %v - erwartet errBulkPath ohne Eingabe", paths, got, err)
			}
		})
	}
	for _, unknown := range []bulkCommand{0, 3, -1, 99} {
		if got, err := bulkJobInput(unknown, []string{"/a/b"}); !errors.Is(err, errBulkUnsupported) || got != nil {
			t.Errorf("Befehl %d: %q, %v - erwartet errBulkUnsupported", unknown, got, err)
		}
	}
}

// TestSec92JobInputSizeLimit - Die Grenze bulkMaxInputBytes gilt für die
// ABSOLUTEN Pfade (erste Stufe, bulkInput) UND für die fertige Eingabe: genau
// am Limit geht es, ein Byte darunter ist errBulkPath. Zwei Formen, damit jede
// Stufe einmal allein bindet: kurze Basis mit vielen Einträgen (die fertige
// Eingabe ist wegen "./" und Prüfdateizeile größer) und tiefe Basis mit
// wenigen Einträgen (die absoluten Pfade sind größer). Gilt für rm und mkdir.
func TestSec92JobInputSizeLimit(t *testing.T) {
	bulkKeepVars(t)
	const p = sec92Probe
	deep := "/" + strings.Repeat("tiefer/", 30) + "b"
	cases := []struct {
		name  string
		cmd   bulkCommand
		paths []string
	}{
		{"rm kurze Basis", bulkRemoveTree, []string{"/a", "/b c", "/" + p}},
		{"rm tiefe Basis", bulkRemoveTree, []string{deep + "/a", deep + "/" + p}},
		{"mkdir kurze Basis", bulkMakeDirs, []string{"/x/a", "/x/a/b"}},
		{"mkdir tiefe Basis", bulkMakeDirs, []string{deep + "/a", deep + "/a/b", deep + "/a/b/c"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bulkMaxInputBytes = 32 << 20
			full, err := bulkJobInput(c.cmd, c.paths)
			if err != nil {
				t.Fatal(err)
			}
			abs, err := bulkInput(c.paths)
			if err != nil {
				t.Fatal(err)
			}
			limit := max(len(full), len(abs))
			bulkMaxInputBytes = limit
			if _, err := bulkJobInput(c.cmd, c.paths); err != nil {
				t.Errorf("genau am Limit (%d Bytes): %v", limit, err)
			}
			bulkMaxInputBytes = limit - 1
			if got, err := bulkJobInput(c.cmd, c.paths); !errors.Is(err, errBulkPath) || got != nil {
				t.Errorf("ein Byte über dem Limit (%d): %q, %v - erwartet errBulkPath", limit-1, got, err)
			}
		})
	}
	// Die Stufen binden wirklich getrennt: kurz = fertige Eingabe größer, tief = absolute Pfade größer
	bulkMaxInputBytes = 32 << 20
	short, _ := bulkJobInput(bulkRemoveTree, cases[0].paths)
	shortAbs, _ := bulkInput(cases[0].paths)
	tall, _ := bulkJobInput(bulkRemoveTree, cases[1].paths)
	tallAbs, _ := bulkInput(cases[1].paths)
	if len(short) <= len(shortAbs) || len(tall) >= len(tallAbs) {
		t.Errorf("Größen: kurz %d/%d, tief %d/%d - die Testfälle binden nicht je eine Stufe", len(short), len(shortAbs), len(tall), len(tallAbs))
	}
}

// --- Tabellen ---

// TestSec92ValidBulkRelTable - Ein relativer Eintrag beginnt mit "./", danach
// ein Name (mkdir: mehrere, durch "/" getrennt), jede Komponente ein sicherer
// Name; kein leerer Teil, kein "/" am Ende, kein ".", "..", Backslash,
// Steuerzeichen, NUL, Zeilenumbruch. Randfälle: "-rf" ist erlaubt (das "./"
// davor macht ihn nie zur Option), "..a" und "a.." sind gewöhnliche Namen.
func TestSec92ValidBulkRelTable(t *testing.T) {
	cases := []struct {
		rel          string
		single, deep bool
	}{
		{"./a", true, true},
		{"./a/b", false, true},
		{"./a/b/c", false, true},
		{"a", false, false},
		{"/a", false, false},
		{"", false, false},
		{".", false, false},
		{"./", false, false},
		{"./.", false, false},
		{"./..", false, false},
		{"../a", false, false},
		{"./a/../b", false, false},
		{"./a/./b", false, false},
		{"././a", false, false},
		{"./a//b", false, false},
		{"./a/", false, false},
		{".//a", false, false},
		{"./a\n", false, false},
		{"./a\nb", false, false},
		{"./a\r", false, false},
		{"./a\x00", false, false},
		{"./a\x00b", false, false},
		{"./a\x01", false, false},
		{"./a\x1b[2J", false, false},
		{"./a\x7f", false, false},
		{"./a@NEL@", false, false},
		{"./a\\b", false, false},
		{"./a/b\\c", false, false},
		{"./a/\n", false, false},
		{"./-rf", true, true},
		{"./--", true, true},
		{"./-", true, true},
		{"./a b", true, true},
		{"./ä", true, true},
		{"./x;y", true, true},
		{"./$HOME", true, true},
		{"./.hidden", true, true},
		{"./..a", true, true},
		{"./a..", true, true},
		{"./" + strings.Repeat("x", 255), true, true},
	}
	for _, c := range cases {
		rel := strings.ReplaceAll(c.rel, "@NEL@", "\u0085")
		if got := validBulkRel(rel, false); got != c.single {
			t.Errorf("validBulkRel(%q, einstufig) = %v, erwartet %v", rel, got, c.single)
		}
		if got := validBulkRel(rel, true); got != c.deep {
			t.Errorf("validBulkRel(%q, verschachtelt) = %v, erwartet %v", rel, got, c.deep)
		}
	}
}

// TestSec92IsBulkProbeNameTable - Nur genau ".ssh-easy-probe-" + 16
// Kleinbuchstaben-Hex + ".tmp" ist eine Prüfdatei. Randfälle: Großbuchstaben,
// 15/17 Zeichen, Nicht-Hex, Endungen, mit Pfad, mit Zeilenumbruch oder
// Leerzeichen, Nicht-ASCII-Ziffern (Arabisch-Indisch), leer. Dazu: Was
// tempProbeName erzeugt, wird erkannt (sonst gäbe es nie ein rm).
func TestSec92IsBulkProbeNameTable(t *testing.T) {
	arabic := "\u0660\u0661\u0662\u0663\u0664\u0665\u0666\u0667" // acht Ziffern mit je 2 Bytes = 16 Bytes
	cases := []struct {
		name string
		want bool
	}{
		{sec92Probe, true},
		{".ssh-easy-probe-0000000000000000.tmp", true},
		{".ssh-easy-probe-ffffffffffffffff.tmp", true},
		{".ssh-easy-probe-0123456789ABCDEF.tmp", false},
		{".ssh-easy-probe-0123456789abcdeF.tmp", false},
		{".ssh-easy-probe-0123456789abcde.tmp", false},
		{".ssh-easy-probe-0123456789abcdef0.tmp", false},
		{".ssh-easy-probe-.tmp", false},
		{".ssh-easy-probe-0123456789abcdeg.tmp", false},
		{".ssh-easy-probe-0123456789abcd-f.tmp", false},
		{".ssh-easy-probe-0123456789abcdef.TMP", false},
		{".ssh-easy-probe-0123456789abcdef.tmp2", false},
		{".ssh-easy-probe-0123456789abcdef.tmp.tmp", false},
		{".ssh-easy-probe-0123456789abcdef", false},
		{".ssh-easy-probe-0123456789abcdef.tmp\n", false},
		{".ssh-easy-probe-0123456789abcdef.tmp ", false},
		{" .ssh-easy-probe-0123456789abcdef.tmp", false},
		{"./.ssh-easy-probe-0123456789abcdef.tmp", false},
		{"/.ssh-easy-probe-0123456789abcdef.tmp", false},
		{"a/.ssh-easy-probe-0123456789abcdef.tmp", false},
		{"ssh-easy-probe-0123456789abcdef.tmp", false},
		{".ssh-easy-copy-0123456789abcdef.tmp", false},
		{".SSH-EASY-PROBE-0123456789abcdef.tmp", false},
		{".ssh-easy-probe-" + arabic + ".tmp", false},
		{"", false},
		{".tmp", false},
		{"a", false},
	}
	for _, c := range cases {
		if got := isBulkProbeName(c.name); got != c.want {
			t.Errorf("isBulkProbeName(%q) = %v, erwartet %v", c.name, got, c.want)
		}
	}
	for i := 0; i < 50; i++ {
		name := path.Base(tempProbeName("/home/a/x"))
		if !isBulkProbeName(name) {
			t.Errorf("tempProbeName liefert %q, das isBulkProbeName ablehnt", name)
		}
	}
}

// TestSec92ValidBulkBaseTable - Das Arbeitsverzeichnis ist absolut, bereinigt
// und ohne NUL, Zeilenumbruch, Wagenrücklauf; "/" ist erlaubt (Fenster in der
// Wurzel). Randfälle: "..", ".", doppelter Schrägstrich, Schrägstrich am Ende,
// relativ, leer, Leerzeichen am Rand und "-rf" (gewöhnliche Namen).
func TestSec92ValidBulkBaseTable(t *testing.T) {
	cases := []struct {
		dir  string
		want bool
	}{
		{"/", true},
		{"/home/a", true},
		{"/p a$x/-rf", true},
		{"/ x /", false},
		{"/ x ", true},
		{"/-rf", true},
		{"/a\\b", true},
		{"", false},
		{"a", false},
		{"./a", false},
		{"/a/..", false},
		{"/a/../b", false},
		{"/a/.", false},
		{"/a//b", false},
		{"/a/", false},
		{"//", false},
		{"//a", false},
		{"/a\nb", false},
		{"/a\n", false},
		{"/a\rb", false},
		{"/a\x00b", false},
	}
	for _, c := range cases {
		if got := validBulkBase(c.dir); got != c.want {
			t.Errorf("validBulkBase(%q) = %v, erwartet %v", c.dir, got, c.want)
		}
	}
}

// --- bulkDelete: gescheiterte Kopfprüfung ---

// TestSec92BulkDeleteGuardFallsBackAndDisables - Meldet der Server (Fake) beim
// rm Exit 90 bis 93 (bulkGuardError), lief rm nicht: Die Prüfdatei wird
// entfernt, alle Einträge gehen über SFTP (keine Fehler, bulk 0, deletedNames
// vollständig), das Protokoll nennt den Exit-Code. NUR bei 92 und 93 ist rm für
// die Verbindung gesperrt (ein späteres Löschen fragt den Server gar nicht
// mehr); bei 90 und 91 bleibt es frei (das spätere Löschen läuft über rm).
// Beides im Vorab-Lauf (erster Befehl) und im echten Lauf (zweiter Befehl).
func TestSec92BulkDeleteGuardFallsBackAndDisables(t *testing.T) {
	for _, stage := range []int{1, 2} {
		for _, code := range []int{90, 91, 92, 93} {
			t.Run(fmt.Sprintf("Lauf %d, Exit %d", stage, code), func(t *testing.T) {
				base := bulkDeleteSource()
				s := newSmartBulkFS(base)
				var runs atomic.Int32
				s.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
					if int(runs.Add(1)) == stage {
						return guardErr(code)
					}
					return s.emulate(cmd, paths)
				}
				res, lg := bulkDeleteRun(t, context.Background(), s, "notiz.txt", "projekt")
				if len(res.failures) != 0 || res.bulk != 0 || res.cancelled {
					t.Errorf("Fehler %s, bulk %d: erwartet Löschen über SFTP ohne Fehler", failureErrors(res.failures), res.bulk)
				}
				if want := []string{"notiz.txt", "projekt"}; !reflect.DeepEqual(res.deletedNames, want) {
					t.Errorf("deletedNames = %q", res.deletedNames)
				}
				if base.node("/home/a/notiz.txt") != nil || base.node("/home/a/projekt") != nil {
					t.Error("Einträge nicht gelöscht")
				}
				removed := strings.Join(s.removedPaths(), "\n")
				if !strings.Contains(removed, "/home/a/notiz.txt") {
					t.Errorf("notiz.txt nicht über SFTP entfernt: %q", removed)
				}
				assertNoProbeLeft(t, base)
				if n := len(s.runsOf(bulkRemoveTree)); n != stage {
					t.Errorf("%d rm-Aufrufe, erwartet %d (nach dem gescheiterten Lauf kein weiterer)", n, stage)
				}
				wantOff := code == 92 || code == 93
				if got := s.isDisabled(bulkRemoveTree); got != wantOff {
					t.Errorf("rm für die Verbindung gesperrt = %v, erwartet %v", got, wantOff)
				}
				if !lg.has(fmt.Sprintf("Kopfprüfung gescheitert (Exit %d", code)) {
					t.Errorf("Protokoll ohne Exit-Code %d: %q", code, lg.text())
				}
				if got := lg.has("rm für die Verbindung aus"); got != wantOff {
					t.Errorf("Protokoll zur Sperre = %v, erwartet %v: %q", got, wantOff, lg.text())
				}
				// Ein späteres Löschen auf derselben Verbindung
				base.addFile("/home/a/zwei.txt", "x", 0o600, copyTestTime)
				before := len(s.runsOf(bulkRemoveTree))
				res2, _ := bulkDeleteRun(t, context.Background(), s, "zwei.txt")
				after := len(s.runsOf(bulkRemoveTree))
				if len(res2.failures) != 0 || base.node("/home/a/zwei.txt") != nil {
					t.Errorf("zweites Löschen: Fehler %s", failureErrors(res2.failures))
				}
				switch {
				case wantOff && (after != before || res2.bulk != 0):
					t.Errorf("gesperrt, aber rm lief wieder: %d neue Aufrufe, bulk %d", after-before, res2.bulk)
				case !wantOff && (after == before || res2.bulk != 1):
					t.Errorf("nicht gesperrt, aber das zweite Löschen ging nicht über rm: %d neue Aufrufe, bulk %d", after-before, res2.bulk)
				}
			})
		}
	}
}

// --- mkdir-Bündel: gescheiterte Kopfprüfung ---

// TestSec92MkdirGuardFallsBackWithoutAdopting - Meldet der Server beim mkdir
// Exit 90 bis 93 (bulkGuardError), lief mkdir NICHT. Auch wenn dort schon ein
// Verzeichnis mit 0700 und gleichem Besitzer liegt (ein "von uns angelegt"
// aussehendes), wird es NICHT übernommen: Der Rückfall meldet für jedes
// vorhandene oberste Verzeichnis "existiert" und überspringt dessen Inhalt
// (adopt = false). Ohne vorhandene Verzeichnisse legt der Rückfall alles per
// SFTP an. Bei 92 und 93 ist mkdir für Verbindung UND Lauf gesperrt (der zweite
// Baum bekommt kein Bündel), bei 90 und 91 nicht (der zweite Baum wird
// gebündelt).
func TestSec92MkdirGuardFallsBackWithoutAdopting(t *testing.T) {
	for _, code := range []int{90, 91, 92, 93} {
		for _, existing := range []bool{true, false} {
			name := fmt.Sprintf("Exit %d, Verzeichnisse vorhanden %v", code, existing)
			t.Run(name, func(t *testing.T) {
				ts := newTreeSetup(map[string]int{"baum": 10, "bäum2": 9})
				s := newSmartBulkFS(ts.dst)
				s.lstatMap = withOwners(sameOwner)
				var once atomic.Bool
				firstRoot := ""
				s.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
					if once.CompareAndSwap(false, true) {
						firstRoot = path.Dir(paths[0])
						if existing {
							// Alles liegt schon da (0700, gleicher Besitzer), mkdir lief aber nicht
							_ = s.emulate(cmd, paths)
						}
						return guardErr(code)
					}
					return s.emulate(cmd, paths)
				}
				res, lg := bulkCopyRun(t, context.Background(), ts.src, s, "/srv/b", false, "baum", "bäum2")
				top := map[string][]string{
					"/srv/b/baum":  {"Bücher", "d01", "d02", "d03", "e01", "e02"},
					"/srv/b/bäum2": {"Bücher", "d01", "d02", "d03", "e01"},
				}[firstRoot]
				if top == nil {
					t.Fatalf("erster mkdir-Aufruf in unbekanntem Verzeichnis %q", firstRoot)
				}
				if existing {
					got := map[string]error{}
					for _, f := range res.failures {
						got[f.path] = f.err
					}
					if len(got) != len(res.failures) || len(got) != len(top) {
						t.Errorf("Fehler = %q, erwartet genau %d (vorhandene oberste Verzeichnisse)", failureErrors(res.failures), len(top))
					}
					for _, rel := range top {
						p := firstRoot + "/" + rel
						if err, ok := got[p]; !ok || !errors.Is(err, os.ErrExist) {
							t.Errorf("Fehler für %s = %v, erwartet \"existiert\" (nicht übernommen)", p, err)
						}
						if _, ok := ts.dst.content(p + "/datei.txt"); ok {
							t.Errorf("Datei in %s geschrieben, obwohl das Verzeichnis nicht übernommen wurde", p)
						}
					}
				} else {
					if len(res.failures) != 0 {
						t.Errorf("Fehler: %s", failureErrors(res.failures))
					}
					ts.assertAll(t, name)
				}
				wantOff := code == 92 || code == 93
				if got := s.isDisabled(bulkMakeDirs); got != wantOff {
					t.Errorf("mkdir für die Verbindung gesperrt = %v, erwartet %v", got, wantOff)
				}
				wantRuns := 2
				if wantOff {
					wantRuns = 1
				}
				if got := len(s.runsOf(bulkMakeDirs)); got != wantRuns {
					t.Errorf("mkdir-Aufrufe = %d, erwartet %d (zweiter Baum %s)", got, wantRuns, map[bool]string{true: "ohne Bündel", false: "gebündelt"}[wantOff])
				}
				if !lg.has(fmt.Sprintf("Kopfprüfung gescheitert (Exit %d", code)) {
					t.Errorf("Protokoll ohne Exit-Code %d: %q", code, lg.text())
				}
				// Der Baum, der nicht der erste war, kommt vollständig an
				for name, rels := range ts.rels {
					if "/srv/b/"+name != firstRoot {
						assertDirBatchResult(t, "zweiter Baum "+name, ts.dst, "/home/a/"+name, "/srv/b/"+name, rels)
					}
				}
			})
		}
	}
}

// --- Austausch nach rm ---

// guardTraceFS merkt ReadDir-, Remove- und RemoveDir-Aufrufe, sobald on gesetzt
// ist (nach dem Austausch): So sieht ein Test, ob nach dem Austausch noch
// etwas über den neuen Pfad gelesen oder gelöscht wird.
type guardTraceFS struct {
	remoteFS
	on  atomic.Bool
	mu  sync.Mutex
	ops []string
}

func (g *guardTraceFS) note(op, p string) {
	if g.on.Load() {
		g.mu.Lock()
		g.ops = append(g.ops, op+" "+p)
		g.mu.Unlock()
	}
}

func (g *guardTraceFS) ReadDir(p string) ([]os.FileInfo, error) {
	g.note("ReadDir", p)
	return g.remoteFS.ReadDir(p)
}

func (g *guardTraceFS) Remove(p string) error {
	g.note("Remove", p)
	return g.remoteFS.Remove(p)
}

func (g *guardTraceFS) RemoveDir(p string) error {
	g.note("RemoveDir", p)
	return g.remoteFS.RemoveDir(p)
}

func (g *guardTraceFS) traced() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.ops...)
}

// TestSec92SwapAfterRmIsRaceForEveryEntry - Das Fensterverzeichnis wird NACH dem
// echten rm gegen einen Symlink auf ein fremdes Verzeichnis getauscht (der Fake
// löscht wirklich und tauscht dann). Die Lstats danach folgten dem neuen Pfad
// und meldeten "nicht mehr da". Erwartet: errDeleteRace für JEDEN Eintrag (auch
// den, der im fremden Verzeichnis nicht existiert und deshalb "gelöscht" aussähe),
// deletedNames leer, bulk 0, im fremden Verzeichnis nichts angefasst, und nach
// dem Austausch kein ReadDir/Remove über den neuen Pfad (kein heutiger Weg) und
// je Eintrag nur der eine Lstat der Nachprüfung. Gegenprobe: ohne Austausch
// löscht derselbe Aufbau alles über rm.
func TestSec92SwapAfterRmIsRaceForEveryEntry(t *testing.T) {
	names := []string{"notiz.txt", "projekt", "nur-hier.txt"}
	setup := func(swap bool) (*memFS, *guardTraceFS, *bulkFS) {
		base := bulkDeleteSource()
		base.addFile("/home/a/nur-hier.txt", "x", 0o644, copyTestTime)
		sw := &swapFS{memFS: base}
		trace := &guardTraceFS{remoteFS: sw}
		b := wrapBulkFS(trace, base)
		b.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
			err := b.emulate(cmd, paths)
			if list, _, ok := splitProbe(paths); ok && len(list) > 0 && swap {
				// Echter Lauf (nicht der Vorab-Lauf): rm ist fertig, jetzt der Austausch
				sw.swap("/home/a")
				trace.on.Store(true)
				b.afterRun.Store(true)
			}
			return err
		}
		return base, trace, b
	}
	t.Run("Austausch nach rm", func(t *testing.T) {
		base, trace, b := setup(true)
		res, lg := bulkDeleteRun(t, context.Background(), b, names...)
		if len(res.deletedNames) != 0 || res.bulk != 0 {
			t.Errorf("stiller Erfolg: deletedNames %q, bulk %d", res.deletedNames, res.bulk)
		}
		race := map[string]bool{}
		for _, f := range res.failures {
			if !errors.Is(f.err, errDeleteRace) {
				t.Errorf("anderer Fehler für %s: %v", f.path, f.err)
			}
			race[f.path] = true
		}
		for _, n := range names {
			if !race["/home/a/"+n] {
				t.Errorf("kein errDeleteRace für %s: %s", n, failureErrors(res.failures))
			}
		}
		if len(res.failures) != len(names) {
			t.Errorf("%d Fehler, erwartet %d: %s", len(res.failures), len(names), failureErrors(res.failures))
		}
		for _, p := range []string{"/home/fremd/notiz.txt", "/home/fremd/secret.txt", "/home/fremd/projekt/main.go"} {
			if base.node(p) == nil {
				t.Errorf("fremde Datei %s gelöscht", p)
			}
		}
		if ops := trace.traced(); len(ops) != 0 {
			t.Errorf("nach dem Austausch noch Zugriffe über den neuen Pfad: %q", ops)
		}
		// Je Eintrag nur der Lstat der Nachprüfung, danach keiner mehr
		b.mu.Lock()
		after := append([]string(nil), b.lstatAfterPaths...)
		b.mu.Unlock()
		for _, n := range names {
			count := 0
			for _, p := range after {
				if p == "/home/a/"+n {
					count++
				}
			}
			if count != 1 {
				t.Errorf("Lstat von %s nach rm: %d Mal, erwartet 1 (nur die Nachprüfung, kein heutiger Weg)", n, count)
			}
		}
		if !lg.has("nach rm verändert") {
			t.Errorf("Protokoll ohne Hinweis auf den Austausch: %q", lg.text())
		}
	})
	t.Run("Gegenprobe ohne Austausch", func(t *testing.T) {
		_, trace, b := setup(false)
		res, _ := bulkDeleteRun(t, context.Background(), b, names...)
		if len(res.failures) != 0 || res.bulk != len(names) || len(res.deletedNames) != len(names) {
			t.Errorf("Fehler %s, bulk %d, deletedNames %q: erwartet alles über rm", failureErrors(res.failures), res.bulk, res.deletedNames)
		}
		if ops := trace.traced(); len(ops) != 0 {
			t.Errorf("Zugriffe über SFTP trotz rm: %q", ops)
		}
	})
}
