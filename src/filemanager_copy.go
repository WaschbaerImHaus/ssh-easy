// Paket main - Datei-Manager (MC-Modus): Kopieren zwischen zwei Servern
//
// runCopy kopiert Einträge eines Verzeichnisses der Quelle in ein
// Verzeichnis des Ziels - Verzeichnisse rekursiv mit Inhalt, Symlinks als
// Symlink (ihr Ziel wird nicht verfolgt). Die Daten laufen über diesen
// Rechner („über lokal“): lesen von der Quelle, schreiben aufs Ziel; die
// Server müssen sich nicht gegenseitig erreichen. Seit Build 94 kann vorher
// die Direktübertragung laufen („über remote“, filemanager_direct*.go):
// Server 1 schickt per rsync selbst an Server 2 bzw. kopiert bei gleichem
// Konto auf dem Server; was sie nicht belegt übertragen hat, läuft danach
// hier über lokal.
//
// Ablauf:
//  1. Erfassen: Alle Einträge werden vorab gelistet (Gesamtgröße für den
//     Fortschritt; außerdem endet so auch ein Kopieren in ein eigenes
//     Unterverzeichnis desselben Servers garantiert).
//  2. Kopieren: Vorhandene Verzeichnisse werden zusammengeführt. Existiert
//     eine Datei/ein Symlink schon, wird über den Ereigniskanal nachgefragt
//     (überschreiben, überspringen, alle, keine, alle wenn neuer, alle wenn
//     größer, abbrechen). Seit Build 94 wartet der Eintrag dafür in einer
//     Warteschlange, alles andere wird im Hintergrund weiterkopiert
//     (filemanager_conflict.go). Fehler einzelner Einträge brechen nicht ab.
//  3. Jede Datei wird als exklusive Temp-Datei mit Rechten 0600
//     geschrieben und erst am Ende auf den Zielnamen umbenannt (siehe
//     copyData). Neue Verzeichnisse sind währenddessen 0700; ihre echten
//     Rechte setzt finishDirs am Ende. Rechte/Zeit-Fehler brechen nichts
//     ab (manche Hoster verbieten chmod/setstat) - außer bei privaten
//     Dateien. Seit 2026-12-08 werden sie gezählt (copyResult.attrFailures,
//     Hinweis in der Meldung, erster Fehler und Summe im Log) statt still
//     verworfen. Am Ziel schon vorhandene Verzeichnisse (mergedDirs)
//     bekommen am Ende ebenfalls die Zeit der Quelle, aber nie neue Rechte.
//  4. Schutz vor bösartigen Servern: Namen mit "/", "\" oder
//     Steuerzeichen werden abgelehnt, Zielpfade müssen im Zielverzeichnis
//     liegen, Größen werden überlaufsicher addiert, Anzahl und Tiefe der
//     Einträge sind begrenzt.
//
// Verschieben (move) ist dasselbe Kopieren; danach wird jede vollständig
// angekommene Datei in der Quelle gelöscht, am Ende auch die leer
// gewordenen Verzeichnisse (siehe filemanager_move.go). Auf demselben
// Konto wird stattdessen zuerst umbenannt (renameMoved, Build 90).
// Das Erfassen steht in filemanager_scan.go. Neue Teilbäume auf Servern
// mit GNU coreutils legt ein gebündeltes mkdir an (filemanager_dirbatch.go,
// Build 92).
//
// Fortschrittsmeldungen (laufender Eintrag, 100-ms-Drosselung) stehen in
// filemanager_progress.go (Build 92).
//
// Die Funktion kennt keine Oberfläche: Sie meldet Fortschritt, Rückfragen
// und das Ergebnis als copyEvent; auf die Antwort einer Rückfrage wartet nur
// der Auflöser der Warteschlange, nicht das übrige Kopieren (Build 94).
//
// @author Kurt Ingwer
// @date   2026-12-09 17:07
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// copyBufferSize - Schreibpuffer pro Datei für Ziele ohne WriteAt (dort
// schreibt pipeCopy der Reihe nach). Ziele mit WriteAt (SFTP, lokale
// Dateien) schreibt pipeCopyAt blockweise und gleichzeitig.
const copyBufferSize = 1 << 20

// copyProgressInterval - höchstens so oft wird Fortschritt gemeldet.
const copyProgressInterval = 100 * time.Millisecond

// errTargetTypeMismatch - Ziel existiert mit anderem Typ (Datei vs.
// Verzeichnis); es wird nicht ersetzt.
var errTargetTypeMismatch = errors.New("target exists with a different type")

// errSameFile - Quelle und Ziel sind dieselbe Datei (gleicher Server, gleicher
// Pfad); Kopieren würde die Quelle leeren.
var errSameFile = errors.New("source and target are the same file")

// errMoveCheckFailed - beim Verschieben ließ sich nicht sicher prüfen, ob
// Quelle und Ziel dasselbe Verzeichnis sind (Prüfdatei verschwunden).
var errMoveCheckFailed = errors.New("cannot tell whether source and target are the same directory")

// errUnsafeName - Name aus einem Verzeichnis enthält "/" oder "\" oder
// Steuerzeichen oder ist leer, "." bzw. "..". Ein bösartiger Server könnte
// so aus dem Zielverzeichnis des anderen Servers hinausschreiben (Path
// Traversal; "\" ist auf Windows-SFTP-Servern ein Pfadtrenner).
var errUnsafeName = errors.New("unsafe file name")

// errCannotProtect - der Zielserver lässt die Rechte einer privaten Datei
// (ohne Rechte für Gruppe/Andere) nicht einschränken; sie wäre dort für
// andere lesbar und wird deshalb nicht kopiert.
var errCannotProtect = errors.New("cannot restrict permissions on target")

// errUnsafeSymlink - Symlinks vom Server werden auf dem PC nicht angelegt
// (sein Ziel könnte auf vorhandene lokale Dateien zeigen).
var errUnsafeSymlink = errors.New("symlinks from a server are not created on the PC")

// errConnectionLost - die Verbindung zu Quelle oder Ziel ist abgerissen oder
// antwortete nicht mehr (watchConnection); der eigentliche Fehler steckt
// in connectionLostError.
var errConnectionLost = errors.New("connection lost")

// connectionLostError kennzeichnet einen Fehler nach Verbindungsverlust;
// errors.Is findet errConnectionLost und den ursprünglichen Fehler.
type connectionLostError struct {
	err error
}

// Error liefert "connection lost: <Ursache>", ohne den Text zu doppeln,
// wenn die Ursache das schon sagt (pkg/sftp meldet selbst "connection lost").
//
// @return string - Fehlertext
// @date   2026-10-24 20:29
func (e *connectionLostError) Error() string {
	msg := e.err.Error()
	if strings.Contains(msg, errConnectionLost.Error()) {
		return msg
	}
	return errConnectionLost.Error() + ": " + msg
}

// Unwrap liefert errConnectionLost und den ursprünglichen Fehler.
//
// @return []error - beide Fehler
// @date   2026-10-24 20:29
func (e *connectionLostError) Unwrap() []error {
	return []error{errConnectionLost, e.err}
}

// connectionWatcher meldet, ob die Verbindung eines Dateisystems verloren
// ging (sftpFS).
type connectionWatcher interface {
	connectionLost() bool
}

// fsConnectionLost meldet, ob die Verbindung eines Dateisystems verloren
// ging; Dateisysteme ohne Verbindung (lokaler PC) nie.
//
// @param fsys - Dateisystem
// @return bool - true wenn verloren
// @date   2026-10-24 20:29
func fsConnectionLost(fsys remoteFS) bool {
	w, ok := fsys.(connectionWatcher)
	return ok && w.connectionLost()
}

// connectionLossJudge bewertet den Fehler einer Anfrage: Ging dabei die
// Verbindung verloren? (sftpFS.lostAfter; wartet ggf. kurz auf die
// Überwachung)
type connectionLossJudge interface {
	lostAfter(err error) bool
}

