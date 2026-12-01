// Paket main - Tests: Dateioperationen nutzen immer den echten Namen (Build 92)
//
// Die zellgenaue Anzeige (displaySafeText) ersetzt Zeichen nur auf dem
// Bildschirm. Diese Tests stellen sicher, dass Kopieren, Verschieben und
// Löschen weiter mit dem Originalnamen arbeiten: Der Zielname ist
// bytegleich, es entsteht nie eine Datei mit "?" im Namen, und die Datei
// verschwindet beim Löschen wirklich. Geprüft wird mit memFS und mit dem
// Lokalen PC (localFS auf t.TempDir) in allen vier Richtungen.
//
// Die Namen stehen nur als \u-Escape im Quelltext.
//
// @author Kurt Ingwer
// @date   2026-11-30 13:35
package main

import (
	"context"
	"io"
	"sort"
	"testing"
	"time"
)

// opsNames sind echte Dateinamen, die die Anzeige verändert.
var opsNames = []struct{ key, name string }{
	{"familie", "fam\U0001F468\u200d\U0001F469\u200d\U0001F467.txt"},
	{"herz", "herz\u2764\ufe0f.txt"},
	{"hautfarbe", "daumen\U0001F44D\U0001F3FD.txt"},
	{"flagge", "flagge\U0001F1E9\U0001F1EA.txt"},
	{"devanagari", "hindi\u0915\u093f.txt"},
	{"kana", "kana\uff76\uff9e.txt"},
	{"zeilentrenner", "zeile\u2028trenner.txt"},
	{"hangul-jamo", "hangul\u1100\u1161\u11a8.txt"},
	{"thai-sara-am", "thai\u0e01\u0e33.txt"},
	{"zerlegtes-e", "cafe\u0301.txt"},
}

// nameStore ist ein Dateisystem mit einem Arbeitsverzeichnis.
type nameStore struct {
	fs  remoteFS
	dir string
}

// newMemStore liefert ein memFS mit dem Verzeichnis dir.
func newMemStore(dir string) nameStore {
	return nameStore{fs: newMemFS(dir), dir: dir}
}

// newLocalStore liefert den Lokalen PC mit einem leeren Temp-Verzeichnis.
func newLocalStore(t *testing.T) nameStore {
	t.Helper()
	fsys, _ := newLocalTestFS(t)
	home, _ := fsys.Getwd()
	return nameStore{fs: fsys, dir: home}
}

