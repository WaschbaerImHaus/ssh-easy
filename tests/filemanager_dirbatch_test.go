// Paket main - Tests: neue Verzeichnisse gebündelt anlegen (Build 92)
//
// Beim Kopieren und Verschieben auf einen Server mit GNU coreutils legt EIN
// mkdir-Befehl alle Verzeichnisse eines neuen Teilbaums an (planDirBatch,
// runDirBatch, fallbackDirBatch). Die Tests laufen gegen bulkFS (aus
// filemanager_bulk_delete_test.go) mit memFS als Ziel und prüfen:
//   - wann gebündelt wird (ab 8 Verzeichnissen UNTER dem neuen Verzeichnis, X
//     selbst zählt nicht, Eltern vor Kindern) und wann nie (vorhandenes Ziel,
//     nicht kanonisches Zielverzeichnis, Befehl nicht frei, X gescheitert),
//   - den Rückfall nach einem Fehler (alles angelegt, Rechte wie in der Quelle;
//     unterschobene Datei oder Symlink: Fehler nur für diesen Teilbaum, sein
//     Inhalt landet nie darin),
//   - Rechte am Ende (finishDirs) auch für Namen mit Nicht-ASCII-Zeichen,
//   - Esc, Verschieben und dass der Lokale PC nie gefragt wird.
//
// Der echte Weg über SSH steht in filemanager_exec_sftpfs_test.go.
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
	"path"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// dirBatchDirs sind die Verzeichnisse eines Teilbaums in fester Reihenfolge
// (die ersten n werden genutzt): Nicht-ASCII-Namen, Verschachtelung und
// Geschwister. Jedes bekommt in der Quelle ein eigenes Recht, das am Ende am
// Ziel gelten muss (kein Recht ist 0700, damit "bleibt 0700" auffällt).
var dirBatchDirs = []string{
	"Bücher", "Bücher/Kapitel", "d01", "d01/tief", "d01/tief/tiefer", "d02", "d03", "d03/x",
	"e01", "e02", "e03", "e04", "e05", "e06", "e07", "e08",
}

// dirBatchModes sind die Rechte der Quellverzeichnisse (reihum).
var dirBatchModes = []fs.FileMode{0o750, 0o755, 0o711, 0o775, 0o751}

// addDirBatchTree legt unter root (z. B. /home/a/baum) n Verzeichnisse an, je
// mit einer Datei, dazu eine Datei im Wurzelverzeichnis. Liefert die relativen
// Namen der Verzeichnisse.
func addDirBatchTree(src *memFS, root string, n int) []string {
	src.addDir(root, 0o750)
	src.addFile(root+"/wurzel.txt", "wurzel", 0o644, copyTestTime)
	var rels []string
	for i := 0; i < n; i++ {
		rel := dirBatchDirs[i]
		src.addDir(root+"/"+rel, dirBatchModes[i%len(dirBatchModes)])
		src.nodes[root+"/"+rel].modTime = copyTestTime
		src.addFile(root+"/"+rel+"/datei.txt", "inhalt:"+rel, 0o644, copyTestTime)
		rels = append(rels, rel)
	}
	return rels
}

// bulkCopyRun kopiert die Namen von /home/a nach dstDir und liefert Ergebnis
// und Protokoll. Rückfragen sind Fehler. Nur aus der Test-Goroutine aufrufen
// (hängt der Lauf, bricht der Test mit t.FailNow ab); aus anderen Goroutinen
// bulkCopyRunErr nehmen.
func bulkCopyRun(t *testing.T, ctx context.Context, src, dst remoteFS, dstDir string, move bool, names ...string) (copyResult, *budgetLog) {
	t.Helper()
	res, lg, ok := bulkCopyRunErr(t, ctx, src, dst, dstDir, move, names...)
	if !ok {
		t.FailNow()
	}
	return res, lg
}

// bulkCopyRunErr wie bulkCopyRun, aber ohne t.Fatal und damit aus jeder
// Goroutine nutzbar: Hängt der Lauf (10 s), meldet es t.Errorf und liefert
// ok = false; der Aufrufer kehrt dann zurück.
func bulkCopyRunErr(t *testing.T, ctx context.Context, src, dst remoteFS, dstDir string, move bool, names ...string) (copyResult, *budgetLog, bool) {
	t.Helper()
	lg := &budgetLog{}
	req := copyRequest{src: src, dst: dst, srcDir: "/home/a", dstDir: dstDir, names: names, move: move,
		logf: func(format string, args ...interface{}) { lg.add(fmt.Sprintf(format, args...)) }}
	events := make(chan copyEvent, 16)
	answers := make(chan copyConflictAnswer, 1)
	go runCopy(ctx, req, events, answers)
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.result != nil {
				return *ev.result, lg, true
			}
			if ev.conflict != "" {
				t.Errorf("unerwartete Rückfrage für %s", ev.conflict)
				answers <- copyAnswerAbort
			}
		case <-timeout:
			t.Errorf("runCopy hängt")
			return copyResult{}, lg, false
		}
	}
}

