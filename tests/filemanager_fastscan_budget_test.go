// Paket main - Tests: Fehlversuche des find-Schnellwegs zählen, Neuverbinden mit neuem Versuch (Build 92)
//
// Prüft filemanager_fastscan_budget.go und seine Verdrahtung in runTreeList,
// fastScan und inheritFastScanOff (Fakes statt echtem SSH; der echte Server
// steht in filemanager_sftpfs_budget_test.go):
//   - Ein Fehlversuch (Leerlauf, Zeitlimit, hängender Befehl nach Esc) bei
//     antwortender Verbindung zählt 1; die neue Verbindung darf find wieder
//     versuchen (gleiches Budget, Zähler 1). Der zweite Fehlversuch schaltet
//     find bis Sitzungsende ab (fastScanMaxFailures = 2).
//   - Ein Netzabriss (Lebendprüfung scheitert oder bleibt ohne Antwort) zählt
//     nicht als Fehlversuch, aber getrennt: drei Netzabrisse
//     (fastScanMaxLiveDrops) schalten ebenfalls ab. Die Zähler bleiben getrennt.
//   - Kein Prüfer oder errLiveCheckUnavailable zählt als Fehlversuch (unklar);
//     ebenso ein Fehler NACH der eigenen Trennung (AbortTreeList).
//   - Die Lebendprüfung hält nichts auf: weder die Rückkehr nach Leerlauf noch
//     Esc noch das Trennen nach der Schonfrist.
//   - Esc allein zählt nie; ein Lauf zählt höchstens einmal; das Neuverbinden
//     wartet auf ausstehende Bewertungen (waitPending).
//
// Die Hintergrund-Goroutinen (Lebendprüfung, Bewertung, Esc-Wächter) laufen
// über das Testende hinaus; budgetSetup wartet im Aufräumen auf sie, bevor die
// Paketvariablen zurückgesetzt werden (sonst Datenrennen unter -race).
//
// @author Kurt Ingwer
// @date   2026-11-30 13:03
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --- Hilfen: Paketvariablen, Hintergrund, Protokoll ---

// budgetKeepVars merkt die Grenzen des Zählers und die Variablen des
// Schnellwegs; der Rückgabewert stellt alles wieder her. Hinweis zu -race:
// fastScanLiveTimeout liest jede Lebendprüfung im Hintergrund. Eine Prüfung, die
// nie bewertet und von keinem Test abgewartet wird, hätte keine Ordnung zu einem
// späteren Schreiben der Variable. Deshalb prüfen Tests mit Esc ohne Fehlversuch
// nur mit Fakes ohne Prüfer (budgetAbortPlain); alle anderen Prüfungen werden
// bewertet (budgetSetup wartet darauf) oder per done abgewartet.
func budgetKeepVars() func() {
	maxFail, maxDrops, live := fastScanMaxFailures, fastScanMaxLiveDrops, fastScanLiveTimeout
	restore := fastKeepVars()
	return func() {
		fastScanMaxFailures, fastScanMaxLiveDrops, fastScanLiveTimeout = maxFail, maxDrops, live
		restore()
	}
}

// budgetSeen sind die Budgets der laufenden Tests (Fakes und echte sftpFS);
// budgetSetup wartet im Aufräumen auf ihre ausstehenden Bewertungen. Das gibt
// dem Rennen-Wächter die Reihenfolge zwischen den Lesern der Paketvariablen im
// Hintergrund (Bewertung) und dem Zurückschreiben der Variablen.
var (
	budgetSeenMu sync.Mutex
	budgetSeen   []*fastScanBudget
)

// budgetNote merkt ein Budget für das Aufräumen von budgetSetup.
func budgetNote(b *fastScanBudget) {
	if b == nil {
		return
	}
	budgetSeenMu.Lock()
	budgetSeen = append(budgetSeen, b)
	budgetSeenMu.Unlock()
}

// Namen der Hintergrund-Goroutinen, die ein Lauf hinterlässt
const (
	budgetMarkTree  = "runTreeList.func"
	budgetMarkProbe = "startLiveProbe.func"
	budgetMarkJudge = "fastScanFailed.func"
)

// budgetBackgroundCount zählt die Goroutinen, in deren Stack eine der Marken steht.
func budgetBackgroundCount(marks ...string) int {
	n := 0
	for _, m := range marks {
		n += sftpGoroutinesIn(m)
	}
	return n
}

// budgetAllMarks sind alle Hintergrund-Goroutinen des Schnellwegs.
var budgetAllMarks = []string{budgetMarkTree, budgetMarkProbe, budgetMarkJudge}

// budgetSetup sichert die Paketvariablen und wartet im Aufräumen, bis alle
// Hintergrund-Goroutinen des Schnellwegs zu Ende sind, BEVOR die Variablen
// zurückgeschrieben werden. Zuerst aufrufen: t.Cleanup läuft rückwärts, alle
// später angemeldeten Aufräumer (Gatter öffnen, Fakes freigeben) laufen davor.
func budgetSetup(t *testing.T) {
	t.Helper()
	// Reste vorheriger Tests abwarten, damit der Ausgangsstand sauber ist
	sftpWaitUntil(5*time.Second, func() bool { return budgetBackgroundCount(budgetAllMarks...) == 0 })
	baseline := budgetBackgroundCount(budgetAllMarks...)
	restore := budgetKeepVars()
	budgetSeenMu.Lock()
	budgetSeen = nil
	budgetSeenMu.Unlock()
	t.Cleanup(func() {
		if !sftpWaitUntil(10*time.Second, func() bool { return budgetBackgroundCount(budgetAllMarks...) <= baseline }) {
			t.Logf("Hintergrund-Goroutinen noch aktiv: %d (vorher %d)", budgetBackgroundCount(budgetAllMarks...), baseline)
		}
		// Reihenfolge herstellen: jede Bewertung sperrt das Budget nach dem
		// Lesen der Grenzen (finish), das Warten sperrt es danach selbst
		budgetSeenMu.Lock()
		seen := append([]*fastScanBudget(nil), budgetSeen...)
		budgetSeenMu.Unlock()
		for _, b := range seen {
			b.waitPending()
		}
		restore()
	})
}

// budgetWaitQuiet wartet, bis keine Goroutine mit den Marken mehr läuft
// (über den Stand base hinaus); danach steht fest, dass kein Hintergrund
// mehr zählen kann.
func budgetWaitQuiet(t *testing.T, base int, marks ...string) {
	t.Helper()
	if !sftpWaitUntil(10*time.Second, func() bool { return budgetBackgroundCount(marks...) <= base }) {
		t.Fatalf("Hintergrund nach 10 s nicht zu Ende: %d Goroutine(n) (vorher %d)", budgetBackgroundCount(marks...), base)
	}
}

// budgetLog sammelt das Protokoll eines Laufs; auch nach dem Ende von runCopy
// kommen noch Zeilen (Bewertung im Hintergrund), deshalb mit Warten.
type budgetLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *budgetLog) add(s string) {
	l.mu.Lock()
	l.lines = append(l.lines, s)
	l.mu.Unlock()
}

