// Paket main - Datei-Manager: Exec-Kanal und rsync-Ausgabe der
// Direktübertragung (Build 94, T4)
//
// sftpFS.directRun führt einen festen Befehl des Direktwegs aus
// (filemanager_direct.go): optional mit eingeschränktem Agenten
// (ForwardRestrictedAgent vor dem Start), stdout als Strom (rsync-Fortschritt
// live), stderr gekappt nur fürs Log. Wie execFixed läuft der Kanal in einer
// eigenen Goroutine; Esc (ctx) kehrt sofort zurück. Im Hintergrund geht
// zuerst SIGTERM an den Befehl (rsync löscht dann seine Temp-Dateien selbst,
// auch beim Kopieren auf demselben Server), nach directTermGrace SIGKILL
// und das Schließen des Kanals. OpenSSH stellt Signale per killpg an die
// ganze Prozessgruppe zu (auch an das ssh unter rsync). Ob Signale wirken,
// hat die KILL-Prüfung (probeBulkKill) vorher belegt. Seit 2026-12-08
// (Review Build 94, Fund 3) wiederholt repeatSignal beide Signale, falls
// sshd sie vor dem setsid() des Befehls nicht zustellen konnte, und Esc
// während der Agent-Weiterleitung startet den Befehl gar nicht mehr.
//
// rsyncOutput zerlegt die Ausgabe von rsync --info=progress2,name1 (nicht
// vertrauenswürdig, research/rsync-agent-forwarding.md 3.3): Zeilen enden
// mit "\r" (Fortschritt) oder "\n" (Namen). Zeilen über rsyncMaxLine Bytes
// werden verworfen. Fortschritt: Bytes = alle Ziffern vor dem Prozentwert
// (Trenner und "B"-Suffix egal), xfr#n = übertragene Dateien. Namen nur für
// die Anzeige (gekürzt; bereinigt wird bei der Anzeige mit sanitizeFileName).
//
// @author Kurt Ingwer
// @date   2026-12-08 23:48
package main