// assertDirBatchResult prüft Zielbaum und Rechte: Jedes Verzeichnis und jede
// Datei der Quelle ist am Ziel, Verzeichnisse mit den Rechten der Quelle (nicht
// mehr 0700 vom Anlegen), Dateien mit Inhalt.
func assertDirBatchResult(t *testing.T, label string, dst *memFS, root, dstRoot string, rels []string) {
	t.Helper()
	check := func(p string, want fs.FileMode) {
		n := dst.node(p)
		if n == nil || !n.mode.IsDir() {
			t.Errorf("%s: Verzeichnis %s fehlt", label, p)
			return
		}
		if n.mode.Perm() != want.Perm() {
			t.Errorf("%s: Rechte von %s = %o, erwartet %o (wie in der Quelle)", label, p, n.mode.Perm(), want.Perm())
		}
	}
	check(dstRoot, 0o750)
	for i, rel := range rels {
		check(dstRoot+"/"+rel, dirBatchModes[i%len(dirBatchModes)])
		if got, ok := dst.content(dstRoot + "/" + rel + "/datei.txt"); !ok || got != "inhalt:"+rel {
			t.Errorf("%s: %s/datei.txt = %q, %v", label, rel, got, ok)
		}
	}
	if got, ok := dst.content(dstRoot + "/wurzel.txt"); !ok || got != "wurzel" {
		t.Errorf("%s: wurzel.txt = %q, %v", label, got, ok)
	}
}

// assertParentsFirst prüft, dass in der Liste jedes Elternverzeichnis vor
// seinen Kindern steht (oder außerhalb der Liste liegt: base), kein Pfad
// doppelt vorkommt und keiner base selbst ist.
func assertParentsFirst(t *testing.T, paths []string, base string) {
	t.Helper()
	seen := map[string]bool{}
	for _, p := range paths {
		if p == base {
			t.Errorf("%s selbst steht im Befehl", base)
		}
		if !strings.HasPrefix(p, base+"/") {
			t.Errorf("%s liegt nicht unter %s", p, base)
		}
		if parent := path.Dir(p); parent != base && !seen[parent] {
			t.Errorf("%s steht vor seinem Elternverzeichnis %s", p, parent)
		}
		if seen[p] {
			t.Errorf("%s doppelt", p)
		}
		seen[p] = true
	}
}

// TestBulkMkdirOneCallParentsFirst - Ein neuer Teilbaum mit 10 Verzeichnissen
// (ohne X) wird mit genau EINEM mkdir-Aufruf angelegt: Eltern vor Kindern, X
// (das Wurzelverzeichnis) nicht im Befehl und nur X per SFTP-Mkdir. Alles
// kommt an (Dateien, Verzeichnisse), die Rechte am Ende gleichen der Quelle.
func TestBulkMkdirOneCallParentsFirst(t *testing.T) {
	src := newMemFS("/home/a")
	rels := addDirBatchTree(src, "/home/a/baum", 10)
	dst := newMemFS("/srv/b")
	b := newBulkFS(dst)
	res, lg := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
	if len(res.failures) != 0 || res.cancelled {
		t.Fatalf("Fehler: %s", failureErrors(res.failures))
	}
	runs := b.runsOf(bulkMakeDirs)
	if len(runs) != 1 {
		t.Fatalf("mkdir-Aufrufe = %d, erwartet 1", len(runs))
	}
	if len(runs[0]) != 10 {
		t.Errorf("%d Pfade im Befehl, erwartet 10 (ohne X)", len(runs[0]))
	}
	assertParentsFirst(t, runs[0], "/srv/b/baum")
	if n := b.mkdirCalls.Load(); n != 1 {
		t.Errorf("%d Mkdir über SFTP, erwartet 1 (nur X)", n)
	}
	assertDirBatchResult(t, "gebündelt", dst, "/home/a/baum", "/srv/b/baum", rels)
	if !lg.has("mkdir für 10 Verzeichnisse") {
		t.Errorf("Protokoll: %q", lg.text())
	}
	if len(b.runsOf(bulkRemoveTree)) != 0 {
		t.Error("rm beim Kopieren aufgerufen")
	}
}

// TestBulkMkdirThreshold - Erst ab bulkMkdirMin = 8 Verzeichnissen UNTER dem
// neuen Verzeichnis wird gebündelt. Randfall: 7 Unterverzeichnisse (8 mit X)
// geben keinen Aufruf (X zählt nicht mit), 8 einen; die Grenze ist die
// Variable. Ohne Bündel legt SFTP alle an (Mkdir je Verzeichnis).
func TestBulkMkdirThreshold(t *testing.T) {
	bulkKeepVars(t)
	for _, c := range []struct {
		subdirs, min, wantRuns int
	}{
		{7, 8, 0}, {8, 8, 1}, {9, 8, 1}, {1, 8, 0}, {0, 8, 0}, {3, 3, 1}, {2, 3, 0}, {8, 9, 0},
	} {
		t.Run(fmt.Sprintf("%d Verzeichnisse, Grenze %d", c.subdirs, c.min), func(t *testing.T) {
			bulkMkdirMin = c.min
			src := newMemFS("/home/a")
			rels := addDirBatchTree(src, "/home/a/baum", c.subdirs)
			dst := newMemFS("/srv/b")
			b := newBulkFS(dst)
			res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
			if len(res.failures) != 0 {
				t.Fatalf("Fehler: %s", failureErrors(res.failures))
			}
			if n := len(b.runsOf(bulkMakeDirs)); n != c.wantRuns {
				t.Errorf("mkdir-Aufrufe = %d, erwartet %d", n, c.wantRuns)
			}
			wantMkdir := 1 + c.subdirs
			if c.wantRuns == 1 {
				wantMkdir = 1
			}
			if n := int(b.mkdirCalls.Load()); n != wantMkdir {
				t.Errorf("Mkdir über SFTP = %d, erwartet %d", n, wantMkdir)
			}
			assertDirBatchResult(t, "Grenze", dst, "/home/a/baum", "/srv/b/baum", rels)
		})
	}
}

