// Paket main - Datei-Manager: Ablauf der Direktübertragung in runCopy
// (Build 94, T4)
//
// runDirect läuft nach dem Erfassen (scan) und VOR dem bisherigen Kopieren
// (copyAll). Es bekommt alle erfassten Einträge und liefert die zurück, die
// danach über lokal (bisheriger Weg mit allen Rückfragen) laufen:
//
//  1. Aufteilen nach obersten Einträgen: Existiert das Ziel schon (Lstat
//     über ssh-easys Verbindung zum Ziel; auch jeder unklare Fehler), läuft
//     der ganze Eintrag über lokal - dort greifen die gewohnten Rückfragen
//     (nicht blockierend, filemanager_conflict.go). Ebenso, wenn das Ziel in
//     der Quelle selbst liegt (gleicher Server).
//  2. Dateiliste (NUL-getrennt, relative Namen, nur geprüfte Namen): Wo der
//     Scan im Teilbaum nichts Unsicheres fand (kein unsicherer Name, kein
//     Lesefehler), steht nur das Verzeichnis in der Liste (rsync -r nimmt den
//     Inhalt mit; 300.000 Dateien: Start ~1 s statt ~6 s, Liste in Bytes
//     statt ~13 MB). Sonst Einzelnamen; Verzeichnisse mit unsicherem Inhalt
//     stehen nie in der Liste (rsync legt sie als Zwischenverzeichnisse an).
//     Gerätedateien, Pipes, Sockets nie - sie meldet der Weg über lokal.
//     Geschwister, die sich nur in Groß-/Kleinschreibung (bzw. wie
//     looseTargetKey) unterscheiden, laufen samt Unterbaum über lokal
//     (Sicherheitsfix 2026-12-08): Auf einem Ziel ohne Unterscheidung
//     landen „A“ und „a“ in DEMSELBEN Eintrag, die Gegenprobe (nur Typ und
//     Größe) merkte das nicht, F6 hätte die Quelle trotzdem gelöscht. Der
//     Weg über lokal hat dafür assigned/looseTargetKey und die Rückfragen.
//  3. Nur Server 1 -> Server 2: Zielpfad ohne Musterzeichen
//     (validDirectRemoteTarget, zweite Sicherung nach der Vorprüfung), dann
//     Probeverbindung mit eigener Freigabe (directReachProbe). Sie läuft
//     erst hier, also nach „j“/„y“ im Risikohinweis (Sicherheitsfix
//     2026-12-08); scheitert sie, läuft alles über lokal (eine Logzeile).
//     Danach (beide Formen) legt ssh-easy die obersten Verzeichnisse VOR
//     rsync selbst exklusiv per SFTP an (claimDirectTops: Mkdir, Besitzer
//     merken, chmod 0700; bei fremdem Schreibrecht nach dem Anlegen
//     zusätzlich „leer“ prüfen).
//     Scheitert das, läuft der Eintrag über lokal (Sicherheitsfix
//     2026-12-08: vorher konnte ein Dritter mit Schreibrecht im
//     Zielverzeichnis es zwischen der Prüfung „fehlt“ und rsync anlegen).
//     Läuft rsync danach doch nicht, werden die leeren Verzeichnisse
//     wieder entfernt (releaseDirectClaims).
//  4. rsync auf Server 1 (fester Befehl, Agent nur bei Server 1 -> Server 2,
//     eigene Freigabe, geschlossen sobald die erste Ausgabe zeigt, dass die
//     Anmeldung vorbei ist). Fortschritt aus der Ausgabe, gedeckelt auf die
//     erfasste Größe. Weg-Anzeige „über remote“.
//  5. Gegenprobe über ssh-easys EIGENE SFTP-Verbindung zum Ziel (je
//     Verzeichnis ein ReadDir, copyParallel gleichzeitig, Anzeige „x von y
//     Verzeichnissen geprüft“): jede Datei regulär mit gleicher Größe,
//     jedes Verzeichnis ein Verzeichnis, jeder Symlink ein Symlink, jedes
//     Elternverzeichnis belegt, jeder Eintrag gehört dem Besitzer aus Punkt 3,
//     jedes oberste Verzeichnis ist noch das aus Punkt 3 (directOwnerFilter,
//     Sicherheitsfix 2026-12-08). Exit-Code und Ausgabe von rsync
//     entscheiden nichts. Ein gescheitertes ReadDir wird wiederholt, dann
//     Eintrag für Eintrag per Lstat geprüft (Fix 2026-12-08: vorher fiel
//     der ganze Teilbaum über lokal - Rückfrage-Flut, Verzeichnisse blieben
//     0700). Was fehlt oder abweicht (samt Inhalt eines fehlenden
//     Verzeichnisses), geht zurück an den Weg über lokal - die Anzeige
//     wechselt dann auf „über lokal“. Weichen nur Änderungszeit und/oder
//     Rechte einer Datei ab (rsync Exit 23 „failed to set times“: dann
//     bleiben auch die Rechte 0600), werden sie per SFTP nachgesetzt
//     (fixDirectAttrs, Rechte wie setAttributes ohne Sonderbits), nicht
//     neu kopiert; scheitert das, zählt noteAttrFailure.
//  6. Verschieben (F6): Gelöscht wird in der Quelle nur Verifiziertes, über
//     die vorhandene Löschlogik (removeMovedSource je Datei, leere
//     Verzeichnisse am Ende über removeMovedDirs). Nie --remove-source-files.
//  7. Rechte: rsync legt alle Verzeichnisse mit 0700 an (--chmod=D0700);
//     finishDirs setzt am Ende die Originalrechte aller belegten
//     Verzeichnisse (directDirs), tiefste zuerst. Vor dem Nachsetzen
//     (fixDirectAttrs), dem Löschen der Quelle (F6) und jeder Ebene von
//     finishDirs wird das oberste Verzeichnis frisch geprüft
//     (directTopsIntact); ist es ausgetauscht, wird darunter nichts
//     angefasst und bei F6 nichts gelöscht.
//
// Esc während rsync oder der Gegenprobe: Befehl endet (TERM, dann KILL),
// Freigabe tot, Auftragsordner wird gelöscht, Ergebnis „abgebrochen -
// bereits übertragene Dateien bleiben am Ziel“ (directInterrupted), kein
// Nachkopieren, kein Zählen. Die schon angelegten Verzeichnisse bekommen
// trotzdem ihre Rechte (directAbort, Fix 2026-12-08); noch leere oberste
// Verzeichnisse aus Punkt 3 werden entfernt.
//
// Ein Plan, dessen Verzeichnisse nicht zum Auftrag passen (spätes Ergebnis
// einer älteren Vorprüfung), wird verworfen; alles läuft über lokal.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:07
package main