// fsLostAfter meldet nach einem Fehler, ob die Verbindung verloren ist
// (sftpFS.lostAfter, sonst fsConnectionLost).
//
// @param fsys - Dateisystem
// @param err - Fehler der Anfrage
// @return bool - true wenn verloren
// @date   2026-11-15 15:03
func fsLostAfter(fsys remoteFS, err error) bool {
	if j, ok := fsys.(connectionLossJudge); ok {
		return j.lostAfter(err)
	}
	return fsConnectionLost(fsys)
}

// errCopyLimit - zu viele Einträge oder zu tief verschachtelt (Schutz vor
// bösartigen Servern mit endlosen Verzeichnisbäumen); nichts wird kopiert.
var errCopyLimit = errors.New("too many entries or nesting too deep")

// Grenzen beim Erfassen (Variablen, damit Tests sie verkleinern können)
var (
	copyMaxEntries = 1_000_000
	copyMaxDepth   = 128
)

// copyTempPrefix - Namensanfang der Temp-Dateien im Zielverzeichnis. Jede
// Datei wird erst unter "<Präfix><Zufall>.tmp" geschrieben und dann in
// einem Schritt auf den Zielnamen umbenannt.
const copyTempPrefix = ".ssh-easy-copy-"

// copyProbePrefix - Namensanfang der Prüfdatei beim Verschieben (sameEntry).
// Bewusst anders als copyTempPrefix: Das Aufräumen alter Temp-Dateien
// (auch einer zweiten Instanz) darf sie nie erfassen (Audit Build 82).
const copyProbePrefix = ".ssh-easy-probe-"

// copyRequest beschreibt einen Kopierauftrag.
type copyRequest struct {
	// Quelle und Ziel
	src, dst remoteFS
	// Verzeichnis der Einträge in der Quelle, Zielverzeichnis
	srcDir, dstDir string
	// Zu kopierende Einträge (Namen in srcDir)
	names []string
	// Quelle und Ziel liegen auf demselben Server (Host + Port gleich)
	sameHost bool
	// Beide Fenster nutzen dieselbe Verbindung (gleicher Eintrag, also
	// derselbe Benutzer): Verschieben darf dann umbenennen statt kopieren
	// (renameMoved, filemanager_move.go)
	sameAccount bool
	// Verschieben: Quelle nach erfolgreichem Kopieren löschen
	move bool
	// Kopierte Dateien als heruntergeladen kennzeichnen (Server -> PC)
	markDownloads bool
	// Keine Symlinks anlegen, sondern melden (Server -> PC)
	safeLinksOnly bool
	// Protokoll (z. B. entfernte Temp-Dateien; nil = nichts protokollieren)
	logf func(format string, args ...interface{})
	// Letzter gemeldeter Fortschritt zum Abholen durch die Oberfläche,
	// während eine Rückfrage offen ist (Build 94; nil = nicht ablegen)
	progressBox *copyProgressBox
	// Direktübertragung (Build 94, filemanager_direct.go): Plan aus der
	// bestandenen Vorprüfung (nil = alles über lokal). runCopy räumt ihn auf
	direct *directPlan
	// Gate des Direktwegs Server 1 -> Server 2 (Build 95,
	// filemanager_direct_offer.go): runCopy entscheidet nach dem Erfassen
	// über die Schwelle und wartet ab der Schwelle hier auf die Antwort der
	// Oberfläche (nil = keine Schwelle, kein Warten)
	directGate <-chan directAnswer
}

// copyConflictAnswer ist die Antwort auf "Ziel existiert schon".
type copyConflictAnswer int

const (
	// copyAnswerOverwrite - diese Datei überschreiben
	copyAnswerOverwrite copyConflictAnswer = iota
	// copyAnswerSkip - diese Datei überspringen
	copyAnswerSkip
	// copyAnswerOverwriteAll - diese und alle weiteren überschreiben
	copyAnswerOverwriteAll
	// copyAnswerSkipAll - diese und alle weiteren überspringen
	copyAnswerSkipAll
	// copyAnswerOverwriteNewer - diese und alle weiteren nur überschreiben,
	// wenn die Quelle neuer ist
	copyAnswerOverwriteNewer
	// copyAnswerOverwriteLarger - diese und alle weiteren nur überschreiben,
	// wenn die Quelle größer ist
	copyAnswerOverwriteLarger
	// copyAnswerAbort - gesamten Vorgang abbrechen
	copyAnswerAbort
)

// copyProgress ist der Stand eines Kopiervorgangs.
type copyProgress struct {
	// Noch beim Erfassen der Einträge?
	scanning bool
	// Aktuell bearbeiteter Pfad (Quelle)
	current string
	// Erledigte / gesamte Dateien (inkl. Symlinks) und Bytes
	doneFiles, totalFiles int
	doneBytes, totalBytes int64
	// Gefundene Verzeichnisse (beim Erfassen angezeigt, Build 90)
	totalDirs int
	// Verschieben: leere Quellverzeichnisse werden gerade gelöscht
	// (removeMovedDirs); erledigte und gesamte Verzeichnisse dieser Phase
	removingDirs bool
	removedDirs  int
	removeTotal  int
	// Weg der Daten (Build 94, Anzeige im Fortschritt; T4 setzt später
	// „über remote“ per setRoute)
	route copyRoute
	// So viele Rückfragen warten noch in der Schlange (ohne die gerade
	// gestellte; Build 94)
	queuedConflicts int
	// Direktweg (Build 94): rsync baut noch die Dateiliste auf, noch keine
	// Ausgabe
	listing bool
	// Direktweg (2026-12-08): Gegenprobe über die eigene Verbindung zum
	// Ziel läuft; geprüfte und gesamte Verzeichnisse (verifyDirect)
	verifying    bool
	verifiedDirs int
	verifyTotal  int
	// Laufende Nummer der Meldung (emitProgressLocked, ab 1; 0 = nicht
	// gemeldet). Die Oberfläche verwirft ältere Stände: Während einer
	// offenen Rückfrage sammeln sich im Ereigniskanal alte Meldungen, die
	// nach der Antwort sonst den Balken zurückspringen ließen (2026-12-08)
	seq uint64
}

// copyConflictInfo beschreibt Quelle und vorhandenes Ziel einer Rückfrage.
type copyConflictInfo struct {
	srcSize, dstSize int64
	srcTime, dstTime time.Time
}

// copyFailure ist ein Fehler bei einem einzelnen Eintrag.
type copyFailure struct {
	// Betroffener Pfad (Quelle bei Lesefehlern, Ziel bei Schreibfehlern)
	path string
	err  error
}

// copyResult ist das Ergebnis eines Kopiervorgangs.
type copyResult struct {
	// Vollständig kopierte Einträge (ohne Fehler und ohne Übersprungenes)
	copiedNames []string
	// Kopierte Dateien (inkl. Symlinks) und Bytes
	files int
	bytes int64
	// Verschieben: per Umbenennen verschobene oberste Einträge (renameMoved;
	// nicht in files/bytes)
	renamed int
	// Fehler einzelner Einträge
	failures []copyFailure
	// Vom Nutzer abgebrochen
	cancelled bool
	// Direktweg (Build 94): davon über remote übertragene und per
	// Gegenprobe belegte Dateien (inkl. Symlinks) und Bytes
	directFiles int
	directBytes int64
	// Direktweg war geplant, fiel aber zur Laufzeit aus (z. B. Kopfprüfung
	// gescheitert); directOK = kein Ausfall
	directReason directReason
	// Esc kam, während rsync lief (Build 94): Schon fertig übertragene
	// Dateien bleiben am Ziel, gezählt wird nichts (siehe runDirect)
	directInterrupted bool
	// Einträge, deren Änderungszeit oder Rechte das Ziel nicht setzen ließ
	// (setstat verweigert; kein Kopierfehler, nur ein Hinweis - Bugfix
	// 2026-12-08, siehe noteAttrFailure)
	attrFailures int
}