// TestBulkMkdirNeverIntoExistingDirectory - Ein vorhandenes Verzeichnis
// (Zusammenführen) wird nie gebündelt: Es gibt keinen Aufruf, jedes neue
// Unterverzeichnis entsteht einzeln. Ein NEUER Teilbaum darin (baum/neu, 9
// Verzeichnisse) wird dagegen gebündelt, aber nur er: Weder baum noch baum/neu
// stehen im Befehl. Ist baum/neu selbst vorhanden, gibt es wieder keinen Aufruf.
// Vorhandene Dateien bleiben unberührt.
func TestBulkMkdirNeverIntoExistingDirectory(t *testing.T) {
	t.Run("vorhandenes Wurzelverzeichnis", func(t *testing.T) {
		src := newMemFS("/home/a")
		rels := addDirBatchTree(src, "/home/a/baum", 10)
		dst := newMemFS("/srv/b")
		dst.addFile("/srv/b/baum/alt.txt", "alt", 0o644, copyTestTime)
		b := newBulkFS(dst)
		res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
		if len(res.failures) != 0 {
			t.Fatalf("Fehler: %s", failureErrors(res.failures))
		}
		if n := len(b.runsOf(bulkMakeDirs)); n != 0 {
			t.Errorf("%d mkdir-Aufrufe in ein vorhandenes Verzeichnis", n)
		}
		if got, ok := dst.content("/srv/b/baum/alt.txt"); !ok || got != "alt" {
			t.Errorf("vorhandene Datei verändert: %q, %v", got, ok)
		}
		for _, rel := range rels {
			if n := dst.node("/srv/b/baum/" + rel); n == nil || !n.mode.IsDir() {
				t.Errorf("%s fehlt", rel)
			}
		}
	})
	t.Run("neuer Teilbaum in vorhandenem Verzeichnis", func(t *testing.T) {
		src := newMemFS("/home/a")
		src.addFile("/home/a/baum/neu/wurzel.txt", "w", 0o644, copyTestTime)
		for i := 0; i < 9; i++ {
			src.addFile(fmt.Sprintf("/home/a/baum/neu/e%02d/datei.txt", i), "x", 0o644, copyTestTime)
		}
		dst := newMemFS("/srv/b")
		dst.addDir("/srv/b/baum", 0o755)
		b := newBulkFS(dst)
		res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
		if len(res.failures) != 0 {
			t.Fatalf("Fehler: %s", failureErrors(res.failures))
		}
		runs := b.runsOf(bulkMakeDirs)
		if len(runs) != 1 || len(runs[0]) != 9 {
			t.Fatalf("mkdir-Aufrufe = %q, erwartet einer mit 9 Pfaden", runs)
		}
		assertParentsFirst(t, runs[0], "/srv/b/baum/neu")
		if n := int(b.mkdirCalls.Load()); n != 1 {
			t.Errorf("%d Mkdir über SFTP, erwartet 1 (nur baum/neu)", n)
		}
	})
	t.Run("Teilbaum selbst vorhanden", func(t *testing.T) {
		src := newMemFS("/home/a")
		for i := 0; i < 9; i++ {
			src.addFile(fmt.Sprintf("/home/a/baum/neu/e%02d/datei.txt", i), "x", 0o644, copyTestTime)
		}
		dst := newMemFS("/srv/b")
		dst.addDir("/srv/b/baum/neu", 0o755)
		b := newBulkFS(dst)
		res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
		if len(res.failures) != 0 {
			t.Fatalf("Fehler: %s", failureErrors(res.failures))
		}
		if n := len(b.runsOf(bulkMakeDirs)); n != 0 {
			t.Errorf("%d mkdir-Aufrufe in ein vorhandenes Verzeichnis", n)
		}
		if n := dst.node("/srv/b/baum/neu/e08"); n == nil {
			t.Error("e08 nicht angelegt")
		}
	})
}

