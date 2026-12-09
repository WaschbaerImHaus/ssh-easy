// Paket main - Datei-Manager: Direktübertragung Server -> Server (Build 94, T4)
//
// Nutzerwunsch (2026-11-15, 2026-12-07): Liegen beide Fenster auf Servern,
// sollen die Daten nicht zweimal über die Leitung dieses PCs laufen
// (Download von Server 1, Upload zu Server 2), sondern Server 1 schickt sie
// selbst an Server 2. Die Anzeige nennt den Weg: „über remote“ bzw.
// „über lokal“ (filemanager_progress.go, copyRoute).
//
// Zwei Formen (research/plan-build94.md, Abschnitte 4 und 11):
//   - directModeRemote: rsync läuft auf Server 1 und verbindet sich per ssh
//     mit Server 2. Anmelden kann sich Server 1 nur über den eingeschränkten
//     Agenten von ssh-easy (ssh_agent_restricted.go): genau EIN Schlüssel
//     (die Schlüsseldatei, mit der ssh-easy selbst Server 2 angemeldet hat),
//     Unterschrift nur nach session-bind an den Host-Key von Server 2, je
//     Freigabe höchstens 2 Unterschriften. Vor JEDEM Start fragt die
//     Oberfläche nach (Risikohinweis, tui_filemanager_direct.go).
//   - directModeServer: Beide Fenster nutzen dasselbe Konto (Host, Port,
//     Benutzer gleich). rsync kopiert auf dem Server selbst, ohne ssh und
//     ohne Agent; kein Risikohinweis (kein Schlüssel verlässt den PC).
//
// Ablauf:
//  1. Vorprüfung (prepareDirect, höchstens directCheckTimeout, Esc bricht
//     ab): Server 2 per Schlüsseldatei angemeldet, known_hosts-Eintrag,
//     Host/Port/Benutzer taugen für die ssh_config, Zielpfad ohne
//     Musterzeichen (validDirectRemoteTarget), Linux + rsync >= 3.1.0
//     auf beiden Servern, bevorzugt EIGENE neue Verbindung zu Server 1
//     (siehe „Verbindung zu Server 1“ unten), OpenSSH >= 8.9 auf
//     Server 1 (session-bind; Nutzerentscheidung F1: sonst Rückfall),
//     KILL-Prüfung, Auftragsordner, „ssh -G“-Prüfung der ssh_config.
//     ALLE diese Schritte laufen OHNE Agent (Sicherheitsfix 2026-12-08:
//     Vorher lief die Probeverbindung mit Freigabe schon vor dem
//     Risikohinweis - Root auf Server 1 hätte die Unterschrift nutzen
//     können, auch wenn der Nutzer danach „n“ oder „q“ wählt). Jede
//     gescheiterte Bedingung ist ein Grund (directReason) mit GENAU EINER
//     Logzeile; die Übertragung läuft dann sofort über diesen PC.
//  2. Erst nach „j“/„y“ im Risikohinweis: Probeverbindung Server 1 ->
//     Server 2 mit eigener Freigabe (directReachProbe), dann rsync
//     (filemanager_direct_run.go, runDirect, aus runCopy nach dem
//     Erfassen). Scheitert die Probe, läuft alles über lokal (eine
//     Logzeile).
//
// Verbindung zu Server 1 (directModeRemote):
//   - Bevorzugt eine EIGENE neue Verbindung (nur Auto-Anmeldung: Agent oder
//     Schlüssel, nie eine Passwortabfrage, nie etwas speichern). Sie wird
//     nach der Übertragung geschlossen, damit verschwindet auch der
//     Agent-Socket auf Server 1.
//   - Geht das nicht, nutzt der Direktweg die Verbindung des Quellfensters
//     mit (ownConn = false). Ist das Fenster per Passwort angemeldet
//     (ClientAuthMethodOf), wird die eigene Verbindung gar nicht erst
//     versucht (Fehlversuche zählen z. B. bei fail2ban). Folge: sshd
//     nimmt „auth-agent-req@openssh.com“ nur EINMAL je Verbindung an, der
//     weitergereichte Agent-Socket bleibt auf Server 1 also bestehen, bis
//     das Fenster bzw. der Datei-Manager die Verbindung schließt. Außerhalb
//     einer aktiven Freigabe liefert er nichts: Der Router des
//     eingeschränkten Agenten (agentForwardRouter.handle) lehnt JEDEN
//     auth-agent-Kanal ohne aktive, nutzbare Freigabe ab; spätere Freigaben
//     auf derselben Verbindung werden nur aktiviert, nicht neu angefragt
//     (ForwardRestrictedAgent). Esc und Ende beenden nur die Exec-Sitzung
//     (TERM/KILL, Session.Close) und die Freigabe (RestrictedAgent.Close),
//     nie den Client - die Fensterverbindung bleibt unberührt.
//
// Auftragsordner ~/.ssh-easy-xfer-<16 hex>/ auf Server 1: 0700, Dateien per
// O_EXCL mit 0600 (list, known_hosts, ssh_config, target.pub). Er wird nach
// Erfolg, Fehler und Esc gelöscht; Reste älter als 24 h räumt der nächste
// Lauf auf. Ein vorhandener Eintrag (auch ein Symlink) an seiner Stelle
// beendet den Direktweg (Mkdir scheitert).
//
// Feste Befehlstexte (kein Nutzer- oder Serverdatum im Befehl): Basis,
// Ziel und Auftragsordner kommen nur über stdin; die Dateiliste nur über die
// Auftragsdatei. Kopfprüfung wie bei den Exec-Bündeln (Build 92): cd -P in
// das kanonische Quellverzeichnis, pwd -P muss es genau sein (Exit 90-92 =
// nichts lief).
//
// Server-Ausgaben sind nicht vertrauenswürdig: Versionen, Exit-Codes und
// stderr dienen nur der Entscheidung bzw. dem Log (bulkLogText). Erfolg zählt
// erst nach der Gegenprobe über ssh-easys EIGENE SFTP-Verbindung zu Server 2.
//
// @author Kurt Ingwer
// @date   2026-12-08 16:15
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// directMode ist die Form der Direktübertragung.
type directMode int

const (
	// directModeRemote - Server 1 sendet per rsync über ssh an Server 2
	directModeRemote directMode = iota + 1
	// directModeServer - gleiches Konto: rsync kopiert auf dem Server selbst
	directModeServer
)

// directReason ist der Grund, warum nicht direkt übertragen wird (oder
// directOK). Jeder Grund erzeugt genau eine Logzeile (directReasonLog).
type directReason int

const (
	// directOK - alle Bedingungen erfüllt
	directOK directReason = iota
	// directPending - noch nicht alle Bedingungen geprüft (nur decideDirect)
	directPending
	// directNoServer - ein Fenster ist der Lokale PC (oder kein Exec-fähiger Server)
	directNoServer
	// directExecOff - Exec hing auf dieser Verbindung schon (find-Schnellweg aus)
	directExecOff
	// directNoExec - kein Exec oder kein Linux
	directNoExec
	// directRsyncSource - rsync fehlt auf Server 1 oder ist älter als 3.1.0
	directRsyncSource
	// directRsyncTarget - rsync fehlt auf Server 2 oder ist älter als 3.1.0
	directRsyncTarget
	// directOpenSSHOld - ssh auf Server 1 fehlt oder ist älter als 8.9 (kein session-bind)
	directOpenSSHOld
	// directNoTargetKey - Server 2 nicht per Schlüsseldatei angemeldet
	directNoTargetKey
	// directKnownHosts - kein passender known_hosts-Eintrag für Server 2
	directKnownHosts
	// directBadConfig - Host, Port, Benutzer oder Home-Pfad taugen nicht für die ssh_config
	directBadConfig
	// directConnectFailed - eigene zweite Verbindung zu Server 1 scheitert
	directConnectFailed
	// directKillUnsafe - Signal KILL beendet einen Befehl auf Server 1 nicht sicher
	directKillUnsafe
	// directJobDirFailed - Auftragsordner oder seine Dateien nicht anlegbar
	directJobDirFailed
	// directForwardDenied - sshd auf Server 1 lehnt die Agent-Weiterleitung ab
	directForwardDenied
	// directProbeFailed - Server 1 erreicht Server 2 nicht (Netz, Host-Key, Anmeldung)
	directProbeFailed
	// directTimeout - Vorprüfung dauerte länger als directCheckTimeout
	directTimeout
	// directAborted - Vorprüfung vom Nutzer abgebrochen (Esc)
	directAborted
	// directUserChoice - Nutzer wählte im Risikohinweis „über diesen PC“
	directUserChoice
	// directGuardFailed - Kopfprüfung des rsync-Befehls gescheitert (nichts lief)
	directGuardFailed
	// directTargetPattern - Zielpfad enthält *, ?, [ oder \ (der empfangende
	// rsync löst ihn bei -s als Muster auf; Sicherheitsfix 2026-12-08)
	directTargetPattern
	// directBelowThreshold - Server 1 -> Server 2: Auftrag unter der Schwelle
	// (directPromptMinFiles/-Bytes, Build 95); weder Vorprüfung noch
	// Hinweis, kein Grund in der Anzeige
	directBelowThreshold
)

