// Paket main - Datei-Manager: neue Verzeichnisse gebündelt anlegen (Build 92)
//
// Heute legt startDirJob jedes neue Verzeichnis einzeln an (Mkdir + chmod
// 0700, zwei Rundreisen nacheinander; Geschwister gleichzeitig, Kinder erst
// nach dem Elternverzeichnis). Bei Bäumen mit Tausenden Verzeichnissen und
// hoher Latenz sind das Minuten, und dispatch wartet an copyMaxPendingDirs.
//
// Bündeln: Ist ein Verzeichnis X am Ziel NEU, ist sein ganzer Teilbaum neu.
// X selbst entsteht weiter per startDirJob (sein Elternverzeichnis gehört
// womöglich anderen - dort zählt nur der heutige, geprüfte Weg). Sobald X
// angelegt ist, prüft Lstat X: echtes Verzeichnis mit Rechten genau 0700
// (startDirJob übergeht einen gescheiterten chmod - dann wird NICHT
// gebündelt, sondern jedes Verzeichnis auf dem heutigen Weg angelegt);
// dabei wird der Besitzer (UID) von X gemerkt. Dann legt EIN Befehl
// "xargs -0 mkdir -m 0700 --" alle Verzeichnisse darunter an, Eltern vor
// Kindern (Reihenfolge der Erfassung: Tiefensuche, Verzeichnis vor Inhalt).
// Nach Exit 0 prüft ein Lstat per SFTP das zuletzt angelegte Verzeichnis:
// Fehlt es oder ist es kein echtes Verzeichnis, hat mkdir einen anderen
// Baum gesehen als SFTP (Wrapper, Container, anderer Benutzer hinter
// "Subsystem sftp") - dann heutiger Weg für das Bündel und kein mkdir-Bündel
// mehr auf dieser Verbindung. Sonst gelten die Aufträge aller dieser
// Verzeichnisse als erledigt.
//   - Festes Arbeitsverzeichnis (Audit Build 92, wie beim Löschen): Der
//     Befehl wechselt per "cd -P" nach X, prüft mit "pwd -P" gegen den
//     kanonischen Pfad von X und bekommt nur relative Pfade "./a", "./a/b"
//     (bulkJobInput). Ein späterer Austausch eines Vorfahren von X lenkt
//     mkdir nicht mehr um. Kopfprüfung gescheitert (Exit 90 bis 93): mkdir
//     lief nicht, heutiger Weg ohne Übernahme; bei 92 mkdir-Bündel für die
//     Verbindung aus. Weniger kritisch als beim Löschen (es entstehen nur
//     leere 0700-Verzeichnisse), aber einheitlich.
//   - Kein -p: Fehlt ein Elternverzeichnis oder existiert ein Ziel schon,
//     scheitert mkdir für diesen Eintrag - es wird nie in Vorhandenes
//     geschrieben.
//   - -m 0700: jedes Verzeichnis ist ab dem Anlegen nur für den Besitzer
//     zugänglich (heute für einen Moment mit Standardrechten). Die Regel
//     aus Build 58 bleibt: Dateien und Unterverzeichnisse warten auf den
//     Auftrag ihres Elternverzeichnisses.
//   - Exit ungleich 0 oder stderr: für jedes Verzeichnis des Teilbaums
//     (Eltern vor Kindern, Ebene für Ebene gleichzeitig) der heutige Weg:
//     Lstat; fehlt es, Mkdir + chmod 0700. Ein vorhandenes echtes
//     Verzeichnis gilt nur dann als von unserem mkdir angelegt, wenn es
//     Rechte genau 0700 und denselben Besitzer wie X hat (UID aus
//     sftp.FileStat; ohne UID nie). Ein fremdes Verzeichnis (zweiter
//     Kopiervorgang, Namenskollision, jemand war vor uns da) wird nie
//     übernommen: Mkdir meldet den Fehler wie bis Build 91 ("file already
//     exists" bzw. os.ErrExist), sein Inhalt wird übersprungen. Alles
//     andere ist ebenso ein Fehler für dieses Verzeichnis.
//   - Nur Server mit GNU coreutils (bulkAvailable) und ein kanonisches
//     Zielverzeichnis (RealPath == Fensterpfad, sonst könnten Befehl und
//     SFTP verschiedene Orte meinen). Erst ab bulkMkdirMin Verzeichnissen
//     (ein Exec-Kanal kostet selbst einige Rundreisen).
//   - Audit Build 81 bleibt: targetInfo wird für Verzeichnisse des Bündels
//     gar nicht gefragt (dispatch übernimmt direkt den Auftrag,
//     adoptBatchDir); unter einem gescheiterten Verzeichnis fragt targetInfo
//     weiterhin nie per Lstat.
//
// @author Kurt Ingwer
// @date   2026-11-30 13:55
package main

