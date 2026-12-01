// Paket main - Tests: F8 löscht per rm auf dem Server (Build 92)
//
// bulkFS ist ein Dateisystem im Speicher (memFS, auch mit swapFS oder
// noRealPathFS darunter), das wie sftpFS Massenbefehle anbietet (bulkExecer).
// Sein rm löscht auf Wunsch wirklich (wie rm -rf, Symlinks nie verfolgt), sein
// mkdir legt wirklich an (-m 0700, ohne -p); beides lässt sich pro Test durch
// ein eigenes Verhalten ersetzen (Fehler, Hängen, Lügen, Abbruch). So prüfen
// die Tests, was runDelete vor dem Befehl prüft (nur sichere, echte Einträge,
// unveränderte Kette), was es danach glaubt (nichts: Lstat entscheidet) und
// was bei Fehlern und Esc geschieht. Der echte Weg über SSH steht in
// filemanager_exec_sftpfs_test.go.
//
// Seit Build 92 läuft vor jedem echten rm ein Vorab-Lauf (rm nur mit einer
// Prüfdatei), und die Prüfdatei ist der letzte Pfad jedes rm-Aufrufs: Die Fakes
// emulieren das (emulate löscht die Prüfdatei wie jeden Pfad), und rmRuns trennt
// Vorab-Läufe von echten Läufen. smartBulkFS bietet wie sftpFS die Sperre eines
// Befehls und die Merkung des Vorab-Laufs an, bulkFS nicht. Hooks (createErr,
// chmodErr, onLstat, lstatMap, onCreate) lassen Prüfdatei, Besitzer und Rechte
// gezielt abweichen. Die Tests zu Prüfdatei und Vorab-Lauf stehen in
// filemanager_bulk_probe_test.go.
//
// @author Kurt Ingwer
// @date   2026-11-30 13:03
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// bulkRunRecord ist ein Aufruf von runBulk.
type bulkRunRecord struct {
	cmd   bulkCommand
	paths []string
}

// bulkFS bietet Massenbefehle über einem beliebigen Dateisystem im Speicher an.
type bulkFS struct {
	remoteFS
	mem *memFS
	mu  sync.Mutex
	// Freigegebene Befehle (nil = beide frei)
	avail      map[bulkCommand]bool
	availCalls map[bulkCommand]int
	// Aufrufe von runBulk
	runs []bulkRunRecord
	// Ersetzt das Verhalten von runBulk (nil = echt, siehe emulate)
	onRun func(ctx context.Context, cmd bulkCommand, paths []string) error
	// Wird in bulkAvailable aufgerufen (z. B. um das Fensterverzeichnis auszutauschen)
	onAvailable func()
	// Hinweis, den bulkAvailable beim ersten Aufruf liefert (fürs Log)
	note string
	// RealPath liefert für diese Pfade etwas anderes (Server meldet Abweichung)
	realOverride map[string]string
	// Wird nach jedem RealPath mit dem gefragten Pfad aufgerufen
	onRealPath func(p string)
	// Zähler: Mkdir über SFTP, Lstat nach dem Ende von rm
	mkdirCalls atomic.Int32
	afterRun   atomic.Bool
	lstatAfter atomic.Int32
	noteGiven  bool
	// Alle Lstat-Pfade, die Pfade der Lstat nach afterRun und alle
	// Remove-Aufrufe (unter mu)
	lstats          []string
	lstatAfterPaths []string
	removes         []string
	// Alle Chmod-Aufrufe (unter mu) und alle erfolgreich angelegten Dateien
	chmods  []bulkChmodRecord
	creates []string
	// Hooks (vor dem Lauf setzen, danach nur lesen):
	// createErr/chmodErr lassen CreateExclusive bzw. Chmod für einen Pfad
	// scheitern; onCreate läuft nach einem erfolgreichen CreateExclusive;
	// onLstat läuft vor jedem Lstat; lstatMap ändert das Ergebnis eines Lstat
	// (Besitzer, Rechte, Art, Fehler)
	createErr func(p string) error
	chmodErr  func(p string) error
	onCreate  func(p string)
	onLstat   func(p string)
	lstatMap  func(p string, info os.FileInfo, err error) (os.FileInfo, error)
}

// bulkChmodRecord ist ein Chmod-Aufruf auf dem Fake.
type bulkChmodRecord struct {
	path string
	mode os.FileMode
}

// wrapBulkFS legt Massenbefehle über ein Dateisystem, dessen Knoten in mem liegen.
func wrapBulkFS(base remoteFS, mem *memFS) *bulkFS {
	return &bulkFS{remoteFS: base, mem: mem, availCalls: map[bulkCommand]int{}}
}

// newBulkFS legt Massenbefehle über ein einfaches memFS.
func newBulkFS(mem *memFS) *bulkFS { return wrapBulkFS(mem, mem) }

func (b *bulkFS) bulkAvailable(ctx context.Context, cmd bulkCommand) (bool, string, error) {
	b.mu.Lock()
	b.availCalls[cmd]++
	hook := b.onAvailable
	note := ""
	if !b.noteGiven {
		b.noteGiven, note = true, b.note
	}
	ok := b.avail == nil || b.avail[cmd]
	b.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err := ctx.Err(); err != nil {
		return false, "", context.Cause(ctx)
	}
	return ok, note, nil
}

func (b *bulkFS) runBulk(ctx context.Context, cmd bulkCommand, paths []string) error {
	b.mu.Lock()
	b.runs = append(b.runs, bulkRunRecord{cmd: cmd, paths: append([]string(nil), paths...)})
	run := b.onRun
	b.mu.Unlock()
	if run != nil {
		return run(ctx, cmd, paths)
	}
	return b.emulate(cmd, paths)
}

// emulate führt rm -rf bzw. mkdir -m 0700 (ohne -p) im Speicher aus: rm löscht
// Pfad und alles darunter, folgt aber keinem Symlink; mkdir scheitert an
// fehlendem Elternverzeichnis und vorhandenem Ziel, macht aber mit dem Rest weiter
// (wie xargs) und meldet am Ende einen Fehler.
func (b *bulkFS) emulate(cmd bulkCommand, paths []string) error {
	m := b.mem
	m.mu.Lock()
	defer m.mu.Unlock()
	failed := false
	switch cmd {
	case bulkRemoveTree:
		for _, p := range paths {
			for name := range m.nodes {
				if name == p || strings.HasPrefix(name, p+"/") {
					delete(m.nodes, name)
				}
			}
		}
	case bulkMakeDirs:
		for _, p := range paths {
			parent := m.nodes[path.Dir(p)]
			_, exists := m.nodes[p]
			if parent == nil || !parent.mode.IsDir() || exists {
				failed = true
				continue
			}
			m.nodes[p] = &memNode{mode: fs.ModeDir | 0o700, modTime: time.Unix(1_000_000, 0)}
		}
	}
	if failed {
		return errors.New("exit status 123")
	}
	return nil
}

