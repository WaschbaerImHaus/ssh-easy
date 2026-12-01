// Paket main - Tests: Prüfdatei und Vorab-Lauf beim Löschen per rm (Build 92)
//
// Beim Löschen sieht rm vielleicht einen ANDEREN Baum als SFTP (Wrapper, Container,
// anderer Benutzer hinter "Subsystem sftp"). Zwei Sicherungen (bulkDelete,
// verifyBulkTree in filemanager_delete_bulk.go):
//   - Prüfdatei: SFTP legt im Fensterverzeichnis exklusiv eine leere Datei 0600
//     an, sie ist der LETZTE Pfad des rm-Aufrufs. Nur "existiert nicht" danach ist
//     ein Beleg; sonst wird rm gesperrt und die Prüfdatei per SFTP entfernt.
//   - Vorab-Lauf: Vor dem ersten echten rm einer Verbindung läuft rm NUR mit einer
//     Prüfdatei. Bestanden: gemerkt (bulkTreeVerifier). Nicht bestanden: kein echter
//     rm, rm gesperrt. Esc: kein rm.
//
// Die Tests laufen gegen bulkFS (einfach: keine Merkung, keine Sperre) und
// smartBulkFS (wie sftpFS: Sperre und gemerkter Vorab-Lauf) aus
// filemanager_bulk_delete_test.go. "Anderer Baum" ist ein zweites memFS
// (shadow), auf dem das Fake löscht.
//
// @author Kurt Ingwer
// @date   2026-11-30 13:03
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// isPreRun meldet, ob der rm-Aufruf der Vorab-Lauf ist (nur die Prüfdatei).
func isPreRun(paths []string) bool {
	return len(paths) == 1 && isBulkProbePath(paths[0])
}

