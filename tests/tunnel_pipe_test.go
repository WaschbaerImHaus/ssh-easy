// Paket main - Tests für pipeTunnel: Halbschluss, Fehler, Abbruch (Build 97)
//
// Hintergrund (Feldfehler): Ein Browser griff über einen ssh-easy-Tunnel auf
// nginx zu. Nach Ablauf des keepalive_timeout schloss nginx seine Seite; sshd
// schickte ein EOF über den Kanal. ssh-easy reichte es nicht als FIN an den
// Browser weiter, der hielt die tote Verbindung für lebendig, schrieb eine
// Anfrage hinein und wartete ewig ("pending").
//
// Diese Tests prüfen die Regeln von pipeTunnel (wie "ssh -L"):
//   - sauberes EOF = Halbschluss (CloseWrite) an die Gegenseite,
//     die Gegenrichtung läuft weiter,
//   - Fehler oder unmöglicher Halbschluss = BEIDE Seiten zu,
//   - Ende des Kontexts = BEIDE Seiten zu.
//
// @author Kurt Ingwer
// @date   2026-12-18 14:25
package main

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"testing"
	"time"
)

// tnRunPipe startet pipeTunnel in einer Goroutine; der Kanal wird geschlossen,
// sobald pipeTunnel zurückkehrt.
//
// @param ctx - Kontext des Tunnels
// @param local - Seite zum lokalen Programm
// @param remote - Seite zum Ziel
// @return chan struct{} - wird bei Rückkehr geschlossen
// @date   2026-12-18 14:25
func tnRunPipe(ctx context.Context, local, remote net.Conn) chan struct{} {
	done := make(chan struct{})
	go func() {
		pipeTunnel(ctx, local, remote)
		close(done)
	}()
	return done
}

// tnExpectDone prüft, dass pipeTunnel innerhalb der Frist endet.
//
// @param t - Test
// @param done - Kanal aus tnRunPipe
// @param what - Beschreibung für die Fehlermeldung
// @date   2026-12-18 14:25
func tnExpectDone(t *testing.T, done chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("pipeTunnel endet nicht: %s", what)
	}
}

// TestTunnelPipeServerHalfCloseReachesLocalAndUploadContinues prüft Fall 1
// (Kernfehler): Das Ziel schickt eine Antwort und macht CloseWrite. Lokal
// müssen Antwort UND EOF ankommen (sonst hält der Browser die tote
// Verbindung für lebendig). Danach muss ein Upload von 1 MiB vollständig
// durchlaufen: Der Halbschluss darf die Gegenrichtung nicht abschneiden.
func TestTunnelPipeServerHalfCloseReachesLocalAndUploadContinues(t *testing.T) {
	app, local := tnTCPPair(t)
	remote, target := tnTCPPair(t)
	done := tnRunPipe(context.Background(), local, remote)

	target.Write([]byte("antwort"))
	target.CloseWrite()
	got, closed, err := tnReadEnd(app, 3*time.Second)
	if got != "antwort" || !closed || err != nil {
		t.Fatalf("lokal: Daten %q, beendet=%v, err=%v (erwartet: antwort und sauberes EOF)", got, closed, err)
	}

	payload := bytes.Repeat([]byte("u"), 1<<20)
	go func() {
		app.Write(payload)
		app.CloseWrite()
	}()
	up, closed, err := tnReadEnd(target, 10*time.Second)
	if len(up) != len(payload) || !closed || err != nil {
		t.Fatalf("Upload nach Server-EOF: %d von %d Bytes, beendet=%v, err=%v", len(up), len(payload), closed, err)
	}
	tnExpectDone(t, done, "nach beidseitigem EOF")
}

// TestTunnelPipeLocalHalfCloseReachesTargetAndLateAnswerArrives prüft Fall 2:
// Das lokale CloseWrite (Programm ist fertig mit Senden) kommt beim Ziel als
// EOF an, und eine späte Antwort des Ziels kommt danach noch lokal an
// (Anfrage-Ende darf die Antwort nicht abschneiden).
func TestTunnelPipeLocalHalfCloseReachesTargetAndLateAnswerArrives(t *testing.T) {
	app, local := tnTCPPair(t)
	remote, target := tnTCPPair(t)
	done := tnRunPipe(context.Background(), local, remote)

	app.Write([]byte("anfrage"))
	app.CloseWrite()
	got, closed, err := tnReadEnd(target, 3*time.Second)
	if got != "anfrage" || !closed || err != nil {
		t.Fatalf("Ziel: Daten %q, beendet=%v, err=%v (erwartet: anfrage und sauberes EOF)", got, closed, err)
	}

	time.Sleep(100 * time.Millisecond)
	target.Write([]byte("späte antwort"))
	target.CloseWrite()
	got, closed, err = tnReadEnd(app, 3*time.Second)
	if got != "späte antwort" || !closed || err != nil {
		t.Fatalf("lokal: Daten %q, beendet=%v, err=%v", got, closed, err)
	}
	tnExpectDone(t, done, "nach beidseitigem EOF")
}

