// Paket main - Datei-Manager: Massenaufrufe per Exec bündeln (Build 92)
//
// Viele SFTP-Rundreisen (eine pro Eintrag) lassen sich auf Servern mit GNU
// coreutils durch EINEN Befehl im Exec-Kanal derselben SSH-Verbindung
// ersetzen (Nutzerentscheidung 2026-11-16, Vorbild: find-Schnellweg in
// filemanager_fastscan.go):
//   - F8 Löschen: xargs -0 rm -rf --one-file-system -- (filemanager_delete.go,
//     filemanager_delete_bulk.go)
//   - F5/F6 mit Server als Ziel: neue Verzeichnisse eines neuen Teilbaums mit
//     xargs -0 mkdir -m 0700 -- (filemanager_dirbatch.go)
//
// Regeln (gelten für jeden Befehl dieser Datei):
//   - Nur Server (sftpFS), nie der Lokale PC. Nur Linux, und je Befehl nur
//     bekannte Programme: rm nur aus GNU coreutils, mkdir aus GNU coreutils
//     oder uutils coreutils (Rust; Ubuntu 26.04 liefert rm aus GNU, mkdir
//     aus uutils). Einmal pro Verbindung geprüft (bulkProbeCommand) und je
//     Befehl gemerkt; Begründung siehe parseBulkProbe. Für rm zusätzlich
//     die KILL-Prüfung (probeBulkKill, siehe unten).
//     BusyBox, Windows-OpenSSH (auch Cygwin/MSYS), ForceCommand
//     internal-sftp, kein Exec, Zeitlimit oder Fehler bedeuten: heutiger
//     SFTP-Weg, ohne Meldung an den Nutzer, nur eine Zeile im Log.
//   - Ist für die Verbindung der find-Schnellweg abgeschaltet
//     (fastScanDisabled: Exec hing dort schon), wird gar nicht erst geprüft.
//   - Sieht der Befehl nachweislich einen anderen Baum als SFTP (Prüfdatei
//     beim Löschen, Lstat nach mkdir), sperrt disableBulk den Befehl für
//     die Verbindung (bulkDisabler).
//   - Befehlstexte fest (bulkCommand ist eine Aufzählung, kein Text), keine
//     Nutzerdaten im Befehl. Pfade NUL-getrennt über stdin an xargs -0,
//     immer "--" vor den Pfaden. Jeder Pfad wird vorher geprüft
//     (validBulkPath, bulkChildPath): absolut, bereinigt, ohne NUL und
//     Zeilenumbruch, nicht "/", exakt Verzeichnis + "/" + geprüfter Name.
//   - Festes Arbeitsverzeichnis (Audit Build 92, Fund HOCH): Der Befehl
//     bekommt KEINE absoluten Pfade mehr. Absolute Pfade löst der Kernel
//     erst auf, wenn rm beim jeweiligen Argument ankommt, und folgt dabei
//     Symlinks in jeder Vorfahren-Komponente; rm prüft per openat nur
//     unterhalb des Arguments. Argument k wird erst nach dem Löschen der
//     Argumente 1 bis k-1 aufgelöst - bei einem großen ersten Eintrag
//     Minuten später. Wer im Elternverzeichnis schreiben darf, konnte das
//     Fensterverzeichnis in dieser Zeit gegen einen Symlink tauschen (z. B.
//     /home/alice/junk -> /etc), und rm löschte dort (/etc/ssl). Jetzt
//     wechselt der Befehl per "cd -P" in das kanonische Verzeichnis, belegt
//     mit "pwd -P" (keine Symlink-Komponente) und - beim Löschen - mit der
//     SFTP-Prüfdatei (derselbe Baum wie SFTP), wo er steht, und übergibt
//     nur relative Namen "./name" (bulkJobInput). Das Arbeitsverzeichnis
//     hält der Kernel fest; ein späterer Austausch lenkt nichts mehr um.
//     Exit 90 bis 93 (bulkGuardError) heißen: Kopfprüfung gescheitert,
//     NICHTS ausgeführt; 92 und 93 sperren den Befehl für die Verbindung.
//   - stderr und Exit-Code sind nicht vertrauenswürdig: nur bereinigt und
//     gekürzt ins Log (bulkLogText), nie in die Oberfläche. Exit ungleich 0
//     oder Ausgabe auf stderr heißt "nicht alles erledigt" - der Aufrufer
//     prüft dann per SFTP, was fehlt, und erledigt es auf dem heutigen Weg.
//   - Esc: Die OBERFLÄCHE kehrt sofort zurück, unabhängig vom Server - der
//     Befehl läuft in einer eigenen Goroutine (execFixed). Beim Abbruch geht
//     im Hintergrund Signal KILL an den Befehl (OpenSSH stellt es per killpg
//     an die ganze Prozessgruppe zu, also auch an rm/mkdir unter xargs) und
//     der Kanal wird geschlossen. Fix 2026-12-08 (Review Build 94): sshd
//     beantwortet "exec" schon nach fork(), das Kind ruft setsid() erst
//     danach; ein Esc direkt nach dem Start verlor sein einziges KILL, das
//     Schließen beendet einen Befehl ohne PTY nicht, und rm -rf löschte
//     alles, während die Oberfläche "abgebrochen" zeigte. Seitdem sendet
//     repeatSignal KILL erneut (Pausen ab bulkKillResendFirst, verdoppelt),
//     bis der Befehl endet oder bulkKillRetryWait(bulkKillProbeWait)
//     vorbei ist; erst dann wird geschlossen. Mit OpenSSH ist das genau:
//     Das Signal geht mit want-reply hinaus, sshd antwortet FAILURE, wenn
//     killpg scheitert (noch kein setsid, schon beendet). Hängt schon das
//     Öffnen des Kanals, wird nicht gewartet; die Goroutine endet
//     spätestens mit der Verbindung.
//     Ob der BEFEHL auf dem Server endet, hängt am Server: Bei ForceCommand
//     bzw. "command=" in authorized_keys lehnt sshd Signale ab ("refusing
//     to send signal ... to forced-command session"), OpenSSH vor 7.9 kennt
//     sie gar nicht. rm schreibt nichts, bemerkt das Schließen des Kanals
//     also nie und löschte nach Esc weiter. Deshalb gibt die einmalige
//     Prüfung rm erst frei, wenn ein harmloser Befehl (bulkKillProbeCommand)
//     auf genau diesem Weg nachweislich mit Signal KILL endet
//     (probeBulkKill). mkdir braucht das nicht: ein weiterlaufendes mkdir
//     legt nur leere Verzeichnisse mit 0700 an. Ein vorübergehender
//     Fehlschlag (kein Kanal, Start gescheitert, kein Ende in der Frist)
//     bekommt seit 2026-12-08 EINEN zweiten Versuch mit doppelter Frist,
//     beide innerhalb derselben Gesamtfrist; geloggt wird nur das Ende.
//     Restrisiko: Ein Wrapper (ForceCommand-Skript o. ä.), der Signale
//     schluckt, den Prüfbefehl aber selbst mit KILL beendet, besteht die
//     Prüfung; rm liefe dann nach Esc weiter.
//   - Kein Gesamtzeitlimit für rm/mkdir (große Bäume brauchen legitim
//     lange). Eine tote Verbindung erkennt watchConnection; dann endet der
//     Befehl mit Fehler, und der SFTP-Weg meldet den Verbindungsverlust.
//
// Bewusst NICHT gebündelt: chmod. Die Rechte setzt setAttributes je Datei
// gleichzeitig mit Chtimes in den 32 Arbeitern (die Rundreise ist dort
// verdeckt), und Chtimes bliebe ohnehin je Eintrag (Nutzervorgabe). Ein
// chmod am Ende auf den fertigen Namen folgte außerdem einem in der
// Zwischenzeit untergeschobenen Symlink (GNU chmod folgt Symlinks auf der
// Befehlszeile) - heute wirkt chmod auf die exklusive Temp-Datei.
//
// @author Kurt Ingwer
// @date   2026-12-08 23:48
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// bulkCommand ist einer der festen Massenbefehle (nie freier Text).
type bulkCommand int

