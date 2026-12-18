// Paket main - Local Port Forwarding (Tunnel) für ssh-easy
//
// Ein Tunnel lauscht auf 127.0.0.1:<lokaler Port> und leitet jede
// Verbindung über die SSH-Verbindung an 127.0.0.1:<Zielport> auf dem
// Server weiter (wie "ssh -L").
//
// Wichtig seit Build 97 - Halbschluss weiterreichen wie OpenSSH:
// Schließt das Ziel auf dem Server seine Seite (z. B. nginx nach Ablauf
// von keepalive_timeout), schickt sshd ein EOF über den Kanal. Dieses EOF
// muss als FIN beim lokalen Programm (Browser) ankommen. Früher blieb die
// lokale Verbindung offen; der Browser hielt die tote Keep-Alive-Verbindung
// für lebendig, schickte später eine Anfrage hinein und wartete ewig
// ("pending"). Umgekehrt wird ein EOF vom lokalen Programm als Kanal-EOF
// an den Server weitergegeben.
//
// @author Kurt Ingwer
// @date   2026-12-18 15:11
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// tunnelDialTimeout - so lange darf das Öffnen des Kanals zum Ziel auf
// dem Server dauern, wenn in dieser Zeit kein Lebenszeichen der Leitung
// kommt. Hängt die SSH-Verbindung (Netz weg, Keepalive hat es noch nicht
// bemerkt), bekommt das lokale Programm nach dieser Frist ein sauberes
// Verbindungsende statt eines ewigen Wartens.
// Die Frist verlängert sich um jeweils tunnelDialTimeout, solange die
// Leitung lebt (siehe tunnelForwarder.dialWithGrace), höchstens bis
// tunnelDialMaxWait. Variablen statt Konstanten, damit Tests die Fristen
// verkürzen können; startTunnelWithDialer kopiert sie (keine Lesezugriffe
// aus laufenden Goroutinen).
var tunnelDialTimeout = 10 * time.Second

// tunnelDialMaxWait - Obergrenze für das Öffnen eines Kanals, auch wenn
// die Leitung lebt. Hintergrund (Review Build 97): Die Bestätigung des
// Servers steht hinter bis zu 2 MiB Fensterdaten je laufendem Kanal; bei
// 1 Mbit/s sind das über 16 s. Ohne Verlängerung brachen parallele
// Browser-Anfragen neben einem Download nach 10 s ab.
var tunnelDialMaxWait = 60 * time.Second

const (
	// tunnelErrorLogInterval - höchstens eine Logzeile je Tunnel und
	// Fehlerart in diesem Abstand (ein Browser öffnet viele Verbindungen;
	// ohne Drosselung liefe das Log bei einem toten Ziel voll).
	tunnelErrorLogInterval = 30 * time.Second
	// tunnelAcceptRetryMax - längste Pause nach einem vorübergehenden
	// Accept-Fehler (z. B. zu viele offene Dateien, EMFILE).
	tunnelAcceptRetryMax = time.Second
	// tunnelLogTextMax - so viele Bytes eines Fehlertextes kommen ins Log
	tunnelLogTextMax = 200
)

// tunnelDialFunc öffnet die Verbindung zum Ziel auf dem Server.
// Im Programm ist das (*ssh.Client).DialContext; Tests setzen eine
// Attrappe ein.
type tunnelDialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// errHalfCloseUnsupported meldet: Das Ziel kann nur ganz geschlossen
// werden (kein CloseWrite). Dann werden beide Seiten geschlossen.
var errHalfCloseUnsupported = errors.New("Halbschluss nicht möglich")

// halfCloser ist jede Verbindung, die nur ihre Senderichtung beenden kann:
// *net.TCPConn (FIN) und der SSH-Kanal aus client.Dial (Kanal-EOF).
type halfCloser interface {
	CloseWrite() error
}

// startTunnel startet einen einzelnen Local-Port-Forwarding-Tunnel.
// Lauscht nur auf 127.0.0.1:localPort (nie 0.0.0.0) und leitet jede
// Verbindung über den SSH-Client an 127.0.0.1:remotePort des Servers.
// Endet ctx, wird der Listener geschlossen und alle offenen
// Tunnelverbindungen werden beendet.
//
// @param ctx - Kontext zum Beenden des Tunnels
// @param client - Aktiver SSH-Client
// @param tunnel - Tunnel-Konfiguration
// @param logger - Log für gedrosselte Fehlerzeilen (nil = kein Log)
// @return net.Listener - Der lokale Listener
// @return error - Fehler beim Starten
// @date   2026-12-18 14:10
func startTunnel(ctx context.Context, client *ssh.Client, tunnel TunnelConfig, logger *Logger) (net.Listener, error) {
	if client == nil {
		return nil, fmt.Errorf("Port %d: keine SSH-Verbindung", tunnel.LocalPort)
	}
	return startTunnelWithDialer(ctx, client.DialContext, tunnel, logger)
}

