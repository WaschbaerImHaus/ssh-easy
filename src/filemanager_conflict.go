// Paket main - Datei-Manager (MC-Modus): Rückfragen beim Überschreiben,
// ohne das Kopieren anzuhalten (Build 94, Teil T11)
//
// Nutzerwunsch (2026-12-07, wörtlich): „sollte es eine rückfrage wegen
// überschreiben geben dann kopiere im hintergrund weiter bei denen wo nichts
// überschrieben wird. so dass diese eine datei nicht alles aufhält.“
//
// Bis Build 93 stellte dispatch die Rückfrage selbst und wartete auf die
// Antwort; neue Aufträge stockten, nur schon laufende Arbeiter machten
// weiter. Jetzt gilt:
//   - dispatch legt einen Eintrag mit vorhandenem Ziel (Policy „fragen“) in
//     eine Warteschlange (conflictQueue) und arbeitet sofort mit allen
//     anderen Einträgen weiter.
//   - EINE eigene Goroutine (resolveQueue, der „Auflöser“) nimmt die
//     wartenden Einträge in Erfassungsreihenfolge heraus und stellt die
//     Rückfragen nacheinander. Dateien übergibt sie danach den Arbeitern,
//     Symlinks legt sie selbst an.
//   - „Alle“, „Keine“, „alle wenn neuer“, „alle wenn größer“ gelten auch für
//     schon wartende Einträge: Der Auflöser liest die Policy bei jedem
//     Eintrag neu (r.policy nur unter r.mu).
//   - Vor dem Überschreiben wird das Ziel frisch per Lstat geprüft (es kann
//     sich in der Wartezeit geändert haben): verschwunden = ohne Rückfrage
//     kopieren, inzwischen ein Verzeichnis = Typfehler wie bisher, „neuer“/
//     „größer“ mit dem frischen Stand. Nach einer Antwort im Dialog (der
//     lange offen stehen kann) wird noch einmal geprüft.
//   - Elternverzeichnisse bleiben „offen“: copyAll kehrt erst zurück, wenn
//     die Schlange leer und alle Arbeiter fertig sind. finishDirs (Rechte am
//     Ende) und removeMovedDirs (F6: leere Quellverzeichnisse löschen)
//     laufen erst danach - also auch erst nach den wartenden Einträgen.
//   - Build-58-Regel: Ein wartender Eintrag trägt den Auftrag seines
//     Elternverzeichnisses mit; der Auflöser wartet darauf und fragt unter
//     einem gescheiterten Elternverzeichnis nie per Lstat (Audit Build 81).
//   - Esc in der Rückfrage bricht wie bisher den ganzen Vorgang ab.
//   - Speicher: höchstens copyMaxPendingConflicts wartende Einträge; ist die
//     Schlange voll, wartet dispatch (Gegendruck).
//   - Gleicher Zielname ohne Groß-/Kleinschreibung (README/readme): Wartet
//     ein Eintrag mit demselben Schlüssel (looseTargetKey) schon in der
//     Schlange, geht auch jeder spätere Eintrag mit diesem Schlüssel durch
//     die Schlange - auch ohne vorhandenes Ziel. Der Auflöser wartet vor der
//     frischen Prüfung, bis seine eigenen Übertragungen fertig sind
//     (queueJobs). Sonst könnte die zweite Datei die erste still ersetzen
//     (beim Verschieben: beide Quellen weg, Review Build 78).
//
// Die Oberfläche (tui_filemanager_copy.go) zeigt während der Rückfrage den
// weiterlaufenden Fortschritt (copyProgressBox) und die Zahl der wartenden
// Rückfragen (copyProgress.queuedConflicts).
//
// @author Kurt Ingwer
// @date   2026-12-07 12:56
package main

import (
	"context"
	"errors"
	"os"
	"path"
	"sync"
	"time"
)

// copyMaxPendingConflicts - so viele Einträge dürfen höchstens auf eine
// Rückfrage warten; danach wartet dispatch, bis eine Antwort Platz schafft
// (Gegendruck, Variable, damit Tests sie verkleinern können).
var copyMaxPendingConflicts = 100_000

// copyQueueCompactMin - ab so vielen schon herausgenommenen Einträgen am
// Anfang wird der Speicher der Schlange zusammengeschoben (sonst bliebe der
// verbrauchte Anfang bis zum nächsten Leerlauf belegt).
const copyQueueCompactMin = 1024