const (
	// bulkRemoveTree - Einträge samt Inhalt löschen (F8)
	bulkRemoveTree bulkCommand = iota + 1
	// bulkMakeDirs - Verzeichnisse anlegen, Eltern vor Kindern, 0700, ohne -p
	bulkMakeDirs
)

// Feste Befehlstexte. "sh -c" macht sie unabhängig von der Login-Shell
// (fish, csh …), LC_ALL=C hält Meldungen und Zeichensatz fest.
const (
	// bulkProbeCommand - Prüfung: Linux, xargs vorhanden, Versionszeilen von
	// rm und mkdir. "uname" und "command -v" müssen gelingen; ein
	// "--version", das scheitert (BusyBox), lässt nur diesen Befehl aus
	// (Ausgabe dann auf stderr, das hier verworfen wird)
	bulkProbeCommand = `sh -c 'LC_ALL=C; export LC_ALL; uname -s && command -v xargs >/dev/null && { rm --version; mkdir --version; } 2>/dev/null; exit 0'`
	// bulkRemoveCommand - Ablauf (Audit Build 92, siehe "Festes
	// Arbeitsverzeichnis" im Dateikopf):
	//   1. erste Zeile von stdin = kanonisches Fensterverzeichnis d
	//      (fehlt: Exit 90)
	//   2. cd -P in d (scheitert: Exit 91); pwd -P muss genau d sein, sonst
	//      liegt in d ein Symlink bzw. d wurde ausgetauscht (Exit 92)
	//   3. zweite Zeile = Name der Prüfdatei, die SFTP eben in d angelegt
	//      hat: Sie muss im Arbeitsverzeichnis als reguläre Datei (kein
	//      Symlink) liegen, sonst sieht der Befehl einen anderen Baum als
	//      SFTP (Exit 93). Erst danach wird irgendetwas gelöscht
	//   4. xargs -0 rm mit RELATIVEN Namen "./name" (Rest von stdin). Das
	//      Arbeitsverzeichnis ist ab cd fest (Kernel-Referenz auf das
	//      Verzeichnis), ein späteres Umbenennen oder Ersetzen eines
	//      Vorfahren durch einen Symlink lenkt rm nicht mehr um.
	// GNU rm prüft unterhalb jedes Arguments selbst (openat, folgt keinem
	// Symlink), --preserve-root ist Standard. --one-file-system lässt ein
	// eingehängtes Unterverzeichnis (anderes Dateisystem) samt Inhalt
	// stehen - danach löscht der heutige SFTP-Weg dessen Inhalt wie bis
	// Build 91. Kein "!" im Text (History-Ersetzung von csh/tcsh), keine
	// Nutzerdaten: d und die Namen kommen nur über stdin. Geprüft mit
	// dash, bash, bash --posix, zsh (sh-Modus) und BusyBox sh als innerer
	// Shell sowie bash, dash, zsh, fish, tcsh und csh als Login-Shell
	bulkRemoveCommand = `sh -c 'LC_ALL=C; export LC_ALL; IFS= read -r d || exit 90; cd -P -- "$d" || exit 91; [ "$(pwd -P)" = "$d" ] || exit 92; IFS= read -r p || exit 90; [ -f "./$p" ] || exit 93; [ -h "./$p" ] && exit 93; exec xargs -0 rm -rf --one-file-system --'`
	// bulkMkdirCommand - gleiches Muster: erste Zeile = neues Verzeichnis X
	// (kanonisch, eben von uns mit 0700 angelegt), cd -P hinein, pwd -P
	// muss X sein (Exit 90/91/92 wie oben), dann mkdir mit relativen Pfaden
	// "./a", "./a/b" (Rest von stdin). Ohne -p: ein fehlendes oder
	// vorhandenes Ziel lässt mkdir scheitern, es wird nie in Vorhandenes
	// geschrieben
	bulkMkdirCommand = `sh -c 'LC_ALL=C; export LC_ALL; IFS= read -r d || exit 90; cd -P -- "$d" || exit 91; [ "$(pwd -P)" = "$d" ] || exit 92; exec xargs -0 mkdir -m 0700 --'`
	// bulkKillProbeCommand - KILL-Prüfung: harmloser Befehl, der von selbst
	// erst nach bulkProbeTimeout endet; gleicher Startweg wie rm (sh -c,
	// exec), damit das Signal denselben Prozess erreicht wie später rm
	bulkKillProbeCommand = `sh -c 'exec sleep 30'`
)

// Grenzen der Massenbefehle (Variablen, damit Tests sie ändern können)
var (
	// bulkEnabled - Massenbefehle überhaupt versuchen
	bulkEnabled = true
	// bulkProbeTimeout - längste Dauer der GANZEN Prüfung einer Verbindung
	// (Versionen plus KILL-Prüfung, eine gemeinsame Frist; Server, der
	// "exec" nie beantwortet: danach SFTP für die Verbindung)
	bulkProbeTimeout = 5 * time.Second
	// bulkKillProbeWait - so lange darf der Prüfbefehl nach dem Signal KILL
	// höchstens noch laufen (innerhalb von bulkProbeTimeout). Der zweite
	// Versuch (bulkKillProbeAttempts) DARF doppelt so lange warten
	// (bulkKillRetryWait), bekommt aber nur den Rest der gemeinsamen Frist
	// des Aufrufers: Nach einer Zeitüberschreitung im ersten Versuch bleiben
	// von bulkProbeTimeout (5 s) abzüglich Versionsprüfung und erstem Versuch
	// (2 s) höchstens knapp 3 s statt 4 s; die Frist beendet ihn dann mit
	// "Zeitlimit der KILL-Prüfung" (Grund des ersten Versuchs steht mit im
	// Log). Volle 4 s hat er nur bei längerer Frist (Vorprüfung des
	// Direktwegs). Zugleich Grundlage der Frist, in der nach Esc KILL
	// wiederholt wird (execFixed, runDirectSession)
	bulkKillProbeWait = 2 * time.Second
	// bulkKillResendFirst - erste Pause, nach der die KILL-Prüfung das
	// Signal erneut sendet, wenn der Prüfbefehl noch läuft; danach jeweils
	// doppelt so lang (siehe probeBulkKillOnce). Gleiche Pausen beim
	// Wiederholen von TERM/KILL nach Esc (repeatSignal)
	bulkKillResendFirst = 100 * time.Millisecond
	// bulkMaxInputBytes - höchstens so viele Bytes Pfade je Befehl (sonst
	// SFTP-Weg für diesen Teil)
	bulkMaxInputBytes = 32 << 20
)

// bulkKillProbeAttempts - so viele Versuche hat die KILL-Prüfung höchstens
// (Fix 2026-12-08: unter Last endete der Prüfbefehl gelegentlich erst nach
// bulkKillProbeWait, der Direktweg fiel dann unnötig über lokal zurück)
const bulkKillProbeAttempts = 2

// Puffergrößen für die Ausgaben des Servers (nicht vertrauenswürdig)
const (
	bulkMaxProbeOutput = 16 << 10
	bulkMaxStderr      = 4096
	bulkMaxLogRunes    = 300
)

// errBulkPath - ein Pfad für einen Massenbefehl ist ungültig
var errBulkPath = errors.New("bulk command: invalid path")

// errBulkUnsupported - Befehl unbekannt oder keine SSH-Verbindung
var errBulkUnsupported = errors.New("bulk command: unsupported")

// Exit-Codes der Kopfprüfung von bulkRemoveCommand/bulkMkdirCommand (vor
// xargs; xargs selbst endet nur mit 0, 1 oder 123 bis 127)
const (
	// bulkExitInput - Kopfzeile(n) auf stdin fehlen
	bulkExitInput = 90
	// bulkExitChdir - cd -P in das Verzeichnis gescheitert
	bulkExitChdir = 91
	// bulkExitMoved - pwd -P weicht ab: Symlink im Pfad oder ausgetauscht
	bulkExitMoved = 92
	// bulkExitProbe - Prüfdatei nicht im Arbeitsverzeichnis: anderer Baum
	bulkExitProbe = 93
)