// text liefert alle bisherigen Zeilen.
func (l *budgetLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// has meldet, ob eine Zeile den Text enthält.
func (l *budgetLog) has(sub string) bool { return strings.Contains(l.text(), sub) }

// waitFor wartet bis zu limit auf eine Zeile mit dem Text.
func (l *budgetLog) waitFor(sub string, limit time.Duration) bool {
	return sftpWaitUntil(limit, func() bool { return l.has(sub) })
}

// budgetOutcome ist das beobachtbare Ergebnis eines Kopierlaufs.
type budgetOutcome struct {
	snap      map[string]string
	failures  []string
	failErrs  []error
	cancelled bool
}

// budgetRun führt runCopy von /home/a/projekt nach /srv/b aus (wie fastRunReq),
// schreibt das Protokoll in lg und wartet höchstens limit auf das Ergebnis.
func budgetRun(t *testing.T, ctx context.Context, src remoteFS, lg *budgetLog, limit time.Duration) budgetOutcome {
	t.Helper()
	out, ok := budgetRunErr(t, ctx, src, lg, limit)
	if !ok {
		t.FailNow()
	}
	return out
}

// budgetRunErr wie budgetRun, aber ohne t.Fatal und damit aus jeder Goroutine
// nutzbar (t.FailNow in einer fremden Goroutine beendet nur diese, ohne den Test
// sauber zu beenden): Hängt der Lauf, meldet es t.Errorf und liefert ok = false;
// der Aufrufer kehrt dann zurück.
func budgetRunErr(t *testing.T, ctx context.Context, src remoteFS, lg *budgetLog, limit time.Duration) (budgetOutcome, bool) {
	t.Helper()
	dst := &fastDst{memFS: newMemFS("/srv/b")}
	req := copyRequest{
		src: src, dst: dst, srcDir: "/home/a", dstDir: "/srv/b", names: []string{"projekt"},
		logf: func(format string, args ...interface{}) { lg.add(fmt.Sprintf(format, args...)) },
	}
	events := make(chan copyEvent, 256)
	answers := make(chan copyConflictAnswer, 1)
	go runCopy(ctx, req, events, answers)
	timeout := time.After(limit)
	var res *copyResult
	for res == nil {
		select {
		case ev := <-events:
			switch {
			case ev.result != nil:
				res = ev.result
			case ev.conflict != "":
				t.Errorf("unerwartete Rückfrage für %s", ev.conflict)
				answers <- copyAnswerAbort
			}
		case <-timeout:
			t.Errorf("runCopy hängt (mehr als %v)", limit)
			return budgetOutcome{}, false
		}
	}
	out := budgetOutcome{snap: fastSnapshot(t, dst.mem()), cancelled: res.cancelled}
	for _, f := range res.failures {
		out.failures = append(out.failures, f.path+" | "+f.err.Error())
		out.failErrs = append(out.failErrs, f.err)
	}
	return out, true
}

// budgetWantFull prüft: vollständig wie die Referenz, ohne Fehler, ohne Abbruch.
func budgetWantFull(t *testing.T, label string, o budgetOutcome, ref fastOutcome) {
	t.Helper()
	if len(o.failures) != 0 || o.cancelled {
		t.Errorf("%s: Fehler %q, abgebrochen %v", label, o.failures, o.cancelled)
	}
	if !reflect.DeepEqual(o.snap, ref.snap) {
		t.Errorf("%s: Zielbaum weicht von der Referenz ab\n erhalten: %v\n erwartet: %v", label, o.snap, ref.snap)
	}
}

// budgetWaitCounts wartet, bis die Bewertung gezählt hat, und prüft dann
// beide Zähler genau.
func budgetWaitCounts(t *testing.T, b *fastScanBudget, fails, drops int) {
	t.Helper()
	sftpWaitUntil(5*time.Second, func() bool { return b.failureCount()+b.liveDropCount() >= fails+drops })
	if b.failureCount() != fails || b.liveDropCount() != drops {
		t.Fatalf("Zähler: %d Fehlversuche, %d Netzabrisse; erwartet %d und %d", b.failureCount(), b.liveDropCount(), fails, drops)
	}
}

// --- Fakes ---

// budgetGate hält eine Antwort zurück, bis es geöffnet wird (oder der Test endet).
type budgetGate struct {
	ch   chan struct{}
	once sync.Once
}

func newBudgetGate(t *testing.T) *budgetGate {
	g := &budgetGate{ch: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *budgetGate) open() { g.once.Do(func() { close(g.ch) }) }

// answer liefert einen Prüfer, der bis zum Öffnen blockiert und dann err meldet.
func (g *budgetGate) answer(err error) func() error {
	return func() error {
		<-g.ch
		return err
	}
}

// budgetBase ist eine find-Quelle mit abschaltbarem Schnellweg und Budget
// (wie sftpFS), ohne Lebendprüfung (= "nicht prüfbar"). hang: der Leser ignoriert
// Kontext und Close bis release.
type budgetBase struct {
	*fastFS
	off     atomic.Bool
	lists   atomic.Int32
	budget  atomic.Pointer[fastScanBudget]
	hang    bool
	release chan struct{}
	once    sync.Once
	// cfgMu schützt delay, onList und hang gegen Datenrennen zwischen zwei
	// Läufen derselben Verbindung (ListTree liest sie unter der Sperre,
	// configure schreibt unter ihr); nur so sieht der Rennen-Wächter die
	// Reihenfolge zwischen dem Hintergrund des einen und dem nächsten Lauf
	cfgMu sync.Mutex
	// exits zählt die Aufrufe von ListTree, deren Hintergrund (Lesen, wait)
	// noch nicht zu Ende ist; settle wartet darauf (Ordnung für -race)
	exits sync.WaitGroup
}

// settle gibt alles Hängende frei und wartet, bis der Hintergrund jedes
// ListTree-Aufrufs zu Ende ist: Er hat die Paketvariablen (Grenzen) dann
// längst gelesen, bevor sie zurückgeschrieben werden.
func (b *budgetBase) settle(t *testing.T) {
	b.releaseAll()
	done := make(chan struct{})
	go func() { b.exits.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Logf("Hintergrund von ListTree endet nicht")
	}
}

// configure ändert delay, onList oder hang zwischen zwei Läufen.
func (b *budgetBase) configure(change func()) {
	b.cfgMu.Lock()
	defer b.cfgMu.Unlock()
	change()
}

func newBudgetBase(t *testing.T) *budgetBase {
	b := &budgetBase{fastFS: fastSource(), release: make(chan struct{})}
	t.Cleanup(func() { b.settle(t) })
	return b
}

// releaseAll gibt alles Hängende frei.
func (b *budgetBase) releaseAll() { b.once.Do(func() { close(b.release) }) }

func (b *budgetBase) disableFastScanForSession() { b.off.Store(true) }
func (b *budgetBase) fastScanDisabled() bool     { return b.off.Load() }

func (b *budgetBase) scanFailureBudget() *fastScanBudget {
	if cur := b.budget.Load(); cur != nil {
		return cur
	}
	if b.budget.CompareAndSwap(nil, &fastScanBudget{}) {
		budgetNote(b.budget.Load())
	}
	return b.budget.Load()
}

func (b *budgetBase) adoptScanFailureBudget(x *fastScanBudget) {
	if x != nil {
		b.budget.Store(x)
		budgetNote(x)
	}
}

func (b *budgetBase) ListTree(ctx context.Context, starts []string, maxDepth int) (io.ReadCloser, func() error, error) {
	b.lists.Add(1)
	b.cfgMu.Lock()
	defer b.cfgMu.Unlock()
	var once sync.Once
	exit := func() { once.Do(b.exits.Done) }
	if b.hang {
		if b.onList != nil {
			b.onList()
		}
		b.exits.Add(1)
		wait := func() error {
			<-b.release
			exit()
			return io.ErrClosedPipe
		}
		return &fastHangReader{release: b.release, left: exit}, wait, nil
	}
	rd, wait, err := b.fastFS.ListTree(ctx, starts, maxDepth)
	if err != nil {
		return rd, wait, err
	}
	b.exits.Add(1)
	return rd, func() error {
		defer exit()
		return wait()
	}, nil
}

// budgetFS ist budgetBase mit Lebendprüfung; live nil = Verbindung antwortet.
type budgetFS struct {
	*budgetBase
	live      func() error
	liveCalls atomic.Int32
}

func newBudgetFS(t *testing.T, live func() error) *budgetFS {
	return &budgetFS{budgetBase: newBudgetBase(t), live: live}
}

func (f *budgetFS) checkConnectionAlive() error {
	f.liveCalls.Add(1)
	if f.live == nil {
		return nil
	}
	return f.live()
}

// budgetAbortFS ist budgetFS mit trennbarem Kanal (AbortTreeList gibt frei).
type budgetAbortFS struct {
	*budgetFS
	aborts atomic.Int32
}

func newBudgetAbortFS(t *testing.T, live func() error) *budgetAbortFS {
	return &budgetAbortFS{budgetFS: newBudgetFS(t, live)}
}

func (a *budgetAbortFS) AbortTreeList() {
	a.aborts.Add(1)
	a.releaseAll()
}

// budgetAbortPlain ist eine trennbare Quelle OHNE Lebendprüfung (budgetBase mit
// AbortTreeList): Die Bewertung ist sofort "unklar", es entstehen keine
// Hintergrund-Goroutinen der Prüfung.
type budgetAbortPlain struct {
	*budgetBase
	aborts atomic.Int32
}

func newBudgetAbortPlain(t *testing.T) *budgetAbortPlain {
	return &budgetAbortPlain{budgetBase: newBudgetBase(t)}
}

func (a *budgetAbortPlain) AbortTreeList() {
	a.aborts.Add(1)
	a.releaseAll()
}

// budgetStall führt einen Lauf aus, in dem find hängt (Leerlauf), und prüft:
// find wurde genau einmal versucht, danach vollständig per SFTP.
func budgetStall(t *testing.T, label string, conn *budgetFS, ref fastOutcome) *budgetLog {
	t.Helper()
	conn.delay = time.Minute
	lg := &budgetLog{}
	o := budgetRun(t, context.Background(), conn, lg, 5*time.Second)
	budgetWantFull(t, label, o, ref)
	if n := conn.lists.Load(); n != 1 {
		t.Fatalf("%s: ListTree %d-mal, erwartet 1 (find nicht versucht)", label, n)
	}
	if !conn.fastScanDisabled() {
		t.Errorf("%s: Schnellweg der Verbindung nicht abgeschaltet; Protokoll %q", label, lg.text())
	}
	return lg
}

// budgetFindRun führt einen Lauf gegen eine gesunde Quelle aus und prüft, dass
// find genutzt wurde (ListTree-Zähler danach = wantLists, Protokoll "über find (").
func budgetFindRun(t *testing.T, label string, lister remoteFS, conn *budgetBase, ref fastOutcome, wantLists int32) {
	t.Helper()
	lg := &budgetLog{}
	o := budgetRun(t, context.Background(), lister, lg, 5*time.Second)
	budgetWantFull(t, label, o, ref)
	if n := conn.lists.Load(); n != wantLists {
		t.Errorf("%s: ListTree %d-mal, erwartet %d; Protokoll %q", label, n, wantLists, lg.text())
	}
	if !lg.has("Erfassen über find (") {
		t.Errorf("%s: find nicht genutzt; Protokoll %q", label, lg.text())
	}
}

// budgetTight verkürzt die Zeiten: Leerlauf 80 ms, Schonfrist 200 ms.
func budgetTight() {
	fastScanIdleTimeout = 80 * time.Millisecond
	fastScanAbortGrace = 200 * time.Millisecond
}

var errBudgetDead = errors.New("use of closed network connection")

// --- Grundlagen: Grenzen, exhausted, classify, startLiveProbe ---

// TestFastBudgetLimitsAsAgreed - Die vereinbarten Grenzen (Nutzerwunsch
// 2026-11-16): 2 Fehlversuche, 3 Netzabrisse; die Lebendprüfung ist kürzer
// als die Schonfrist, damit ihr Ergebnis vor dem Trennen feststeht.
func TestFastBudgetLimitsAsAgreed(t *testing.T) {
	if fastScanMaxFailures != 2 {
		t.Errorf("fastScanMaxFailures = %d, vereinbart 2", fastScanMaxFailures)
	}
	if fastScanMaxLiveDrops != 3 {
		t.Errorf("fastScanMaxLiveDrops = %d, vereinbart 3", fastScanMaxLiveDrops)
	}
	if fastScanLiveTimeout >= fastScanAbortGrace {
		t.Errorf("fastScanLiveTimeout %v nicht kürzer als fastScanAbortGrace %v", fastScanLiveTimeout, fastScanAbortGrace)
	}
}

// TestFastBudgetExhausted - exhausted() ist wahr ab 2 Fehlversuchen ODER ab
// 3 Netzabrissen; die Zähler werden nicht addiert (Randfälle: genau an der
// Grenze und eins darunter, gemischt).
func TestFastBudgetExhausted(t *testing.T) {
	budgetSetup(t)
	cases := []struct {
		fails, drops int
		want         bool
	}{
		{0, 0, false}, {1, 0, false}, {2, 0, true}, {3, 0, true},
		{0, 1, false}, {0, 2, false}, {0, 3, true}, {0, 4, true},
		{1, 2, false}, {1, 1, false}, {2, 2, true}, {1, 3, true},
	}
	for _, c := range cases {
		b := &fastScanBudget{}
		for i := 0; i < c.fails; i++ {
			b.countFailure()
		}
		for i := 0; i < c.drops; i++ {
			b.countLiveDrop()
		}
		if got := b.exhausted(); got != c.want {
			t.Errorf("%d Fehlversuche, %d Netzabrisse: exhausted = %v, erwartet %v", c.fails, c.drops, got, c.want)
		}
		if b.failureCount() != c.fails || b.liveDropCount() != c.drops {
			t.Errorf("Zähler vermischt: %d/%d statt %d/%d", b.failureCount(), b.liveDropCount(), c.fails, c.drops)
		}
	}
	// Die Zählfunktionen liefern den neuen Stand
	b := &fastScanBudget{}
	if b.countFailure() != 1 || b.countFailure() != 2 || b.countLiveDrop() != 1 {
		t.Error("countFailure/countLiveDrop liefern nicht den neuen Stand")
	}
	// Die Grenzen sind Variablen: eine höhere Grenze gilt sofort
	fastScanMaxFailures = 3
	if b.exhausted() {
		t.Error("2 Fehlversuche bei Grenze 3 gelten als erschöpft")
	}
}

// TestFastBudgetClassifyLiveCheck - Die Bewertung der Antwort: nil = lebt
// (auch nach eigener Trennung), nicht prüfbar und Fehler nach eigener Trennung
// = unklar (zählt), jeder andere Fehler = tot (Netzabriss).
func TestFastBudgetClassifyLiveCheck(t *testing.T) {
	wrapped := fmt.Errorf("prüfen: %w", errLiveCheckUnavailable)
	cases := []struct {
		name    string
		err     error
		aborted bool
		want    liveVerdict
	}{
		{"Antwort", nil, false, liveAlive},
		{"Antwort nach eigener Trennung", nil, true, liveAlive},
		{"Fehler", errBudgetDead, false, liveDead},
		{"EOF", io.EOF, false, liveDead},
		{"verloren", errConnectionLost, false, liveDead},
		{"Fehler nach eigener Trennung", errBudgetDead, true, liveUnknown},
		{"nicht prüfbar", errLiveCheckUnavailable, false, liveUnknown},
		{"nicht prüfbar, verpackt", wrapped, false, liveUnknown},
		{"nicht prüfbar nach Trennung", errLiveCheckUnavailable, true, liveUnknown},
	}
	for _, c := range cases {
		if got := classifyLiveCheck(c.err, c.aborted); got != c.want {
			t.Errorf("%s: %v, erwartet %v", c.name, got, c.want)
		}
	}
}

// TestFastBudgetStartLiveProbe - startLiveProbe: ohne Prüfer sofort "unklar"
// (done schon geschlossen); mit Prüfer: Antwort = lebt, Fehler = tot, keine
// Antwort binnen Frist = tot (der Prüfer darf ewig hängen); Trennung während der
// Prüfung macht ein späteres Ergebnis unklar (Angriff/Randfall: eigene
// Trennung sieht wie ein Netzabriss aus).
func TestFastBudgetStartLiveProbe(t *testing.T) {
	budgetSetup(t)
	fastScanLiveTimeout = 150 * time.Millisecond
	waitDone := func(p *liveProbe) {
		t.Helper()
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			t.Fatal("Lebendprüfung endet nicht")
		}
	}
	t.Run("ohne Prüfer", func(t *testing.T) {
		p := startLiveProbe(newBudgetBase(t))
		select {
		case <-p.done:
		default:
			t.Fatal("done nicht sofort geschlossen")
		}
		if p.verdict != liveUnknown {
			t.Errorf("Ergebnis %v, erwartet unklar", p.verdict)
		}
	})
	t.Run("nil-Quelle", func(t *testing.T) {
		p := startLiveProbe(nil)
		waitDone(p)
		if p.verdict != liveUnknown {
			t.Errorf("Ergebnis %v, erwartet unklar", p.verdict)
		}
	})
	t.Run("Antwort", func(t *testing.T) {
		p := startLiveProbe(newBudgetFS(t, nil))
		waitDone(p)
		if p.verdict != liveAlive {
			t.Errorf("Ergebnis %v, erwartet lebt", p.verdict)
		}
	})
	t.Run("Fehler", func(t *testing.T) {
		p := startLiveProbe(newBudgetFS(t, func() error { return errBudgetDead }))
		waitDone(p)
		if p.verdict != liveDead {
			t.Errorf("Ergebnis %v, erwartet tot", p.verdict)
		}
	})
	t.Run("keine Antwort", func(t *testing.T) {
		g := newBudgetGate(t)
		start := time.Now()
		p := startLiveProbe(newBudgetFS(t, g.answer(nil)))
		waitDone(p)
		if p.verdict != liveDead {
			t.Errorf("Ergebnis %v, erwartet tot", p.verdict)
		}
		if el := time.Since(start); el < fastScanLiveTimeout*8/10 || el > 3*time.Second {
			t.Errorf("Frist %v, erwartet etwa %v", el, fastScanLiveTimeout)
		}
	})
	t.Run("Fehler nach eigener Trennung", func(t *testing.T) {
		g := newBudgetGate(t)
		p := startLiveProbe(newBudgetFS(t, g.answer(errBudgetDead)))
		p.aborted.Store(true)
		g.open()
		waitDone(p)
		if p.verdict != liveUnknown {
			t.Errorf("Ergebnis %v, erwartet unklar", p.verdict)
		}
	})
	t.Run("keine Antwort nach eigener Trennung", func(t *testing.T) {
		g := newBudgetGate(t)
		p := startLiveProbe(newBudgetFS(t, g.answer(nil)))
		p.aborted.Store(true)
		waitDone(p)
		if p.verdict != liveUnknown {
			t.Errorf("Ergebnis %v, erwartet unklar", p.verdict)
		}
	})
}

// TestFastBudgetTrackAndWaitPending - waitPending kehrt ohne Bewertung sofort
// zurück und wartet sonst, bis jede angemeldete Bewertung fertig ist (mehrere,
// in beliebiger Reihenfolge fertig).
func TestFastBudgetTrackAndWaitPending(t *testing.T) {
	b := &fastScanBudget{}
	waiter := func() chan struct{} {
		done := make(chan struct{})
		go func() { b.waitPending(); close(done) }()
		return done
	}
	select {
	case <-waiter():
	case <-time.After(5 * time.Second):
		t.Fatal("waitPending ohne Bewertung blockiert")
	}
	f1, f2 := b.track(), b.track()
	w := waiter()
	f2()
	var early atomic.Bool
	select {
	case <-w:
		early.Store(true)
	default:
	}
	// Dem Wartenden eine Gelegenheit geben, fälschlich früh zurückzukehren
	for i := 0; i < 50 && !early.Load(); i++ {
		time.Sleep(time.Millisecond)
		select {
		case <-w:
			early.Store(true)
		default:
		}
	}
	if early.Load() {
		t.Error("waitPending kehrte zurück, obwohl eine Bewertung noch aussteht")
	}
	f1()
	select {
	case <-w:
	case <-time.After(5 * time.Second):
		t.Fatal("waitPending kehrt nach dem Ende aller Bewertungen nicht zurück")
	}
	b.mu.Lock()
	left := len(b.pending)
	b.mu.Unlock()
	if left != 0 {
		t.Errorf("%d Bewertung(en) bleiben angemeldet", left)
	}
}

// --- 1. bis 4. Zählen und Neuverbinden ---

// TestFastBudgetRetryAfterFirstFailure - Fall 1: Leerlauf bei antwortender
// Verbindung zählt 1 (Protokoll "Fehlversuch 1 von 2 ... neuer Versuch"); die
// Verbindung selbst ist aus, der Lauf geht vollständig per SFTP weiter. Nach
// inheritFastScanOff ist die NEUE Verbindung nicht abgeschaltet, trägt dasselbe
// Budget und ruft ListTree wieder auf (Weg find). Gegenprobe: ein
// inheritFastScanOff, das den Schalter kopiert, schaltet die neue Verbindung ab.
func TestFastBudgetRetryAfterFirstFailure(t *testing.T) {
	budgetSetup(t)
	budgetTight()
	ref := fastRefOutcome(t)
	a := newBudgetFS(t, nil)
	lg1 := budgetStall(t, "erste Verbindung", a, ref)
	budget := a.scanFailureBudget()
	budgetWaitCounts(t, budget, 1, 0)
	if !lg1.waitFor("Fehlversuch 1 von 2", 5*time.Second) {
		t.Fatalf("Protokoll ohne 'Fehlversuch 1 von 2': %q", lg1.text())
	}
	for _, want := range []string{"Verbindung antwortet", "nach dem Neuverbinden neuer Versuch", "SFTP ab jetzt für diese Verbindung", "idle timeout"} {
		if !lg1.has(want) {
			t.Errorf("Protokoll ohne %q: %q", want, lg1.text())
		}
	}
	if lg1.has("bis Sitzungsende") {
		t.Errorf("Protokoll meldet 'bis Sitzungsende' schon beim ersten Fehlversuch: %q", lg1.text())
	}

	fresh := newBudgetFS(t, nil)
	inheritFastScanOff(a, fresh)
	if fresh.fastScanDisabled() {
		t.Fatal("neue Verbindung nach EINEM Fehlversuch abgeschaltet (Schalter kopiert statt Zähler)")
	}
	if fresh.scanFailureBudget() != budget {
		t.Error("neue Verbindung trägt ein anderes Budget")
	}
	budgetFindRun(t, "neue Verbindung", fresh, fresh.budgetBase, ref, 1)
	if fresh.fastScanDisabled() {
		t.Error("neue Verbindung ohne Anlass abgeschaltet")
	}
	budgetWaitCounts(t, budget, 1, 0)
}

// TestFastBudgetSecondFailureDisablesForSession - Fall 2: Ein zweiter
// Fehlversuch (auf der neuen Verbindung) schaltet find bis Sitzungsende ab:
// Protokoll "Fehlversuch 2 von 2 ... bis Sitzungsende"; die dritte Verbindung
// ist aus (inheritFastScanOff), ruft ListTree nie und kopiert schnell und
// vollständig per SFTP. Gegenproben: `>` statt `>=` in exhausted() bzw.
// fastScanMaxFailures = 3 lassen die dritte Verbindung find versuchen.
func TestFastBudgetSecondFailureDisablesForSession(t *testing.T) {
	budgetSetup(t)
	budgetTight()
	ref := fastRefOutcome(t)
	a := newBudgetFS(t, nil)
	budgetStall(t, "erste Verbindung", a, ref)
	budget := a.scanFailureBudget()
	budgetWaitCounts(t, budget, 1, 0)

	b := newBudgetFS(t, nil)
	inheritFastScanOff(a, b)
	lg2 := budgetStall(t, "zweite Verbindung", b, ref)
	budgetWaitCounts(t, budget, 2, 0)
	if !lg2.waitFor("Fehlversuch 2 von 2", 5*time.Second) {
		t.Fatalf("Protokoll ohne 'Fehlversuch 2 von 2': %q", lg2.text())
	}
	if !lg2.has("SFTP ab jetzt bis Sitzungsende") {
		t.Errorf("Protokoll ohne 'bis Sitzungsende': %q", lg2.text())
	}
	if lg2.has("neuer Versuch") {
		t.Errorf("Protokoll verspricht einen neuen Versuch trotz Grenze: %q", lg2.text())
	}

	c := newBudgetFS(t, nil)
	inheritFastScanOff(b, c)
	if !c.fastScanDisabled() {
		t.Fatal("dritte Verbindung nach zwei Fehlversuchen nicht abgeschaltet")
	}
	if c.scanFailureBudget() != budget {
		t.Error("dritte Verbindung trägt ein anderes Budget")
	}
	lg3 := &budgetLog{}
	start := time.Now()
	o := budgetRun(t, context.Background(), c, lg3, 5*time.Second)
	if el := time.Since(start); el > time.Second {
		t.Errorf("dritter Lauf dauerte %v (erwartet < 1 s, ohne Wartezeit)", el)
	}
	budgetWantFull(t, "dritte Verbindung", o, ref)
	if n := c.lists.Load(); n != 0 {
		t.Errorf("dritte Verbindung rief ListTree %d-mal", n)
	}
	if !lg3.has("Schnellweg für diese Verbindung abgeschaltet") {
		t.Errorf("Protokoll der dritten Verbindung: %q", lg3.text())
	}
	budgetWaitCounts(t, budget, 2, 0)
}

// TestFastBudgetExhaustedBudgetStopsFastScan - Selbst ohne gesetzten Schalter
// versucht eine Verbindung mit erschöpftem Budget find nicht (fastScan prüft
// exhausted() selbst, z. B. wenn der letzte Fehlversuch erst nach dem
// Neuverbinden gezählt wurde): kein ListTree, Protokoll mit beiden Zählern,
// vollständig per SFTP. Beide Wege: 2 Fehlversuche und 3 Netzabrisse. Eine
// Verbindung mit einem Fehlversuch darf dagegen find versuchen. Gegenprobe:
// den exhausted()-Block in fastScan entfernen.
func TestFastBudgetExhaustedBudgetStopsFastScan(t *testing.T) {
	budgetSetup(t)
	ref := fastRefOutcome(t)
	cases := []struct {
		name         string
		fails, drops int
		wantLog      string
	}{
		{"2 Fehlversuche", 2, 0, "Schnellweg bis Sitzungsende abgeschaltet, 2 Fehlversuche, 0 Netzabrisse"},
		{"3 Netzabrisse", 0, 3, "Schnellweg bis Sitzungsende abgeschaltet, 0 Fehlversuche, 3 Netzabrisse"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			conn := newBudgetFS(t, nil)
			b := &fastScanBudget{}
			for i := 0; i < c.fails; i++ {
				b.countFailure()
			}
			for i := 0; i < c.drops; i++ {
				b.countLiveDrop()
			}
			conn.adoptScanFailureBudget(b)
			lg := &budgetLog{}
			o := budgetRun(t, context.Background(), conn, lg, 5*time.Second)
			budgetWantFull(t, c.name, o, ref)
			if n := conn.lists.Load(); n != 0 {
				t.Errorf("ListTree %d-mal trotz erschöpftem Budget", n)
			}
			if !lg.has(c.wantLog) {
				t.Errorf("Protokoll ohne %q: %q", c.wantLog, lg.text())
			}
		})
	}
	t.Run("1 Fehlversuch darf find", func(t *testing.T) {
		conn := newBudgetFS(t, nil)
		b := &fastScanBudget{}
		b.countFailure()
		b.countLiveDrop()
		b.countLiveDrop()
		conn.adoptScanFailureBudget(b)
		budgetFindRun(t, "1 Fehlversuch, 2 Netzabrisse", conn, conn.budgetBase, ref, 1)
	})
}

