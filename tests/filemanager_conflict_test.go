// Paket main - Tests für Rückfragen beim Überschreiben ohne Stillstand
// (Build 94, Teil T11, Plan research/plan-build94.md Abschnitt 10)
//
// Nutzerwunsch (2026-12-07): „sollte es eine rückfrage wegen überschreiben
// geben dann kopiere im hintergrund weiter bei denen wo nichts überschrieben
// wird. so dass diese eine datei nicht alles aufhält.“
//
// Geprüft wird die Logik (runCopy, conflictQueue); die Oberfläche steht in
// filemanager_conflict_ui_test.go:
//   - ein Konflikt hält die übrigen Dateien nicht auf
//   - „a“/„k“/„u“/„g“ gelten auch für Wartende (mit frischem Stand)
//   - Gegendruck bei voller Warteschlange (copyMaxPendingConflicts)
//   - das Ziel ändert sich in der Wartezeit (Verzeichnis, weg, ersetzt)
//   - F6: Quelle bleibt bis zur Antwort; Esc bricht alles ab
//   - Symlinks, Rechte neuer Verzeichnisse, README/readme auf foldFS
//
// Der Testläufer cfRun fängt Ereignisse in einer eigenen Goroutine ab und
// beantwortet Rückfragen erst, wenn der Test es will - so lässt sich der
// Zustand ZWISCHEN Frage und Antwort prüfen.
//
// @author Kurt Ingwer
// @date   2026-12-07 13:14
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- Hilfen ---

// cfConflict ist eine gestellte Rückfrage (Zielpfad und Angaben).
type cfConflict struct {
	path string
	info copyConflictInfo
}

// cfRun ist ein laufender runCopy mit eigenem Ereignis-Abnehmer.
type cfRun struct {
	t         *testing.T
	cancel    context.CancelFunc
	answers   chan copyConflictAnswer
	conflicts chan cfConflict
	done      chan copyResult
	pumpDone  chan struct{}
	box       *copyProgressBox
	res       *copyResult
}

// cfStart startet runCopy in einer Goroutine. Die Antworten gibt der Test
// selbst (answer); am Ende des Tests wird der Lauf abgebrochen und
// abgewartet, damit keine Goroutine in den nächsten Test hineinläuft.
//
// @param t - Test
// @param req - Auftrag (progressBox wird gesetzt)
// @return *cfRun - Läufer
// @date   2026-12-07 13:14
func cfStart(t *testing.T, req copyRequest) *cfRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c := &cfRun{
		t: t, cancel: cancel,
		answers:   make(chan copyConflictAnswer, 1),
		conflicts: make(chan cfConflict, 4096),
		done:      make(chan copyResult, 1),
		pumpDone:  make(chan struct{}),
		box:       &copyProgressBox{},
	}
	req.progressBox = c.box
	events := make(chan copyEvent, 64)
	go runCopy(ctx, req, events, c.answers)
	go func() {
		defer close(c.pumpDone)
		for ev := range events {
			switch {
			case ev.conflict != "":
				c.conflicts <- cfConflict{path: ev.conflict, info: ev.conflictInfo}
			case ev.result != nil:
				c.done <- *ev.result
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-c.pumpDone:
		case <-time.After(10 * time.Second):
			t.Error("runCopy endete nach dem Abbruch nicht")
		}
	})
	return c
}

// next wartet auf die nächste Rückfrage (höchstens 10 s).
//
// @return cfConflict - die Rückfrage
// @date   2026-12-07 13:14
func (c *cfRun) next() cfConflict {
	c.t.Helper()
	select {
	case q := <-c.conflicts:
		return q
	case <-time.After(10 * time.Second):
		c.t.Fatal("keine Rückfrage innerhalb von 10 s")
	}
	return cfConflict{}
}

// nextPath wie next, liefert nur den Zielpfad.
//
// @return string - Zielpfad der Rückfrage
// @date   2026-12-07 13:14
func (c *cfRun) nextPath() string {
	c.t.Helper()
	return c.next().path
}

// answer beantwortet die offene Rückfrage.
//
// @param a - Antwort
// @date   2026-12-07 13:14
func (c *cfRun) answer(a copyConflictAnswer) {
	c.t.Helper()
	select {
	case c.answers <- a:
	case <-time.After(10 * time.Second):
		c.t.Fatal("Antwort wurde nicht abgenommen")
	}
}

// result wartet auf das Ergebnis (höchstens 15 s).
//
// @return copyResult - Ergebnis
// @date   2026-12-07 13:14
func (c *cfRun) result() copyResult {
	c.t.Helper()
	if c.res != nil {
		return *c.res
	}
	select {
	case r := <-c.done:
		c.res = &r
		return r
	case <-time.After(15 * time.Second):
		c.t.Fatal("runCopy hängt (kein Ergebnis innerhalb von 15 s)")
	}
	return copyResult{}
}

// assertRunning prüft, dass noch kein Ergebnis vorliegt (der Vorgang wartet
// auf die Antwort).
//
// @date   2026-12-07 13:14
func (c *cfRun) assertRunning() {
	c.t.Helper()
	select {
	case r := <-c.done:
		c.res = &r
		c.t.Error("Vorgang endete, obwohl eine Rückfrage offen ist")
	default:
	}
}

// assertNoMoreQuestions prüft nach dem Ergebnis, dass keine weitere Rückfrage
// gestellt wurde.
//
// @date   2026-12-07 13:14
func (c *cfRun) assertNoMoreQuestions() {
	c.t.Helper()
	select {
	case q := <-c.conflicts:
		c.t.Errorf("unerwartete weitere Rückfrage: %s", q.path)
	default:
	}
}

// queued liefert die zuletzt gemeldete Zahl wartender Rückfragen.
//
// @return int - Zahl (0 solange noch nichts gemeldet wurde)
// @date   2026-12-07 13:14
func (c *cfRun) queued() int {
	p, _ := c.box.load()
	return p.queuedConflicts
}