// copyEvent ist eine Meldung des Kopiervorgangs an die Oberfläche. Genau
// eines der Felder progress, conflict (+ conflictInfo), directOffer oder
// result ist gesetzt.
type copyEvent struct {
	progress     *copyProgress
	conflict     string
	conflictInfo copyConflictInfo
	// directOffer - Auftrag über der Schwelle: Vorprüfung und Risikohinweis
	// des Direktwegs, dann am Gate antworten (Build 95)
	directOffer *directOffer
	result      *copyResult
}

// copyNode ist ein erfasster Eintrag.
type copyNode struct {
	// Pfad relativ zu srcDir, z. B. "projekt/lib/x.go"
	rel string
	// Name des obersten Eintrags (für copiedNames)
	top  string
	info os.FileInfo
}

// copyOverwritePolicy ist eine für alle weiteren Rückfragen geltende Regel.
type copyOverwritePolicy int

const (
	policyAsk copyOverwritePolicy = iota
	policyAll
	policyNone
	policyNewer
	policyLarger
)

// copyRun hält den Zustand eines laufenden Kopiervorgangs.
type copyRun struct {
	ctx      context.Context
	req      copyRequest
	events   chan<- copyEvent
	answers  <-chan copyConflictAnswer
	progress copyProgress
	lastSent time.Time
	// Regel für alle weiteren Rückfragen; seit Build 94 nur unter r.mu
	// (der Auflöser setzt sie, dispatch liest sie: currentPolicy/setPolicy)
	policy copyOverwritePolicy
	result copyResult
	// Oberste Einträge mit Fehler oder Übersprungenem
	incomplete map[string]bool
	// Verzeichnisse (rel), deren Inhalt übersprungen wird
	skipDirs map[string]bool
	// Neu angelegte Verzeichnisse (Rechte/Zeit am Ende setzen; nur die,
	// deren dirJob gelungen ist)
	createdDirs []copyNode
	// Am Ziel schon vorhandene, zusammengeführte Verzeichnisse (echtes
	// Verzeichnis laut Lstat bzw. Ziel-Liste, kein Symlink): finishDirs setzt
	// am Ende NUR ihre Zeit auf die der Quelle, nie die Rechte (Bugfix
	// 2026-12-08: sonst trug jedes in einen vorhandenen Baum kopierte
	// Verzeichnis die Uhrzeit der Kopie, z. B. bei F6 nach Abbruch und
	// erneutem Start); nur dispatch schreibt
	mergedDirs []finishDir
	// Aufträge "Verzeichnis anlegen" dieses Laufs (rel -> Auftrag); die
	// Map nur in dispatch, finishDirs und removeMovedDirs (nach dirWG.Wait)
	dirJobs map[string]*dirJob
	// Laufende Aufträge "Verzeichnis anlegen"
	dirWG sync.WaitGroup
	// Höchstens so viele Verzeichnisse werden gleichzeitig angelegt
	dirSlots chan struct{}
	// Höchstens so viele Aufträge "Verzeichnis anlegen" sind offen
	dirPending chan struct{}
	// Grenze beim Erfassen erreicht (copyMaxEntries/copyMaxDepth)
	limitHit bool
	// Vorgemerkte liegen gebliebene Temp-Dateien (nur dispatch, gelöscht
	// am Ende: removeStaleTemps)
	staleTemps []staleTemp
	// Verschieben: Quellverzeichnisse, die am Ende gelöscht werden, wenn
	// sie leer sind (angelegt oder zusammengeführt, in Kopierreihenfolge)
	movedDirs []copyNode
	// Verschieben: Ergebnis der Prüfung "Quell- und Zielverzeichnis sind
	// dasselbe?" pro Verzeichnispaar
	sameDirs map[string]bool
	// Verschieben: oberste Einträge, die per Umbenennen schon fertig sind
	// (renameMoved; danach nur gelesen)
	renamed map[string]bool
	// Vorgehaltene Listen der Zielverzeichnisse (targetInfo; nil = einzeln
	// fragen); nur der Ablauf greift darauf zu, nie die Arbeiter
	dstDirs map[string]*targetListing
	// Zielpfade dieses Laufs (klein geschrieben, looseTargetKey); nur dispatch
	assigned map[string]bool
	// Laufende Übertragungen der Arbeiter (targetInfo wartet bei Kollisionen)
	inflight sync.WaitGroup
	// Schützt progress, lastSent, result, incomplete und die Felder der
	// Fortschrittsmeldung (active ... progressClosed): Arbeiter übertragen
	// gleichzeitig (filemanager_transfer.go)
	mu sync.Mutex
	// Gerade bearbeitete Einträge (Nummer -> Quellpfad) für die Anzeige
	// (Build 92, filemanager_progress.go); activeSeq zählt hoch
	active    map[uint64]string
	activeSeq uint64
	// Zurückgehaltene Meldung wartet auf ihren Zeitgeber (progressTimer);
	// progressGen macht ältere Zeitgeber ungültig; nach closeProgress keine
	// Meldung mehr
	progressTimer   *time.Timer
	progressPending bool
	progressGen     uint64
	progressClosed  bool
	// Nummer der zuletzt gemeldeten Fortschrittsmeldung (copyProgress.seq)
	progressSeq uint64
	// Hält alle Arbeiter an (Abbruch per Rückfrage oder Fehler des Kontexts)
	cancel context.CancelFunc
	// Gebündeltes mkdir (Build 92, filemanager_dirbatch.go), nur dispatch:
	// Verzeichnisse, die ein mkdir-Befehl anlegt (rel -> eigener Auftrag)
	batchJobs map[string]*dirJob
	// Verzeichnisse in zu kleinen oder ungeeigneten neuen Teilbäumen (nicht
	// erneut prüfen)
	batchSkip map[string]bool
	// Massenbefehle am Ziel: 0 = noch nicht geprüft, 1 = nutzbar, 2 = nicht
	batchState int
	batchExec  bulkExecer
	// Bündel für den Rest des Laufs aus (runDirBatch, eigene Goroutine:
	// mkdir hat nachweislich einen anderen Baum gesehen als SFTP)
	batchOff atomic.Bool
	// Warteschlange der Rückfragen (Build 94, filemanager_conflict.go):
	// dispatch legt hinein, der Auflöser (resolveQueue) nimmt heraus
	queue *conflictQueue
	// Zielschlüssel (looseTargetKey), die schon durch die Schlange liefen;
	// nur dispatch
	queuedKeys map[string]bool
	// Übertragungen, die der Auflöser an die Arbeiter gab (nur der Auflöser
	// ruft Add und Wait, die Arbeiter Done)
	queueJobs sync.WaitGroup
	// Direktweg (Build 94): Verzeichnisse (rel), in denen der Scan Unsicheres
	// fand (unsicherer Name, Lese- oder Lstat-Fehler); nur assemble schreibt
	uncleanDirs map[string]bool
	// Direktweg: per Gegenprobe belegte Verzeichnisse (finishDirs setzt ihre
	// Originalrechte, rsync legte sie mit 0700 an); nur runDirect schreibt
	directDirs []copyNode
	// Direktweg (Sicherheitsfix 2026-12-08): oberste Verzeichnisse, die
	// claimDirectTops vor rsync exklusiv mit 0700 angelegt hat (Name des
	// obersten Eintrags); nur runDirect schreibt, finishDirs liest danach
	directTops map[string]bool
	// Direktweg: Besitzer dieser Verzeichnisse (Bezug für alle späteren
	// Prüfungen am Ziel); nur runDirect schreibt
	directOwner directOwner
	// Direktweg Server 1 -> Server 2 (Build 95): oberste Namen, die beim
	// Angebot frei waren (awaitDirect); runDirect nimmt nur, was auch bei
	// seiner erneuten Prüfung frei ist. nil = kein Angebot (gleiches Konto,
	// Tests ohne Gate) - dann gilt allein die Prüfung in runDirect. Nur die
	// Goroutine von runCopy greift darauf zu (2026-12-09 17:07)
	directOffered map[string]bool
}