// TestFastBudgetNetworkDropDoesNotCount - Fall 3: Ein Netzabriss zählt nicht
// als Fehlversuch. Zwei Arten: die Prüfung liefert einen Fehler, oder sie
// antwortet binnen fastScanLiveTimeout nie. Beides: Fehlversuche 0, Netzabrisse 1,
// die aktuelle Verbindung trotzdem aus, Protokoll "Netzabriss 1 von 3 ... zählt
// nicht als Fehlversuch"; die neue Verbindung versucht find. Gegenproben:
// classifyLiveCheck liefert unknown statt dead (Fehler-Fall); der Zeitzweig in
// startLiveProbe liefert unknown statt dead (Zeitfall).
func TestFastBudgetNetworkDropDoesNotCount(t *testing.T) {
	cases := []struct {
		name string
		live func(t *testing.T) func() error
	}{
		{"Prüfung scheitert", func(t *testing.T) func() error { return func() error { return errBudgetDead } }},
		{"Prüfung ohne Antwort", func(t *testing.T) func() error { return newBudgetGate(t).answer(nil) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			budgetSetup(t)
			budgetTight()
			fastScanLiveTimeout = 120 * time.Millisecond
			ref := fastRefOutcome(t)
			a := newBudgetFS(t, c.live(t))
			lg := budgetStall(t, "erste Verbindung", a, ref)
			budget := a.scanFailureBudget()
			budgetWaitCounts(t, budget, 0, 1)
			if !lg.waitFor("Netzabriss 1 von 3", 5*time.Second) {
				t.Fatalf("Protokoll ohne 'Netzabriss 1 von 3': %q", lg.text())
			}
			if !lg.has("zählt nicht als Fehlversuch") {
				t.Errorf("Protokoll ohne 'zählt nicht als Fehlversuch': %q", lg.text())
			}
			if lg.has("Fehlversuch 1 von") || lg.has("bis Sitzungsende") {
				t.Errorf("Protokoll meldet einen Fehlversuch bzw. das Ende: %q", lg.text())
			}
			if !a.fastScanDisabled() {
				t.Error("aktuelle Verbindung nach dem Netzabriss nicht abgeschaltet")
			}
			fresh := newBudgetFS(t, nil)
			inheritFastScanOff(a, fresh)
			if fresh.fastScanDisabled() {
				t.Fatal("neue Verbindung nach einem Netzabriss abgeschaltet")
			}
			budgetFindRun(t, "neue Verbindung", fresh, fresh.budgetBase, ref, 1)
			budgetWaitCounts(t, budget, 0, 1)
		})
	}
}

