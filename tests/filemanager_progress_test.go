// Paket main - Tests für die Fortschrittsmeldungen beim Kopieren (Build 92)
//
// Prüft filemanager_progress.go (beginActive/endActive/activePathLocked,
// 100-ms-Drosselung mit Nachzügler-Zeitgeber, closeProgress):
//   - Der angezeigte Name ist leer oder nennt eine Datei, die wirklich
//     gerade übertragen wird (nicht die, die dispatch zuletzt vergeben hat).
//   - Vor dem Ergebnis kommt ein Endstand ohne Namen.
//   - Höchstens eine Meldung je 100 ms (Ausnahme: Endstand).
//   - Ein zurückgehaltener Stand wird per Zeitgeber nachgeholt.
//   - Nach dem Ergebnis bzw. nach closeProgress kommt nichts mehr.
//
// Zeitmessungen haben Toleranz (laufen auch mit -race stabil); gewartet wird
// auf Kanäle, nur die Nicht-Ereignis-Prüfungen nutzen eine feste Frist.
//
// @author Kurt Ingwer
// @date   2026-12-01 17:10
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

// --- Hilfen ---

// progressSample ist eine empfangene Fortschrittsmeldung mit Empfangszeit.
type progressSample struct {
	at time.Time
	p  copyProgress
}

// copyTracer sammelt alle Ereignisse eines runCopy. Ein eigener Leser
// entnimmt sie sofort, damit der (nicht blockierende) Versand nichts verwirft.
type copyTracer struct {
	mu       sync.Mutex
	samples  []progressSample
	result   *copyResult
	resultAt time.Time
	startAt  time.Time
	// Ereignisse NACH dem Ergebnis
	late chan copyEvent
	// Neue Meldung (Puffer 1) und Ende (Ergebnis da)
	wake chan struct{}
	done chan struct{}
	quit chan struct{}
}

// startCopyTrace startet runCopy und zeichnet die Ereignisse auf.
func startCopyTrace(t *testing.T, req copyRequest) *copyTracer {
	t.Helper()
	tr := &copyTracer{
		late:    make(chan copyEvent, 64),
		wake:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		quit:    make(chan struct{}),
		startAt: time.Now(),
	}
	events := make(chan copyEvent, 8192)
	t.Cleanup(func() { close(tr.quit) })
	go runCopy(context.Background(), req, events, make(chan copyConflictAnswer))
	go func() {
		for {
			select {
			case ev := <-events:
				tr.mu.Lock()
				now := time.Now()
				switch {
				case tr.result != nil:
					tr.mu.Unlock()
					select {
					case tr.late <- ev:
					default:
					}
					continue
				case ev.progress != nil:
					tr.samples = append(tr.samples, progressSample{at: now, p: *ev.progress})
				case ev.result != nil:
					r := *ev.result
					tr.result, tr.resultAt = &r, now
					close(tr.done)
				}
				tr.mu.Unlock()
				select {
				case tr.wake <- struct{}{}:
				default:
				}
			case <-tr.quit:
				return
			}
		}
	}()
	return tr
}

// snapshot liefert eine Kopie der bisherigen Meldungen.
func (tr *copyTracer) snapshot() []progressSample {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]progressSample(nil), tr.samples...)
}

// waitSamples wartet, bis cond für die bisherigen Meldungen gilt.
func (tr *copyTracer) waitSamples(t *testing.T, what string, timeout time.Duration, cond func([]progressSample) bool) []progressSample {
	t.Helper()
	deadline := time.After(timeout)
	for {
		if s := tr.snapshot(); cond(s) {
			return s
		}
		select {
		case <-tr.wake:
		case <-deadline:
			t.Fatalf("Zeitüberschreitung beim Warten auf: %s (%d Meldungen bisher)", what, len(tr.snapshot()))
		}
	}
}

// waitResult wartet auf das Ergebnis und liefert alle Meldungen davor.
func (tr *copyTracer) waitResult(t *testing.T) []progressSample {
	t.Helper()
	select {
	case <-tr.done:
	case <-time.After(20 * time.Second):
		t.Fatal("runCopy hängt (kein Ergebnis)")
	}
	return tr.snapshot()
}

// gateEvent hält das Öffnen oder Schließen eines Lesers der Quelle fest.
type gateEvent struct {
	kind string // "open" oder "close"
	path string
	at   time.Time
}

// gateFS ist eine langsame Quelle, die offene Leser mitführt: Jeder Leser
// meldet sich beim ersten Lesen in blocked, wartet auf sein Tor (gate) und
// macht dann je Read eine Pause (delay).
type gateFS struct {
	*memFS
	// Tor je Pfad (nil oder nil-Kanal = nicht warten)
	gate func(p string) <-chan struct{}
	// Pause je Read
	delay time.Duration
	// Meldet den Pfad, sobald ein Leser am Tor wartet
	blocked chan string

	logMu sync.Mutex
	log   []gateEvent
}

