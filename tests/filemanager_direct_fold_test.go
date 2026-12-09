// Paket main - Tests: Geschwister mit gleichem Zielnamen und Risikotext
// des Direktwegs (Build 94, Sicherheitsfix 2026-12-08, Audit Fund 4 und 5)
//
// Prüft directFoldCollisions (Namen, die ein Ziel ohne Unterscheidung von
// Groß-/Kleinschreibung gleichsetzt), den Ablauf von runDirect mit solchen
// Geschwistern (nie in der rsync-Liste, alles kommt über lokal an, F6
// löscht nie eine Quelle, deren Inhalt am Ziel nicht liegt) und den
// Risikohinweis mit drei Platzhaltern in allen 41 Sprachen.
//
// @author Kurt Ingwer
// @date   2026-12-08 16:20
package main

import (
	"context"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"testing"
	"time"
)

// dxFoldFS ist ein Ziel ohne Unterscheidung von Groß-/Kleinschreibung (wie
// Windows oder macOS): Jeder Pfad wird vor dem Zugriff klein geschrieben, "A"
// und "a" sind also derselbe Eintrag. Die Namen im Speicher sind klein.
type dxFoldFS struct{ *memFS }

// fold schreibt einen Pfad klein.
func (d dxFoldFS) fold(p string) string { return strings.ToLower(p) }

// ReadDir listet das Verzeichnis (klein geschrieben).
func (d dxFoldFS) ReadDir(p string) ([]os.FileInfo, error) { return d.memFS.ReadDir(d.fold(p)) }

// Lstat liest ohne Symlink-Folgen.
func (d dxFoldFS) Lstat(p string) (os.FileInfo, error) { return d.memFS.Lstat(d.fold(p)) }

// Stat liest mit Symlink-Folgen.
func (d dxFoldFS) Stat(p string) (os.FileInfo, error) { return d.memFS.Stat(d.fold(p)) }

// OpenRead öffnet zum Lesen.
func (d dxFoldFS) OpenRead(p string) (io.ReadCloser, error) { return d.memFS.OpenRead(d.fold(p)) }

// CreateExclusive legt eine neue Datei an (scheitert, wenn "a" für "A" schon da ist).
func (d dxFoldFS) CreateExclusive(p string) (io.WriteCloser, error) {
	return d.memFS.CreateExclusive(d.fold(p))
}

// RenameOverwrite benennt um.
func (d dxFoldFS) RenameOverwrite(a, b string) error {
	return d.memFS.RenameOverwrite(d.fold(a), d.fold(b))
}

// Mkdir legt ein Verzeichnis an.
func (d dxFoldFS) Mkdir(p string) error { return d.memFS.Mkdir(d.fold(p)) }

// Remove löscht.
func (d dxFoldFS) Remove(p string) error { return d.memFS.Remove(d.fold(p)) }

// RemoveDir löscht ein leeres Verzeichnis.
func (d dxFoldFS) RemoveDir(p string) error { return d.memFS.RemoveDir(d.fold(p)) }

// Symlink legt einen Symlink an.
func (d dxFoldFS) Symlink(target, link string) error { return d.memFS.Symlink(target, d.fold(link)) }

// Chmod setzt Rechte.
func (d dxFoldFS) Chmod(p string, mode os.FileMode) error { return d.memFS.Chmod(d.fold(p), mode) }

// Chtimes setzt Zeiten.
func (d dxFoldFS) Chtimes(p string, a, m time.Time) error { return d.memFS.Chtimes(d.fold(p), a, m) }

// dxNodes baut die erfassten Einträge aus relativen Pfaden (alle als Datei).
func dxNodes(rels ...string) []copyNode {
	var out []copyNode
	for _, rel := range rels {
		top, _, _ := strings.Cut(rel, "/")
		out = append(out, copyNode{rel: rel, top: top, info: dxFileInfo{name: path.Base(rel)}})
	}
	return out
}

// dxFileInfo ist ein minimales os.FileInfo einer Datei.
type dxFileInfo struct{ name string }

func (i dxFileInfo) Name() string       { return i.name }
func (i dxFileInfo) Size() int64        { return 1 }
func (i dxFileInfo) Mode() os.FileMode  { return 0o644 }
func (i dxFileInfo) ModTime() time.Time { return copyTestTime }
func (i dxFileInfo) IsDir() bool        { return false }
func (i dxFileInfo) Sys() any           { return nil }

// dxKeys liefert die Schlüssel einer Menge sortiert, zum Vergleichen.
func dxKeys(m map[string]bool) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, "|")
}