// TestBulkDeleteOtherTreeDisablesRm - Sieht rm einen anderen Baum (die Prüfdatei
// ist per SFTP nach dem echten rm noch da), gilt: Prüfdatei per SFTP entfernt, rm
// für die Verbindung gesperrt (ein zweites F8 schickt keinen rm mehr und fragt
// nicht einmal), und alle Einträge löscht der heutige Weg über SFTP - ohne
// Fehler. Zwei Fakes für den echten Lauf (der Vorab-Lauf besteht jeweils):
//   - rm löscht nichts;
//   - rm löscht alles, was im ANDEREN Baum steht (dort gleichnamige Einträge), aber
//     nicht die Prüfdatei, die es dort nicht gibt: bulk bleibt 0, SFTP löscht.
//
// Gegenprobe: Ohne Abweichung bleibt rm frei und das zweite F8 schickt wieder rm.
func TestBulkDeleteOtherTreeDisablesRm(t *testing.T) {
	names := []string{"projekt", "notiz.txt"}
	cases := []struct {
		name string
		// run ist das Verhalten des ECHTEN Laufs; shadow ist der andere Baum
		run func(b *bulkFS, shadow *bulkFS) func(context.Context, bulkCommand, []string) error
		// wantDisabled: rm nach dem ersten F8 gesperrt
		wantDisabled bool
	}{
		{"rm löscht nichts", func(b, _ *bulkFS) func(context.Context, bulkCommand, []string) error {
			return func(_ context.Context, cmd bulkCommand, paths []string) error {
				if isPreRun(paths) {
					return b.emulate(cmd, paths)
				}
				return nil
			}
		}, true},
		{"rm löscht im anderen Baum", func(b, shadow *bulkFS) func(context.Context, bulkCommand, []string) error {
			return func(_ context.Context, cmd bulkCommand, paths []string) error {
				if isPreRun(paths) {
					return b.emulate(cmd, paths)
				}
				// Alles außer der Prüfdatei (letzter Pfad) im anderen Baum
				return shadow.emulate(cmd, paths[:len(paths)-1])
			}
		}, true},
		{"Gegenprobe: rm sieht denselben Baum", func(b, _ *bulkFS) func(context.Context, bulkCommand, []string) error {
			return nil
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := bulkDeleteSource()
			shadowMem := bulkDeleteSource()
			s := newSmartBulkFS(src)
			shadow := newBulkFS(shadowMem)
			s.onRun = c.run(s.bulkFS, shadow)
			result, lg := bulkDeleteRun(t, context.Background(), s, names...)
			if len(result.failures) != 0 || result.cancelled {
				t.Fatalf("Fehler: %s", failureErrors(result.failures))
			}
			for _, p := range []string{"/home/a/projekt", "/home/a/notiz.txt"} {
				if src.node(p) != nil {
					t.Errorf("%s noch da (SFTP hat nicht gelöscht)", p)
				}
			}
			if want := names; !reflect.DeepEqual(result.deletedNames, want) {
				t.Errorf("deletedNames = %q", result.deletedNames)
			}
			assertNoProbeLeft(t, src)
			if got := s.isDisabled(bulkRemoveTree); got != c.wantDisabled {
				t.Errorf("rm gesperrt = %v, erwartet %v", got, c.wantDisabled)
			}
			if c.wantDisabled {
				if result.bulk != 0 {
					t.Errorf("bulk = %d, erwartet 0 (SFTP hat gelöscht)", result.bulk)
				}
				if !lg.has("rm sieht einen anderen Baum als SFTP") {
					t.Errorf("Protokoll ohne Grund: %q", lg.text())
				}
				// Die Prüfdatei des echten Laufs wurde per SFTP entfernt, und zwar
				// zuerst (danach löscht der heutige Weg die Einträge)
				removed := s.removedPaths()
				if len(removed) == 0 || !isBulkProbePath(removed[0]) {
					t.Errorf("Remove-Aufrufe %q: Prüfdatei nicht als Erstes entfernt", removed)
				}
			} else if result.bulk != 2 {
				t.Errorf("Gegenprobe: bulk = %d, erwartet 2", result.bulk)
			}
			// Der andere Baum wurde vom echten rm getroffen (das Fake löscht dort),
			// der eigene nur von SFTP - das ist der Beleg der Abweichung
			if c.name == "rm löscht im anderen Baum" && (shadowMem.node("/home/a/projekt") != nil || shadowMem.node("/home/a/notiz.txt") != nil) {
				t.Error("Fake hat im anderen Baum nicht gelöscht: Test prüft nichts")
			}
			// Zweites F8 auf derselben Verbindung
			runsBefore := len(s.runsOf(bulkRemoveTree))
			askedBefore := s.availCount(bulkRemoveTree)
			src.addFile("/home/a/neu.txt", "n", 0o644, copyTestTime)
			second, _ := bulkDeleteRun(t, context.Background(), s, "neu.txt")
			if len(second.failures) != 0 || src.node("/home/a/neu.txt") != nil {
				t.Errorf("zweites Löschen: Fehler %s", failureErrors(second.failures))
			}
			runsAfter := len(s.runsOf(bulkRemoveTree))
			if c.wantDisabled {
				if runsAfter != runsBefore {
					t.Errorf("zweites F8: %d neue rm-Aufrufe trotz Sperre", runsAfter-runsBefore)
				}
				if second.bulk != 0 {
					t.Errorf("zweites F8: bulk = %d", second.bulk)
				}
				if s.availCount(bulkRemoveTree) != askedBefore {
					t.Error("zweites F8 fragt eine gesperrte Verbindung noch einmal")
				}
			} else if runsAfter != runsBefore+1 || second.bulk != 1 {
				t.Errorf("Gegenprobe zweites F8: %d neue rm-Aufrufe (erwartet 1), bulk %d", runsAfter-runsBefore, second.bulk)
			}
			assertNoProbeLeft(t, src)
		})
	}
}

