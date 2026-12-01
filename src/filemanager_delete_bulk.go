// Paket main - Datei-Manager: F8 Löschen per rm auf dem Server (Build 92)
//
// Auf Servern mit GNU coreutils (bulkAvailable, filemanager_exec.go) löscht
// EIN Befehl "xargs -0 rm -rf --one-file-system --" alle markierten
// obersten Einträge samt Inhalt, statt jeden Eintrag einzeln per SFTP
// (Lstat, ReadDir, Kettenprüfung, Remove - bei großen Bäumen Minuten).
//
// Vorher bleiben ALLE heutigen Prüfungen der obersten Einträge (fail-closed,
// jede Abweichung heißt: dieser Eintrag geht den heutigen Weg):
//   - Name sicher (safeCopyName, schon in runDelete)
//   - Fensterverzeichnis unverändert: Zustand wie beim Start
//     (panelDirUnchanged) UND RealPath == kanonisches Fensterverzeichnis
//   - Eintrag per Lstat: vorhanden, kein Symlink (einen Symlink löscht der
//     heutige Weg mit einem Remove, RealPath würde ihm folgen)
//   - Verzeichnis: Lstat-Kette plus RealPath == kanonisches
//     Fensterverzeichnis + "/" + Name (unchanged, wie beim Betreten heute);
//     andere Einträge: RealPath == kanonisches Fensterverzeichnis + "/" + Name
//   - RealPath nie allein: ohne RealPath (base leer) gibt es kein rm
//
// Die Kettenprüfung je Unterverzeichnis übernimmt GNU rm selbst: Es steigt
// per openat/fts mit O_NOFOLLOW ab und folgt keinem Symlink, auch keinem,
// der während des Löschens untergeschoben wird. So vom Nutzer entschieden
// (2026-11-16). --preserve-root ist bei GNU rm Standard. --one-file-system
// lässt ein eingehängtes Unterverzeichnis samt Inhalt stehen; danach löscht
// der heutige Weg dessen Inhalt wie bis Build 91 - kein zusätzlicher
// Schutz, nur dasselbe Verhalten wie bisher.
//
// Sieht rm denselben Baum wie SFTP? (Wrapper, Container oder ein anderer
// Benutzer hinter "Subsystem sftp" könnten das ändern.) Dafür legt SFTP
// unmittelbar vor dem Befehl eine Prüfdatei im Fensterverzeichnis an
// (exklusiv, 0600, Name wie tempProbeName: .ssh-easy-probe-<hex>.tmp); sie
// ist der LETZTE Pfad des rm-Aufrufs. Kann sie nicht angelegt werden
// (keine Schreibrechte), gibt es kein rm. Ist sie danach per SFTP-Lstat
// noch da, hat rm einen anderen Baum gesehen: rm wird für die Verbindung
// gesperrt (disableBulkCommand), die Prüfdatei per SFTP gelöscht, und jeder
// oberste Eintrag, den SFTP noch sieht, läuft über den heutigen Weg (was
// SFTP nicht mehr sieht, ist fort und wird nicht als Fehler gemeldet). Nur
// ein eindeutiges "existiert nicht" gilt als Beleg.
//
// Damit der Beleg nicht erst NACH dem Löschen kommt (rm in einem anderen
// Baum hätte dort gleichnamige Einträge schon gelöscht), läuft vor dem
// ersten echten rm einer Verbindung ein Vorab-Lauf (verifyBulkTree):
// derselbe feste Befehl mit NUR einer Prüfdatei, danach Lstat per SFTP.
// Nur ein eindeutiges "existiert nicht" gibt rm frei (gemerkt an sftpFS,
// bulkTreeVerifier); sonst ist rm für die Verbindung gesperrt, die
// Prüfdatei wird vorsichtig entfernt (removeBulkProbe) und es gilt der
// heutige Weg. Esc im Vorab-Lauf: kein rm, wie jeder Abbruch.
//
// Danach prüft Lstat jeden obersten Eintrag; dem Exit-Code wird nie
// geglaubt. Was noch existiert (keine Rechte, anderes Dateisystem, rm
// unvollständig), läuft durch den heutigen Weg mit voller Kettenprüfung und
// den heutigen Einzelfehlern - der Nutzer sieht dieselben Meldungen wie
// bisher. Exit-Code und stderr gehen nur bereinigt ins Log.
//
// Festes Arbeitsverzeichnis (Audit Build 92, Fund HOCH): Bis dahin bekam rm
// absolute Pfade. Der Kernel löst jeden erst auf, wenn rm beim Argument
// ankommt, und folgt dabei Symlinks in den Vorfahren - bei einem großen
// ersten Eintrag Minuten nach allen Prüfungen. Wer im Elternverzeichnis des
// Fensters schreiben darf (root räumt /home/alice/junk auf), konnte junk
// umbenennen und durch einen Symlink auf /etc ersetzen; rm löschte dann
// /etc/ssl, und die Lstats danach meldeten über denselben Symlink Erfolg.
// Jetzt wechselt der Befehl per "cd -P" in d.base, prüft mit "pwd -P" und
// der Prüfdatei VOR dem ersten Löschen, dass er im von SFTP geprüften
// Verzeichnis steht, und rm bekommt nur relative Namen "./name"
// (bulkRemoveCommand, bulkJobInput). Kopfprüfung gescheitert (Exit 90 bis
// 93): rm lief nicht, heutiger Weg, bei 92/93 rm für die Verbindung aus.
// Nach rm wird das Fensterverzeichnis erneut geprüft (panelDirStillValid);
// weicht es ab, gilt errDeleteRace für jeden per rm bearbeiteten Eintrag -
// kein stiller Erfolg und kein heutiger Weg durch den neuen Pfad. Der
// Vorab-Lauf bleibt als zusätzliche Prüfung (fail-closed, ergänzt die
// Prüfdatei im echten Lauf, ersetzt sie nicht).
//
// Kein Gesamtzeitlimit: große Bäume brauchen legitim lange; eine tote
// Verbindung erkennt watchConnection. Die Grenze copyMaxEntries gilt hier
// nicht (es wird nichts aufgelistet). Esc: Die Oberfläche kehrt sofort
// zurück, KILL geht im Hintergrund an rm. Dass rm daraufhin wirklich endet,
// sichert die KILL-Prüfung je Verbindung (probeBulkKill,
// filemanager_exec.go); ohne bestandene Prüfung gibt es kein rm. Was schon
// gelöscht ist, bleibt gelöscht, das Fenster wird neu eingelesen, die
// Prüfdatei im Hintergrund entfernt.
//
// @author Kurt Ingwer
// @date   2026-11-30 13:55
package main