import (
	"errors"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/pkg/sftp"
)

// bulkMkdirMin - erst ab so vielen neuen Verzeichnissen unter einem neuen
// Verzeichnis wird gebündelt (Variable, damit Tests sie ändern können)
var bulkMkdirMin = 8

// errDirBatchTooLarge - die Pfade des Bündels überschreiten
// bulkMaxInputBytes (ein kleinerer Teilbaum darin darf es erneut versuchen)
var errDirBatchTooLarge = errors.New("dir batch: too much path data")

// dirBatch ist ein gebündeltes Anlegen der Verzeichnisse eines neuen
// Teilbaums.
type dirBatch struct {
	// Auftrag des neuen obersten Verzeichnisses X (startDirJob) und sein
	// Zielpfad
	root     *dirJob
	rootPath string
	// Besitzer von X (Lstat nach dem Anlegen; ownerKnown = UID geliefert).
	// Geschrieben in runDirBatch vor fallbackDirBatch, danach nur gelesen
	owner      uint32
	ownerKnown bool
	// Verzeichnisse unter X in Erfassungsreihenfolge, ihre Zielpfade und
	// der Index des Elternverzeichnisses (-1 = X)
	nodes   []copyNode
	paths   []string
	parents []int
	// Eigener Auftrag je Verzeichnis (Inhalt wartet darauf)
	jobs []*dirJob
	// Auftrag schon geschlossen?
	closed []bool
}

// planDirBatch plant für ein gerade neu angelegtes Verzeichnis (copyDir) das
// gebündelte Anlegen seines Teilbaums und startet es im Hintergrund. Passt
// etwas nicht (zu wenige Verzeichnisse, kein GNU coreutils, Pfad
// ungewöhnlich, zu viele Daten), bleibt alles beim heutigen Weg. Nur aus
// dispatch.
//
// @param root - neues Verzeichnis X
// @param rootDst - Zielpfad von X
// @param rootJob - Auftrag von X (startDirJob)
// @param rest - die auf X folgenden erfassten Einträge
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (r *copyRun) planDirBatch(root copyNode, rootDst string, rootJob *dirJob, rest []copyNode) {
	if r.batchSkip[root.rel] || r.ctx.Err() != nil || r.batchState == 2 || r.batchOff.Load() {
		return
	}
	// Teilbaum von X: in Tiefensuche direkt dahinter und zusammenhängend
	prefix := root.rel + "/"
	var members []copyNode
	for _, n := range rest {
		if !strings.HasPrefix(n.rel, prefix) {
			break
		}
		if n.info != nil && n.info.IsDir() {
			members = append(members, n)
		}
	}
	if len(members) < bulkMkdirMin {
		// Auch jeder kleinere Teilbaum darin ist zu klein
		for _, n := range members {
			r.batchSkip[n.rel] = true
		}
		return
	}
	execer := r.dirBatchExecer()
	if execer == nil {
		return
	}
	batch, err := r.buildDirBatch(rootDst, root, rootJob, members)
	if err != nil {
		if errors.Is(err, errDirBatchTooLarge) {
			// Ein kleinerer Teilbaum darin passt vielleicht: nicht vormerken
			r.logDirBatch("zu viele Daten, Anlegen über SFTP")
			return
		}
		// Ungewöhnliche Pfade: jeder Teilbaum darin enthielte sie ebenfalls
		// bzw. hätte denselben Grund - nicht je Unterverzeichnis neu prüfen
		// und protokollieren
		for _, n := range members {
			r.batchSkip[n.rel] = true
		}
		r.logDirBatch("Pfade ungewöhnlich, Anlegen über SFTP")
		return
	}
	// Ein offener Auftrag wie bei startDirJob (copyMaxPendingDirs)
	select {
	case r.dirPending <- struct{}{}:
	case <-r.ctx.Done():
		return
	}
	for k, n := range batch.nodes {
		r.batchJobs[n.rel] = batch.jobs[k]
	}
	r.inflight.Add(1)
	r.dirWG.Add(1)
	go func() {
		defer r.dirWG.Done()
		defer r.inflight.Done()
		defer func() { <-r.dirPending }()
		r.runDirBatch(batch, execer)
	}()
}

