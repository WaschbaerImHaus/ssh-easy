// Paket main - Datei-Manager (MC-Modus): Fehlversuche des find-Schnellwegs
//
// Bis Build 91 schaltete ein hängender find-Kanal, ein Leerlauf- oder ein
// Zeitlimit den Schnellweg für die Verbindung ab, und das Neu-Verbinden
// (inheritFastScanOff) übernahm die Abschaltung in die neue Verbindung. Ein
// Netzabriss mitten im Erfassen schaltete find so bis zum Schließen des
// Datei-Managers ab; große Bäume brauchten wieder Minuten statt Sekunden
// (Nutzerwunsch 2026-11-16, Build 92).
//
// Seit Build 92:
//   - Ein Fehlversuch schaltet den Schnellweg weiter sofort für die AKTUELLE
//     Verbindung ab (fastScanSwitch, wie bisher).
//   - Zusätzlich zählt ein fastScanBudget die Fehlversuche einer
//     Verbindungskette: inheritFastScanOff reicht DASSELBE Budget an die neue
//     Verbindung weiter (je Dateifenster, bis der Datei-Manager schließt).
//     Unter fastScanMaxFailures (2) Fehlversuchen darf die neue Verbindung
//     find wieder versuchen; ab 2 ist er für jede neue Verbindung aus.
//   - Lebendprüfung (liveProbe): Beim Abbruch startet im Hintergrund ein
//     Keepalive (keepalive@openssh.com, mit Antwort) mit der kurzen Frist
//     fastScanLiveTimeout. Antwortet die Verbindung, liegt es an find: zählt.
//     Antwortet sie nicht, ist es ein Netzabriss: zählt nicht. Ohne Prüfung
//     (Fake, kein SSH-Client) oder bei unklarem Fehler: zählt (konservativ).
//   - Die Prüfung läuft immer in eigenen Goroutinen: Sie hält weder Esc noch
//     eine Zeitgrenze noch AbortTreeList auf (der Server ist nicht
//     vertrauenswürdig). Ihr Ergebnis wird erst danach gezählt; das
//     Neu-Verbinden wartet höchstens fastScanLiveTimeout darauf
//     (waitPending), damit die Entscheidung für die neue Verbindung feststeht.
//   - Netzabrisse zählen getrennt mit (Entscheidung 2026-11-16): Ein Server,
//     der find hängen lässt und zugleich nie auf globale Anfragen antwortet,
//     gälte sonst jedes Mal als Netzabriss und bekäme nach jedem
//     Neu-Verbinden einen neuen Versuch (je 30 + 5 s und eine Trennung). Ab
//     fastScanMaxLiveDrops (3) Netzabrissen ist der Schnellweg ebenfalls bis
//     zum Schließen des Datei-Managers aus.
//   - Esc zählt nie als Fehlversuch; erst ein Befehl, der nach Esc nicht
//     binnen fastScanAbortGrace endet (runTreeList).
//
// @author Kurt Ingwer
// @date   2026-11-16 19:31
package main

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// Grenzen je Verbindungskette (Variablen, damit Tests sie ändern können)
var (
	// fastScanMaxFailures - ab so vielen Fehlversuchen bleibt der
	// Schnellweg bis zum Schließen des Datei-Managers aus (2 = genau ein
	// neuer Versuch nach dem Neu-Verbinden; Nutzerwunsch)
	fastScanMaxFailures = 2
	// fastScanMaxLiveDrops - ab so vielen als Netzabriss gewerteten
	// Abbrüchen bleibt der Schnellweg ebenfalls bis Sitzungsende aus
	// (Schutz vor einem Server, der Keepalives nie beantwortet)
	fastScanMaxLiveDrops = 3
)

// fastScanLiveTimeout - so lange wartet die Lebendprüfung auf die Antwort
// des Keepalives (Variable, damit Tests sie verkleinern können). Kürzer als
// fastScanAbortGrace, damit das Ergebnis vor dem Trennen feststeht.
var fastScanLiveTimeout = 3 * time.Second

// errLiveCheckUnavailable - die Verbindung lässt sich nicht prüfen (kein
// SSH-Client); gilt als unklar und zählt deshalb als Fehlversuch.
var errLiveCheckUnavailable = errors.New("connection check unavailable")

// connectionLiveChecker ist ein treeLister, der prüfen kann, ob seine
// Verbindung noch antwortet (sftpFS: Keepalive). Optional: Fakes ohne diese
// Methode gelten als "unklar" (zählt).
type connectionLiveChecker interface {
	// checkConnectionAlive sendet eine Anfrage und wartet auf die Antwort
	// (darf beliebig lange blockieren; die Frist setzt startLiveProbe).
	// nil = Verbindung antwortet, errLiveCheckUnavailable = unklar, jeder
	// andere Fehler = Verbindung tot.
	checkConnectionAlive() error
}