// newGateFS packt ein memFS in eine langsame Quelle.
func newGateFS(m *memFS) *gateFS {
	return &gateFS{memFS: m, blocked: make(chan string, 256)}
}

func (g *gateFS) record(kind, p string) {
	g.logMu.Lock()
	g.log = append(g.log, gateEvent{kind: kind, path: p, at: time.Now()})
	g.logMu.Unlock()
}

// events liefert eine Kopie des Protokolls.
func (g *gateFS) events() []gateEvent {
	g.logMu.Lock()
	defer g.logMu.Unlock()
	return append([]gateEvent(nil), g.log...)
}

// timeOf liefert den Zeitpunkt des ersten Ereignisses dieser Art für p.
func (g *gateFS) timeOf(kind, p string) (time.Time, bool) {
	for _, e := range g.events() {
		if e.kind == kind && e.path == p {
			return e.at, true
		}
	}
	return time.Time{}, false
}

func (g *gateFS) OpenRead(p string) (io.ReadCloser, error) {
	rc, err := g.memFS.OpenRead(p)
	if err != nil {
		return nil, err
	}
	g.record("open", p)
	return &gateReader{fs: g, p: p, rc: rc}, nil
}

// gateReader ist ein Leser von gateFS.
type gateReader struct {
	fs     *gateFS
	p      string
	rc     io.ReadCloser
	waited bool
}

func (r *gateReader) Read(b []byte) (int, error) {
	if !r.waited {
		r.waited = true
		if r.fs.gate != nil {
			if ch := r.fs.gate(r.p); ch != nil {
				r.fs.blocked <- r.p
				<-ch
			}
		}
	}
	if r.fs.delay > 0 {
		time.Sleep(r.fs.delay)
	}
	return r.rc.Read(b)
}

func (r *gateReader) Close() error {
	r.fs.record("close", r.p)
	return r.rc.Close()
}

// onceClose schließt einen Kanal höchstens einmal (auch aus t.Cleanup).
func onceClose(ch chan struct{}) func() {
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// flatSource legt n Dateien /srv/a/f000... an und liefert die Namen.
func flatSource(m *memFS, n int) []string {
	names := make([]string, 0, n)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("f%03d", i)
		m.addFile("/srv/a/"+name, "inhalt", 0o644, copyTestTime)
		names = append(names, name)
	}
	return names
}

// --- Test 1: Name nur aus laufenden Dateien ---

// TestCopyProgressNamesOnlyRunningFiles prüft: copyParallel=3, 7 Dateien,
// langsame Quelle. Solange alle drei Arbeiter am Tor warten, dürfen
// Meldungen nur leer sein oder eine der drei offenen Dateien nennen - nie
// die, die dispatch schon an die Arbeiter weitergeben will (Fehler 1: der
// Dialog zeigte die letzte Datei der Liste). Danach muss jeder Name zu einer
// geöffneten, nicht längst geschlossenen Datei gehören, und die letzte
// Meldung vor dem Ergebnis ist leer.
//
// Entflackert (Build 92): Der Test wartet nicht mehr auf eine NEUE Meldung
// bei drei hängenden Arbeitern (brauchen sie bis zum Tor länger als 100 ms,
// feuert der Nachhol-Zeitgeber vorher). Er gibt das Tor nach einer festen
// Pause frei und wertet danach die Meldungen VOR der Freigabe aus; kam in
// ihnen noch kein Name vor (Zeitgeber vor den Arbeitern), wird der Lauf
// wiederholt (höchstens 4 Versuche). Falsche Namen sind in jedem Versuch ein
// Fehler. Gegenproben: activePathLocked ohne Namen (named = 0), Endstand ohne
// Bereinigung, Name der zuletzt VERTEILTEN statt der laufenden Datei.
func TestCopyProgressNamesOnlyRunningFiles(t *testing.T) {
	const attempts = 4
	for i := 1; i <= attempts; i++ {
		if namesOnlyRunningAttempt(t) {
			return
		}
		if t.Failed() {
			return
		}
		t.Logf("Versuch %d: vor der Freigabe kam keine Meldung mit Namen (Zeitgeber vor den Arbeitern), wiederhole", i)
	}
	t.Fatalf("in %d Versuchen nie eine Meldung mit Namen vor der Freigabe - der Test prüfte nichts", attempts)
}