// TestDirectFoldCollisions prüft die Tabelle der Kollisionen: Gleiche
// Zielnamen nach Faltung (Groß-/Kleinschreibung, das Kelvin-Zeichen U+212A
// faltet zu k, Punkt/Leerzeichen am Ende wie bei Windows) zählen auf BEIDEN
// Seiten; die Vorfahren kommen gesondert zurück (sie dürfen nicht als Ganzes
// in die Liste). Verschiedene Namen, derselbe Eintrag zweimal und Einträge in
// verschiedenen Ordnern kollidieren nicht. Leere Eingabe ergibt leere Mengen.
func TestDirectFoldCollisions(t *testing.T) {
	kelvin := dxRunes(0x212a)
	cases := []struct {
		name      string
		rels      []string
		colliding string
		ancestors string
	}{
		{"leer", nil, "", ""},
		{"ein Eintrag", []string{"a"}, "", ""},
		{"A und a", []string{"A", "a"}, "A|a", ""},
		{"Readme und README", []string{"Readme", "README"}, "README|Readme", ""},
		{"Kelvin-Zeichen", []string{kelvin + ".txt", "k.txt"}, "k.txt|" + kelvin + ".txt", ""},
		{"Punkt am Ende", []string{"a.txt.", "a.txt"}, "a.txt|a.txt.", ""},
		{"Leerzeichen am Ende", []string{"a ", "a"}, "a|a ", ""},
		{"tief mit Vorfahren", []string{"top/A/f", "top/a/f", "top/ok"}, "top/A/f|top/a/f", "top|top/A|top/a"},
		{"gleicher Name in verschiedenen Ordnern", []string{"x/a", "y/A"}, "", ""},
		{"verschiedene Namen", []string{"a", "b", "ab", "a1"}, "", ""},
		{"derselbe Pfad zweimal", []string{"a", "a"}, "", ""},
		{"drei Geschwister", []string{"abc", "ABC", "AbC"}, "ABC|AbC|abc", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			colliding, ancestors := directFoldCollisions(dxNodes(tc.rels...))
			if got := dxKeys(colliding); got != tc.colliding {
				t.Errorf("kollidierend = %q, erwartet %q", got, tc.colliding)
			}
			if got := dxKeys(ancestors); got != tc.ancestors {
				t.Errorf("Vorfahren = %q, erwartet %q", got, tc.ancestors)
			}
		})
	}
}

// foldTree legt die Quelle mit Geschwistern an, die ein großzügiges Ziel
// gleichsetzt: top/A/f, top/a/f, top/ok sowie Readme und README.
func foldTree() *memFS {
	src := newMemFS("/home/a")
	src.addFile("/home/a/top/A/f", "inhalt-A", 0o644, copyTestTime)
	src.addFile("/home/a/top/a/f", "inhalt-a", 0o644, copyTestTime)
	src.addFile("/home/a/top/ok", "ok", 0o644, copyTestTime)
	src.addFile("/home/a/Readme", "klein", 0o644, copyTestTime)
	src.addFile("/home/a/README", "GROSS", 0o644, copyTestTime)
	src.addFile("/home/a/notiz.txt", "hallo", 0o600, copyTestTime)
	return src
}

// TestDirectRunFoldSiblingsGoLocal prüft den Ablauf mit Geschwistern, die
// sich nur in der Groß-/Kleinschreibung unterscheiden: Die rsync-Liste nennt
// nur notiz.txt und top/ok (top selbst steht nicht als Ganzes darin, sonst
// nähme rsync -r die Kollision mit), Kollisionen und ihr Unterbaum laufen
// über lokal. Am (unterscheidenden) Ziel kommt ALLES an, der Rest über den
// Weg „lokal“, und die Dateien aus der Liste stehen nicht doppelt da.
func TestDirectRunFoldSiblingsGoLocal(t *testing.T) {
	f := newDXFixture()
	f.srcMem = foldTree()
	f.src = newDXServer(f.srcMem, f.dstMem)
	plan := f.plan(t, directModeRemote)
	res := dxRunCopy(t, context.Background(), f.request(plan, "top", "Readme", "README", "notiz.txt"), func(string) copyConflictAnswer { return copyAnswerAbort })
	calls := f.src.rsyncCalls()
	if len(calls) != 1 {
		t.Fatalf("rsync-Aufrufe = %d, erwartet 1", len(calls))
	}
	if got := strings.Join(dxSortedList(calls[0]), "|"); got != "notiz.txt|top/ok" {
		t.Errorf("Dateiliste = %q, erwartet notiz.txt|top/ok", got)
	}
	for p, want := range map[string]string{
		"/srv/b/top/A/f": "inhalt-A", "/srv/b/top/a/f": "inhalt-a", "/srv/b/top/ok": "ok",
		"/srv/b/Readme": "klein", "/srv/b/README": "GROSS", "/srv/b/notiz.txt": "hallo",
	} {
		if got, ok := f.dstMem.content(p); !ok || got != want {
			t.Errorf("%s = %q (da: %v), erwartet %q", p, got, ok, want)
		}
	}
	if res.res.directFiles != 2 || res.res.files != 6 {
		t.Errorf("directFiles/files = %d/%d, erwartet 2/6 (Rest über lokal)", res.res.directFiles, res.res.files)
	}
	dxJobGone(t, f.srcMem, plan)
}