// TestBulkMkdirNeedsCanonicalTargetAndFreeCommand - Kein Aufruf, wenn
//   - das Zielverzeichnis nicht kanonisch ist (RealPath nennt einen anderen
//     Pfad: Befehl und SFTP könnten verschiedene Orte meinen) oder RealPath
//     fehlschlägt (noRealPathFS) oder nicht absolut ist,
//   - mkdir für die Verbindung nicht frei ist (BusyBox, nur rm frei) oder
//     bulkEnabled aus ist (dann wird nicht einmal gefragt).
//
// In jedem Fall kommt alles über SFTP vollständig an. Gegenprobe: dieselbe
// Quelle mit kanonischem Ziel bündelt. Die Freigabe wird je Lauf genau einmal
// gefragt, auch bei zwei Bäumen; zwei neue Bäume geben zwei Aufrufe.
func TestBulkMkdirNeedsCanonicalTargetAndFreeCommand(t *testing.T) {
	bulkKeepVars(t)
	run := func(t *testing.T, prepare func(dst *memFS) *bulkFS) (*bulkFS, *memFS, copyResult, *budgetLog, []string) {
		t.Helper()
		src := newMemFS("/home/a")
		rels := addDirBatchTree(src, "/home/a/baum", 10)
		dst := newMemFS("/srv/b")
		b := prepare(dst)
		res, lg := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
		return b, dst, res, lg, rels
	}
	expectSFTP := func(t *testing.T, b *bulkFS, dst *memFS, res copyResult, rels []string) {
		t.Helper()
		if len(res.failures) != 0 {
			t.Errorf("Fehler: %s", failureErrors(res.failures))
		}
		if n := len(b.runsOf(bulkMakeDirs)); n != 0 {
			t.Errorf("%d mkdir-Aufrufe", n)
		}
		if n := int(b.mkdirCalls.Load()); n != 11 {
			t.Errorf("%d Mkdir über SFTP, erwartet 11", n)
		}
		assertDirBatchResult(t, "SFTP", dst, "/home/a/baum", "/srv/b/baum", rels)
	}
	t.Run("Gegenprobe kanonisch", func(t *testing.T) {
		b, dst, res, _, rels := run(t, newBulkFS)
		if len(res.failures) != 0 || len(b.runsOf(bulkMakeDirs)) != 1 {
			t.Errorf("Fehler %s, Aufrufe %d", failureErrors(res.failures), len(b.runsOf(bulkMakeDirs)))
		}
		assertDirBatchResult(t, "Gegenprobe", dst, "/home/a/baum", "/srv/b/baum", rels)
	})
	t.Run("RealPath nennt anderen Ort", func(t *testing.T) {
		b, dst, res, lg, rels := run(t, func(dst *memFS) *bulkFS {
			b := newBulkFS(dst)
			b.realOverride = map[string]string{"/srv/b": "/srv/anders"}
			return b
		})
		expectSFTP(t, b, dst, res, rels)
		if !lg.has("nicht kanonisch") {
			t.Errorf("Protokoll ohne Grund: %q", lg.text())
		}
	})
	t.Run("RealPath nur andere Schreibweise", func(t *testing.T) {
		b, dst, res, _, rels := run(t, func(dst *memFS) *bulkFS {
			b := newBulkFS(dst)
			b.realOverride = map[string]string{"/srv/b": "/srv/B"}
			return b
		})
		expectSFTP(t, b, dst, res, rels)
	})
	t.Run("RealPath nicht absolut", func(t *testing.T) {
		b, dst, res, _, rels := run(t, func(dst *memFS) *bulkFS {
			b := newBulkFS(dst)
			b.realOverride = map[string]string{"/srv/b": "srv/b"}
			return b
		})
		expectSFTP(t, b, dst, res, rels)
	})
	t.Run("RealPath scheitert", func(t *testing.T) {
		b, dst, res, _, rels := run(t, func(dst *memFS) *bulkFS {
			return wrapBulkFS(&noRealPathFS{&swapFS{memFS: dst}}, dst)
		})
		expectSFTP(t, b, dst, res, rels)
	})
	t.Run("mkdir nicht frei", func(t *testing.T) {
		b, dst, res, lg, rels := run(t, func(dst *memFS) *bulkFS {
			b := newBulkFS(dst)
			b.avail = map[bulkCommand]bool{bulkRemoveTree: true}
			b.note = "Massenbefehle per Exec an: rm (GNU coreutils); mkdir über SFTP (Testgrund)"
			return b
		})
		expectSFTP(t, b, dst, res, rels)
		if !lg.has("Testgrund") {
			t.Errorf("Hinweis nicht im Protokoll: %q", lg.text())
		}
	})
	t.Run("bulkEnabled aus", func(t *testing.T) {
		bulkKeepVars(t)
		bulkEnabled = false
		b, dst, res, _, rels := run(t, newBulkFS)
		expectSFTP(t, b, dst, res, rels)
		if b.availCount(bulkMakeDirs) != 0 {
			t.Error("trotz abgeschaltetem Schalter gefragt")
		}
	})
	t.Run("Freigabe einmal je Lauf", func(t *testing.T) {
		src := newMemFS("/home/a")
		addDirBatchTree(src, "/home/a/baum", 10)
		addDirBatchTree(src, "/home/a/baum2", 9)
		dst := newMemFS("/srv/b")
		b := newBulkFS(dst)
		res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum", "baum2")
		if len(res.failures) != 0 {
			t.Fatalf("Fehler: %s", failureErrors(res.failures))
		}
		if n := len(b.runsOf(bulkMakeDirs)); n != 2 {
			t.Errorf("mkdir-Aufrufe = %d, erwartet 2 (je Baum einer)", n)
		}
		if n := b.availCount(bulkMakeDirs); n != 1 {
			t.Errorf("Freigabe %d Mal gefragt, erwartet 1", n)
		}
	})
}