// startTunnelWithDialer ist startTunnel mit austauschbarem Kanal-Öffner
// (Naht für Tests).
//
// @param ctx - Kontext zum Beenden des Tunnels
// @param dial - öffnet die Verbindung zum Ziel auf dem Server
// @param tunnel - Tunnel-Konfiguration
// @param logger - Log für gedrosselte Fehlerzeilen (nil = kein Log)
// @return net.Listener - Der lokale Listener
// @return error - Fehler beim Starten
// @date   2026-12-18 14:10
func startTunnelWithDialer(ctx context.Context, dial tunnelDialFunc, tunnel TunnelConfig, logger *Logger) (net.Listener, error) {
	// Lokalen Listener auf 127.0.0.1 starten (nie auf 0.0.0.0!)
	localAddr := fmt.Sprintf("127.0.0.1:%d", tunnel.LocalPort)
	listener, err := net.Listen("tcp", localAddr)
	if err != nil {
		return nil, fmt.Errorf("Port %d konnte nicht geöffnet werden: %w", tunnel.LocalPort, err)
	}

	// Ziel auf dem Server (immer dessen 127.0.0.1)
	remoteAddr := fmt.Sprintf("127.0.0.1:%d", tunnel.RemotePort)

	// Endet der Kontext, Listener schließen: Accept kehrt dann sofort
	// zurück (früher wirkte ctx.Done erst nach dem nächsten Accept)
	context.AfterFunc(ctx, func() { listener.Close() })

	t := &tunnelForwarder{
		ctx:         ctx,
		dial:        dial,
		remoteAddr:  remoteAddr,
		localPort:   tunnel.LocalPort,
		logger:      logger,
		lastLog:     make(map[string]time.Time),
		dialTimeout: tunnelDialTimeout,
		dialMaxWait: tunnelDialMaxWait,
		activity:    linkActivityFrom(ctx),
	}
	go t.acceptLoop(listener)
	return listener, nil
}

// tunnelForwarder hält den Zustand EINES Tunnels: Ziel, Kontext und die
// Drosselung der Logzeilen.
type tunnelForwarder struct {
	// ctx endet beim Trennen oder Reconnect der Verbindung
	ctx context.Context
	// dial öffnet die Verbindung zum Ziel auf dem Server
	dial tunnelDialFunc
	// remoteAddr - Ziel auf dem Server ("127.0.0.1:<Port>")
	remoteAddr string
	// localPort - nur für Logzeilen
	localPort int
	// logger - nil = kein Log
	logger *Logger
	// dialTimeout / dialMaxWait - Kopien von tunnelDialTimeout und
	// tunnelDialMaxWait beim Start (0 = aktuelle Paketwerte)
	dialTimeout time.Duration
	dialMaxWait time.Duration
	// activity - Lebenszeichen der SSH-Leitung (nil = keine Verlängerung)
	activity *linkActivity
	// logMu schützt lastLog und suppressed
	logMu sync.Mutex
	// lastLog - Zeitpunkt der letzten Logzeile je Fehlerart
	lastLog map[string]time.Time
	// suppressed - seitdem unterdrückte Zeilen je Fehlerart
	suppressed map[string]int
}

// acceptLoop nimmt lokale Verbindungen an, bis der Listener geschlossen
// wird. Vorübergehende Fehler (z. B. EMFILE) beenden den Tunnel nicht
// mehr still: kurz warten (5 ms, verdoppelnd bis 1 s) und weitermachen.
//
// @param listener - lokaler Listener des Tunnels
// @date   2026-12-18 14:10
func (t *tunnelForwarder) acceptLoop(listener net.Listener) {
	var delay time.Duration
	for {
		localConn, err := listener.Accept()
		if err != nil {
			// Geschlossen (Trennen, Reconnect) oder Kontext beendet: Schluss
			if errors.Is(err, net.ErrClosed) || t.ctx.Err() != nil {
				return
			}
			delay = nextAcceptDelay(delay)
			t.logThrottled("accept", "Tunnel localhost:%d: Annahme fehlgeschlagen, neuer Versuch: %s",
				t.localPort, cleanLogText(err.Error()))
			select {
			case <-time.After(delay):
			case <-t.ctx.Done():
				return
			}
			continue
		}
		delay = 0
		go t.handle(localConn)
	}
}

