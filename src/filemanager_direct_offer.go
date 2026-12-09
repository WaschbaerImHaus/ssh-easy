// Paket main - Datei-Manager: Schwelle für den Direktweg Server 1 -> Server 2
// (Build 95)
//
// Nutzerwunsch (2026-12-09): Der Risikohinweis „direkt oder über diesen PC“
// störte bei jeder kleinen Kopie. Er erscheint jetzt erst, wenn der Auftrag
// mindestens directPromptMinFiles Dateien ODER mindestens
// directPromptMinBytes Daten umfasst. Darunter gibt es weder Vorprüfung
// noch Hinweis noch Agent: die Kopie läuft still über lokal, mit genau
// einer Logzeile und dem Grund directBelowThreshold (ohne Anzeige).
//
// Gezählt wird nur, was tatsächlich direkt ginge (Review-Fund Build 95):
// Vor der Schwelle bestimmt directCandidates die obersten Einträge, deren
// Ziel noch NICHT existiert (nur Lstat über ssh-easys eigene Verbindung
// zum Ziel, kein Befehl, kein Agent). Darunter zählen nur Einträge, die
// directList auch in den Direktweg nähme: keine Kollisionen nach
// looseTargetKey (directFoldCollisions), keine Geräte, Pipes oder Sockets
// (rsync -rlpt überträgt sie nicht). Gezählt wird mit copyTally wie beim
// Kopieren selbst (assemble, filemanager_scan.go): Symlinks als Dateien
// mit 0 Bytes, Bytes nur regulärer Dateien, ohne Überlauf (satAdd).
// Vorher kam der Hinweis z. B. für einen 1-GB-Ordner, dessen oberstes Ziel
// schon existierte - nach „j“ lief dann doch alles über lokal.
//
// Ablauf (nur Server 1 -> Server 2; gleiches Konto bleibt wie bisher:
// Vorprüfung vor dem Start, direkt ohne Hinweis, unabhängig von der Größe):
//  1. fmStartCopy startet den Kopiervorgang sofort mit einem Gate
//     (copyRequest.directGate), OHNE Vorprüfung.
//  2. runCopy erfasst wie immer (scan). Danach entscheidet awaitDirect:
//     Kandidaten prüfen (Lstat am Ziel); keine Kandidaten oder unter der
//     Schwelle -> Logzeile, über lokal weiter. Ab der Schwelle -> Meldung
//     directOffer an die Oberfläche, der Vorgang WARTET am Gate. Die
//     Kandidaten merkt sich der Vorgang (directOffered): runDirect prüft
//     nach „j“ erneut und nimmt nur, was in BEIDEN Prüfungen frei war.
//  3. Die Oberfläche führt Vorprüfung (ohne Agent) und Risikohinweis wie
//     bisher aus (tui_filemanager_direct.go) und antwortet am Gate: Plan
//     (j/y), kein Plan mit Grund (n, Vorprüfung gescheitert) oder Abbruch
//     (q/Esc). Erst danach bekommt Server 1 in runDirect eine Freigabe des
//     Agenten - die Reihenfolge der Sicherheitsregeln bleibt.
//
// @author Kurt Ingwer
// @date   2026-12-09 17:07
package main

import (
	"fmt"
	"os"
)

// Schwelle des Direktwegs Server 1 -> Server 2 (Variablen, damit Tests sie
// herabsetzen können). Der Hinweis erscheint ab EINER der beiden Grenzen
// (jeweils einschließlich).
var (
	// directPromptMinFiles - ab so vielen Dateien wird der Direktweg angeboten
	directPromptMinFiles = 10000
	// directPromptMinBytes - ab so vielen Bytes (1 GiB) wird er angeboten
	directPromptMinBytes int64 = 1 << 30
)

// directOffer meldet der Oberfläche: Der Auftrag liegt über der Schwelle,
// bitte Vorprüfung und Risikohinweis ausführen und am Gate antworten.
type directOffer struct {
	// files - Dateien, die direkt gingen (ohne Verzeichnisse, mit
	// Symlinks; nur unter Kandidaten, siehe directCandidateSize)
	files int
	// bytes - Summe ihrer regulären Dateien
	bytes int64
}