// Grenzen und Zeiten des Direktwegs (Variablen, damit Tests sie ändern können)
var (
	// directCheckTimeout - längste Dauer der ganzen Vorprüfung (TF5.2)
	directCheckTimeout = 15 * time.Second
	// directProbeTimeout - längste Dauer der Probeverbindung Server 1 -> Server 2
	directProbeTimeout = 10 * time.Second
	// directTermGrace - nach Esc: so lange darf rsync nach SIGTERM noch
	// aufräumen (Temp-Dateien), dann folgt SIGKILL
	directTermGrace = 2 * time.Second
	// directCleanupWait - so lange wartet das Aufräumen höchstens auf das Ende
	// des Befehls, bevor es den Auftragsordner trotzdem löscht
	directCleanupWait = 10 * time.Second
	// directStaleAge - ab diesem Alter gelten Auftragsordner als liegen geblieben
	directStaleAge = 24 * time.Hour
	// directMaxStaleJobs - höchstens so viele alte Auftragsordner je Lauf aufräumen
	directMaxStaleJobs = 20
	// directMaxListBytes - größte Dateiliste (sonst über lokal)
	directMaxListBytes = 256 << 20
	// directEnabled - Direktweg überhaupt versuchen
	directEnabled = true
)

// Feste Namen des Auftragsordners und seiner Dateien
const (
	// directJobPrefix - Namensanfang des Auftragsordners im Home von Server 1
	directJobPrefix = ".ssh-easy-xfer-"
	// Dateien im Auftragsordner (nur diese werden je gelöscht)
	directJobList       = "list"
	directJobKnownHosts = "known_hosts"
	directJobConfig     = "ssh_config"
	directJobPublicKey  = "target.pub"
	// directMaxProbeOutput - größte angenommene Ausgabe einer Prüfung
	directMaxProbeOutput = 16 << 10
	// directMaxStderr - gespeicherter Anfang von stderr (nur fürs Log)
	directMaxStderr = 4096
)

// Exit-Codes der Kopfprüfung (wie bulkExitInput bis bulkExitMoved) und der
// Probeverbindung
const (
	// directExitConfig - ssh -G lehnt die ssh_config des Auftrags ab
	directExitConfig = 94
)

// Feste Befehlstexte. "sh -c" macht sie unabhängig von der Login-Shell
// (fish, csh …). Keine Nutzer- oder Serverdaten im Text; Pfade kommen über
// stdin (directJobInput), die Dateiliste über die Auftragsdatei.
const (
	// directProbeSourceCommand - Server 1: Linux?, rsync-Version, ssh-Version
	// (ssh -V schreibt auf stderr, daher 2>&1). Fehlende Programme lassen
	// nur ihre Zeile weg
	directProbeSourceCommand = `sh -c 'LC_ALL=C; export LC_ALL; uname -s; command -v rsync >/dev/null 2>&1 && rsync --version 2>/dev/null; command -v ssh >/dev/null 2>&1 && ssh -V 2>&1; exit 0'`
	// directProbeTargetCommand - Server 2 (über ssh-easys eigene Verbindung):
	// Linux?, rsync-Version
	directProbeTargetCommand = `sh -c 'LC_ALL=C; export LC_ALL; uname -s; command -v rsync >/dev/null 2>&1 && rsync --version 2>/dev/null; exit 0'`
	// directConfigCommand - Prüfung der ssh_config des Auftrags OHNE Agent
	// und ohne Verbindung (vor dem Risikohinweis): erste Zeile von stdin =
	// Auftragsordner; ssh -G wertet nur die Datei aus (unbekannte Option =
	// Exit 255 -> hier 94). Sicherheitsfix 2026-12-08
	directConfigCommand = `sh -c 'LC_ALL=C; export LC_ALL; IFS= read -r j || exit 90; ssh -F "$j/ssh_config" -G ssh-easy-target >/dev/null 2>&1 || exit 94; exit 0'`
	// directReachCommand - Probeverbindung Server 1 -> Server 2 (erst nach
	// der Bestätigung im Risikohinweis, mit Freigabe): erste Zeile von
	// stdin = Auftragsordner; ssh -G prüft die ssh_config (unbekannte
	// Option = Exit 255 -> hier 94), dann eine echte Anmeldung mit "true"
	directReachCommand = `sh -c 'LC_ALL=C; export LC_ALL; IFS= read -r j || exit 90; ssh -F "$j/ssh_config" -G ssh-easy-target >/dev/null 2>&1 || exit 94; exec ssh -F "$j/ssh_config" ssh-easy-target true </dev/null'`
	// directRsyncRemoteCommand - Übertragung Server 1 -> Server 2. stdin:
	// Auftragsordner j, kanonisches Quellverzeichnis d, Zielverzeichnis t
	// (je eine Zeile). Kopfprüfung wie bulkRemoveCommand (Exit 90-92), dann
	// rsync mit relativen Namen aus der Liste. -s (--protect-args): Der
	// Zielpfad geht über das Protokoll, keine Shell auf Server 2 deutet ihn
	// (Pflicht für rsync 3.1-3.2.3, research 3.1). --chmod=D0700: alle
	// Verzeichnisse während der Übertragung privat (finishDirs setzt danach
	// die Originalrechte). Kein -o/-g/-D, kein --partial, kein --delete, nie
	// --remove-source-files. LC_ALL=C.UTF-8 hält die Zahlen in der Ausgabe
	// ASCII. j enthält nur sichere Zeichen (validDirectJobDir), daher trennt
	// rsync "-e" richtig an den Leerzeichen
	directRsyncRemoteCommand = `sh -c 'LC_ALL=C.UTF-8; export LC_ALL; IFS= read -r j || exit 90; IFS= read -r d || exit 90; IFS= read -r t || exit 90; cd -P -- "$d" || exit 91; [ "$(pwd -P)" = "$d" ] || exit 92; exec rsync -rlpt -s --no-inc-recursive --chmod=D0700 --timeout=60 --info=progress2,name1 --from0 --files-from="$j/list" -e "ssh -F $j/ssh_config" ./ "ssh-easy-target:$t/"'`
	// directRsyncServerCommand - gleiches Konto: rsync kopiert auf dem Server
	// selbst (kein ssh, kein Agent). t ist absolut, beginnt also mit "/" -
	// rsync hält es nie für "host:pfad"
	directRsyncServerCommand = `sh -c 'LC_ALL=C.UTF-8; export LC_ALL; IFS= read -r j || exit 90; IFS= read -r d || exit 90; IFS= read -r t || exit 90; cd -P -- "$d" || exit 91; [ "$(pwd -P)" = "$d" ] || exit 92; exec rsync -rlpt --no-inc-recursive --chmod=D0700 --timeout=60 --info=progress2,name1 --from0 --files-from="$j/list" ./ "$t/"'`
)

// directServer ist ein Server, den der Direktweg nutzen kann: Dateisystem
// (SFTP) plus fester Befehl im Exec-Kanal. Echte Umsetzung: *sftpFS
// (filemanager_direct_exec.go); Tests setzen Fakes ein.
type directServer interface {
	remoteFS
	// directRun führt einen festen Befehl aus (siehe sftpFS.directRun)
	directRun(ctx context.Context, command string, input []byte, opts directRunOptions) error
	// directKillProbe prüft, ob Signal KILL einen Befehl auf genau diesem
	// Weg beendet (probeBulkKill)
	directKillProbe(ctx context.Context) (bool, string)
}

// directRunOptions steuert einen Befehl des Direktwegs.
type directRunOptions struct {
	// agent - vor dem Start weiterreichen (nil = keiner)
	agent *RestrictedAgent
	// stdout - nimmt die Ausgabe auf (nil = verwerfen)
	stdout io.Writer
	// stderr - nimmt stderr auf (nil = verwerfen); nur fürs Log
	stderr *cappedBuffer
	// onEnd - wird gerufen, wenn der Kanal geschlossen ist (auch nach
	// Abbruch; nil = nichts)
	onEnd func()
}

// execOffReporter meldet, ob Exec auf einer Verbindung schon gehangen hat
// (sftpFS.fastScanDisabled).
type execOffReporter interface {
	fastScanDisabled() bool
}

// directTargetFor liefert das Ziel des eingeschränkten Agenten (Server 2)
// aus der Verbindung des Zielfensters (TF1.8). Variable für Tests.
var directTargetFor = func(fsys remoteFS) (*AgentTarget, error) {
	s, ok := fsys.(*sftpFS)
	if !ok || s.sshClient == nil {
		return nil, ErrNoTargetKey
	}
	return NewAgentTarget(s.sshClient)
}

// directKnownHostsFor liefert die known_hosts-Zeile für Server 1 (TF1.7).
// Variable für Tests.
var directKnownHostsFor = TargetKnownHosts