func (b *bulkFS) Lstat(p string) (os.FileInfo, error) {
	b.mu.Lock()
	b.lstats = append(b.lstats, p)
	if b.afterRun.Load() {
		b.lstatAfter.Add(1)
		b.lstatAfterPaths = append(b.lstatAfterPaths, p)
	}
	b.mu.Unlock()
	if b.onLstat != nil {
		b.onLstat(p)
	}
	info, err := b.remoteFS.Lstat(p)
	if b.lstatMap != nil {
		info, err = b.lstatMap(p, info, err)
	}
	return info, err
}

// CreateExclusive legt die Datei an (oder scheitert nach createErr) und merkt sie.
func (b *bulkFS) CreateExclusive(p string) (io.WriteCloser, error) {
	if b.createErr != nil {
		if err := b.createErr(p); err != nil {
			return nil, err
		}
	}
	w, err := b.remoteFS.CreateExclusive(p)
	if err == nil {
		b.mu.Lock()
		b.creates = append(b.creates, p)
		b.mu.Unlock()
		if b.onCreate != nil {
			b.onCreate(p)
		}
	}
	return w, err
}

// Chmod merkt den Aufruf und scheitert nach chmodErr.
func (b *bulkFS) Chmod(p string, mode os.FileMode) error {
	b.mu.Lock()
	b.chmods = append(b.chmods, bulkChmodRecord{path: p, mode: mode})
	b.mu.Unlock()
	if b.chmodErr != nil {
		if err := b.chmodErr(p); err != nil {
			return err
		}
	}
	return b.remoteFS.Chmod(p, mode)
}

// Remove merkt den Pfad und löscht über das Dateisystem darunter.
func (b *bulkFS) Remove(p string) error {
	b.mu.Lock()
	b.removes = append(b.removes, p)
	b.mu.Unlock()
	return b.remoteFS.Remove(p)
}

// lstatCount liefert, wie oft der Pfad per Lstat gefragt wurde.
func (b *bulkFS) lstatCount(p string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, q := range b.lstats {
		if q == p {
			n++
		}
	}
	return n
}

// removedPaths liefert die Pfade aller Remove-Aufrufe.
func (b *bulkFS) removedPaths() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.removes...)
}

// smartBulkFS ist ein bulkFS, das zusätzlich wie sftpFS einen Befehl sperren
// (bulkDisabler) und den bestandenen Vorab-Lauf merken kann (bulkTreeVerifier).
// Ein einfaches bulkFS bietet beides nicht an: Dann sperrt nichts, und jedes
// rm bekommt seinen Vorab-Lauf.
type smartBulkFS struct {
	*bulkFS
	disabled map[bulkCommand]bool
	sameTree atomic.Bool
}

// wrapSmartBulkFS legt Sperre und Vorab-Merkung über ein Dateisystem im Speicher.
func wrapSmartBulkFS(base remoteFS, mem *memFS) *smartBulkFS {
	return &smartBulkFS{bulkFS: wrapBulkFS(base, mem), disabled: map[bulkCommand]bool{}}
}

// newSmartBulkFS legt Sperre und Vorab-Merkung über ein einfaches memFS.
func newSmartBulkFS(mem *memFS) *smartBulkFS { return wrapSmartBulkFS(mem, mem) }

func (s *smartBulkFS) bulkAvailable(ctx context.Context, cmd bulkCommand) (bool, string, error) {
	if s.isDisabled(cmd) {
		return false, "", nil
	}
	return s.bulkFS.bulkAvailable(ctx, cmd)
}

func (s *smartBulkFS) disableBulk(cmd bulkCommand) {
	s.mu.Lock()
	s.disabled[cmd] = true
	s.mu.Unlock()
}

// isDisabled meldet, ob der Befehl gesperrt wurde.
func (s *smartBulkFS) isDisabled(cmd bulkCommand) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disabled[cmd]
}

func (s *smartBulkFS) bulkSameTree() bool { return s.sameTree.Load() }

func (s *smartBulkFS) markBulkSameTree() { s.sameTree.Store(true) }

// uidInfo ergänzt Lstat-Angaben um den Besitzer, wie sie pkg/sftp liefert
// (*sftp.FileStat in Sys()).
type uidInfo struct {
	os.FileInfo
	uid uint32
}

func (u uidInfo) Sys() any { return &sftp.FileStat{UID: u.uid} }

// modeInfo liefert andere Rechte bzw. eine andere Art als der Eintrag selbst.
type modeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (m modeInfo) Mode() os.FileMode { return m.mode }
func (m modeInfo) IsDir() bool       { return m.mode.IsDir() }

// withOwners liefert eine lstatMap, die jedem vorhandenen Eintrag den Besitzer
// aus owner(p) gibt (false = keine UID, Sys() bleibt leer).
func withOwners(owner func(p string) (uint32, bool)) func(string, os.FileInfo, error) (os.FileInfo, error) {
	return func(p string, info os.FileInfo, err error) (os.FileInfo, error) {
		if err != nil || info == nil {
			return info, err
		}
		if uid, ok := owner(p); ok {
			return uidInfo{FileInfo: info, uid: uid}, nil
		}
		return info, nil
	}
}

// bulkProbeNameRe passt auf den Namen einer Prüfdatei (.ssh-easy-probe-<16 hex>.tmp).
var bulkProbeNameRe = regexp.MustCompile(`^\.ssh-easy-probe-[0-9a-f]{16}\.tmp$`)

// isBulkProbePath meldet, ob p die Prüfdatei in einem absoluten Verzeichnis ist.
func isBulkProbePath(p string) bool {
	return path.IsAbs(p) && bulkProbeNameRe.MatchString(path.Base(p))
}

// splitProbe trennt den letzten Pfad (die Prüfdatei) von den Einträgen eines
// rm-Aufrufs. ok = false: der letzte Pfad ist keine Prüfdatei.
func splitProbe(paths []string) (list []string, probe string, ok bool) {
	if len(paths) == 0 {
		return nil, "", false
	}
	last := paths[len(paths)-1]
	return paths[:len(paths)-1], last, isBulkProbePath(last)
}

// bulkRmRuns sind die rm-Aufrufe eines Fakes, nach Art getrennt.
type bulkRmRuns struct {
	// Vorab-Läufe: nur die Prüfdatei
	pre []string
	// Echte Läufe ohne die Prüfdatei (letzter Pfad)
	real [][]string
	// Prüfdatei je Lauf, in der Reihenfolge der Läufe (Vorab- und echte Läufe)
	probes []string
}