// put legt eine Datei an.
func (s nameStore) put(t *testing.T, name, content string) {
	t.Helper()
	w, err := s.fs.CreateExclusive(s.dir + "/" + name)
	if err != nil {
		t.Fatalf("Anlegen von %+q: %v", name, err)
	}
	if _, err := io.WriteString(w, content); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// list liefert die Namen im Verzeichnis (sortiert, unverändert).
func (s nameStore) list(t *testing.T) []string {
	t.Helper()
	infos, err := s.fs.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, i := range infos {
		names = append(names, i.Name())
	}
	sort.Strings(names)
	return names
}

// read liefert den Inhalt einer Datei.
func (s nameStore) read(t *testing.T, name string) string {
	t.Helper()
	r, err := s.fs.OpenRead(s.dir + "/" + name)
	if err != nil {
		t.Fatalf("Lesen von %+q: %v", name, err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// opsBackends sind die Richtungen: Quelle und Ziel.
var opsBackends = []struct {
	name     string
	src, dst func(t *testing.T) nameStore
}{
	{"memFS nach memFS",
		func(t *testing.T) nameStore { return newMemStore("/home/a") },
		func(t *testing.T) nameStore { return newMemStore("/srv/b") }},
	{"Lokaler PC nach Lokaler PC",
		func(t *testing.T) nameStore { return newLocalStore(t) },
		func(t *testing.T) nameStore { return newLocalStore(t) }},
	{"memFS nach Lokaler PC (Herunterladen)",
		func(t *testing.T) nameStore { return newMemStore("/home/a") },
		func(t *testing.T) nameStore { return newLocalStore(t) }},
	{"Lokaler PC nach memFS (Hochladen)",
		func(t *testing.T) nameStore { return newLocalStore(t) },
		func(t *testing.T) nameStore { return newMemStore("/srv/b") }},
}

// assertSameNames meldet, wenn die Liste nicht genau die erwarteten
// (bytegleichen) Namen enthält.
func assertSameNames(t *testing.T, where string, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if len(got) != len(want) {
		t.Errorf("%s: %+q, erwartet %+q", where, got, want)
		return
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("%s: %+q, erwartet %+q", where, got, want)
			return
		}
	}
}

// TestDisplayRealNamesCopyUnchanged kopiert Dateien mit anzeigeempfindlichen
// Namen: Das Ziel trägt exakt denselben Namen (nie ein "?"), der Inhalt
// stimmt, die Quelle bleibt, und das Ergebnis meldet den echten Namen.
func TestDisplayRealNamesCopyUnchanged(t *testing.T) {
	for _, b := range opsBackends {
		for _, n := range opsNames {
			t.Run(b.name+"/"+n.key, func(t *testing.T) {
				src, dst := b.src(t), b.dst(t)
				src.put(t, n.name, "inhalt-"+n.key)
				result, _ := runCopySync(t, context.Background(), copyRequest{
					src: src.fs, dst: dst.fs, srcDir: src.dir, dstDir: dst.dir, names: []string{n.name},
				}, noConflicts(t))
				if len(result.failures) != 0 {
					t.Fatalf("Fehler: %s", failureErrors(result.failures))
				}
				assertSameNames(t, "Ziel", dst.list(t), n.name)
				assertSameNames(t, "Quelle", src.list(t), n.name)
				if got := dst.read(t, n.name); got != "inhalt-"+n.key {
					t.Errorf("Inhalt am Ziel %q", got)
				}
				if len(result.copiedNames) != 1 || result.copiedNames[0] != n.name {
					t.Errorf("copiedNames = %+q, erwartet den echten Namen %+q", result.copiedNames, n.name)
				}
			})
		}
	}
}

// TestDisplayRealNamesMoveUnchanged verschiebt dieselben Dateien: Die Quelle
// ist danach leer, das Ziel hat den bytegleichen Namen. Zusätzlich auf dem
// Lokalen PC über Umbenennen (sameAccount), das keine Daten kopiert.
func TestDisplayRealNamesMoveUnchanged(t *testing.T) {
	for _, b := range opsBackends {
		for _, n := range opsNames {
			t.Run(b.name+"/"+n.key, func(t *testing.T) {
				src, dst := b.src(t), b.dst(t)
				src.put(t, n.name, "inhalt-"+n.key)
				result, _ := runCopySync(t, context.Background(), copyRequest{
					src: src.fs, dst: dst.fs, srcDir: src.dir, dstDir: dst.dir, names: []string{n.name}, move: true,
				}, noConflicts(t))
				if len(result.failures) != 0 {
					t.Fatalf("Fehler: %s", failureErrors(result.failures))
				}
				assertSameNames(t, "Ziel", dst.list(t), n.name)
				assertSameNames(t, "Quelle", src.list(t))
				if got := dst.read(t, n.name); got != "inhalt-"+n.key {
					t.Errorf("Inhalt am Ziel %q", got)
				}
				if len(result.copiedNames) != 1 || result.copiedNames[0] != n.name {
					t.Errorf("copiedNames = %+q, erwartet den echten Namen %+q", result.copiedNames, n.name)
				}
			})
		}
	}
	for _, n := range opsNames {
		t.Run("Umbenennen auf demselben Konto/"+n.key, func(t *testing.T) {
			src := newLocalStore(t)
			dst := nameStore{fs: src.fs, dir: src.dir + "/ziel"}
			if err := dst.fs.Mkdir(dst.dir); err != nil {
				t.Fatal(err)
			}
			src.put(t, n.name, "inhalt-"+n.key)
			result, _ := runCopySync(t, context.Background(), copyRequest{
				src: src.fs, dst: dst.fs, srcDir: src.dir, dstDir: dst.dir, names: []string{n.name},
				move: true, sameHost: true, sameAccount: true,
			}, noConflicts(t))
			if len(result.failures) != 0 {
				t.Fatalf("Fehler: %s", failureErrors(result.failures))
			}
			assertSameNames(t, "Ziel", dst.list(t), n.name)
			if got := dst.read(t, n.name); got != "inhalt-"+n.key {
				t.Errorf("Inhalt am Ziel %q", got)
			}
		})
	}
}

// TestDisplayRealNamesDeleteUnchanged löscht Dateien mit anzeigeempfindlichen
// Namen: Gelöscht wird die echte Datei (mit dem Originalnamen), nicht ein
// Pfad mit "?"; eine zweite Datei mit dem bereinigten Namen bleibt stehen.
func TestDisplayRealNamesDeleteUnchanged(t *testing.T) {
	for _, kind := range []struct {
		name string
		make func(t *testing.T) nameStore
	}{
		{"memFS", func(t *testing.T) nameStore { return newMemStore("/home/a") }},
		{"Lokaler PC", newLocalStore},
	} {
		for _, n := range opsNames {
			t.Run(kind.name+"/"+n.key, func(t *testing.T) {
				s := kind.make(t)
				s.put(t, n.name, "x")
				keep := sanitizeFileName(n.name)
				if keep != n.name {
					// Die Datei, die so heißt, wie der Name angezeigt wird, darf
					// nicht mitgelöscht werden
					s.put(t, keep, "bleibt")
				}
				events := make(chan deleteEvent, 16)
				go runDelete(context.Background(), deleteRequest{fs: s.fs, dir: s.dir, names: []string{n.name}}, events)
				var result *deleteResult
				timeout := time.After(10 * time.Second)
				for result == nil {
					select {
					case ev := <-events:
						result = ev.result
					case <-timeout:
						t.Fatal("runDelete hängt")
					}
				}
				if len(result.failures) != 0 {
					t.Fatalf("Fehler: %s", failureErrors(result.failures))
				}
				if keep != n.name {
					assertSameNames(t, "Verzeichnis nach dem Löschen", s.list(t), keep)
				} else {
					assertSameNames(t, "Verzeichnis nach dem Löschen", s.list(t))
				}
			})
		}
	}
}