import (
	"bytes"
	"errors"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// runDirect führt den Direktweg aus (siehe Dateikopf) und liefert die
// Einträge, die danach über lokal laufen (Reihenfolge wie nodes). Ohne
// Plan oder nach Abbruch unverändert bzw. nil.
//
// @param nodes - erfasste Einträge
// @return []copyNode - Rest für den Weg über lokal
// @date   2026-12-09 17:07
func (r *copyRun) runDirect(nodes []copyNode) []copyNode {
	plan := r.req.direct
	if plan == nil {
		return nodes
	}
	ended := make(chan struct{})
	var endOnce sync.Once
	markEnded := func() { endOnce.Do(func() { close(ended) }) }
	// Auftragsordner löschen, eigene Verbindung schließen - nach dem Ende
	// des Befehls, nie blockierend
	defer plan.finish(ended)
	if !plan.matches(r.req.srcDir, r.req.dstDir) {
		// Plan einer älteren Vorprüfung (andere Verzeichnisse): srcBase und
		// Auftragsordner gehören zu fremden Pfaden - verwerfen, über lokal
		// (Fix 2026-12-08)
		markEnded()
		r.setDirectReason(directGuardFailed)
		plan.log("Direktweg: Vorprüfung gehört zu anderen Verzeichnissen - verworfen, über lokal")
		return nodes
	}
	if r.ctx.Err() != nil || len(nodes) == 0 {
		markEnded()
		return nodes
	}
	// Erneut prüfen: bis zum „j“ kann sich das Ziel geändert haben. Mit
	// Angebot (awaitDirect) nur, was auch damals frei war - der Nutzer
	// stimmte genau diesem Umfang zu (Build 95)
	candidates := directIntersect(r.directCandidates(nodes), r.directOffered)
	if len(candidates) == 0 {
		markEnded()
		plan.log("Direktweg: alle obersten Ziele existieren schon - über lokal")
		return nodes
	}
	list, direct := r.directList(nodes, candidates)
	input, inputErr := directJobInput(plan.jobDir, plan.srcBase, r.req.dstDir)
	switch {
	case len(direct) == 0 || list.Len() == 0:
		markEnded()
		return nodes
	case list.Len() > directMaxListBytes || inputErr != nil:
		markEnded()
		r.setDirectReason(directJobDirFailed)
		plan.log("Direktweg: Dateiliste zu groß oder Pfade ungeeignet - über lokal")
		return nodes
	case plan.mode == directModeRemote && !validDirectRemoteTarget(r.req.dstDir):
		// Zweite Sicherung (die Vorprüfung lehnt das schon ab): rsync auf
		// Server 2 löste Musterzeichen im Zielpfad auf
		markEnded()
		r.setDirectReason(directTargetPattern)
		plan.log("%s", directReasonLog(directTargetPattern))
		return nodes
	}
	if plan.mode == directModeRemote {
		// Erst jetzt (nach „j“/„y“ im Risikohinweis) bekommt Server 1 eine
		// Freigabe: Probeverbindung zu Server 2
		reason, detail := directReachProbe(r.ctx, plan.server, plan.target, plan.jobDir)
		if r.ctx.Err() != nil {
			// Esc während der Probe: abgebrochen, nichts übertragen
			markEnded()
			r.setCancelled()
			return nil
		}
		if reason != directOK {
			markEnded()
			r.setDirectReason(reason)
			line := directReasonLog(reason)
			if detail != "" {
				line += " (" + detail + ")"
			}
			plan.log("%s", line)
			return nodes
		}
	}
	// Oberste Verzeichnisse selbst exklusiv mit 0700 anlegen, bevor rsync
	// startet (Sicherheitsfix 2026-12-08); was dabei scheitert, läuft über
	// lokal
	if failed := r.claimDirectTops(nodes, candidates); failed > 0 {
		plan.log("Direktweg: %d oberste Verzeichnisse nicht exklusiv anlegbar - über lokal", failed)
		list, direct = r.directList(nodes, candidates)
	}
	if r.ctx.Err() != nil {
		// Esc beim Anlegen: abgebrochen, nichts übertragen
		r.releaseDirectClaims()
		markEnded()
		r.setCancelled()
		return nil
	}
	if len(direct) == 0 || list.Len() == 0 {
		r.releaseDirectClaims()
		markEnded()
		return nodes
	}
	if err := writeDirectJobFile(plan.server, plan.jobDir, directJobList, list.Bytes()); err != nil {
		r.releaseDirectClaims()
		markEnded()
		r.setDirectReason(directJobDirFailed)
		plan.log("Direktweg: Dateiliste nicht schreibbar (%s) - über lokal", bulkLogText(err.Error()))
		return nodes
	}
	list = nil

	err, stderr := r.runDirectRsync(plan, nodes, direct, input, markEnded)
	if r.ctx.Err() != nil {
		// Esc: nichts nachkopieren, nichts löschen. Was rsync schon fertig
		// hatte, liegt am Ziel; bewusst KEINE Gegenprobe zum Zählen: Esc
		// soll schnell wirken (bei 300.000 Dateien wären das Tausende
		// ReadDir), rsync kann bis directTermGrace weiterschreiben (Zahl
		// wäre zufällig), und oft ist Esc die Antwort auf eine hängende
		// Leitung. Die Meldung sagt es stattdessen ehrlich
		// (directInterrupted). Nur die Verzeichnisse, die rsync mit 0700
		// anlegte, bekommen ihre Rechte (directAbort, Fix 2026-12-08)
		r.directAbort(nodes, direct, ended)
		return nil
	}
	plan.log("Direktweg: rsync beendet (%s)%s", directExitText(err), stderrSuffix(stderr))
	if directNothingRan(err) {
		// rsync lief nicht: die leeren, eben angelegten Verzeichnisse
		// wieder entfernen, der Weg über lokal legt sie selbst an
		r.releaseDirectClaims()
		r.setDirectReason(directGuardFailed)
		r.resetDirectProgress()
		r.setRoute(copyRouteLocal)
		return nodes
	}
	check := r.verifyDirect(nodes, direct)
	if r.ctx.Err() != nil {
		// Esc während der Gegenprobe: wie Esc während rsync (Fix
		// 2026-12-08: vorher fehlte der Hinweis, dass Übertragenes bleibt)
		r.directAbort(nodes, direct, ended)
		return nil
	}
	rest := r.applyDirectResult(nodes, direct, check)
	if len(rest) > 0 {
		r.setRoute(copyRouteLocal)
	}
	return rest
}

// stderrSuffix hängt den Anfang von stderr bereinigt an eine Logzeile.
//
// @param stderr - gespeicherte Ausgabe (nil = nichts)
// @return string - "; stderr: …" oder ""
// @date   2026-12-07 13:20
func stderrSuffix(stderr *cappedBuffer) string {
	if stderr == nil || stderr.Len() == 0 {
		return ""
	}
	return "; stderr: " + bulkLogText(stderr.String())
}

// directNothingRan meldet, ob rsync gar nicht lief: Kopfprüfung (Exit 90
// bis 92) gescheitert oder die Agent-Weiterleitung nicht angenommen.
//
// @param err - Ergebnis von directRun
// @return bool - true = nichts übertragen
// @date   2026-12-07 13:20
func directNothingRan(err error) bool {
	if errors.Is(err, ErrAgentForwardingDenied) || errors.Is(err, ErrAgentGrantBusy) || errors.Is(err, ErrRestrictedAgentClosed) {
		return true
	}
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) && exitErr.Signal() == "" {
		code := exitErr.ExitStatus()
		return code >= bulkExitInput && code <= bulkExitMoved
	}
	return false
}

// setDirectReason merkt, warum der Direktweg zur Laufzeit ausfiel (für die
// Ergebnismeldung).
//
// @param reason - Grund
// @date   2026-12-07 13:20
func (r *copyRun) setDirectReason(reason directReason) {
	r.mu.Lock()
	r.result.directReason = reason
	r.mu.Unlock()
}

// directCandidates bestimmt die obersten Einträge für den Direktweg: noch
// nicht umbenannt, Ziel existiert NICHT (Lstat, jeder andere Fehler = über
// lokal), auf demselben Server nicht in sich selbst. Lstat gleichzeitig.
//
// @param nodes - erfasste Einträge
// @return map[string]bool - oberste Namen für den Direktweg
// @date   2026-12-07 13:20
func (r *copyRun) directCandidates(nodes []copyNode) map[string]bool {
	var tops []copyNode
	for _, node := range nodes {
		if node.rel == node.top && !r.renamed[node.top] {
			tops = append(tops, node)
		}
	}
	var mu sync.Mutex
	out := map[string]bool{}
	forEachParallel(tops, func(node copyNode) {
		if r.ctx.Err() != nil {
			return
		}
		srcPath := path.Join(r.req.srcDir, node.rel)
		dstPath := path.Join(r.req.dstDir, node.rel)
		if !insideDir(r.req.dstDir, dstPath) {
			return
		}
		if r.req.sameHost {
			dstDir := path.Clean(r.req.dstDir)
			if path.Clean(srcPath) == path.Clean(dstPath) || dstDir == path.Clean(srcPath) || insideDir(srcPath, dstDir) {
				// Das meldet der Weg über lokal (errSameFile bzw. in sich selbst)
				return
			}
		}
		if _, err := r.req.dst.Lstat(dstPath); !errors.Is(err, os.ErrNotExist) {
			return
		}
		mu.Lock()
		out[node.top] = true
		mu.Unlock()
	})
	return out
}