// sameOwner liefert allen Einträgen dieselbe UID (wie ein Server, auf dem alles
// dem angemeldeten Benutzer gehört).
func sameOwner(string) (uint32, bool) { return 1000, true }

// TestBulkMkdirFallbackAfterPartialFailure - mkdir legt die Hälfte an und
// meldet Fehler: Der Rückfall legt den Rest einzeln an (Mkdir nur für die
// fehlenden) und übernimmt die vorhandenen nur, weil sie 0700 haben UND
// denselben Besitzer wie X (UID aus *sftp.FileStat; Build 92). Ergebnis: alles
// da, keine Fehler, Rechte wie in der Quelle, Dateien vollständig. Zwei weitere
// Modi: Exit 1 ganz ohne Anlegen (alle einzeln) und "alles angelegt, aber Exit
// 1" (kein Mkdir mehr). Gegenprobe: ohne Fehler kein Rückfall.
func TestBulkMkdirFallbackAfterPartialFailure(t *testing.T) {
	cases := []struct {
		name      string
		run       func(b *bulkFS) func(context.Context, bulkCommand, []string) error
		wantMkdir func(n int) int
	}{
		{"Hälfte angelegt, dann Fehler", func(b *bulkFS) func(context.Context, bulkCommand, []string) error {
			return func(_ context.Context, cmd bulkCommand, paths []string) error {
				_ = b.emulate(cmd, paths[:len(paths)/2])
				return errors.New("exit status 1")
			}
		}, func(n int) int { return 1 + n - n/2 }},
		{"nichts angelegt, Exit 1", func(b *bulkFS) func(context.Context, bulkCommand, []string) error {
			return func(context.Context, bulkCommand, []string) error { return errors.New("exit status 1") }
		}, func(n int) int { return 1 + n }},
		{"alles angelegt, Exit 1", func(b *bulkFS) func(context.Context, bulkCommand, []string) error {
			return func(_ context.Context, cmd bulkCommand, paths []string) error {
				_ = b.emulate(cmd, paths)
				return errors.New("exit status 1")
			}
		}, func(n int) int { return 1 }},
		{"stderr trotz Exit 0", func(b *bulkFS) func(context.Context, bulkCommand, []string) error {
			return func(_ context.Context, cmd bulkCommand, paths []string) error {
				_ = b.emulate(cmd, paths[:3])
				return errors.New("stderr: mkdir: warning")
			}
		}, func(n int) int { return 1 + n - 3 }},
		{"Gegenprobe ohne Fehler", func(b *bulkFS) func(context.Context, bulkCommand, []string) error {
			return nil
		}, func(n int) int { return 1 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			const n = 12
			src := newMemFS("/home/a")
			rels := addDirBatchTree(src, "/home/a/baum", n)
			dst := newMemFS("/srv/b")
			b := newBulkFS(dst)
			b.lstatMap = withOwners(sameOwner)
			b.onRun = c.run(b)
			res, lg := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
			if len(res.failures) != 0 || res.cancelled {
				t.Fatalf("Fehler: %s", failureErrors(res.failures))
			}
			if got := len(b.runsOf(bulkMakeDirs)); got != 1 {
				t.Errorf("mkdir-Aufrufe = %d, erwartet 1", got)
			}
			if got, want := int(b.mkdirCalls.Load()), c.wantMkdir(n); got != want {
				t.Errorf("Mkdir über SFTP = %d, erwartet %d", got, want)
			}
			assertDirBatchResult(t, c.name, dst, "/home/a/baum", "/srv/b/baum", rels)
			if c.name != "Gegenprobe ohne Fehler" && !lg.has("mkdir unvollständig") {
				t.Errorf("Protokoll ohne Hinweis auf den Rückfall: %q", lg.text())
			}
			if c.name == "Gegenprobe ohne Fehler" && lg.has("unvollständig") {
				t.Errorf("Rückfall ohne Fehler: %q", lg.text())
			}
		})
	}
}