// directCheck ist der Stand einer einzelnen Bedingung.
type directCheck int8

const (
	// checkPending - noch nicht geprüft
	checkPending directCheck = iota
	// checkOK - erfüllt
	checkOK
	// checkFailed - nicht erfüllt
	checkFailed
)

// directProbe ist die ausgewertete Antwort einer Versionsprüfung.
type directProbe struct {
	// linux - erste Zeile war genau "Linux"
	linux bool
	// rsync - Version (0.0.0 = fehlt)
	rsync [3]int
	// ssh - OpenSSH-Version major.minor (0.0 = fehlt)
	ssh [2]int
}

// directFacts sammelt die Bedingungen des Direktwegs (TF4.1). Die
// Vorprüfung füllt sie Schritt für Schritt; decideDirect wertet sie in
// fester Reihenfolge aus. Nicht geprüfte Bedingungen zählen als offen.
type directFacts struct {
	// Beide Fenster sind Exec-fähige Server (kein Lokaler PC)
	sourceServer, targetServer bool
	// Gleiches Konto (directModeServer: keine Ziel-Prüfungen, kein Agent)
	sameAccount bool
	// Exec hing auf einer der Verbindungen schon
	execOff bool
	// Nur Server 1 -> Server 2: Schlüsseldatei, known_hosts, ssh_config-Werte
	targetKey, knownHosts, targetConfig directCheck
	// Nur Server 1 -> Server 2: Versionsprüfung von Server 2 (nil = offen)
	targetProbe *directProbe
	// Nur Server 1 -> Server 2: eigene zweite Verbindung zu Server 1
	sourceConnect directCheck
	// Versionsprüfung von Server 1 (nil = offen)
	sourceProbe *directProbe
	// KILL-Prüfung auf Server 1
	killProbe directCheck
	// Auftragsordner angelegt
	jobDir directCheck
	// Nur Server 1 -> Server 2: Agent-Weiterleitung angenommen
	forward directCheck
	// Server 1 erreicht das Ziel (Probeverbindung bzw. bei gleichem Konto:
	// Prüfdatei im Zielverzeichnis sichtbar)
	reach directCheck
	// Nutzer wählte im Risikohinweis „über diesen PC“
	declined bool
}

// decideDirect ist die Entscheidungsfunktion des Direktwegs (rein, TF4.1):
// Sie prüft die Bedingungen in fester Reihenfolge und liefert den ersten
// Grund dagegen, directPending, solange eine Bedingung noch offen ist, oder
// directOK.
//
// @param f - gesammelte Bedingungen
// @return directReason - Ergebnis
// @date   2026-12-07 13:20
func decideDirect(f directFacts) directReason {
	if !f.sourceServer || !f.targetServer {
		return directNoServer
	}
	if f.execOff {
		return directExecOff
	}
	remote := !f.sameAccount
	if remote {
		checks := []struct {
			c      directCheck
			reason directReason
		}{
			{f.targetKey, directNoTargetKey},
			{f.knownHosts, directKnownHosts},
			{f.targetConfig, directBadConfig},
		}
		for _, ch := range checks {
			if ch.c != checkOK {
				return pendingOr(ch.c, ch.reason)
			}
		}
		if f.targetProbe == nil {
			return directPending
		}
		if !f.targetProbe.linux {
			return directNoExec
		}
		if !versionAtLeast(f.targetProbe.rsync[:], 3, 1, 0) {
			return directRsyncTarget
		}
		if f.sourceConnect != checkOK {
			return pendingOr(f.sourceConnect, directConnectFailed)
		}
	}
	if f.sourceProbe == nil {
		return directPending
	}
	if !f.sourceProbe.linux {
		return directNoExec
	}
	if !versionAtLeast(f.sourceProbe.rsync[:], 3, 1, 0) {
		return directRsyncSource
	}
	if remote && !versionAtLeast(f.sourceProbe.ssh[:], 8, 9) {
		return directOpenSSHOld
	}
	if f.killProbe != checkOK {
		return pendingOr(f.killProbe, directKillUnsafe)
	}
	if f.jobDir != checkOK {
		return pendingOr(f.jobDir, directJobDirFailed)
	}
	if remote && f.forward != checkOK {
		return pendingOr(f.forward, directForwardDenied)
	}
	if f.reach != checkOK {
		return pendingOr(f.reach, directProbeFailed)
	}
	if f.declined {
		return directUserChoice
	}
	return directOK
}

// pendingOr liefert directPending für eine offene Bedingung, sonst reason.
//
// @param c - Stand der Bedingung (nicht checkOK)
// @param reason - Grund bei checkFailed
// @return directReason - Ergebnis
// @date   2026-12-07 13:20
func pendingOr(c directCheck, reason directReason) directReason {
	if c == checkPending {
		return directPending
	}
	return reason
}

// directReasonLog liefert die feste Logzeile zu einem Grund (deutsch, ohne
// Serverdaten; Einzelheiten hängt der Aufrufer bereinigt an).
//
// @param reason - Grund
// @return string - Text
// @date   2026-12-09 14:37
func directReasonLog(reason directReason) string {
	switch reason {
	case directOK:
		return "Direktweg möglich"
	case directNoServer:
		return "Direktweg nicht möglich: Lokaler PC beteiligt - über lokal"
	case directExecOff:
		return "Direktweg nicht möglich: Exec hing auf dieser Verbindung schon - über lokal"
	case directNoExec:
		return "Direktweg nicht möglich: kein Exec oder kein Linux - über lokal"
	case directRsyncSource:
		return "Direktweg nicht möglich: rsync auf Server 1 fehlt oder ist älter als 3.1.0 - über lokal"
	case directRsyncTarget:
		return "Direktweg nicht möglich: rsync auf Server 2 fehlt oder ist älter als 3.1.0 - über lokal"
	case directOpenSSHOld:
		return "Direktweg nicht möglich: ssh auf Server 1 fehlt oder ist älter als OpenSSH 8.9 (kein session-bind) - über lokal"
	case directNoTargetKey:
		return "Direktweg nicht möglich: Server 2 nicht per Schlüsseldatei angemeldet (Passwort oder System-Agent) - über lokal"
	case directKnownHosts:
		return "Direktweg nicht möglich: kein passender known_hosts-Eintrag für Server 2 - über lokal"
	case directBadConfig:
		return "Direktweg nicht möglich: Host, Port, Benutzer oder Home-Pfad nicht für ssh_config geeignet - über lokal"
	case directConnectFailed:
		return "Direktweg nicht möglich: zweite Verbindung zu Server 1 gescheitert - über lokal"
	case directKillUnsafe:
		return "Direktweg nicht möglich: Signal KILL beendet Befehle auf Server 1 nicht sicher - über lokal"
	case directJobDirFailed:
		return "Direktweg nicht möglich: Auftragsordner auf Server 1 nicht anlegbar - über lokal"
	case directForwardDenied:
		return "Direktweg nicht möglich: Agent-Weiterleitung von Server 1 abgelehnt - über lokal"
	case directProbeFailed:
		return "Direktweg nicht möglich: Server 1 erreicht das Ziel nicht - über lokal"
	case directTimeout:
		return "Direktweg nicht möglich: Vorprüfung dauerte zu lange - über lokal"
	case directAborted:
		return "Direktweg: Vorprüfung abgebrochen (Esc)"
	case directUserChoice:
		return "Direktweg abgelehnt: Nutzer wählte im Risikohinweis über diesen PC - über lokal"
	case directGuardFailed:
		return "Direktweg nicht möglich: Kopfprüfung des rsync-Befehls gescheitert, nichts übertragen - über lokal"
	case directTargetPattern:
		return "Direktweg nicht möglich: Zielpfad enthält *, ?, [ oder \\ (rsync würde ihn am Ziel als Muster auflösen) - über lokal"
	case directBelowThreshold:
		// Die Zeile mit den Zahlen schreibt awaitDirect
		// (directBelowThresholdLog); dieser Text ist der allgemeine Fall
		return "Direktweg nicht angeboten: Auftrag unter der Schwelle - über lokal"
	}
	return "Direktweg nicht möglich - über lokal"
}

// directReasonText liefert den kurzen Grund für Fortschritt und Ergebnis.
//
// @param reason - Grund
// @return textKey - Text
// @return bool - false = nicht anzeigen (directOK, offen, Lokaler PC, Esc,
// unter der Schwelle - Build 95: kleine Kopien sollen nicht stören)
// @date   2026-12-09 14:37
func directReasonText(reason directReason) (textKey, bool) {
	switch reason {
	case directOK, directPending, directNoServer, directAborted, directBelowThreshold:
		return "", false
	case directExecOff, directNoExec:
		return txtFMDirectWhyExec, true
	case directRsyncSource, directRsyncTarget:
		return txtFMDirectWhyRsync, true
	case directOpenSSHOld:
		return txtFMDirectWhySSH, true
	case directNoTargetKey:
		return txtFMDirectWhyKey, true
	case directKnownHosts:
		return txtFMDirectWhyKnownHosts, true
	case directConnectFailed:
		return txtFMDirectWhyConnect, true
	case directKillUnsafe:
		return txtFMDirectWhyKill, true
	case directForwardDenied:
		return txtFMDirectWhyForward, true
	case directProbeFailed:
		return txtFMDirectWhyProbe, true
	case directTimeout:
		return txtFMDirectWhyTimeout, true
	case directUserChoice:
		return txtFMDirectWhyChoice, true
	case directTargetPattern:
		return txtFMDirectWhyPattern, true
	}
	return txtFMDirectWhyOther, true
}