// namesOnlyRunningAttempt ist ein Lauf von TestCopyProgressNamesOnlyRunningFiles.
// Liefert false, wenn vor der Freigabe keine Meldung einen Namen trug (der
// Lauf prüfte die Kernaussage nicht und wird wiederholt).
func namesOnlyRunningAttempt(t *testing.T) bool {
	t.Helper()
	defer limitKeep()()
	copyParallel = 3

	srcMem, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
	names := flatSource(srcMem, 7)
	gate := make(chan struct{})
	release := onceClose(gate)
	defer release()
	src := newGateFS(srcMem)
	src.gate = func(string) <-chan struct{} { return gate }
	src.delay = 40 * time.Millisecond

	tr := startCopyTrace(t, copyRequest{src: src, dst: dst, srcDir: "/srv/a", dstDir: "/srv/b", names: names})

	// Phase A: alle drei Arbeiter hängen am Tor
	for i := 0; i < 3; i++ {
		select {
		case <-src.blocked:
		case <-time.After(10 * time.Second):
			t.Fatalf("nur %d von 3 Lesern am Tor", i)
		}
	}
	// Feste Pause: Der Nachhol-Zeitgeber (100 ms) kann jetzt gefeuert haben.
	// Kein Warten auf eine neue Meldung - die muss es nicht geben.
	time.Sleep(copyProgressInterval + 150*time.Millisecond)
	releaseAt := time.Now()
	release()
	samples := tr.waitResult(t)

	opened := map[string]bool{}
	for _, e := range src.events() {
		if e.kind == "open" && e.at.Before(releaseAt) {
			opened[e.path] = true
		}
	}
	if len(opened) != 3 {
		t.Fatalf("vor dem Freigeben %d offene Dateien, erwartet 3: %v", len(opened), opened)
	}
	named, namedBefore := 0, 0
	for i, s := range samples {
		cur := s.p.current
		if s.at.Before(releaseAt) {
			// Phase A: nur die drei offenen Dateien oder leer
			if cur != "" && !opened[cur] {
				t.Errorf("Meldung %d (während alle 3 Arbeiter warten) nennt %q, offen sind nur %v", i, cur, opened)
			}
			if cur != "" {
				namedBefore++
			}
		}
		if cur == "" {
			continue
		}
		named++
		openAt, ok := src.timeOf("open", cur)
		if !ok {
			t.Errorf("Meldung %d nennt %q, die nie geöffnet wurde", i, cur)
			continue
		}
		if openAt.After(s.at.Add(300 * time.Millisecond)) {
			t.Errorf("Meldung %d nennt %q, geöffnet erst %v nach dem Empfang", i, cur, openAt.Sub(s.at))
		}
		// Veraltet: schon vor der vorherigen Meldung geschlossen
		if i > 0 {
			if closeAt, closed := src.timeOf("close", cur); closed && closeAt.Before(samples[i-1].at.Add(-60*time.Millisecond)) {
				t.Errorf("Meldung %d nennt %q, die schon %v vor der vorherigen Meldung geschlossen war", i, cur, samples[i-1].at.Sub(closeAt))
			}
		}
	}
	if named == 0 {
		t.Error("keine Meldung nannte einen Namen (Test prüft nichts)")
	}
	last := samples[len(samples)-1]
	if last.p.current != "" {
		t.Errorf("letzte Meldung vor dem Ergebnis nennt noch %q, erwartet leer", last.p.current)
	}
	if tr.result == nil || len(tr.result.failures) != 0 || tr.result.files != 7 {
		t.Errorf("Ergebnis: %+v, erwartet 7 Dateien ohne Fehler", tr.result)
	}
	return namedBefore > 0
}

// --- Test 2: Am Ende kein veralteter Name ---