// TestBulkDeletePreRunOncePerConnection - Der Vorab-Lauf (rm nur mit einer
// Prüfdatei) gelingt einmal je Verbindung und wird gemerkt (bulkTreeVerifier):
// Das zweite F8 schickt nur noch den echten rm. Mit einem Fake ohne Merkung gibt
// es dagegen vor JEDEM rm einen Vorab-Lauf. Das Protokoll meldet den bestandenen
// Vorab-Lauf je Lauf, der ihn macht.
func TestBulkDeletePreRunOncePerConnection(t *testing.T) {
	t.Run("gemerkt", func(t *testing.T) {
		src := bulkDeleteSource()
		s := newSmartBulkFS(src)
		_, lg1 := bulkDeleteRun(t, context.Background(), s, "projekt")
		if !s.bulkSameTree() {
			t.Error("bestandener Vorab-Lauf nicht gemerkt")
		}
		res2, lg2 := bulkDeleteRun(t, context.Background(), s, "notiz.txt")
		runs := s.rmRuns(t, "/home/a")
		if len(runs.pre) != 1 || len(runs.real) != 2 {
			t.Errorf("rm-Aufrufe %+v, erwartet 1 Vorab-Lauf und 2 echte Läufe", runs)
		}
		if res2.bulk != 1 || len(res2.failures) != 0 {
			t.Errorf("zweites F8: bulk %d, Fehler %s", res2.bulk, failureErrors(res2.failures))
		}
		if !lg1.has("Vorab-Lauf: rm sieht denselben Baum") || lg2.has("Vorab-Lauf") {
			t.Errorf("Protokolle: %q / %q", lg1.text(), lg2.text())
		}
		assertNoProbeLeft(t, src)
	})
	t.Run("ohne Merkung vor jedem rm", func(t *testing.T) {
		src := bulkDeleteSource()
		b := newBulkFS(src)
		bulkDeleteRun(t, context.Background(), b, "projekt")
		bulkDeleteRun(t, context.Background(), b, "notiz.txt")
		runs := b.rmRuns(t, "/home/a")
		if len(runs.pre) != 2 || len(runs.real) != 2 {
			t.Errorf("rm-Aufrufe %+v, erwartet je 2 Vorab- und echte Läufe", runs)
		}
	})
	t.Run("gemerkt vor dem ersten F8", func(t *testing.T) {
		// Schon bestanden (z. B. durch ein früheres Löschen): sofort der echte rm
		src := bulkDeleteSource()
		s := newSmartBulkFS(src)
		s.markBulkSameTree()
		bulkDeleteRun(t, context.Background(), s, "projekt")
		if runs := s.rmRuns(t, "/home/a"); len(runs.pre) != 0 || len(runs.real) != 1 {
			t.Errorf("rm-Aufrufe %+v, erwartet nur den echten Lauf", runs)
		}
	})
}

// TestBulkDeletePreRunFailureNeverRunsRealRm - Besteht der Vorab-Lauf nicht
// (die Prüfdatei ist nach rm noch da: rm sieht einen anderen Baum), gibt es KEINEN
// echten rm-Aufruf: alles läuft über SFTP, keine Prüfdatei bleibt liegen, rm ist
// gesperrt, der Vorab-Lauf nicht gemerkt. Das Fake löscht im anderen Baum
// (shadow) alles, was es bekommt: Dort darf danach nichts fehlen - ohne
// Vorab-Lauf hätte der echte rm dort gleichnamige Einträge gelöscht, bevor die
// Prüfdatei den Fehler zeigt. Ohne Merkung (einfaches Fake) wiederholt sich der
// Vorab-Lauf bei jedem F8.
func TestBulkDeletePreRunFailureNeverRunsRealRm(t *testing.T) {
	for _, smart := range []bool{true, false} {
		t.Run(fmt.Sprintf("mit Sperre %v", smart), func(t *testing.T) {
			src := bulkDeleteSource()
			shadowMem := bulkDeleteSource()
			shadow := newBulkFS(shadowMem)
			var fsys remoteFS
			var b *bulkFS
			var s *smartBulkFS
			if smart {
				s = newSmartBulkFS(src)
				b, fsys = s.bulkFS, s
			} else {
				b = newBulkFS(src)
				fsys = b
			}
			// Jeder rm geht in den anderen Baum
			b.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
				return shadow.emulate(cmd, paths)
			}
			result, lg := bulkDeleteRun(t, context.Background(), fsys, "projekt", "notiz.txt")
			if len(result.failures) != 0 || result.bulk != 0 {
				t.Errorf("Fehler %s, bulk %d", failureErrors(result.failures), result.bulk)
			}
			for _, p := range []string{"/home/a/projekt", "/home/a/notiz.txt"} {
				if src.node(p) != nil {
					t.Errorf("%s noch da", p)
				}
				if shadowMem.node(p) == nil {
					t.Errorf("%s im anderen Baum gelöscht: der echte rm lief trotz gescheitertem Vorab-Lauf", p)
				}
			}
			runs := b.rmRuns(t, "/home/a")
			if len(runs.pre) != 1 || len(runs.real) != 0 {
				t.Errorf("rm-Aufrufe %+v, erwartet genau den gescheiterten Vorab-Lauf", runs)
			}
			assertNoProbeLeft(t, src)
			if !lg.has("Vorab-Lauf: rm sieht nicht nachweislich denselben Baum") {
				t.Errorf("Protokoll ohne Grund: %q", lg.text())
			}
			// Zweites F8
			src.addFile("/home/a/neu.txt", "n", 0o644, copyTestTime)
			bulkDeleteRun(t, context.Background(), fsys, "neu.txt")
			if smart {
				if !s.isDisabled(bulkRemoveTree) || s.bulkSameTree() {
					t.Errorf("gesperrt %v, Vorab-Lauf gemerkt %v - erwartet gesperrt und nicht gemerkt", s.isDisabled(bulkRemoveTree), s.bulkSameTree())
				}
				if n := len(b.runsOf(bulkRemoveTree)); n != 1 {
					t.Errorf("%d rm-Aufrufe nach dem zweiten F8, erwartet weiter 1 (gesperrt)", n)
				}
			} else if n := len(b.runsOf(bulkRemoveTree)); n != 2 {
				t.Errorf("%d rm-Aufrufe nach dem zweiten F8, erwartet 2 (ohne Sperre erneuter Vorab-Lauf)", n)
			}
			if shadowMem.node("/home/a/projekt") == nil {
				t.Error("nach dem zweiten F8 im anderen Baum gelöscht")
			}
			assertNoProbeLeft(t, src)
		})
	}
}