import (
	"bytes"
	"context"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// Grenzen der rsync-Ausgabe
const (
	// rsyncMaxLine - längere Zeilen werden verworfen
	rsyncMaxLine = 4096
	// rsyncMaxName - angezeigte Namen höchstens so viele Bytes
	rsyncMaxName = 1024
)

// directRun führt einen festen Befehl des Direktwegs aus (directServer).
// Mit opts.agent wird die Freigabe vor dem Start weitergereicht; lehnt
// sshd ab, kommt ErrAgentForwardingDenied zurück. Ergebnis: nil bei Exit 0
// (stderr zählt NICHT als Fehler, rsync schreibt dort Hinweise),
// *ssh.ExitError bei Exit ungleich 0 oder Signal, context.Cause(ctx) nach
// Abbruch (dann TERM, nach directTermGrace KILL im Hintergrund).
//
// @param ctx - Abbruch bzw. Frist
// @param command - fester Befehlstext
// @param input - stdin (nil = leer)
// @param opts - Agent, Ausgaben, Ende-Meldung
// @return error - siehe oben
// @date   2026-12-07 13:20
func (s *sftpFS) directRun(ctx context.Context, command string, input []byte, opts directRunOptions) error {
	if s.sshClient == nil {
		if opts.onEnd != nil {
			opts.onEnd()
		}
		return errBulkUnsupported
	}
	return runDirectSession(ctx, s.sshClient, command, input, opts)
}

// directKillProbe prüft, ob Signal KILL einen Befehl auf dieser Verbindung
// beendet (directServer; siehe probeBulkKill).
//
// @param ctx - Frist
// @return bool - true = KILL wirkt
// @return string - Zeile fürs Log
// @date   2026-12-07 13:20
func (s *sftpFS) directKillProbe(ctx context.Context) (bool, string) {
	if s.sshClient == nil {
		return false, "keine SSH-Verbindung"
	}
	return s.probeBulkKill(ctx)
}

// runDirectSession ist der Kern von directRun (eigene Funktion, damit die
// Abbruchlogik unabhängig von sftpFS bleibt).
//
// Abbruch (Fix 2026-12-08, Review Build 94, Fund 3):
//   - Kommt Esc, während der Kanal geöffnet oder der Agent weitergereicht
//     wird (ForwardRestrictedAgent ist eine Rundreise), wird der Befehl
//     NICHT mehr gestartet: aborted wird unter mu unmittelbar vor Run
//     geprüft. Früher lief rsync dann trotzdem los, und sein einziges
//     KILL konnte vor setsid() verloren gehen.
//   - TERM und danach KILL gehen über repeatSignal hinaus: TERM, bis sshd
//     die Zustellung bestätigt (höchstens directTermGrace), KILL bis zum
//     Ende (höchstens bulkKillRetryWait(bulkKillProbeWait)); erst dann
//     wird geschlossen. Früher ging ein vor setsid() verlorenes TERM unter,
//     und erst KILL nach 2 s beendete rsync (ohne Aufräumen).
//
// @param ctx - Abbruch bzw. Frist
// @param client - SSH-Verbindung
// @param command - fester Befehlstext
// @param input - stdin
// @param opts - Agent, Ausgaben, Ende-Meldung
// @return error - siehe directRun
// @author Kurt Ingwer
// @date   2026-12-08 23:48
func runDirectSession(ctx context.Context, client *ssh.Client, command string, input []byte, opts directRunOptions) error {
	ended := make(chan struct{})
	if ctx.Err() != nil {
		close(ended)
		if opts.onEnd != nil {
			opts.onEnd()
		}
		return context.Cause(ctx)
	}
	// Werte hier lesen, nicht in der Hintergrund-Goroutine nach Esc: Tests
	// ändern die Variablen, und -race verlangt ein geordnetes Lesen
	term := signalRepeat{first: bulkKillResendFirst, limit: directTermGrace}
	kill := signalRepeat{first: bulkKillResendFirst, limit: bulkKillRetryWait(bulkKillProbeWait), afterDelivery: true}
	var (
		mu      sync.Mutex
		current *ssh.Session
		aborted bool
	)
	done := make(chan error, 1)
	go func() {
		defer func() {
			close(ended)
			if opts.onEnd != nil {
				opts.onEnd()
			}
		}()
		session, err := client.NewSession()
		if err != nil {
			done <- err
			return
		}
		mu.Lock()
		if aborted {
			mu.Unlock()
			session.Close()
			done <- context.Canceled
			return
		}
		// Schon hier merken: Hängt die Agent-Weiterleitung, kann der Abbruch
		// den Kanal schließen
		current = session
		mu.Unlock()
		defer session.Close()
		if opts.agent != nil {
			if err := ForwardRestrictedAgent(client, session, opts.agent); err != nil {
				done <- err
				return
			}
		}
		session.Stdin = bytes.NewReader(input)
		if opts.stdout != nil {
			session.Stdout = opts.stdout
		}
		if opts.stderr != nil {
			session.Stderr = opts.stderr
		}
		// Unmittelbar vor dem Start erneut: Esc während der Weiterleitung
		// heißt "gar nicht starten"
		mu.Lock()
		stop := aborted
		mu.Unlock()
		if stop {
			done <- context.Canceled
			return
		}
		done <- session.Run(command)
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
		// Hintergrund; Esc wartet nie darauf. Endet der Befehl auf TERM,
		// folgt kein KILL
		go func() {
			if repeatSignal(session, ssh.SIGTERM, ended, term) {
				return
			}
			repeatSignal(session, ssh.SIGKILL, ended, kill)
			_ = session.Close()
		}()
	}
	return context.Cause(ctx)
}

// rsyncOutput zerlegt die Standardausgabe von rsync (io.Writer für die
// Sitzung). Darf aus der Goroutine der Sitzung beschrieben werden; die
// Rückrufe laufen dort.
type rsyncOutput struct {
	mu sync.Mutex
	// angefangene Zeile
	line []byte
	// aktuelle Zeile war zu lang: bis zum nächsten Trenner verwerfen
	overflow bool
	// onProgress - Fortschrittszeile: Bytes gesamt, übertragene Dateien
	// (xfr#; -1 = nicht angegeben)
	onProgress func(bytes int64, files int)
	// onName - Name einer gerade begonnenen Datei bzw. eines Verzeichnisses
	onName func(name string)
}

// Write nimmt Ausgabe an und meldet jede vollständige Zeile.
//
// @param b - Daten
// @return int - immer len(b)
// @return error - immer nil
// @date   2026-12-07 13:20
func (o *rsyncOutput) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range b {
		if c == '\r' || c == '\n' {
			if !o.overflow && len(o.line) > 0 {
				o.handleLine(string(o.line))
			}
			o.line = o.line[:0]
			o.overflow = false
			continue
		}
		if o.overflow {
			continue
		}
		if len(o.line) >= rsyncMaxLine {
			o.overflow = true
			o.line = o.line[:0]
			continue
		}
		o.line = append(o.line, c)
	}
	return len(b), nil
}