// TestFastBudgetUnclearCountsAsFailure - Fall 4: Ist die Verbindung nicht
// prüfbar, zählt der Abbruch als Fehlversuch (konservativ): ohne Prüfer-Schnittstelle,
// mit errLiveCheckUnavailable und mit verpacktem errLiveCheckUnavailable.
// Protokoll "Verbindung nicht prüfbar". Gegenprobe: startLiveProbe liefert ohne
// Schnittstelle dead (dann Netzabriss statt Fehlversuch).
func TestFastBudgetUnclearCountsAsFailure(t *testing.T) {
	type maker func(t *testing.T) (lister remoteFS, base *budgetBase)
	cases := []struct {
		name string
		make maker
	}{
		{"ohne Schnittstelle", func(t *testing.T) (remoteFS, *budgetBase) { b := newBudgetBase(t); return b, b }},
		{"nicht prüfbar", func(t *testing.T) (remoteFS, *budgetBase) {
			f := newBudgetFS(t, func() error { return errLiveCheckUnavailable })
			return f, f.budgetBase
		}},
		{"nicht prüfbar, verpackt", func(t *testing.T) (remoteFS, *budgetBase) {
			f := newBudgetFS(t, func() error { return fmt.Errorf("x: %w", errLiveCheckUnavailable) })
			return f, f.budgetBase
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			budgetSetup(t)
			budgetTight()
			ref := fastRefOutcome(t)
			lister, base := c.make(t)
			base.delay = time.Minute
			lg := &budgetLog{}
			o := budgetRun(t, context.Background(), lister, lg, 5*time.Second)
			budgetWantFull(t, c.name, o, ref)
			budgetWaitCounts(t, base.scanFailureBudget(), 1, 0)
			if !lg.waitFor("Fehlversuch 1 von 2", 5*time.Second) || !lg.has("Verbindung nicht prüfbar") {
				t.Errorf("Protokoll: %q", lg.text())
			}
			if lg.has("Netzabriss") {
				t.Errorf("Protokoll meldet einen Netzabriss: %q", lg.text())
			}
			if !base.fastScanDisabled() {
				t.Error("Verbindung nicht abgeschaltet")
			}
		})
	}
}