// TestBulkDeleteEscDuringPreRun - Esc im Vorab-Lauf heißt: kein rm. Das Ergebnis
// ist abgebrochen, die Rückkehr kommt sofort, es gibt keinen echten rm-Aufruf, kein
// Eintrag wurde gelöscht, und rm wird NICHT gesperrt und der Vorab-Lauf nicht
// gemerkt (Esc beweist nichts über den Baum): Ein neues F8 macht den Vorab-Lauf
// noch einmal und löscht dann per rm. Die Prüfdatei entfernt der Hintergrund;
// danach nur Lstat/Remove auf Prüfdateien.
func TestBulkDeleteEscDuringPreRun(t *testing.T) {
	src := bulkDeleteSource()
	s := newSmartBulkFS(src)
	started := make(chan struct{}, 1)
	var block atomic.Bool
	block.Store(true)
	s.onRun = func(ctx context.Context, cmd bulkCommand, paths []string) error {
		if !block.Load() {
			return s.emulate(cmd, paths)
		}
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		s.afterRun.Store(true)
		return context.Cause(ctx)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan deleteEvent, 64)
	go runDelete(ctx, deleteRequest{fs: s, dir: "/home/a", names: []string{"projekt", "notiz.txt"}}, events)
	<-started
	cancel()
	var result deleteResult
	for ev := range events {
		if ev.result != nil {
			result = *ev.result
			break
		}
	}
	if !result.cancelled || result.bulk != 0 || len(result.failures) != 0 || len(result.deletedNames) != 0 {
		t.Errorf("Ergebnis: abgebrochen %v, bulk %d, gelöscht %q, Fehler %s", result.cancelled, result.bulk, result.deletedNames, failureErrors(result.failures))
	}
	waitProbeCleanup(t)
	if runs := s.rmRuns(t, "/home/a"); len(runs.pre) != 1 || len(runs.real) != 0 {
		t.Errorf("rm-Aufrufe %+v, erwartet nur den abgebrochenen Vorab-Lauf", runs)
	}
	for _, p := range []string{"/home/a/projekt", "/home/a/notiz.txt"} {
		if src.node(p) == nil {
			t.Errorf("%s nach Esc gelöscht", p)
		}
	}
	for _, p := range s.removedPaths() {
		if !isBulkProbePath(p) {
			t.Errorf("Remove nach dem Abbruch auf %s", p)
		}
	}
	s.mu.Lock()
	after := append([]string(nil), s.lstatAfterPaths...)
	s.mu.Unlock()
	for _, p := range after {
		if !isBulkProbePath(p) {
			t.Errorf("Lstat nach dem Abbruch auf %s", p)
		}
	}
	assertNoProbeLeft(t, src)
	if s.isDisabled(bulkRemoveTree) || s.bulkSameTree() {
		t.Errorf("nach Esc gesperrt %v / Vorab-Lauf gemerkt %v - Esc beweist nichts", s.isDisabled(bulkRemoveTree), s.bulkSameTree())
	}
	// Neues F8 ohne Esc: Vorab-Lauf wiederholt, dann echter rm
	block.Store(false)
	res, _ := bulkDeleteRun(t, context.Background(), s, "projekt", "notiz.txt")
	if res.bulk != 2 || len(res.failures) != 0 {
		t.Errorf("neues F8: bulk %d, Fehler %s", res.bulk, failureErrors(res.failures))
	}
	if runs := s.rmRuns(t, "/home/a"); len(runs.pre) != 2 || len(runs.real) != 1 {
		t.Errorf("rm-Aufrufe %+v, erwartet 2 Vorab-Läufe und einen echten Lauf", runs)
	}
}