// pendingConflict ist ein Eintrag, der auf seine Rückfrage wartet (oder
// wegen eines gleichen Zielnamens in der Schlange der Reihe nach erledigt
// wird). Quell- und Zielpfad werden aus node.rel neu gebildet (spart bei
// 100.000 wartenden Einträgen Speicher).
type pendingConflict struct {
	// Erfasster Eintrag (Datei oder Symlink)
	node copyNode
	// Symlink: Linkziel aus der Quelle (schon in dispatch gelesen)
	isLink     bool
	linkTarget string
	// Auftrag des in diesem Lauf neu angelegten Elternverzeichnisses
	// (nil = es gab es schon)
	parent *dirJob
	// Ein früherer Eintrag mit gleichem Schlüssel (looseTargetKey) lief schon
	// durch die Schlange: vor der frischen Prüfung dessen Übertragung abwarten
	collided bool
}

// conflictQueue ist die Warteschlange der Rückfragen: dispatch legt hinein
// (push), der Auflöser nimmt heraus (pop). Höchstens limit Einträge warten.
type conflictQueue struct {
	mu sync.Mutex
	// Wartende Einträge ab Index head (davor: schon herausgenommen)
	items []pendingConflict
	head  int
	// Keine weiteren Einträge (dispatch ist fertig)
	closed bool
	// Weckt den Auflöser (Kapazität 1, Senden nie blockierend)
	notify chan struct{}
	// Freie Plätze (Elemente ohne Größe: kein Speicher für 100.000 Plätze)
	slots chan struct{}
}

// newConflictQueue legt eine leere Warteschlange an.
//
// @param limit - höchstens so viele wartende Einträge (mindestens 1)
// @return *conflictQueue - Warteschlange
// @date   2026-12-07 12:56
func newConflictQueue(limit int) *conflictQueue {
	return &conflictQueue{
		notify: make(chan struct{}, 1),
		slots:  make(chan struct{}, max(limit, 1)),
	}
}

// push legt einen Eintrag hinten an. Ist die Schlange voll, wartet push auf
// einen freien Platz (Gegendruck) oder den Abbruch.
//
// @param ctx - Abbruch-Kontext
// @param item - Eintrag
// @return bool - false = abgebrochen (nichts angelegt)
// @date   2026-12-07 12:56
func (q *conflictQueue) push(ctx context.Context, item pendingConflict) bool {
	select {
	case q.slots <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	q.mu.Lock()
	q.items = append(q.items, item)
	q.mu.Unlock()
	q.wake()
	return true
}

// close meldet, dass keine Einträge mehr kommen; pop liefert danach noch die
// wartenden und dann false.
//
// @date   2026-12-07 12:56
func (q *conflictQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.wake()
}

// wake weckt einen wartenden pop (nie blockierend).
//
// @date   2026-12-07 12:56
func (q *conflictQueue) wake() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

// pop nimmt den vordersten Eintrag heraus und wartet, solange die Schlange
// leer, aber noch nicht geschlossen ist.
//
// @param ctx - Abbruch-Kontext
// @return pendingConflict - Eintrag
// @return bool - false = Schlange leer und geschlossen, oder Abbruch
// @date   2026-12-07 12:56
func (q *conflictQueue) pop(ctx context.Context) (pendingConflict, bool) {
	for {
		if ctx.Err() != nil {
			return pendingConflict{}, false
		}
		q.mu.Lock()
		if q.head < len(q.items) {
			item := q.items[q.head]
			// Platz im Speicher freigeben (FileInfo, Namen)
			q.items[q.head] = pendingConflict{}
			q.head++
			q.compactLocked()
			q.mu.Unlock()
			// Ein Platz ist wieder frei: ein wartendes push darf weiter
			<-q.slots
			return item, true
		}
		closed := q.closed
		q.mu.Unlock()
		if closed {
			return pendingConflict{}, false
		}
		select {
		case <-q.notify:
		case <-ctx.Done():
			return pendingConflict{}, false
		}
	}
}

// compactLocked gibt den verbrauchten Anfang der Schlange frei: leer =
// von vorn beginnen, sonst ab copyQueueCompactMin herausgenommenen
// Einträgen (und mehr als der Hälfte) den Rest nach vorn schieben. q.mu ist
// gesperrt.
//
// @date   2026-12-07 12:56
func (q *conflictQueue) compactLocked() {
	switch {
	case q.head == len(q.items):
		q.items, q.head = q.items[:0], 0
	case q.head >= copyQueueCompactMin && q.head*2 >= len(q.items):
		n := copy(q.items, q.items[q.head:])
		clear(q.items[n:])
		q.items, q.head = q.items[:n], 0
	}
}

// waiting liefert die Zahl der wartenden Einträge (ohne den gerade
// gefragten; für die Anzeige und für Tests).
//
// @return int - wartende Einträge
// @date   2026-12-07 12:56
func (q *conflictQueue) waiting() int {
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items) - q.head
}

// conflictStep sagt dispatch, wie es mit einer Datei bzw. einem Symlink
// weitergeht.
type conflictStep int