// --- 5. Die Lebendprüfung hält nichts auf ---

// TestFastBudgetProbeNeverHoldsUpTheRun - Fall 5: Der Prüfer blockiert ewig
// (fastScanLiveTimeout eine Minute). Trotzdem bleiben schnell wie ohne Prüfung:
// (a) die Rückkehr nach einem Leerlauf (Zähler noch 0: die Bewertung steht aus),
// (b) das Trennen nach der Schonfrist beim Zeitlimit und (c) nach Esc im
// Hintergrund (Esc selbst wirkt dabei binnen Sekundenbruchteilen). Gegenprobe: in fastScanFailed
// synchron auf probe.done warten (statt im Hintergrund).
func TestFastBudgetProbeNeverHoldsUpTheRun(t *testing.T) {
	setup := func(t *testing.T) {
		budgetSetup(t)
		budgetTight()
		fastScanLiveTimeout = time.Minute
	}
	t.Run("Leerlauf-Rückkehr", func(t *testing.T) {
		setup(t)
		ref := fastRefOutcome(t)
		g := newBudgetGate(t)
		a := newBudgetFS(t, g.answer(errBudgetDead))
		a.delay = time.Minute
		start := time.Now()
		o := budgetRun(t, context.Background(), a, &budgetLog{}, 5*time.Second)
		if el := time.Since(start); el > 2*time.Second {
			t.Errorf("Lauf dauerte %v (Prüfung hält auf)", el)
		}
		budgetWantFull(t, "Leerlauf", o, ref)
		if !a.fastScanDisabled() {
			t.Error("Schnellweg nicht sofort abgeschaltet")
		}
		if b := a.scanFailureBudget(); b.failureCount() != 0 || b.liveDropCount() != 0 {
			t.Errorf("gezählt, obwohl die Prüfung noch aussteht: %d/%d", b.failureCount(), b.liveDropCount())
		}
	})
	t.Run("Trennen nach Zeitlimit", func(t *testing.T) {
		setup(t)
		fastScanTimeout = 100 * time.Millisecond
		fastScanIdleTimeout = time.Hour
		g := newBudgetGate(t)
		a := newBudgetAbortFS(t, g.answer(errBudgetDead))
		a.hang = true
		start := time.Now()
		o := budgetRun(t, context.Background(), a, &budgetLog{}, 5*time.Second)
		if el := time.Since(start); el > 3*time.Second {
			t.Errorf("Lauf dauerte %v (Zeitlimit + Schonfrist, Prüfung hält auf)", el)
		}
		lost := false
		for _, e := range o.failErrs {
			lost = lost || errors.Is(e, errConnectionLost)
		}
		if !lost {
			t.Errorf("errConnectionLost fehlt: %q", o.failures)
		}
		if n := a.aborts.Load(); n != 1 {
			t.Errorf("AbortTreeList %d-mal, erwartet 1", n)
		}
	})
	t.Run("Trennen nach Esc", func(t *testing.T) {
		setup(t)
		g := newBudgetGate(t)
		a := newBudgetAbortFS(t, g.answer(errBudgetDead))
		a.hang = true
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a.onList = cancel
		start := time.Now()
		o := budgetRun(t, ctx, a, &budgetLog{}, 5*time.Second)
		if el := time.Since(start); el > time.Second {
			t.Errorf("Esc wirkte erst nach %v", el)
		}
		if !o.cancelled {
			t.Error("Abbruch nicht gemeldet")
		}
		if !sftpWaitUntil(3*time.Second, func() bool { return a.aborts.Load() == 1 }) {
			t.Errorf("AbortTreeList %d-mal nach der Schonfrist, erwartet 1 (Prüfung hält das Trennen auf)", a.aborts.Load())
		}
	})
}