// TestBulkMkdirFallbackPlantedEntry - Während mkdir läuft, steht an einer Stelle
// plötzlich eine Datei bzw. ein Symlink (Angriff: untergeschobener Eintrag, damit
// der Inhalt in einen fremden Ort geschrieben wird; die übrigen, vom Fake
// angelegten Verzeichnisse haben 0700 und die UID von X und werden übernommen).
// Erwartet: genau EIN Fehler
// errTargetTypeMismatch für diesen Pfad, sein Teilbaum (Kind-Verzeichnis, Dateien)
// wird still übersprungen und landet nie darin und nie im Ziel des Links; der
// Eintrag selbst bleibt unverändert; alle anderen Verzeichnisse sind
// vollständig mit Rechten wie in der Quelle.
func TestBulkMkdirFallbackPlantedEntry(t *testing.T) {
	const planted = "/srv/b/baum/d01/tief"
	for _, kind := range []string{"Datei", "Symlink", "Symlink auf Verzeichnis"} {
		t.Run(kind, func(t *testing.T) {
			src := newMemFS("/home/a")
			rels := addDirBatchTree(src, "/home/a/baum", 12)
			dst := newMemFS("/srv/b")
			dst.addFile("/srv/fremd/vorhanden.txt", "fremd", 0o644, copyTestTime)
			b := newBulkFS(dst)
			b.lstatMap = withOwners(sameOwner)
			b.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
				dst.mu.Lock()
				switch kind {
				case "Datei":
					dst.nodes[planted] = &memNode{mode: 0o644, data: []byte("untergeschoben")}
				case "Symlink":
					dst.nodes[planted] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/nirgendwo"}
				default:
					dst.nodes[planted] = &memNode{mode: fs.ModeSymlink | 0o777, target: "/srv/fremd"}
				}
				dst.mu.Unlock()
				return b.emulate(cmd, paths)
			}
			res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
			if len(res.failures) != 1 || res.failures[0].path != planted || !errors.Is(res.failures[0].err, errTargetTypeMismatch) {
				t.Fatalf("Fehler = %q, erwartet genau einen errTargetTypeMismatch für %s", failureErrors(res.failures), planted)
			}
			if n := dst.node(planted); n == nil || n.mode.IsDir() {
				t.Errorf("Eintrag %s verändert: %+v", planted, n)
			}
			if kind == "Datei" {
				if got, _ := dst.content(planted); got != "untergeschoben" {
					t.Errorf("Datei überschrieben: %q", got)
				}
			}
			// Nichts unterhalb des untergeschobenen Eintrags und nichts im Link-Ziel
			for _, k := range memKeys(dst) {
				if strings.HasPrefix(k, planted+"/") {
					t.Errorf("Inhalt unter dem untergeschobenen Eintrag: %s", k)
				}
				if strings.HasPrefix(k, "/srv/fremd/") && k != "/srv/fremd/vorhanden.txt" {
					t.Errorf("Inhalt im Ziel des Links: %s", k)
				}
			}
			// Alle anderen Verzeichnisse vollständig und mit den Rechten der Quelle
			for i, rel := range rels {
				if rel == "d01/tief" || rel == "d01/tief/tiefer" {
					continue
				}
				p := "/srv/b/baum/" + rel
				if n := dst.node(p); n == nil || n.mode.Perm() != dirBatchModes[i%len(dirBatchModes)] {
					t.Errorf("%s: %+v", p, n)
				}
				if got, ok := dst.content(p + "/datei.txt"); !ok || got != "inhalt:"+rel {
					t.Errorf("%s/datei.txt = %q, %v", p, got, ok)
				}
			}
			if _, ok := dst.content("/srv/b/baum/d01/datei.txt"); !ok {
				t.Error("Datei im Elternverzeichnis des betroffenen Teilbaums fehlt")
			}
		})
	}
}

// TestBulkMkdirRootFailureSkipsEverything - Scheitert das oberste neue
// Verzeichnis X (hier: keine Rechte im Ziel), gibt es keinen mkdir-Aufruf,
// kein Verzeichnis und keine Datei darunter (Regel aus Build 58: nichts in ein
// Verzeichnis, das nicht angelegt wurde). Der Fehler kommt einmal für X, der
// Lauf endet (kein Hängen, alle Aufträge geschlossen). Gegenprobe: Ein
// anderer Baum im selben Lauf wird normal gebündelt.
func TestBulkMkdirRootFailureSkipsEverything(t *testing.T) {
	src := newMemFS("/home/a")
	addDirBatchTree(src, "/home/a/baum", 10)
	dst := newMemFS("/srv/b")
	dst.denied["/srv/b"] = true
	b := newBulkFS(dst)
	res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
	if n := len(b.runsOf(bulkMakeDirs)); n != 0 {
		t.Errorf("%d mkdir-Aufrufe nach gescheitertem X", n)
	}
	if len(res.failures) != 1 || res.failures[0].path != "/srv/b/baum" || !errors.Is(res.failures[0].err, os.ErrPermission) {
		t.Errorf("Fehler = %q, erwartet genau einen für /srv/b/baum", failureErrors(res.failures))
	}
	for _, k := range memKeys(dst) {
		if strings.HasPrefix(k, "/srv/b/baum") {
			t.Errorf("trotz gescheitertem X angelegt: %s", k)
		}
	}
	// Gegenprobe: ein zweiter Baum unter einem Verzeichnis ohne Sperre
	dst2 := newMemFS("/srv/b")
	b2 := newBulkFS(dst2)
	res2, _ := bulkCopyRun(t, context.Background(), src, b2, "/srv/b", false, "baum")
	if len(res2.failures) != 0 || len(b2.runsOf(bulkMakeDirs)) != 1 {
		t.Errorf("Gegenprobe: Fehler %s, Aufrufe %d", failureErrors(res2.failures), len(b2.runsOf(bulkMakeDirs)))
	}
}