// runCopy führt einen Kopierauftrag aus und meldet am Ende genau ein
// copyEvent mit result. Abbruch über ctx oder die Antwort copyAnswerAbort.
// Beim Verschieben auf demselben Konto werden oberste Einträge zuerst per
// Umbenennen verschoben (renameMoved); nur der Rest wird kopiert. Mit
// req.direct läuft nach dem Erfassen zuerst der Direktweg (runDirect,
// Build 94), danach der Rest über lokal; mit req.directGate entscheidet
// vorher awaitDirect über die Schwelle (Build 95). Zum Schluss: liegen gebliebene
// Temp-Dateien löschen, DANN Rechte/Zeiten der Verzeichnisse setzen
// (finishDirs, Reihenfolge seit 2026-12-08), Summenzeile der nicht
// übernommenen Zeiten/Rechte ins Log.
//
// @param ctx - Abbruch-Kontext
// @param req - Auftrag
// @param events - Kanal für Fortschritt, Rückfragen und Ergebnis
// @param answers - Kanal für Antworten auf Rückfragen
// @date   2026-12-09 14:37
func runCopy(ctx context.Context, req copyRequest, events chan<- copyEvent, answers <-chan copyConflictAnswer) {
	run, cancel := newCopyRun(ctx, req, events, answers)
	defer cancel()
	// progress nur unter r.mu: ein Zeitgeber aus countScanned
	// (flushProgress) kann gleichzeitig lesen
	run.setScanning(true)
	run.renameMoved()
	nodes := run.scan()
	run.setScanning(false)
	if run.limitHit {
		// Grenze erreicht: gar nichts kopieren (schon Umbenanntes ist fertig;
		// ein Direktweg-Plan räumt runDirect auf)
		nodes = nil
		run.incomplete = map[string]bool{}
		for _, name := range req.names {
			if !run.renamed[name] {
				run.incomplete[name] = true
			}
		}
	}
	run.sendProgress(true)
	// Schwelle des Direktwegs Server 1 -> Server 2 (Build 95): erst mit den
	// erfassten Zahlen entscheiden; ab der Schwelle fragt die Oberfläche
	// (Vorprüfung, Risikohinweis), darunter still über lokal
	nodes = run.awaitDirect(nodes)
	// Direktübertragung (Build 94): was sie nicht belegt übertragen hat,
	// läuft danach über lokal; ohne Plan bleibt nodes unverändert
	nodes = run.runDirect(nodes)
	run.copyAll(nodes)
	// Erst liegen gebliebene Temp-Dateien löschen, dann die Zeiten der
	// Verzeichnisse setzen: Jedes Löschen ändert die Zeit des
	// Elternverzeichnisses (Bugfix 2026-12-08)
	run.removeStaleTemps()
	run.finishDirs()
	run.logAttrFailures()
	if req.move && !run.result.cancelled {
		run.removeMovedDirs()
	}

	for _, name := range req.names {
		// Umbenanntes ist fertig, auch wenn danach abgebrochen wurde
		if run.renamed[name] || (!run.incomplete[name] && !run.result.cancelled) {
			run.result.copiedNames = append(run.result.copiedNames, name)
		}
	}
	// Endstand ohne laufenden Eintrag, danach keine Meldung mehr (sonst
	// stünde ein veralteter Name da oder ein Zeitgeber käme nach dem Ergebnis)
	run.closeProgress()
	result := run.result
	events <- copyEvent{result: &result}
}

// newCopyRun legt den Zustand eines Kopiervorgangs an (auch für Tests,
// die einzelne Schritte wie scan prüfen).
//
// @param ctx - Abbruch-Kontext
// @param req - Auftrag
// @param events - Kanal für Fortschritt, Rückfragen und Ergebnis
// @param answers - Kanal für Antworten auf Rückfragen
// @return *copyRun - Zustand
// @return context.CancelFunc - beendet den eigenen Kontext des Vorgangs
// @date   2026-12-07 12:56
func newCopyRun(ctx context.Context, req copyRequest, events chan<- copyEvent, answers <-chan copyConflictAnswer) (*copyRun, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	run := &copyRun{
		ctx:         ctx,
		cancel:      cancel,
		dstDirs:     map[string]*targetListing{},
		assigned:    map[string]bool{},
		req:         req,
		events:      events,
		answers:     answers,
		incomplete:  map[string]bool{},
		skipDirs:    map[string]bool{},
		sameDirs:    map[string]bool{},
		renamed:     map[string]bool{},
		dirJobs:     map[string]*dirJob{},
		dirSlots:    make(chan struct{}, max(copyParallel, 1)),
		dirPending:  make(chan struct{}, copyMaxPendingDirs),
		batchJobs:   map[string]*dirJob{},
		batchSkip:   map[string]bool{},
		queue:       newConflictQueue(copyMaxPendingConflicts),
		queuedKeys:  map[string]bool{},
		uncleanDirs: map[string]bool{},
	}
	// Weg der Daten für die Anzeige (Build 94)
	run.progress.route = transferRouteFor(req.src, req.dst)
	return run, cancel
}

// safeEntryName prüft einen einzelnen Verzeichniseintrag für die Anzeige:
// nicht leer, nicht "." oder "..", kein "/" (nur so bleibt path.Join im
// Verzeichnis).
//
// @param name - Name vom Server
// @return bool - true wenn unbedenklich
// @date   2026-10-21 21:17
func safeEntryName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