// TestCopyProgressFinalStateHasNoName prüft in mehreren Läufen (schnell,
// langsam, Baum mit Verzeichnissen, Verschieben): Die letzte Meldung vor dem
// Ergebnis hat keinen Namen und zählt alle Dateien als erledigt. Ohne
// closeProgress bliebe der Stand der letzten gedrosselten Meldung stehen.
func TestCopyProgressFinalStateHasNoName(t *testing.T) {
	cases := []struct {
		name  string
		build func(src *memFS) (names []string)
		slow  bool
		move  bool
	}{
		{"flach schnell", func(src *memFS) []string { return flatSource(src, 20) }, false, false},
		{"flach langsam", func(src *memFS) []string { return flatSource(src, 7) }, true, false},
		{"Baum", func(src *memFS) []string {
			src.addFile("/srv/a/baum/a.txt", "a", 0o644, copyTestTime)
			src.addFile("/srv/a/baum/lib/b.txt", "bb", 0o644, copyTestTime)
			src.addFile("/srv/a/baum/lib/tief/c.txt", "ccc", 0o644, copyTestTime)
			src.addDir("/srv/a/baum/leer", 0o755)
			return []string{"baum"}
		}, false, false},
		{"Verschieben", func(src *memFS) []string {
			src.addFile("/srv/a/baum/a.txt", "a", 0o644, copyTestTime)
			src.addFile("/srv/a/baum/lib/b.txt", "bb", 0o644, copyTestTime)
			return []string{"baum", "f"}
		}, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer limitKeep()()
			copyParallel = 3
			srcMem, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
			names := c.build(srcMem)
			if c.move {
				srcMem.addFile("/srv/a/f", "f", 0o644, copyTestTime)
			}
			var src remoteFS = srcMem
			if c.slow {
				g := newGateFS(srcMem)
				g.delay = 15 * time.Millisecond
				src = g
			}
			tr := startCopyTrace(t, copyRequest{src: src, dst: dst, srcDir: "/srv/a", dstDir: "/srv/b", names: names, move: c.move})
			samples := tr.waitResult(t)
			if len(samples) == 0 {
				t.Fatal("keine Meldung vor dem Ergebnis")
			}
			last := samples[len(samples)-1].p
			if last.current != "" {
				t.Errorf("letzte Meldung nennt %q, erwartet leer", last.current)
			}
			if last.totalFiles == 0 || last.doneFiles != last.totalFiles {
				t.Errorf("letzte Meldung: %d von %d Dateien, erwartet alle", last.doneFiles, last.totalFiles)
			}
			if tr.result == nil || len(tr.result.failures) != 0 {
				t.Errorf("Ergebnis: %+v", tr.result)
			}
		})
	}
}

// --- Test 3: 100-ms-Grenze ---

// TestCopyProgressThrottledTo100ms prüft: 500 Dateien ohne Verzögerung
// erzeugen nicht 500 Meldungen. Nach dem Erfassen liegen aufeinanderfolgende
// Meldungen mindestens ~100 ms auseinander (Toleranz 50 ms für Empfangs-
// verzögerung, auch unter -race: kommt die erste Meldung spät an, die
// nächste pünktlich, schrumpft der gemessene Abstand); Ausnahme ist der
// Endstand als letzte Meldung. Ohne Drosselung (jede fertige Datei meldet
// sofort) sind es hunderte Meldungen im Abstand von Mikrosekunden.
func TestCopyProgressThrottledTo100ms(t *testing.T) {
	srcMem, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
	names := flatSource(srcMem, 500)
	tr := startCopyTrace(t, copyRequest{src: srcMem, dst: dst, srcDir: "/srv/a", dstDir: "/srv/b", names: names})
	samples := tr.waitResult(t)
	duration := tr.resultAt.Sub(tr.startAt)

	// Nur Meldungen nach dem Erfassen; die letzte ist der Endstand
	var after []progressSample
	for _, s := range samples {
		if !s.p.scanning {
			after = append(after, s)
		}
	}
	if len(after) < 2 {
		t.Fatalf("%d Meldungen nach dem Erfassen, erwartet mindestens Beginn und Endstand", len(after))
	}
	body := after[:len(after)-1]
	for i := 1; i < len(body); i++ {
		if gap := body[i].at.Sub(body[i-1].at); gap < 50*time.Millisecond {
			t.Errorf("Meldungen %d und %d nur %v auseinander, erwartet etwa 100 ms", i-1, i, gap)
		}
	}
	// Obergrenze: eine Meldung zu Beginn, dann höchstens eine je ~50 ms
	if limit := 2 + int(duration/(50*time.Millisecond)); len(body) > limit {
		t.Errorf("%d Meldungen in %v, höchstens %d erwartet", len(body), duration, limit)
	}
	if last := after[len(after)-1].p; last.doneFiles != 500 || last.current != "" {
		t.Errorf("Endstand: %d Dateien, Name %q, erwartet 500 und leer", last.doneFiles, last.current)
	}
	if tr.result == nil || tr.result.files != 500 {
		t.Errorf("Ergebnis: %+v, erwartet 500 Dateien", tr.result)
	}
}

// --- Test 4: Nachzügler ---