// --- 6. Esc zählt nie ---

// TestFastBudgetEscNeverCounts - Fall 6: Esc bei einem normal antwortenden
// Server zählt NIE, auch nicht mehrfach auf derselben Verbindung und nicht im
// Hintergrund nach der Schonfrist (Esc beim Start von find und kurz danach, 4
// Läufe; Quelle ohne Lebendprüfung, siehe budgetKeepVars). Danach nutzt
// dieselbe Verbindung find. Gegenprobe: im Zweig `case <-done` der
// Esc-Goroutine ebenfalls fail(...) aufrufen.
func TestFastBudgetEscNeverCounts(t *testing.T) {
	budgetSetup(t)
	fastScanAbortGrace = 150 * time.Millisecond
	ref := fastRefOutcome(t)
	a := newBudgetAbortPlain(t)
	treeBase := budgetBackgroundCount(budgetMarkTree)
	for i := 0; i < 4; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		a.configure(func() {
			a.delay = time.Minute
			if i%2 == 0 {
				a.onList = cancel
			} else {
				a.onList = func() { time.AfterFunc(20*time.Millisecond, cancel) }
			}
		})
		lg := &budgetLog{}
		start := time.Now()
		o := budgetRun(t, ctx, a, lg, 5*time.Second)
		cancel()
		if el := time.Since(start); el > time.Second {
			t.Errorf("Lauf %d: Esc wirkte erst nach %v", i, el)
		}
		if !o.cancelled {
			t.Errorf("Lauf %d: Abbruch nicht gemeldet", i)
		}
		// Hintergrund (Esc-Wächter, Bewertung) zu Ende, dann darf nichts gezählt sein
		budgetWaitQuiet(t, treeBase, budgetMarkTree)
		budgetWaitQuiet(t, 0, budgetMarkJudge)
		if b := a.scanFailureBudget(); b.failureCount() != 0 || b.liveDropCount() != 0 {
			t.Fatalf("Lauf %d: Esc zählte (%d Fehlversuche, %d Netzabrisse); Protokoll %q", i, b.failureCount(), b.liveDropCount(), lg.text())
		}
		if a.fastScanDisabled() || a.aborts.Load() != 0 {
			t.Fatalf("Lauf %d: abgeschaltet %v, AbortTreeList %d-mal", i, a.fastScanDisabled(), a.aborts.Load())
		}
		if lg.has("Fehlversuch") || lg.has("Netzabriss") || lg.has("SFTP ab jetzt") {
			t.Errorf("Lauf %d: Protokoll meldet eine Bewertung: %q", i, lg.text())
		}
	}
	a.configure(func() { a.delay, a.onList = 0, nil })
	// 4 Esc-Läufe + 1 Lauf mit find = 5 Aufrufe von ListTree
	budgetFindRun(t, "nach mehrfachem Esc", a, a.budgetBase, ref, 5)
}

// TestFastBudgetEscThenHangCountsOnce - Fall 6, zweiter Teil: Esc bei einem
// Befehl, der nach der Schonfrist noch hängt, zählt genau 1 (nicht Esc, sondern
// das Hängen), trennt genau einmal und schaltet die Verbindung ab; Esc selbst wirkt
// sofort. Ein weiterer Lauf auf der abgeschalteten Verbindung zählt nichts mehr.
func TestFastBudgetEscThenHangCountsOnce(t *testing.T) {
	budgetSetup(t)
	fastScanAbortGrace = 200 * time.Millisecond
	ref := fastRefOutcome(t)
	a := newBudgetAbortFS(t, nil)
	a.hang = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.onList = cancel
	lg := &budgetLog{}
	start := time.Now()
	o := budgetRun(t, ctx, a, lg, 5*time.Second)
	if el := time.Since(start); el > time.Second {
		t.Errorf("Esc wirkte erst nach %v", el)
	}
	if !o.cancelled {
		t.Error("Abbruch nicht gemeldet")
	}
	budgetWaitCounts(t, a.scanFailureBudget(), 1, 0)
	if !lg.waitFor("Fehlversuch 1 von 2", 5*time.Second) {
		t.Errorf("Protokoll ohne 'Fehlversuch 1 von 2': %q", lg.text())
	}
	if !sftpWaitUntil(3*time.Second, func() bool { return a.aborts.Load() == 1 }) {
		t.Errorf("AbortTreeList %d-mal, erwartet 1", a.aborts.Load())
	}
	if !a.fastScanDisabled() {
		t.Error("hängender Befehl nach Esc: Schnellweg nicht abgeschaltet")
	}
	budgetWaitQuiet(t, 0, budgetMarkTree, budgetMarkProbe, budgetMarkJudge)
	// Zweiter Lauf: die Verbindung ist aus, nichts zählt mehr
	a.configure(func() { a.hang, a.onList = false, nil })
	o2 := budgetRun(t, context.Background(), a, &budgetLog{}, 5*time.Second)
	budgetWantFull(t, "zweiter Lauf", o2, ref)
	if n := a.lists.Load(); n != 1 {
		t.Errorf("zweiter Lauf rief ListTree auf (%d Aufrufe insgesamt)", n)
	}
	budgetWaitCounts(t, a.scanFailureBudget(), 1, 0)
}

// --- 7. Ein Lauf zählt nur einmal ---

// TestFastBudgetOneRunCountsOnce - Fall 7: Zeitlimit mit hängendem Kanal bis
// AbortTreeList ergibt 1 Fehlversuch. Zweiter Aufbau: Esc kommt, nachdem das
// Zeitlimit schon abgeschaltet hat und noch in der Schonfrist gewartet wird; dann
// wacht zusätzlich die Esc-Goroutine auf und meldet das Hängen ein zweites Mal -
// gezählt wird trotzdem nur 1. Gegenprobe: failOnce entfernen UND die Abfrage
// `d.fastScanDisabled()` in disableFastScan entfernen (jede Absicherung
// allein reicht aus: einzeln entfernt bleibt der Test grün, beide zusammen
// zählen doppelt).
func TestFastBudgetOneRunCountsOnce(t *testing.T) {
	setup := func(t *testing.T) *budgetAbortFS {
		budgetSetup(t)
		fastScanTimeout = 100 * time.Millisecond
		fastScanIdleTimeout = time.Hour
		a := newBudgetAbortFS(t, nil)
		a.hang = true
		return a
	}
	t.Run("Zeitlimit bis AbortTreeList", func(t *testing.T) {
		a := setup(t)
		fastScanAbortGrace = 200 * time.Millisecond
		lg := &budgetLog{}
		o := budgetRun(t, context.Background(), a, lg, 5*time.Second)
		lost := false
		for _, e := range o.failErrs {
			lost = lost || errors.Is(e, errConnectionLost)
		}
		if !lost {
			t.Errorf("errConnectionLost fehlt: %q", o.failures)
		}
		if a.aborts.Load() != 1 {
			t.Errorf("AbortTreeList %d-mal, erwartet 1", a.aborts.Load())
		}
		budgetWaitCounts(t, a.scanFailureBudget(), 1, 0)
		budgetWaitQuiet(t, 0, budgetMarkTree, budgetMarkProbe, budgetMarkJudge)
		budgetWaitCounts(t, a.scanFailureBudget(), 1, 0)
		if !lg.has("Fehlversuch 1 von 2") || lg.has("Fehlversuch 2") {
			t.Errorf("Protokoll: %q", lg.text())
		}
	})
	t.Run("Esc nach dem Abschalten, vor dem Trennen", func(t *testing.T) {
		a := setup(t)
		fastScanAbortGrace = 400 * time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// Esc, sobald das Zeitlimit die Verbindung abgeschaltet hat
		go func() {
			if sftpWaitUntil(5*time.Second, a.fastScanDisabled) {
				cancel()
			}
		}()
		lg := &budgetLog{}
		budgetRun(t, ctx, a, lg, 5*time.Second)
		if !sftpWaitUntil(5*time.Second, func() bool { return a.aborts.Load() == 1 }) {
			t.Fatalf("AbortTreeList %d-mal, erwartet 1", a.aborts.Load())
		}
		budgetWaitQuiet(t, 0, budgetMarkTree, budgetMarkProbe, budgetMarkJudge)
		budgetWaitCounts(t, a.scanFailureBudget(), 1, 0)
		if a.aborts.Load() != 1 {
			t.Errorf("AbortTreeList %d-mal, erwartet 1", a.aborts.Load())
		}
	})
}