// TestTunnelPipeNoCloseWriteClosesBothSides prüft Fall 3: Kann das Ziel nur
// ganz geschlossen werden (kein CloseWrite), muss ein lokales EOF beide Seiten
// schließen. Sonst bliebe eine halboffene Leiche zurück.
func TestTunnelPipeNoCloseWriteClosesBothSides(t *testing.T) {
	app, local := tnTCPPair(t)
	remote, target := tnTCPPair(t)
	done := tnRunPipe(context.Background(), local, tnNoHalfClose{remote})

	app.Write([]byte("x"))
	app.CloseWrite()
	got, closed, err := tnReadEnd(target, 3*time.Second)
	if got != "x" || !closed || err != nil {
		t.Fatalf("Ziel sieht kein Ende: Daten %q, beendet=%v, err=%v", got, closed, err)
	}
	if _, closed, err := tnReadEnd(app, 3*time.Second); !closed {
		t.Fatalf("lokale Seite blieb offen: err=%v", err)
	}
	tnExpectDone(t, done, "ohne CloseWrite")
}

// TestTunnelPipeNoCloseWriteOnLocalSideClosesBothSides ist die Spiegelprobe
// zu Fall 3: Auch wenn die LOKALE Seite keinen Halbschluss kann, muss ein
// EOF des Ziels beide Seiten schließen.
func TestTunnelPipeNoCloseWriteOnLocalSideClosesBothSides(t *testing.T) {
	app, local := tnTCPPair(t)
	remote, target := tnTCPPair(t)
	done := tnRunPipe(context.Background(), tnNoHalfClose{local}, remote)

	target.Write([]byte("y"))
	target.CloseWrite()
	got, closed, err := tnReadEnd(app, 3*time.Second)
	if got != "y" || !closed || err != nil {
		t.Fatalf("lokal sieht kein Ende: Daten %q, beendet=%v, err=%v", got, closed, err)
	}
	if _, closed, err := tnReadEnd(target, 3*time.Second); !closed {
		t.Fatalf("Ziel blieb offen: err=%v", err)
	}
	tnExpectDone(t, done, "ohne CloseWrite lokal")
}

// TestTunnelPipeResetOnLocalSideClosesBothSides prüft Fall 4a: Setzt das
// lokale Programm die Verbindung zurück (RST per SetLinger(0), z. B. Browser
// bricht ab), muss auch das Ziel sofort zu sein und pipeTunnel enden. Ein
// Fehler, der nur eine Seite schlösse, ließe die andere Richtung ewig lesen.
func TestTunnelPipeResetOnLocalSideClosesBothSides(t *testing.T) {
	app, local := tnTCPPair(t)
	remote, target := tnTCPPair(t)
	done := tnRunPipe(context.Background(), local, remote)

	app.Write([]byte("x"))
	time.Sleep(50 * time.Millisecond)
	app.SetLinger(0)
	app.Close()

	if _, closed, err := tnReadEnd(target, 3*time.Second); !closed {
		t.Fatalf("Ziel blieb nach RST der lokalen Seite offen: err=%v", err)
	}
	tnExpectDone(t, done, "nach RST lokal")
}

// TestTunnelPipeResetOnTargetSideClosesBothSides prüft Fall 4b (Gegenrichtung):
// Setzt das Ziel die Verbindung zurück, muss die lokale Seite sofort zu sein.
// Zusammen mit 4a erwischt das einen Fehler, der nur eine bestimmte Seite
// schließt.
func TestTunnelPipeResetOnTargetSideClosesBothSides(t *testing.T) {
	app, local := tnTCPPair(t)
	remote, target := tnTCPPair(t)
	done := tnRunPipe(context.Background(), local, remote)

	target.Write([]byte("y"))
	time.Sleep(50 * time.Millisecond)
	target.SetLinger(0)
	target.Close()

	if _, closed, err := tnReadEnd(app, 3*time.Second); !closed {
		t.Fatalf("lokale Seite blieb nach RST des Ziels offen: err=%v", err)
	}
	tnExpectDone(t, done, "nach RST am Ziel")
}