// directAnswer ist die Antwort der Oberfläche am Gate (genau eine je
// Kopiervorgang).
type directAnswer struct {
	// plan - Plan nach „j“/„y“ (nil = über lokal)
	plan *directPlan
	// reason - Grund, warum über lokal (nur bei plan == nil; directOK =
	// keiner)
	reason directReason
	// abort - ganzen Vorgang abbrechen (q/Esc im Warte- oder Hinweisdialog)
	abort bool
}

// directJobSize zählt ALLE erfassten Einträge so, wie der Kopiervorgang sie
// zählt (copyTally): Nicht-Verzeichnisse als Dateien, Bytes nur regulärer
// Dateien. Die Schwelle nutzt directCandidateSize (nur, was direkt ginge).
//
// @param nodes - erfasste Einträge (scan)
// @return int - Dateien
// @return int64 - Bytes (ohne Überlauf, nie negativ)
// @date   2026-12-09 17:07
func directJobSize(nodes []copyNode) (int, int64) {
	var tally copyTally
	for _, node := range nodes {
		tally.add(node.info)
	}
	return tally.files, tally.bytes
}

// directCandidateSize zählt nur die Einträge, die der Direktweg tatsächlich
// übertragen würde - mit derselben Auswahl wie directList, aber ohne die
// Dateiliste zu bauen: oberster Eintrag ist Kandidat (Ziel existiert
// nicht), kein Kollisionspartner nach looseTargetKey samt Unterbaum
// (directFoldCollisions), nur reguläre Dateien und Symlinks (Geräte,
// Pipes, Sockets überträgt rsync -rlpt nicht; sie gehen über lokal).
// Unsichere Namen sind schon beim Erfassen herausgefallen (assemble), ihre
// Verzeichnisse listet directList nur einzeln - der Inhalt geht trotzdem
// direkt und zählt mit. Reine Rechenarbeit, kein Serverzugriff.
//
// @param nodes - erfasste Einträge (scan)
// @param candidates - oberste Namen für den Direktweg (directCandidates)
// @return int - Dateien (ohne Verzeichnisse, mit Symlinks)
// @return int64 - Bytes der regulären Dateien (ohne Überlauf, nie negativ)
// @author Kurt Ingwer
// @date   2026-12-09 17:07
func directCandidateSize(nodes []copyNode, candidates map[string]bool) (int, int64) {
	if len(candidates) == 0 {
		return 0, 0
	}
	colliding, _ := directFoldCollisions(nodes)
	var tally copyTally
	for _, node := range nodes {
		if !candidates[node.top] || node.info == nil || directUnderAny(colliding, node.rel) {
			continue
		}
		mode := node.info.Mode()
		if !mode.IsRegular() && mode&os.ModeSymlink == 0 {
			// Verzeichnisse zählen nicht; Geräte, Pipes, Sockets gehen
			// nie direkt
			continue
		}
		tally.add(node.info)
	}
	return tally.files, tally.bytes
}

// directWorthOffering entscheidet, ob der Direktweg Server 1 -> Server 2
// angeboten wird: ab directPromptMinFiles Dateien ODER ab
// directPromptMinBytes Bytes (jeweils einschließlich).
//
// @param files - Dateien des Auftrags
// @param bytes - Bytes des Auftrags
// @return bool - true = Vorprüfung und Risikohinweis
// @date   2026-12-09 14:37
func directWorthOffering(files int, bytes int64) bool {
	return files >= directPromptMinFiles || bytes >= directPromptMinBytes
}

// directBelowThresholdLog liefert die eine Logzeile für einen Auftrag, dessen
// direkt übertragbarer Teil unter der Schwelle liegt (nur Zahlen, keine
// Serverdaten).
//
// @param files - Dateien, die direkt gingen
// @param bytes - deren Bytes
// @return string - Logzeile
// @date   2026-12-09 17:07
func directBelowThresholdLog(files int, bytes int64) string {
	return fmt.Sprintf("Direktweg nicht angeboten: %d Dateien, %d Bytes für den Direktweg unter der Schwelle (%d Dateien oder %d Bytes) - über lokal",
		files, bytes, directPromptMinFiles, directPromptMinBytes)
}