import (
	"errors"
	"os"
	"path"
	"strconv"
	"sync"
)

// bulkOutcome ist das Ergebnis von bulkDelete für einen obersten Eintrag.
type bulkOutcome int

const (
	// bulkPending - nicht per rm erledigt: heutiger Weg (mit allen Prüfungen)
	bulkPending bulkOutcome = iota
	// bulkDeleted - per rm gelöscht (Lstat: nicht mehr da, Fenster unverändert)
	bulkDeleted
	// bulkRaced - Fensterverzeichnis nach rm verändert: errDeleteRace melden,
	// nichts weiter löschen
	bulkRaced
)

// bulkDelete löscht die geprüften obersten Einträge mit einem rm-Befehl
// (siehe Dateikopf). Ohne Massenbefehle (Lokaler PC, kein GNU coreutils,
// kein RealPath) tut es nichts.
//
// @param tops - oberste Einträge (nil = unsicherer Name, wird nie gelöscht)
// @return []bulkOutcome - je Eintrag: bulkPending = heutiger Weg,
// bulkDeleted = per rm gelöscht (Lstat: nicht mehr da), bulkRaced =
// Fensterverzeichnis nach rm verändert (errDeleteRace, kein heutiger Weg)
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func (d *deleteRun) bulkDelete(tops []*deleteEntry) []bulkOutcome {
	handled := make([]bulkOutcome, len(tops))
	execer := bulkExecerOf(d.req.fs)
	if execer == nil || d.base == "" || d.ctx.Err() != nil {
		return handled
	}
	var candidates []int
	for i, e := range tops {
		if e != nil {
			candidates = append(candidates, i)
		}
	}
	if len(candidates) == 0 {
		return handled
	}
	ok, note, err := execer.bulkAvailable(d.ctx, bulkRemoveTree)
	d.logBulk(note)
	if err != nil || !ok {
		return handled
	}
	if !d.panelDirStillValid() {
		// Der heutige Weg meldet den Austausch (errDeleteRace)
		d.logBulk("Fensterverzeichnis verändert, kein rm")
		return handled
	}
	// Oberste Einträge gleichzeitig prüfen (nur Lesezugriffe)
	paths := make([]string, len(tops))
	parallelEach(len(candidates), deleteParallel, func(k int) {
		if d.ctx.Err() != nil {
			return
		}
		i := candidates[k]
		if p, ok := d.bulkCandidate(tops[i]); ok {
			paths[i] = p
		}
	})
	if d.ctx.Err() != nil {
		return handled
	}
	var list []string
	var index []int
	size := 0
	for _, i := range candidates {
		if paths[i] != "" {
			list = append(list, paths[i])
			index = append(index, i)
			size += len(paths[i]) + 1
		}
	}
	if len(list) == 0 {
		return handled
	}
	// Prüfdatei: gleicher Ort wie die Einträge (kanonisches
	// Fensterverzeichnis), zählt mit zur Größe
	probe, ok := bulkChildPath(d.base, path.Base(tempProbeName(path.Join(d.base, "x"))))
	if !ok {
		return handled
	}
	if size+len(probe)+1 > bulkMaxInputBytes {
		d.logBulk("zu viele Pfade für rm, Löschen über SFTP")
		return handled
	}
	// Erstes rm der Verbindung: erst beweisen, dass rm denselben Baum sieht
	if !d.verifyBulkTree(execer) {
		return handled
	}
	if !d.createBulkProbe(probe) {
		d.logBulk("Prüfdatei im Fensterverzeichnis nicht anlegbar, Löschen über SFTP")
		return handled
	}
	// Unmittelbar vor dem Befehl: Fensterverzeichnis noch an seinem Platz?
	if !d.panelDirStillValid() {
		d.logBulk("Fensterverzeichnis verändert, kein rm")
		_ = d.req.fs.Remove(probe)
		return handled
	}
	// rm bekommt nur relative Namen nach "cd -P" in d.base; vor dem ersten
	// Löschen belegt der Befehl mit pwd -P und der Prüfdatei, dass sein
	// Arbeitsverzeichnis das von SFTP geprüfte ist (bulkRemoveCommand)
	d.setServerBusy(true)
	err = execer.runBulk(d.ctx, bulkRemoveTree, append(list, probe))
	d.setServerBusy(false)
	if d.ctx.Err() != nil {
		// Esc: rm abgebrochen (KILL); nichts mehr prüfen, das Fenster wird
		// neu eingelesen und zeigt, was übrig ist. Die Prüfdatei (letzter
		// Pfad, also wohl noch da) im Hintergrund entfernen - Esc wartet
		// nie auf den Server
		go removeBulkProbe(d.req.fs, probe)
		return handled
	}
	if code, guard := bulkGuardCode(err); guard {
		// Kopfprüfung gescheitert: rm lief NICHT. Prüfdatei vorsichtig weg,
		// alles über den heutigen Weg (der einen Austausch selbst als
		// errDeleteRace meldet); bei 92/93 rm für die Verbindung aus
		removeBulkProbe(d.req.fs, probe)
		d.logBulkGuard(execer, code, err)
		return handled
	}
	if err != nil {
		d.logBulk("rm unvollständig, Rest über SFTP: " + bulkLogText(err.Error()))
	}
	// Hat rm denselben Baum gesehen? Nur "existiert nicht" ist ein Beleg.
	// Sonst: rm für die Verbindung aus, Prüfdatei weg, und jeder oberste
	// Eintrag, den SFTP noch sieht, geht den heutigen Weg. Was SFTP nicht
	// mehr sieht, ist fort - der heutige Weg meldete dafür nur "file does
	// not exist" (etwa nach einem abgebrochenen xargs im selben Baum)
	if _, statErr := d.req.fs.Lstat(probe); !errors.Is(statErr, os.ErrNotExist) {
		_ = d.req.fs.Remove(probe)
		if statErr == nil {
			disableBulkCommand(execer, bulkRemoveTree)
			d.logBulk("rm sieht einen anderen Baum als SFTP (Prüfdatei noch da), rm für die Verbindung aus, Rest über SFTP")
		} else {
			d.logBulk("Prüfdatei nicht prüfbar, Rest über SFTP: " + bulkLogText(statErr.Error()))
		}
	} else if err == nil {
		d.logBulk("rm für " + strconv.Itoa(len(list)) + " Einträge")
	}
	// Dem Exit-Code wird nicht geglaubt: jeden obersten Eintrag per Lstat
	gone := make([]bool, len(list))
	parallelEach(len(list), deleteParallel, func(k int) {
		if d.ctx.Err() != nil {
			return
		}
		_, statErr := d.req.fs.Lstat(list[k])
		gone[k] = errors.Is(statErr, os.ErrNotExist)
	})
	// Die Lstats laufen über absolute Pfade und folgen damit einem
	// inzwischen untergeschobenen Symlink im Pfad des Fensterverzeichnisses
	// (Audit Build 92): "nicht mehr da" könnte dann ein fremdes Verzeichnis
	// beschreiben. Deshalb danach das Fensterverzeichnis erneut prüfen
	// (Lstat-Zustand wie beim Start UND RealPath == d.base). Weicht es ab,
	// gibt es keinen Erfolg und keinen heutigen Weg durch den neuen Pfad,
	// sondern errDeleteRace für jeden per rm bearbeiteten Eintrag
	// Nach Esc entfällt die Prüfung (keine Serveranfragen mehr): Es wird
	// dann ohnehin nichts weiter gelöscht, die per rm gelöschten Namen
	// bleiben gemeldet, damit das Fenster ihre Markierung fallen lässt
	// (Restrisiko nur für die Meldung, SECURITY_RISKS.md)
	if d.ctx.Err() == nil && !d.panelDirStillValid() {
		d.logBulk("Fensterverzeichnis nach rm verändert (Austausch?), kein Erfolg gemeldet, nichts weiter gelöscht")
		for _, i := range index {
			handled[i] = bulkRaced
		}
		return handled
	}
	d.mu.Lock()
	for k, i := range index {
		if gone[k] {
			handled[i] = bulkDeleted
			d.result.bulk++
			d.progress.done++
		}
	}
	d.sendProgressLocked(true)
	d.mu.Unlock()
	return handled
}