// directIntersect beschränkt die aktuellen Kandidaten auf die beim Angebot
// gemerkten (Build 95). Ohne Angebot (nil) bleiben sie unverändert.
//
// @param current - Kandidaten der erneuten Prüfung (wird verändert)
// @param offered - Kandidaten beim Angebot (nil = kein Angebot)
// @return map[string]bool - Kandidaten in beiden Prüfungen
// @author Kurt Ingwer
// @date   2026-12-09 17:07
func directIntersect(current, offered map[string]bool) map[string]bool {
	if offered == nil {
		return current
	}
	for name := range current {
		if !offered[name] {
			delete(current, name)
		}
	}
	return current
}

// directDirtyDirs liefert alle Verzeichnisse, unter denen der Scan etwas
// Unsicheres fand (unsicherer Name, Lese- oder Lstat-Fehler), samt ihrer
// Vorfahren. Solche Verzeichnisse dürfen nicht als Ganzes in die Liste.
//
// @return map[string]bool - relative Pfade
// @date   2026-12-07 13:20
func (r *copyRun) directDirtyDirs() map[string]bool {
	dirty := map[string]bool{}
	for rel := range r.uncleanDirs {
		for p := rel; p != "." && p != "/" && p != "" && !dirty[p]; p = path.Dir(p) {
			dirty[p] = true
		}
	}
	return dirty
}

// directFoldCollisions liefert alle erfassten Einträge, deren Zielname
// sich mit einem Geschwister nur so unterscheidet, wie ein großzügiges Ziel
// Namen gleichsetzt (gleicher looseTargetKey: Groß-/Kleinschreibung nach
// Unicode gefaltet, Punkte/Leerzeichen am Ende). Beide Seiten einer
// Kollision zählen. Dazu ihre Vorfahren (die dürfen dann nicht als Ganzes
// in die Liste, sonst nähme rsync -r die Kollision doch mit).
// Sicherheitsfix 2026-12-08 (Audit Build 94 Fund 4).
//
// @param nodes - erfasste Einträge
// @return map[string]bool - kollidierende Einträge (relativ)
// @return map[string]bool - deren Vorfahren (relativ, ohne ".")
// @author Kurt Ingwer
// @date   2026-12-08 11:30
func directFoldCollisions(nodes []copyNode) (map[string]bool, map[string]bool) {
	byKey := make(map[string]string, len(nodes))
	colliding := map[string]bool{}
	for _, node := range nodes {
		key, _ := looseTargetKey(node.rel)
		first, seen := byKey[key]
		switch {
		case !seen:
			byKey[key] = node.rel
		case first != node.rel:
			colliding[first] = true
			colliding[node.rel] = true
		}
	}
	ancestors := map[string]bool{}
	for rel := range colliding {
		for p := path.Dir(rel); p != "." && p != "/" && p != "" && !ancestors[p]; p = path.Dir(p) {
			ancestors[p] = true
		}
	}
	return colliding, ancestors
}

// directUnderAny meldet, ob rel selbst oder einer seiner Vorfahren in set
// steht.
//
// @param set - relative Pfade
// @param rel - relativer Pfad
// @return bool - true = rel liegt in (oder ist) einem Eintrag aus set
// @author Kurt Ingwer
// @date   2026-12-08 11:30
func directUnderAny(set map[string]bool, rel string) bool {
	if len(set) == 0 {
		return false
	}
	for p := rel; p != "." && p != "/" && p != ""; p = path.Dir(p) {
		if set[p] {
			return true
		}
	}
	return false
}

// directList baut die Dateiliste für rsync (NUL-getrennt, NUL am Ende) und
// die Indizes aller Einträge, die über den Direktweg laufen (siehe
// Dateikopf, Punkt 2). Kollidierende Geschwister (directFoldCollisions)
// samt Unterbaum bleiben draußen und laufen über lokal; ihre Vorfahren
// werden wie „unsauber“ einzeln gelistet.
//
// @param nodes - erfasste Einträge (Tiefensuche, Verzeichnis vor Inhalt)
// @param candidates - oberste Namen für den Direktweg
// @return *bytes.Buffer - Liste
// @return []int - Indizes in nodes
// @date   2026-12-08 11:30
func (r *copyRun) directList(nodes []copyNode, candidates map[string]bool) (*bytes.Buffer, []int) {
	dirty := r.directDirtyDirs()
	colliding, collisionParents := directFoldCollisions(nodes)
	for p := range collisionParents {
		dirty[p] = true
	}
	list := &bytes.Buffer{}
	var direct []int
	covered := ""
	for i, node := range nodes {
		if !candidates[node.top] {
			continue
		}
		if directUnderAny(colliding, node.rel) {
			// Gleicher Zielname ohne Groß-/Kleinschreibung: über lokal
			continue
		}
		direct = append(direct, i)
		if covered != "" && strings.HasPrefix(node.rel, covered+"/") {
			// Liegt in einem schon gelisteten Verzeichnis (rsync -r)
			continue
		}
		covered = ""
		mode := node.info.Mode()
		switch {
		case mode.IsDir():
			if dirty[node.rel] {
				// Inhalt einzeln; rsync legt es als Zwischenverzeichnis an
				continue
			}
			covered = node.rel
		case mode.IsRegular(), mode&os.ModeSymlink != 0:
		default:
			// Gerät, Pipe, Socket: meldet der Weg über lokal
			continue
		}
		if !validBulkRel("./"+node.rel, true) {
			// Zweite Sicherung; die Gegenprobe schickt den Eintrag über lokal
			covered = ""
			continue
		}
		list.WriteString(node.rel)
		list.WriteByte(0)
	}
	return list, direct
}

// runDirectRsync startet rsync, verbucht den Fortschritt und wartet auf
// das Ende (oder Esc).
//
// @param plan - Plan
// @param nodes - erfasste Einträge
// @param direct - Indizes der Einträge des Direktwegs
// @param input - stdin (directJobInput)
// @param markEnded - meldet das Ende des Kanals an das Aufräumen
// @return error - Ergebnis von directRun
// @return *cappedBuffer - Anfang von stderr (fürs Log)
// @date   2026-12-07 13:20
func (r *copyRun) runDirectRsync(plan *directPlan, nodes []copyNode, direct []int, input []byte, markEnded func()) (error, *cappedBuffer) {
	var files, dirs int
	var size int64
	for _, i := range direct {
		info := nodes[i].info
		switch {
		case info.IsDir():
			dirs++
		default:
			files++
			if info.Mode().IsRegular() {
				size = satAdd(size, max(info.Size(), 0))
			}
		}
	}
	command, route := directRsyncRemoteCommand, copyRouteRemote
	if plan.mode == directModeServer {
		command, route = directRsyncServerCommand, copyRouteServer
	}
	var ra *RestrictedAgent
	if plan.mode == directModeRemote {
		var err error
		ra, err = NewRestrictedAgent(plan.target, RestrictedAgentOptions{})
		if err != nil {
			markEnded()
			return ErrRestrictedAgentClosed, nil
		}
		defer ra.Close()
	}
	plan.log("Direktweg (%s): rsync startet - %d Dateien, %d Verzeichnisse, %s", directModeLog(plan.mode), files, dirs, formatSizeWithUnit(size))

	r.mu.Lock()
	baseFiles, baseBytes := r.progress.doneFiles, r.progress.doneBytes
	r.progress.route = route
	r.progress.listing = true
	r.sendProgressLocked(true)
	r.mu.Unlock()

	var activeID uint64
	started := false
	// Erste Ausgabe: Anmeldung bei Server 2 ist vorbei - Freigabe schließen
	firstOutput := func() {
		if !started {
			started = true
			if ra != nil {
				ra.Close()
			}
		}
	}
	out := &rsyncOutput{
		onProgress: func(n int64, xfr int) {
			firstOutput()
			r.mu.Lock()
			r.progress.listing = false
			r.progress.doneBytes = satAdd(baseBytes, min(max(n, 0), size))
			if xfr >= 0 {
				r.progress.doneFiles = baseFiles + min(xfr, files)
			}
			r.sendProgressLocked(false)
			r.mu.Unlock()
		},
		onName: func(name string) {
			firstOutput()
			r.mu.Lock()
			r.progress.listing = false
			r.mu.Unlock()
			id := r.beginActive(directChildPath(r.req.srcDir, name))
			if activeID != 0 {
				r.endActive(activeID)
			}
			activeID = id
		},
	}
	stderr := &cappedBuffer{limit: directMaxStderr}
	err := plan.server.directRun(r.ctx, command, input, directRunOptions{agent: ra, stdout: out, stderr: stderr, onEnd: markEnded})
	// Die Sitzung kann nach einem Abbruch noch schreiben: Anzeige sperren
	out.mu.Lock()
	out.onProgress, out.onName = nil, nil
	id := activeID
	activeID = 0
	out.mu.Unlock()
	if id != 0 {
		r.endActive(id)
	}
	r.mu.Lock()
	r.progress.listing = false
	r.mu.Unlock()
	return err, stderr
}