// TestBulkDeleteProbeFileNotCreatable - Lässt sich die Prüfdatei nicht anlegen
// (CreateExclusive scheitert: keine Schreibrechte, Name belegt) oder nicht auf 0600
// setzen (Chmod scheitert), gibt es keinen rm-Aufruf - weder den Vorab-Lauf noch
// den echten -, die Einträge löscht der heutige Weg, und keine Prüfdatei bleibt
// liegen (ein Chmod-Fehler löscht die angelegte Datei wieder: fail-closed). Beide
// Stellen: im Vorab-Lauf (einfaches Fake) und vor dem echten rm (gemerkter
// Vorab-Lauf).
func TestBulkDeleteProbeFileNotCreatable(t *testing.T) {
	deny := func(string) error { return os.ErrPermission }
	for _, c := range []struct {
		name     string
		prepare  func(b *bulkFS)
		wantMade int // angelegte Prüfdateien (CreateExclusive gelang)
	}{
		{"CreateExclusive scheitert", func(b *bulkFS) { b.createErr = deny }, 0},
		{"Chmod scheitert", func(b *bulkFS) { b.chmodErr = deny }, 1},
	} {
		for _, smart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, gemerkter Vorab-Lauf %v", c.name, smart), func(t *testing.T) {
				src := bulkDeleteSource()
				var fsys remoteFS
				var b *bulkFS
				if smart {
					s := newSmartBulkFS(src)
					s.markBulkSameTree()
					b, fsys = s.bulkFS, s
				} else {
					b = newBulkFS(src)
					fsys = b
				}
				c.prepare(b)
				result, lg := bulkDeleteRun(t, context.Background(), fsys, "projekt", "notiz.txt")
				if n := len(b.runsOf(bulkRemoveTree)); n != 0 {
					t.Errorf("%d rm-Aufrufe ohne Prüfdatei", n)
				}
				if len(result.failures) != 0 || result.bulk != 0 {
					t.Errorf("Fehler %s, bulk %d", failureErrors(result.failures), result.bulk)
				}
				for _, p := range []string{"/home/a/projekt", "/home/a/notiz.txt"} {
					if src.node(p) != nil {
						t.Errorf("%s noch da", p)
					}
				}
				assertNoProbeLeft(t, src)
				if !lg.has("Prüfdatei im Fensterverzeichnis nicht anlegbar") {
					t.Errorf("Protokoll ohne Grund: %q", lg.text())
				}
				b.mu.Lock()
				made, removed := len(b.creates), append([]string(nil), b.removes...)
				b.mu.Unlock()
				if made != c.wantMade {
					t.Errorf("%d Prüfdateien angelegt, erwartet %d", made, c.wantMade)
				}
				if c.wantMade == 1 && (len(removed) == 0 || !isBulkProbePath(removed[0])) {
					t.Errorf("angelegte Prüfdatei nach dem Chmod-Fehler nicht entfernt: %q", removed)
				}
			})
		}
	}
}