// versionAtLeast vergleicht eine Versionsnummer komponentenweise.
//
// @param have - vorhandene Version (fehlende Teile = 0)
// @param want - Mindestversion
// @return bool - true = have >= want (alles 0 = fehlt = false)
// @date   2026-12-07 13:20
func versionAtLeast(have []int, want ...int) bool {
	missing := true
	for _, v := range have {
		if v != 0 {
			missing = false
		}
	}
	if missing {
		return false
	}
	for i, w := range want {
		h := 0
		if i < len(have) {
			h = have[i]
		}
		if h != w {
			return h > w
		}
	}
	return true
}

// parseDirectProbe wertet die Ausgabe von directProbeSourceCommand bzw.
// directProbeTargetCommand aus (nicht vertrauenswürdig): erste Zeile genau
// "Linux"; Zeile "rsync  version [v]3.2.7  protocol version 31"; Zeile
// "OpenSSH_9.6p1 …". Alles andere wird ignoriert.
//
// @param out - Ausgabe des Servers
// @return directProbe - Ergebnis
// @date   2026-12-07 13:20
func parseDirectProbe(out string) directProbe {
	var p directProbe
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	if len(lines) == 0 || lines[0] != "Linux" {
		return p
	}
	p.linux = true
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		switch {
		case len(fields) >= 3 && fields[0] == "rsync" && fields[1] == "version" && p.rsync == [3]int{}:
			v := parseVersionNumbers(strings.TrimPrefix(fields[2], "v"), 3)
			copy(p.rsync[:], v)
		case strings.HasPrefix(line, "OpenSSH_") && p.ssh == [2]int{}:
			v := parseVersionNumbers(strings.TrimPrefix(line, "OpenSSH_"), 2)
			copy(p.ssh[:], v)
		}
	}
	return p
}

// parseVersionNumbers liest bis zu n Zahlen "a.b.c" vom Anfang eines Texts
// (endet beim ersten Zeichen, das weder Ziffer noch Punkt ist; jede Zahl
// höchstens 6 Stellen).
//
// @param s - Text, z. B. "3.2.7" oder "9.6p1, OpenSSL …"
// @param n - höchstens so viele Zahlen
// @return []int - gelesene Zahlen (leer = keine Version)
// @date   2026-12-07 13:20
func parseVersionNumbers(s string, n int) []int {
	var out []int
	for len(out) < n {
		i := 0
		for i < len(s) && i < 6 && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 || (i < len(s) && s[i] >= '0' && s[i] <= '9') {
			break
		}
		v, _ := strconv.Atoi(s[:i])
		out = append(out, v)
		s = s[i:]
		if !strings.HasPrefix(s, ".") {
			break
		}
		s = s[1:]
	}
	return out
}

// validDirectJobDir prüft den Pfad des Auftragsordners: absolut, bereinigt,
// höchstens 1024 Bytes und nur Zeichen, die weder eine Shell noch rsync
// ("-e" trennt an Leerzeichen) noch ssh_config (Leerzeichen, "#", "=",
// "%"-Platzhalter, "~") umdeuten: A-Z a-z 0-9 . _ / - + @ ,
// Kein Bestandteil darf mit "-" beginnen.
//
// @param p - Pfad
// @return bool - true = zulässig
// @date   2026-12-07 13:20
func validDirectJobDir(p string) bool {
	if p == "" || p == "/" || len(p) > 1024 || !path.IsAbs(p) || path.Clean(p) != p {
		return false
	}
	for _, c := range p {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("._/-+@,", c):
		default:
			return false
		}
	}
	for _, part := range strings.Split(p[1:], "/") {
		if strings.HasPrefix(part, "-") {
			return false
		}
	}
	return true
}

// validDirectHost prüft HostName für die ssh_config des Auftrags (TF4.4):
// nicht leer, höchstens 253 Zeichen, nur Buchstaben, Ziffern, ".", "-",
// "_" und ":" (IPv6), kein "-" am Anfang. Damit sind Leerzeichen, "%",
// Anführungszeichen, Zeilenumbrüche und Steuerzeichen ausgeschlossen.
//
// @param host - Host von Server 2
// @return bool - true = zulässig
// @date   2026-12-07 13:20
func validDirectHost(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, "-") {
		return false
	}
	for _, c := range host {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '-' || c == '_' || c == ':':
		default:
			return false
		}
	}
	return true
}