// directModeLog liefert die Form fürs Log.
//
// @param mode - Form
// @return string - Text
// @date   2026-12-07 13:20
func directModeLog(mode directMode) string {
	if mode == directModeServer {
		return "auf dem Server"
	}
	return "Server 1 -> Server 2"
}

// resetDirectProgress nimmt den Fortschritt des Direktwegs zurück (nach
// Abbruch oder wenn nichts lief): Die Zähler stammen aus der Ausgabe von
// rsync und sind nicht belegt. Beendet auch die Anzeige der Gegenprobe.
//
// @date   2026-12-08 16:15
func (r *copyRun) resetDirectProgress() {
	r.mu.Lock()
	r.progress.doneFiles, r.progress.doneBytes = r.result.files, r.result.bytes
	r.progress.listing = false
	r.progress.verifying = false
	r.sendProgressLocked(true)
	r.mu.Unlock()
}

// directVerifyResult ist das Ergebnis der Gegenprobe (verifyDirect).
type directVerifyResult struct {
	// ok - je Position in direct: am Ziel richtig (Typ, Größe, alle
	// Elternverzeichnisse belegt)
	ok []bool
	// found - je Position: Eintrag am Ziel (nil = fehlt oder unbekannt);
	// für den Abgleich der Änderungszeit (applyDirectResult)
	found []os.FileInfo
}

// directEndSlack - nach Esc wartet directAbort höchstens directTermGrace
// plus diese Zeit auf das Ende von rsync (SIGKILL folgt nach
// directTermGrace), bevor es die Rechte der Verzeichnisse setzt (Variable,
// damit Tests sie ändern können)
var directEndSlack = time.Second

// verifyDirect ist die Gegenprobe über ssh-easys eigene Verbindung zum Ziel
// (TF4.6). Skalierung (300.000 Dateien in ~30.000 Verzeichnissen): je
// Elternverzeichnis EIN ReadDir, copyParallel gleichzeitig; der
// Fortschritt zählt die geprüften Verzeichnisse (copyProgress.verifying).
//
// Fix 2026-12-08: Ein gescheitertes ReadDir kippt nicht mehr den ganzen
// Teilbaum. Es wird einmal wiederholt (directReadDir); scheitert es erneut
// (nicht „fehlt“), prüft Lstat die Einträge dieses Verzeichnisses einzeln
// (directLstat, ebenfalls mit einer Wiederholung). Sonst liefen alle
// Dateien darunter über lokal - bei 300.000 Dateien Tausende
// Überschreib-Rückfragen für Dateien, die rsync korrekt geschrieben hat,
// und die von rsync angelegten Verzeichnisse blieben dauerhaft 0700.
// Fehlt ein Verzeichnis (ErrNotExist), fehlt auch alles darin - keine
// Einzelabfragen.
//
// Kette (directChain): Ein Eintrag zählt nur, wenn sein Elternverzeichnis
// als echtes Verzeichnis (kein Symlink) belegt ist - ReadDir und Lstat
// folgen Symlinks in den Vorfahren, ein untergeschobener Symlink darf
// nichts „belegen“.
//
// @param nodes - erfasste Einträge
// @param direct - Indizes der Einträge des Direktwegs (Verzeichnis vor Inhalt)
// @return directVerifyResult - Ergebnis je Position in direct
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func (r *copyRun) verifyDirect(nodes []copyNode, direct []int) directVerifyResult {
	found := make([]os.FileInfo, len(direct))
	groups := map[string][]int{}
	var parents []string
	for pos, i := range direct {
		parent := path.Dir(nodes[i].rel)
		if _, seen := groups[parent]; !seen {
			parents = append(parents, parent)
		}
		groups[parent] = append(groups[parent], pos)
	}
	r.setDirectVerifying(true, len(parents))
	var mu sync.Mutex
	var lookup []int
	unreadable := 0
	forEachParallel(parents, func(parent string) {
		if r.ctx.Err() != nil {
			return
		}
		infos, err := r.directReadDir(path.Join(r.req.dstDir, parent))
		switch {
		case err == nil:
			byName := make(map[string]os.FileInfo, len(infos))
			for _, info := range infos {
				byName[info.Name()] = info
			}
			for _, pos := range groups[parent] {
				// Jede Position gehört genau einer Gruppe: kein gemeinsamer
				// Schreibzugriff auf found
				found[pos] = byName[path.Base(nodes[direct[pos]].rel)]
			}
		case errors.Is(err, os.ErrNotExist):
			// Verzeichnis fehlt am Ziel: alles darin fehlt (found bleibt nil)
		default:
			mu.Lock()
			unreadable++
			lookup = append(lookup, groups[parent]...)
			mu.Unlock()
		}
		r.countDirectVerified()
	})
	if r.ctx.Err() == nil && len(lookup) > 0 {
		r.req.logfSafe("Direktweg: Gegenprobe - %d Verzeichnisse nicht lesbar, %d Einträge einzeln geprüft", unreadable, len(lookup))
		if !fsConnectionLost(r.req.dst) {
			forEachParallel(lookup, func(pos int) {
				if r.ctx.Err() != nil {
					return
				}
				found[pos] = r.directLstat(path.Join(r.req.dstDir, nodes[direct[pos]].rel))
			})
		}
	}
	if foreign := r.directOwnerFilter(nodes, direct, found); foreign > 0 {
		r.req.logfSafe("Direktweg: Gegenprobe - %d Einträge mit fremdem Besitzer bzw. oberstes Verzeichnis nicht mehr privat - über lokal", foreign)
	}
	return directVerifyResult{ok: directChain(nodes, direct, found), found: found}
}

// directOwnerFilter verwirft Funde der Gegenprobe, die nicht nachweislich
// aus diesem Lauf stammen (found = nil, also „fehlt“ - der Eintrag samt
// Unterbaum geht über lokal bzw. wird nicht belegt): Ein oberstes
// Verzeichnis muss eines der von claimDirectTops angelegten sein und
// weiterhin echt, genau 0700 und im Besitz des gemerkten Kontos
// (directTopIntact); jeder andere Eintrag muss demselben Besitzer gehören
// (directOwner.matches). Ein Dritter mit Schreibrecht im Zielverzeichnis
// kann das oberste Verzeichnis umbenennen und ein eigenes gleichen Namens
// mit gleich großen Dateien hinlegen - dessen Einträge gehören ihm, F6
// hätte sonst die Quelle gelöscht. Sicherheitsfix 2026-12-08.
//
// @param nodes - erfasste Einträge
// @param direct - Indizes des Direktwegs
// @param found - Zieleinträge je Position (wird verändert)
// @return int - Zahl der verworfenen Funde
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) directOwnerFilter(nodes []copyNode, direct []int, found []os.FileInfo) int {
	foreign := 0
	for pos, i := range direct {
		info := found[pos]
		if info == nil {
			continue
		}
		node := nodes[i]
		ok := r.directOwner.matches(info)
		if node.rel == node.top && node.info != nil && node.info.IsDir() {
			ok = r.directTopIntact(node.top, info)
		}
		if !ok {
			found[pos] = nil
			foreign++
		}
	}
	return foreign
}

// directReadDir liest ein Zielverzeichnis für die Gegenprobe und
// wiederholt ein gescheitertes ReadDir einmal (nicht bei „fehlt“, Abbruch
// oder verlorener Verbindung).
//
// @param p - Zielpfad
// @return []os.FileInfo - Einträge (Lstat-Sicht des Servers)
// @return error - Fehler des letzten Versuchs
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func (r *copyRun) directReadDir(p string) ([]os.FileInfo, error) {
	infos, err := r.req.dst.ReadDir(p)
	if err == nil || errors.Is(err, os.ErrNotExist) || r.ctx.Err() != nil || fsConnectionLost(r.req.dst) {
		return infos, err
	}
	return r.req.dst.ReadDir(p)
}