// TestBulkDeleteProbeFileShape - Die Prüfdatei ist in JEDEM rm-Aufruf der letzte
// Pfad, liegt im KANONISCHEN Fensterverzeichnis (nicht in der Schreibweise des
// Fensters) und wird exklusiv angelegt und auf 0600 gesetzt. Das Fenster zeigt
// hier /home/alias, der Server meldet /home/a als kanonisch: Alle Pfade, auch die
// Prüfdatei, stehen unter /home/a. Prüfdatei und Eintrag stehen nie als Option
// da: absolute Pfade.
func TestBulkDeleteProbeFileShape(t *testing.T) {
	src := newMemFS("/home/a")
	src.addFile("/home/a/notiz.txt", "n", 0o644, copyTestTime)
	src.addFile("/home/alias/notiz.txt", "n", 0o644, copyTestTime)
	b := newBulkFS(src)
	b.realOverride = map[string]string{"/home/alias": "/home/a", "/home/alias/notiz.txt": "/home/a/notiz.txt"}
	result, _ := bulkDeleteRunIn(t, context.Background(), b, "/home/alias", "notiz.txt")
	if len(result.failures) != 0 || result.bulk != 1 {
		t.Fatalf("Fehler %s, bulk %d", failureErrors(result.failures), result.bulk)
	}
	runs := b.rmRuns(t, "/home/a")
	if len(runs.pre) != 1 || len(runs.real) != 1 || !reflect.DeepEqual(runs.real[0], []string{"/home/a/notiz.txt"}) {
		t.Fatalf("rm-Aufrufe %+v", runs)
	}
	for _, paths := range b.runsOf(bulkRemoveTree) {
		for _, p := range paths {
			if strings.HasPrefix(p, "/home/alias") || !strings.HasPrefix(p, "/") {
				t.Errorf("Pfad %q nicht kanonisch/absolut", p)
			}
		}
	}
	b.mu.Lock()
	creates, chmods := append([]string(nil), b.creates...), append([]bulkChmodRecord(nil), b.chmods...)
	b.mu.Unlock()
	if !reflect.DeepEqual(creates, runs.probes) {
		t.Errorf("angelegte Dateien %q, Prüfdateien der Aufrufe %q", creates, runs.probes)
	}
	for _, probe := range runs.probes {
		mode := fs.FileMode(0)
		for _, c := range chmods {
			if c.path == probe {
				mode = c.mode
			}
		}
		if mode != 0o600 {
			t.Errorf("Prüfdatei %s auf %o gesetzt, erwartet 600", probe, mode)
		}
	}
}