const (
	// stepCopy - jetzt kopieren (kein Ziel oder Policy sagt überschreiben)
	stepCopy conflictStep = iota
	// stepSkip - nicht kopieren (Typfehler oder Policy sagt behalten;
	// Fehler bzw. "unvollständig" ist schon vermerkt)
	stepSkip
	// stepQueue - in die Warteschlange (Rückfrage oder gleicher Zielname)
	stepQueue
)

// currentPolicy liefert die für alle weiteren Rückfragen geltende Regel
// (der Auflöser setzt sie, dispatch liest sie).
//
// @return copyOverwritePolicy - Regel
// @date   2026-12-07 12:56
func (r *copyRun) currentPolicy() copyOverwritePolicy {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.policy
}

// setPolicy setzt die Regel für alle weiteren (auch schon wartenden) Einträge.
//
// @param policy - neue Regel
// @date   2026-12-07 12:56
func (r *copyRun) setPolicy(policy copyOverwritePolicy) {
	r.mu.Lock()
	r.policy = policy
	r.mu.Unlock()
}

// policyOverwrites wertet eine feste Regel für ein vorhandenes Ziel aus.
// policyAsk und policyNone ergeben false.
//
// @param policy - Regel
// @param src - Angaben der Quelle
// @param existing - Angaben des vorhandenen Ziels
// @return bool - true = überschreiben
// @date   2026-12-07 12:56
func policyOverwrites(policy copyOverwritePolicy, src, existing os.FileInfo) bool {
	switch policy {
	case policyAll:
		return true
	case policyNewer:
		// Sekundengenau vergleichen (SFTP überträgt nur ganze Sekunden)
		return src.ModTime().Truncate(time.Second).After(existing.ModTime().Truncate(time.Second))
	case policyLarger:
		return src.Size() > existing.Size()
	}
	return false
}

// conflictStep entscheidet in dispatch über eine Datei bzw. einen Symlink:
// kein Ziel = kopieren (außer ein gleicher Zielname wartet schon in der
// Schlange), Ziel ist ein Verzeichnis = Typfehler, sonst nach geltender
// Regel oder - bei „fragen“ - in die Schlange. Nur aus dispatch.
//
// @param node - Eintrag
// @param dstPath - Zielpfad
// @param existing - vorhandenes Ziel (nur wenn exists)
// @param exists - Ziel vorhanden?
// @return conflictStep - wie weiter
// @date   2026-12-07 12:56
func (r *copyRun) conflictStep(node copyNode, dstPath string, existing os.FileInfo, exists bool) conflictStep {
	collided := false
	if len(r.queuedKeys) > 0 {
		key, _ := looseTargetKey(node.rel)
		collided = r.queuedKeys[key]
	}
	if !exists {
		if collided {
			return stepQueue
		}
		return stepCopy
	}
	if existing.IsDir() {
		r.fail(node, dstPath, errTargetTypeMismatch)
		return stepSkip
	}
	policy := r.currentPolicy()
	if policy == policyAsk || collided {
		return stepQueue
	}
	if policyOverwrites(policy, node.info, existing) {
		return stepCopy
	}
	r.markIncomplete(node.top)
	return stepSkip
}

// enqueueConflict legt einen Eintrag in die Warteschlange und merkt seinen
// Zielschlüssel (spätere gleiche Namen gehen ebenfalls durch die Schlange).
// Wartet bei voller Schlange (Gegendruck). Nur aus dispatch.
//
// @param item - Eintrag (collided wird hier gesetzt)
// @return bool - false = abgebrochen
// @date   2026-12-07 12:56
func (r *copyRun) enqueueConflict(item pendingConflict) bool {
	key, _ := looseTargetKey(item.node.rel)
	item.collided = r.queuedKeys[key]
	r.queuedKeys[key] = true
	if !r.queue.push(r.ctx, item) {
		return false
	}
	// Anzeige „weitere Rückfragen“ aktuell halten (gedrosselt)
	r.sendProgress(false)
	return true
}

// resolveQueue ist der Auflöser (eigene Goroutine, siehe Dateikopf): Er
// erledigt die wartenden Einträge der Reihe nach, bis die Schlange leer und
// geschlossen ist oder der Vorgang abgebrochen wurde.
//
// @param jobs - Aufträge an die Arbeiter (bleibt offen, bis resolveQueue
// zurückkehrt)
// @date   2026-12-07 12:56
func (r *copyRun) resolveQueue(jobs chan<- copyJob) {
	for {
		item, ok := r.queue.pop(r.ctx)
		if !ok {
			return
		}
		if !r.resolveQueued(item, jobs) {
			return
		}
	}
}