// bulkGuardError meldet, dass die Kopfprüfung eines Massenbefehls
// gescheitert ist (Exit 90 bis 93): rm bzw. mkdir lief NICHT. Der Exit-Code
// stammt vom Server und ist nicht vertrauenswürdig - er entscheidet nur
// zwischen "Rückfall" und "Rückfall plus Sperre", nie über einen Erfolg.
type bulkGuardError struct {
	// code - Exit-Code (bulkExitInput … bulkExitProbe)
	code int
}

// Error liefert einen festen Text mit dem Exit-Code (für das Log).
//
// @return string - Fehlertext
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func (e *bulkGuardError) Error() string {
	switch e.code {
	case bulkExitInput:
		return "bulk command: header missing on stdin (exit 90), nothing run"
	case bulkExitChdir:
		return "bulk command: cannot change into directory (exit 91), nothing run"
	case bulkExitMoved:
		return "bulk command: directory is not canonical or was replaced (exit 92), nothing run"
	case bulkExitProbe:
		return "bulk command: probe file not in working directory (exit 93), nothing run"
	}
	return "bulk command: guard failed (exit " + strconv.Itoa(e.code) + "), nothing run"
}

// bulkGuardCode liefert den Exit-Code, wenn err eine gescheiterte
// Kopfprüfung meldet (bulkGuardError).
//
// @param err - Ergebnis von runBulk
// @return int - Exit-Code (90 bis 93)
// @return bool - true = Kopfprüfung gescheitert, Befehl lief nicht
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func bulkGuardCode(err error) (int, bool) {
	var guard *bulkGuardError
	if errors.As(err, &guard) {
		return guard.code, true
	}
	return 0, false
}

// bulkGuardDisables meldet, ob eine gescheiterte Kopfprüfung den Befehl für
// die Verbindung sperrt: 92 (Verzeichnis nicht kanonisch bzw. ausgetauscht)
// und 93 (Prüfdatei fehlt: anderer Baum als SFTP). 90 und 91 heißen nur
// "diesmal nicht" (Rückfall).
//
// @param code - Exit-Code der Kopfprüfung
// @return bool - true = Befehl für die Verbindung sperren
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func bulkGuardDisables(code int) bool {
	return code == bulkExitMoved || code == bulkExitProbe
}

// bulkExecer ist ein Dateisystem, das Massenbefehle über einen Exec-Kanal
// ausführen kann (sftpFS). Der Lokale PC implementiert es nie.
type bulkExecer interface {
	// bulkAvailable meldet, ob die Verbindung den Massenbefehl cmd kann
	// (einmalige Prüfung, danach gemerkt). note ist nur beim ersten Aufruf
	// nach der Prüfung gefüllt (eine Zeile fürs Log); err nur bei Abbruch
	// über ctx (die Prüfung läuft dann im Hintergrund weiter).
	bulkAvailable(ctx context.Context, cmd bulkCommand) (ok bool, note string, err error)
	// runBulk führt einen festen Befehl für die geprüften Pfade aus. nil
	// nur bei Exit-Code 0 ohne stderr; ctx: sofort zurück, KILL an den
	// Befehl im Hintergrund. Aufbau der Pfade siehe bulkJobInput (rm: alle
	// direkt in einem Verzeichnis, Prüfdatei zuletzt; mkdir: alle unter dem
	// Elternverzeichnis des ersten). bulkGuardError: Kopfprüfung auf dem
	// Server gescheitert, der Befehl lief nicht.
	runBulk(ctx context.Context, cmd bulkCommand, paths []string) error
}

// bulkDisabler sperrt einen Massenbefehl für die Verbindung bis zu ihrem
// Ende (sftpFS). Optional: Wer es nicht anbietet, wird nur im laufenden
// Vorgang nicht mehr gefragt.
type bulkDisabler interface {
	// disableBulk sperrt den Befehl cmd (danach meldet bulkAvailable false)
	disableBulk(cmd bulkCommand)
}

// bulkTreeVerifier merkt je Verbindung, ob rm nachweislich denselben Baum
// sieht wie SFTP (Vorab-Lauf mit nur der Prüfdatei, verifyBulkTree in
// filemanager_delete_bulk.go). Optional: Wer es nicht anbietet, bekommt den
// Vorab-Lauf vor jedem rm.
type bulkTreeVerifier interface {
	// bulkSameTree meldet, ob der Vorab-Lauf schon bestanden ist
	bulkSameTree() bool
	// markBulkSameTree merkt den bestandenen Vorab-Lauf
	markBulkSameTree()
}

// disableBulkCommand sperrt cmd für die Verbindung, wenn das Dateisystem
// das anbietet (bulkDisabler).
//
// @param execer - Massenbefehle der Verbindung
// @param cmd - zu sperrender Befehl
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func disableBulkCommand(execer bulkExecer, cmd bulkCommand) {
	if d, ok := execer.(bulkDisabler); ok {
		d.disableBulk(cmd)
	}
}

// bulkProbe hält das Ergebnis der Prüfung auf GNU coreutils einer
// Verbindung (Feld von sftpFS).
type bulkProbe struct {
	// Startet die Prüfung genau einmal
	once sync.Once
	// Wird nach der Versionsprüfung geschlossen (rm, mkdir und reason sind
	// dann fest; mkdir braucht nicht auf die KILL-Prüfung zu warten)
	versionDone chan struct{}
	// Wird nach der ganzen Prüfung geschlossen (auch rmKill und killReason
	// sind dann fest)
	done chan struct{}
	// rm bzw. mkdir aus GNU coreutils auf Linux (Massenbefehl nutzbar)?
	rm, mkdir bool
	// KILL-Prüfung bestanden (nur sinnvoll, wenn rm)?
	rmKill bool
	// Ergebnis bzw. Grund für den SFTP-Weg (fürs Log, bereinigt)
	reason string
	// Ergebnis der KILL-Prüfung (fürs Log, fester Text bzw. bereinigt)
	killReason string
	// Ergebnis schon ins Log gemeldet (Versionen, KILL-Prüfung, Abschaltung
	// wegen fastScanDisabled)?
	reported, reportedKill, reportedNoScan atomic.Bool
	// Befehl für die Verbindung gesperrt (disableBulk: Exec sieht einen
	// anderen Baum als SFTP)
	rmOff, mkdirOff atomic.Bool
	// rm sieht nachweislich denselben Baum wie SFTP (Vorab-Lauf bestanden,
	// bulkTreeVerifier)
	rmSameTree atomic.Bool
}

// bulkCommandText liefert den festen Text eines Massenbefehls.
//
// @param cmd - Befehl
// @return string - Text für den Exec-Kanal
// @return bool - false = unbekannter Befehl
// @date   2026-11-16 22:48
func bulkCommandText(cmd bulkCommand) (string, bool) {
	switch cmd {
	case bulkRemoveTree:
		return bulkRemoveCommand, true
	case bulkMakeDirs:
		return bulkMkdirCommand, true
	}
	return "", false
}