// TestBulkDeleteLstatErrorIsNotProof - Ein Lstat-Fehler, der kein "existiert
// nicht" ist, gilt nie als Beleg:
//   - Nach dem echten rm: Lstat der Prüfdatei scheitert (z. B. EIO): "nicht
//     prüfbar", die Prüfdatei wird per SFTP zu entfernen versucht, und rm bleibt
//     frei (keine Sperre: nichts spricht gegen den Baum, nur der Beleg fehlt).
//   - Nach dem echten rm: Lstat eines obersten Eintrags scheitert: Er zählt nicht
//     als per rm gelöscht (kein bulk) und geht den heutigen Weg; keine Sperre.
func TestBulkDeleteLstatErrorIsNotProof(t *testing.T) {
	boom := errors.New("input/output error")
	t.Run("Lstat der Prüfdatei", func(t *testing.T) {
		src := bulkDeleteSource()
		s := newSmartBulkFS(src)
		s.markBulkSameTree()
		s.lstatMap = func(p string, info os.FileInfo, err error) (os.FileInfo, error) {
			if isBulkProbePath(p) {
				return nil, boom
			}
			return info, err
		}
		result, lg := bulkDeleteRun(t, context.Background(), s, "projekt", "notiz.txt")
		if !lg.has("Prüfdatei nicht prüfbar") {
			t.Errorf("Protokoll ohne Hinweis: %q", lg.text())
		}
		if lg.has("rm für") {
			t.Errorf("Erfolg gemeldet trotz fehlendem Beleg: %q", lg.text())
		}
		if s.isDisabled(bulkRemoveTree) {
			t.Error("rm gesperrt: ein Lstat-Fehler ist kein Beleg für einen anderen Baum")
		}
		if len(result.failures) != 0 || src.node("/home/a/projekt") != nil || src.node("/home/a/notiz.txt") != nil {
			t.Errorf("Fehler %s, Einträge da", failureErrors(result.failures))
		}
		removed := s.removedPaths()
		if len(removed) != 1 || !isBulkProbePath(removed[0]) {
			t.Errorf("Remove-Aufrufe %q, erwartet ein Versuch auf die Prüfdatei", removed)
		}
	})
	t.Run("Lstat eines Eintrags", func(t *testing.T) {
		src := bulkDeleteSource()
		s := newSmartBulkFS(src)
		s.markBulkSameTree()
		var failed atomic.Bool
		s.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
			err := s.emulate(cmd, paths)
			s.afterRun.Store(true)
			return err
		}
		s.lstatMap = func(p string, info os.FileInfo, err error) (os.FileInfo, error) {
			// Einmalig, nach dem rm: Der Lstat von notiz.txt scheitert
			if p == "/home/a/notiz.txt" && s.afterRun.Load() && failed.CompareAndSwap(false, true) {
				return nil, boom
			}
			return info, err
		}
		result, _ := bulkDeleteRun(t, context.Background(), s, "projekt", "notiz.txt")
		if result.bulk != 1 {
			t.Errorf("bulk = %d, erwartet 1 (nur projekt ist per Lstat als gelöscht belegt)", result.bulk)
		}
		if s.isDisabled(bulkRemoveTree) {
			t.Error("rm gesperrt wegen eines Lstat-Fehlers")
		}
		if !failed.Load() {
			t.Error("der Lstat-Fehler wurde nie ausgelöst: Test prüft nichts")
		}
	})
	t.Run("Vorab-Lauf: Lstat der Prüfdatei", func(t *testing.T) {
		// Im Vorab-Lauf bedeutet ein Fehler: kein echter rm (nicht belegt). Ob rm
		// dabei gesperrt wird, legt der Test nicht fest (siehe Bericht).
		src := bulkDeleteSource()
		s := newSmartBulkFS(src)
		s.lstatMap = func(p string, info os.FileInfo, err error) (os.FileInfo, error) {
			if isBulkProbePath(p) {
				return nil, boom
			}
			return info, err
		}
		result, lg := bulkDeleteRun(t, context.Background(), s, "projekt", "notiz.txt")
		if runs := s.rmRuns(t, "/home/a"); len(runs.real) != 0 || len(runs.pre) != 1 {
			t.Errorf("rm-Aufrufe %+v, erwartet nur den Vorab-Lauf", runs)
		}
		if s.bulkSameTree() {
			t.Error("Vorab-Lauf als bestanden gemerkt trotz Lstat-Fehler")
		}
		if len(result.failures) != 0 || result.bulk != 0 || src.node("/home/a/projekt") != nil {
			t.Errorf("Fehler %s, bulk %d", failureErrors(result.failures), result.bulk)
		}
		if !lg.has("Prüfdatei nicht prüfbar") {
			t.Errorf("Protokoll ohne Hinweis: %q", lg.text())
		}
	})
}