// handleLine wertet eine Zeile aus (o.mu ist gesperrt).
//
// @param line - Zeile ohne Trenner
// @date   2026-12-07 13:20
func (o *rsyncOutput) handleLine(line string) {
	if n, files, ok := parseRsyncProgress(line); ok {
		if o.onProgress != nil {
			o.onProgress(n, files)
		}
		return
	}
	name, ok := rsyncNameLine(line)
	if ok && o.onName != nil {
		o.onName(name)
	}
}

// parseRsyncProgress erkennt eine Fortschrittszeile von --info=progress2:
// "<Bytes>[B]  <Prozent>%  <Rate>  <Restzeit> [(xfr#n, to-chk=a/b)]". Die
// Bytes dürfen beliebige Tausendertrenner (".", ",", "'") und ein "B" am
// Ende haben; gewertet werden nur die Ziffern (gedeckelt auf MaxInt64).
//
// @param line - Zeile (nicht vertrauenswürdig)
// @return int64 - Bytes gesamt
// @return int - übertragene Dateien (xfr#n), -1 = nicht angegeben
// @return bool - false = keine Fortschrittszeile
// @date   2026-12-07 13:20
func parseRsyncProgress(line string) (int64, int, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0, -1, false
	}
	percent, ok := strings.CutSuffix(fields[1], "%")
	if !ok || percent == "" || !allDigits(percent) {
		return 0, -1, false
	}
	amount := strings.TrimSuffix(fields[0], "B")
	digits := make([]byte, 0, len(amount))
	for i := 0; i < len(amount); i++ {
		c := amount[i]
		switch {
		case c >= '0' && c <= '9':
			digits = append(digits, c)
		case c == '.' || c == ',' || c == '\'':
		default:
			return 0, -1, false
		}
	}
	if len(digits) == 0 {
		return 0, -1, false
	}
	return parseCappedInt(string(digits)), parseRsyncXfr(line), true
}

// parseRsyncXfr liest "xfr#n" aus einer Fortschrittszeile.
//
// @param line - Zeile
// @return int - n (gedeckelt), -1 = nicht vorhanden
// @date   2026-12-07 13:20
func parseRsyncXfr(line string) int {
	_, rest, ok := strings.Cut(line, "xfr#")
	if !ok {
		return -1
	}
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 {
		return -1
	}
	n := parseCappedInt(rest[:i])
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(n)
}

// parseCappedInt liest eine Ziffernfolge, gedeckelt auf MaxInt64.
//
// @param digits - nur Ziffern
// @return int64 - Wert
// @date   2026-12-07 13:20
func parseCappedInt(digits string) int64 {
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return 0
	}
	if len(digits) > 18 {
		return math.MaxInt64
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return math.MaxInt64
	}
	return n
}

// allDigits meldet, ob s nur aus ASCII-Ziffern besteht.
//
// @param s - Text
// @return bool - true = nur Ziffern
// @date   2026-12-07 13:20
func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// rsyncNameLine prüft, ob eine Zeile ein Name von --info=name1 ist, und
// kürzt ihn für die Anzeige. Meldungen von rsync selbst ("rsync: …",
// "rsync error: …", "rsync warning: …") und leere Zeilen sind keine Namen.
// Ein "/" am Ende (Verzeichnis) wird entfernt.
//
// @param line - Zeile (nicht vertrauenswürdig)
// @return string - Name (gekürzt, gültiges UTF-8 nicht garantiert)
// @return bool - false = kein Name
// @date   2026-12-07 13:20
func rsyncNameLine(line string) (string, bool) {
	if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "rsync:") ||
		strings.HasPrefix(line, "rsync error:") || strings.HasPrefix(line, "rsync warning:") {
		return "", false
	}
	name := strings.TrimSuffix(line, "/")
	if len(name) > rsyncMaxName {
		cut := rsyncMaxName
		// Nicht mitten in einem UTF-8-Zeichen schneiden
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = name[:cut] + "…"
	}
	return name, name != ""
}

// io.Writer-Prüfung zur Übersetzungszeit
var _ io.Writer = (*rsyncOutput)(nil)