// buildDirBatch bildet und prüft die Zielpfade des Bündels: Jeder Pfad ist
// exakt Pfad des Elternverzeichnisses + "/" + geprüfter Name (bulkChildPath)
// und gleich dem Zielpfad, den dispatch und SFTP nutzen.
//
// @param rootDst - Zielpfad von X
// @param root - X
// @param rootJob - Auftrag von X
// @param members - Verzeichnisse unter X (Eltern vor Kindern)
// @return *dirBatch - Bündel
// @return error - nil = bündeln; errDirBatchTooLarge = Größengrenze;
// errBulkPath = Pfade ungewöhnlich
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (r *copyRun) buildDirBatch(rootDst string, root copyNode, rootJob *dirJob, members []copyNode) (*dirBatch, error) {
	dstDir := path.Clean(r.req.dstDir)
	if !validBulkPath(rootDst) || rootDst != path.Join(dstDir, root.rel) {
		return nil, errBulkPath
	}
	b := &dirBatch{
		root:     rootJob,
		rootPath: rootDst,
		nodes:    members,
		paths:    make([]string, len(members)),
		parents:  make([]int, len(members)),
		jobs:     make([]*dirJob, len(members)),
		closed:   make([]bool, len(members)),
	}
	index := map[string]int{root.rel: -1}
	size := 0
	for k, n := range members {
		parent, ok := index[path.Dir(n.rel)]
		if !ok {
			// Elternverzeichnis nicht im Bündel (kann bei Tiefensuche nicht
			// vorkommen): lieber heutiger Weg
			return nil, errBulkPath
		}
		parentPath := rootDst
		if parent >= 0 {
			parentPath = b.paths[parent]
		}
		p, ok := bulkChildPath(parentPath, path.Base(n.rel))
		if !ok || p != path.Join(dstDir, n.rel) || !insideDir(rootDst, p) {
			return nil, errBulkPath
		}
		size += len(p) + 1
		if size > bulkMaxInputBytes {
			return nil, errDirBatchTooLarge
		}
		b.paths[k], b.parents[k] = p, parent
		b.jobs[k] = &dirJob{done: make(chan struct{})}
		index[n.rel] = k
	}
	return b, nil
}

// dirBatchExecer prüft einmal pro Lauf, ob am Ziel gebündelt werden darf:
// Massenbefehle verfügbar (einmal pro Verbindung) und Zielverzeichnis
// kanonisch. Nur aus dispatch.
//
// @return bulkExecer - Massenbefehle (nil = heutiger Weg)
// @date   2026-11-16 22:48
func (r *copyRun) dirBatchExecer() bulkExecer {
	switch r.batchState {
	case 1:
		return r.batchExec
	case 2:
		return nil
	}
	r.batchState = 2
	execer := bulkExecerOf(r.req.dst)
	if execer == nil {
		return nil
	}
	ok, note, err := execer.bulkAvailable(r.ctx, bulkMakeDirs)
	r.logDirBatch(note)
	if err != nil || !ok {
		return nil
	}
	real, err := r.req.dst.RealPath(r.req.dstDir)
	if err != nil || !path.IsAbs(real) || path.Clean(real) != path.Clean(r.req.dstDir) {
		r.logDirBatch("Zielverzeichnis nicht kanonisch, Anlegen über SFTP")
		return nil
	}
	r.batchState, r.batchExec = 1, execer
	return execer
}

// adoptBatchDir übernimmt in dispatch ein Verzeichnis, das das Bündel
// anlegt: Auftrag, leere Zielliste, Rechte am Ende (finishDirs), beim
// Verschieben das Aufräumen. Der Name zählt für Kollisionen wie bei
// targetInfo (README/readme).
//
// @param node - Verzeichnis
// @param dstPath - Zielpfad
// @param job - Auftrag aus dem Bündel
// @date   2026-11-16 22:48
func (r *copyRun) adoptBatchDir(node copyNode, dstPath string, job *dirJob) {
	key, _ := looseTargetKey(node.rel)
	r.assigned[key] = true
	r.dirJobs[node.rel] = job
	r.rememberMovedDir(node)
	r.dstDirs[dstPath] = newTargetListing(nil)
	r.createdDirs = append(r.createdDirs, node)
}