// TestBulkDeleteEscRemovesOnlyAnEmptyRegularProbe - Nach Esc entfernt der
// Hintergrund die Prüfdatei nur, wenn sie per Lstat noch eine LEERE REGULÄRE Datei
// ist (removeBulkProbe). Angriff: Unterdessen steht an ihrem Namen ein Verzeichnis,
// ein Symlink oder eine Datei mit Inhalt (jemand hat etwas untergeschoben, oder
// rm hat sie beschrieben): Dann kein Remove, das Untergeschobene bleibt stehen.
// Fehlt sie schon, auch kein Remove. In jedem Fall nach Esc nur Lstat/Remove auf
// die Prüfdatei, nie auf einen Eintrag.
func TestBulkDeleteEscRemovesOnlyAnEmptyRegularProbe(t *testing.T) {
	cases := []struct {
		name       string
		replace    func(m *memFS, probe string)
		wantRemove bool
		wantLeft   bool // der Pfad besteht danach noch
	}{
		{"leere reguläre Datei", func(m *memFS, probe string) {}, true, false},
		{"Verzeichnis", func(m *memFS, probe string) {
			m.nodes[probe] = &memNode{mode: fs.ModeDir | 0o700}
		}, false, true},
		{"Symlink", func(m *memFS, probe string) {
			m.nodes[probe] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/home/fremd/secret.txt"}
		}, false, true},
		{"Datei mit Inhalt", func(m *memFS, probe string) {
			m.nodes[probe] = &memNode{mode: 0o600, data: []byte("x")}
		}, false, true},
		{"schon verschwunden", func(m *memFS, probe string) {
			delete(m.nodes, probe)
		}, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := bulkDeleteSource()
			s := newSmartBulkFS(src)
			s.markBulkSameTree()
			var probe string
			started := make(chan struct{})
			var startedOnce sync.Once
			s.onRun = func(ctx context.Context, _ bulkCommand, paths []string) error {
				probe = paths[len(paths)-1]
				startedOnce.Do(func() { close(started) })
				<-ctx.Done()
				// Vor der Rückkehr: Der Pfad der Prüfdatei wird ersetzt
				src.mu.Lock()
				c.replace(src, probe)
				src.mu.Unlock()
				s.afterRun.Store(true)
				return context.Cause(ctx)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			events := make(chan deleteEvent, 64)
			go runDelete(ctx, deleteRequest{fs: s, dir: "/home/a", names: []string{"projekt", "notiz.txt"}}, events)
			<-started
			cancel()
			var result deleteResult
			for ev := range events {
				if ev.result != nil {
					result = *ev.result
					break
				}
			}
			if !result.cancelled {
				t.Error("nicht als abgebrochen gemeldet")
			}
			waitProbeCleanup(t)
			removed := s.removedPaths()
			if c.wantRemove && (len(removed) != 1 || removed[0] != probe) {
				t.Errorf("Remove-Aufrufe %q, erwartet genau die Prüfdatei %s", removed, probe)
			}
			if !c.wantRemove && len(removed) != 0 {
				t.Errorf("Remove-Aufrufe %q, erwartet keinen", removed)
			}
			if left := src.node(probe) != nil; left != c.wantLeft {
				t.Errorf("Pfad der Prüfdatei besteht noch = %v, erwartet %v", left, c.wantLeft)
			}
			s.mu.Lock()
			after := append([]string(nil), s.lstatAfterPaths...)
			s.mu.Unlock()
			for _, p := range after {
				if p != probe {
					t.Errorf("Lstat nach dem Abbruch auf %s (nur die Prüfdatei ist erlaubt)", p)
				}
			}
			for _, p := range []string{"/home/a/projekt", "/home/a/notiz.txt", "/home/fremd/secret.txt"} {
				if src.node(p) == nil {
					t.Errorf("%s nach Esc gelöscht", p)
				}
			}
		})
	}
}

// TestBulkDeleteKeepsNamesDeletedByRmAfterAbort - Wird nach dem Lstat der obersten
// Einträge abgebrochen (Esc, wenn rm schon fertig ist), gehören die per rm
// gelöschten Namen weiter in deletedNames, damit das Fenster sie nicht mehr zeigt
// und die Markierung fallen lässt. Nur die übrigen (hier der Symlink "lnk", der
// nie in rm geht) werden übersprungen: Die Schleife in runDelete macht dort
// "continue", nicht "break" - sonst fehlte "notiz.txt", das hinter "lnk" steht.
func TestBulkDeleteKeepsNamesDeletedByRmAfterAbort(t *testing.T) {
	src := bulkDeleteSource()
	s := newSmartBulkFS(src)
	s.markBulkSameTree()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
		err := s.emulate(cmd, paths)
		s.afterRun.Store(true)
		return err
	}
	// Esc, während der Lstat von notiz.txt nach dem rm läuft (der Aufruf liefert
	// dann noch "existiert nicht")
	s.onLstat = func(p string) {
		if p == "/home/a/notiz.txt" && s.afterRun.Load() {
			cancel()
		}
	}
	result, _ := bulkDeleteRun(t, ctx, s, "lnk", "notiz.txt")
	if !result.cancelled {
		t.Error("nicht als abgebrochen gemeldet")
	}
	if want := []string{"notiz.txt"}; !reflect.DeepEqual(result.deletedNames, want) {
		t.Errorf("deletedNames = %q, erwartet %q", result.deletedNames, want)
	}
	if result.bulk != 1 || len(result.failures) != 0 {
		t.Errorf("bulk %d, Fehler %s", result.bulk, failureErrors(result.failures))
	}
	if src.node("/home/a/notiz.txt") != nil {
		t.Error("notiz.txt noch da")
	}
	if src.node("/home/a/lnk") == nil {
		t.Error("Symlink nach Esc gelöscht")
	}
}