// safeCopyName ist die strengere Prüfung beim Kopieren: zusätzlich kein
// Backslash (Pfadtrenner auf Windows-SFTP-Servern) und keine Steuerzeichen.
// Ein Doppelpunkt bleibt erlaubt: Unter Linux ist er ein normales Zeichen,
// mitten im Pfad führt er auch unter Windows nicht aus dem Verzeichnis.
//
// @param name - Name vom Server
// @return bool - true wenn unbedenklich
// @date   2026-10-21 21:17
func safeCopyName(name string) bool {
	if !safeEntryName(name) || strings.Contains(name, "\\") {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// insideDir prüft, ob p (nach Bereinigung) echt unterhalb von dir liegt -
// zweite Sicherung nach der Namensprüfung.
//
// @param dir - Verzeichnis
// @param p - Pfad
// @return bool - true wenn p in dir liegt (und nicht dir selbst ist)
// @date   2026-10-21 21:17
func insideDir(dir, p string) bool {
	d, c := path.Clean(dir), path.Clean(p)
	if d == "/" {
		return c != "/" && strings.HasPrefix(c, "/")
	}
	return strings.HasPrefix(c, d+"/")
}

// satAdd addiert ohne Überlauf und nie unter 0 (Größen meldet der Server,
// ein bösartiger kann absurde Werte schicken).
//
// @param a - Summe bisher
// @param b - Summand
// @return int64 - a+b, begrenzt auf [0, MaxInt64]
// @date   2026-10-21 21:17
func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if a+b < 0 {
		return 0
	}
	return a + b
}

// fail merkt einen Fehler und markiert den obersten Eintrag als unvollständig.
// Ist die Verbindung zu Quelle oder Ziel verloren, wird der Fehler als
// errConnectionLost gekennzeichnet (sonst sähe der Nutzer nur z. B. "EOF").
//
// @param node - Betroffener Eintrag
// @param p - Pfad für die Meldung
// @param err - Fehler
// @date   2026-10-24 20:29
func (r *copyRun) fail(node copyNode, p string, err error) {
	if !errors.Is(err, errConnectionLost) && (fsConnectionLost(r.req.src) || fsConnectionLost(r.req.dst)) {
		err = &connectionLostError{err: err}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.result.failures = append(r.result.failures, copyFailure{path: p, err: err})
	r.incomplete[node.top] = true
}

// markIncomplete merkt einen obersten Eintrag als unvollständig.
//
// @param top - Name des obersten Eintrags
// @date   2026-10-23 19:44
func (r *copyRun) markIncomplete(top string) {
	r.mu.Lock()
	r.incomplete[top] = true
	r.mu.Unlock()
}

// copyAll kopiert die erfassten Einträge: dispatch geht sie der Reihe nach
// durch, copyParallel Arbeiter übertragen die Dateien gleichzeitig, der
// Auflöser (resolveQueue, Build 94) stellt die Rückfragen der wartenden
// Einträge. Kehrt erst zurück, wenn die Warteschlange leer und alle
// Arbeiter fertig sind - finishDirs und removeMovedDirs laufen also erst
// danach (Elternverzeichnisse wartender Einträge bleiben so lange offen).
// Ein schon beim Erfassen beendeter Kontext gilt ebenfalls als Abbruch
// (sonst bliebe bei einem Abbruch vor dem ersten erfassten Eintrag die
// Liste leer und der Vorgang gälte als erfolgreich).
//
// @param nodes - Erfasste Einträge
// @date   2026-12-07 12:56
func (r *copyRun) copyAll(nodes []copyNode) {
	jobs, wait := r.startWorkers()
	resolved := make(chan struct{})
	go func() {
		defer close(resolved)
		r.resolveQueue(jobs)
	}()
	if !r.dispatch(nodes, jobs) || r.ctx.Err() != nil {
		// Abbruch: laufende Übertragungen anhalten (Temp-Dateien werden
		// dabei gelöscht)
		r.setCancelled()
	}
	// Keine neuen wartenden Einträge mehr; der Auflöser erledigt den Rest
	r.queue.close()
	<-resolved
	if r.ctx.Err() != nil {
		// Esc in einer Rückfrage oder während der Auflöser arbeitete
		r.setCancelled()
	}
	close(jobs)
	wait()
	// Auch leere neue Verzeichnisse müssen fertig sein (finishDirs)
	r.dirWG.Wait()
}

// dispatch geht die erfassten Einträge der Reihe nach durch: Verzeichnisse
// und Symlinks erledigt er selbst, Dateien übergibt er den Arbeitern,
// Einträge mit Rückfrage legt er in die Warteschlange (Build 94) und macht
// sofort weiter. Verzeichnisse, die ein gebündeltes mkdir anlegt (Build 92,
// planDirBatch), übernehmen nur dessen Auftrag - ihr Teilbaum ist neu, am
// Ziel muss nichts abgefragt werden.
//
// @param nodes - Erfasste Einträge
// @param jobs - Aufträge an die Arbeiter
// @return bool - false = Vorgang abgebrochen
// @date   2026-12-07 12:56
func (r *copyRun) dispatch(nodes []copyNode, jobs chan<- copyJob) bool {
	for i, node := range nodes {
		if r.ctx.Err() != nil {
			return false
		}
		if r.underSkippedDir(node.rel) {
			r.countSkipped(node)
			continue
		}
		srcPath := path.Join(r.req.srcDir, node.rel)
		dstPath := path.Join(r.req.dstDir, node.rel)
		// Der angezeigte Name kommt nicht mehr von hier: dispatch eilt den
		// Arbeitern voraus (Build 92, beginActive in filemanager_progress.go)
		r.sendProgress(false)

		// Zweite Sicherung: Ziel muss im Zielverzeichnis liegen
		if !insideDir(r.req.dstDir, dstPath) {
			r.fail(node, dstPath, errUnsafeName)
			r.skipDir(node)
			r.countSkipped(node)
			continue
		}

		if r.req.sameHost && path.Clean(srcPath) == path.Clean(dstPath) {
			r.fail(node, dstPath, errSameFile)
			r.skipDir(node)
			r.countSkipped(node)
			continue
		}
		if job, ok := r.batchJobs[node.rel]; ok {
			// Legt das gebündelte mkdir an (neuer Teilbaum)
			r.adoptBatchDir(node, dstPath, job)
			continue
		}
		existing, exists, skip := r.targetInfo(node.rel, dstPath)
		if skip {
			// Elternverzeichnis nicht angelegt: Inhalt übersprungen
			r.skipDir(node)
			r.countSkipped(node)
			continue
		}
		// Verschieben auf ein vorhandenes Ziel: ist es die Quelle selbst
		// (zweiter Verbindungseintrag zum selben Server)? Dann würde das
		// Löschen der Quelle die einzige Kopie vernichten
		if r.req.move && exists {
			if same, err := r.sameEntry(srcPath, dstPath); err != nil || same {
				if err == nil {
					err = errSameFile
				}
				r.fail(node, dstPath, err)
				r.skipDir(node)
				r.countSkipped(node)
				continue
			}
		}

		switch {
		case node.info.IsDir():
			r.copyDir(node, dstPath, existing, exists, nodes[i+1:])
		case node.info.Mode()&os.ModeSymlink != 0:
			if !r.copySymlink(node, srcPath, dstPath, existing, exists) {
				return false
			}
		default:
			if !r.copyRegular(node, srcPath, dstPath, existing, exists, jobs) {
				return false
			}
		}
	}
	return true
}

// copyDir legt ein Verzeichnis an bzw. führt es mit einem vorhandenen
// zusammen. Ein neues Verzeichnis entsteht wie bisher per startDirJob; die
// Verzeichnisse seines (ganz neuen) Teilbaums legt danach auf Servern mit
// GNU coreutils ein einziger mkdir-Befehl an (planDirBatch, Build 92).
//
// @param node - Verzeichnis
// @param dstPath - Zielpfad
// @param existing - vorhandenes Ziel (nur wenn exists)
// @param exists - Ziel vorhanden?
// Ein vorhandenes Verzeichnis merkt sich copyDir in mergedDirs: finishDirs
// setzt am Ende seine Zeit auf die der Quelle (seit 2026-12-08).
//
// @param rest - die folgenden erfassten Einträge (Teilbaum am Anfang)
// @date   2026-12-08 11:26
func (r *copyRun) copyDir(node copyNode, dstPath string, existing os.FileInfo, exists bool, rest []copyNode) {
	if exists {
		if !existing.IsDir() {
			r.fail(node, dstPath, errTargetTypeMismatch)
			r.skipDir(node)
			return
		}
		// Zusammengeführt: Einträge darin hängen weiter am Auftrag des neu
		// angelegten Elternverzeichnisses, falls es einen gibt
		// (Sicherheitsaudit Build 81 - sonst gälte ein Verzeichnis hinter
		// einem gescheiterten Mkdir als "gab es schon")
		if parent := r.parentDirJob(node); parent != nil {
			r.dirJobs[node.rel] = parent
		}
		// existing stammt aus Lstat bzw. der Ziel-Liste (ReadDir folgt
		// keinem Symlink): IsDir heißt echtes Verzeichnis. finishDirs prüft
		// vor dem Setzen der Zeit trotzdem erneut per Lstat
		r.mergedDirs = append(r.mergedDirs, finishDir{node: node, merged: true})
		r.rememberMovedDir(node)
		return
	}
	// Anlegen läuft im Hintergrund (startDirJob); Einträge darin warten
	// auf diesen Auftrag. Scheitert er, werden sie übersprungen
	job := r.startDirJob(node, dstPath)
	r.dirJobs[node.rel] = job
	r.rememberMovedDir(node)
	// Neu angelegt = leer: Einträge darin muss niemand mehr abfragen
	r.dstDirs[dstPath] = newTargetListing(nil)
	r.createdDirs = append(r.createdDirs, node)
	r.planDirBatch(node, dstPath, job, rest)
}

// copySymlink legt den Symlink am Ziel neu an (gleiches Linkziel); vom
// Server auf den PC (safeLinksOnly) wird er nur gemeldet. Existiert das Ziel
// und gilt „fragen“, wartet er in der Schlange (Build 94).
//
// @return bool - false = Vorgang abgebrochen
// @date   2026-12-07 12:56
func (r *copyRun) copySymlink(node copyNode, srcPath, dstPath string, existing os.FileInfo, exists bool) bool {
	if r.req.safeLinksOnly {
		// Server -> PC: Symlinks gar nicht anlegen. Ein Linkziel lässt sich
		// als Text nicht sicher prüfen - es kann auf schon vorhandene
		// Einträge im Zielordner zeigen (".ssh" in ~) oder über dort
		// liegende Symlinks hinausführen
		r.fail(node, srcPath, errUnsafeSymlink)
		r.countDone(node, 0)
		return true
	}
	parent := r.parentDirJob(node)
	if !parent.wait() {
		// Elternverzeichnis nicht angelegt: übersprungen
		r.countDone(node, 0)
		return true
	}
	target, err := r.req.src.ReadLink(srcPath)
	if err != nil {
		r.fail(node, srcPath, err)
		r.countDone(node, 0)
		return true
	}
	switch r.conflictStep(node, dstPath, existing, exists) {
	case stepSkip:
		r.countDone(node, 0)
		return true
	case stepQueue:
		return r.enqueueConflict(pendingConflict{node: node, isLink: true, linkTarget: target, parent: parent})
	}
	r.placeSymlink(node, srcPath, dstPath, target)
	return true
}

// placeSymlink legt einen Symlink unter einem Temp-Namen an und benennt ihn
// in einem Schritt auf den Zielnamen um (ersetzt ein vorhandenes Ziel, ohne
// ihm zu folgen); beim Verschieben wird danach die Quelle gelöscht. Zählt
// den Eintrag als erledigt. Aus dispatch und aus dem Auflöser.
//
// @param node - Symlink
// @param srcPath - Pfad in der Quelle
// @param dstPath - Zielpfad
// @param target - Linkziel
// @date   2026-12-07 12:56
func (r *copyRun) placeSymlink(node copyNode, srcPath, dstPath, target string) {
	defer r.countDone(node, 0)
	// Anlegen läuft: so lange gilt der Symlink als laufend
	defer r.endActive(r.beginActive(srcPath))
	tmp := tempCopyName(dstPath)
	if err := r.req.dst.Symlink(target, tmp); err != nil {
		r.fail(node, dstPath, err)
		return
	}
	if err := r.req.dst.RenameOverwrite(tmp, dstPath); err != nil {
		_ = r.req.dst.Remove(tmp)
		r.fail(node, dstPath, err)
		return
	}
	r.mu.Lock()
	r.result.files++
	r.mu.Unlock()
	r.removeMovedSource(node, srcPath)
}

// copyRegular prüft eine Datei (Typ, vorhandenes Ziel) und übergibt sie
// einem Arbeiter, der sie samt Rechten und Änderungszeit überträgt. Braucht
// sie eine Rückfrage, wartet sie in der Schlange (Build 94).
//
// @return bool - false = Vorgang abgebrochen
// @date   2026-12-07 12:56
func (r *copyRun) copyRegular(node copyNode, srcPath, dstPath string, existing os.FileInfo, exists bool, jobs chan<- copyJob) bool {
	if !node.info.Mode().IsRegular() {
		// Gerätedateien, Pipes, Sockets: nicht kopierbar
		r.fail(node, srcPath, errTargetTypeMismatch)
		r.countDone(node, 0)
		return true
	}
	switch r.conflictStep(node, dstPath, existing, exists) {
	case stepSkip:
		r.countDone(node, node.info.Size())
		return true
	case stepQueue:
		return r.enqueueConflict(pendingConflict{node: node, parent: r.parentDirJob(node)})
	}
	// Übertragen (und beim Verschieben danach die Quelle löschen) macht
	// ein Arbeiter - siehe transfer
	r.inflight.Add(1)
	select {
	case jobs <- copyJob{node: node, srcPath: srcPath, dstPath: dstPath, parent: r.parentDirJob(node)}:
		return true
	case <-r.ctx.Done():
		r.inflight.Done()
		return false
	}
}

// copyData überträgt den Inhalt einer Datei sicher:
//  1. Temp-Datei im Zielverzeichnis exklusiv anlegen (O_EXCL: kein
//     untergeschobener Symlink, keine fremde Datei wird benutzt)
//  2. sofort auf 0600 setzen - der Inhalt ist nie für andere lesbar; geht
//     das nicht und ist die Quelle privat, wird abgebrochen (errCannotProtect)
//  3. Inhalt schreiben (mit WriteAt mehrere Blöcke gleichzeitig), dann
//     echte Rechte und Änderungszeit gleichzeitig setzen
//  4. in einem Schritt auf den Zielnamen umbenennen (ersetzt ein vorhandenes
//     Ziel bzw. einen Symlink dort, ohne ihm zu folgen)
//
// Die Quelle wird dabei nie geleert, auch wenn Quelle und Ziel unerkannt
// dieselbe Datei sind (zwei Verbindungseinträge auf denselben Server). Bei
// Fehler oder Abbruch wird die Temp-Datei gelöscht; ein vorhandenes Ziel
// bleibt dann unverändert.
//
// @param srcPath - Quelle
// @param dstPath - Ziel
// @param info - Infos der Quelle (Rechte, Zeit)
// Verweigert das Ziel Rechte/Zeit, gilt die Datei trotzdem als kopiert;
// das zählt noteAttrFailure (seit 2026-12-08, vorher still verworfen).
//
// @return error - Fehler beim Lesen/Schreiben oder ctx.Err()
// @date   2026-12-08 11:26
func (r *copyRun) copyData(srcPath, dstPath string, info os.FileInfo) (err error) {
	reader, err := r.req.src.OpenRead(srcPath)
	if err != nil {
		return err
	}
	defer reader.Close()

	tmp := tempCopyName(dstPath)
	writer, err := r.req.dst.CreateExclusive(tmp)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = r.req.dst.Remove(tmp)
		}
	}()
	perm := info.Mode().Perm()
	if chmodErr := r.req.dst.Chmod(tmp, 0o600); chmodErr != nil && perm&0o077 == 0 {
		writer.Close()
		return errCannotProtect
	}

	counter := &copyCountingWriter{run: r}
	defer func() {
		if err != nil {
			// Fortschritt dieser Datei zurücknehmen; der Aufrufer zählt sie
			// danach als erledigt (Balken erreicht trotzdem 100 %)
			r.mu.Lock()
			r.progress.doneBytes -= counter.n
			r.mu.Unlock()
		}
	}()
	// Lesen und Schreiben gleichzeitig (Lesevorlauf im gemeinsamen Budget)
	if at, ok := writer.(io.WriterAt); ok {
		// Mehrere Blöcke gleichzeitig unterwegs: keine Pause nach jedem Block
		_, err = pipeCopyAt(r.ctx, at, reader, copyReadAhead, counter.add)
	} else {
		buffered := bufio.NewWriterSize(writer, copyBufferSize)
		counter.w = buffered
		_, err = pipeCopy(r.ctx, counter, reader, copyReadAhead)
		if err == nil {
			err = buffered.Flush()
		}
	}
	if closeErr := writer.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = r.ctx.Err()
	}
	if err != nil {
		return err
	}
	// Herkunft "Internet" kennzeichnen (Windows warnt vor dem Ausführen),
	// solange die Temp-Datei noch 0600 ist - ein Schreibschutz aus den
	// Originalrechten würde das verhindern. Scheitert es, wird die Datei
	// nicht abgelegt (sonst läge z. B. eine unmarkierte .exe auf dem PC)
	if marker, ok := r.req.dst.(downloadMarker); ok && r.req.markDownloads {
		if err := marker.MarkDownloaded(tmp); err != nil {
			return err
		}
	}
	// Rechte und Zeit übernehmen (gleichzeitig, die Datei ist geschlossen).
	// Ein Fehler hier bricht nichts ab (eingeschränkte Hoster), wird aber
	// gezählt - erst nach gelungenem Umbenennen, denn scheitert das, ist es
	// ohnehin ein Kopierfehler (z. B. Verbindung weg)
	attrErr := setAttributes(r.req.dst, tmp, perm, info.ModTime())
	if err := r.req.dst.RenameOverwrite(tmp, dstPath); err != nil {
		return err
	}
	if attrErr != nil {
		r.noteAttrFailure(dstPath, attrErr)
	}
	return nil
}