// logBulkGuard schreibt eine gescheiterte Kopfprüfung des rm-Befehls ins
// Log (rm lief nicht) und sperrt rm bei Exit 92/93 für die Verbindung
// (bulkGuardDisables).
//
// @param execer - Massenbefehle der Verbindung
// @param code - Exit-Code der Kopfprüfung
// @param err - Fehler von runBulk (Serverteile werden bereinigt)
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func (d *deleteRun) logBulkGuard(execer bulkExecer, code int, err error) {
	if bulkGuardDisables(code) {
		disableBulkCommand(execer, bulkRemoveTree)
		d.logBulk("rm nicht ausgeführt, Kopfprüfung gescheitert (Exit " + strconv.Itoa(code) + ": Fensterverzeichnis nicht kanonisch, ausgetauscht oder anderer Baum als SFTP), rm für die Verbindung aus, Löschen über SFTP: " + bulkLogText(err.Error()))
		return
	}
	d.logBulk("rm nicht ausgeführt, Kopfprüfung gescheitert (Exit " + strconv.Itoa(code) + "), Löschen über SFTP: " + bulkLogText(err.Error()))
}

// bulkCandidate prüft einen obersten Eintrag für rm (siehe Dateikopf) und
// liefert seinen kanonischen Pfad.
//
// @param e - oberster Eintrag (sicherer Name)
// @return string - kanonischer Pfad (kanonisches Fensterverzeichnis + "/" + Name)
// @return bool - false = heutiger Weg
// @date   2026-11-16 22:48
func (d *deleteRun) bulkCandidate(e *deleteEntry) (string, bool) {
	want, ok := bulkChildPath(d.base, e.name)
	if !ok {
		return "", false
	}
	// Lstat: folgt keinem Symlink. Einen Symlink löscht der heutige Weg
	info, err := d.req.fs.Lstat(e.path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	if info.IsDir() {
		// Lstat-Kette (echtes Verzeichnis) plus RealPath-Vergleich
		if !d.unchanged(e.top, e.path, true) {
			return "", false
		}
		return want, true
	}
	real, err := d.req.fs.RealPath(e.path)
	if err != nil || path.Clean(real) != want {
		return "", false
	}
	return want, true
}

// verifyBulkTree führt vor dem ersten echten rm einer Verbindung den
// Vorab-Lauf aus (siehe Dateikopf): eine eigene Prüfdatei, rm NUR mit ihr,
// dann Lstat per SFTP. Schon bestanden (bulkTreeVerifier): sofort true.
//
// @param execer - Massenbefehle der Verbindung
// @return bool - true = rm sieht denselben Baum, echtes rm darf folgen
// @author Kurt Ingwer
// @date   2026-11-17 10:40
func (d *deleteRun) verifyBulkTree(execer bulkExecer) bool {
	verifier, remembered := execer.(bulkTreeVerifier)
	if remembered && verifier.bulkSameTree() {
		return true
	}
	probe, ok := bulkChildPath(d.base, path.Base(tempProbeName(path.Join(d.base, "x"))))
	if !ok {
		return false
	}
	if !d.createBulkProbe(probe) {
		d.logBulk("Prüfdatei im Fensterverzeichnis nicht anlegbar, Löschen über SFTP")
		return false
	}
	d.setServerBusy(true)
	err := execer.runBulk(d.ctx, bulkRemoveTree, []string{probe})
	d.setServerBusy(false)
	if d.ctx.Err() != nil {
		// Esc: kein rm, wie jeder Abbruch; Prüfdatei im Hintergrund weg
		go removeBulkProbe(d.req.fs, probe)
		return false
	}
	if code, guard := bulkGuardCode(err); guard {
		// Kopfprüfung gescheitert (rm lief nicht): nichts gemerkt, bei
		// 92/93 rm für die Verbindung aus, sonst nur diesmal kein rm
		removeBulkProbe(d.req.fs, probe)
		d.logBulkGuard(execer, code, err)
		return false
	}
	// Dem Exit-Code wird nicht geglaubt, nur dem Lstat per SFTP
	_, statErr := d.req.fs.Lstat(probe)
	if !errors.Is(statErr, os.ErrNotExist) {
		removeBulkProbe(d.req.fs, probe)
		disableBulkCommand(execer, bulkRemoveTree)
		why := "Prüfdatei noch da"
		if statErr != nil {
			why = "Prüfdatei nicht prüfbar: " + bulkLogText(statErr.Error())
		}
		if err != nil {
			why += "; rm: " + bulkLogText(err.Error())
		}
		d.logBulk("Vorab-Lauf: rm sieht nicht nachweislich denselben Baum wie SFTP (" + why + "), rm für die Verbindung aus, Löschen über SFTP")
		return false
	}
	if remembered {
		verifier.markBulkSameTree()
	}
	d.logBulk("Vorab-Lauf: rm sieht denselben Baum wie SFTP")
	return true
}

// createBulkProbe legt die Prüfdatei für rm per SFTP an: exklusiv
// (CreateExclusive, O_EXCL - folgt keinem untergeschobenen Symlink) und
// sofort 0600. Scheitert chmod, wird sie wieder gelöscht (fail-closed).
//
// @param probe - Pfad der Prüfdatei (bulkChildPath im kanonischen
// Fensterverzeichnis)
// @return bool - true = angelegt
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (d *deleteRun) createBulkProbe(probe string) bool {
	writer, err := d.req.fs.CreateExclusive(probe)
	if err != nil {
		return false
	}
	closeErr := writer.Close()
	if err := d.req.fs.Chmod(probe, 0o600); err != nil || closeErr != nil {
		_ = d.req.fs.Remove(probe)
		return false
	}
	return true
}

// removeBulkProbe entfernt die Prüfdatei nach einem Abbruch (eigene
// Goroutine, Esc wartet nie darauf). Gelöscht wird nur, was per Lstat noch
// eine leere reguläre Datei ist - nach Esc wird nichts anderes gelöscht.
//
// @param fsys - Dateisystem
// @param probe - Pfad der Prüfdatei
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func removeBulkProbe(fsys remoteFS, probe string) {
	info, err := fsys.Lstat(probe)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		return
	}
	_ = fsys.Remove(probe)
}