// cfPoll wartet, bis cond() wahr ist, höchstens timeout (eigener Helfer: das
// waitFor aus terminal_input_test.go gibt es nur auf Unix-Systemen, diese
// Tests laufen auch unter Windows).
//
// @param t - Test
// @param timeout - Frist
// @param cond - Bedingung
// @return bool - true = Bedingung erfüllt
// @date   2026-12-07 13:14
func cfPoll(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// cfLimit setzt copyMaxPendingConflicts und stellt den Wert am Ende des
// Tests wieder her (als Cleanup: läuft NACH dem Abwarten der Goroutinen,
// die cfStart registriert, weil Cleanups rückwärts laufen).
//
// @param t - Test
// @param n - neue Grenze
// @date   2026-12-07 13:14
func cfLimit(t *testing.T, n int) {
	t.Helper()
	old := copyMaxPendingConflicts
	copyMaxPendingConflicts = n
	t.Cleanup(func() { copyMaxPendingConflicts = old })
}

// cfReq baut den üblichen Auftrag /home/a -> /srv/b.
//
// @param src - Quelle
// @param dst - Ziel
// @param names - zu kopierende Namen
// @return copyRequest - Auftrag
// @date   2026-12-07 13:14
func cfReq(src, dst remoteFS, names ...string) copyRequest {
	return copyRequest{src: src, dst: dst, srcDir: "/home/a", dstDir: "/srv/b", names: names}
}

// cfName liefert den Namen der i-ten Datei von manyFilesSource.
//
// @param i - Nummer
// @return string - Pfad am Ziel
// @date   2026-12-07 13:14
func cfName(i int) string {
	return fmt.Sprintf("/srv/b/viele/datei-%03d.txt", i)
}

// cfFixture baut manyFilesSource(n) und ein Ziel, in dem /srv/b/viele
// schon besteht und die Dateien conflicts (Nummern) mit dem Inhalt old
// vorhanden sind.
//
// @param n - Zahl der Quelldateien
// @param conflicts - Nummern der schon vorhandenen Ziele
// @param old - Inhalt der vorhandenen Ziele
// @return *memFS - Quelle
// @return *memFS - Ziel
// @date   2026-12-07 13:14
func cfFixture(n int, conflicts []int, old string) (*memFS, *memFS) {
	src := manyFilesSource(n)
	dst := newMemFS("/srv/b")
	dst.addDir("/srv/b/viele", 0o755)
	for _, i := range conflicts {
		dst.addFile(cfName(i), old, 0o644, copyTestTime)
	}
	return src, dst
}

// cfNewCount zählt die Dateien in dir, die schon den NEUEN Inhalt tragen
// („Inhalt …“ wie in manyFilesSource); Temp-Dateien und alter Inhalt zählen
// nicht.
//
// @param m - Dateisystem
// @param dir - Verzeichnis
// @return int - Anzahl
// @date   2026-12-07 13:14
func cfNewCount(m *memFS, dir string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for p, node := range m.nodes {
		if node.mode.IsRegular() && strings.HasPrefix(p, dir+"/") && strings.HasPrefix(string(node.data), "Inhalt") &&
			!strings.Contains(p, copyTempPrefix) {
			n++
		}
	}
	return n
}

// cfEdit ändert einen vorhandenen Eintrag unter der Sperre des Dateisystems
// (das Ziel ändert sich „von außen“, während der Vorgang wartet).
//
// @param t - Test
// @param m - Dateisystem
// @param p - Pfad
// @param f - Änderung
// @date   2026-12-07 13:14
func cfEdit(t *testing.T, m *memFS, p string, f func(n *memNode)) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.nodes[p]
	if n == nil {
		t.Fatalf("cfEdit: %s fehlt", p)
	}
	f(n)
}

// cfReplaceWithDir ersetzt einen Eintrag durch ein leeres Verzeichnis.
//
// @param m - Dateisystem
// @param p - Pfad
// @date   2026-12-07 13:14
func cfReplaceWithDir(m *memFS, p string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodes[p] = &memNode{mode: fs.ModeDir | 0o755}
}

// cfDelete entfernt einen Eintrag ohne Prüfung.
//
// @param m - Dateisystem
// @param p - Pfad
// @date   2026-12-07 13:14
func cfDelete(m *memFS, p string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.nodes, p)
}

// cfWaitNew wartet, bis dir genau want Dateien mit neuem Inhalt enthält.
//
// @param t - Test
// @param m - Dateisystem
// @param dir - Verzeichnis
// @param want - erwartete Anzahl
// @date   2026-12-07 13:14
func cfWaitNew(t *testing.T, m *memFS, dir string, want int) {
	t.Helper()
	if !cfPoll(t, 10*time.Second, func() bool { return cfNewCount(m, dir) >= want }) {
		t.Fatalf("%s: nur %d von %d Dateien am Ziel (der Vorgang wartet auf die Antwort?)", dir, cfNewCount(m, dir), want)
	}
}

// cfFailureFor liefert den Fehler zu einem Pfad (nil = keiner).
//
// @param res - Ergebnis
// @param p - Pfad
// @return error - Fehler oder nil
// @date   2026-12-07 13:14
func cfFailureFor(res copyResult, p string) error {
	for _, f := range res.failures {
		if f.path == p {
			return f.err
		}
	}
	return nil
}

// --- Fall 1: ein Konflikt hält die anderen nicht auf ---

// TestConflictDoesNotHoldBackOthers - EIN Konflikt unter 1.000 Dateien: noch
// vor der Antwort liegen alle 999 anderen am Ziel (früher stockte der
// Verteiler bei der Rückfrage); nach „j“ sind es 1.000 Dateien und die
// Konfliktdatei ist überschrieben. Es gibt genau eine Rückfrage.
func TestConflictDoesNotHoldBackOthers(t *testing.T) {
	const n = 1000
	src, dst := cfFixture(n, []int{500}, "alt")
	run := cfStart(t, cfReq(src, dst, "viele"))

	if got := run.nextPath(); got != cfName(500) {
		t.Fatalf("Rückfrage für %q, erwartet %q", got, cfName(500))
	}
	cfWaitNew(t, dst, "/srv/b/viele", n-1)
	run.assertRunning()
	if got, _ := dst.content(cfName(500)); got != "alt" {
		t.Errorf("Konfliktziel vor der Antwort verändert: %q", got)
	}
	run.answer(copyAnswerOverwrite)
	res := run.result()

	if len(res.failures) != 0 || res.cancelled {
		t.Fatalf("Fehler %v, abgebrochen %v", res.failures, res.cancelled)
	}
	if res.files != n || cfNewCount(dst, "/srv/b/viele") != n {
		t.Errorf("kopiert %d, am Ziel %d, erwartet je %d", res.files, cfNewCount(dst, "/srv/b/viele"), n)
	}
	if got, _ := dst.content(cfName(500)); got != "Inhalt 500" {
		t.Errorf("datei-500 = %q, erwartet überschrieben", got)
	}
	if len(res.copiedNames) != 1 || res.copiedNames[0] != "viele" {
		t.Errorf("kopierte Namen = %v", res.copiedNames)
	}
	run.assertNoMoreQuestions()
	assertNoTempFiles(t, dst)
}

// --- Fall 2: a / k / u / g gelten auch für Wartende ---