// bulkAvailable prüft einmal pro Verbindung, ob der Server Linux ist und
// welche Programme aus GNU coreutils stammen (bulkProbeCommand), und für rm
// zusätzlich, ob Signal KILL einen Befehl wirklich beendet (probeBulkKill).
// Die Prüfung läuft in einer eigenen Goroutine mit eigenem Zeitlimit; ein
// Abbruch über ctx (Esc) wartet nicht auf sie, sie läuft im Hintergrund zu
// Ende und wird gemerkt. mkdir wartet nur auf die Versionsprüfung.
// Ist der find-Schnellweg der Verbindung abgeschaltet (Exec hing dort),
// wird gar nicht geprüft.
//
// @param ctx - Abbruch des Aufrufers
// @param cmd - gewünschter Massenbefehl
// @return bool - true = dieser Massenbefehl ist nutzbar
// @return string - Zeile fürs Log (nur einmal je Verbindung, sonst leer)
// @return error - nur context.Cause(ctx) nach Abbruch
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (s *sftpFS) bulkAvailable(ctx context.Context, cmd bulkCommand) (bool, string, error) {
	if !bulkEnabled {
		return false, "", nil
	}
	if s.sshClient == nil {
		return false, "", nil
	}
	if s.fastScanDisabled() {
		// Exec hing auf dieser Verbindung schon beim find-Schnellweg: keine
		// Prüfung, die womöglich wieder bulkProbeTimeout lang hängt
		note := ""
		if s.bulk.reportedNoScan.CompareAndSwap(false, true) {
			note = "Massenbefehle per Exec aus (SFTP-Weg): find-Schnellweg für die Verbindung abgeschaltet"
		}
		return false, note, nil
	}
	if s.bulkDisabled(cmd) {
		return false, "", nil
	}
	s.bulk.once.Do(func() {
		s.bulk.versionDone = make(chan struct{})
		s.bulk.done = make(chan struct{})
		go s.probeBulk()
	})
	wait := s.bulk.done
	if cmd == bulkMakeDirs {
		wait = s.bulk.versionDone
	}
	select {
	case <-wait:
	case <-ctx.Done():
		return false, "", context.Cause(ctx)
	}
	note := ""
	if s.bulk.reported.CompareAndSwap(false, true) {
		note = s.bulk.reason
	}
	switch cmd {
	case bulkRemoveTree:
		if s.bulk.rm && s.bulk.reportedKill.CompareAndSwap(false, true) {
			note = joinBulkNotes(note, s.bulk.killReason)
		}
		return s.bulk.rm && s.bulk.rmKill && !s.bulk.rmOff.Load(), note, nil
	case bulkMakeDirs:
		return s.bulk.mkdir && !s.bulk.mkdirOff.Load(), note, nil
	}
	return false, note, nil
}

// disableBulk sperrt einen Massenbefehl für diese Verbindung (bulkDisabler).
//
// @param cmd - Befehl
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (s *sftpFS) disableBulk(cmd bulkCommand) {
	switch cmd {
	case bulkRemoveTree:
		s.bulk.rmOff.Store(true)
	case bulkMakeDirs:
		s.bulk.mkdirOff.Store(true)
	}
}

// bulkSameTree meldet, ob rm auf dieser Verbindung nachweislich denselben
// Baum sieht wie SFTP (bulkTreeVerifier).
//
// @return bool - true = Vorab-Lauf bestanden
// @author Kurt Ingwer
// @date   2026-11-17 10:40
func (s *sftpFS) bulkSameTree() bool { return s.bulk.rmSameTree.Load() }

// markBulkSameTree merkt den bestandenen Vorab-Lauf (bulkTreeVerifier).
//
// @author Kurt Ingwer
// @date   2026-11-17 10:40
func (s *sftpFS) markBulkSameTree() { s.bulk.rmSameTree.Store(true) }

// bulkDisabled meldet, ob cmd für diese Verbindung gesperrt ist.
//
// @param cmd - Befehl
// @return bool - true = gesperrt
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (s *sftpFS) bulkDisabled(cmd bulkCommand) bool {
	switch cmd {
	case bulkRemoveTree:
		return s.bulk.rmOff.Load()
	case bulkMakeDirs:
		return s.bulk.mkdirOff.Load()
	}
	return false
}