// rmRuns trennt die rm-Aufrufe in Vorab-Läufe und echte Läufe und prüft bei
// JEDEM Aufruf: Der letzte Pfad ist eine Prüfdatei in dir (dem kanonischen
// Fensterverzeichnis), und jede Prüfdatei kommt nur einmal vor.
func (b *bulkFS) rmRuns(t *testing.T, dir string) bulkRmRuns {
	t.Helper()
	var out bulkRmRuns
	seen := map[string]bool{}
	for _, paths := range b.runsOf(bulkRemoveTree) {
		list, probe, ok := splitProbe(paths)
		if !ok || path.Dir(probe) != dir {
			t.Errorf("rm-Aufruf %q: letzter Pfad ist keine Prüfdatei in %s", paths, dir)
			continue
		}
		if seen[probe] {
			t.Errorf("Prüfdatei %s in zwei rm-Aufrufen", probe)
		}
		seen[probe] = true
		out.probes = append(out.probes, probe)
		if len(list) == 0 {
			out.pre = append(out.pre, probe)
		} else {
			out.real = append(out.real, list)
		}
	}
	return out
}

// assertNoProbeLeft prüft, dass keine Prüfdatei im Speicher geblieben ist.
func assertNoProbeLeft(t *testing.T, mem *memFS) {
	t.Helper()
	for _, k := range memKeys(mem) {
		if strings.Contains(k, copyProbePrefix) {
			t.Errorf("Prüfdatei geblieben: %s", k)
		}
	}
}

// waitProbeCleanup wartet, bis keine Goroutine mehr eine Prüfdatei entfernt
// (removeBulkProbe läuft nach Esc im Hintergrund).
func waitProbeCleanup(t *testing.T) {
	t.Helper()
	marks := []string{"removeBulkProbe", "bulkDelete.gowrap", "verifyBulkTree.gowrap"}
	if !sftpWaitUntil(5*time.Second, func() bool { return budgetBackgroundCount(marks...) == 0 }) {
		t.Errorf("removeBulkProbe läuft nach 5 s noch (%d Goroutine(n))", budgetBackgroundCount(marks...))
	}
}

func (b *bulkFS) Mkdir(p string) error {
	b.mkdirCalls.Add(1)
	return b.remoteFS.Mkdir(p)
}

func (b *bulkFS) RealPath(p string) (string, error) {
	real, err := b.remoteFS.RealPath(p)
	if err != nil {
		return real, err
	}
	b.mu.Lock()
	if other, ok := b.realOverride[p]; ok {
		real = other
	}
	hook := b.onRealPath
	b.mu.Unlock()
	if hook != nil {
		hook(p)
	}
	return real, nil
}

// runsOf liefert die Pfadlisten aller Aufrufe von runBulk mit dem Befehl.
func (b *bulkFS) runsOf(cmd bulkCommand) [][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out [][]string
	for _, r := range b.runs {
		if r.cmd == cmd {
			out = append(out, r.paths)
		}
	}
	return out
}

// availCount liefert, wie oft bulkAvailable für den Befehl gefragt wurde.
func (b *bulkFS) availCount(cmd bulkCommand) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.availCalls[cmd]
}

// bulkDeleteRun führt runDelete in /home/a aus und liefert das Ergebnis samt Protokoll.
func bulkDeleteRun(t *testing.T, ctx context.Context, fsys remoteFS, names ...string) (deleteResult, *budgetLog) {
	t.Helper()
	return bulkDeleteRunIn(t, ctx, fsys, "/home/a", names...)
}

// bulkDeleteRunIn führt runDelete im Verzeichnis dir aus und liefert das
// Ergebnis samt Protokoll. Nur aus der Test-Goroutine aufrufen (hängt der Lauf,
// bricht der Test mit t.FailNow ab); aus anderen Goroutinen bulkDeleteRunInErr.
func bulkDeleteRunIn(t *testing.T, ctx context.Context, fsys remoteFS, dir string, names ...string) (deleteResult, *budgetLog) {
	t.Helper()
	res, lg, ok := bulkDeleteRunInErr(t, ctx, fsys, dir, names...)
	if !ok {
		t.FailNow()
	}
	return res, lg
}

// bulkDeleteRunInErr wie bulkDeleteRunIn, aber ohne t.Fatal und damit aus jeder
// Goroutine nutzbar: Hängt der Lauf (10 s), meldet es t.Errorf und liefert
// ok = false; der Aufrufer kehrt dann zurück.
func bulkDeleteRunInErr(t *testing.T, ctx context.Context, fsys remoteFS, dir string, names ...string) (deleteResult, *budgetLog, bool) {
	t.Helper()
	lg := &budgetLog{}
	events := make(chan deleteEvent, 64)
	req := deleteRequest{fs: fsys, dir: dir, names: names, logf: func(format string, args ...interface{}) {
		lg.add(fmt.Sprintf(format, args...))
	}}
	go runDelete(ctx, req, events)
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.result != nil {
				return *ev.result, lg, true
			}
		case <-timeout:
			t.Errorf("runDelete hängt")
			return deleteResult{}, lg, false
		}
	}
}

// memKeys liefert die sortierten Pfade eines memFS.
func memKeys(m *memFS) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.nodes))
	for k := range m.nodes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// bulkDeleteSource ist die Quelle der Löschtests: ein Verzeichnis mit Inhalt,
// eine Datei, ein Symlink nach außen (samt Ziel mit Inhalt, den kein Löschen
// treffen darf) und eine Datei mit führendem "-".
func bulkDeleteSource() *memFS {
	src := newCopySource()
	src.addFile("/home/a/-rf", "x", 0o644, copyTestTime)
	src.addFile("/home/fremd/secret.txt", "geheim", 0o600, copyTestTime)
	src.addFile("/home/fremd/notiz.txt", "fremd", 0o600, copyTestTime)
	src.addFile("/home/fremd/projekt/main.go", "fremd", 0o600, copyTestTime)
	src.addLink("/home/a/lnk", "/home/fremd")
	return src
}