// TestTunnelPipeContextCancelClosesBothSides prüft Fall 5: Endet der Kontext
// (Trennen, Reconnect), werden beide Seiten geschlossen und pipeTunnel endet,
// auch wenn keine Seite Daten schickt.
func TestTunnelPipeContextCancelClosesBothSides(t *testing.T) {
	app, local := tnTCPPair(t)
	remote, target := tnTCPPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := tnRunPipe(ctx, local, remote)

	// Läuft die Leitung vorher wirklich, ohne zu enden?
	select {
	case <-done:
		t.Fatal("pipeTunnel endete ohne Anlass")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()

	if _, closed, err := tnReadEnd(target, 3*time.Second); !closed {
		t.Fatalf("Ziel blieb nach ctx-Ende offen: err=%v", err)
	}
	if _, closed, err := tnReadEnd(app, 3*time.Second); !closed {
		t.Fatalf("lokale Seite blieb nach ctx-Ende offen: err=%v", err)
	}
	tnExpectDone(t, done, "nach ctx-Ende")
}

// TestTunnelPipeAlreadyCancelledContextClosesImmediately prüft einen Randfall
// zu Fall 5: Ist der Kontext schon beendet, bevor pipeTunnel startet (Trennen
// genau zwischen Dial und Weiterleitung), dürfen keine Verbindungen offen
// bleiben.
func TestTunnelPipeAlreadyCancelledContextClosesImmediately(t *testing.T) {
	app, local := tnTCPPair(t)
	remote, target := tnTCPPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := tnRunPipe(ctx, local, remote)

	tnExpectDone(t, done, "mit bereits beendetem Kontext")
	if _, closed, _ := tnReadEnd(app, 2*time.Second); !closed {
		t.Fatal("lokale Seite blieb offen")
	}
	if _, closed, _ := tnReadEnd(target, 2*time.Second); !closed {
		t.Fatal("Ziel blieb offen")
	}
}

// TestTunnelContextCancelClosesListenerAndConnections prüft Fall 5 über den
// echten Tunnel: Nach Ende des Kontexts ist der Listener-Port SOFORT zu (früher
// wirkte ctx.Done erst nach dem nächsten Accept, der Port blieb belegt und ein
// Reconnect scheiterte mit "Port belegt") und eine offene Tunnelverbindung wird
// auf beiden Seiten beendet.
func TestTunnelContextCancelClosesListenerAndConnections(t *testing.T) {
	remote, target := tnTCPPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	_, err := startTunnelWithDialer(ctx, func(context.Context, string, string) (net.Conn, error) {
		return remote, nil
	}, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}

	app, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	// Die Verbindung steht, sobald Daten ankommen
	app.Write([]byte("hallo"))
	buf := make([]byte, 5)
	target.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := target.Read(buf); err != nil || string(buf) != "hallo" {
		t.Fatalf("Weiterleitung steht nicht: %q %v", buf, err)
	}
	target.SetReadDeadline(time.Time{})

	cancel()
	if !tnWaitFor(time.Second, func() bool { return tnPortClosed(port) }) {
		t.Fatal("Listener-Port nach ctx-Ende nicht zu")
	}
	if _, closed, err := tnReadEnd(app, 3*time.Second); !closed {
		t.Fatalf("offene lokale Verbindung blieb nach ctx-Ende bestehen: err=%v", err)
	}
	if _, closed, err := tnReadEnd(target, 3*time.Second); !closed {
		t.Fatalf("Ziel blieb nach ctx-Ende offen: err=%v", err)
	}
}

// TestTunnelListenerBindsLoopbackOnly prüft die Sicherheitsregel: Der Tunnel
// lauscht nur auf 127.0.0.1, nie auf 0.0.0.0 (sonst wäre der Server aus dem
// Netz erreichbar).
func TestTunnelListenerBindsLoopbackOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := startTunnelWithDialer(ctx, func(context.Context, string, string) (net.Conn, error) {
		return nil, net.ErrClosed
	}, TunnelConfig{LocalPort: tnFreePort(t), RemotePort: 1, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		t.Fatalf("Tunnel lauscht nicht nur auf Loopback: %v", ln.Addr())
	}
}

// TestTunnelStartRefusesNilClient prüft einen Randfall: Ohne SSH-Client gibt
// startTunnel einen Fehler zurück (kein Absturz, kein offener Port).
func TestTunnelStartRefusesNilClient(t *testing.T) {
	port := tnFreePort(t)
	ln, err := startTunnel(context.Background(), nil, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, nil)
	if err == nil || ln != nil {
		t.Fatalf("erwartet Fehler ohne Client, bekam %v %v", ln, err)
	}
	if !tnPortClosed(port) {
		t.Fatal("Port ohne Client geöffnet")
	}
}

// TestTunnelStartFailsOnBusyPort prüft: Ist der lokale Port belegt, meldet
// startTunnel den Fehler (die Statusseite zeigt ihn an) statt zu schweigen.
func TestTunnelStartFailsOnBusyPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	ln, err := startTunnelWithDialer(context.Background(), func(context.Context, string, string) (net.Conn, error) {
		return nil, net.ErrClosed
	}, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, nil)
	if err == nil {
		ln.Close()
		t.Fatal("belegter Port ohne Fehler")
	}
}