// fsAcceptsName meldet, ob ein Dateisystem einen Namen unverändert anlegen
// kann (lokales Windows: keine Gerätenamen, kein ":" usw.).
//
// @param fsys - Dateisystem
// @param name - Name
// @return bool - true wenn anlegbar
// @date   2026-10-22 06:40
func fsAcceptsName(fsys remoteFS, name string) bool {
	v, ok := fsys.(nameValidator)
	return !ok || v.ValidName(name)
}

// tempProbeName liefert einen zufälligen Namen für die Prüfdatei beim
// Verschieben (sameEntry) im Verzeichnis des Ziels.
//
// @param dstPath - Zielpfad
// @return string - z. B. "/srv/b/.ssh-easy-probe-3f9a….tmp"
// @date   2026-10-26 21:15
func tempProbeName(dstPath string) string {
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	return path.Join(path.Dir(dstPath), copyProbePrefix+hex.EncodeToString(random)+".tmp")
}

// tempCopyName liefert einen zufälligen Temp-Namen im Verzeichnis des Ziels.
//
// @param dstPath - Zielpfad
// @return string - z. B. "/srv/b/.ssh-easy-copy-3f9a….tmp"
// @date   2026-10-21 21:17
func tempCopyName(dstPath string) string {
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	return path.Join(path.Dir(dstPath), copyTempPrefix+hex.EncodeToString(random)+".tmp")
}