// TestBulkDeleteGoesThroughRmAndTrustsNothing - Gegenprobe zum Fehlerfall:
// Löscht rm wirklich, gelten alle obersten Einträge als erledigt (bulk = Anzahl,
// deletedNames vollständig, keine Fehler), und über SFTP wird nichts mehr
// entfernt. Der Ablauf ist (Build 92): Vorab-Lauf mit NUR einer Prüfdatei, dann
// der echte rm mit den Einträgen in der Reihenfolge der Namen (inklusive Datei
// mit führendem "-", die dank absolutem Pfad nie eine Option ist) und einer
// ANDEREN Prüfdatei als letztem Pfad. Beide Prüfdateien sind danach weg, es
// bleibt keine liegen; ein einfaches Fake ohne Merkung bekommt den Vorab-Lauf.
func TestBulkDeleteGoesThroughRmAndTrustsNothing(t *testing.T) {
	src := bulkDeleteSource()
	removes := atomic.Int32{}
	src.onRemove = func() { removes.Add(1) }
	b := newBulkFS(src)
	result, lg := bulkDeleteRun(t, context.Background(), b, "projekt", "notiz.txt", "-rf")
	if len(result.failures) != 0 || result.cancelled {
		t.Fatalf("Fehler: %s, abgebrochen %v", failureErrors(result.failures), result.cancelled)
	}
	if result.bulk != 3 {
		t.Errorf("bulk = %d, erwartet 3", result.bulk)
	}
	if want := []string{"projekt", "notiz.txt", "-rf"}; !reflect.DeepEqual(result.deletedNames, want) {
		t.Errorf("deletedNames = %q, erwartet %q", result.deletedNames, want)
	}
	if result.deleted != 3 {
		t.Errorf("deleted = %d, erwartet 3 (je oberster Eintrag einer)", result.deleted)
	}
	runs := b.rmRuns(t, "/home/a")
	if len(runs.pre) != 1 || len(runs.real) != 1 || len(runs.probes) != 2 || runs.probes[0] == runs.probes[1] {
		t.Fatalf("rm-Aufrufe = %+v, erwartet einen Vorab-Lauf und einen echten Lauf mit verschiedenen Prüfdateien", runs)
	}
	if !reflect.DeepEqual(runs.real[0], []string{"/home/a/projekt", "/home/a/notiz.txt", "/home/a/-rf"}) {
		t.Errorf("Pfade des echten rm = %q", runs.real[0])
	}
	if first := b.runsOf(bulkRemoveTree)[0]; len(first) != 1 || first[0] != runs.pre[0] {
		t.Errorf("der erste rm-Aufruf ist nicht der Vorab-Lauf: %q", first)
	}
	if n := removes.Load(); n != 0 {
		t.Errorf("%d Remove über SFTP trotz erledigtem rm", n)
	}
	for _, p := range []string{"/home/a/projekt", "/home/a/notiz.txt", "/home/a/-rf"} {
		if src.node(p) != nil {
			t.Errorf("%s noch da", p)
		}
	}
	assertNoProbeLeft(t, src)
	if src.node("/home/a/lnk") == nil {
		t.Error("nicht gewählter Symlink gelöscht")
	}
	if !lg.has("rm für 3 Einträge") || !lg.has("Vorab-Lauf: rm sieht denselben Baum wie SFTP") {
		t.Errorf("Protokoll ohne Weg des Löschens: %q", lg.text())
	}
}

// TestBulkDeleteRmFailureFallsBackToTodaysPath - rm meldet im ECHTEN Lauf Fehler
// (Exit 1) und löscht nichts (auch die Prüfdatei bleibt): Alles läuft über den
// heutigen Weg, mit genau denselben Fehlern, derselben Liste gelöschter Namen
// und demselben Endzustand wie ohne Bündel. Der Vorab-Lauf gelingt (sonst gäbe es
// den echten Lauf gar nicht). Randfall: ein Eintrag ist nicht löschbar
// (noRemove), ein Symlink und ein Verzeichnis sind dabei. bulk bleibt 0; die
// liegen gebliebene Prüfdatei wird per SFTP entfernt.
func TestBulkDeleteRmFailureFallsBackToTodaysPath(t *testing.T) {
	build := func() *memFS {
		src := bulkDeleteSource()
		src.noRemove["/home/a/projekt/main.go"] = true
		return src
	}
	names := []string{"projekt", "notiz.txt", "lnk", "-rf"}
	plain := build()
	want := runDeleteSync(t, context.Background(), plain, names...)
	if len(want.failures) == 0 {
		t.Fatal("Vergleichslauf ohne Fehler: Test prüft nichts")
	}
	src := build()
	b := newBulkFS(src)
	b.onRun = func(_ context.Context, cmd bulkCommand, paths []string) error {
		if len(paths) == 1 {
			// Vorab-Lauf (nur die Prüfdatei): rm funktioniert und löscht sie
			return b.emulate(cmd, paths)
		}
		return errors.New("exit status 1; stderr: rm: Permission denied")
	}
	got, lg := bulkDeleteRun(t, context.Background(), b, names...)
	runs := b.rmRuns(t, "/home/a")
	if len(runs.pre) != 1 || len(runs.real) != 1 {
		t.Fatalf("rm-Aufrufe = %+v, erwartet einen Vorab-Lauf und einen echten Lauf", runs)
	}
	if got.bulk != 0 {
		t.Errorf("bulk = %d, erwartet 0", got.bulk)
	}
	if failureErrors(got.failures) != failureErrors(want.failures) {
		t.Errorf("Fehler mit Bündel %q, ohne %q", failureErrors(got.failures), failureErrors(want.failures))
	}
	if !reflect.DeepEqual(got.deletedNames, want.deletedNames) || got.deleted != want.deleted {
		t.Errorf("gelöscht mit Bündel %q (%d), ohne %q (%d)", got.deletedNames, got.deleted, want.deletedNames, want.deleted)
	}
	if !reflect.DeepEqual(memKeys(src), memKeys(plain)) {
		t.Errorf("Endzustand verschieden:\nmit Bündel %q\nohne       %q", memKeys(src), memKeys(plain))
	}
	assertNoProbeLeft(t, src)
	if !lg.has("rm unvollständig") {
		t.Errorf("Protokoll ohne Hinweis auf den Fehler von rm: %q", lg.text())
	}
}

// TestBulkDeleteLiesAndPartialRm - Dem Exit-Code wird nicht geglaubt (der
// Vorab-Lauf gelingt jeweils, nur der echte Lauf lügt bzw. ist unvollständig):
//   - rm meldet Erfolg und löscht nur die Prüfdatei, sonst nichts: Der Lstat
//     danach sieht die Einträge, der heutige Weg löscht sie (bulk 0, nichts
//     doppelt gezählt, keine Fehler, und rm bleibt freigegeben, weil die
//     Prüfdatei weg ist);
//   - rm löscht nur den ersten Eintrag (und die Prüfdatei) und meldet Fehler:
//     nur dieser zählt zu bulk, der Rest geht über SFTP, am Ende ist alles weg.
func TestBulkDeleteLiesAndPartialRm(t *testing.T) {
	// onlyFirst führt im Vorab-Lauf alles aus; im echten Lauf nur die ersten
	// keep Einträge plus die Prüfdatei
	onlyFirst := func(b *bulkFS, keep int, result error) func(context.Context, bulkCommand, []string) error {
		return func(_ context.Context, cmd bulkCommand, paths []string) error {
			list, probe, _ := splitProbe(paths)
			if len(list) == 0 {
				return b.emulate(cmd, paths)
			}
			_ = b.emulate(cmd, append(append([]string(nil), list[:keep]...), probe))
			return result
		}
	}
	t.Run("rm meldet Erfolg, löscht nur die Prüfdatei", func(t *testing.T) {
		src := bulkDeleteSource()
		b := newBulkFS(src)
		b.onRun = onlyFirst(b, 0, nil)
		result, _ := bulkDeleteRun(t, context.Background(), b, "projekt", "notiz.txt")
		if result.bulk != 0 || len(result.failures) != 0 {
			t.Errorf("bulk %d, Fehler %s", result.bulk, failureErrors(result.failures))
		}
		if src.node("/home/a/projekt") != nil || src.node("/home/a/notiz.txt") != nil {
			t.Error("heutiger Weg hat nicht gelöscht")
		}
		if want := []string{"projekt", "notiz.txt"}; !reflect.DeepEqual(result.deletedNames, want) {
			t.Errorf("deletedNames = %q", result.deletedNames)
		}
		if result.deleted != 7 {
			t.Errorf("deleted = %d, erwartet 7 (Verzeichnis mit 5 Einträgen, Datei)", result.deleted)
		}
		assertNoProbeLeft(t, src)
	})
	t.Run("rm löscht nur den ersten Eintrag", func(t *testing.T) {
		src := bulkDeleteSource()
		b := newBulkFS(src)
		b.onRun = onlyFirst(b, 1, errors.New("exit status 1"))
		result, _ := bulkDeleteRun(t, context.Background(), b, "projekt", "notiz.txt")
		if result.bulk != 1 || len(result.failures) != 0 {
			t.Errorf("bulk %d, Fehler %s", result.bulk, failureErrors(result.failures))
		}
		if want := []string{"projekt", "notiz.txt"}; !reflect.DeepEqual(result.deletedNames, want) {
			t.Errorf("deletedNames = %q", result.deletedNames)
		}
		if src.node("/home/a/projekt") != nil || src.node("/home/a/notiz.txt") != nil {
			t.Error("Rest nicht gelöscht")
		}
		assertNoProbeLeft(t, src)
	})
}