// joinBulkNotes verbindet zwei Logzeilen (leere fallen weg).
//
// @param a - erste Zeile
// @param b - zweite Zeile
// @return string - verbunden mit "; "
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func joinBulkNotes(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

// probeBulk führt die Prüfung aus: erst die Versionen (danach wird
// bulk.versionDone geschlossen), dann - nur wenn rm in Frage kommt - die
// KILL-Prüfung; zum Schluss wird bulk.done geschlossen. Beide Schritte
// teilen sich EINE Frist (bulkProbeTimeout), die Prüfung dauert also nie
// länger.
//
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (s *sftpFS) probeBulk() {
	defer close(s.bulk.done)
	ctx, cancel := context.WithTimeout(context.Background(), bulkProbeTimeout)
	defer cancel()
	s.probeBulkVersions(ctx)
	rm := s.bulk.rm
	// Ab hier schreibt die Prüfung nur noch rmKill und killReason (gelesen
	// erst nach bulk.done)
	close(s.bulk.versionDone)
	if !rm {
		return
	}
	s.bulk.rmKill, s.bulk.killReason = s.probeBulkKill(ctx)
}

// probeBulkVersions prüft Linux und die Versionszeilen von rm und mkdir
// (bulkProbeCommand) und setzt bulk.rm, bulk.mkdir und bulk.reason.
//
// @param ctx - Frist der Prüfung
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func (s *sftpFS) probeBulkVersions(ctx context.Context) {
	out := &cappedBuffer{limit: bulkMaxProbeOutput}
	if err := s.execFixed(ctx, bulkProbeCommand, nil, out); err != nil {
		s.bulk.reason = "Massenbefehle per Exec aus (SFTP-Weg): " + bulkLogText(err.Error())
		return
	}
	if out.Len() > bulkMaxProbeOutput {
		s.bulk.reason = "Massenbefehle per Exec aus (SFTP-Weg): Prüfausgabe zu groß"
		return
	}
	rm, mkdir, why := parseBulkProbe(out.String())
	s.bulk.rm, s.bulk.mkdir = rm, mkdir
	switch {
	case why != "":
		s.bulk.reason = "Massenbefehle per Exec aus (SFTP-Weg): " + why
	case rm && mkdir:
		s.bulk.reason = "Massenbefehle per Exec an: rm (GNU coreutils), mkdir (GNU oder uutils coreutils)"
	case rm:
		s.bulk.reason = "Massenbefehle per Exec an: rm (GNU coreutils); mkdir über SFTP (weder GNU noch uutils coreutils)"
	case mkdir:
		s.bulk.reason = "Massenbefehle per Exec an: mkdir (GNU oder uutils coreutils); Löschen über SFTP (rm nicht GNU coreutils)"
	default:
		s.bulk.reason = "Massenbefehle per Exec aus (SFTP-Weg): weder GNU noch uutils coreutils"
	}
}

// probeBulkKill prüft, ob Signal KILL einen Befehl auf diesem Weg wirklich
// beendet (siehe Dateikopf): bulkKillProbeCommand starten, KILL senden,
// höchstens bulkKillProbeWait auf das Ende warten. Bestanden nur, wenn die
// Sitzung mit Exit-Signal "KILL" endet. Fehler beim Öffnen, Start oder
// Senden, kein Ende in der Frist, normales Ende (Signal abgelehnt, z. B.
// ForceCommand) oder ein anderes Ende heißen: rm bleibt gesperrt.
//
// Fix 2026-12-08: Unter Last (E2E, Load 10: 4 von ~60 Vorprüfungen)
// und direkt nach dem Start von sshd scheiterte die Prüfung gelegentlich.
// Ursache (sshd-Log „session_signal_req: killpg(PID, 9): No such
// process“): sshd beantwortet "exec" schon nach fork(), das Kind ruft
// setsid() erst danach auf. Kommt das Signal vorher an, findet killpg die
// Prozessgruppe noch nicht, das Signal ist verloren, und der Prüfbefehl
// schläft weiter. Abhilfe in zwei Stufen:
//   - Innerhalb eines Versuchs wird KILL erneut gesendet, solange der
//     Befehl läuft (probeBulkKillOnce, Pausen ab bulkKillResendFirst,
//     jeweils verdoppelt).
//   - Vorübergehende Fehlschläge (kein Kanal, Start gescheitert, kein
//     Ende in der Frist) bekommen EINEN zweiten Versuch, der bis zu
//     doppelt so lange warten darf (bulkKillRetryWait).
//
// Eine echte Antwort des Servers (normales Ende, anderes Signal,
// Exit-Code, erstes Signal nicht sendbar) ist eindeutig und wird nicht
// wiederholt. Beide Versuche teilen sich die Frist ctx, die Gesamtdauer
// bleibt also begrenzt (bulkProbeTimeout bzw. die Vorprüfung des
// Direktwegs). Folge (Review 2026-12-08): Nach einer Zeitüberschreitung
// im ersten Versuch bekommt der zweite nur den REST der Frist, unter
// bulkProbeTimeout also weniger als seine doppelte Wartezeit, und endet
// dann mit "Zeitlimit der KILL-Prüfung".
//
// Ins Log kommt weiterhin genau EINE Zeile mit dem Endergebnis (Aufrufer).
// Lief ein zweiter Versuch, nennt sie das (bulkKillAttemptNote): beim
// Scheitern mit dem Grund des ersten Versuchs, wenn er sich vom letzten
// unterscheidet (sonst fehlte z. B. "ohne Wirkung" hinter einem
// "Zeitlimit"), beim Bestehen nur "im zweiten Versuch".
//
// Sicherheit: Bestanden ist weiterhin NUR ein Ende mit Exit-Signal KILL;
// ein zweiter Versuch kann nichts freigeben, was der Server nicht zeigt.
//
// @param ctx - Frist der ganzen Prüfung (beide Versuche)
// @return bool - true = KILL wirkt
// @return string - Zeile fürs Log (fester Text, Serverteile bereinigt)
// @author Kurt Ingwer
// @date   2026-12-08 23:48
func (s *sftpFS) probeBulkKill(ctx context.Context) (bool, string) {
	const off = "Löschen per rm aus (SFTP-Weg): "
	if ctx.Err() != nil {
		return false, off + "Zeitlimit der Prüfung vor der KILL-Prüfung erreicht"
	}
	// Wartezeit hier lesen (nicht in den Hilfs-Goroutinen): Tests ändern die
	// Variable, und -race verlangt ein geordnetes Lesen
	wait, resend := bulkKillProbeWait, bulkKillResendFirst
	var ok bool
	var why, firstWhy string
	tries := 0
	for attempt := 1; attempt <= bulkKillProbeAttempts; attempt++ {
		var retry bool
		ok, why, retry = s.probeBulkKillOnce(ctx, wait, resend)
		tries = attempt
		if attempt == 1 {
			firstWhy = why
		}
		if ok || !retry || ctx.Err() != nil {
			break
		}
		wait = bulkKillRetryWait(wait)
	}
	why = bulkKillAttemptNote(ok, why, firstWhy, tries)
	if !ok {
		why = off + why
	}
	return ok, why
}

// bulkKillAttemptNote ergänzt die Logzeile der KILL-Prüfung um den
// zweiten Versuch (Review 2026-12-08, Fund 4): Bestanden im zweiten
// Versuch → "(im zweiten Versuch)" ohne den Grund des ersten (die Zeile
// soll beim Bestehen keine Warnung enthalten); gescheitert → der Grund des
// ersten Versuchs dahinter, wenn er sich vom letzten unterscheidet. Nur
// ein Versuch → unverändert. Beide Gründe sind feste Texte bzw. schon mit
// bulkLogText bereinigt.
//
// @param ok - Ergebnis des letzten Versuchs
// @param last - Grund des letzten Versuchs
// @param first - Grund des ersten Versuchs
// @param tries - Zahl der gelaufenen Versuche
// @return string - Grund fürs Log (ohne Vorsatz „Löschen per rm aus“)
// @author Kurt Ingwer
// @date   2026-12-08 23:48
func bulkKillAttemptNote(ok bool, last, first string, tries int) string {
	switch {
	case tries < 2:
		return last
	case ok:
		return last + " (im zweiten Versuch)"
	case first != "" && first != last:
		return last + "; erster Versuch: " + first
	}
	return last + " (auch im zweiten Versuch)"
}

// bulkKillRetryWait liefert die Wartezeit des zweiten Versuchs der
// KILL-Prüfung: doppelt so lang wie die des ersten (begrenzt durch die
// Frist des Aufrufers).
//
// @param wait - Wartezeit des vorigen Versuchs
// @return time.Duration - Wartezeit des nächsten Versuchs
// @author Kurt Ingwer
// @date   2026-12-08 22:20
func bulkKillRetryWait(wait time.Duration) time.Duration {
	return 2 * wait
}

// probeBulkKillOnce ist EIN Versuch der KILL-Prüfung (siehe probeBulkKill):
// Prüfbefehl starten, KILL senden, höchstens wait auf das Ende warten.
// Läuft der Befehl nach resend noch, geht KILL erneut hinaus (Pause dann
// jeweils verdoppelt: 0,1 / 0,3 / 0,7 / 1,5 s bei den Standardwerten) -
// ein vor setsid() angekommenes Signal ist bei sshd verloren (siehe
// probeBulkKill). Ein Server, der Signale ablehnt, bekommt so nur wenige
// Anfragen. Scheitert ein erneutes Senden (Kanal schon zu), entscheidet
// das Ende der Sitzung. Die Sitzung läuft in einer eigenen Goroutine;
// endet die Frist ctx vorher, kehrt der Versuch sofort zurück und
// schließt die Sitzung im Hintergrund (Schließen kann auf einer toten
// Leitung hängen).
//
// @param ctx - Frist der ganzen Prüfung
// @param wait - so lange darf der Prüfbefehl nach KILL noch laufen
// @param resend - erste Pause bis zum erneuten Senden von KILL
// @return bool - true = mit Exit-Signal KILL beendet
// @return string - Grund fürs Log (ohne Vorsatz „Löschen per rm aus“)
// @return bool - true = vorübergehender Fehlschlag, neuer Versuch sinnvoll
// @author Kurt Ingwer
// @date   2026-12-08 22:20
func (s *sftpFS) probeBulkKillOnce(ctx context.Context, wait, resend time.Duration) (bool, string, bool) {
	type outcome struct {
		ok    bool
		why   string
		retry bool
	}
	var (
		mu      sync.Mutex
		current *ssh.Session
		aborted bool
	)
	const deadline = "Zeitlimit der KILL-Prüfung"
	res := make(chan outcome, 1)
	go func() {
		session, err := s.sshClient.NewSession()
		if err != nil {
			res <- outcome{false, "KILL-Prüfung: kein Exec-Kanal: " + bulkLogText(err.Error()), true}
			return
		}
		mu.Lock()
		if aborted {
			mu.Unlock()
			session.Close()
			res <- outcome{false, deadline, false}
			return
		}
		current = session
		mu.Unlock()
		defer session.Close()
		// stdin leer (sofort EOF), Ausgaben verworfen
		session.Stdin = bytes.NewReader(nil)
		if err := session.Start(bulkKillProbeCommand); err != nil {
			res <- outcome{false, "KILL-Prüfung: Start gescheitert: " + bulkLogText(err.Error()), true}
			return
		}
		if err := session.Signal(ssh.SIGKILL); err != nil {
			// Eindeutige Antwort (Befehl schon beendet bzw. Signal
			// abgelehnt): kein zweiter Versuch
			res <- outcome{false, "KILL-Prüfung: Signal nicht gesendet: " + bulkLogText(err.Error()), false}
			return
		}
		ended := make(chan error, 1)
		go func() { ended <- session.Wait() }()
		timer := time.NewTimer(wait)
		defer timer.Stop()
		again := time.NewTimer(resend)
		defer again.Stop()
		for {
			select {
			case err := <-ended:
				ok, why := bulkKillVerdict(err)
				res <- outcome{ok, why, false}
				return
			case <-again.C:
				// Befehl läuft noch: KILL erneut senden (erstes Signal
				// womöglich vor setsid() verloren). Ein Fehler heißt
				// „Kanal zu“ - dann kommt das Ende über ended
				_ = session.Signal(ssh.SIGKILL)
				resend *= 2
				again.Reset(resend)
			case <-timer.C:
				// Kein Ende in der Wartezeit: Signal ohne Wirkung ODER nur ein
				// langsamer Server - der zweite Versuch unterscheidet das
				res <- outcome{false, "Signal KILL ohne Wirkung (Prüfbefehl läuft weiter; ForceCommand oder OpenSSH vor 7.9?)", true}
				return
			case <-ctx.Done():
				res <- outcome{false, deadline, false}
				return
			}
		}
	}()
	select {
	case o := <-res:
		return o.ok, o.why, o.retry
	case <-ctx.Done():
	}
	mu.Lock()
	aborted = true
	session := current
	mu.Unlock()
	if session != nil {
		// Schließen kann auf einer toten Leitung hängen: im Hintergrund
		go func() { _ = session.Close() }()
	}
	return false, deadline, false
}

// bulkKillVerdict bewertet das Ende des Prüfbefehls nach Signal KILL.
//
// @param err - Ergebnis von session.Wait
// @return bool - true = mit Exit-Signal KILL beendet
// @return string - Zeile fürs Log (fester Text, Serverteile bereinigt)
// @author Kurt Ingwer
// @date   2026-11-17 10:06
func bulkKillVerdict(err error) (bool, string) {
	var exitErr *ssh.ExitError
	switch {
	case err == nil:
		return false, "Prüfbefehl endete normal trotz KILL (Signal abgelehnt, z. B. ForceCommand)"
	case errors.As(err, &exitErr) && exitErr.Signal() == "KILL":
		return true, "KILL-Prüfung bestanden"
	case errors.As(err, &exitErr) && exitErr.Signal() != "":
		return false, "Prüfbefehl endete mit Signal " + bulkLogText(exitErr.Signal()) + " statt KILL"
	case errors.As(err, &exitErr):
		return false, "Prüfbefehl endete mit Exit-Code " + strconv.Itoa(exitErr.ExitStatus()) + " statt Signal KILL"
	}
	return false, "Prüfbefehl endete ohne Exit-Signal: " + bulkLogText(err.Error())
}

// parseBulkProbe wertet die Ausgabe der Prüfung aus: erste Zeile genau
// "Linux" (kein Cygwin/MSYS/BSD), danach je Programm die Versionszeile
// (BusyBox meldet "--version" als Fehler und liefert keine Zeile):
//   - rm: NUR "rm (GNU coreutils) ". GNU rm steigt per openat/fts mit
//     O_NOFOLLOW ab und folgt keinem untergeschobenen Symlink - darauf
//     beruht der Verzicht auf die eigene Kettenprüfung (Nutzerentscheidung).
//     Für uutils rm ist das nicht belegt, deshalb dort der SFTP-Weg.
//   - mkdir: "mkdir (GNU coreutils) " oder "mkdir (uutils coreutils) "
//     (Lead-Entscheidung 2026-11-16). Unbedenklich, weil mkdir hier nichts
//     prüfen muss: Das Elternverzeichnis jedes Eintrags haben wir in diesem
//     Lauf selbst angelegt, es hat 0700; mkdir läuft ohne -p, scheitert also
//     an einem vorhandenen Ziel oder fehlenden Elternverzeichnis; jeder
//     Fehler (Exit-Code oder stderr) führt zum SFTP-Rückfall; und finishDirs
//     setzt die Rechte am Ende ohnehin per SFTP. Geprüft unter Ubuntu 26.04
//     (uutils 0.10.0): -m 0700 gilt bei jeder umask, vorhandenes Ziel und
//     fehlendes Elternverzeichnis enden mit Exit 123 und stderr.
//
// @param out - Ausgabe des Servers (nicht vertrauenswürdig)
// @return bool - rm aus GNU coreutils
// @return bool - mkdir aus GNU oder uutils coreutils
// @return string - Grund, wenn gar nichts geht (fester Text, nie Serverausgabe)
// @date   2026-11-16 23:01
func parseBulkProbe(out string) (bool, bool, string) {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	if len(lines) == 0 || lines[0] != "Linux" {
		return false, false, "kein Linux"
	}
	rm, mkdir := false, false
	for _, line := range lines[1:] {
		switch {
		case strings.HasPrefix(line, "rm (GNU coreutils) "):
			rm = true
		case strings.HasPrefix(line, "mkdir (GNU coreutils) "),
			strings.HasPrefix(line, "mkdir (uutils coreutils) "):
			mkdir = true
		}
	}
	return rm, mkdir, ""
}

// runBulk führt einen festen Massenbefehl aus (siehe bulkExecer). Die Pfade
// werden hier selbst noch einmal geprüft, nicht nur beim Aufrufer, und für
// den Befehl in Arbeitsverzeichnis + relative Namen zerlegt (bulkJobInput).
// Scheitert die Kopfprüfung auf dem Server (Exit 90 bis 93), kommt ein
// bulkGuardError zurück: Der Befehl lief nicht.
//
// @param ctx - Abbruch (Esc)
// @param cmd - Befehl
// @param paths - absolute, geprüfte Pfade (Aufbau siehe bulkJobInput)
// @return error - nil = Exit-Code 0 und kein stderr; bulkGuardError =
// Kopfprüfung gescheitert
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func (s *sftpFS) runBulk(ctx context.Context, cmd bulkCommand, paths []string) error {
	text, ok := bulkCommandText(cmd)
	if !ok || s.sshClient == nil {
		return errBulkUnsupported
	}
	input, err := bulkJobInput(cmd, paths)
	if err != nil {
		return err
	}
	err = s.execFixed(ctx, text, input, nil)
	var exitErr *ssh.ExitError
	if err != nil && ctx.Err() == nil && errors.As(err, &exitErr) && exitErr.Signal() == "" {
		if code := exitErr.ExitStatus(); code >= bulkExitInput && code <= bulkExitProbe {
			return fmt.Errorf("%w (%s)", &bulkGuardError{code: code}, err.Error())
		}
	}
	return err
}

// bulkJobInput baut stdin für einen Massenbefehl mit festem
// Arbeitsverzeichnis (siehe Dateikopf und bulkRemoveCommand/
// bulkMkdirCommand) aus absoluten Pfaden.
//
// rm (bulkRemoveTree): Alle Pfade liegen DIREKT in einem Verzeichnis d
// (kanonisches Fensterverzeichnis, "/" erlaubt); der LETZTE Pfad ist die
// Prüfdatei (Name wie tempProbeName). Eingabe:
//
//	d "\n" Prüfdatei-Name "\n" "./name1" NUL … "./Prüfdatei-Name" NUL
//
// mkdir (bulkMakeDirs): d ist das Elternverzeichnis des ERSTEN Pfads (das
// neue Verzeichnis X; der erste Eintrag des Bündels ist bei Tiefensuche
// immer ein direktes Kind von X); alle Pfade liegen echt unter d. Eingabe:
//
//	d "\n" "./a" NUL "./a/b" NUL …
//
// Prüfungen (fail-closed, jede Abweichung = errBulkPath, kein Befehl):
// zuerst wie bisher jeder absolute Pfad und die Größe (bulkInput), dann d
// (validBulkBase), jeder relative Eintrag (validBulkRel: "./", keine "."-
// oder ".."-Komponente, sichere Namen, kein Zeilenumbruch/NUL; beim rm nur
// einstufig), der Name der Prüfdatei (isBulkProbeName) und die Größe der
// fertigen Eingabe.
//
// @param cmd - Befehl
// @param paths - absolute Pfade (mindestens einer)
// @return []byte - Eingabe für stdin
// @return error - errBulkPath (ungültig, zu groß) bzw. errBulkUnsupported
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func bulkJobInput(cmd bulkCommand, paths []string) ([]byte, error) {
	// Stufe 1: dieselbe Prüfung der absoluten Pfade wie bis Build 91
	if _, err := bulkInput(paths); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	switch cmd {
	case bulkRemoveTree:
		last := paths[len(paths)-1]
		base, probe := path.Dir(last), path.Base(last)
		if !validBulkBase(base) || !isBulkProbeName(probe) {
			return nil, errBulkPath
		}
		buf.WriteString(base + "\n" + probe + "\n")
		for _, p := range paths {
			// Exakt d + "/" + Name, Name einstufig und sicher
			name := path.Base(p)
			if want, ok := bulkChildPath(base, name); !ok || want != p || !validBulkRel("./"+name, false) {
				return nil, errBulkPath
			}
			buf.WriteString("./" + name)
			buf.WriteByte(0)
		}
	case bulkMakeDirs:
		base := path.Dir(paths[0])
		if !validBulkBase(base) {
			return nil, errBulkPath
		}
		prefix := base + "/"
		if base == "/" {
			prefix = "/"
		}
		buf.WriteString(base + "\n")
		for _, p := range paths {
			if !insideDir(base, p) || !strings.HasPrefix(p, prefix) {
				return nil, errBulkPath
			}
			rel := "./" + strings.TrimPrefix(p, prefix)
			if !validBulkRel(rel, true) {
				return nil, errBulkPath
			}
			buf.WriteString(rel)
			buf.WriteByte(0)
		}
	default:
		return nil, errBulkUnsupported
	}
	if buf.Len() > bulkMaxInputBytes {
		return nil, errBulkPath
	}
	return buf.Bytes(), nil
}

// validBulkBase prüft das Arbeitsverzeichnis eines Massenbefehls (erste
// Zeile von stdin): absolut, bereinigt (path.Clean, also kanonische
// Schreibweise ohne "." und ".."), ohne NUL, Zeilenumbruch und
// Wagenrücklauf. "/" ist erlaubt (Fenster in der Wurzel). Dass es auf dem
// Server kanonisch ist (keine Symlink-Komponente), prüft der Befehl selbst
// mit pwd -P.
//
// @param dir - Verzeichnis
// @return bool - true = zulässig
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func validBulkBase(dir string) bool {
	return dir != "" && path.IsAbs(dir) && path.Clean(dir) == dir && !strings.ContainsAny(dir, "\x00\n\r")
}

// validBulkRel prüft einen relativen Eintrag für xargs -0: beginnt mit
// "./" (nie wie eine Option, nie absolut), danach ein Name (nested: auch
// mehrere, durch "/" getrennt), jede Komponente ein sicherer Name
// (safeCopyName: kein ".", "..", "\", keine Steuerzeichen) ohne NUL und
// Zeilenumbruch; kein leerer Teil, kein "/" am Ende.
//
// @param rel - Eintrag, z. B. "./a" oder "./a/b"
// @param nested - mehrstufige Einträge erlaubt (mkdir unter X)?
// @return bool - true = zulässig
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func validBulkRel(rel string, nested bool) bool {
	rest, ok := strings.CutPrefix(rel, "./")
	if !ok || rest == "" || strings.ContainsAny(rest, "\x00\n\r") {
		return false
	}
	parts := strings.Split(rest, "/")
	if !nested && len(parts) != 1 {
		return false
	}
	for _, part := range parts {
		if !safeCopyName(part) {
			return false
		}
	}
	return path.Clean(rel) == rest
}

// isBulkProbeName meldet, ob name genau wie eine Prüfdatei von
// tempProbeName aussieht: ".ssh-easy-probe-" + 16 Kleinbuchstaben-Hex +
// ".tmp". Nur so ein Name darf in der zweiten Zeile des rm-Befehls stehen.
//
// @param name - Name
// @return bool - true = Prüfdateiname
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func isBulkProbeName(name string) bool {
	hexPart, ok := strings.CutPrefix(name, copyProbePrefix)
	if !ok {
		return false
	}
	hexPart, ok = strings.CutSuffix(hexPart, ".tmp")
	if !ok || len(hexPart) != 16 {
		return false
	}
	for _, c := range hexPart {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// execFixed führt einen festen Befehl in einem neuen Exec-Kanal aus und
// wartet auf sein Ende. Öffnen, Start und Warten laufen in einer eigenen
// Goroutine; endet ctx, kehrt execFixed sofort zurück (auch wenn schon das
// Öffnen des Kanals hängt), und im Hintergrund gehen Signal KILL und das
// Schließen des Kanals an den Server.
//
// Fix 2026-12-08 (Review Build 94, Fund 2): KILL ging früher genau einmal
// hinaus, direkt danach folgte das Schließen. Kam Esc kurz nach dem Start
// des rm-Bündels, traf das Signal den Befehl noch vor seinem setsid() und
// war verloren (siehe probeBulkKill); das Schließen beendet einen Befehl
// ohne PTY nicht, rm -rf löschte also alles Bestätigte, während die
// Oberfläche "abgebrochen" meldete. Jetzt wiederholt repeatSignal KILL
// (Pausen ab bulkKillResendFirst, verdoppelt), bis der Befehl endet oder
// bulkKillRetryWait(bulkKillProbeWait) vorbei ist, und schließt erst dann.
// Das deckt auch einen Abbruch zwischen der Prüfung von aborted und dem
// Start ab (das erste KILL kommt dann vor "exec" an). Die Oberfläche liest
// das Fenster nach Esc ohnehin neu ein und zeigt, was wirklich noch da ist.
//
// @param ctx - Abbruch bzw. Zeitlimit
// @param command - fester Befehlstext (nie Nutzerdaten)
// @param input - stdin (nil = leer)
// @param stdout - nimmt die Ausgabe auf (nil = verwerfen)
// @return error - Kanal-, Exit- oder stderr-Fehler, context.Cause(ctx)
// @author Kurt Ingwer
// @date   2026-12-08 23:48
func (s *sftpFS) execFixed(ctx context.Context, command string, input []byte, stdout *cappedBuffer) error {
	if s.sshClient == nil {
		return errBulkUnsupported
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	// Werte hier lesen, nicht in den Hintergrund-Goroutinen: Tests ändern
	// die Variablen, und -race verlangt ein geordnetes Lesen
	kill := signalRepeat{first: bulkKillResendFirst, limit: bulkKillRetryWait(bulkKillProbeWait), afterDelivery: true}
	var (
		mu      sync.Mutex
		current *ssh.Session
		aborted bool
	)
	done := make(chan error, 1)
	// ended wird geschlossen, sobald die Sitzung vorbei ist (auch ohne Start)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		session, err := s.sshClient.NewSession()
		if err != nil {
			done <- err
			return
		}
		stderr := &cappedBuffer{limit: bulkMaxStderr}
		session.Stderr = stderr
		if stdout != nil {
			session.Stdout = stdout
		}
		session.Stdin = bytes.NewReader(input)
		// Unmittelbar vor dem Start: Kam der Abbruch schon (während der
		// Kanal geöffnet wurde), gar nicht erst starten
		mu.Lock()
		if aborted {
			mu.Unlock()
			session.Close()
			done <- context.Canceled
			return
		}
		current = session
		mu.Unlock()
		defer session.Close()
		if err := session.Run(command); err != nil {
			if stderr.Len() > 0 {
				done <- fmt.Errorf("%w; stderr: %s", err, stderr.String())
				return
			}
			done <- err
			return
		}
		if stderr.Len() > 0 {
			done <- fmt.Errorf("stderr: %s", stderr.String())
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	mu.Lock()
	aborted = true
	session := current
	mu.Unlock()
	if session != nil {
		// Signale und Schließen können auf einer toten Leitung hängen: im
		// Hintergrund, Esc wartet nie darauf. KILL wiederholen, bis der
		// Befehl endet oder die Frist vorbei ist, dann schließen
		go func() {
			repeatSignal(session, ssh.SIGKILL, ended, kill)
			_ = session.Close()
		}()
	}
	return context.Cause(ctx)
}

// signalRequester ist der Teil einer SSH-Sitzung (*ssh.Session), den
// repeatSignal braucht (eigenes Interface, damit Tests einen Fake
// einsetzen können).
//
// @author Kurt Ingwer
// @date   2026-12-08 23:48
type signalRequester interface {
	SendRequest(name string, wantReply bool, payload []byte) (bool, error)
}

// signalRepeat beschreibt, wie repeatSignal ein Signal wiederholt.
//
// @author Kurt Ingwer
// @date   2026-12-08 23:48
type signalRepeat struct {
	// first - erste Pause bis zum erneuten Senden (danach verdoppelt)
	first time.Duration
	// limit - so lange höchstens senden und auf das Ende warten
	limit time.Duration
	// afterDelivery - auch nach bestätigter Zustellung weiter senden (für
	// KILL: harmlos und robust gegen Server, die "zugestellt" melden, ohne
	// zuzustellen). false für TERM: rsync soll seine Temp-Dateien in Ruhe
	// aufräumen, ein zweites TERM könnte das stören
	afterDelivery bool
}

// repeatSignal sendet ein Signal an eine laufende Sitzung und wiederholt
// es mit Pausen (rep.first, jeweils verdoppelt), bis ended geschlossen ist
// oder rep.limit abläuft (gemeinsame Stelle für den Abbruch in execFixed
// und runDirectSession; Review Build 94).
//
// Hintergrund: sshd beantwortet "exec" schon nach fork(), das Kind ruft
// setsid() erst danach. Ein Signal davor findet per killpg keine
// Prozessgruppe und ist verloren. Deshalb geht jedes Signal mit want-reply
// hinaus: OpenSSH antwortet SUCCESS nur, wenn killpg geklappt hat, sonst
// FAILURE (noch kein setsid, noch kein Start, schon beendet, Signal
// abgelehnt). Ablauf:
//   - Antwort SUCCESS: zugestellt; ohne afterDelivery wird nicht mehr
//     gesendet, nur noch auf das Ende gewartet.
//   - Antwort FAILURE oder Fehler: bei der nächsten Pause erneut fragen.
//   - Antwort steht noch aus (Server antwortet langsam oder nie): bei der
//     nächsten Pause das Signal OHNE want-reply senden. Eine zweite Anfrage
//     mit want-reply wartete in x/crypto/ssh hinter der offenen und ginge
//     gar nicht hinaus.
//
// Jede Anfrage mit want-reply läuft in einer eigenen kleinen Goroutine; sie
// endet mit der Antwort oder spätestens, wenn der Kanal zu ist. Der Aufrufer
// schließt den Kanal nach der Rückkehr. Server-Antworten entscheiden nur
// über das erneute Senden, nie über Freigaben.
//
// @param target - Sitzung (*ssh.Session)
// @param sig - Signal (z. B. ssh.SIGKILL)
// @param ended - wird geschlossen, wenn die Sitzung vorbei ist
// @param rep - Pausen, Frist, Verhalten nach Zustellung
// @return bool - true = Sitzung innerhalb der Frist beendet
// @author Kurt Ingwer
// @date   2026-12-08 23:48
func repeatSignal(target signalRequester, sig ssh.Signal, ended <-chan struct{}, rep signalRepeat) bool {
	select {
	case <-ended:
		return true
	default:
	}
	// Gleicher Aufbau wie in x/crypto/ssh (Session.Signal)
	payload := ssh.Marshal(struct{ Signal string }{string(sig)})
	limit := time.NewTimer(rep.limit)
	defer limit.Stop()
	pause := rep.first
	again := time.NewTimer(pause)
	defer again.Stop()
	// reply - Antwort der offenen Anfrage mit want-reply (nil = keine offen;
	// Empfang aus nil blockiert, der Fall ruht dann)
	var reply chan bool
	ask := func() {
		ch := make(chan bool, 1)
		reply = ch
		go func() {
			ok, err := target.SendRequest("signal", true, payload)
			ch <- ok && err == nil
		}()
	}
	ask()
	delivered := false
	for {
		select {
		case <-ended:
			return true
		case <-limit.C:
			return false
		case ok := <-reply:
			reply = nil
			if ok {
				delivered = true
			}
		case <-again.C:
			if delivered && !rep.afterDelivery {
				// Zugestellt: nur noch auf das Ende oder die Frist warten
				continue
			}
			if reply == nil {
				ask()
			} else {
				// Antwort steht aus: ohne want-reply senden (ein Fehler heißt
				// "Kanal zu", dann kommt das Ende über ended)
				_, _ = target.SendRequest("signal", false, payload)
			}
			pause *= 2
			again.Reset(pause)
		}
	}
}

// validBulkPath prüft einen Pfad für einen Massenbefehl: absolut (beginnt
// mit "/", also nie wie eine Option), bereinigt (path.Clean), nicht "/",
// ohne NUL und ohne Zeilenumbruch.
//
// @param p - Pfad
// @return bool - true = zulässig
// @date   2026-11-16 22:48
func validBulkPath(p string) bool {
	return p != "" && p != "/" && path.IsAbs(p) && path.Clean(p) == p && !strings.ContainsAny(p, "\x00\n\r")
}

// bulkChildPath bildet den Pfad eines Eintrags in einem Verzeichnis für
// einen Massenbefehl und prüft ihn: Das Verzeichnis ist absolut und
// bereinigt, der Name ist sicher (safeCopyName: kein "/", "\", "." oder
// "..", keine Steuerzeichen), und das Ergebnis ist exakt Verzeichnis +
// "/" + Name.
//
// @param dir - Verzeichnis (absolut, bereinigt; "/" erlaubt)
// @param name - Name des Eintrags
// @return string - Pfad
// @return bool - false = nicht zulässig
// @date   2026-11-16 22:48
func bulkChildPath(dir, name string) (string, bool) {
	if dir == "" || !path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsAny(dir, "\x00\n\r") {
		return "", false
	}
	if !safeCopyName(name) || strings.ContainsAny(name, "\x00\n\r/") {
		return "", false
	}
	p := dir + "/" + name
	if dir == "/" {
		p = "/" + name
	}
	if !validBulkPath(p) || path.Dir(p) != dir || path.Base(p) != name {
		return "", false
	}
	return p, true
}

// bulkInput liefert die Pfade NUL-getrennt und prüft dabei jeden Pfad und
// die Gesamtgröße. Seit Build 92 (Audit) geht diese Eingabe nicht mehr an
// den Server: bulkJobInput nutzt sie als erste Prüfstufe der absoluten
// Pfade und schickt dann Arbeitsverzeichnis plus relative Namen.
//
// @param paths - Pfade (mindestens einer)
// @return []byte - Eingabe
// @return error - errBulkPath (leer, ungültig oder zu groß)
// @author Kurt Ingwer
// @date   2026-11-30 13:55
func bulkInput(paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, errBulkPath
	}
	var buf bytes.Buffer
	for _, p := range paths {
		if !validBulkPath(p) {
			return nil, errBulkPath
		}
		if buf.Len()+len(p)+1 > bulkMaxInputBytes {
			return nil, errBulkPath
		}
		buf.WriteString(p)
		buf.WriteByte(0)
	}
	return buf.Bytes(), nil
}

// bulkLogText bereinigt einen Text vom Server (stderr, Fehler) für das Log:
// Steuerzeichen ersetzt (sanitizeFileName), auf bulkMaxLogRunes gekürzt.
//
// @param s - Text (nicht vertrauenswürdig)
// @return string - bereinigter, gekürzter Text
// @date   2026-11-16 22:48
func bulkLogText(s string) string {
	clean := []rune(sanitizeFileName(s))
	if len(clean) > bulkMaxLogRunes {
		return string(clean[:bulkMaxLogRunes]) + "…"
	}
	return string(clean)
}

// bulkExecerOf liefert die Massenbefehle eines Dateisystems, wenn es sie
// anbietet und sie nicht abgeschaltet sind.
//
// @param fsys - Dateisystem
// @return bulkExecer - Massenbefehle (nil = nur SFTP)
// @date   2026-11-16 22:48
func bulkExecerOf(fsys remoteFS) bulkExecer {
	if !bulkEnabled {
		return nil
	}
	b, ok := fsys.(bulkExecer)
	if !ok {
		return nil
	}
	return b
}