// copyCountingWriter zählt geschriebene Bytes für den Fortschritt und
// bricht ab, sobald der Kontext beendet ist.
type copyCountingWriter struct {
	run *copyRun
	// Ziel für Write (nur ohne WriteAt; pipeCopyAt meldet über add)
	w io.Writer
	// In diese Datei geschriebene Bytes (unter run.mu)
	n int64
}

// Write leitet weiter, zählt und prüft auf Abbruch.
//
// @date   2026-10-24 20:10
func (c *copyCountingWriter) Write(b []byte) (int, error) {
	if err := c.run.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.w.Write(b)
	c.add(n)
	return n, err
}

// add verbucht geschriebene Bytes im Fortschritt; darf gleichzeitig
// aufgerufen werden (pipeCopyAt).
//
// @param n - geschriebene Bytes
// @date   2026-10-24 20:10
func (c *copyCountingWriter) add(n int) {
	c.run.mu.Lock()
	defer c.run.mu.Unlock()
	c.n += int64(n)
	c.run.progress.doneBytes = satAdd(c.run.progress.doneBytes, int64(n))
	c.run.sendProgressLocked(false)
}

// ask stellt eine Rückfrage und wartet auf die Antwort. Seit Build 94 ruft
// nur der Auflöser der Warteschlange sie auf (resolveQueue); das übrige
// Kopieren läuft währenddessen weiter. Vorher wird der Fortschritt sofort
// gemeldet, damit die Oberfläche die Zahl der wartenden Rückfragen kennt.
//
// @return copyConflictAnswer - Antwort
// @return bool - false bei Abbruch (Antwort oder Kontext)
// @date   2026-12-07 12:56
func (r *copyRun) ask(dstPath string, src, dst os.FileInfo) (copyConflictAnswer, bool) {
	event := copyEvent{conflict: dstPath, conflictInfo: copyConflictInfo{
		srcSize: src.Size(), dstSize: dst.Size(), srcTime: src.ModTime(), dstTime: dst.ModTime(),
	}}
	r.sendProgress(true)
	select {
	case r.events <- event:
	case <-r.ctx.Done():
		return copyAnswerAbort, false
	}
	select {
	case answer := <-r.answers:
		return answer, answer != copyAnswerAbort
	case <-r.ctx.Done():
		return copyAnswerAbort, false
	}
}

// finishDirs setzt Rechte und Zeit neu angelegter Verzeichnisse - von innen
// nach außen, damit das Setzen der Zeit nicht durch Änderungen am Inhalt
// wieder überschrieben wird und Rechte ohne x-Bit am Elternverzeichnis den
// Weg zu den Unterverzeichnissen nicht versperren. Alle Verzeichnisse einer
// Ebene laufen gleichzeitig (sonst bei vielen Verzeichnissen und hoher
// Latenz minutenlanges Warten). Seit Build 94 auch die per Gegenprobe
// belegten Verzeichnisse des Direktwegs (directDirs); vor jeder Ebene prüft
// finishDirectLevel deren oberste Verzeichnisse (Sicherheitsfix
// 2026-12-08: sonst folgte setstat nach einem Austausch des obersten
// Verzeichnisses einem untergeschobenen Symlink).
//
// Seit 2026-12-08 zusätzlich die am Ziel schon vorhandenen Verzeichnisse
// (mergedDirs): nur die Zeit, nie die Rechte - es sind nicht unsere
// Verzeichnisse. Wie rsync -t: die Zeit der Quelle beim Erfassen, auch wenn
// dieser Lauf darin nichts geändert hat (ein Vergleich „hat sich die
// Zielzeit geändert?“ taugt nicht: SFTP liefert nur ganze Sekunden, und die
// Prüfdatei von sameEntry ändert die Zeit selbst). Grenze: Nach einem
// abgebrochenen F6 tragen die Quellverzeichnisse schon die Zeit des
// Löschens - ein zweiter Lauf übernimmt diese. Nach einem Abbruch bleiben
// vorhandene Verzeichnisse unberührt:
// Ihr Inhalt ist dann nur teilweise kopiert, die Zeit der Quelle wäre
// irreführend (und Esc soll schnell wirken); ein neuer Lauf setzt sie.
// Fehler beim Setzen zählt noteAttrFailure; ist die Verbindung zum Ziel
// dabei verloren, ist das ein echter Fehler (fail), und die übrigen
// Verzeichnisse werden nur noch als unvollständig vermerkt.
// Aufrufen erst, wenn copyAll fertig ist (alle Arbeiter, Auflöser der
// Warteschlange und Verzeichnisaufträge) und removeStaleTemps gelaufen ist.
//
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) finishDirs() {
	levels := map[int][]finishDir{}
	deepest := 0
	add := func(node copyNode) {
		depth := strings.Count(node.rel, "/")
		levels[depth] = append(levels[depth], finishDir{node: node})
		deepest = max(deepest, depth)
	}
	for _, node := range r.createdDirs {
		if !r.dirJobs[node.rel].succeeded() {
			continue
		}
		add(node)
	}
	// Direktweg (Build 94): rsync legte ALLE Verzeichnisse mit 0700 an
	// (--chmod=D0700); hier bekommen die verifizierten ihre Originalrechte.
	// Sie laufen getrennt (direct), weil vor jeder Ebene ihr oberstes
	// Verzeichnis geprüft wird (finishDirectLevel, Sicherheitsfix 2026-12-08)
	directLevels := map[int][]copyNode{}
	for _, node := range r.directDirs {
		depth := strings.Count(node.rel, "/")
		directLevels[depth] = append(directLevels[depth], node)
		deepest = max(deepest, depth)
	}
	if r.ctx.Err() == nil {
		for _, d := range r.mergedDirs {
			// Unter einem gescheiterten neuen Elternverzeichnis (geerbter
			// Auftrag) nie etwas anfassen
			if !r.dirJobs[d.node.rel].succeeded() || r.underSkippedDir(d.node.rel) {
				continue
			}
			depth := strings.Count(d.node.rel, "/")
			levels[depth] = append(levels[depth], d)
			deepest = max(deepest, depth)
		}
	}
	for depth := deepest; depth >= 0; depth-- {
		level := levels[depth]
		if len(directLevels[depth]) > 0 {
			level = append(level, r.finishDirectLevel(directLevels[depth])...)
		}
		forEachParallel(level, r.finishDir)
	}
}