// TestBulkMkdirNonASCIINamesGetFinalPermissions - Namen mit Nicht-ASCII-Zeichen
// ("Bücher", "Bücher/Kapitel") sind Verzeichnisse des Bündels: dispatch
// übernimmt ihren Auftrag, ohne targetInfo zu fragen, und finishDirs setzt am
// Ende ihre Rechte (0750 und 0755 statt 0700 vom Anlegen). Würde targetInfo
// gefragt, fände der Lstat das schon angelegte Verzeichnis, behandelte es als
// vorhandenes (Zusammenführen) und ließe es bei 0700. Sie werden außerdem nie
// einzeln per Mkdir angelegt.
func TestBulkMkdirNonASCIINamesGetFinalPermissions(t *testing.T) {
	src := newMemFS("/home/a")
	addDirBatchTree(src, "/home/a/baum", 10)
	dst := newMemFS("/srv/b")
	b := newBulkFS(dst)
	res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
	if len(res.failures) != 0 {
		t.Fatalf("Fehler: %s", failureErrors(res.failures))
	}
	for _, c := range []struct {
		rel  string
		mode fs.FileMode
	}{{"Bücher", 0o750}, {"Bücher/Kapitel", 0o755}} {
		n := dst.node("/srv/b/baum/" + c.rel)
		if n == nil || n.mode.Perm() != c.mode {
			t.Errorf("%s: %+v, erwartet Rechte %o", c.rel, n, c.mode)
		}
	}
	if n := int(b.mkdirCalls.Load()); n != 1 {
		t.Errorf("%d Mkdir über SFTP (Nicht-ASCII-Namen einzeln angelegt?)", n)
	}
	// Alle 11 Dateien kamen an, der oberste Eintrag gilt als vollständig kopiert
	// (keine Konfliktfrage: noConflicts)
	if res.files != 11 || !reflect.DeepEqual(res.copiedNames, []string{"baum"}) {
		t.Errorf("Dateien %d, vollständig kopiert %q", res.files, res.copiedNames)
	}
}