// runDirBatch führt das Bündel aus (eigene Goroutine): erst auf X warten
// und X prüfen (echtes Verzeichnis, genau 0700, Besitzer merken), dann der
// mkdir-Befehl (festes Arbeitsverzeichnis X, relative Pfade) und die
// Gegenprobe per SFTP; bei Fehler der heutige Weg je Verzeichnis, bei
// gescheiterter Kopfprüfung ohne Übernahme. Am Ende sind alle Aufträge
// geschlossen.
//
// @param b - Bündel
// @param execer - Massenbefehle des Ziels
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func (r *copyRun) runDirBatch(b *dirBatch, execer bulkExecer) {
	defer func() {
		for k := range b.jobs {
			b.finish(k, b.jobs[k].ok)
		}
	}()
	if !b.root.wait() {
		// X gescheitert (Fehler schon gemeldet) oder Abbruch: still
		// übersprungen wie Kinder eines gescheiterten Verzeichnisses
		if r.ctx.Err() != nil {
			r.setCancelled()
		}
		return
	}
	if r.ctx.Err() != nil {
		r.setCancelled()
		return
	}
	// X nachweislich nur für uns? startDirJob übergeht einen gescheiterten
	// chmod; dann wird nicht gebündelt (heutiger Weg, nichts übernommen)
	rootInfo, err := r.req.dst.Lstat(b.rootPath)
	if err != nil || !privateRealDir(rootInfo) {
		r.logDirBatch("neues Verzeichnis nicht nachweislich 0700, Anlegen über SFTP")
		r.fallbackDirBatch(b, false)
		return
	}
	b.owner, b.ownerKnown = fileOwnerUID(rootInfo)
	// mkdir bekommt nur relative Pfade "./a", "./a/b" nach "cd -P" in X;
	// pwd -P muss X sein (bulkMkdirCommand, bulkJobInput). bulkJobInput
	// nimmt das Elternverzeichnis des ersten Pfads als Arbeitsverzeichnis:
	// Das muss genau X sein (buildDirBatch sorgt dafür; hier fail-closed
	// noch einmal geprüft)
	if path.Dir(b.paths[0]) != b.rootPath {
		r.logDirBatch("Pfade ungewöhnlich, Anlegen über SFTP")
		r.fallbackDirBatch(b, false)
		return
	}
	err = execer.runBulk(r.ctx, bulkMakeDirs, b.paths)
	if r.ctx.Err() != nil {
		// Esc: mkdir abgebrochen (KILL); schon Angelegtes bleibt leer mit 0700
		r.setCancelled()
		return
	}
	if code, guard := bulkGuardCode(err); guard {
		// Kopfprüfung gescheitert: mkdir lief NICHT, also nichts übernehmen
		// (adopt = false). Bei 92 (X nicht kanonisch bzw. ausgetauscht)
		// mkdir-Bündel für die Verbindung aus
		if bulkGuardDisables(code) {
			r.batchOff.Store(true)
			disableBulkCommand(execer, bulkMakeDirs)
			r.logDirBatch("mkdir nicht ausgeführt, Kopfprüfung gescheitert (Exit " + strconv.Itoa(code) + ": Verzeichnis nicht kanonisch oder ausgetauscht), mkdir für die Verbindung aus, Anlegen über SFTP: " + bulkLogText(err.Error()))
		} else {
			r.logDirBatch("mkdir nicht ausgeführt, Kopfprüfung gescheitert (Exit " + strconv.Itoa(code) + "), Anlegen über SFTP: " + bulkLogText(err.Error()))
		}
		r.fallbackDirBatch(b, false)
		return
	}
	if err != nil {
		r.logDirBatch("mkdir unvollständig, Rest über SFTP: " + bulkLogText(err.Error()))
		r.fallbackDirBatch(b, true)
		return
	}
	// Dem Exit-Code allein wird nicht geglaubt: Sieht SFTP das zuletzt
	// angelegte (bei Tiefensuche ein tiefstes) Verzeichnis?
	last := b.paths[len(b.paths)-1]
	if info, statErr := r.req.dst.Lstat(last); statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		r.batchOff.Store(true)
		disableBulkCommand(execer, bulkMakeDirs)
		r.logDirBatch("mkdir sieht einen anderen Baum als SFTP, mkdir für die Verbindung aus, Anlegen über SFTP")
		// Nichts übernehmen: was SFTP vorfindet, hat nicht unser mkdir angelegt
		r.fallbackDirBatch(b, false)
		return
	}
	for k := range b.jobs {
		b.jobs[k].ok = true
	}
	r.logDirBatch("mkdir für " + strconv.Itoa(len(b.paths)) + " Verzeichnisse")
}