// finishDirectLevel prüft vor dem Setzen der Rechte einer Ebene von
// Direktweg-Verzeichnissen deren oberste Verzeichnisse frisch per Lstat
// (directTopsIntact: echtes Verzeichnis, genau 0700, Besitzer aus
// claimDirectTops). Nur dann liegt alles darunter noch in dem Baum, den
// rsync für uns angelegt hat; sonst folgte das setstat (SFTP folgt
// Symlinks) einem untergeschobenen Link oder träfe einen fremden Ordner.
// Verzeichnisse unter einem nicht mehr intakten obersten Verzeichnis
// werden nicht angefasst und zählen als nicht übernommen
// (noteAttrFailure). Ohne Verbindung zum Ziel: alle unverändert an
// finishDir (das vermerkt „unvollständig“ ohne Anfrage).
// Sicherheitsfix 2026-12-08 (Abschluss-Review Build 94, Fund 1).
//
// @param nodes - Direktweg-Verzeichnisse einer Ebene
// @return []finishDir - die freigegebenen Verzeichnisse
// @author Kurt Ingwer
// @date   2026-12-08 23:55
func (r *copyRun) finishDirectLevel(nodes []copyNode) []finishDir {
	out := make([]finishDir, 0, len(nodes))
	var intact map[string]bool
	if !fsConnectionLost(r.req.dst) {
		tops := make([]string, 0, len(nodes))
		for _, node := range nodes {
			tops = append(tops, node.top)
		}
		intact = r.directTopsIntact(tops)
	}
	if fsConnectionLost(r.req.dst) {
		// Verbindung weg (auch während der Prüfung): finishDir vermerkt
		// „unvollständig“, ohne weitere Anfrage und ohne setstat
		for _, node := range nodes {
			out = append(out, finishDir{node: node})
		}
		return out
	}
	for _, node := range nodes {
		if !intact[node.top] {
			r.noteAttrFailure(path.Join(r.req.dstDir, node.rel), errDirectTopChanged)
			continue
		}
		out = append(out, finishDir{node: node})
	}
	return out
}

// finishDir ist ein Verzeichnis, das finishDirs abschließt.
type finishDir struct {
	node copyNode
	// true = am Ziel schon vorhanden (mergedDirs): nur die Zeit setzen
	merged bool
}

// finishDir schließt ein Verzeichnis ab: neu angelegte bzw. per Direktweg
// belegte bekommen Rechte und Zeit der Quelle, vorhandene (merged) nur die
// Zeit - und nur, wenn am Pfad laut Lstat weiterhin ein echtes Verzeichnis
// steht (kein inzwischen untergeschobener Symlink; verschwunden = still
// übergehen); stimmt die Zeit schon, entfällt das Setzen. Darf gleichzeitig
// laufen (forEachParallel).
//
// @param d - Verzeichnis
// @date   2026-12-08 11:26
func (r *copyRun) finishDir(d finishDir) {
	node := d.node
	if fsConnectionLost(r.req.dst) {
		// Verbindung weg (Fehler schon vermerkt): nicht für jedes weitere
		// Verzeichnis einen eigenen Fehler sammeln
		r.markIncomplete(node.top)
		return
	}
	dstPath := path.Join(r.req.dstDir, node.rel)
	var err error
	if d.merged {
		info, lerr := r.req.dst.Lstat(dstPath)
		switch {
		case errors.Is(lerr, os.ErrNotExist):
			return
		case lerr != nil:
			err = lerr
		case !info.IsDir():
			// Kein echtes Verzeichnis mehr (z. B. Symlink): nie anfassen
			return
		case info.ModTime().Equal(node.info.ModTime()):
			// Zeit stimmt schon: nichts zu tun
			return
		default:
			mtime := node.info.ModTime()
			err = r.req.dst.Chtimes(dstPath, mtime, mtime)
		}
	} else {
		err = setAttributes(r.req.dst, dstPath, node.info.Mode().Perm(), node.info.ModTime())
	}
	if err == nil {
		return
	}
	if fsLostAfter(r.req.dst, err) {
		r.fail(node, dstPath, err)
		return
	}
	r.noteAttrFailure(dstPath, err)
}

// skipDir merkt ein Verzeichnis, dessen Inhalt übersprungen wird.
//
// @date   2026-10-21 21:03
func (r *copyRun) skipDir(node copyNode) {
	if node.info != nil && node.info.IsDir() {
		r.skipDirs[node.rel] = true
	}
}

// underSkippedDir prüft, ob ein Eintrag in einem übersprungenen Verzeichnis liegt.
//
// @date   2026-10-21 21:03
func (r *copyRun) underSkippedDir(rel string) bool {
	for dir := path.Dir(rel); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if r.skipDirs[dir] {
			return true
		}
	}
	return false
}

// countSkipped zählt einen übersprungenen Eintrag im Fortschritt als erledigt.
//
// @date   2026-10-21 21:03
func (r *copyRun) countSkipped(node copyNode) {
	if node.info != nil && !node.info.IsDir() {
		r.countDone(node, node.info.Size())
	}
}

// countDone zählt eine (nicht oder fehlerhaft kopierte) Datei als erledigt,
// damit der Fortschrittsbalken trotzdem 100 % erreicht.
//
// @date   2026-11-30 12:47
func (r *copyRun) countDone(node copyNode, size int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress.doneFiles++
	if node.info.Mode().IsRegular() {
		r.progress.doneBytes = satAdd(r.progress.doneBytes, max(size, 0))
	}
	// Gedrosselt (höchstens alle 100 ms, Nachzügler per Zeitgeber): bei
	// tausenden kleinen Dateien sonst eine Meldung pro Datei (Build 92)
	r.sendProgressLocked(false)
}

// writeFileAtomically schreibt Daten sicher in eine entfernte Datei (für
// den Editor): exklusive Temp-Datei im selben Verzeichnis, sofort 0600
// (geht das bei einer privaten Datei nicht -> errCannotProtect), Inhalt
// schreiben, Rechte perm setzen, in einem Schritt umbenennen. Bei einem
// Fehler wird die Temp-Datei gelöscht; die Originaldatei bleibt dann
// unverändert.
//
// @param fsys - entferntes Dateisystem
// @param p - Zielpfad (bei Symlinks bereits das aufgelöste Ziel)
// @param data - neuer Inhalt
// @param perm - Zugriffsrechte der Datei
// @return error - Fehler beim Schreiben/Umbenennen
// @date   2026-10-22 00:50
func writeFileAtomically(fsys remoteFS, p string, data []byte, perm os.FileMode) (err error) {
	tmp := tempCopyName(p)
	writer, err := fsys.CreateExclusive(tmp)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = fsys.Remove(tmp)
		}
	}()
	if chmodErr := fsys.Chmod(tmp, 0o600); chmodErr != nil && perm&0o077 == 0 {
		writer.Close()
		return errCannotProtect
	}
	if _, err = writer.Write(data); err != nil {
		writer.Close()
		return err
	}
	if err = writer.Close(); err != nil {
		return err
	}
	_ = fsys.Chmod(tmp, perm)
	return fsys.RenameOverwrite(tmp, p)
}