// directLstat fragt einen einzelnen Zieleintrag ab (Gegenprobe ohne
// lesbares Elternverzeichnis bzw. Rechte nach Esc) und wiederholt einen
// Fehler einmal (nicht bei „fehlt“ oder verlorener Verbindung). Prüft den
// Kontext bewusst NICHT: directAbort ruft es nach Esc auf.
//
// @param p - Zielpfad
// @return os.FileInfo - Eintrag oder nil (fehlt oder unbekannt)
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func (r *copyRun) directLstat(p string) os.FileInfo {
	for try := 0; try < 2; try++ {
		info, err := r.req.dst.Lstat(p)
		if err == nil {
			return info
		}
		if errors.Is(err, os.ErrNotExist) || fsConnectionLost(r.req.dst) {
			return nil
		}
	}
	return nil
}

// directChain bewertet die Gegenprobe: Ein Eintrag ist richtig, wenn er
// passt (directTargetMatches) UND sein Elternverzeichnis die oberste Ebene
// ist oder selbst als echtes Verzeichnis belegt wurde. Verlässt sich auf
// die Reihenfolge der Erfassung (Verzeichnis vor Inhalt); ein Eintrag,
// dessen Elternverzeichnis nicht vorher belegt wurde, gilt als falsch.
//
// @param nodes - erfasste Einträge
// @param direct - Indizes des Direktwegs
// @param found - Zieleinträge je Position (nil = fehlt)
// @return []bool - je Position in direct: true = am Ziel richtig
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func directChain(nodes []copyNode, direct []int, found []os.FileInfo) []bool {
	ok := make([]bool, len(direct))
	dirOK := map[string]bool{}
	for pos, i := range direct {
		node := nodes[i]
		if parent := path.Dir(node.rel); parent != "." && !dirOK[parent] {
			continue
		}
		ok[pos] = directTargetMatches(node.info, found[pos])
		if ok[pos] && node.info.IsDir() {
			dirOK[node.rel] = true
		}
	}
	return ok
}

// directTargetMatches vergleicht einen erfassten Eintrag mit dem Ziel:
// Verzeichnis = Verzeichnis, Symlink = Symlink, Datei = reguläre Datei mit
// gleicher Größe. Alles andere (auch Gerätedateien) gilt als Abweichung.
// Die Änderungszeit entscheidet hier nichts: Eine abweichende Zeit setzt
// applyDirectResult nach (directTimeDiffers), kopiert wird dafür nicht neu.
//
// @param src - erfasster Eintrag der Quelle
// @param dst - Eintrag am Ziel (nil = fehlt)
// @return bool - true = richtig angekommen
// @date   2026-12-08 16:15
func directTargetMatches(src, dst os.FileInfo) bool {
	if src == nil || dst == nil {
		return false
	}
	switch {
	case src.IsDir():
		return dst.IsDir() && dst.Mode()&os.ModeSymlink == 0
	case src.Mode()&os.ModeSymlink != 0:
		return dst.Mode()&os.ModeSymlink != 0
	case src.Mode().IsRegular():
		return dst.Mode().IsRegular() && dst.Size() == src.Size()
	}
	return false
}

// directTimeDiffers meldet, ob die Änderungszeit einer angekommenen Datei
// von der Quelle abweicht - sekundengenau (SFTP liefert nur ganze
// Sekunden). rsync -t kann die Zeit nicht immer setzen (Exit 23 „failed to
// set times“, Fix 2026-12-08). Ohne bekannte Zeit der Quelle (Nullwert)
// oder ohne Zieleintrag: false (nichts nachzusetzen).
//
// @param src - erfasster Eintrag der Quelle
// @param dst - Eintrag am Ziel (nil = unbekannt)
// @return bool - true = Zeit am Ziel nachsetzen
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func directTimeDiffers(src, dst os.FileInfo) bool {
	if src == nil || dst == nil || src.ModTime().IsZero() {
		return false
	}
	return src.ModTime().Unix() != dst.ModTime().Unix()
}

// directPermBits sind die Rechte-Bits, die die Gegenprobe vergleicht:
// rwx für alle drei Klassen plus setuid, setgid und Sticky. Die Sonderbits
// gehören dazu, weil der Weg über lokal sie nie überträgt (setAttributes
// setzt nur Mode().Perm()), rsync -p sie aber mitnimmt - am Ziel soll in
// beiden Wegen dasselbe stehen.
const directPermBits = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky

// directPermDiffers meldet, ob die Rechte einer angekommenen Datei von
// denen abweichen, die der Weg über lokal setzen würde: genau die
// rwx-Bits der Quelle (Mode().Perm()), ohne setuid/setgid/Sticky - wie
// setAttributes. Fix 2026-12-08: Kann rsync die Zeit nicht setzen
// (Exit 23 „failed to set times“), wendet es auch die Rechte nicht mehr
// an; die Dateien blieben still auf den Temp-Rechten 0600. Ohne
// Zieleintrag: false (nichts nachzusetzen). Nur für reguläre Dateien
// aufrufen (Symlinks: SFTP-setstat folgte dem Link; Verzeichnisse setzt
// finishDirs).
//
// @param src - erfasster Eintrag der Quelle
// @param dst - Eintrag am Ziel (nil = unbekannt)
// @return bool - true = Rechte am Ziel nachsetzen
// @author Kurt Ingwer
// @date   2026-12-08 22:20
func directPermDiffers(src, dst os.FileInfo) bool {
	if src == nil || dst == nil {
		return false
	}
	return dst.Mode()&directPermBits != src.Mode().Perm()
}

// directAttrFix ist eine belegte Datei, deren Zeit und/oder Rechte am Ziel
// abweichen und per SFTP nachgesetzt werden (fixDirectAttrs).
type directAttrFix struct {
	// node - erfasster Eintrag (Quelle: Rechte und Zeit)
	node copyNode
	// times - Änderungszeit nachsetzen
	times bool
	// perm - Rechte nachsetzen
	perm bool
	// size - Größe laut Gegenprobe (frische Prüfung oberster Einträge)
	size int64
}

// setDirectVerifying schaltet die Anzeige „Gegenprobe läuft“ ein bzw. aus
// (Zähler auf 0, Gesamtzahl der zu lesenden Verzeichnisse).
//
// @param on - true = Gegenprobe läuft
// @param total - Zahl der Verzeichnisse
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func (r *copyRun) setDirectVerifying(on bool, total int) {
	r.mu.Lock()
	r.progress.verifying = on
	r.progress.verifiedDirs, r.progress.verifyTotal = 0, total
	r.sendProgressLocked(true)
	r.mu.Unlock()
}

// countDirectVerified zählt ein geprüftes Verzeichnis der Gegenprobe
// (Meldung gedrosselt über sendProgressLocked). Darf gleichzeitig laufen.
//
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func (r *copyRun) countDirectVerified() {
	r.mu.Lock()
	r.progress.verifiedDirs++
	r.sendProgressLocked(false)
	r.mu.Unlock()
}