// TestBulkMkdirEscDuringMkdir - Esc, während mkdir läuft: Der Lauf endet
// abgebrochen und ohne Hängen (alle Verzeichnisaufträge geschlossen, die
// wartenden Dateien übersprungen), unter einer Sekunde, ohne Rückfall über SFTP
// (kein weiteres Mkdir) und ohne Fehlermeldung.
func TestBulkMkdirEscDuringMkdir(t *testing.T) {
	src := newMemFS("/home/a")
	addDirBatchTree(src, "/home/a/baum", 12)
	dst := newMemFS("/srv/b")
	b := newBulkFS(dst)
	started := make(chan struct{})
	// Nie zweimal schließen: Eine Panik in einer Goroutine beendet den ganzen Testlauf
	var startedOnce sync.Once
	b.onRun = func(ctx context.Context, _ bulkCommand, _ []string) error {
		startedOnce.Do(func() { close(started) })
		<-ctx.Done()
		return context.Cause(ctx)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan copyResult, 1)
	logs := make(chan *budgetLog, 1)
	go func() {
		// Eigene Goroutine: kein t.Fatal hier (bulkCopyRunErr meldet per t.Errorf)
		res, lg, _ := bulkCopyRunErr(t, ctx, src, b, "/srv/b", false, "baum")
		logs <- lg
		done <- res
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("mkdir nicht gestartet")
	}
	begin := time.Now()
	cancel()
	select {
	case res := <-done:
		if !res.cancelled {
			t.Error("nicht als abgebrochen gemeldet")
		}
		if len(res.failures) != 0 {
			t.Errorf("Fehler nach Esc: %s", failureErrors(res.failures))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runCopy hängt nach Esc")
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Rückkehr nach Esc dauerte %v", d)
	}
	if n := int(b.mkdirCalls.Load()); n != 1 {
		t.Errorf("%d Mkdir über SFTP nach Esc, erwartet 1 (nur X)", n)
	}
	// Nach Esc weder Erfolg noch Rückfall melden: Der Abbruch kommt vor der Auswertung
	if lg := <-logs; lg.has("mkdir unvollständig") || lg.has("mkdir für") {
		t.Errorf("Protokoll meldet ein Ergebnis trotz Abbruch: %q", lg.text())
	}
}

// TestBulkMkdirMoveRemovesSourceAfterBatch - Verschieben (F6) auf einen
// gebündelten Teilbaum: Alles kommt an, die Rechte stimmen, und die Quelle ist
// danach leer (Dateien und Verzeichnisse, auch die des Bündels, werden
// aufgeräumt).
func TestBulkMkdirMoveRemovesSourceAfterBatch(t *testing.T) {
	src := newMemFS("/home/a")
	rels := addDirBatchTree(src, "/home/a/baum", 10)
	dst := newMemFS("/srv/b")
	b := newBulkFS(dst)
	res, _ := bulkCopyRun(t, context.Background(), src, b, "/srv/b", true, "baum")
	if len(res.failures) != 0 {
		t.Fatalf("Fehler: %s", failureErrors(res.failures))
	}
	if len(b.runsOf(bulkMakeDirs)) != 1 {
		t.Errorf("mkdir-Aufrufe = %d", len(b.runsOf(bulkMakeDirs)))
	}
	assertDirBatchResult(t, "Verschieben", dst, "/home/a/baum", "/srv/b/baum", rels)
	var left []string
	for _, k := range memKeys(src) {
		if strings.HasPrefix(k, "/home/a/baum") {
			left = append(left, k)
		}
	}
	if len(left) != 0 {
		sort.Strings(left)
		t.Errorf("in der Quelle geblieben: %q", left)
	}
}

// TestBulkMkdirNeverAsksSourceOrLocalPC - Massenbefehle gelten nur für das ZIEL
// auf einem Server: Eine Quelle mit Massenbefehlen wird nie gefragt (kein
// Aufruf von bulkAvailable, kein mkdir), und der Lokale PC als Ziel bietet keine
// an (kein Aufruf, echtes Anlegen auf dem Datenträger). Rechte stimmen auch dort.
func TestBulkMkdirNeverAsksSourceOrLocalPC(t *testing.T) {
	t.Run("Lokaler PC als Ziel", func(t *testing.T) {
		mem := newMemFS("/home/a")
		rels := addDirBatchTree(mem, "/home/a/baum", 10)
		srcB := newBulkFS(mem)
		local, dir := newLocalTestFS(t)
		res, _ := bulkCopyRun(t, context.Background(), srcB, local, strings.ReplaceAll(dir, "\\", "/"), false, "baum")
		if len(res.failures) != 0 {
			t.Fatalf("Fehler: %s", failureErrors(res.failures))
		}
		if srcB.availCount(bulkMakeDirs) != 0 || srcB.availCount(bulkRemoveTree) != 0 || len(srcB.runs) != 0 {
			t.Errorf("Quelle gefragt (%d/%d) oder benutzt (%d)", srcB.availCount(bulkMakeDirs), srcB.availCount(bulkRemoveTree), len(srcB.runs))
		}
		for _, rel := range rels {
			if st, err := os.Stat(dir + "/baum/" + rel); err != nil || !st.IsDir() {
				t.Errorf("%s: %v", rel, err)
			}
		}
	})
	t.Run("Quelle mit Massenbefehlen, Ziel ohne", func(t *testing.T) {
		mem := newMemFS("/home/a")
		rels := addDirBatchTree(mem, "/home/a/baum", 10)
		srcB := newBulkFS(mem)
		dst := newMemFS("/srv/b")
		res, _ := bulkCopyRun(t, context.Background(), srcB, dst, "/srv/b", false, "baum")
		if len(res.failures) != 0 {
			t.Fatalf("Fehler: %s", failureErrors(res.failures))
		}
		if srcB.availCount(bulkMakeDirs) != 0 || len(srcB.runs) != 0 {
			t.Errorf("Quelle gefragt (%d) oder benutzt (%d)", srcB.availCount(bulkMakeDirs), len(srcB.runs))
		}
		assertDirBatchResult(t, "Ziel ohne", dst, "/home/a/baum", "/srv/b/baum", rels)
	})
	t.Run("Bündel-Erkennung", func(t *testing.T) {
		if _, ok := any(&localFS{}).(bulkExecer); ok {
			t.Error("localFS ist ein bulkExecer")
		}
		if got, want := reflect.TypeOf((*bulkExecer)(nil)).Elem().NumMethod(), 2; got != want {
			t.Errorf("bulkExecer hat %d Methoden, erwartet %d", got, want)
		}
	})
}

// TestBulkMkdirInputLimit - Passen die Zielpfade nicht in bulkMaxInputBytes, wird
// nicht gebündelt: kein mkdir-Aufruf, alles kommt über SFTP vollständig an, das
// Protokoll nennt den Grund. Genau an der Grenze wird noch gebündelt.
func TestBulkMkdirInputLimit(t *testing.T) {
	bulkKeepVars(t)
	// Größe der Pfade eines Bündels mit 10 Verzeichnissen
	need := 0
	for _, rel := range dirBatchDirs[:10] {
		need += len("/srv/b/baum/"+rel) + 1
	}
	for _, c := range []struct {
		limit   int
		wantRun bool
	}{{need, true}, {need - 1, false}} {
		bulkMaxInputBytes = c.limit
		src := newMemFS("/home/a")
		rels := addDirBatchTree(src, "/home/a/baum", 10)
		dst := newMemFS("/srv/b")
		b := newBulkFS(dst)
		res, lg := bulkCopyRun(t, context.Background(), src, b, "/srv/b", false, "baum")
		if len(res.failures) != 0 {
			t.Fatalf("Grenze %d: Fehler %s", c.limit, failureErrors(res.failures))
		}
		if got := len(b.runsOf(bulkMakeDirs)) == 1; got != c.wantRun {
			t.Errorf("Grenze %d: mkdir aufgerufen = %v, erwartet %v", c.limit, got, c.wantRun)
		}
		if !c.wantRun && !lg.has("zu viele Daten") {
			t.Errorf("Grenze %d: Protokoll ohne Grund: %q", c.limit, lg.text())
		}
		assertDirBatchResult(t, "Eingabegrenze", dst, "/home/a/baum", "/srv/b/baum", rels)
	}
}