// panelDirStillValid prüft das Fensterverzeichnis vor dem rm-Befehl: Art
// und Linkziel wie beim Start (panelDirUnchanged) und RealPath wie beim
// Start (unchanged). Beides muss stimmen.
//
// @return bool - true = unverändert
// @date   2026-11-16 22:48
func (d *deleteRun) panelDirStillValid() bool {
	return d.base != "" && d.panelDirUnchanged() && d.unchanged(d.req.dir, d.req.dir, false)
}

// setServerBusy meldet der Oberfläche, dass rm auf dem Server läuft (keine
// Zahlen) bzw. wieder fertig ist.
//
// @param busy - true = rm läuft
// @date   2026-11-16 22:48
func (d *deleteRun) setServerBusy(busy bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.progress.serverBusy = busy
	if busy {
		d.progress.current = d.req.dir
	}
	d.sendProgressLocked(true)
}

// logBulk schreibt eine Zeile über den rm-Weg ins Protokoll.
//
// @param msg - Text (Teile vom Server schon bereinigt; leer = nichts)
// @date   2026-11-16 22:48
func (d *deleteRun) logBulk(msg string) {
	if msg == "" || d.req.logf == nil {
		return
	}
	d.req.logf("%s", "Datei-Manager: Löschen: "+msg)
}

// parallelEach ruft fn(0..n-1) mit bis zu workers Aufrufen gleichzeitig auf
// und kehrt zurück, wenn alle fertig sind.
//
// @param n - Anzahl
// @param workers - höchstens so viele gleichzeitig (mindestens 1)
// @param fn - Arbeit je Index (muss gleichzeitig laufen dürfen)
// @date   2026-11-16 22:48
func parallelEach(n, workers int, fn func(int)) {
	work := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(max(workers, 1), n); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				fn(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		work <- i
	}
	close(work)
	wg.Wait()
}