// TestConflictPolicyAppliesToWaiting - zehn Konflikte warten, die erste
// Antwort „a“, „k“, „u“ oder „g“ entscheidet für alle: danach keine weitere
// Rückfrage. Bei „u“ und „g“ zählt der FRISCHE Stand der Ziele, nicht der
// Stand beim Einreihen: während die Frage offen ist, werden zwei wartende
// Ziele vertauscht (datei-004 passt nicht mehr, datei-005 passt jetzt).
func TestConflictPolicyAppliesToWaiting(t *testing.T) {
	older, newer := copyTestTime.Add(-time.Hour), copyTestTime.Add(time.Hour)
	// Zehn Ziele: gerade Nummern „passen“ (älter bzw. kleiner), ungerade nicht
	setup := func(kind string) (*memFS, *memFS) {
		src, dst := cfFixture(30, nil, "")
		for i := 0; i < 10; i++ {
			mtime, data := copyTestTime, "alt"
			switch kind {
			case "u":
				mtime = older
				if i%2 == 1 {
					mtime = newer
				}
			case "g":
				if i%2 == 1 {
					data = "alt" + strings.Repeat(" ", 20)
				}
			}
			dst.addFile(cfName(i), data, 0o644, mtime)
		}
		return src, dst
	}
	// Änderungen „von außen“, während die erste Frage offen ist
	flip := func(kind string, dst *memFS) {
		switch kind {
		case "u":
			cfEdit(t, dst, cfName(4), func(n *memNode) { n.modTime = newer })
			cfEdit(t, dst, cfName(5), func(n *memNode) { n.modTime = older })
		case "g":
			cfEdit(t, dst, cfName(4), func(n *memNode) { n.data = []byte("alt" + strings.Repeat(" ", 20)) })
			cfEdit(t, dst, cfName(5), func(n *memNode) { n.data = []byte("a") })
		}
	}
	cases := []struct {
		kind      string
		answer    copyConflictAnswer
		overwrite func(i int) bool
	}{
		{"a", copyAnswerOverwriteAll, func(i int) bool { return true }},
		{"k", copyAnswerSkipAll, func(i int) bool { return false }},
		{"u", copyAnswerOverwriteNewer, func(i int) bool { return i == 5 || (i%2 == 0 && i != 4) }},
		{"g", copyAnswerOverwriteLarger, func(i int) bool { return i == 5 || (i%2 == 0 && i != 4) }},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			src, dst := setup(c.kind)
			run := cfStart(t, cfReq(src, dst, "viele"))
			if got := run.nextPath(); got != cfName(0) {
				t.Fatalf("erste Rückfrage %q, erwartet %q", got, cfName(0))
			}
			// Alles nach den Konflikten ist durchgelaufen: die zehn wartenden
			// Einträge sind eingereiht
			cfWaitNew(t, dst, "/srv/b/viele", 20)
			flip(c.kind, dst)
			run.answer(c.answer)
			res := run.result()

			if len(res.failures) != 0 || res.cancelled {
				t.Fatalf("Fehler %v, abgebrochen %v", res.failures, res.cancelled)
			}
			run.assertNoMoreQuestions()
			for i := 0; i < 10; i++ {
				got, _ := dst.content(cfName(i))
				if want := c.overwrite(i); want != (got == fmt.Sprintf("Inhalt %d", i)) {
					t.Errorf("datei-%03d = %q, überschrieben erwartet: %v", i, got, want)
				}
			}
			for i := 10; i < 30; i++ {
				if got, _ := dst.content(cfName(i)); got != fmt.Sprintf("Inhalt %d", i) {
					t.Errorf("datei-%03d = %q, erwartet kopiert", i, got)
				}
			}
			complete := c.kind == "a"
			if complete != (len(res.copiedNames) == 1) {
				t.Errorf("kopierte Namen = %v (vollständig erwartet: %v)", res.copiedNames, complete)
			}
			assertNoTempFiles(t, dst)
		})
	}
}

// TestConflictQuestionsInCaptureOrder - ohne Regel kommen die Rückfragen
// nacheinander in Erfassungsreihenfolge, die Zahl der danach wartenden sinkt
// in der Anzeige (copyProgress.queuedConflicts), und jede Antwort gilt nur
// für ihre Datei („j“ überschreibt, „n“ behält).
func TestConflictQuestionsInCaptureOrder(t *testing.T) {
	conflicts := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	src, dst := cfFixture(30, conflicts, "alt")
	run := cfStart(t, cfReq(src, dst, "viele"))
	for k, i := range conflicts {
		q := run.next()
		if q.path != cfName(i) {
			t.Fatalf("Rückfrage %d für %q, erwartet %q", k, q.path, cfName(i))
		}
		if k == 0 {
			// Alle zehn eingereiht: neun warten hinter der gestellten
			if !cfPoll(t, 5*time.Second, func() bool { return run.queued() == 9 }) {
				t.Errorf("queuedConflicts = %d, erwartet 9", run.queued())
			}
		}
		if i%2 == 0 {
			run.answer(copyAnswerOverwrite)
		} else {
			run.answer(copyAnswerSkip)
		}
	}
	res := run.result()
	if len(res.failures) != 0 {
		t.Fatalf("Fehler %v", res.failures)
	}
	run.assertNoMoreQuestions()
	for _, i := range conflicts {
		got, _ := dst.content(cfName(i))
		if want := i%2 == 0; want != (got == fmt.Sprintf("Inhalt %d", i)) {
			t.Errorf("datei-%03d = %q, überschrieben erwartet: %v", i, got, want)
		}
	}
	if len(res.copiedNames) != 0 {
		t.Errorf("kopierte Namen = %v, erwartet keine (Übersprungenes)", res.copiedNames)
	}
}

// --- Fall 3: Gegendruck ---

// cfBackpressureFixture - 25 Dateien, Konflikte bei 000, 005, 010, 015, 020.
func cfBackpressureFixture() (*memFS, *memFS) {
	return cfFixture(25, []int{0, 5, 10, 15, 20}, "alt")
}

// cfWaitBlocked wartet, bis datei-019 am Ziel liegt, und prüft dann, dass
// datei-021 (hinter dem vierten wartenden Eintrag) NICHT kopiert wird: der
// Verteiler wartet auf einen freien Platz in der Schlange.
//
// @param t - Test
// @param dst - Ziel
// @date   2026-12-07 13:14
func cfWaitBlocked(t *testing.T, dst *memFS) {
	t.Helper()
	if !cfPoll(t, 10*time.Second, func() bool { got, _ := dst.content(cfName(19)); return got == "Inhalt 19" }) {
		t.Fatal("datei-019 wurde nicht kopiert")
	}
	// Dem Verteiler Zeit geben, FALSCH weiterzumachen
	time.Sleep(150 * time.Millisecond)
	for _, i := range []int{21, 22, 23, 24} {
		if _, ok := dst.content(cfName(i)); ok {
			t.Errorf("datei-%03d kopiert, obwohl die Schlange voll ist (Gegendruck fehlt)", i)
		}
	}
	if got, _ := dst.content(cfName(20)); got != "alt" {
		t.Errorf("datei-020 = %q, erwartet unverändert", got)
	}
}