// TestBulkDeleteEntriesForRm - Welche obersten Einträge an rm gehen. Jede
// Abweichung von "echter Eintrag, sicherer Name, RealPath = Basis + Name" heißt:
// nicht in rm, sondern heutiger Weg (der den Eintrag samt allen Prüfungen
// löscht oder meldet). Angriffe: oberster Symlink (rm bzw. RealPath würden ihm
// folgen), Namen mit "..", "/" oder Steuerzeichen, fehlender Eintrag, ein
// Server, dessen RealPath einen anderen Ort nennt (Austausch von Datei oder
// Verzeichnis). Gegenprobe ohne Abweichung: Der Eintrag steht in rm.
func TestBulkDeleteEntriesForRm(t *testing.T) {
	cases := []struct {
		name     string
		names    []string
		prepare  func(src *memFS, b *bulkFS)
		wantRm   []string // erwartete Pfade an rm
		wantGone []string // danach nicht mehr vorhanden
		wantFail int      // erwartete Fehler
		// Server mit wörtlichem realpath (löst keine Symlinks auf, wie der
		// pkg/sftp-Server): RealPath allein erkennt einen Symlink nicht
		literal bool
	}{
		{
			name:     "Gegenprobe ohne Abweichung",
			names:    []string{"notiz.txt", "projekt"},
			wantRm:   []string{"/home/a/notiz.txt", "/home/a/projekt"},
			wantGone: []string{"/home/a/notiz.txt", "/home/a/projekt"},
		},
		{
			name:     "oberster Symlink nie in rm",
			names:    []string{"lnk", "notiz.txt"},
			wantRm:   []string{"/home/a/notiz.txt"},
			wantGone: []string{"/home/a/lnk", "/home/a/notiz.txt"},
		},
		{
			name:     "oberster Symlink nie in rm (wörtlicher realpath)",
			names:    []string{"lnk", "notiz.txt"},
			literal:  true,
			wantRm:   []string{"/home/a/notiz.txt"},
			wantGone: []string{"/home/a/lnk", "/home/a/notiz.txt"},
		},
		{
			name:     "nur ein Symlink: kein rm",
			names:    []string{"lnk"},
			wantRm:   nil,
			wantGone: []string{"/home/a/lnk"},
		},
		{
			name:  "RealPath der Datei weicht ab",
			names: []string{"notiz.txt", "-rf"},
			prepare: func(_ *memFS, b *bulkFS) {
				b.realOverride = map[string]string{"/home/a/notiz.txt": "/home/fremd/notiz.txt"}
			},
			wantRm:   []string{"/home/a/-rf"},
			wantGone: []string{"/home/a/notiz.txt", "/home/a/-rf"},
		},
		{
			name:  "RealPath des Verzeichnisses weicht ab",
			names: []string{"projekt", "notiz.txt"},
			prepare: func(_ *memFS, b *bulkFS) {
				b.realOverride = map[string]string{"/home/a/projekt": "/home/fremd/projekt"}
			},
			// Der heutige Weg prüft denselben RealPath und weigert sich ebenfalls
			// (errDeleteRace): Das Verzeichnis bleibt, es wird nichts gelöscht
			wantRm:   []string{"/home/a/notiz.txt"},
			wantGone: []string{"/home/a/notiz.txt"},
			wantFail: 1,
		},
		{
			name:  "RealPath nennt nur einen anderen Namen",
			names: []string{"notiz.txt"},
			prepare: func(_ *memFS, b *bulkFS) {
				b.realOverride = map[string]string{"/home/a/notiz.txt": "/home/a/anders.txt"}
			},
			wantRm:   nil,
			wantGone: []string{"/home/a/notiz.txt"},
		},
		{
			name:     "unsichere Namen und fehlender Eintrag",
			names:    []string{"..", "a/b", "gibt-es-nicht", "notiz.txt"},
			wantRm:   []string{"/home/a/notiz.txt"},
			wantGone: []string{"/home/a/notiz.txt"},
			wantFail: 3,
		},
		{
			name:  "Name mit Zeilenumbruch",
			names: []string{"zeile\nzwei", "notiz.txt"},
			prepare: func(src *memFS, _ *bulkFS) {
				src.addFile("/home/a/zeile\nzwei", "x", 0o644, copyTestTime)
			},
			wantRm:   []string{"/home/a/notiz.txt"},
			wantGone: []string{"/home/a/notiz.txt"},
			wantFail: 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := bulkDeleteSource()
			b := newBulkFS(src)
			if c.literal {
				b = wrapBulkFS(&literalRealPathFS{&swapFS{memFS: src}}, src)
			}
			if c.prepare != nil {
				c.prepare(src, b)
			}
			result, _ := bulkDeleteRun(t, context.Background(), b, c.names...)
			runs := b.rmRuns(t, "/home/a")
			var got []string
			for _, r := range runs.real {
				got = append(got, r...)
			}
			if !reflect.DeepEqual(got, c.wantRm) {
				t.Errorf("Pfade an rm = %q, erwartet %q", got, c.wantRm)
			}
			// Ohne geprüften Eintrag gibt es gar keinen rm-Aufruf (auch keinen
			// Vorab-Lauf); sonst genau einen Vorab-Lauf vor dem echten Lauf
			if wantRuns := map[bool]int{false: 0, true: 1}[len(c.wantRm) > 0]; len(runs.pre) != wantRuns || len(runs.real) != wantRuns {
				t.Errorf("Vorab-Läufe %d, echte Läufe %d, erwartet je %d", len(runs.pre), len(runs.real), wantRuns)
			}
			assertNoProbeLeft(t, src)
			if len(result.failures) != c.wantFail {
				t.Errorf("Fehler = %d (%s), erwartet %d", len(result.failures), failureErrors(result.failures), c.wantFail)
			}
			for _, p := range c.wantGone {
				if src.node(p) != nil {
					t.Errorf("%s noch da", p)
				}
			}
			// Nie ein Treffer außerhalb: das Ziel des Symlinks und fremde Dateien
			for _, p := range []string{"/home/fremd/secret.txt", "/home/fremd/notiz.txt", "/home/fremd/projekt/main.go"} {
				if src.node(p) == nil {
					t.Errorf("fremde Datei %s gelöscht", p)
				}
			}
		})
	}
}