// nextAcceptDelay liefert die nächste Wartezeit nach einem Accept-Fehler:
// 5 ms, dann jeweils doppelt so lang, höchstens tunnelAcceptRetryMax.
//
// @param current - bisherige Wartezeit (0 = erster Fehler)
// @return time.Duration - nächste Wartezeit
// @date   2026-12-18 14:10
func nextAcceptDelay(current time.Duration) time.Duration {
	if current <= 0 {
		return 5 * time.Millisecond
	}
	next := current * 2
	if next > tunnelAcceptRetryMax {
		next = tunnelAcceptRetryMax
	}
	return next
}

// dialWithGrace öffnet den Kanal zum Ziel mit mitwachsender Frist:
// Nach jeweils dialTimeout ohne Antwort wird abgebrochen - außer die
// Leitung lebt nachweislich (seit der letzten Prüfung Bytes empfangen oder
// mehr als keepaliveSendProofBytes fertig gesendet, gleiche Regel wie
// beim Keepalive). Dann verlängert sich die Frist um dialTimeout,
// insgesamt höchstens bis dialMaxWait.
//
// @return net.Conn - Kanal zum Ziel
// @return error - Fehler, Abbruch oder Fristablauf
// @date   2026-12-18 15:11
func (t *tunnelForwarder) dialWithGrace() (net.Conn, error) {
	step := t.dialTimeout
	if step <= 0 {
		step = tunnelDialTimeout
	}
	maxWait := t.dialMaxWait
	if maxWait < step {
		maxWait = step
	}

	// Harte Obergrenze als Frist im Kontext; der Wächter bricht früher ab,
	// wenn eine Frist ohne Lebenszeichen verstreicht
	dialCtx, cancel := context.WithTimeout(t.ctx, maxWait)
	defer cancel()
	finished := make(chan struct{})
	defer close(finished)

	// Wächter: prüft nach jeder Frist, ob die Leitung lebt
	go func() {
		start := time.Now()
		readMark := t.activity.now()
		writeMark := t.activity.writtenBytes()
		timer := time.NewTimer(step)
		defer timer.Stop()
		for {
			select {
			case <-finished:
				return
			case <-timer.C:
				alive := t.activity.seenSince(readMark) ||
					t.activity.writtenBytes()-writeMark > keepaliveSendProofBytes
				remaining := maxWait - time.Since(start)
				if !alive || remaining <= 0 {
					cancel()
					return
				}
				readMark = t.activity.now()
				writeMark = t.activity.writtenBytes()
				timer.Reset(min(step, remaining))
			}
		}
	}()

	return t.dial(dialCtx, "tcp", t.remoteAddr)
}

// handle verbindet eine angenommene lokale Verbindung mit dem Ziel.
// Das Öffnen des Kanals hat eine mitwachsende Frist (dialWithGrace);
// scheitert es, wird die lokale Verbindung sofort geschlossen, damit das
// lokale Programm nicht wartet.
//
// @param localConn - angenommene lokale Verbindung
// @date   2026-12-18 15:11
func (t *tunnelForwarder) handle(localConn net.Conn) {
	remoteConn, err := t.dialWithGrace()
	if err != nil {
		localConn.Close()
		if t.ctx.Err() == nil {
			// Fehlertext kann vom Server stammen: bereinigt ins Log
			t.logThrottled("dial", "Tunnel localhost:%d -> remote:%s: Verbindung zum Ziel fehlgeschlagen: %s",
				t.localPort, t.remoteAddr, cleanLogText(err.Error()))
		}
		return
	}
	pipeTunnel(t.ctx, localConn, remoteConn)
}