// validDirectUser prüft den Benutzer für die ssh_config (TF4.4): nicht
// leer, höchstens 64 Zeichen, nur Buchstaben, Ziffern, ".", "_", "-", kein
// "-" am Anfang.
//
// @param user - Benutzer auf Server 2
// @return bool - true = zulässig
// @date   2026-12-07 13:20
func validDirectUser(user string) bool {
	if user == "" || len(user) > 64 || strings.HasPrefix(user, "-") {
		return false
	}
	for _, c := range user {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}

// errDirectConfig - Host, Port, Benutzer oder Auftragsordner taugen nicht
// für die ssh_config (keine Datei wird geschrieben).
var errDirectConfig = errors.New("direct transfer: value not usable in ssh_config")

// buildDirectSSHConfig baut die ssh_config des Auftrags (research 4):
// Server 2 nur unter dem Alias ssh-easy-target, Host-Key streng gegen die
// known_hosts des Auftrags, nur der eine Agent-Schlüssel (IdentitiesOnly
// yes + IdentityFile target.pub), keine Weiterleitungen, kein Proxy, kein
// Multiplexing, keine lokalen Befehle. Jeder Wert wird vorher geprüft
// (TF4.4); ungeeignet = errDirectConfig.
//
// @param jobDir - Auftragsordner (validDirectJobDir)
// @param host - Host von Server 2
// @param port - Port von Server 2 (1-65535)
// @param user - Benutzer auf Server 2
// @return []byte - Inhalt der Datei
// @return error - errDirectConfig
// @date   2026-12-07 13:20
func buildDirectSSHConfig(jobDir, host string, port int, user string) ([]byte, error) {
	if !validDirectJobDir(jobDir) || !validDirectHost(host) || !validDirectUser(user) || port < 1 || port > 65535 {
		return nil, errDirectConfig
	}
	lines := []string{
		"Host " + targetHostAlias,
		"  HostName " + host,
		"  Port " + strconv.Itoa(port),
		"  User " + user,
		"  HostKeyAlias " + targetHostAlias,
		"  StrictHostKeyChecking yes",
		"  UserKnownHostsFile " + jobDir + "/" + directJobKnownHosts,
		"  GlobalKnownHostsFile /dev/null",
		"  UpdateHostKeys no",
		"  VerifyHostKeyDNS no",
		"  BatchMode yes",
		"  PreferredAuthentications publickey",
		"  PubkeyAuthentication yes",
		"  PasswordAuthentication no",
		"  KbdInteractiveAuthentication no",
		"  HostbasedAuthentication no",
		"  IdentitiesOnly yes",
		"  IdentityFile " + jobDir + "/" + directJobPublicKey,
		"  ForwardAgent no",
		"  ForwardX11 no",
		"  ClearAllForwardings yes",
		"  ProxyCommand none",
		"  ProxyJump none",
		"  ControlMaster no",
		"  ControlPath none",
		"  PermitLocalCommand no",
		"  RequestTTY no",
		"  LogLevel ERROR",
		"  ConnectTimeout 10",
		"  ServerAliveInterval 15",
		"  ServerAliveCountMax 4",
		"  Compression no",
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

// directJobInput baut stdin des rsync-Befehls: Auftragsordner, kanonisches
// Quellverzeichnis und Zielverzeichnis, je eine Zeile. Jeder Wert wird
// geprüft (keine Zeilenumbrüche, absolut, bereinigt); sonst errBulkPath.
//
// @param jobDir - Auftragsordner (validDirectJobDir)
// @param srcBase - kanonisches Quellverzeichnis auf Server 1
// @param dstDir - Zielverzeichnis (Server 2 bzw. derselbe Server)
// @return []byte - Eingabe
// @return error - errBulkPath
// @date   2026-12-07 13:20
func directJobInput(jobDir, srcBase, dstDir string) ([]byte, error) {
	if !validDirectJobDir(jobDir) || !validBulkBase(srcBase) || !validBulkBase(dstDir) {
		return nil, errBulkPath
	}
	return []byte(jobDir + "\n" + srcBase + "\n" + dstDir + "\n"), nil
}

// directPatternChars sind die Zeichen, die der EMPFANGENDE rsync in einem
// Zielpfad als Muster auflöst (glob_expand, auch mit -s/--protect-args)
// bzw. als Fluchtzeichen deutet: "*", "?", "[" und "\".
const directPatternChars = `*?[\`

// validDirectRemoteTarget prüft das Zielverzeichnis für den Weg Server 1 ->
// Server 2 (Sicherheitsfix 2026-12-08, Audit Build 94 Fund 2): Der Pfad
// geht mit -s über das rsync-Protokoll an den empfangenden rsync auf
// Server 2, und der löst "*", "?" und "[...]" als Muster gegen vorhandene
// Einträge auf. Nachgestellt mit rsync 3.5.2: Ziel „Season [1]“ schrieb
// still nach „Season 1/a/f“, Ziel „x*“ nach „xevil“. Eine Textprüfung mit
// Maskieren wäre umgehbar und versionsabhängig - daher strenge Regel: Ein
// Zielpfad mit einem dieser Zeichen in IRGENDEINER Komponente geht nie
// direkt, sondern über lokal. "{", "}" und Leerzeichen sind unkritisch
// (rsync kennt keine Klammer-Erweiterung, -s verhindert die Shell).
// Ergänzt validBulkBase, ersetzt es nicht.
//
// @param dir - Zielverzeichnis auf Server 2 (Pfad des Zielfensters)
// @return bool - true = darf direkt
// @author Kurt Ingwer
// @date   2026-12-08 11:30
func validDirectRemoteTarget(dir string) bool {
	return validBulkBase(dir) && !strings.ContainsAny(dir, directPatternChars)
}

// isDirectJobName meldet, ob name genau wie ein Auftragsordner aussieht:
// ".ssh-easy-xfer-" + 16 Kleinbuchstaben-Hex.
//
// @param name - Name
// @return bool - true = Auftragsordner
// @date   2026-12-07 13:20
func isDirectJobName(name string) bool {
	hexPart, ok := strings.CutPrefix(name, directJobPrefix)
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

// directChildPath bildet dir + "/" + name ("/" + name in der Wurzel).
//
// @param dir - Verzeichnis (absolut)
// @param name - Name
// @return string - Pfad
// @date   2026-12-07 13:20
func directChildPath(dir, name string) string {
	if dir == "/" {
		return "/" + name
	}
	return dir + "/" + name
}

// createDirectJobDir legt den Auftragsordner im Home an: Mkdir (scheitert
// bei jedem vorhandenen Eintrag, auch einem Symlink), sofort chmod 0700,
// danach Lstat: echtes Verzeichnis mit genau 0700. Sonst wird er wieder
// entfernt und der Direktweg endet.
//
// @param fsys - Server 1 (SFTP)
// @param home - kanonisches Home (validDirectJobDir für das Ergebnis)
// @return string - Pfad des Auftragsordners
// @return error - nicht anlegbar oder unsicher
// @date   2026-12-07 13:20
func createDirectJobDir(fsys remoteFS, home string) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	dir := directChildPath(home, directJobPrefix+hex.EncodeToString(random))
	if !validDirectJobDir(dir) {
		return "", errDirectConfig
	}
	if err := fsys.Mkdir(dir); err != nil {
		return "", err
	}
	if err := fsys.Chmod(dir, 0o700); err != nil {
		_ = fsys.RemoveDir(dir)
		return "", err
	}
	info, err := fsys.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o700 {
		_ = fsys.RemoveDir(dir)
		if err == nil {
			err = errors.New("direct transfer: job directory not private")
		}
		return "", err
	}
	return dir, nil
}

// writeDirectJobFile legt eine Datei im Auftragsordner exklusiv an (O_EXCL),
// setzt sofort 0600 und schreibt dann den Inhalt. Scheitert etwas, wird
// die Datei entfernt.
//
// @param fsys - Server 1 (SFTP)
// @param jobDir - Auftragsordner
// @param name - einer der festen Dateinamen
// @param data - Inhalt
// @return error - Fehler
// @date   2026-12-07 13:20
func writeDirectJobFile(fsys remoteFS, jobDir, name string, data []byte) (err error) {
	p := directChildPath(jobDir, name)
	w, err := fsys.CreateExclusive(p)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = fsys.Remove(p)
		}
	}()
	if err := fsys.Chmod(p, 0o600); err != nil {
		w.Close()
		return err
	}
	if _, err := w.Write(data); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}

// removeDirectJobDir löscht den Auftragsordner: nur die festen Dateinamen
// (per Lstat als reguläre Datei geprüft, nie einem Symlink folgen), dann
// rmdir. Unbekannte Reste lassen rmdir scheitern - dann bleibt er stehen.
//
// @param fsys - Server 1 (SFTP)
// @param jobDir - Auftragsordner
// @return error - Fehler von rmdir
// @date   2026-12-07 13:20
func removeDirectJobDir(fsys remoteFS, jobDir string) error {
	if !validDirectJobDir(jobDir) || !isDirectJobName(path.Base(jobDir)) {
		return errDirectConfig
	}
	for _, name := range []string{directJobList, directJobKnownHosts, directJobConfig, directJobPublicKey} {
		p := directChildPath(jobDir, name)
		if info, err := fsys.Lstat(p); err == nil && info.Mode().IsRegular() {
			_ = fsys.Remove(p)
		}
	}
	return fsys.RemoveDir(jobDir)
}

// cleanupStaleDirectJobs räumt liegen gebliebene Auftragsordner (älter als
// directStaleAge, höchstens directMaxStaleJobs) im Home von Server 1 auf.
// Nur echte Verzeichnisse mit genau passendem Namen; Fehler nur ins Log.
//
// @param fsys - Server 1 (SFTP)
// @param home - Home-Verzeichnis
// @param now - aktuelle Zeit
// @param logf - Log (nil = keins)
// @date   2026-12-07 13:20
func cleanupStaleDirectJobs(fsys remoteFS, home string, now time.Time, logf func(string, ...interface{})) {
	infos, err := fsys.ReadDir(home)
	if err != nil {
		return
	}
	removed := 0
	for _, info := range infos {
		if removed >= directMaxStaleJobs {
			return
		}
		if !isDirectJobName(info.Name()) || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if now.Sub(info.ModTime()) < directStaleAge {
			continue
		}
		dir := directChildPath(home, info.Name())
		// Frisch prüfen: kein Symlink, wirklich alt
		fresh, err := fsys.Lstat(dir)
		if err != nil || !fresh.IsDir() || fresh.Mode()&os.ModeSymlink != 0 || now.Sub(fresh.ModTime()) < directStaleAge {
			continue
		}
		removed++
		if err := removeDirectJobDir(fsys, dir); err != nil && logf != nil {
			logf("Direktweg: alter Auftragsordner %s nicht entfernt: %s", bulkLogText(dir), bulkLogText(err.Error()))
		}
	}
}

// directPlan ist das Ergebnis einer bestandenen Vorprüfung: alles, was die
// Übertragung braucht. Gehört nach der Vorprüfung genau einem Besitzer
// (Oberfläche, danach runCopy); discard bzw. das Ende der Übertragung räumt
// auf (Auftragsordner, eigene Verbindung).
type directPlan struct {
	// mode - Form der Direktübertragung
	mode directMode
	// server - Server 1: eigene neue Verbindung (remote) bzw. die
	// Verbindung des Quellfensters (gleiches Konto)
	server directServer
	// ownConn - server am Ende schließen (nur remote)
	ownConn bool
	// target - Server 2 für den eingeschränkten Agenten (nur remote)
	target *AgentTarget
	// jobDir - Auftragsordner auf Server 1
	jobDir string
	// srcBase - kanonisches Quellverzeichnis auf Server 1
	srcBase string
	// srcDir, dstDir - Verzeichnisse der Fenster, für die die Vorprüfung
	// lief (Fix 2026-12-08): runDirect verwirft den Plan, wenn der Auftrag
	// andere nennt (spätes Ergebnis einer älteren Vorprüfung; srcBase und
	// Auftragsordner gehörten dann zu fremden Pfaden)
	srcDir, dstDir string
	// logf - Log (nil = keins)
	logf func(string, ...interface{})
	// Aufräumen genau einmal
	once sync.Once
}

// matches meldet, ob der Plan zu einem Auftrag mit diesen Verzeichnissen
// gehört (exakter Vergleich, keine Bereinigung: die Vorprüfung bekam
// dieselben Werte aus denselben Fenstern).
//
// @param srcDir - Quellverzeichnis des Auftrags
// @param dstDir - Zielverzeichnis des Auftrags
// @return bool - true = gleiche Verzeichnisse
// @author Kurt Ingwer
// @date   2026-12-08 16:15
func (p *directPlan) matches(srcDir, dstDir string) bool {
	return p != nil && p.srcDir == srcDir && p.dstDir == dstDir
}

// log schreibt eine Zeile ins Log, wenn eines gesetzt ist.
//
// @param format - Format
// @param args - Werte
// @date   2026-12-07 13:20
func (p *directPlan) log(format string, args ...interface{}) {
	if p != nil && p.logf != nil {
		p.logf(format, args...)
	}
}

// discard räumt einen nicht (mehr) gebrauchten Plan im Hintergrund auf:
// Auftragsordner löschen, eigene Verbindung schließen. Mehrfach erlaubt.
//
// @date   2026-12-07 13:20
func (p *directPlan) discard() {
	p.finish(nil)
}

// finish räumt den Plan genau einmal auf (im Hintergrund, nie blockierend):
// wartet höchstens directCleanupWait auf ended (Ende des rsync-Kanals; nil
// = nicht warten), löscht dann den Auftragsordner und schließt die eigene
// Verbindung zu Server 1.
//
// @param ended - wird geschlossen, wenn der Befehl beendet ist (nil = sofort)
// @date   2026-12-07 13:20
func (p *directPlan) finish(ended <-chan struct{}) {
	p.finishTracked(ended)
}

// finishTracked ist finish mit Rückmeldung: Der gelieferte Kanal schließt,
// sobald das Aufräumen fertig ist (nil, wenn schon einmal aufgeräumt wurde
// oder p nil ist).
//
// @param ended - wie bei finish
// @return <-chan struct{} - fertig gemeldet
// @date   2026-12-07 14:05
func (p *directPlan) finishTracked(ended <-chan struct{}) <-chan struct{} {
	if p == nil {
		return nil
	}
	var done chan struct{}
	p.once.Do(func() {
		done = make(chan struct{})
		go func() {
			defer close(done)
			if ended != nil {
				timer := time.NewTimer(directCleanupWait)
				select {
				case <-ended:
				case <-timer.C:
				}
				timer.Stop()
			}
			if p.server != nil && p.jobDir != "" {
				if err := removeDirectJobDir(p.server, p.jobDir); err != nil {
					p.log("Direktweg: Auftragsordner %s nicht entfernt: %s", bulkLogText(p.jobDir), bulkLogText(err.Error()))
				}
			}
			if p.ownConn && p.server != nil {
				_ = p.server.Close()
			}
		}()
	})
	return done
}

// directInput beschreibt einen geplanten Kopierauftrag für die Vorprüfung.
type directInput struct {
	// Dateisysteme der beiden Fenster
	src, dst remoteFS
	// Verbindungen der beiden Fenster
	srcConn, dstConn Connection
	// Verzeichnisse der beiden Fenster
	srcDir, dstDir string
	// gleiches Konto (fmSameAccount)
	sameAccount bool
	// connect - eigene neue Verbindung zu Server 1 (Auto-Anmeldung, nie
	// Passwort; nil = keine möglich)
	connect func(conn Connection) (remoteFS, error)
	// logf - Log (nil = keins)
	logf func(string, ...interface{})
}

// staticDirectFacts liefert die Bedingungen, die ohne Server-Anfrage
// feststehen (Lokaler PC, Exec schon abgeschaltet, gleiches Konto).
//
// @param in - Auftrag
// @return directFacts - Bedingungen
// @date   2026-12-07 13:20
func staticDirectFacts(in directInput) directFacts {
	_, srcOK := in.src.(directServer)
	_, dstOK := in.dst.(directServer)
	f := directFacts{
		sourceServer: directEnabled && srcOK && !isLocalFS(in.src),
		targetServer: directEnabled && dstOK && !isLocalFS(in.dst),
		sameAccount:  in.sameAccount,
	}
	for _, fsys := range []remoteFS{in.src, in.dst} {
		if r, ok := fsys.(execOffReporter); ok && r.fastScanDisabled() {
			f.execOff = true
		}
	}
	return f
}

// prepareDirect führt die Vorprüfung aus (TF4.1, TF5.2) und schreibt genau
// eine Logzeile mit dem Ergebnis. Bei Erfolg gehören Plan, Auftragsordner
// und eigene Verbindung dem Aufrufer (discard oder runCopy); sonst ist
// alles schon aufgeräumt.
//
// @param ctx - Frist (directCheckTimeout) und Abbruch (Esc)
// @param in - Auftrag
// @return *directPlan - Plan (nur bei directOK)
// @return directReason - Ergebnis
// @date   2026-12-07 13:20
func prepareDirect(ctx context.Context, in directInput) (*directPlan, directReason) {
	pc := &directPrecheck{ctx: ctx, in: in, facts: staticDirectFacts(in)}
	plan, reason := pc.run()
	line := directReasonLog(reason)
	if pc.detail != "" {
		line += " (" + pc.detail + ")"
	}
	if in.logf != nil {
		in.logf("%s", line)
	}
	if reason != directOK {
		pc.cleanup()
		return nil, reason
	}
	return plan, reason
}

// directPrecheck ist der Zustand einer laufenden Vorprüfung.
type directPrecheck struct {
	ctx   context.Context
	in    directInput
	facts directFacts
	// detail - bereinigter Zusatz für die Logzeile
	detail string
	// Bisher angelegt (für das Aufräumen bei Misserfolg)
	server  directServer
	ownConn bool
	jobDir  string
	target  *AgentTarget
	srcBase string
	// notes - Hinweise fürs Log (z. B. rsync < 3.4.0), mit der Ergebniszeile
	notes []string
	// config - Ergebnis der „ssh -G“-Prüfung (nur Server 1 -> Server 2, ohne
	// Agent). Steht bis zum Risikohinweis für Weiterleitung und
	// Erreichbarkeit, die erst nach „j“ geprüft werden (verdict)
	config directCheck
	// pattern - Zielpfad enthält ein Musterzeichen (directTargetPattern)
	pattern bool
}

// verdict wertet die Bedingungen aus; ein beendeter Kontext wird zu
// directTimeout bzw. directAborted. Bei Server 1 -> Server 2 gelten
// Agent-Weiterleitung und Probeverbindung hier als erfüllt, sobald die
// ssh_config ohne Agent geprüft ist (pc.config): Beide brauchen eine
// Freigabe des Agenten und laufen deshalb erst nach „j“/„y“ im
// Risikohinweis (directReachProbe in runDirect; Sicherheitsfix
// 2026-12-08). decideDirect selbst bleibt unverändert.
//
// @return directReason - directPending = weiter prüfen
// @date   2026-12-08 11:30
func (pc *directPrecheck) verdict() directReason {
	facts := pc.facts
	if !facts.sameAccount {
		facts.forward = checkOK
		facts.reach = pc.config
	}
	reason := decideDirect(facts)
	if pc.pattern && reason == directPending {
		reason = directTargetPattern
	}
	if reason == directPending || reason == directOK {
		switch {
		case errors.Is(pc.ctx.Err(), context.DeadlineExceeded):
			return directTimeout
		case pc.ctx.Err() != nil:
			return directAborted
		}
	}
	return reason
}

// fail setzt eine Bedingung auf checkFailed samt Einzelheit (bereinigt).
//
// @param c - Bedingung
// @param detail - Zusatz fürs Log (Serverdaten werden bereinigt)
// @date   2026-12-07 13:20
func (pc *directPrecheck) fail(c *directCheck, detail string) {
	*c = checkFailed
	if pc.detail == "" {
		pc.detail = bulkLogText(detail)
	}
}

// run prüft die Bedingungen der Reihe nach und hört beim ersten Grund auf.
//
// @return *directPlan - Plan bei directOK
// @return directReason - Ergebnis
// @date   2026-12-08 11:30
func (pc *directPrecheck) run() (*directPlan, directReason) {
	// Server 1 -> Server 2: KEIN Schritt mit Agent (der kommt erst nach dem
	// Risikohinweis, siehe verdict)
	steps := []func(){pc.checkTarget, pc.connectSource, pc.probeSource, pc.probeKill, pc.makeJobDir, pc.checkConfig}
	if pc.facts.sameAccount {
		steps = []func(){pc.useSourcePanel, pc.probeSource, pc.probeKill, pc.makeJobDir, pc.probeSameTarget}
	}
	for _, step := range steps {
		if r := pc.verdict(); r != directPending {
			return pc.result(r)
		}
		step()
	}
	return pc.result(pc.verdict())
}

// result baut den Plan bzw. hängt die Hinweise an das Log. Der Plan trägt
// die Verzeichnisse des Auftrags (directPlan.matches, Fix 2026-12-08).
//
// @param reason - Ergebnis
// @return *directPlan - Plan bei directOK
// @return directReason - Ergebnis
// @date   2026-12-08 16:15
func (pc *directPrecheck) result(reason directReason) (*directPlan, directReason) {
	if len(pc.notes) > 0 {
		if pc.detail != "" {
			pc.detail += "; "
		}
		pc.detail += strings.Join(pc.notes, "; ")
	}
	if reason != directOK {
		return nil, reason
	}
	mode := directModeRemote
	if pc.facts.sameAccount {
		mode = directModeServer
	}
	return &directPlan{
		mode: mode, server: pc.server, ownConn: pc.ownConn, target: pc.target,
		jobDir: pc.jobDir, srcBase: pc.srcBase, logf: pc.in.logf,
		srcDir: pc.in.srcDir, dstDir: pc.in.dstDir,
	}, reason
}

// cleanup räumt nach einer gescheiterten Vorprüfung auf: im Hintergrund,
// wartet aber höchstens directTermGrace darauf (nicht nach Frist oder Esc).
//
// @date   2026-12-07 14:05
func (pc *directPrecheck) cleanup() {
	p := &directPlan{server: pc.server, ownConn: pc.ownConn, jobDir: pc.jobDir, logf: pc.in.logf}
	done := p.finishTracked(nil)
	if done == nil || pc.ctx.Err() != nil {
		// Frist oder Esc: eine Probe kann noch laufen, die Leitung hängen -
		// nie warten
		return
	}
	// Kurz warten, damit der Ordner auch dann weg ist, wenn ssh-easy gleich
	// danach endet (sonst erst nach 24 h über cleanupStaleDirectJobs)
	timer := time.NewTimer(directTermGrace)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// checkTarget prüft Server 2: Zielpfad ohne Musterzeichen
// (validDirectRemoteTarget), Schlüsseldatei, known_hosts, Werte für die
// ssh_config, Linux und rsync (über ssh-easys eigene Verbindung).
//
// @date   2026-12-08 11:30
func (pc *directPrecheck) checkTarget() {
	if !validDirectRemoteTarget(pc.in.dstDir) {
		// Zielpfad mit Musterzeichen: rsync auf Server 2 löste ihn als Muster
		// auf (Sicherheitsfix 2026-12-08). Eigener Grund, damit genau eine
		// Logzeile entsteht; nichts wird angefragt, kein Hinweis
		pc.pattern = true
		return
	}
	target, err := directTargetFor(pc.in.dst)
	switch {
	case errors.Is(err, ErrNoKnownHostsEntry):
		// Host-Zertifikat: Schlüssel ok, known_hosts deckt es nicht ab
		pc.facts.targetKey = checkOK
		pc.fail(&pc.facts.knownHosts, err.Error())
		return
	case err != nil:
		pc.fail(&pc.facts.targetKey, err.Error())
		return
	}
	pc.facts.targetKey = checkOK
	pc.target = target
	if _, err := directKnownHostsFor(target); err != nil {
		pc.fail(&pc.facts.knownHosts, err.Error())
		return
	}
	pc.facts.knownHosts = checkOK
	if !validDirectHost(target.Host) || !validDirectUser(target.User) || target.Port < 1 || target.Port > 65535 {
		pc.fail(&pc.facts.targetConfig, "Host/Benutzer/Port")
		return
	}
	pc.facts.targetConfig = checkOK
	dst := pc.in.dst.(directServer)
	probe, err := runDirectProbe(pc.ctx, dst, directProbeTargetCommand)
	if err != nil && pc.ctx.Err() == nil {
		pc.detail = bulkLogText("Server 2: " + err.Error())
	}
	pc.facts.targetProbe = &probe
	if probe.linux && versionAtLeast(probe.rsync[:], 3, 1, 0) && !versionAtLeast(probe.rsync[:], 3, 4, 0) {
		pc.notes = append(pc.notes, "Hinweis: rsync "+formatVersion(probe.rsync[:])+" auf Server 2 älter als 3.4.0 (CVE-2024-12084..12088 evtl. offen, Distributionen patchen oft zurück)")
	}
}

// connectSource öffnet bevorzugt eine EIGENE Verbindung zu Server 1 (die
// Agent-Weiterleitung nimmt sshd nur einmal je Verbindung an; nur
// Auto-Anmeldung). Ist das Quellfenster per Passwort angemeldet
// (ClientAuthMethodOf), gibt es KEINEN Auto-Versuch (Fehlversuche zählen
// z. B. bei fail2ban), sondern sofort sharePanelConn; bei Agent,
// Schlüsseldatei oder unbekannter Anmeldeart wird es versucht. Scheitert
// der Versuch, wird die Verbindung des Quellfensters mitgenutzt. Hängt der
// Aufbau länger als die Frist, gibt es keinen Rückfall (Frist abgelaufen),
// die späte Verbindung wird im Hintergrund wieder geschlossen.
//
// @date   2026-12-07 16:20
func (pc *directPrecheck) connectSource() {
	if directPanelAuthMethod(pc.in.src) == ClientAuthPassword {
		// Fenster per Passwort angemeldet: ein Auto-Versuch wäre zwecklos und
		// erzeugte nur Fehlversuche im Server-Log (fail2ban)
		pc.sharePanelConn("Fenster per Passwort angemeldet, kein Auto-Versuch")
		return
	}
	if pc.in.connect == nil {
		pc.sharePanelConn("keine Verbindungsfunktion")
		return
	}
	type outcome struct {
		fsys remoteFS
		err  error
	}
	res := make(chan outcome, 1)
	var mu sync.Mutex
	abandoned := false
	go func() {
		fsys, err := pc.in.connect(pc.in.srcConn)
		mu.Lock()
		defer mu.Unlock()
		if abandoned {
			if fsys != nil {
				_ = fsys.Close()
			}
			return
		}
		res <- outcome{fsys, err}
	}()
	select {
	case o := <-res:
		if o.err != nil {
			pc.sharePanelConn(o.err.Error())
			return
		}
		server, ok := o.fsys.(directServer)
		if !ok || isLocalFS(o.fsys) {
			_ = o.fsys.Close()
			pc.sharePanelConn("keine Exec-fähige Verbindung")
			return
		}
		pc.server, pc.ownConn = server, true
		pc.facts.sourceConnect = checkOK
	case <-pc.ctx.Done():
		mu.Lock()
		abandoned = true
		mu.Unlock()
		// Ergebnis kam evtl. gerade noch: dann selbst schließen
		select {
		case o := <-res:
			if o.fsys != nil {
				_ = o.fsys.Close()
			}
		default:
		}
	}
}

// directPanelAuthMethod liefert die Anmeldeart der Fensterverbindung
// (ClientAuthUnknown, wenn sie keine SSH-Verbindung ist oder nicht
// registriert). Austauschbar für Tests mit Fakes.
//
// @param fsys - Dateisystem des Quellfensters
// @return ClientAuthMethod - Anmeldeart
// @date   2026-12-07 16:20
var directPanelAuthMethod = func(fsys remoteFS) ClientAuthMethod {
	s, ok := fsys.(*sftpFS)
	if !ok || s == nil || s.sshClient == nil {
		return ClientAuthUnknown
	}
	return ClientAuthMethodOf(s.sshClient)
}

// sharePanelConn nutzt die Verbindung des Quellfensters mit, wenn keine
// eigene Verbindung zu Server 1 ohne Passwort möglich war (siehe Dateikopf:
// Agent-Socket bleibt bis zum Schließen des Fensters, liefert außerhalb
// einer Freigabe nichts). Die Fensterverbindung ist schon angemeldet und
// ihr Host-Key geprüft; sie wird am Ende NICHT geschlossen.
//
// @param why - Grund, warum die eigene Verbindung scheiterte (fürs Log)
// @date   2026-12-07 15:10
func (pc *directPrecheck) sharePanelConn(why string) {
	server, ok := pc.in.src.(directServer)
	if !ok || isLocalFS(pc.in.src) {
		pc.fail(&pc.facts.sourceConnect, why)
		return
	}
	pc.server, pc.ownConn = server, false
	pc.facts.sourceConnect = checkOK
	pc.notes = append(pc.notes, "eigene Verbindung zu Server 1 nicht möglich ("+bulkLogText(why)+") - Verbindung des Fensters mitgenutzt, Agent-Socket bleibt bis zum Schließen des Fensters (ohne Freigabe wirkungslos)")
}

// useSourcePanel nimmt bei gleichem Konto die Verbindung des Quellfensters
// (kein Agent, keine zweite Verbindung nötig; wird am Ende NICHT geschlossen).
//
// @date   2026-12-07 13:20
func (pc *directPrecheck) useSourcePanel() {
	pc.server = pc.in.src.(directServer)
	pc.ownConn = false
}

// probeSource prüft Server 1: Linux, rsync, bei Server 1 -> Server 2 auch ssh.
//
// @date   2026-12-07 13:20
func (pc *directPrecheck) probeSource() {
	probe, err := runDirectProbe(pc.ctx, pc.server, directProbeSourceCommand)
	if err != nil && pc.ctx.Err() == nil {
		pc.detail = bulkLogText("Server 1: " + err.Error())
	}
	pc.facts.sourceProbe = &probe
	if probe.linux && versionAtLeast(probe.rsync[:], 3, 1, 0) && !versionAtLeast(probe.rsync[:], 3, 4, 0) {
		pc.notes = append(pc.notes, "Hinweis: rsync "+formatVersion(probe.rsync[:])+" auf Server 1 älter als 3.4.0 (CVE-2024-12084..12088 evtl. offen, Distributionen patchen oft zurück)")
	}
	if !pc.facts.sameAccount && probe.ssh != [2]int{} {
		pc.notes = append(pc.notes, "OpenSSH "+formatVersion(probe.ssh[:])+" auf Server 1")
	}
}

// probeKill prüft, ob Signal KILL Befehle auf Server 1 beendet (sonst liefe
// rsync nach Esc weiter).
//
// @date   2026-12-07 13:20
func (pc *directPrecheck) probeKill() {
	ok, why := pc.server.directKillProbe(pc.ctx)
	if !ok {
		pc.fail(&pc.facts.killProbe, why)
		return
	}
	pc.facts.killProbe = checkOK
}

// makeJobDir legt den Auftragsordner an (vorher Reste aufräumen), ermittelt
// das kanonische Quellverzeichnis und schreibt bei Server 1 -> Server 2
// known_hosts, ssh_config und target.pub (je O_EXCL, 0600).
//
// @date   2026-12-07 13:20
func (pc *directPrecheck) makeJobDir() {
	home, err := pc.server.RealPath(".")
	if err != nil {
		pc.fail(&pc.facts.jobDir, "Home: "+err.Error())
		return
	}
	if !validDirectJobDir(directChildPath(home, directJobPrefix+"0000000000000000")) {
		pc.fail(&pc.facts.jobDir, "Home-Pfad mit ungeeigneten Zeichen")
		return
	}
	srcBase, err := pc.server.RealPath(pc.in.srcDir)
	if err != nil || !validBulkBase(srcBase) {
		if err == nil {
			err = errBulkPath
		}
		pc.fail(&pc.facts.jobDir, "Quellverzeichnis: "+err.Error())
		return
	}
	pc.srcBase = srcBase
	cleanupStaleDirectJobs(pc.server, home, time.Now(), pc.in.logf)
	jobDir, err := createDirectJobDir(pc.server, home)
	if err != nil {
		pc.fail(&pc.facts.jobDir, err.Error())
		return
	}
	pc.jobDir = jobDir
	if !pc.facts.sameAccount {
		kh, err := directKnownHostsFor(pc.target)
		if err != nil {
			pc.fail(&pc.facts.jobDir, err.Error())
			return
		}
		cfg, err := buildDirectSSHConfig(jobDir, pc.target.Host, pc.target.Port, pc.target.User)
		if err != nil {
			pc.fail(&pc.facts.jobDir, err.Error())
			return
		}
		files := []struct {
			name string
			data []byte
		}{
			{directJobKnownHosts, kh},
			{directJobConfig, cfg},
			{directJobPublicKey, ssh.MarshalAuthorizedKey(pc.target.PublicKey)},
		}
		for _, f := range files {
			if err := writeDirectJobFile(pc.server, jobDir, f.name, f.data); err != nil {
				pc.fail(&pc.facts.jobDir, f.name+": "+err.Error())
				return
			}
		}
	}
	pc.facts.jobDir = checkOK
}

// checkConfig prüft die ssh_config des Auftrags auf Server 1 mit „ssh -F
// … -G“ - OHNE Agent und ohne Verbindung zu Server 2 (Sicherheitsfix
// 2026-12-08: bis zum Risikohinweis verlässt keine Freigabe den PC).
// Probeverbindung und Agent folgen erst nach „j“/„y“ (directReachProbe).
//
// @date   2026-12-08 11:30
func (pc *directPrecheck) checkConfig() {
	stderr := &cappedBuffer{limit: directMaxStderr}
	err := pc.server.directRun(pc.ctx, directConfigCommand, []byte(pc.jobDir+"\n"), directRunOptions{stderr: stderr})
	if err != nil {
		if pc.ctx.Err() != nil {
			// Frist oder Esc der ganzen Vorprüfung: verdict entscheidet
			return
		}
		detail := directExitText(err)
		if s := directStderrSummary(stderr.String()); s != "" {
			detail += "; " + s
		}
		pc.fail(&pc.config, detail)
		return
	}
	pc.config = checkOK
}

// directReachProbe prüft die Verbindung Server 1 -> Server 2 mit einer
// eigenen, kurzlebigen Freigabe des eingeschränkten Agenten („ssh -G“, dann
// „ssh … true“). Darf erst NACH der Bestätigung im Risikohinweis laufen
// (runDirect; Sicherheitsfix 2026-12-08, vorher Teil der Vorprüfung).
//
// @param ctx - Abbruch (Esc); die Probe hat zusätzlich directProbeTimeout
// @param server - Server 1
// @param target - Server 2 für den eingeschränkten Agenten
// @param jobDir - Auftragsordner auf Server 1
// @return directReason - directOK, directForwardDenied oder directProbeFailed
// @return string - bereinigte Einzelheit fürs Log ("" = keine)
// @author Kurt Ingwer
// @date   2026-12-08 11:30
func directReachProbe(ctx context.Context, server directServer, target *AgentTarget, jobDir string) (directReason, string) {
	ra, err := NewRestrictedAgent(target, RestrictedAgentOptions{Lifetime: directProbeTimeout + directTermGrace})
	if err != nil {
		return directForwardDenied, bulkLogText(err.Error())
	}
	defer ra.Close()
	probeCtx, cancel := context.WithTimeout(ctx, directProbeTimeout)
	defer cancel()
	stderr := &cappedBuffer{limit: directMaxStderr}
	err = server.directRun(probeCtx, directReachCommand, []byte(jobDir+"\n"), directRunOptions{agent: ra, stderr: stderr})
	switch {
	case err == nil:
		return directOK, ""
	case errors.Is(err, ErrAgentForwardingDenied), errors.Is(err, ErrAgentGrantBusy), errors.Is(err, ErrRestrictedAgentClosed):
		return directForwardDenied, bulkLogText(err.Error())
	}
	detail := directExitText(err)
	if s := directStderrSummary(stderr.String()); s != "" {
		detail += "; " + s
	}
	return directProbeFailed, bulkLogText(detail)
}

// probeSameTarget prüft bei gleichem Konto, ob Server 1 das Zielverzeichnis
// des anderen Fensters wirklich sieht (gleicher Name kann auf mehrere
// Rechner verteilen): Prüfdatei über das Zielfenster anlegen, über die
// Quellverbindung suchen (wie renameReachesTarget).
//
// @date   2026-12-07 13:20
func (pc *directPrecheck) probeSameTarget() {
	probe := tempProbeName(path.Join(pc.in.dstDir, "x"))
	w, err := pc.in.dst.CreateExclusive(probe)
	if err != nil {
		pc.fail(&pc.facts.reach, "Prüfdatei: "+err.Error())
		return
	}
	w.Close()
	defer pc.in.dst.Remove(probe)
	if _, err := pc.server.Lstat(probe); err != nil {
		pc.fail(&pc.facts.reach, "Zielverzeichnis von der Quelle aus nicht sichtbar")
		return
	}
	pc.facts.reach = checkOK
}

// runDirectProbe führt eine Versionsprüfung aus und wertet sie aus.
//
// @param ctx - Frist
// @param s - Server
// @param command - fester Prüfbefehl
// @return directProbe - Ergebnis (bei Fehler leer = kein Linux)
// @return error - Fehler des Befehls (nur fürs Log)
// @date   2026-12-07 13:20
func runDirectProbe(ctx context.Context, s directServer, command string) (directProbe, error) {
	out := &cappedBuffer{limit: directMaxProbeOutput}
	if err := s.directRun(ctx, command, nil, directRunOptions{stdout: out}); err != nil {
		return directProbe{}, err
	}
	return parseDirectProbe(out.String()), nil
}

// formatVersion schreibt eine Version als "a.b.c".
//
// @param v - Teile
// @return string - Text
// @date   2026-12-07 13:20
func formatVersion(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ".")
}

// directStderrSummary kürzt stderr von ssh fürs Log auf die letzte
// aussagekräftige Zeile (z. B. "Host key verification failed."); Banner-
// Zeilen aus "@" und Leerzeilen zählen nicht. Bereinigt wird beim Loggen.
//
// @param s - stderr (nicht vertrauenswürdig, schon gekappt)
// @return string - eine Zeile oder ""
// @date   2026-12-07 14:05
func directStderrSummary(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" && !strings.HasPrefix(line, "@") {
			return line
		}
	}
	return ""
}

// directExitText beschreibt das Ende eines Befehls fürs Log (Exit-Code oder
// Signal; der Text des Fehlers wird bereinigt).
//
// @param err - Ergebnis von directRun
// @return string - Text
// @date   2026-12-07 13:20
func directExitText(err error) string {
	var exitErr *ssh.ExitError
	switch {
	case err == nil:
		return "Exit 0"
	case errors.As(err, &exitErr) && exitErr.Signal() != "":
		return "Signal " + bulkLogText(exitErr.Signal())
	case errors.As(err, &exitErr) && exitErr.ExitStatus() == directExitConfig:
		return "ssh -G lehnte die ssh_config ab (Exit 94)"
	case errors.As(err, &exitErr):
		return fmt.Sprintf("Exit %d", exitErr.ExitStatus())
	}
	return bulkLogText(err.Error())
}