// TestBulkDeleteRefusesWhenPanelDirIsSwapped - Das Fensterverzeichnis wird
// zwischen Start und Befehl gegen einen Symlink getauscht (swapFS): Es gibt
// keinen echten rm-Aufruf, und in den fremden Dateien, auf die der Link zeigt,
// wird nichts gelöscht. Drei Zeitpunkte: vor der Prüfung der Einträge (in
// bulkAvailable), nach der Prüfung der Einträge (dann scheitert schon das Anlegen
// der Prüfdatei: gar kein rm) und unmittelbar vor dem echten Befehl, NACHDEM die
// Prüfdatei angelegt ist (zweiter Blick aufs Fenster; mit einfachem Fake nach
// dem Vorab-Lauf, mit gemerktem Vorab-Lauf gleich beim ersten Anlegen). Gegenprobe
// ohne Austausch: Vorab-Lauf und echter rm laufen, Eintrag gelöscht.
func TestBulkDeleteRefusesWhenPanelDirIsSwapped(t *testing.T) {
	setup := func() (*memFS, *swapFS, *bulkFS) {
		base := bulkDeleteSource()
		sw := &swapFS{memFS: base}
		return base, sw, wrapBulkFS(sw, base)
	}
	assertForeignIntact := func(t *testing.T, base *memFS) {
		t.Helper()
		for _, p := range []string{"/home/fremd/notiz.txt", "/home/fremd/projekt/main.go", "/home/fremd/secret.txt"} {
			if base.node(p) == nil {
				t.Errorf("fremde Datei %s gelöscht", p)
			}
		}
		for _, k := range memKeys(base) {
			if strings.HasPrefix(k, "/home/fremd/") && strings.Contains(k, copyProbePrefix) {
				t.Errorf("Prüfdatei im fremden Verzeichnis: %s", k)
			}
		}
	}
	t.Run("Gegenprobe ohne Austausch", func(t *testing.T) {
		base, _, b := setup()
		result, _ := bulkDeleteRun(t, context.Background(), b, "notiz.txt")
		runs := b.rmRuns(t, "/home/a")
		if len(runs.pre) != 1 || len(runs.real) != 1 || result.bulk != 1 || base.node("/home/a/notiz.txt") != nil {
			t.Errorf("rm-Aufrufe %+v, bulk %d, Datei da: %v", runs, result.bulk, base.node("/home/a/notiz.txt") != nil)
		}
	})
	t.Run("Austausch beim Start der Prüfung", func(t *testing.T) {
		base, sw, b := setup()
		b.onAvailable = func() { sw.swap("/home/a") }
		result, _ := bulkDeleteRun(t, context.Background(), b, "notiz.txt", "projekt")
		if n := len(b.runsOf(bulkRemoveTree)); n != 0 {
			t.Errorf("%d rm-Aufrufe nach dem Austausch", n)
		}
		if result.bulk != 0 {
			t.Errorf("bulk = %d", result.bulk)
		}
		assertForeignIntact(t, base)
	})
	t.Run("Austausch nach der Prüfung der Einträge", func(t *testing.T) {
		base, sw, b := setup()
		var once sync.Once
		// Nach der RealPath-Prüfung des Eintrags, vor dem Anlegen der Prüfdatei
		b.onRealPath = func(p string) {
			if p == "/home/a/notiz.txt" {
				once.Do(func() { sw.swap("/home/a") })
			}
		}
		result, lg := bulkDeleteRun(t, context.Background(), b, "notiz.txt")
		if n := len(b.runsOf(bulkRemoveTree)); n != 0 {
			t.Errorf("%d rm-Aufrufe nach dem Austausch (auch kein Vorab-Lauf: die Prüfdatei ist nicht anlegbar)", n)
		}
		if result.bulk != 0 {
			t.Errorf("bulk = %d", result.bulk)
		}
		if !lg.has("Prüfdatei im Fensterverzeichnis nicht anlegbar") {
			t.Errorf("Protokoll ohne Hinweis: %q", lg.text())
		}
		assertForeignIntact(t, base)
	})
	for _, c := range []struct {
		name    string
		smart   bool
		swapAt  int // beim wievielten Anlegen einer Prüfdatei getauscht wird
		wantPre int
	}{
		{"Austausch nach dem Anlegen der Prüfdatei (gemerkter Vorab-Lauf)", true, 1, 0},
		{"Austausch nach dem Anlegen der Prüfdatei (nach dem Vorab-Lauf)", false, 2, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := bulkDeleteSource()
			sw := &swapFS{memFS: base}
			b := wrapBulkFS(sw, base)
			var fsys remoteFS = b
			if c.smart {
				s := &smartBulkFS{bulkFS: b, disabled: map[bulkCommand]bool{}}
				s.markBulkSameTree()
				fsys = s
			}
			var n atomic.Int32
			b.onCreate = func(string) {
				if int(n.Add(1)) == c.swapAt {
					sw.swap("/home/a")
				}
			}
			result, lg := bulkDeleteRun(t, context.Background(), fsys, "notiz.txt")
			runs := b.rmRuns(t, "/home/a")
			if len(runs.pre) != c.wantPre || len(runs.real) != 0 {
				t.Errorf("rm-Aufrufe %+v, erwartet %d Vorab-Lauf und keinen echten", runs, c.wantPre)
			}
			if result.bulk != 0 {
				t.Errorf("bulk = %d", result.bulk)
			}
			if !lg.has("Fensterverzeichnis verändert") {
				t.Errorf("Protokoll ohne Hinweis: %q", lg.text())
			}
			assertForeignIntact(t, base)
			assertNoProbeLeft(t, base)
		})
	}
}