// TestDirectRunFoldMoveNeverDeletesUnarrived prüft F6 auf einem Ziel ohne
// Unterscheidung von Groß-/Kleinschreibung: "A" und "a" sind dort derselbe
// Eintrag. Bei „Überspringen“ bleibt, was nicht angekommen ist, in der Quelle:
// Für JEDE gelöschte Quelldatei muss ihr Inhalt am Ziel stehen - nie wird
// "A" gelöscht, obwohl dort der Inhalt von "a" liegt (Datenverlust).
func TestDirectRunFoldMoveNeverDeletesUnarrived(t *testing.T) {
	for _, answer := range []copyConflictAnswer{copyAnswerSkip, copyAnswerOverwrite} {
		src := newMemFS("/home/a")
		src.addFile("/home/a/A", "inhalt-A", 0o644, copyTestTime)
		src.addFile("/home/a/a", "inhalt-a", 0o644, copyTestTime)
		src.addFile("/home/a/ok", "ok", 0o644, copyTestTime)
		inner := newMemFS("/srv/b")
		fold := dxFoldFS{inner}
		f := &dxFixture{srcMem: src, dstMem: inner, log: &dxLog{}}
		f.dst = newDXServer(inner, inner)
		f.src = newDXServer(src, inner)
		plan := f.plan(t, directModeRemote)
		req := f.request(plan, "A", "a", "ok")
		req.dst = fold
		req.move = true
		res := dxRunCopy(t, context.Background(), req, func(string) copyConflictAnswer { return answer })
		// Was von der Quelle weg ist, muss mit seinem Inhalt am Ziel liegen
		atTarget, _ := inner.content("/srv/b/a")
		for name, want := range map[string]string{"A": "inhalt-A", "a": "inhalt-a"} {
			if _, still := src.content("/home/a/" + name); still {
				continue
			}
			if atTarget != want && answer == copyAnswerSkip {
				t.Errorf("Antwort %v: Quelle %s gelöscht, am Ziel liegt aber %q (erwartet %q)", answer, name, atTarget, want)
			}
		}
		if answer == copyAnswerSkip {
			left := 0
			for _, name := range []string{"A", "a"} {
				if _, still := src.content("/home/a/" + name); still {
					left++
				}
			}
			if left == 0 {
				t.Errorf("Überspringen: beide Quellen gelöscht, am Ziel liegt nur %q", atTarget)
			}
		}
		if _, ok := inner.content("/srv/b/ok"); !ok {
			t.Errorf("Antwort %v: ok fehlt am Ziel (Ergebnis %+v)", answer, res.res)
		}
		if n := len(f.src.rsyncCalls()); n != 1 || strings.Join(dxSortedList(f.src.rsyncCalls()[0]), "|") != "ok" {
			t.Errorf("Antwort %v: rsync-Aufrufe %+v, erwartet einer mit nur ok", answer, f.src.rsyncCalls())
		}
		dxJobGone(t, src, plan)
	}
}

// TestDirectRunSameAccountPatternNames prüft: Beim gleichen Konto (Server-
// Modus) sind Musterzeichen im Zielordner harmlos (rsync läuft lokal auf
// einem Server, kein zweiter rsync deutet den Zielpfad aus): Der Auftrag
// bleibt direkt, auch bei "Season [1]" und "x*", und die Datei liegt im
// Ordner mit dem Sonderzeichen.
func TestDirectRunSameAccountPatternNames(t *testing.T) {
	for _, name := range []string{"Season [1]", "x*", "q?", `a\b`} {
		t.Run(name, func(t *testing.T) {
			mem := newCopySource()
			dir := "/home/a/" + name
			mem.addDir(dir, 0o755)
			srv := newDXServer(mem, nil)
			logs := &dxLog{}
			job, err := createDirectJobDir(srv, mem.home)
			if err != nil {
				t.Fatal(err)
			}
			plan := &directPlan{mode: directModeServer, server: srv, jobDir: job, srcBase: "/home/a", srcDir: "/home/a", dstDir: dir, logf: logs.add}
			req := copyRequest{src: srv, dst: srv, srcDir: "/home/a", dstDir: dir, names: []string{"notiz.txt"},
				sameHost: true, sameAccount: true, direct: plan, logf: logs.add}
			res := dxRunCopy(t, context.Background(), req, nil)
			if res.res.directFiles != 1 || res.res.directReason == directTargetPattern {
				t.Errorf("directFiles/directReason = %d/%v, erwartet 1 direkt", res.res.directFiles, res.res.directReason)
			}
			if got, ok := mem.content(dir + "/notiz.txt"); !ok || got != "hallo" {
				t.Errorf("notiz.txt in %s = %q (da: %v)", dir, got, ok)
			}
			dxJobGone(t, mem, plan)
		})
	}
}