// directNoCandidatesLog liefert die eine Logzeile für einen Auftrag ohne
// neues oberstes Ziel (alle vorhanden oder nicht prüfbar).
//
// @param tops - Zahl der obersten Einträge des Auftrags
// @return string - Logzeile
// @author Kurt Ingwer
// @date   2026-12-09 17:07
func directNoCandidatesLog(tops int) string {
	return fmt.Sprintf("Direktweg nicht angeboten: 0 neue Ziele (%d oberste Einträge, Ziel vorhanden oder nicht prüfbar) - über lokal", tops)
}

// directTopCount zählt die obersten Einträge (rel == top) der Erfassung.
//
// @param nodes - erfasste Einträge
// @return int - Zahl der obersten Einträge
// @author Kurt Ingwer
// @date   2026-12-09 17:07
func directTopCount(nodes []copyNode) int {
	n := 0
	for _, node := range nodes {
		if node.rel == node.top {
			n++
		}
	}
	return n
}

// awaitDirect läuft in runCopy nach dem Erfassen, nur mit Gate
// (Server 1 -> Server 2, Build 95). Zuerst die Kandidaten (directCandidates:
// nur Lstat über die eigene Zielverbindung, kein Befehl, kein Agent).
// Kein Kandidat (alle obersten Ziele vorhanden, Lstat-Fehler) oder der
// direkt übertragbare Teil (directCandidateSize) unter der Schwelle: Grund
// directBelowThreshold, genau eine Logzeile, weiter über lokal - die
// Vorprüfung läuft nie. Ab der Schwelle: Kandidaten merken
// (directOffered, runDirect schneidet damit seine erneute Prüfung),
// directOffer an die Oberfläche, dann Warten auf die Antwort. Ein Plan
// geht an runDirect (req.direct), ein Abbruch beendet den Vorgang (nichts
// kopiert). Endet der Vorgang während des Wartens (Esc, Datei-Manager
// geschlossen), wird ein schon gesendeter Plan aufgeräumt.
//
// @param nodes - erfasste Einträge
// @return []copyNode - weiter zu kopierende Einträge (nil = abgebrochen)
// @date   2026-12-09 17:07
func (r *copyRun) awaitDirect(nodes []copyNode) []copyNode {
	gate := r.req.directGate
	if gate == nil || r.ctx.Err() != nil || len(nodes) == 0 {
		// Ohne Gate, nach Abbruch oder an der Grenze (nodes == nil): nichts
		// zu entscheiden
		return nodes
	}
	candidates := r.directCandidates(nodes)
	if r.ctx.Err() != nil {
		// Esc während der Lstat-Abfragen: nichts zu entscheiden, der
		// Kopiervorgang endet als abgebrochen
		return nodes
	}
	if len(candidates) == 0 {
		// Kein neues oberstes Ziel: der Direktweg nähme nichts - still
		// über lokal (Review-Fund Build 95)
		r.setDirectReason(directBelowThreshold)
		if r.req.logf != nil {
			r.req.logf("%s", directNoCandidatesLog(directTopCount(nodes)))
		}
		return nodes
	}
	files, bytes := directCandidateSize(nodes, candidates)
	if !directWorthOffering(files, bytes) {
		r.setDirectReason(directBelowThreshold)
		if r.req.logf != nil {
			r.req.logf("%s", directBelowThresholdLog(files, bytes))
		}
		return nodes
	}
	// Nur diese Goroutine schreibt und liest directOffered (runDirect
	// gleich danach)
	r.directOffered = candidates
	select {
	case r.events <- copyEvent{directOffer: &directOffer{files: files, bytes: bytes}}:
	case <-r.ctx.Done():
		r.setCancelled()
		return nil
	}
	var answer directAnswer
	select {
	case answer = <-gate:
	case <-r.ctx.Done():
		// Eine Antwort, die vor dem Abbruch gesendet wurde, liegt im Puffer:
		// ihren Plan aufräumen (Auftragsordner, eigene Verbindung)
		select {
		case late := <-gate:
			late.plan.discard()
		default:
		}
		r.setCancelled()
		return nil
	}
	if answer.abort || r.ctx.Err() != nil {
		answer.plan.discard()
		r.setCancelled()
		return nil
	}
	if answer.plan == nil {
		if answer.reason != directOK {
			r.setDirectReason(answer.reason)
		}
		return nodes
	}
	// Nur diese Goroutine liest req.direct (runDirect gleich danach)
	r.req.direct = answer.plan
	return nodes
}