// pipeTunnel leitet Daten in beide Richtungen weiter, bis beide Richtungen
// beendet sind. Regeln (wie OpenSSH "ssh -L"):
//   - Sauberes EOF einer Seite wird als Halbschluss (CloseWrite) an die
//     andere Seite weitergegeben; die Gegenrichtung läuft weiter, damit
//     z. B. ein Upload nach dem Server-EOF nicht abgeschnitten wird.
//   - Ein Fehler in einer Richtung (Verbindung zurückgesetzt, Kanal zu)
//     oder ein unmöglicher Halbschluss schließt sofort BEIDE Seiten.
//   - Endet ctx (Trennen, Reconnect), werden beide Seiten geschlossen.
//
// Eine Nachfrist nach dem Server-EOF gibt es bewusst nicht: Browser und
// andere HTTP-Programme schließen nach dem FIN selbst; eine Frist würde
// lange Uploads in halb geschlossenen Verbindungen abschneiden. Spätestens
// beim Trennen oder Reconnect räumt ctx alles ab.
//
// @param ctx - Kontext des Tunnels
// @param localConn - Verbindung zum lokalen Programm
// @param remoteConn - Kanal zum Ziel auf dem Server
// @date   2026-12-18 14:10
func pipeTunnel(ctx context.Context, localConn, remoteConn net.Conn) {
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			localConn.Close()
			remoteConn.Close()
		})
	}
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()

	results := make(chan error, 2)
	// lokal -> Server
	go func() { results <- forwardHalf(remoteConn, localConn) }()
	// Server -> lokal
	go func() { results <- forwardHalf(localConn, remoteConn) }()

	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			// Sicherheitsnetz gegen halboffene Leichen: Fehler -> alles zu.
			// Die andere Richtung endet dadurch ebenfalls sofort.
			closeBoth()
		}
	}
	closeBoth()
}

// forwardHalf kopiert eine Richtung und reicht ein sauberes EOF der Quelle
// als Halbschluss an das Ziel weiter.
//
// @param dst - Ziel dieser Richtung
// @param src - Quelle dieser Richtung
// @return error - nil bei sauberem EOF mit gelungenem Halbschluss; sonst
//
//	der Kopier- oder Halbschlussfehler (errHalfCloseUnsupported, wenn das
//	Ziel kein CloseWrite kennt)
//
// @date   2026-12-18 14:10
func forwardHalf(dst, src net.Conn) error {
	if _, err := io.Copy(dst, src); err != nil {
		return err
	}
	hc, ok := dst.(halfCloser)
	if !ok {
		return errHalfCloseUnsupported
	}
	return hc.CloseWrite()
}

// logThrottled schreibt höchstens eine Zeile je Fehlerart und
// tunnelErrorLogInterval; unterdrückte Zeilen werden in der nächsten
// Zeile mitgezählt. Nie eine Zeile pro Verbindung.
//
// @param kind - Fehlerart ("dial", "accept")
// @param format - Format wie fmt.Sprintf
// @param args - Argumente
// @date   2026-12-18 14:10
func (t *tunnelForwarder) logThrottled(kind, format string, args ...interface{}) {
	if t.logger == nil {
		return
	}
	now := time.Now()
	t.logMu.Lock()
	last, seen := t.lastLog[kind]
	if seen && now.Sub(last) < tunnelErrorLogInterval {
		if t.suppressed == nil {
			t.suppressed = make(map[string]int)
		}
		t.suppressed[kind]++
		t.logMu.Unlock()
		return
	}
	t.lastLog[kind] = now
	skipped := t.suppressed[kind]
	delete(t.suppressed, kind)
	t.logMu.Unlock()

	msg := fmt.Sprintf(format, args...)
	if skipped > 0 {
		msg += fmt.Sprintf(" (%d weitere seit der letzten Meldung)", skipped)
	}
	t.logger.Warn("%s", msg)
}

// cleanLogText macht einen fremden Fehlertext (z. B. vom Server)
// logtauglich: Steuer- und Formatzeichen werden als Escape geschrieben
// (keine Zeilenumbrüche oder Terminal-Sequenzen im Log), Länge begrenzt.
//
// @param s - Fehlertext
// @return string - bereinigter Text in Anführungszeichen
// @date   2026-12-18 14:10
func cleanLogText(s string) string {
	if len(s) > tunnelLogTextMax {
		// Auf eine UTF-8-Zeichengrenze zurückgehen
		cut := tunnelLogTextMax
		for cut > 0 && s[cut]&0xC0 == 0x80 {
			cut--
		}
		s = s[:cut] + "..."
	}
	// %+q: nur druckbares ASCII, alles andere als \uXXXX/\xNN
	return fmt.Sprintf("%+q", s)
}