// directAbort schließt den Direktweg nach Esc ab (während rsync oder der
// Gegenprobe): Ergebnis „abgebrochen - bereits Übertragenes bleibt am
// Ziel“ (directInterrupted), Fortschritt zurück auf Belegtes. Danach
// bekommen die Verzeichnisse, die rsync mit 0700 anlegte, ihre Rechte
// (Fix 2026-12-08, sonst blieben sie dauerhaft 0700): Erst höchstens
// directTermGrace + directEndSlack auf das Ende von rsync warten (danach
// legt es keine Verzeichnisse mehr an), dann directExistingDirs nach
// directDirs; finishDirs setzt Rechte und Zeit wie bei Erfolg. Kein
// Nachkopieren, kein Löschen, kein Zählen.
//
// @param nodes - erfasste Einträge
// @param direct - Indizes des Direktwegs
// @param ended - wird geschlossen, wenn rsync beendet ist
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func (r *copyRun) directAbort(nodes []copyNode, direct []int, ended <-chan struct{}) {
	r.mu.Lock()
	r.result.directInterrupted = true
	r.mu.Unlock()
	r.setCancelled()
	r.resetDirectProgress()
	timer := time.NewTimer(directTermGrace + directEndSlack)
	select {
	case <-ended:
	case <-timer.C:
		r.req.logfSafe("Direktweg: rsync nach Esc noch nicht beendet - Rechte der Verzeichnisse trotzdem gesetzt")
	}
	timer.Stop()
	// Leere, selbst angelegte oberste Verzeichnisse wieder weg (Fix
	// 2026-12-08: rsync hatte darin noch nichts geschrieben)
	r.removeEmptyDirectClaims()
	dirs := r.directExistingDirs(nodes, direct)
	r.directDirs = append(r.directDirs, dirs...)
	if len(dirs) > 0 {
		r.req.logfSafe("Direktweg: nach Esc %d angelegte Verzeichnisse - Rechte werden gesetzt", len(dirs))
	}
}

// directExistingDirs sucht nach Esc die Verzeichnisse des Direktwegs, die
// am Ziel als echtes Verzeichnis (Lstat, kein Symlink) existieren. Die
// obersten hat claimDirectTops exklusiv angelegt; ob sie noch unsere sind,
// prüft finishDirs vor jeder Ebene (finishDirectLevel, Sicherheitsfix
// 2026-12-08 - die frühere Annahme „gab es vor dem Lauf nicht, also
// unseres“ galt nicht, wenn ein Dritter sie vor rsync anlegte oder danach
// austauschte). Schnell ohne die Kinder neu zu
// prüfen: nur Verzeichnisse (keine Dateien), ebenenweise von oben,
// gleichzeitig (forEachParallel); unter einem fehlenden Verzeichnis wird
// nichts mehr gefragt - nach einem frühen Esc also nur wenige Anfragen.
// Ohne Verbindung zum Ziel: nichts.
//
// @param nodes - erfasste Einträge
// @param direct - Indizes des Direktwegs
// @return []copyNode - vorhandene Verzeichnisse (Reihenfolge beliebig;
// finishDirs ordnet nach Tiefe)
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func (r *copyRun) directExistingDirs(nodes []copyNode, direct []int) []copyNode {
	levels := map[int][]copyNode{}
	deepest := -1
	for _, i := range direct {
		node := nodes[i]
		if node.info == nil || !node.info.IsDir() {
			continue
		}
		depth := strings.Count(node.rel, "/")
		levels[depth] = append(levels[depth], node)
		deepest = max(deepest, depth)
	}
	var mu sync.Mutex
	present := map[string]bool{}
	var out []copyNode
	for depth := 0; depth <= deepest; depth++ {
		if fsConnectionLost(r.req.dst) {
			break
		}
		var todo []copyNode
		for _, node := range levels[depth] {
			// Nur unter einem schon belegten echten Verzeichnis (sonst
			// folgte Lstat einem Symlink in den Vorfahren)
			if parent := path.Dir(node.rel); parent == "." || present[parent] {
				todo = append(todo, node)
			}
		}
		if len(todo) == 0 {
			break
		}
		forEachParallel(todo, func(node copyNode) {
			info := r.directLstat(path.Join(r.req.dstDir, node.rel))
			if info == nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return
			}
			mu.Lock()
			present[node.rel] = true
			out = append(out, node)
			mu.Unlock()
		})
	}
	return out
}

// applyDirectResult verbucht die Gegenprobe: Verifiziertes zählt als
// übertragen (über remote), seine Verzeichnisse bekommen am Ende ihre
// Rechte (directDirs), beim Verschieben wird nur Verifiziertes in der
// Quelle gelöscht. Der Rest (nicht im Direktweg oder abweichend) geht in
// Erfassungsreihenfolge an den Weg über lokal.
//
// Fix 2026-12-08: Weichen Änderungszeit oder Rechte einer belegten Datei
// ab (rsync konnte die Zeit nicht setzen und ließ dann auch die Rechte auf
// 0600), setzt fixDirectAttrs sie per SFTP nach statt neu zu kopieren;
// scheitert das, zählt noteAttrFailure. Symlinks nicht: SFTP-setstat
// folgte dem Link. Verzeichnisse setzt finishDirs ohnehin.
//
// @param nodes - erfasste Einträge
// @param direct - Indizes des Direktwegs
// @param check - Ergebnis der Gegenprobe je Position in direct
// @return []copyNode - Rest für den Weg über lokal
// @author Kurt Ingwer
// @date   2026-12-08 22:20
func (r *copyRun) applyDirectResult(nodes []copyNode, direct []int, check directVerifyResult) []copyNode {
	verified := make([]bool, len(nodes))
	inDirect := make([]bool, len(nodes))
	var files, mismatches int
	var size int64
	var remove []copyNode
	var fixes []directAttrFix
	for pos, i := range direct {
		inDirect[i] = true
		node := nodes[i]
		if !check.ok[pos] {
			mismatches++
			continue
		}
		verified[i] = true
		if node.info.IsDir() {
			r.directDirs = append(r.directDirs, node)
			r.rememberMovedDir(node)
			continue
		}
		files++
		if node.info.Mode().IsRegular() {
			size = satAdd(size, max(node.info.Size(), 0))
			fix := directAttrFix{node: node, times: directTimeDiffers(node.info, check.found[pos]),
				perm: directPermDiffers(node.info, check.found[pos]), size: check.found[pos].Size()}
			if fix.times || fix.perm {
				fixes = append(fixes, fix)
			}
		}
		if r.req.move {
			remove = append(remove, node)
		}
	}
	r.mu.Lock()
	r.result.files += files
	r.result.bytes = satAdd(r.result.bytes, size)
	r.result.directFiles += files
	r.result.directBytes = satAdd(r.result.directBytes, size)
	r.progress.doneFiles, r.progress.doneBytes = r.result.files, r.result.bytes
	r.progress.verifying = false
	r.sendProgressLocked(true)
	r.mu.Unlock()
	r.req.logfSafe("Direktweg: Gegenprobe - %d Einträge in Ordnung, %d abweichend%s", len(direct)-mismatches, mismatches, map[bool]string{true: " - über lokal nachkopieren", false: ""}[mismatches > 0])
	// Oberste Verzeichnisse frisch prüfen, unmittelbar vor dem Nachsetzen
	// und dem Löschen der Quelle (Sicherheitsfix 2026-12-08)
	intact := r.directTopsForApply(nodes, direct, check)
	r.fixDirectAttrs(fixes, intact)

	// Verschieben: nur Verifiziertes löschen (Datei bzw. Symlink selbst)
	if len(remove) > 0 {
		forEachParallel(remove, func(node copyNode) {
			if r.ctx.Err() != nil {
				r.markIncomplete(node.top)
				return
			}
			if node.rel != node.top && !intact[node.top] {
				// Oberstes Verzeichnis nach der Gegenprobe ausgetauscht:
				// Quelle bleibt, Eintrag gilt als unvollständig
				r.markIncomplete(node.top)
				return
			}
			srcPath := path.Join(r.req.srcDir, node.rel)
			defer r.endActive(r.beginActive(srcPath))
			r.removeMovedSource(node, srcPath)
		})
	}

	var rest []copyNode
	for i, node := range nodes {
		if !inDirect[i] || !verified[i] {
			rest = append(rest, node)
		}
	}
	return rest
}