// TestBulkDeleteWithoutRealPathNeverRunsRm - Ein Server ohne realpath
// (noRealPathFS): RealPath allein darf nie über die Sicherheit entscheiden,
// ohne kanonisches Fensterverzeichnis gibt es keinen rm-Aufruf. Gelöscht wird
// über den heutigen Weg (vollständig, ohne Fehler).
func TestBulkDeleteWithoutRealPathNeverRunsRm(t *testing.T) {
	base := bulkDeleteSource()
	b := wrapBulkFS(&noRealPathFS{&swapFS{memFS: base}}, base)
	result, _ := bulkDeleteRun(t, context.Background(), b, "projekt", "notiz.txt")
	if n := len(b.runsOf(bulkRemoveTree)); n != 0 {
		t.Errorf("%d rm-Aufrufe ohne RealPath", n)
	}
	if result.bulk != 0 || len(result.failures) != 0 {
		t.Errorf("bulk %d, Fehler %s", result.bulk, failureErrors(result.failures))
	}
	if base.node("/home/a/projekt") != nil || base.node("/home/a/notiz.txt") != nil {
		t.Error("heutiger Weg hat nicht gelöscht")
	}
}

// TestBulkDeleteEscDuringRm - Esc, während der ECHTE rm läuft (der Vorab-Lauf
// gelang, runBulk blockiert danach bis zum Abbruch): Das Ergebnis ist
// abgebrochen, danach folgt keine Prüfung der Einträge und kein Löschen über
// SFTP, das Protokoll meldet weder Erfolg noch Fehler von rm, und die
// Rückkehr dauert unter einer Sekunde. Einzige Zugriffe nach Esc: Lstat und
// Remove auf die Prüfdatei (sie wird im Hintergrund entfernt), nie auf einen
// Eintrag. Ausführlicher (Verzeichnis, Symlink, nicht leer) steht es in
// filemanager_bulk_probe_test.go.
func TestBulkDeleteEscDuringRm(t *testing.T) {
	src := bulkDeleteSource()
	b := newBulkFS(src)
	started := make(chan struct{})
	// Nie zweimal schließen: Eine Panik in einer Goroutine beendet den ganzen Testlauf
	var startedOnce sync.Once
	b.onRun = func(ctx context.Context, cmd bulkCommand, paths []string) error {
		if len(paths) == 1 {
			// Vorab-Lauf: gelingt
			return b.emulate(cmd, paths)
		}
		startedOnce.Do(func() { close(started) })
		<-ctx.Done()
		b.afterRun.Store(true)
		return context.Cause(ctx)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan deleteEvent, 64)
	lg := &budgetLog{}
	go runDelete(ctx, deleteRequest{fs: b, dir: "/home/a", names: []string{"projekt", "notiz.txt"}, logf: func(f string, a ...interface{}) { lg.add(fmt.Sprintf(f, a...)) }}, events)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("rm wurde nicht gestartet")
	}
	begin := time.Now()
	cancel()
	var result deleteResult
	timeout := time.After(5 * time.Second)
wait:
	for {
		select {
		case ev := <-events:
			if ev.result != nil {
				result = *ev.result
				break wait
			}
		case <-timeout:
			t.Fatal("runDelete hängt nach Esc")
		}
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Rückkehr nach Esc dauerte %v", d)
	}
	if !result.cancelled {
		t.Error("Ergebnis nicht als abgebrochen gemeldet")
	}
	if result.bulk != 0 || len(result.failures) != 0 {
		t.Errorf("bulk %d, Fehler %s", result.bulk, failureErrors(result.failures))
	}
	// Das Entfernen der Prüfdatei läuft im Hintergrund: abwarten, dann prüfen
	waitProbeCleanup(t)
	b.mu.Lock()
	after := append([]string(nil), b.lstatAfterPaths...)
	b.mu.Unlock()
	for _, p := range after {
		if !isBulkProbePath(p) {
			t.Errorf("Lstat nach dem Abbruch auf %s (nur die Prüfdatei ist erlaubt)", p)
		}
	}
	for _, p := range b.removedPaths() {
		if !isBulkProbePath(p) {
			t.Errorf("Remove nach dem Abbruch auf %s (nur die Prüfdatei ist erlaubt)", p)
		}
	}
	for _, p := range []string{"/home/a/projekt", "/home/a/notiz.txt"} {
		if src.node(p) == nil {
			t.Errorf("%s nach Esc gelöscht", p)
		}
	}
	assertNoProbeLeft(t, src)
	if lg.has("rm unvollständig") || lg.has("rm für") {
		t.Errorf("Protokoll meldet Ergebnis trotz Abbruch: %q", lg.text())
	}
}