// fastScanBudgetHolder ist ein treeLister, der das Budget der Fehlversuche
// seiner Verbindungskette trägt (sftpFS). Setzt fastScanSwitch voraus:
// gezählt wird nur, wenn der Schnellweg der Verbindung dabei abgeschaltet
// wird (höchstens ein Fehlversuch je Verbindung).
type fastScanBudgetHolder interface {
	// scanFailureBudget liefert das Budget (legt es beim ersten Aufruf an;
	// nil nur bei einer nil-Verbindung)
	scanFailureBudget() *fastScanBudget
	// adoptScanFailureBudget übernimmt das Budget der alten Verbindung
	adoptScanFailureBudget(b *fastScanBudget)
}

// liveVerdict ist das Ergebnis der Lebendprüfung.
type liveVerdict int

const (
	// liveUnknown - nicht prüfbar oder unklar (zählt)
	liveUnknown liveVerdict = iota
	// liveAlive - Verbindung antwortet: es liegt an find (zählt)
	liveAlive
	// liveDead - keine Antwort binnen Frist bzw. Verbindung zu (zählt nicht)
	liveDead
)

// fastScanBudget zählt die Fehlversuche und die Netzabrisse einer
// Verbindungskette (getrennt) und merkt sich Bewertungen, die noch auf ihre
// Lebendprüfung warten.
type fastScanBudget struct {
	failures atomic.Int32
	// Abbrüche, bei denen die Verbindung nicht antwortete (kein Fehlversuch)
	liveDrops atomic.Int32
	mu        sync.Mutex
	// Bewertungen im Hintergrund; jeder Kanal schließt nach dem Zählen
	pending []chan struct{}
}

// failureCount liefert die bisher gezählten Fehlversuche.
//
// @return int - Anzahl
// @date   2026-11-16 19:09
func (b *fastScanBudget) failureCount() int { return int(b.failures.Load()) }

// liveDropCount liefert die bisher gezählten Netzabrisse.
//
// @return int - Anzahl
// @date   2026-11-16 19:31
func (b *fastScanBudget) liveDropCount() int { return int(b.liveDrops.Load()) }

// exhausted meldet, ob keine neuen Versuche mehr erlaubt sind: genug
// Fehlversuche ODER genug Netzabrisse.
//
// @return bool - true = Schnellweg bis Sitzungsende aus
// @date   2026-11-16 19:31
func (b *fastScanBudget) exhausted() bool {
	return b.failureCount() >= fastScanMaxFailures || b.liveDropCount() >= fastScanMaxLiveDrops
}

// countLiveDrop zählt einen Netzabriss.
//
// @return int - neue Anzahl
// @date   2026-11-16 19:31
func (b *fastScanBudget) countLiveDrop() int { return int(b.liveDrops.Add(1)) }

// countFailure zählt einen Fehlversuch.
//
// @return int - neue Anzahl
// @date   2026-11-16 19:09
func (b *fastScanBudget) countFailure() int { return int(b.failures.Add(1)) }

// track meldet eine Bewertung im Hintergrund an.
//
// @return func() - nach dem Zählen aufrufen (genau einmal)
// @date   2026-11-16 19:09
func (b *fastScanBudget) track() func() {
	ch := make(chan struct{})
	b.mu.Lock()
	b.pending = append(b.pending, ch)
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		for i, c := range b.pending {
			if c == ch {
				b.pending = append(b.pending[:i], b.pending[i+1:]...)
				break
			}
		}
		b.mu.Unlock()
		close(ch)
	}
}

// waitPending wartet, bis alle angemeldeten Bewertungen gezählt sind. Jede
// endet spätestens fastScanLiveTimeout nach ihrem Start (Frist in
// startLiveProbe), auch wenn der Server nie antwortet.
//
// @date   2026-11-16 19:09
func (b *fastScanBudget) waitPending() {
	b.mu.Lock()
	waits := append([]chan struct{}(nil), b.pending...)
	b.mu.Unlock()
	for _, ch := range waits {
		<-ch
	}
}

// liveProbe ist eine laufende Lebendprüfung. verdict ist erst nach dem
// Schließen von done gültig.
type liveProbe struct {
	done    chan struct{}
	verdict liveVerdict
	// aborted - ssh-easy trennt die Verbindung selbst (AbortTreeList); ein
	// Fehler danach sagt nichts über das Netz (unklar, zählt)
	aborted atomic.Bool
}