// --- 8. Eigene Trennung ist unklar ---

// TestFastBudgetOwnDisconnectCountsAsFailure - Fall 8: fastScanLiveTimeout ist
// länger als die Schonfrist; der Prüfer antwortet erst, wenn ssh-easy selbst
// trennt (AbortTreeList), und dann mit einem Fehler. Der sieht wie ein Netzabriss aus,
// ist aber die eigene Trennung: unklar, zählt als Fehlversuch (Ergebnis 1/0,
// "nicht prüfbar"). Beide Wege zur Trennung: Zeitlimit und Esc im Hintergrund.
// Gegenprobe: `probe.aborted.Store(true)` entfernen (jeweils am Zeitlimit-Weg
// bzw. in der Esc-Goroutine).
func TestFastBudgetOwnDisconnectCountsAsFailure(t *testing.T) {
	for _, esc := range []bool{false, true} {
		name := "Zeitlimit"
		if esc {
			name = "Esc im Hintergrund"
		}
		t.Run(name, func(t *testing.T) {
			budgetSetup(t)
			fastScanTimeout = 100 * time.Millisecond
			fastScanIdleTimeout = time.Hour
			fastScanAbortGrace = 200 * time.Millisecond
			fastScanLiveTimeout = 10 * time.Second
			a := newBudgetAbortFS(t, nil)
			a.hang = true
			// Antwort erst nach dem Trennen, dann mit Fehler (geschlossene Leitung)
			a.live = func() error {
				<-a.release
				return errBudgetDead
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if esc {
				a.onList = cancel
				fastScanTimeout = time.Hour
			}
			lg := &budgetLog{}
			budgetRun(t, ctx, a, lg, 5*time.Second)
			if !sftpWaitUntil(3*time.Second, func() bool { return a.aborts.Load() == 1 }) {
				t.Fatalf("AbortTreeList %d-mal, erwartet 1", a.aborts.Load())
			}
			budgetWaitCounts(t, a.scanFailureBudget(), 1, 0)
			if !lg.waitFor("Verbindung nicht prüfbar", 5*time.Second) || lg.has("Netzabriss") {
				t.Errorf("Protokoll: %q", lg.text())
			}
		})
	}
}

// --- 9. Das Neuverbinden wartet auf ausstehende Bewertungen ---

// TestFastBudgetReconnectWaitsForPendingVerdict - Fall 9: Ein Fehlversuch
// steht schon im Zähler (1), der zweite wird noch bewertet (der Prüfer antwortet
// erst nach 200 ms mit "lebt"). inheritFastScanOff wartet darauf: Es kehrt erst
// nach der Antwort zurück, der Zähler steht dann auf 2, und die neue Verbindung
// ist aus. Zweiter Aufbau: Der Prüfer antwortet nie; das Warten dauert höchstens
// etwa fastScanLiveTimeout, danach steht der Netzabriss im Zähler (neue
// Verbindung noch erlaubt). Gegenprobe: waitPending() aus inheritFastScanOff
// entfernen.
func TestFastBudgetReconnectWaitsForPendingVerdict(t *testing.T) {
	t.Run("Antwort nach 200 ms", func(t *testing.T) {
		budgetSetup(t)
		budgetTight()
		fastScanLiveTimeout = 5 * time.Second
		ref := fastRefOutcome(t)
		g := newBudgetGate(t)
		a := newBudgetFS(t, g.answer(nil))
		budget := a.scanFailureBudget()
		budget.countFailure() // schon ein Fehlversuch vorher
		budgetStall(t, "alte Verbindung", a, ref)
		if budget.failureCount() != 1 || budget.liveDropCount() != 0 {
			t.Fatalf("Bewertung schon gezählt (%d/%d), obwohl der Prüfer noch schweigt", budget.failureCount(), budget.liveDropCount())
		}
		var released atomic.Bool
		time.AfterFunc(200*time.Millisecond, func() {
			released.Store(true)
			g.open()
		})
		fresh := newBudgetFS(t, nil)
		start := time.Now()
		inheritFastScanOff(a, fresh)
		sawReleased := released.Load()
		if el := time.Since(start); el > 4*time.Second {
			t.Errorf("Neuverbinden wartete %v", el)
		}
		if !sawReleased {
			t.Error("inheritFastScanOff kehrte zurück, bevor die Bewertung fertig war")
		}
		if budget.failureCount() != 2 {
			t.Errorf("Fehlversuche %d, erwartet 2", budget.failureCount())
		}
		if !fresh.fastScanDisabled() {
			t.Error("neue Verbindung nach dem zweiten Fehlversuch nicht abgeschaltet")
		}
	})
	t.Run("Prüfer antwortet nie", func(t *testing.T) {
		budgetSetup(t)
		budgetTight()
		fastScanLiveTimeout = 300 * time.Millisecond
		ref := fastRefOutcome(t)
		g := newBudgetGate(t)
		a := newBudgetFS(t, g.answer(nil))
		budget := a.scanFailureBudget()
		budget.countFailure()
		budgetStall(t, "alte Verbindung", a, ref)
		fresh := newBudgetFS(t, nil)
		start := time.Now()
		inheritFastScanOff(a, fresh)
		el := time.Since(start)
		if budget.liveDropCount() != 1 || budget.failureCount() != 1 {
			t.Errorf("Zähler %d/%d, erwartet 1 Fehlversuch und 1 Netzabriss (Bewertung beim Zurückkehren fertig)", budget.failureCount(), budget.liveDropCount())
		}
		if el > fastScanLiveTimeout+3*time.Second {
			t.Errorf("Neuverbinden wartete %v, erwartet höchstens etwa %v", el, fastScanLiveTimeout)
		}
		if fresh.fastScanDisabled() {
			t.Error("neue Verbindung nach 1 Fehlversuch und 1 Netzabriss abgeschaltet")
		}
	})
}

// --- 10. Zähler je Fenster ---

// TestFastBudgetPerWindow - Fall 10: Jeder sftpFS (= jedes Fenster nach dem
// Verbinden) hat sein eigenes Budget; mehrfaches Abfragen liefert dasselbe;
// Zählen in einem Fenster berührt das andere nicht; nach dem Neuverbinden teilen
// sich alte und neue Verbindung eines Fensters das Budget. Randfälle: nil-Verbindung
// und nil-Übernahme ändern nichts.
func TestFastBudgetPerWindow(t *testing.T) {
	left, right := &sftpFS{}, &sftpFS{}
	bl, br := left.scanFailureBudget(), right.scanFailureBudget()
	if bl == nil || br == nil {
		t.Fatal("kein Budget angelegt")
	}
	if bl == br {
		t.Fatal("zwei Fenster teilen sich ein Budget")
	}
	if left.scanFailureBudget() != bl {
		t.Error("zweiter Aufruf liefert ein anderes Budget")
	}
	bl.countFailure()
	bl.countLiveDrop()
	if br.failureCount() != 0 || br.liveDropCount() != 0 {
		t.Errorf("Zähler des anderen Fensters verändert: %d/%d", br.failureCount(), br.liveDropCount())
	}
	// Neuverbinden des linken Fensters: gleiches Budget, rechtes bleibt unberührt
	newLeft := &sftpFS{}
	inheritFastScanOff(left, newLeft)
	if newLeft.scanFailureBudget() != bl {
		t.Error("neue Verbindung hat nicht das Budget des Fensters")
	}
	if right.scanFailureBudget() != br || br.failureCount() != 0 {
		t.Error("rechtes Fenster berührt")
	}
	// Randfälle
	var none *sftpFS
	if none.scanFailureBudget() != nil {
		t.Error("nil-Verbindung liefert ein Budget")
	}
	none.adoptScanFailureBudget(bl) // kein Absturz
	left.adoptScanFailureBudget(nil)
	if left.scanFailureBudget() != bl {
		t.Error("Übernahme von nil ersetzte das Budget")
	}
	// Eine fremde Quelle ohne Budget
	if fastScanBudgetOf(newBudgetFS(t, nil).fastFS) != nil {
		t.Error("Quelle ohne Budget liefert eins")
	}
	if fastScanBudgetOf(nil) != nil {
		t.Error("nil-Quelle liefert ein Budget")
	}
}

// --- 11. Grenzen für Netzabrisse, getrennte Zähler ---

// TestFastBudgetThreeNetworkDropsDisable - Fall 11a: Drei Netzabrisse in Folge
// (je Neuverbinden). Nach dem 1. und 2. versucht die neue Verbindung wieder
// find; nach dem 3. (Protokoll "Netzabriss 3 von 3 ... bis Sitzungsende") ist
// die nächste Verbindung aus, ruft ListTree nie auf. Fehlversuche bleiben 0.
// Gegenproben: die Netzabriss-Bedingung in exhausted() entfernen; `>` statt `>=`.
func TestFastBudgetThreeNetworkDropsDisable(t *testing.T) {
	budgetSetup(t)
	budgetTight()
	ref := fastRefOutcome(t)
	var prev *budgetFS
	var budget *fastScanBudget
	for i := 1; i <= 3; i++ {
		conn := newBudgetFS(t, func() error { return errBudgetDead })
		if prev != nil {
			inheritFastScanOff(prev, conn)
			if conn.fastScanDisabled() {
				t.Fatalf("Verbindung %d nach %d Netzabriss(en) abgeschaltet", i, i-1)
			}
		}
		lg := budgetStall(t, fmt.Sprintf("Verbindung %d", i), conn, ref)
		if budget == nil {
			budget = conn.scanFailureBudget()
		}
		budgetWaitCounts(t, budget, 0, i)
		if !lg.waitFor(fmt.Sprintf("Netzabriss %d von 3", i), 5*time.Second) {
			t.Fatalf("Verbindung %d: Protokoll ohne 'Netzabriss %d von 3': %q", i, i, lg.text())
		}
		if got := lg.has("bis Sitzungsende"); got != (i == 3) {
			t.Errorf("Verbindung %d: 'bis Sitzungsende' im Protokoll = %v: %q", i, got, lg.text())
		}
		prev = conn
	}
	last := newBudgetFS(t, nil)
	inheritFastScanOff(prev, last)
	if !last.fastScanDisabled() {
		t.Fatal("Verbindung nach drei Netzabrissen nicht abgeschaltet")
	}
	lg := &budgetLog{}
	o := budgetRun(t, context.Background(), last, lg, 5*time.Second)
	budgetWantFull(t, "nach drei Netzabrissen", o, ref)
	if last.lists.Load() != 0 {
		t.Errorf("ListTree %d-mal trotz drei Netzabrissen", last.lists.Load())
	}
	if !lg.has("Schnellweg für diese Verbindung abgeschaltet") {
		t.Errorf("Protokoll: %q", lg.text())
	}
	budgetWaitCounts(t, budget, 0, 3)
}

// TestFastBudgetCountersStaySeparate - Fall 11b: Die Zähler bleiben getrennt.
// 2 Netzabrisse + 1 Fehlversuch sind noch erlaubt (die nächste Verbindung
// versucht find), ein weiterer Fehlversuch schaltet ab (die übernächste ist aus).
// Gegenproben: im Netzabriss-Zweig countFailure statt countLiveDrop; exhausted()
// über die Summe beider Zähler.
func TestFastBudgetCountersStaySeparate(t *testing.T) {
	budgetSetup(t)
	budgetTight()
	ref := fastRefOutcome(t)
	steps := []struct {
		kind  string
		live  func() error
		fails int
		drops int
	}{
		{"Netzabriss", func() error { return errBudgetDead }, 0, 1},
		{"Netzabriss", func() error { return errBudgetDead }, 0, 2},
		{"Fehlversuch", nil, 1, 2},
		{"Fehlversuch", nil, 2, 2},
	}
	var prev *budgetFS
	var budget *fastScanBudget
	for i, s := range steps {
		conn := newBudgetFS(t, s.live)
		if prev != nil {
			inheritFastScanOff(prev, conn)
			if conn.fastScanDisabled() {
				t.Fatalf("Schritt %d (%s): Verbindung schon abgeschaltet (Zähler vermischt?)", i+1, s.kind)
			}
		}
		budgetStall(t, fmt.Sprintf("Schritt %d (%s)", i+1, s.kind), conn, ref)
		if budget == nil {
			budget = conn.scanFailureBudget()
		}
		budgetWaitCounts(t, budget, s.fails, s.drops)
		prev = conn
	}
	last := newBudgetFS(t, nil)
	inheritFastScanOff(prev, last)
	if !last.fastScanDisabled() {
		t.Error("nach 2 Fehlversuchen und 2 Netzabrissen nicht abgeschaltet")
	}
}

// --- 13. Nebenläufigkeit (mit -race) ---

// TestFastBudgetConcurrent - Fall 13: Viele Goroutinen fragen gleichzeitig das
// Budget eines Fensters ab (alle bekommen dasselbe), zählen Fehlversuche und
// Netzabrisse, melden Bewertungen an und wieder ab, prüfen exhausted() und
// warten per waitPending - gleichzeitig mit der Übernahme durch eine neue
// Verbindung. Erwartet: genaue Zählerstände, keine übrig gebliebene Bewertung,
// kein Datenrennen (go test -race).
func TestFastBudgetConcurrent(t *testing.T) {
	fsys := &sftpFS{}
	const workers = 64
	got := make([]*fastScanBudget, workers)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i] = fsys.scanFailureBudget()
		}(i)
	}
	wg.Wait()
	b := got[0]
	for i, g := range got {
		if g != b {
			t.Fatalf("Aufruf %d lieferte ein anderes Budget", i)
		}
	}

	var work, waiters sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		work.Add(1)
		go func(i int) {
			defer work.Done()
			<-start
			finish := b.track()
			if i%2 == 0 {
				b.countFailure()
			} else {
				b.countLiveDrop()
			}
			_ = b.exhausted()
			finish()
		}(i)
	}
	for i := 0; i < 8; i++ {
		waiters.Add(1)
		go func() {
			defer waiters.Done()
			<-start
			b.waitPending()
			_ = b.exhausted()
		}()
	}
	// Übernahme gleichzeitig
	adopted := &sftpFS{}
	work.Add(1)
	go func() {
		defer work.Done()
		<-start
		inheritFastScanOff(fsys, adopted)
	}()
	close(start)
	finished := make(chan struct{})
	go func() { work.Wait(); waiters.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Wartende oder Zähler hängen")
	}
	if b.failureCount() != workers/2 || b.liveDropCount() != workers/2 {
		t.Errorf("Zähler %d/%d, erwartet %d/%d", b.failureCount(), b.liveDropCount(), workers/2, workers/2)
	}
	b.mu.Lock()
	left := len(b.pending)
	b.mu.Unlock()
	if left != 0 {
		t.Errorf("%d Bewertung(en) bleiben angemeldet", left)
	}
	if adopted.scanFailureBudget() != b {
		t.Error("Übernahme lieferte nicht dasselbe Budget")
	}
	b.waitPending() // darf nicht blockieren
}