// TestBulkDeleteEscEndsWaitForProbe - Esc, während die Prüfung auf GNU coreutils
// noch läuft (bulkAvailable blockiert): Es gibt keinen rm-Aufruf, die
// Rückkehr ist sofort, das Ergebnis ist abgebrochen.
func TestBulkDeleteEscEndsWaitForProbe(t *testing.T) {
	src := bulkDeleteSource()
	b := newBulkFS(src)
	started := make(chan struct{}, 1)
	b.onAvailable = func() {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	// bulkAvailable wartet auf den Abbruch (Prüfung hängt)
	hanging := &hangingProbeFS{bulkFS: b, entered: started}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan deleteEvent, 64)
	go runDelete(ctx, deleteRequest{fs: hanging, dir: "/home/a", names: []string{"notiz.txt"}}, events)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Prüfung nicht gestartet")
	}
	begin := time.Now()
	cancel()
	select {
	case ev := <-events:
		if ev.result == nil || !ev.result.cancelled {
			t.Errorf("Ereignis %+v, erwartet abgebrochenes Ergebnis", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runDelete hängt nach Esc")
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Rückkehr nach Esc dauerte %v", d)
	}
	if n := len(b.runsOf(bulkRemoveTree)); n != 0 {
		t.Errorf("%d rm-Aufrufe", n)
	}
	if src.node("/home/a/notiz.txt") == nil {
		t.Error("nach Esc gelöscht")
	}
}

// hangingProbeFS ist ein bulkFS, dessen Prüfung bis zum Abbruch blockiert.
type hangingProbeFS struct {
	*bulkFS
	entered chan struct{}
}

func (h *hangingProbeFS) bulkAvailable(ctx context.Context, cmd bulkCommand) (bool, string, error) {
	select {
	case h.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return false, "", context.Cause(ctx)
}

// TestBulkDeleteNotAvailableOrDisabled - Ohne Freigabe (BusyBox, uutils rm,
// Windows, kein Exec) oder mit bulkEnabled = false geht alles über den heutigen
// Weg; ist der Schalter aus, wird nicht einmal gefragt. Der Hinweis der
// Prüfung (note) kommt ins Protokoll, genau einmal.
func TestBulkDeleteNotAvailableOrDisabled(t *testing.T) {
	bulkKeepVars(t)
	t.Run("rm nicht frei", func(t *testing.T) {
		src := bulkDeleteSource()
		b := newBulkFS(src)
		b.avail = map[bulkCommand]bool{bulkMakeDirs: true}
		b.note = "Massenbefehle per Exec aus (SFTP-Weg): Testgrund"
		result, lg := bulkDeleteRun(t, context.Background(), b, "projekt", "notiz.txt")
		if len(b.runsOf(bulkRemoveTree)) != 0 || result.bulk != 0 || len(result.failures) != 0 {
			t.Errorf("rm %d, bulk %d, Fehler %s", len(b.runsOf(bulkRemoveTree)), result.bulk, failureErrors(result.failures))
		}
		if src.node("/home/a/projekt") != nil {
			t.Error("nicht über SFTP gelöscht")
		}
		if strings.Count(lg.text(), "Testgrund") != 1 {
			t.Errorf("Hinweis nicht genau einmal im Protokoll: %q", lg.text())
		}
		// Zweiter Lauf auf derselben Verbindung: Hinweis nicht noch einmal
		src.addFile("/home/a/neu.txt", "n", 0o644, copyTestTime)
		_, lg2 := bulkDeleteRun(t, context.Background(), b, "neu.txt")
		if lg2.has("Testgrund") {
			t.Error("Hinweis wiederholt")
		}
	})
	t.Run("bulkEnabled aus", func(t *testing.T) {
		bulkKeepVars(t)
		bulkEnabled = false
		src := bulkDeleteSource()
		b := newBulkFS(src)
		result, _ := bulkDeleteRun(t, context.Background(), b, "projekt", "notiz.txt")
		if b.availCount(bulkRemoveTree) != 0 || len(b.runsOf(bulkRemoveTree)) != 0 {
			t.Errorf("gefragt %d, ausgeführt %d", b.availCount(bulkRemoveTree), len(b.runsOf(bulkRemoveTree)))
		}
		if result.bulk != 0 || src.node("/home/a/projekt") != nil {
			t.Errorf("bulk %d, Projekt da: %v", result.bulk, src.node("/home/a/projekt") != nil)
		}
	})
}

// TestBulkDeleteIgnoresEntryLimit - Die Grenze copyMaxEntries gilt für rm
// nicht (es wird nichts aufgelistet); der heutige Weg meldet sie weiter. So ist
// die Entscheidung des Dateikopfs festgehalten: ein riesiger Baum wird durch rm
// vollständig gelöscht, ohne errCopyLimit.
func TestBulkDeleteIgnoresEntryLimit(t *testing.T) {
	old := copyMaxEntries
	defer func() { copyMaxEntries = old }()
	copyMaxEntries = 3
	build := func() *memFS {
		src := newMemFS("/home/a")
		for i := 0; i < 10; i++ {
			src.addFile("/home/a/baum/f"+string(rune('a'+i)), "x", 0o644, copyTestTime)
		}
		return src
	}
	plain := build()
	want := runDeleteSync(t, context.Background(), plain, "baum")
	limited := false
	for _, f := range want.failures {
		limited = limited || errors.Is(f.err, errCopyLimit)
	}
	if !limited {
		t.Fatal("Vergleichslauf ohne errCopyLimit: Test prüft nichts")
	}
	src := build()
	result, _ := bulkDeleteRun(t, context.Background(), newBulkFS(src), "baum")
	if len(result.failures) != 0 || result.bulk != 1 || src.node("/home/a/baum") != nil {
		t.Errorf("Fehler %s, bulk %d, Baum da: %v", failureErrors(result.failures), result.bulk, src.node("/home/a/baum") != nil)
	}
}

// TestBulkDeleteLocalPCNeverUsesBulk - Der Lokale PC bietet keine
// Massenbefehle an: Löschen läuft wie bisher auf dem Datenträger (echtes
// Temp-Verzeichnis), bulk bleibt 0.
func TestBulkDeleteLocalPCNeverUsesBulk(t *testing.T) {
	local, dir := newLocalTestFS(t)
	if err := os.MkdirAll(dir+"/baum/unten", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/baum/unten/datei.txt", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	events := make(chan deleteEvent, 64)
	go runDelete(context.Background(), deleteRequest{fs: local, dir: strings.ReplaceAll(dir, "\\", "/"), names: []string{"baum"}}, events)
	var result deleteResult
	for ev := range events {
		if ev.result != nil {
			result = *ev.result
			break
		}
	}
	if result.bulk != 0 || len(result.failures) != 0 || result.deleted != 3 {
		t.Errorf("bulk %d, gelöscht %d, Fehler %s", result.bulk, result.deleted, failureErrors(result.failures))
	}
	if _, err := os.Lstat(dir + "/baum"); !os.IsNotExist(err) {
		t.Errorf("Baum noch da: %v", err)
	}
}

// TestBulkDeleteInputLimit - Passen die Pfade nicht in bulkMaxInputBytes, gibt es
// keinen rm-Aufruf (auch keinen Vorab-Lauf): alles geht über den heutigen Weg
// (vollständig gelöscht), das Protokoll nennt den Grund. Die Grenze gilt genau
// und zählt die Prüfdatei mit (sie ist der letzte Pfad): Pfade samt NUL-Trenner
// und Prüfdatei mit genau bulkMaxInputBytes Bytes gehen noch an rm, ein Byte
// weniger Platz nicht.
func TestBulkDeleteInputLimit(t *testing.T) {
	bulkKeepVars(t)
	// "/home/a/notiz.txt" (17) + NUL, "/home/a/-rf" (11) + NUL = 30 Bytes, dazu
	// die Prüfdatei "/home/a/.ssh-easy-probe-<16 hex>.tmp" (8 + 16 + 16 + 4 = 44) + NUL
	probeLen := len("/home/a/") + len(copyProbePrefix) + 16 + len(".tmp") + 1
	need := 30 + probeLen
	for _, c := range []struct {
		limit   int
		wantRun bool
	}{{need, true}, {need - 1, false}, {probeLen, false}, {1, false}} {
		bulkMaxInputBytes = c.limit
		src := bulkDeleteSource()
		b := newBulkFS(src)
		result, lg := bulkDeleteRun(t, context.Background(), b, "notiz.txt", "-rf")
		runs := b.rmRuns(t, "/home/a")
		if got := len(runs.real) == 1; got != c.wantRun {
			t.Errorf("Grenze %d: rm aufgerufen = %v, erwartet %v", c.limit, got, c.wantRun)
		}
		if !c.wantRun && len(b.runsOf(bulkRemoveTree)) != 0 {
			t.Errorf("Grenze %d: %d rm-Aufrufe (auch der Vorab-Lauf bleibt aus)", c.limit, len(b.runsOf(bulkRemoveTree)))
		}
		if len(result.failures) != 0 || src.node("/home/a/notiz.txt") != nil || src.node("/home/a/-rf") != nil {
			t.Errorf("Grenze %d: nicht vollständig gelöscht (Fehler %s)", c.limit, failureErrors(result.failures))
		}
		if !c.wantRun && !lg.has("zu viele Pfade") {
			t.Errorf("Grenze %d: Protokoll ohne Grund: %q", c.limit, lg.text())
		}
		assertNoProbeLeft(t, src)
	}
}