// startLiveProbe startet die Lebendprüfung der Verbindung im Hintergrund
// und kehrt sofort zurück. Die Anfrage läuft in einer eigenen Goroutine
// (sie kann auf einer toten Leitung bis zum Ende der Verbindung hängen);
// eine zweite setzt nach fastScanLiveTimeout das Ergebnis "tot".
//
// @param lister - Quelle (ohne connectionLiveChecker: sofort "unklar")
// @return *liveProbe - Prüfung (nie nil)
// @date   2026-11-16 19:09
func startLiveProbe(lister treeLister) *liveProbe {
	p := &liveProbe{done: make(chan struct{})}
	checker, ok := lister.(connectionLiveChecker)
	if !ok {
		p.verdict = liveUnknown
		close(p.done)
		return p
	}
	result := make(chan error, 1)
	go func() { result <- checker.checkConnectionAlive() }()
	go func() {
		timer := time.NewTimer(fastScanLiveTimeout)
		defer timer.Stop()
		select {
		case err := <-result:
			p.verdict = classifyLiveCheck(err, p.aborted.Load())
		case <-timer.C:
			// Keine Antwort binnen Frist: Netzabriss - außer ssh-easy hat
			// inzwischen selbst getrennt (dann unklar)
			p.verdict = liveDead
			if p.aborted.Load() {
				p.verdict = liveUnknown
			}
		}
		close(p.done)
	}()
	return p
}

// classifyLiveCheck bewertet die Antwort der Lebendprüfung.
//
// @param err - Ergebnis von checkConnectionAlive
// @param aborted - ssh-easy hat die Verbindung selbst getrennt
// @return liveVerdict - Ergebnis
// @date   2026-11-16 19:09
func classifyLiveCheck(err error, aborted bool) liveVerdict {
	switch {
	case err == nil:
		return liveAlive
	case aborted, errors.Is(err, errLiveCheckUnavailable):
		return liveUnknown
	default:
		return liveDead
	}
}

// fastScanBudgetOf liefert das Budget der Quelle (nil = keins).
//
// @param lister - Quelle
// @return *fastScanBudget - Budget oder nil
// @date   2026-11-16 19:09
func fastScanBudgetOf(lister treeLister) *fastScanBudget {
	holder, ok := lister.(fastScanBudgetHolder)
	if !ok {
		return nil
	}
	return holder.scanFailureBudget()
}

// fastScanFailed behandelt einen Fehlversuch des Schnellwegs (Leerlauf,
// Zeitlimit, hängender Kanal - nie Esc allein): Der Schnellweg ist sofort
// für diese Verbindung aus (disableFastScan). Hat die Quelle ein Budget,
// wird nach der Lebendprüfung gezählt - sofort, wenn ihr Ergebnis schon
// feststeht, sonst im Hintergrund (nie aufhalten). Gezählt wird nur beim
// ersten Abschalten der Verbindung.
//
// @param lister - Quelle
// @param reason - Grund (Zeitlimit, Leerlauf, hängender Befehl)
// @param probe - Lebendprüfung, gestartet beim Abbruch
// @date   2026-11-16 19:09
func (r *copyRun) fastScanFailed(lister treeLister, reason error, probe *liveProbe) {
	if !r.disableFastScan(lister, reason) {
		return
	}
	budget := fastScanBudgetOf(lister)
	if budget == nil {
		// Kein Zähler: wie bis Build 91 (inheritFastScanOff übernimmt die
		// Abschaltung in die neue Verbindung)
		return
	}
	select {
	case <-probe.done:
		r.judgeFastScanFailure(budget, probe.verdict)
		return
	default:
	}
	finish := budget.track()
	go func() {
		defer finish()
		<-probe.done
		r.judgeFastScanFailure(budget, probe.verdict)
	}()
}

// judgeFastScanFailure zählt einen Fehlversuch bzw. bei einem Netzabriss
// einen Netzabriss (getrennt) und schreibt das Ergebnis als eine Zeile ins
// Protokoll.
//
// @param budget - Budget der Verbindungskette
// @param verdict - Ergebnis der Lebendprüfung
// @date   2026-11-16 19:31
func (r *copyRun) judgeFastScanFailure(budget *fastScanBudget, verdict liveVerdict) {
	if verdict == liveDead {
		n := budget.countLiveDrop()
		if n >= fastScanMaxLiveDrops {
			r.logScan("find: Netzabriss %d von %d (Verbindung antwortet nicht), zählt nicht als Fehlversuch, SFTP ab jetzt bis Sitzungsende", n, fastScanMaxLiveDrops)
			return
		}
		r.logScan("find: Netzabriss %d von %d (Verbindung antwortet nicht), zählt nicht als Fehlversuch", n, fastScanMaxLiveDrops)
		return
	}
	note := "Verbindung antwortet"
	if verdict == liveUnknown {
		note = "Verbindung nicht prüfbar"
	}
	n := budget.countFailure()
	if n >= fastScanMaxFailures {
		r.logScan("find: Fehlversuch %d von %d (%s), SFTP ab jetzt bis Sitzungsende", n, fastScanMaxFailures, note)
		return
	}
	r.logScan("find: Fehlversuch %d von %d (%s), nach dem Neuverbinden neuer Versuch", n, fastScanMaxFailures, note)
}