// TestFastBudgetConcurrentRuns - Fall 13, zweiter Teil: Zwei Verbindungen
// desselben Fensters lassen gleichzeitig ihren find hängen (Leerlauf, Prüfer
// antwortet): beide Fehlversuche landen im gemeinsamen Budget, genau 2, und der
// Hintergrund (Prüfung, Bewertung) endet sauber. Unter -race ohne Datenrennen.
func TestFastBudgetConcurrentRuns(t *testing.T) {
	budgetSetup(t)
	budgetTight()
	ref := fastRefOutcome(t)
	a := newBudgetFS(t, nil)
	b := newBudgetFS(t, nil)
	b.adoptScanFailureBudget(a.scanFailureBudget())
	var wg sync.WaitGroup
	outs := make([]budgetOutcome, 2)
	for i, c := range []*budgetFS{a, b} {
		c.delay = time.Minute
		wg.Add(1)
		go func(i int, c *budgetFS) {
			defer wg.Done()
			// Fremde Goroutine: budgetRunErr meldet per t.Errorf, nie per t.Fatal
			out, ok := budgetRunErr(t, context.Background(), c, &budgetLog{}, 5*time.Second)
			if !ok {
				return
			}
			outs[i] = out
		}(i, c)
	}
	wg.Wait()
	for i, o := range outs {
		budgetWantFull(t, fmt.Sprintf("Lauf %d", i), o, ref)
	}
	budgetWaitCounts(t, a.scanFailureBudget(), 2, 0)
	budgetWaitQuiet(t, 0, budgetMarkTree, budgetMarkProbe, budgetMarkJudge)
	budgetWaitCounts(t, a.scanFailureBudget(), 2, 0)
}