// TestConflictBackpressure - copyMaxPendingConflicts = 3: bei fünf Konflikten
// (000, 005, 010, 015, 020) kopiert der Verteiler bis datei-019 und wartet
// dann, weil drei Einträge in der Schlange stehen und einer gefragt wird.
// Erst eine Antwort schafft Platz; danach läuft der Rest durch.
func TestConflictBackpressure(t *testing.T) {
	cfLimit(t, 3)
	src, dst := cfBackpressureFixture()
	run := cfStart(t, cfReq(src, dst, "viele"))
	if got := run.nextPath(); got != cfName(0) {
		t.Fatalf("erste Rückfrage %q", got)
	}
	cfWaitBlocked(t, dst)
	run.assertRunning()

	// Eine Antwort: Platz wird frei, der Verteiler macht weiter
	run.answer(copyAnswerOverwrite)
	// 25 Dateien, vier Konflikte (005, 010, 015, 020) warten noch: 21 neue
	cfWaitNew(t, dst, "/srv/b/viele", 21)
	if got, _ := dst.content(cfName(24)); got != "Inhalt 24" {
		t.Errorf("datei-024 = %q: der Verteiler machte nach der Antwort nicht weiter", got)
	}
	if got := run.nextPath(); got != cfName(5) {
		t.Fatalf("zweite Rückfrage %q, erwartet %q", got, cfName(5))
	}
	run.answer(copyAnswerOverwriteAll)
	res := run.result()
	if len(res.failures) != 0 || res.files != 25 || cfNewCount(dst, "/srv/b/viele") != 25 {
		t.Errorf("Fehler %v, kopiert %d, am Ziel %d, erwartet 25", res.failures, res.files, cfNewCount(dst, "/srv/b/viele"))
	}
	run.assertNoMoreQuestions()
	assertNoTempFiles(t, dst)
}

// TestConflictBackpressureAbortReleasesDispatcher - Der Verteiler hängt am
// Gegendruck; Esc in der Rückfrage (Antwort „abbrechen“) bzw. der Abbruch
// des Kontexts beendet trotzdem alles zügig: Ergebnis „abgebrochen“, alle
// wartenden Ziele unverändert, keine Temp-Datei.
func TestConflictBackpressureAbortReleasesDispatcher(t *testing.T) {
	for _, mode := range []string{"Antwort Abbruch", "Kontext"} {
		t.Run(mode, func(t *testing.T) {
			cfLimit(t, 3)
			src, dst := cfBackpressureFixture()
			run := cfStart(t, cfReq(src, dst, "viele"))
			run.nextPath()
			cfWaitBlocked(t, dst)
			if mode == "Kontext" {
				run.cancel()
			} else {
				run.answer(copyAnswerAbort)
			}
			res := run.result()
			if !res.cancelled {
				t.Error("nicht als abgebrochen gemeldet")
			}
			for _, i := range []int{0, 5, 10, 15, 20} {
				if got, _ := dst.content(cfName(i)); got != "alt" {
					t.Errorf("datei-%03d = %q, erwartet unverändert", i, got)
				}
			}
			assertNoTempFiles(t, dst)
		})
	}
}

// --- Warteschlange (Einheit) ---

// cfItem baut einen Eintrag mit dem relativen Namen rel.
func cfItem(rel string) pendingConflict {
	return pendingConflict{node: copyNode{rel: rel}}
}

// TestConflictQueueBasics - Reihenfolge, waiting(), Schließen und die
// Grenzen: eine nil-Schlange hat keine Wartenden, Grenze 0 gilt als 1.
func TestConflictQueueBasics(t *testing.T) {
	var none *conflictQueue
	if none.waiting() != 0 {
		t.Error("nil-Schlange: waiting() != 0")
	}
	if copyMaxPendingConflicts != 100_000 {
		t.Errorf("copyMaxPendingConflicts = %d, erwartet 100000", copyMaxPendingConflicts)
	}
	ctx := context.Background()
	q := newConflictQueue(10)
	for _, name := range []string{"a", "b", "c"} {
		if !q.push(ctx, cfItem(name)) {
			t.Fatalf("push %s abgelehnt", name)
		}
	}
	if q.waiting() != 3 {
		t.Errorf("waiting() = %d, erwartet 3", q.waiting())
	}
	q.close()
	for _, want := range []string{"a", "b", "c"} {
		item, ok := q.pop(ctx)
		if !ok || item.node.rel != want {
			t.Fatalf("pop = %q/%v, erwartet %q", item.node.rel, ok, want)
		}
	}
	if _, ok := q.pop(ctx); ok {
		t.Error("pop nach Schließen und Leeren liefert noch etwas")
	}
	if q.waiting() != 0 {
		t.Errorf("waiting() = %d, erwartet 0", q.waiting())
	}
	// Grenze 0 (und negativ) gilt als 1: nie ein dauerhaft blockierendes push
	zero := newConflictQueue(0)
	if !zero.push(ctx, cfItem("x")) {
		t.Error("Grenze 0: erstes push abgelehnt")
	}
}