// fixDirectAttrs setzt Änderungszeit und/oder Rechte belegter Dateien,
// die am Ziel abweichen, per SFTP nach (gleichzeitig, forEachParallel; je
// Datei chmod und Chtimes zusammen wie setAttributes). Rechte = Quelle
// ohne Sonderbits (directPermDiffers). Fehler zählt noteAttrFailure
// (Hinweis in der Meldung, erster Fehler im Log). Nach Esc wird der Rest
// übergangen. Fix 2026-12-08 (vorher nur die Zeit: fixDirectTimes).
//
// Symlink-Schutz: SFTP-setstat folgt Symlinks. Unterhalb der obersten
// Ebene liegen die Dateien in dem obersten Verzeichnis, das
// claimDirectTops vor rsync exklusiv mit 0700 angelegt hat - dort kann
// kein Dritter tauschen, solange dieses Verzeichnis noch unseres ist. Das
// prüft applyDirectResult unmittelbar vorher frisch (intact,
// directTopsForApply); unter einem ausgetauschten obersten Verzeichnis
// wird nichts angefasst (Sicherheitsfix 2026-12-08: vorher galt die
// Annahme „0700 aus diesem Lauf“ auch für ein von Dritten vorab
// angelegtes oder nach rsync umbenanntes Verzeichnis). Oberste Einträge
// liegen im Zielverzeichnis des Nutzers, das Dritte beschreiben dürfen
// könnten: vor dem Nachsetzen frisch per Lstat prüfen (reguläre Datei,
// Größe wie in der Gegenprobe, Besitzer wie directOwner), sonst nicht
// anfassen und als nicht übernommen zählen. Ein Tausch genau zwischen
// Prüfung und setstat bleibt möglich (SECURITY_RISKS.md, Direktweg).
//
// Verbindung zum Ziel verloren (Folgepunkt 2026-12-08): kein „Ziel
// verweigert“ je Datei mehr, sondern wie finishDir - vor der Anfrage
// „unvollständig“ vermerken, ein Fehler mit Verbindungsverlust ist ein
// echter Fehler (fail).
//
// @param fixes - belegte reguläre Dateien mit abweichender Zeit/Rechten
// @param intact - oberste Verzeichnisse, die frisch geprüft unseres sind
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) fixDirectAttrs(fixes []directAttrFix, intact map[string]bool) {
	if len(fixes) == 0 {
		return
	}
	var times, perms int
	for _, fix := range fixes {
		if fix.times {
			times++
		}
		if fix.perm {
			perms++
		}
	}
	r.req.logfSafe("Direktweg: Änderungszeit bei %d Dateien, Rechte bei %d Dateien abweichend - wird nachgesetzt", times, perms)
	forEachParallel(fixes, func(fix directAttrFix) {
		if r.ctx.Err() != nil {
			return
		}
		node := fix.node
		dstPath := path.Join(r.req.dstDir, node.rel)
		if fsConnectionLost(r.req.dst) {
			// Verbindung weg: nicht für jede Datei „Ziel verweigert“ zählen
			r.markIncomplete(node.top)
			return
		}
		if path.Dir(node.rel) == "." {
			info := r.directLstat(dstPath)
			if info == nil && fsConnectionLost(r.req.dst) {
				r.markIncomplete(node.top)
				return
			}
			if info == nil || !info.Mode().IsRegular() || info.Size() != fix.size || !r.directOwner.matches(info) {
				r.noteAttrFailure(dstPath, errDirectAttrChanged)
				return
			}
		} else if !intact[node.top] {
			// Oberstes Verzeichnis nicht mehr nachweislich unseres
			r.noteAttrFailure(dstPath, errDirectTopChanged)
			return
		}
		mtime := node.info.ModTime()
		var err error
		switch {
		case fix.times && fix.perm:
			err = setAttributes(r.req.dst, dstPath, node.info.Mode().Perm(), mtime)
		case fix.perm:
			err = r.req.dst.Chmod(dstPath, node.info.Mode().Perm())
		default:
			err = r.req.dst.Chtimes(dstPath, mtime, mtime)
		}
		switch {
		case err == nil:
		case fsLostAfter(r.req.dst, err):
			r.fail(node, dstPath, err)
		default:
			r.noteAttrFailure(dstPath, err)
		}
	})
}

// errDirectAttrChanged - ein oberster Eintrag ist beim Nachsetzen von Zeit
// bzw. Rechten keine reguläre Datei der belegten Größe mehr (getauscht?):
// nicht angefasst (fixDirectAttrs)
var errDirectAttrChanged = errors.New("direct transfer: target changed before setting attributes")

// errDirectTopChanged - das oberste Verzeichnis eines Direktweg-Eintrags
// ist nicht mehr das, das claimDirectTops angelegt hat (kein echtes
// Verzeichnis, nicht 0700 oder anderer Besitzer): darunter wird nichts
// angefasst (fixDirectAttrs, finishDirectLevel)
var errDirectTopChanged = errors.New("direct transfer: top directory replaced")

// directOwner ist der Besitzer der obersten Verzeichnisse, die
// claimDirectTops angelegt hat - der Bezug für alle späteren Prüfungen am
// Ziel. Die UID stammt aus der Lstat-Antwort des Servers (pkg/sftp:
// *sftp.FileStat in Sys()); Dateisysteme ohne UID (nur Test-Fakes)
// vergleichen nur „UID bekannt“ = „UID bekannt“.
type directOwner struct {
	// set - Bezug festgelegt (mindestens ein Verzeichnis angelegt)
	set bool
	// known - der Server lieferte eine UID
	known bool
	// uid - UID des Besitzers (nur bei known)
	uid uint32
}

// matches meldet, ob ein Zieleintrag dem gemerkten Besitzer gehört. Ohne
// Bezug (kein oberstes Verzeichnis angelegt, nur Dateien und Symlinks
// oben) gibt es nichts zu vergleichen: true - dort gilt die Lstat-Prüfung
// von Typ und Größe wie bisher.
//
// @param info - Lstat- bzw. ReadDir-Angaben des Ziels
// @return bool - true = gleicher Besitzer (bzw. kein Bezug)
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (o directOwner) matches(info os.FileInfo) bool {
	if !o.set {
		return true
	}
	if info == nil {
		return false
	}
	uid, known := fileOwnerUID(info)
	return known == o.known && (!known || uid == o.uid)
}

// directTopIntact meldet, ob info (frische Lstat- bzw. ReadDir-Angabe am
// Ziel) noch das oberste Verzeichnis ist, das claimDirectTops für top
// angelegt hat: angelegt in diesem Lauf, echtes Verzeichnis (kein
// Symlink), gemerkter Besitzer, kein Schreibrecht für Gruppe und Andere
// (directNoForeignWrite; normal ist es 0700, rsync -p mit --chmod=D0700
// lässt es so). Nur dann konnte seit dem Anlegen niemand außer root darin
// etwas ablegen oder austauschen.
//
// @param top - Name des obersten Eintrags
// @param info - Angaben am Ziel
// @return bool - true = unverändert unseres
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) directTopIntact(top string, info os.FileInfo) bool {
	return r.directTops[top] && r.directOwner.set && directNoForeignWrite(info) && r.directOwner.matches(info)
}

// directNoForeignWrite meldet, ob info ein echtes Verzeichnis (kein
// Symlink) beschreibt, in dem weder Gruppe noch Andere schreiben dürfen
// (Rechte & 0022 == 0; eine POSIX-ACL mit Schreibrecht zeigt sich in den
// Gruppenbits als Maske). Nur wer schreiben darf, kann darin Einträge
// anlegen, umbenennen oder durch Symlinks ersetzen.
//
// @param info - Lstat-Angaben
// @return bool - true = nur der Besitzer (und root) kann darin ändern
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func directNoForeignWrite(info os.FileInfo) bool {
	return info != nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm()&0o022 == 0
}

// directTopsIntact prüft die genannten obersten Verzeichnisse frisch per
// Lstat (gleichzeitig, jedes einmal; directTopIntact).
//
// @param tops - Namen oberster Einträge (doppelte erlaubt)
// @return map[string]bool - true = unverändert unseres
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) directTopsIntact(tops []string) map[string]bool {
	seen := map[string]bool{}
	var todo []string
	for _, top := range tops {
		if !seen[top] {
			seen[top] = true
			todo = append(todo, top)
		}
	}
	var mu sync.Mutex
	out := make(map[string]bool, len(todo))
	forEachParallel(todo, func(top string) {
		if !r.directTops[top] {
			return
		}
		info := r.directLstat(path.Join(r.req.dstDir, top))
		if !r.directTopIntact(top, info) {
			return
		}
		mu.Lock()
		out[top] = true
		mu.Unlock()
	})
	return out
}