// resolveQueued erledigt einen wartenden Eintrag: auf das Elternverzeichnis
// warten, frisch prüfen und ggf. fragen (decideQueued), dann die Datei einem
// Arbeiter übergeben bzw. den Symlink anlegen.
//
// @param item - Eintrag
// @param jobs - Aufträge an die Arbeiter
// @return bool - false = Vorgang abgebrochen
// @date   2026-12-07 12:56
func (r *copyRun) resolveQueued(item pendingConflict, jobs chan<- copyJob) bool {
	node := item.node
	if item.collided {
		// Gleicher Zielname lief schon durch die Schlange: dessen Übertragung
		// abwarten, sonst sähe die frische Prüfung den alten Stand. Nur der
		// Auflöser ruft Add und Wait (kein gleichzeitiges Add aus null)
		r.queueJobs.Wait()
	}
	if r.ctx.Err() != nil {
		return false
	}
	if !item.parent.wait() {
		// Elternverzeichnis nicht angelegt (Fehler schon gemeldet): nie per
		// Lstat nachsehen (Audit Build 81), übersprungen
		if r.ctx.Err() != nil {
			return false
		}
		r.countSkipped(node)
		return true
	}
	overwrite, ok := r.decideQueued(item)
	if !ok {
		return false
	}
	if !overwrite {
		r.countDone(node, node.info.Size())
		return true
	}
	srcPath := path.Join(r.req.srcDir, node.rel)
	dstPath := path.Join(r.req.dstDir, node.rel)
	if item.isLink {
		r.placeSymlink(node, srcPath, dstPath, item.linkTarget)
		return true
	}
	r.queueJobs.Add(1)
	select {
	case jobs <- copyJob{node: node, srcPath: srcPath, dstPath: dstPath, parent: item.parent, wg: &r.queueJobs}:
		return true
	case <-r.ctx.Done():
		r.queueJobs.Done()
		return false
	}
}

// decideQueued entscheidet für einen wartenden Eintrag, ob er (über)
// geschrieben wird - mit frischem Stand des Ziels (siehe Dateikopf).
// Fehler und "unvollständig" werden hier vermerkt.
//
// @param item - Eintrag
// @return bool - true = jetzt schreiben
// @return bool - false = Vorgang abgebrochen (Esc in der Rückfrage)
// @date   2026-12-07 12:56
func (r *copyRun) decideQueued(item pendingConflict) (bool, bool) {
	node := item.node
	dstPath := path.Join(r.req.dstDir, node.rel)
	existing, exists, handled := r.freshTarget(node, dstPath)
	if handled {
		return false, true
	}
	if !exists {
		// Ziel inzwischen weg: nichts zu überschreiben, keine Rückfrage
		return true, true
	}
	policy := r.currentPolicy()
	if policy == policyAsk {
		answer, ok := r.ask(dstPath, node.info, existing)
		if !ok {
			r.setCancelled()
			return false, false
		}
		switch answer {
		case copyAnswerSkip:
			r.markIncomplete(node.top)
			return false, true
		case copyAnswerSkipAll:
			r.setPolicy(policyNone)
			r.markIncomplete(node.top)
			return false, true
		case copyAnswerOverwriteAll:
			policy = policyAll
		case copyAnswerOverwriteNewer:
			policy = policyNewer
		case copyAnswerOverwriteLarger:
			policy = policyLarger
		}
		if policy != policyAsk {
			// Gilt ab jetzt auch für alle wartenden Einträge
			r.setPolicy(policy)
		}
		// Die Rückfrage kann lange offen gewesen sein: vor dem Überschreiben
		// erneut prüfen
		existing, exists, handled = r.freshTarget(node, dstPath)
		if handled {
			return false, true
		}
		if !exists {
			return true, true
		}
		if answer == copyAnswerOverwrite {
			return true, true
		}
	}
	overwrite := policyOverwrites(policy, node.info, existing)
	if !overwrite {
		r.markIncomplete(node.top)
	}
	return overwrite, true
}

// freshTarget prüft das Ziel eines wartenden Eintrags frisch per Lstat.
// Ein Verzeichnis am Ziel ist ein Typfehler (wie bisher), jeder andere
// Fehler als "nicht vorhanden" wird gemeldet - beides gilt als erledigt.
//
// @param node - Eintrag
// @param dstPath - Zielpfad
// @return os.FileInfo - vorhandenes Ziel (nur wenn exists)
// @return bool - exists: Ziel vorhanden (Datei oder Symlink)
// @return bool - handled: Fehler vermerkt, nicht schreiben
// @date   2026-12-07 12:56
func (r *copyRun) freshTarget(node copyNode, dstPath string) (os.FileInfo, bool, bool) {
	info, err := r.req.dst.Lstat(dstPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, false, false
	case err != nil:
		r.fail(node, dstPath, err)
		return nil, false, true
	case info.IsDir():
		r.fail(node, dstPath, errTargetTypeMismatch)
		return nil, false, true
	}
	return info, true, false
}