// fallbackDirBatch legt jedes Verzeichnis des Bündels auf dem heutigen Weg
// an - Ebene für Ebene, die Verzeichnisse einer Ebene gleichzeitig
// (höchstens copyParallel, dirSlots). Ein fertiges Verzeichnis gibt seinen
// Inhalt sofort frei.
//
// @param b - Bündel
// @param adopt - true = unser mkdir lief (Exit ungleich 0): ein vorhandenes
// Verzeichnis mit 0700 und dem Besitzer von X gilt als unseres
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (r *copyRun) fallbackDirBatch(b *dirBatch, adopt bool) {
	levels := map[int][]int{}
	deepest := 0
	for k, n := range b.nodes {
		depth := strings.Count(n.rel, "/")
		levels[depth] = append(levels[depth], k)
		deepest = max(deepest, depth)
	}
	for depth := 0; depth <= deepest; depth++ {
		level := levels[depth]
		if len(level) == 0 {
			continue
		}
		parallelEach(len(level), copyParallel, func(i int) {
			k := level[i]
			if parent := b.parents[k]; parent >= 0 && !b.jobs[parent].ok {
				// Elternverzeichnis gescheitert: still übersprungen
				b.finish(k, false)
				return
			}
			if r.ctx.Err() != nil {
				r.setCancelled()
				b.finish(k, false)
				return
			}
			r.dirSlots <- struct{}{}
			ok := r.fallbackDir(b, b.nodes[k], b.paths[k], adopt)
			<-r.dirSlots
			b.finish(k, ok)
		})
	}
}

// fallbackDir legt ein Verzeichnis des Bündels auf dem heutigen Weg an
// (siehe Dateikopf). Ein vorhandenes Verzeichnis wird nur übernommen, wenn
// adopt gilt und es genau 0700 hat und denselben Besitzer wie X; sonst
// versucht Mkdir das Anlegen und meldet - wie bis Build 91 - den Fehler
// des Servers ("file already exists" bzw. os.ErrExist).
//
// @param b - Bündel (Besitzer von X)
// @param node - Verzeichnis
// @param p - Zielpfad
// @param adopt - vorhandene eigene Verzeichnisse übernehmen?
// @return bool - true = angelegt bzw. übernommen (0700)
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (r *copyRun) fallbackDir(b *dirBatch, node copyNode, p string, adopt bool) bool {
	info, err := r.req.dst.Lstat(p)
	switch {
	case err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0:
		if adopt && b.ownerKnown && privateRealDir(info) {
			if uid, ok := fileOwnerUID(info); ok && uid == b.owner {
				// Von unserem mkdir angelegt (0700, unser Besitzer, im
				// Verzeichnis X, das nur uns gehört)
				return true
			}
		}
		// Fremd oder nicht nachweislich unseres: nie übernehmen
		if err := r.req.dst.Mkdir(p); err != nil {
			r.fail(node, p, err)
			return false
		}
		// Inzwischen verschwunden und nun von uns angelegt
		_ = r.req.dst.Chmod(p, 0o700)
		return true
	case err == nil:
		r.fail(node, p, errTargetTypeMismatch)
		return false
	case errors.Is(err, os.ErrNotExist):
		if err := r.req.dst.Mkdir(p); err != nil {
			r.fail(node, p, err)
			return false
		}
		// Während des Kopierens nur für den Besitzer zugänglich
		_ = r.req.dst.Chmod(p, 0o700)
		return true
	default:
		r.fail(node, p, err)
		return false
	}
}

// privateRealDir meldet, ob info ein echtes Verzeichnis (kein Symlink) mit
// Rechten genau 0700 beschreibt.
//
// @param info - Lstat-Angaben
// @return bool - true = echtes Verzeichnis, Mode&0777 == 0700
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func privateRealDir(info os.FileInfo) bool {
	return info != nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm() == 0o700
}

// fileOwnerUID liefert die UID des Besitzers aus SFTP-Angaben
// (sftp.FileStat in Sys()). Andere Dateisysteme liefern keine.
//
// @param info - Lstat-Angaben
// @return uint32 - UID
// @return bool - false = keine UID bekannt
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func fileOwnerUID(info os.FileInfo) (uint32, bool) {
	if info == nil {
		return 0, false
	}
	st, ok := info.Sys().(*sftp.FileStat)
	if !ok || st == nil {
		return 0, false
	}
	return st.UID, true
}

// finish schließt den Auftrag eines Verzeichnisses (einmal; danach ist ok
// fest).
//
// @param k - Index im Bündel
// @param ok - angelegt?
// @date   2026-11-16 22:48
func (b *dirBatch) finish(k int, ok bool) {
	if b.closed[k] {
		return
	}
	b.closed[k] = true
	b.jobs[k].ok = ok
	close(b.jobs[k].done)
}

// logDirBatch schreibt eine Zeile über das gebündelte Anlegen ins Protokoll.
//
// @param msg - Text (Teile vom Server schon bereinigt; leer = nichts)
// @date   2026-11-16 22:48
func (r *copyRun) logDirBatch(msg string) {
	if msg == "" || r.req.logf == nil {
		return
	}
	r.req.logf("%s", "Datei-Manager: Verzeichnisse anlegen: "+msg)
}