// TestConflictQueueLimitAndAbort - bei voller Schlange wartet push auf
// einen freien Platz (pop gibt ihn frei) oder auf den Abbruch; ein
// wartendes pop endet mit Abbruch bzw. wird von push geweckt.
func TestConflictQueueLimitAndAbort(t *testing.T) {
	q := newConflictQueue(2)
	ctx := context.Background()
	q.push(ctx, cfItem("1"))
	q.push(ctx, cfItem("2"))

	pushed := make(chan bool, 1)
	go func() { pushed <- q.push(ctx, cfItem("3")) }()
	select {
	case <-pushed:
		t.Fatal("push bei voller Schlange kehrte zurück")
	case <-time.After(100 * time.Millisecond):
	}
	if item, ok := q.pop(ctx); !ok || item.node.rel != "1" {
		t.Fatalf("pop = %q/%v", item.node.rel, ok)
	}
	select {
	case ok := <-pushed:
		if !ok {
			t.Error("wartendes push nach freiem Platz abgelehnt")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wartendes push wurde nach pop nicht frei")
	}

	// Abbruch löst ein wartendes push
	full := newConflictQueue(1)
	cctx, cancel := context.WithCancel(context.Background())
	full.push(cctx, cfItem("x"))
	res := make(chan bool, 1)
	go func() { res <- full.push(cctx, cfItem("y")) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case ok := <-res:
		if ok {
			t.Error("push nach Abbruch meldet Erfolg")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("push hängt trotz Abbruch")
	}
	if full.waiting() != 1 {
		t.Errorf("waiting() = %d, erwartet 1 (abgebrochenes push legt nichts an)", full.waiting())
	}

	// pop: leer und offen = warten, push weckt; Abbruch beendet das Warten
	empty := newConflictQueue(4)
	got := make(chan string, 1)
	go func() {
		item, ok := empty.pop(context.Background())
		if !ok {
			got <- "!"
			return
		}
		got <- item.node.rel
	}()
	time.Sleep(50 * time.Millisecond)
	empty.push(context.Background(), cfItem("neu"))
	select {
	case v := <-got:
		if v != "neu" {
			t.Errorf("pop lieferte %q", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pop wurde von push nicht geweckt")
	}
	pctx, pcancel := context.WithCancel(context.Background())
	stopped := make(chan bool, 1)
	go func() { _, ok := empty.pop(pctx); stopped <- ok }()
	time.Sleep(50 * time.Millisecond)
	pcancel()
	select {
	case ok := <-stopped:
		if ok {
			t.Error("pop nach Abbruch meldet Erfolg")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pop hängt trotz Abbruch")
	}
}

// TestConflictQueueCompaction - viele herausgenommene Einträge am Anfang
// (ab copyQueueCompactMin) lassen die Reihenfolge der übrigen unberührt;
// gleichzeitiges push und pop (-race) verliert nichts und vertauscht nichts.
func TestConflictQueueCompaction(t *testing.T) {
	const total = 5000
	q := newConflictQueue(total)
	ctx := context.Background()
	for i := 0; i < total; i++ {
		q.push(ctx, cfItem(fmt.Sprintf("n%05d", i)))
	}
	for i := 0; i < 3000; i++ {
		item, ok := q.pop(ctx)
		if !ok || item.node.rel != fmt.Sprintf("n%05d", i) {
			t.Fatalf("pop %d = %q/%v", i, item.node.rel, ok)
		}
	}
	if q.waiting() != total-3000 {
		t.Fatalf("waiting() = %d, erwartet %d", q.waiting(), total-3000)
	}
	q.close()
	for i := 3000; i < total; i++ {
		item, ok := q.pop(ctx)
		if !ok || item.node.rel != fmt.Sprintf("n%05d", i) {
			t.Fatalf("pop %d nach dem Zusammenschieben = %q/%v", i, item.node.rel, ok)
		}
	}

	// Nebenläufig: ein Erzeuger, ein Verbraucher, kleine Schlange
	c := newConflictQueue(8)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 3000; i++ {
			c.push(ctx, cfItem(fmt.Sprintf("p%05d", i)))
		}
		c.close()
	}()
	for i := 0; ; i++ {
		item, ok := c.pop(ctx)
		if !ok {
			if i != 3000 {
				t.Errorf("nur %d von 3000 Einträgen erhalten", i)
			}
			break
		}
		if item.node.rel != fmt.Sprintf("p%05d", i) {
			t.Fatalf("Eintrag %d = %q", i, item.node.rel)
		}
	}
	wg.Wait()
}

// TestPolicyOverwrites - die feste Regel für ein vorhandenes Ziel: „alle“
// überschreibt, „fragen“ und „keine“ nie; „neuer“ vergleicht sekundengenau
// (SFTP kennt keine Bruchteile), „größer“ nur echt größer.
func TestPolicyOverwrites(t *testing.T) {
	m := newMemFS("/h")
	m.addFile("/h/neu", "123456", 0o644, copyTestTime.Add(2*time.Second))
	m.addFile("/h/alt", "123", 0o644, copyTestTime)
	m.addFile("/h/gleich", "123", 0o644, copyTestTime.Add(400*time.Millisecond))
	info := func(p string) fs.FileInfo {
		i, err := m.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	neu, alt, gleich := info("/h/neu"), info("/h/alt"), info("/h/gleich")
	cases := []struct {
		policy   copyOverwritePolicy
		src, dst fs.FileInfo
		want     bool
	}{
		{policyAll, alt, neu, true},
		{policyAsk, neu, alt, false},
		{policyNone, neu, alt, false},
		{policyNewer, neu, alt, true},
		{policyNewer, alt, neu, false},
		{policyNewer, gleich, alt, false},
		{policyLarger, neu, alt, true},
		{policyLarger, alt, neu, false},
		{policyLarger, alt, gleich, false},
	}
	for i, c := range cases {
		if got := policyOverwrites(c.policy, c.src, c.dst); got != c.want {
			t.Errorf("Fall %d (Regel %v): %v, erwartet %v", i, c.policy, got, c.want)
		}
	}
}

// --- Fall 4: das Ziel ändert sich in der Wartezeit ---

// TestConflictTargetChangesWhileWaiting - Zwischen Einreihen und Antwort kann
// sich das Ziel ändern; vor dem Überschreiben wird frisch per Lstat geprüft:
//   - wird es ein Verzeichnis: Typfehler, KEINE Rückfrage, nichts überschrieben
//   - verschwindet es: kopieren ohne Rückfrage
func TestConflictTargetChangesWhileWaiting(t *testing.T) {
	cases := []struct {
		name string
		// Änderung am wartenden Ziel datei-005, während die Frage zu datei-000 offen ist
		change func(dst *memFS)
		check  func(t *testing.T, dst *memFS, res copyResult)
	}{
		{"wird Verzeichnis", func(dst *memFS) { cfReplaceWithDir(dst, cfName(5)) },
			func(t *testing.T, dst *memFS, res copyResult) {
				if err := cfFailureFor(res, cfName(5)); !errors.Is(err, errTargetTypeMismatch) {
					t.Errorf("Fehler für datei-005 = %v, erwartet Typfehler (Fehler: %v)", err, res.failures)
				}
				if n := dst.node(cfName(5)); n == nil || !n.mode.IsDir() {
					t.Error("das Verzeichnis am Ziel wurde ersetzt")
				}
			}},
		{"verschwindet", func(dst *memFS) { cfDelete(dst, cfName(5)) },
			func(t *testing.T, dst *memFS, res copyResult) {
				if len(res.failures) != 0 {
					t.Errorf("Fehler %v", res.failures)
				}
				if got, _ := dst.content(cfName(5)); got != "Inhalt 5" {
					t.Errorf("datei-005 = %q, erwartet kopiert", got)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src, dst := cfFixture(12, []int{0, 5}, "alt")
			run := cfStart(t, cfReq(src, dst, "viele"))
			if got := run.nextPath(); got != cfName(0) {
				t.Fatalf("erste Rückfrage %q", got)
			}
			cfWaitNew(t, dst, "/srv/b/viele", 10)
			c.change(dst)
			run.answer(copyAnswerOverwrite)
			res := run.result()
			run.assertNoMoreQuestions()
			if got, _ := dst.content(cfName(0)); got != "Inhalt 0" {
				t.Errorf("datei-000 = %q, erwartet überschrieben", got)
			}
			c.check(t, dst, res)
			assertNoTempFiles(t, dst)
		})
	}
}

// TestConflictTargetChangesDuringOpenQuestion - Eine Rückfrage kann lange
// offen stehen. Nach der Antwort wird noch einmal frisch geprüft:
//   - „u“, Ziel war älter, wird während der Frage NEUER: nicht überschreiben
//   - „u“, Ziel war neuer, wird während der Frage ÄLTER: überschreiben
//   - „j“, Ziel wird ein Verzeichnis: Typfehler statt Überschreiben
//   - „j“, Ziel verschwindet: kopieren
//
// Ohne zweite Prüfung stimmte jeweils der Stand von vor der Frage.
func TestConflictTargetChangesDuringOpenQuestion(t *testing.T) {
	older, newer := copyTestTime.Add(-time.Hour), copyTestTime.Add(time.Hour)
	cases := []struct {
		name    string
		before  time.Time
		answer  copyConflictAnswer
		change  func(t *testing.T, dst *memFS)
		content string
		isDir   bool
		typeErr bool
	}{
		{"u: älter wird neuer", older, copyAnswerOverwriteNewer,
			func(t *testing.T, dst *memFS) {
				cfEdit(t, dst, cfName(5), func(n *memNode) { n.modTime = newer; n.data = []byte("neu-am-ziel") })
			}, "neu-am-ziel", false, false},
		{"u: neuer wird älter", newer, copyAnswerOverwriteNewer,
			func(t *testing.T, dst *memFS) {
				cfEdit(t, dst, cfName(5), func(n *memNode) { n.modTime = older })
			}, "Inhalt 5", false, false},
		{"j: wird Verzeichnis", older, copyAnswerOverwrite,
			func(t *testing.T, dst *memFS) { cfReplaceWithDir(dst, cfName(5)) }, "", true, true},
		{"j: verschwindet", older, copyAnswerOverwrite,
			func(t *testing.T, dst *memFS) { cfDelete(dst, cfName(5)) }, "Inhalt 5", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src, dst := cfFixture(12, []int{0}, "alt")
			dst.addFile(cfName(5), "alt", 0o644, c.before)
			run := cfStart(t, cfReq(src, dst, "viele"))
			if got := run.nextPath(); got != cfName(0) {
				t.Fatalf("erste Rückfrage %q", got)
			}
			run.answer(copyAnswerSkip)
			if got := run.nextPath(); got != cfName(5) {
				t.Fatalf("zweite Rückfrage %q, erwartet %q", got, cfName(5))
			}
			c.change(t, dst)
			run.answer(c.answer)
			res := run.result()
			run.assertNoMoreQuestions()
			node := dst.node(cfName(5))
			switch {
			case c.isDir:
				if node == nil || !node.mode.IsDir() {
					t.Error("das Verzeichnis am Ziel wurde ersetzt")
				}
			default:
				if got, _ := dst.content(cfName(5)); got != c.content {
					t.Errorf("datei-005 = %q, erwartet %q", got, c.content)
				}
			}
			if gotErr := errors.Is(cfFailureFor(res, cfName(5)), errTargetTypeMismatch); gotErr != c.typeErr {
				t.Errorf("Typfehler = %v, erwartet %v (Fehler: %v)", gotErr, c.typeErr, res.failures)
			}
			assertNoTempFiles(t, dst)
		})
	}
}

// --- Fall 5: F6, Quelle bleibt bis zur Antwort ---

// TestConflictMoveKeepsSourceUntilAnswered - Beim Verschieben bleiben das
// Quellverzeichnis und die wartende Quelldatei bis zur Antwort bestehen (die
// anderen Quellen sind schon weg). „j“: Verzeichnis danach weg. „n“: bleibt
// samt Datei, kopierte Namen leer. Abbruch: bleibt ebenfalls.
func TestConflictMoveKeepsSourceUntilAnswered(t *testing.T) {
	for _, answer := range []copyConflictAnswer{copyAnswerOverwrite, copyAnswerSkip, copyAnswerAbort} {
		t.Run(fmt.Sprintf("Antwort %d", answer), func(t *testing.T) {
			src, dst := cfFixture(10, []int{5}, "alt")
			req := cfReq(src, dst, "viele")
			req.move = true
			run := cfStart(t, req)
			if got := run.nextPath(); got != cfName(5) {
				t.Fatalf("Rückfrage %q", got)
			}
			cfWaitNew(t, dst, "/srv/b/viele", 9)
			// Die neun übrigen Quellen sind weg, die wartende bleibt
			if !cfPoll(t, 10*time.Second, func() bool {
				_, ok := src.content("/home/a/viele/datei-009.txt")
				return !ok
			}) {
				t.Fatal("verschobene Quelle datei-009 noch vorhanden")
			}
			run.assertRunning()
			if src.node("/home/a/viele") == nil {
				t.Error("Quellverzeichnis vor der Antwort gelöscht")
			}
			if got, ok := src.content("/home/a/viele/datei-005.txt"); !ok || got != "Inhalt 5" {
				t.Errorf("wartende Quelle = %q/%v, erwartet erhalten", got, ok)
			}
			run.answer(answer)
			res := run.result()
			if len(res.failures) != 0 {
				t.Fatalf("Fehler %v", res.failures)
			}
			switch answer {
			case copyAnswerOverwrite:
				if src.node("/home/a/viele") != nil {
					t.Error("Quellverzeichnis nach „j“ noch vorhanden")
				}
				if got, _ := dst.content(cfName(5)); got != "Inhalt 5" {
					t.Errorf("datei-005 = %q, erwartet überschrieben", got)
				}
				if len(res.copiedNames) != 1 {
					t.Errorf("kopierte Namen = %v", res.copiedNames)
				}
			default:
				if got, ok := src.content("/home/a/viele/datei-005.txt"); !ok || got != "Inhalt 5" {
					t.Errorf("Quelle datei-005 = %q/%v, erwartet erhalten", got, ok)
				}
				if got, _ := dst.content(cfName(5)); got != "alt" {
					t.Errorf("datei-005 am Ziel = %q, erwartet unverändert", got)
				}
				if len(res.copiedNames) != 0 {
					t.Errorf("kopierte Namen = %v, erwartet keine", res.copiedNames)
				}
				if answer == copyAnswerAbort && !res.cancelled {
					t.Error("nicht als abgebrochen gemeldet")
				}
			}
		})
	}
}

// --- Fall 6: Esc in der Rückfrage ---

// TestConflictEscCancelsEverything - Esc in der Rückfrage (Antwort
// „abbrechen“) und der Abbruch des Kontexts während die Frage offen ist
// beenden den ganzen Vorgang: Ergebnis „abgebrochen“, alle wartenden Ziele
// unverändert, keine Temp-Datei - auch wenn dabei Übertragungen laufen
// (verzögertes Ziel).
func TestConflictEscCancelsEverything(t *testing.T) {
	for _, mode := range []string{"Antwort Abbruch", "Kontext"} {
		t.Run(mode, func(t *testing.T) {
			src, plain := cfFixture(40, []int{0, 5, 10}, "alt")
			dst := &countingFS{memFS: plain, delay: time.Millisecond}
			run := cfStart(t, cfReq(src, dst, "viele"))
			run.nextPath()
			if mode == "Kontext" {
				run.cancel()
			} else {
				run.answer(copyAnswerAbort)
			}
			res := run.result()
			if !res.cancelled {
				t.Error("nicht als abgebrochen gemeldet")
			}
			for _, i := range []int{0, 5, 10} {
				if got, _ := plain.content(cfName(i)); got != "alt" {
					t.Errorf("datei-%03d = %q, erwartet unverändert", i, got)
				}
			}
			if len(res.copiedNames) != 0 {
				t.Errorf("kopierte Namen = %v, erwartet keine", res.copiedNames)
			}
			assertNoTempFiles(t, plain)
		})
	}
}

// --- Fall 7: Symlinks ---

// cfSymlinkFixture - Quelle wie newCopySource (projekt/aktuell -> main.go);
// am Ziel besteht projekt schon, aktuell ist dort eine Datei bzw. ein Symlink.
func cfSymlinkFixture(existingLink bool) (*memFS, *memFS) {
	src, dst := newCopySource(), newMemFS("/srv/b")
	dst.addDir("/srv/b/projekt", 0o755)
	dst.addFile("/etc/wichtig", "geheim", 0o644, copyTestTime)
	if existingLink {
		dst.addLink("/srv/b/projekt/aktuell", "/etc/wichtig")
	} else {
		dst.addFile("/srv/b/projekt/aktuell", "alt", 0o644, copyTestTime)
	}
	return src, dst
}

// TestConflictSymlinkWaits - Ein Symlink mit vorhandenem Ziel wartet wie eine
// Datei: run.sh liegt vor der Antwort am Ziel, der Symlink noch nicht
// ersetzt. Nach „j“ ist er ein Symlink auf main.go (auch wenn am Ziel vorher
// ein Symlink auf eine fremde Datei stand - die bleibt unberührt); nach „n“
// bleibt das Ziel wie es war.
func TestConflictSymlinkWaits(t *testing.T) {
	for _, existingLink := range []bool{false, true} {
		for _, answer := range []copyConflictAnswer{copyAnswerOverwrite, copyAnswerSkip} {
			name := fmt.Sprintf("Ziel Symlink %v, Antwort %d", existingLink, answer)
			t.Run(name, func(t *testing.T) {
				src, dst := cfSymlinkFixture(existingLink)
				run := cfStart(t, cfReq(src, dst, "projekt"))
				if got := run.nextPath(); got != "/srv/b/projekt/aktuell" {
					t.Fatalf("Rückfrage %q", got)
				}
				if !cfPoll(t, 10*time.Second, func() bool { got, _ := dst.content("/srv/b/projekt/run.sh"); return got == "#!/bin/sh" }) {
					t.Fatal("run.sh wurde nicht kopiert, solange die Rückfrage offen ist")
				}
				run.assertRunning()
				before := dst.node("/srv/b/projekt/aktuell")
				if before == nil || (before.mode&fs.ModeSymlink != 0) != existingLink {
					t.Fatal("das wartende Ziel wurde vor der Antwort verändert")
				}
				run.answer(answer)
				res := run.result()
				if len(res.failures) != 0 {
					t.Fatalf("Fehler %v", res.failures)
				}
				node := dst.node("/srv/b/projekt/aktuell")
				if answer == copyAnswerOverwrite {
					if node == nil || node.mode&fs.ModeSymlink == 0 || node.target != "main.go" {
						t.Errorf("aktuell = %+v, erwartet Symlink auf main.go", node)
					}
				} else if node == nil || (node.mode&fs.ModeSymlink != 0) != existingLink {
					t.Errorf("aktuell nach „n“ verändert: %+v", node)
				}
				if got, _ := dst.content("/etc/wichtig"); got != "geheim" {
					t.Errorf("Ziel des alten Symlinks verändert: %q", got)
				}
				run.assertNoMoreQuestions()
				assertNoTempFiles(t, dst)
			})
		}
	}
}

// TestConflictSymlinkSafeLinksOnly - Server -> PC (safeLinksOnly): Symlinks
// werden nie angelegt, also auch nie gefragt. Der Symlink erscheint als
// Fehler, das Ziel bleibt unverändert.
func TestConflictSymlinkSafeLinksOnly(t *testing.T) {
	src, dst := cfSymlinkFixture(false)
	req := cfReq(src, dst, "projekt")
	req.safeLinksOnly = true
	run := cfStart(t, req)
	res := run.result()
	run.assertNoMoreQuestions()
	if err := cfFailureFor(res, "/home/a/projekt/aktuell"); !errors.Is(err, errUnsafeSymlink) {
		t.Errorf("Fehler für den Symlink = %v, erwartet errUnsafeSymlink (Fehler: %v)", err, res.failures)
	}
	if got, _ := dst.content("/srv/b/projekt/aktuell"); got != "alt" {
		t.Errorf("Ziel verändert: %q", got)
	}
}

// --- Fall 8: Rechte neuer Verzeichnisse erst nach der Antwort ---

// TestConflictFinishDirsWaitsForQueue - Beim Zusammenführen mit wartendem
// Kind (main.go existiert schon) bleibt das NEUE Unterverzeichnis lib
// während der offenen Rückfrage 0700; die echten Rechte (0750) und die Zeit
// setzt finishDirs erst, wenn die Schlange leer ist.
func TestConflictFinishDirsWaitsForQueue(t *testing.T) {
	src, dst := newCopySource(), newMemFS("/srv/b")
	src.nodes["/home/a/projekt/lib"].mode = fs.ModeDir | 0o750
	src.nodes["/home/a/projekt/lib"].modTime = copyTestTime
	dst.addDir("/srv/b/projekt", 0o755)
	dst.addFile("/srv/b/projekt/main.go", "alt", 0o644, copyTestTime)
	run := cfStart(t, cfReq(src, dst, "projekt"))

	if got := run.nextPath(); got != "/srv/b/projekt/main.go" {
		t.Fatalf("Rückfrage %q", got)
	}
	if !cfPoll(t, 10*time.Second, func() bool { got, _ := dst.content("/srv/b/projekt/lib/x.go"); return got == "x" }) {
		t.Fatal("lib/x.go wurde nicht kopiert, solange die Rückfrage offen ist")
	}
	// Dem Vorgang Zeit geben, die Rechte FALSCH zu früh zu setzen
	time.Sleep(100 * time.Millisecond)
	lib := dst.node("/srv/b/projekt/lib")
	dst.mu.Lock()
	perm := lib.mode.Perm()
	dst.mu.Unlock()
	if perm != 0o700 {
		t.Errorf("lib während der offenen Rückfrage %v, erwartet 0700", perm)
	}
	run.assertRunning()
	run.answer(copyAnswerOverwrite)
	res := run.result()
	if len(res.failures) != 0 {
		t.Fatalf("Fehler %v", res.failures)
	}
	lib = dst.node("/srv/b/projekt/lib")
	if lib.mode.Perm() != 0o750 || !lib.modTime.Equal(copyTestTime) {
		t.Errorf("lib nach dem Ende: Rechte %v, Zeit %v; erwartet 0750 und %v", lib.mode.Perm(), lib.modTime, copyTestTime)
	}
	if got, _ := dst.content("/srv/b/projekt/main.go"); got != "package main" {
		t.Errorf("main.go = %q, erwartet überschrieben", got)
	}
}

// --- Fall 9: README/readme auf einem Ziel ohne Groß-/Kleinschreibung ---

// TestConflictCaseCollisionBothQuestions - Auf einem Ziel ohne Groß-/
// Kleinschreibung (foldFS) besteht readme schon. README (GROSS) fragt, der
// gleichnamige readme (klein) geht ebenfalls durch die Schlange und fragt
// ERST NACH der Antwort auf die erste - mit dem Stand, den die erste
// Antwort hinterlassen hat. Endergebnis je Antwortpaar; beim Verschieben
// geht keine Quelle verloren, die nicht am Ziel (oder gewollt überschrieben)
// ist. Mehrfach, weil die Arbeiter nebenläufig laufen.
func TestConflictCaseCollisionBothQuestions(t *testing.T) {
	cases := []struct {
		first, second copyConflictAnswer
		wantContent   string
		// Größe des Ziels in der zweiten Frage: 5 = GROSS (gerade geschrieben), 3 = alt
		secondDstSize int64
		// Quelle bleibt bestehen, wenn die jeweilige Antwort „n“ war
		keepFirst, keepSecond bool
	}{
		{copyAnswerOverwrite, copyAnswerOverwrite, "klein", 5, false, false},
		{copyAnswerOverwrite, copyAnswerSkip, "GROSS", 5, false, true},
		{copyAnswerSkip, copyAnswerOverwrite, "klein", 3, true, false},
		{copyAnswerSkip, copyAnswerSkip, "alt", 3, true, true},
	}
	for _, move := range []bool{false, true} {
		for _, c := range cases {
			for run := 0; run < 10; run++ {
				name := fmt.Sprintf("verschieben %v, Antworten %d/%d, Lauf %d", move, c.first, c.second, run)
				src := caseSource()
				dst := &foldFS{memFS: newMemFS("/srv/b")}
				dst.addDir("/srv/b/d", 0o755)
				dst.addFile("/srv/b/d/readme", "alt", 0o644, copyTestTime)
				req := cfReq(src, dst, "d")
				req.move = move
				cf := cfStart(t, req)
				q1 := cf.next()
				if !strings.HasSuffix(q1.path, "/d/README") {
					t.Fatalf("%s: erste Rückfrage %q, erwartet README", name, q1.path)
				}
				cf.answer(c.first)
				q2 := cf.next()
				if !strings.HasSuffix(q2.path, "/d/readme") {
					t.Fatalf("%s: zweite Rückfrage %q, erwartet readme", name, q2.path)
				}
				if q2.info.dstSize != c.secondDstSize {
					t.Fatalf("%s: Ziel in der zweiten Frage %d Bytes, erwartet %d (Stand nach der ersten Antwort)", name, q2.info.dstSize, c.secondDstSize)
				}
				cf.answer(c.second)
				res := cf.result()
				if len(res.failures) != 0 {
					t.Fatalf("%s: Fehler %v", name, res.failures)
				}
				if got, _ := dst.content("/srv/b/d/readme"); got != c.wantContent {
					t.Fatalf("%s: Ende Inhalt %q, erwartet %q", name, got, c.wantContent)
				}
				cf.assertNoMoreQuestions()
				assertNoTempFiles(t, dst.memFS)
				if !move {
					continue
				}
				_, hasFirst := src.content("/home/a/d/README")
				_, hasSecond := src.content("/home/a/d/readme")
				if hasFirst != c.keepFirst || hasSecond != c.keepSecond {
					t.Fatalf("%s: Quellen README %v / readme %v, erwartet %v / %v", name, hasFirst, hasSecond, c.keepFirst, c.keepSecond)
				}
				for i := 0; i < 10; i++ {
					if _, ok := src.content(fmt.Sprintf("/home/a/d/z%02d.txt", i)); ok {
						t.Fatalf("%s: Quelle z%02d.txt nach dem Verschieben noch da", name, i)
					}
				}
			}
		}
	}
}

// TestConflictCollidedChildKeepsNewDirPrivate - Ohne vorhandenes Ziel:
// README wird kopiert, readme (gleicher Name auf foldFS) wartet in der
// Schlange und fragt. Das NEUE Verzeichnis d bleibt währenddessen 0700 (sein
// Kind wartet), danach hat es die Rechte der Quelle (0750). Beim Verschieben
// bleibt die wartende Quelle samt Verzeichnis erhalten, bis geantwortet ist.
func TestConflictCollidedChildKeepsNewDirPrivate(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprintf("verschieben %v", move), func(t *testing.T) {
			src := caseSource()
			src.nodes["/home/a/d"].mode = fs.ModeDir | 0o750
			dst := &foldFS{memFS: newMemFS("/srv/b")}
			req := cfReq(src, dst, "d")
			req.move = move
			run := cfStart(t, req)
			q := run.next()
			if !strings.HasSuffix(q.path, "/d/readme") {
				t.Fatalf("Rückfrage %q, erwartet readme", q.path)
			}
			if !cfPoll(t, 10*time.Second, func() bool { got, _ := dst.content("/srv/b/d/z09.txt"); return got == "z" }) {
				t.Fatal("z09.txt wurde nicht kopiert, solange die Rückfrage offen ist")
			}
			time.Sleep(100 * time.Millisecond)
			dst.mu.Lock()
			perm := dst.nodes["/srv/b/d"].mode.Perm()
			dst.mu.Unlock()
			if perm != 0o700 {
				t.Errorf("d während der offenen Rückfrage %v, erwartet 0700", perm)
			}
			if move {
				if _, ok := src.content("/home/a/d/readme"); !ok {
					t.Error("wartende Quelle readme vor der Antwort gelöscht")
				}
			}
			run.answer(copyAnswerOverwrite)
			res := run.result()
			if len(res.failures) != 0 {
				t.Fatalf("Fehler %v", res.failures)
			}
			if got := dst.node("/srv/b/d").mode.Perm(); got != 0o750 {
				t.Errorf("d nach dem Ende %v, erwartet 0750", got)
			}
			if got, _ := dst.content("/srv/b/d/readme"); got != "klein" {
				t.Errorf("readme = %q, erwartet klein", got)
			}
			if move && src.node("/home/a/d") != nil {
				t.Error("Quellverzeichnis nach dem Verschieben noch da")
			}
		})
	}
}