// TestCopyProgressTrailingFlush prüft den Zeitgeber: Eine Datei wird kurz
// nach einer Meldung fertig, die andere hängt am Tor - es geschieht nichts
// mehr, das eine Meldung auslösen könnte. Trotzdem muss spätestens ~100 ms
// später (Toleranz 300 ms) eine Meldung mit doneFiles = 1 kommen. Ohne den
// Zeitgeber bliebe der alte Stand, bis die zweite Datei fertig ist.
func TestCopyProgressTrailingFlush(t *testing.T) {
	defer limitKeep()()
	copyParallel = 2

	srcMem, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
	srcMem.addFile("/srv/a/a1", "schnell", 0o644, copyTestTime)
	srcMem.addFile("/srv/a/b1", "haengt", 0o644, copyTestTime)
	gate := make(chan struct{})
	release := onceClose(gate)
	t.Cleanup(release)
	src := newGateFS(srcMem)
	src.gate = func(p string) <-chan struct{} {
		if p == "/srv/a/b1" {
			return gate
		}
		return nil
	}

	tr := startCopyTrace(t, copyRequest{src: src, dst: dst, srcDir: "/srv/a", dstDir: "/srv/b", names: []string{"a1", "b1"}})
	select {
	case p := <-src.blocked:
		if p != "/srv/a/b1" {
			t.Fatalf("am Tor wartet %q", p)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("b1 erreicht das Tor nicht")
	}
	// a1 ist fertig, sobald sein Leser geschlossen ist
	var closeA time.Time
	deadline := time.Now().Add(5 * time.Second)
	for {
		if at, ok := src.timeOf("close", "/srv/a/a1"); ok {
			closeA = at
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a1 wird nicht fertig")
		}
		time.Sleep(time.Millisecond)
	}
	s := tr.waitSamples(t, "Meldung mit doneFiles = 1 bei hängender zweiter Datei", 5*time.Second, func(s []progressSample) bool {
		for _, x := range s {
			if x.p.doneFiles >= 1 {
				return true
			}
		}
		return false
	})
	var got progressSample
	for _, x := range s {
		if x.p.doneFiles >= 1 {
			got = x
			break
		}
	}
	if lat := got.at.Sub(closeA); lat > copyProgressInterval+300*time.Millisecond {
		t.Errorf("Nachzügler kam %v nach dem Ende von a1, erwartet höchstens etwa %v", lat, copyProgressInterval)
	}
	if got.p.current != "/srv/a/b1" {
		t.Errorf("Nachzügler nennt %q, erwartet die noch hängende Datei /srv/a/b1", got.p.current)
	}
	release()
	final := tr.waitResult(t)
	if last := final[len(final)-1].p; last.doneFiles != 2 || last.current != "" {
		t.Errorf("Endstand: %d Dateien, Name %q, erwartet 2 und leer", last.doneFiles, last.current)
	}
}

// --- Test 5: Kein Zeitgeber nach dem Ergebnis ---

// TestCopyProgressNothingAfterResult prüft, dass nach dem Ergebnis kein
// Ereignis mehr kommt (kein Zeitgeber, der einen Stand nachreicht).
func TestCopyProgressNothingAfterResult(t *testing.T) {
	defer limitKeep()()
	copyParallel = 4
	srcMem, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
	names := flatSource(srcMem, 60)
	src := newGateFS(srcMem)
	src.delay = time.Millisecond
	tr := startCopyTrace(t, copyRequest{src: src, dst: dst, srcDir: "/srv/a", dstDir: "/srv/b", names: names})
	tr.waitResult(t)
	select {
	case ev := <-tr.late:
		t.Errorf("Ereignis nach dem Ergebnis: %+v", ev)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestCopyProgressClosedStaysClosed prüft closeProgress unmittelbar: Ein
// gestellter Zeitgeber wird angehalten (genau eine Meldung, der Endstand),
// und Nachzügler, die danach noch beginnActive/endActive/sendProgress
// aufrufen (z. B. ein spät endender Arbeiter), melden nichts mehr - weder
// sofort (force) noch über einen neuen Zeitgeber.
func TestCopyProgressClosedStaysClosed(t *testing.T) {
	events := make(chan copyEvent, 64)
	req := copyRequest{src: newMemFS("/srv/a"), dst: newMemFS("/srv/b"), srcDir: "/srv/a", dstDir: "/srv/b"}
	run, cancel := newCopyRun(context.Background(), req, events, make(chan copyConflictAnswer))
	defer cancel()

	run.sendProgress(true) // Beginn (setzt die Zeitsperre)
	run.endActive(run.beginActive("/srv/a/x"))
	// Innerhalb der Sperre: zurückgehalten, Zeitgeber gestellt
	run.closeProgress()
	run.closeProgress() // zweites Schließen ist harmlos
	var got []*copyProgress
	for len(events) > 0 {
		ev := <-events
		if ev.progress == nil {
			t.Fatalf("unerwartetes Ereignis %+v", ev)
		}
		got = append(got, ev.progress)
	}
	if len(got) != 2 {
		t.Fatalf("%d Meldungen bis zum Schließen, erwartet 2 (Beginn, Endstand)", len(got))
	}
	if got[1].current != "" {
		t.Errorf("Endstand nennt %q, erwartet leer", got[1].current)
	}

	// Nachzügler nach dem Schließen
	id := run.beginActive("/srv/a/spaet")
	run.sendProgress(true)
	run.sendProgress(false)
	run.endActive(id)
	run.sendProgress(false)
	select {
	case ev := <-events:
		t.Errorf("Meldung nach closeProgress: %+v", ev.progress)
	case <-time.After(300 * time.Millisecond):
	}
}

// --- Test 11: der Name wechselt, wenn die zuletzt begonnene Datei endet ---

// progressNext wartet auf die nächste Fortschrittsmeldung im Kanal (andere
// Ereignisse sind ein Fehler).
func progressNext(t *testing.T, events <-chan copyEvent, timeout time.Duration) (*copyProgress, bool) {
	t.Helper()
	select {
	case ev := <-events:
		if ev.progress == nil {
			t.Fatalf("unerwartetes Ereignis %+v", ev)
		}
		return ev.progress, true
	case <-time.After(timeout):
		return nil, false
	}
}

// TestCopyProgressEndActiveShowsRemainingFile prüft endActive unmittelbar:
// Zwei Dateien laufen, die zuletzt begonnene endet, die erste läuft weiter.
// Die Meldung muss danach (höchstens 100 ms plus Toleranz) die noch laufende
// Datei nennen - sowohl innerhalb der Zeitsperre (Zeitgeber) als auch
// danach (sofort). Endet auch die zweite, ist der Name leer. Ein doppeltes
// oder unbekanntes endActive ist harmlos. Gegenprobe: das alte endActive
// (meldete nur, wenn nichts mehr lief) meldet nie, der Dialog zeigte die
// fertige Datei weiter.
func TestCopyProgressEndActiveShowsRemainingFile(t *testing.T) {
	const tolerance = 500 * time.Millisecond
	for _, c := range []struct {
		name  string
		pause time.Duration
	}{
		{"innerhalb der Zeitsperre", 0},
		{"Zeitsperre abgelaufen", copyProgressInterval + 30*time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			events := make(chan copyEvent, 64)
			req := copyRequest{src: newMemFS("/srv/a"), dst: newMemFS("/srv/b"), srcDir: "/srv/a", dstDir: "/srv/b"}
			run, cancel := newCopyRun(context.Background(), req, events, make(chan copyConflictAnswer))
			defer cancel()
			defer run.closeProgress()

			run.sendProgress(true) // Beginn, setzt die Zeitsperre
			if _, ok := progressNext(t, events, time.Second); !ok {
				t.Fatal("keine Anfangsmeldung")
			}
			idA := run.beginActive("/srv/a/a")
			idB := run.beginActive("/srv/a/b")
			run.sendProgress(true)
			if p, ok := progressNext(t, events, time.Second); !ok || p.current != "/srv/a/b" {
				t.Fatalf("zwei laufende Dateien: Meldung %+v, erwartet die zuletzt begonnene /srv/a/b", p)
			}
			time.Sleep(c.pause)

			run.endActive(idB)
			start := time.Now()
			p, ok := progressNext(t, events, copyProgressInterval+tolerance)
			if !ok {
				t.Fatalf("keine Meldung %v nach dem Ende der zuletzt begonnenen Datei; /srv/a/a läuft noch", copyProgressInterval+tolerance)
			}
			if p.current != "/srv/a/a" {
				t.Errorf("Meldung nennt %q, erwartet die noch laufende /srv/a/a", p.current)
			}
			if late := time.Since(start); late > copyProgressInterval+tolerance {
				t.Errorf("Meldung kam erst nach %v", late)
			}

			// Doppeltes und unbekanntes Ende ändern nichts
			run.endActive(idB)
			run.endActive(987654)
			run.endActive(idA)
			var last *copyProgress
			deadline := time.After(copyProgressInterval + tolerance)
		collect:
			for {
				select {
				case ev := <-events:
					last = ev.progress
					if last != nil && last.current == "" {
						break collect
					}
				case <-deadline:
					break collect
				}
			}
			if last == nil || last.current != "" {
				t.Errorf("nach dem Ende der letzten Datei: Meldung %+v, erwartet ohne Namen", last)
			}
		})
	}
}

// TestCopyProgressNameFollowsRemainingFile prüft dasselbe über runCopy:
// zwei hängende Dateien (copyParallel = 2), erst die eine, dann die andere
// freigeben, in beiden Reihenfolgen. Welche Datei die zuletzt begonnene ist,
// hängt vom Zufall der Arbeiter ab - in einer der beiden Reihenfolgen endet
// sie zuerst. Nach der Freigabe muss innerhalb von 100 ms plus Toleranz eine
// Meldung die noch hängende Datei nennen, und danach nennt keine die fertige
// mehr (eine einzelne verspätete Meldung unmittelbar bei der Freigabe ist
// erlaubt). Gegenprobe: altes endActive.
func TestCopyProgressNameFollowsRemainingFile(t *testing.T) {
	for _, first := range []string{"a1", "b1"} {
		t.Run("zuerst "+first, func(t *testing.T) {
			defer limitKeep()()
			copyParallel = 2
			srcMem, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
			srcMem.addFile("/srv/a/a1", "eins", 0o644, copyTestTime)
			srcMem.addFile("/srv/a/b1", "zwei", 0o644, copyTestTime)
			gates := map[string]chan struct{}{"/srv/a/a1": make(chan struct{}), "/srv/a/b1": make(chan struct{})}
			releases := map[string]func(){}
			for p, ch := range gates {
				releases[p] = onceClose(ch)
				t.Cleanup(releases[p])
			}
			src := newGateFS(srcMem)
			src.gate = func(p string) <-chan struct{} { return gates[p] }

			tr := startCopyTrace(t, copyRequest{src: src, dst: dst, srcDir: "/srv/a", dstDir: "/srv/b", names: []string{"a1", "b1"}})
			for i := 0; i < 2; i++ {
				select {
				case <-src.blocked:
				case <-time.After(10 * time.Second):
					t.Fatalf("nur %d von 2 Lesern am Tor", i)
				}
			}
			// Ruhe: alle Zeitgeber der Anfangsphase sind durch
			time.Sleep(copyProgressInterval + 150*time.Millisecond)

			firstPath := "/srv/a/" + first
			otherPath := "/srv/a/b1"
			if first == "b1" {
				otherPath = "/srv/a/a1"
			}
			releaseAt := time.Now()
			releases[firstPath]()
			var gotAt time.Time
			tr.waitSamples(t, "Meldung mit der noch laufenden Datei "+otherPath, copyProgressInterval+900*time.Millisecond, func(s []progressSample) bool {
				for _, x := range s {
					if !x.at.Before(releaseAt) && x.p.current == otherPath {
						gotAt = x.at
						return true
					}
				}
				return false
			})
			// Danach nennt keine Meldung mehr die fertige Datei
			time.Sleep(copyProgressInterval + 100*time.Millisecond)
			for i, x := range tr.snapshot() {
				if x.at.After(gotAt) && x.p.current == firstPath {
					t.Errorf("Meldung %d nennt %q, die längst fertig ist", i, firstPath)
				}
			}
			releases[otherPath]()
			final := tr.waitResult(t)
			if last := final[len(final)-1].p; last.current != "" || last.doneFiles != 2 {
				t.Errorf("Endstand: %d Dateien, Name %q, erwartet 2 und leer", last.doneFiles, last.current)
			}
		})
	}
}

// --- Test 10: Erfassen und Zeitgeber (Race) ---

// scanDelayFS verzögert ReadDir eines einzigen Verzeichnisses (Quelle, die
// das Erfassen in die Länge zieht, ohne dass etwas hängt).
type scanDelayFS struct {
	*memFS
	delayPath string
	delay     time.Duration
}

func (f *scanDelayFS) ReadDir(p string) ([]os.FileInfo, error) {
	if p == f.delayPath {
		time.Sleep(f.delay)
	}
	return f.memFS.ReadDir(p)
}

// scanTree legt unter /srv/a/t n Dateien und ein leeres Unterverzeichnis s an.
func scanTree(m *memFS, n int) {
	for i := 0; i < n; i++ {
		m.addFile(fmt.Sprintf("/srv/a/t/f%04d", i), "x", 0o644, copyTestTime)
	}
	m.addDir("/srv/a/t/s", 0o755)
}

// TestCopyScanProgressFlag prüft setScanning und die Meldungen beim
// Erfassen (ein Lauf, 1500 Dateien in 5 Verzeichnissen, ein Verzeichnis
// braucht 130 ms): Meldungen mit scanning = true kommen nur VOR denen mit
// scanning = false, die Zahl der gefundenen Dateien wächst dabei nur, am
// Ende steht scanning = false, alle Dateien sind erfasst und kopiert.
// Gegenprobe: ein setScanning(false), das nie ankommt (oder nie true setzt),
// lässt den Dialog ewig "erfasse ..." zeigen bzw. nie.
func TestCopyScanProgressFlag(t *testing.T) {
	srcMem, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
	for d := 0; d < 5; d++ {
		for i := 0; i < 300; i++ {
			srcMem.addFile(fmt.Sprintf("/srv/a/t/d%d/f%04d", d, i), "x", 0o644, copyTestTime)
		}
	}
	src := &scanDelayFS{memFS: srcMem, delayPath: "/srv/a/t/d4", delay: 130 * time.Millisecond}
	tr := startCopyTrace(t, copyRequest{src: src, dst: dst, srcDir: "/srv/a", dstDir: "/srv/b", names: []string{"t"}})
	samples := tr.waitResult(t)

	scanning, afterScan := 0, false
	prevFiles := 0
	for i, s := range samples {
		switch {
		case s.p.scanning && afterScan:
			t.Errorf("Meldung %d: scanning = true NACH einer Meldung mit scanning = false", i)
		case s.p.scanning:
			scanning++
			if s.p.totalFiles < prevFiles {
				t.Errorf("Meldung %d: gefundene Dateien sinken von %d auf %d", i, prevFiles, s.p.totalFiles)
			}
			prevFiles = s.p.totalFiles
		default:
			afterScan = true
		}
	}
	if scanning == 0 {
		t.Error("keine Meldung mit scanning = true (Test prüft nichts)")
	}
	if !afterScan {
		t.Error("nie scanning = false gemeldet")
	}
	if last := samples[len(samples)-1].p; last.scanning || last.totalFiles != 1500 || last.doneFiles != 1500 {
		t.Errorf("Endstand: scanning=%v, %d von %d Dateien, erwartet false, 1500 von 1500", last.scanning, last.doneFiles, last.totalFiles)
	}
	if tr.result == nil || tr.result.files != 1500 || len(tr.result.failures) != 0 {
		t.Errorf("Ergebnis: %+v, erwartet 1500 Dateien ohne Fehler", tr.result)
	}
}

// TestCopyScanTimerRace lässt viele Läufe gleichzeitig so enden, dass der
// Nachhol-Zeitgeber der Erfassungsmeldungen (countScanned -> flushProgress)
// nahe am Ende des Erfassens feuert, wo runCopy scanning zurücksetzt. Gilt
// scanning als geschützt (setScanning unter r.mu), meldet -race nichts;
// schriebe runCopy das Feld ohne Sperre, läge zwischen dem Ende von assemble
// und dem nächsten Sperrgriff (sendProgress) ein Zeitfenster von wenigen
// Mikrosekunden, in dem der Zeitgeber das Feld liest. Der Test streut die
// Dauer des Erfassens zwischen 95 und 101 ms über 3 x 40 Läufe (je Lauf
// 100 ms Zeitgeber), um dieses Fenster zu treffen - die Gegenprobe ist
// zeitabhängig: Ein um 20 Mikrosekunden aufgeweitetes Fenster (Gegenprobe
// mit time.Sleep nach dem ungeschützten Schreiben) trifft der Test sicher,
// das echte Fenster von etwa einer Mikrosekunde in 5 Versuchen nicht. Ohne
// -race prüft der Test nur, dass alle Läufe fertig werden.
func TestCopyScanTimerRace(t *testing.T) {
	const rounds, perRound = 3, 40
	type outcome struct {
		files int
		err   string
	}
	for round := 0; round < rounds; round++ {
		results := make(chan outcome, perRound)
		var wg sync.WaitGroup
		for k := 0; k < perRound; k++ {
			delay := 95*time.Millisecond + time.Duration(k)*150*time.Microsecond + time.Duration(round)*50*time.Microsecond
			wg.Add(1)
			go func() {
				defer wg.Done()
				srcMem, dst := newMemFS("/srv/a"), newMemFS("/srv/b")
				scanTree(srcMem, 200)
				src := &scanDelayFS{memFS: srcMem, delayPath: "/srv/a/t/s", delay: delay}
				events := make(chan copyEvent, 8192)
				go runCopy(context.Background(), copyRequest{src: src, dst: dst, srcDir: "/srv/a", dstDir: "/srv/b", names: []string{"t"}}, events, make(chan copyConflictAnswer))
				timeout := time.After(20 * time.Second)
				for {
					select {
					case ev := <-events:
						if ev.result != nil {
							results <- outcome{files: ev.result.files}
							return
						}
					case <-timeout:
						results <- outcome{err: "kein Ergebnis"}
						return
					}
				}
			}()
		}
		wg.Wait()
		close(results)
		for r := range results {
			if r.err != "" || r.files != 200 {
				t.Errorf("Lauf: %d Dateien, Fehler %q, erwartet 200", r.files, r.err)
			}
		}
	}
}