// directTopsForApply prüft nach der Gegenprobe frisch die obersten
// Verzeichnisse aller belegten Einträge unterhalb der obersten Ebene
// (für fixDirectAttrs und das Löschen der Quelle bei F6). Ein nicht mehr
// intaktes Verzeichnis kommt mit einer Logzeile ins Log.
//
// @param nodes - erfasste Einträge
// @param direct - Indizes des Direktwegs
// @param check - Ergebnis der Gegenprobe
// @return map[string]bool - true = unverändert unseres
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) directTopsForApply(nodes []copyNode, direct []int, check directVerifyResult) map[string]bool {
	var tops []string
	for pos, i := range direct {
		node := nodes[i]
		if check.ok[pos] && node.rel != node.top && !node.info.IsDir() {
			tops = append(tops, node.top)
		}
	}
	if len(tops) == 0 {
		return map[string]bool{}
	}
	intact := r.directTopsIntact(tops)
	changed := 0
	for _, top := range tops {
		if !intact[top] {
			changed++
		}
	}
	if changed > 0 && !fsConnectionLost(r.req.dst) {
		r.req.logfSafe("Direktweg: oberstes Verzeichnis nach der Gegenprobe ausgetauscht - %d Einträge darin unberührt, Quelle bleibt", changed)
	}
	return intact
}

// claimDirectTops legt vor rsync jedes oberste Verzeichnis des Direktwegs
// selbst an (Sicherheitsfix 2026-12-08, Abschluss-Review Build 94 Fund 1):
//  1. Mkdir per SFTP - exklusiv: scheitert, wenn der Pfad schon existiert
//     (auch als Symlink), es wird nie ein vorhandenes übernommen.
//  2. Lstat: echtes Verzeichnis; Besitzer merken (directOwner).
//  3. chmod 0700 (wie startDirJob; ein Fehler allein schadet nicht, z. B.
//     sftp-server -P setstat - rsync setzt 0700 über --chmod=D0700).
//  4. Durften Gruppe oder Andere beim Anlegen schreiben (Umask 002, ACL),
//     hätte jemand zwischen 1 und 3 etwas hineinlegen können: dann erneut
//     Lstat (jetzt ohne fremdes Schreibrecht) und ReadDir (leer).
//
// Danach kann außer root niemand mehr darin etwas ablegen; rsync schreibt
// hinein (-r nutzt ein vorhandenes Verzeichnis, -p mit --chmod=D0700 setzt
// 0700, mit rsync 3.5.2 geprüft: gelistet und als implizites Verzeichnis),
// finishDirs setzt am Ende die Originalrechte.
//
// Ohne diesen Schritt lag zwischen der Prüfung „Ziel fehlt“
// (directCandidates) und dem Anlegen durch rsync die Probeverbindung und
// das Schreiben der Liste: Ein Dritter mit Schreibrecht im Zielverzeichnis
// konnte das Verzeichnis vorher anlegen (rsync schrieb hinein, die Daten
// lagen bei ihm) und darin Symlinks unterschieben, denen das spätere
// setstat (fixDirectAttrs, finishDirs) folgte.
//
// Den Besitzer legt das erste gelungene Verzeichnis in
// Erfassungsreihenfolge fest; jedes weitere muss denselben haben.
// Scheitert ein Schritt, läuft der Eintrag über lokal (aus candidates
// entfernt); ein eben angelegtes, aber nicht bestätigtes Verzeichnis wird
// per RemoveDir (nur leer, nie eine Datei) wieder entfernt. Nur für
// Verzeichnisse - oberste Dateien und Symlinks legt rsync über eine
// Temp-Datei an, sie prüft fixDirectAttrs frisch.
//
// @param nodes - erfasste Einträge
// @param candidates - oberste Namen für den Direktweg (wird verändert)
// @return int - Zahl der Verzeichnisse, die über lokal laufen
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) claimDirectTops(nodes []copyNode, candidates map[string]bool) int {
	var tops []int
	for i, node := range nodes {
		if node.rel == node.top && candidates[node.top] && node.info != nil && node.info.IsDir() {
			tops = append(tops, i)
		}
	}
	if len(tops) == 0 {
		return 0
	}
	infos := make([]os.FileInfo, len(nodes))
	made := make([]bool, len(nodes))
	forEachParallel(tops, func(i int) {
		if r.ctx.Err() != nil {
			return
		}
		p := path.Join(r.req.dstDir, nodes[i].rel)
		if err := r.req.dst.Mkdir(p); err != nil {
			return
		}
		// Jeder Index gehört genau einer Goroutine
		made[i] = true
		info, err := r.req.dst.Lstat(p)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return
		}
		// Während der Übertragung nur für den Besitzer zugänglich
		chmodErr := r.req.dst.Chmod(p, 0o700)
		if !directNoForeignWrite(info) {
			// Fremdes Schreibrecht beim Anlegen: chmod muss gewirkt haben,
			// und das Verzeichnis muss noch leer sein
			if chmodErr != nil {
				return
			}
			again, err := r.req.dst.Lstat(p)
			if err != nil || !directNoForeignWrite(again) || !sameDirectOwner(info, again) {
				return
			}
			if entries, err := r.req.dst.ReadDir(p); err != nil || len(entries) != 0 {
				return
			}
		}
		infos[i] = info
	})
	if r.directTops == nil {
		r.directTops = map[string]bool{}
	}
	failed := 0
	var undo []string
	for _, i := range tops {
		node := nodes[i]
		info := infos[i]
		if info != nil && !r.directOwner.set {
			uid, known := fileOwnerUID(info)
			r.directOwner = directOwner{set: true, known: known, uid: uid}
		}
		if info != nil && r.directOwner.matches(info) {
			r.directTops[node.top] = true
			continue
		}
		delete(candidates, node.top)
		failed++
		if made[i] {
			undo = append(undo, path.Join(r.req.dstDir, node.rel))
		}
	}
	forEachParallel(undo, func(p string) {
		_ = r.req.dst.RemoveDir(p)
	})
	return failed
}

// sameDirectOwner meldet, ob zwei Angaben denselben Besitzer nennen (ohne
// UID auf beiden Seiten: gleich - nur Test-Fakes).
//
// @param a - erste Angabe
// @param b - zweite Angabe
// @return bool - true = gleicher Besitzer
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func sameDirectOwner(a, b os.FileInfo) bool {
	ua, ka := fileOwnerUID(a)
	ub, kb := fileOwnerUID(b)
	return ka == kb && ua == ub
}

// removeEmptyDirectClaims entfernt nach Esc die von claimDirectTops
// angelegten obersten Verzeichnisse, in die rsync noch nichts geschrieben
// hat (RemoveDir löscht nur leere Verzeichnisse, nie eine Datei oder einen
// Symlink): Ein leeres Verzeichnis ist kein „bereits übertragener“
// Eintrag. Volle bleiben und bekommen ihre Rechte (directAbort).
//
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) removeEmptyDirectClaims() {
	if fsConnectionLost(r.req.dst) {
		return
	}
	var dirs []string
	for top := range r.directTops {
		dirs = append(dirs, path.Join(r.req.dstDir, top))
	}
	forEachParallel(dirs, func(p string) {
		_ = r.req.dst.RemoveDir(p)
	})
}

// releaseDirectClaims entfernt die von claimDirectTops angelegten (noch
// leeren) obersten Verzeichnisse wieder, wenn rsync gar nicht lief - der
// Weg über lokal legt sie dann selbst an. RemoveDir löscht nur leere
// Verzeichnisse, nie eine Datei oder einen Symlink; was nicht leer ist,
// bleibt stehen (der Weg über lokal führt es dann zusammen).
//
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) releaseDirectClaims() {
	var dirs []string
	for top := range r.directTops {
		dirs = append(dirs, path.Join(r.req.dstDir, top))
	}
	forEachParallel(dirs, func(p string) {
		_ = r.req.dst.RemoveDir(p)
	})
	r.directTops = nil
	r.directOwner = directOwner{}
}

// logfSafe schreibt ins Log des Auftrags, wenn eines gesetzt ist.
//
// @param format - Format
// @param args - Werte
// @date   2026-12-07 13:20
func (req copyRequest) logfSafe(format string, args ...interface{}) {
	if req.logf != nil {
		req.logf(format, args...)
	}
}

// Übersetzungszeit-Prüfung: sftpFS ist ein directServer
var _ directServer = (*sftpFS)(nil)
