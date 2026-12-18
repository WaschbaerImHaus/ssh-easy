// Paket main - Tests: Reconnect darf getrennte Verbindungen nicht wiederbeleben
// (Build 97)
//
// Hintergrund: reconnect wählt bis zu 5 Mal mit je 3 s Pause. Trennt der
// Nutzer währenddessen (oder trennt und verbindet neu), darf das Ergebnis des
// alten Reconnects nicht übernommen werden. Sonst blieben die Tunnel-Ports der
// verwaisten Verbindung belegt, ein getrennter Eintrag stünde wieder in der
// Liste, oder ein neu aufgebauter Eintrag würde überschrieben.
//
// Die Tests rufen reconnect direkt auf und halten das Wählen über die Naht
// SSHManager.dialTCP an. Jeder Test dauert wegen ReconnectDelay (Konstante,
// 3 s) mindestens 3 s.
//
// @author Kurt Ingwer
// @date   2026-12-18 15:05
package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tnDialGate zählt Wähl-Aufrufe des Managers. Der erste Aufruf meldet sich
// (entered) und wartet auf release ODER auf das Ende seines Kontexts (wie ein
// echter net.Dialer: Seit dem Review bricht Disconnect das Wählen ab); alle
// weiteren laufen sofort durch.
type tnDialGate struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
	// gateFirst - false = nie anhalten, nur zählen
	gateFirst bool
}

// newTnDialGate baut ein Tor; gateFirst steuert, ob der erste Aufruf wartet.
func newTnDialGate(gateFirst bool) *tnDialGate {
	return &tnDialGate{entered: make(chan struct{}), release: make(chan struct{}), gateFirst: gateFirst}
}

// dial ist die Naht für SSHManager.dialTCP.
func (g *tnDialGate) dial(ctx context.Context, network, address string) (net.Conn, error) {
	n := g.calls.Add(1)
	if n == 1 && g.gateFirst {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// tnInstallGate setzt das Tor als dialTCP des Managers (unter der Sperre,
// damit der Race-Detektor die Reihenfolge zum Reconnect-Lauf sieht).
func tnInstallGate(m *SSHManager, g *tnDialGate) {
	m.mu.Lock()
	m.dialTCP = g.dial
	m.mu.Unlock()
}

// tnStartReconnect startet reconnect in einer Goroutine und meldet das Ende.
func tnStartReconnect(m *SSHManager, id string) chan struct{} {
	done := make(chan struct{})
	go func() {
		m.reconnect(id)
		close(done)
	}()
	return done
}

// tnWaitClosed wartet auf das Ende eines Kanals.
func tnWaitClosed(t *testing.T, ch chan struct{}, d time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatalf("Zeitüberschreitung: %s", what)
	}
}

// TestSSHReconnectDiscardsResultAfterDisconnect prüft Fall 13: Trennt der
// Nutzer, während der Reconnect gerade wählt, darf die neue Verbindung nicht
// übernommen werden. Erwartet: Der Tunnel-Port ist zu, es gibt keinen neuen
// Eintrag, der Manager gilt als getrennt. Ohne die Prüfung blieb die
// verwaiste Verbindung samt Tunnel-Listener bis zum Programmende offen.
func TestSSHReconnectDiscardsResultAfterDisconnect(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	port := tnFreePort(t)
	conn.Tunnels = []TunnelConfig{{LocalPort: port, RemotePort: 9, Enabled: true}}
	defer m.Shutdown()
	if _, err := m.ConnectAuto(conn); err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)
	if tnPortClosed(port) {
		t.Fatal("Ausgangslage: Tunnel-Port nicht offen")
	}

	gate := newTnDialGate(true)
	tnInstallGate(m, gate)
	done := tnStartReconnect(m, conn.ID)
	tnWaitClosed(t, gate.entered, 10*time.Second, "Reconnect wählt nicht")

	// Der Nutzer trennt mitten im Wählen
	m.Disconnect(conn.ID)
	close(gate.release)
	tnWaitClosed(t, done, 15*time.Second, "reconnect kehrt nicht zurück")

	if !tnWaitFor(2*time.Second, func() bool { return tnPortClosed(port) }) {
		t.Fatal("verworfene Reconnect-Verbindung hält den Tunnel-Port offen")
	}
	if _, ok := m.GetStatus(conn.ID); ok {
		t.Fatal("getrennter Eintrag ist durch den Reconnect wieder da")
	}
	if m.IsConnected(conn.ID) {
		t.Fatal("getrennte Verbindung gilt als verbunden")
	}
	// Disconnect bricht den Verbindungsaufbau des Reconnects sofort ab
	// (Review Build 97): Es gibt nur die Erstanmeldung, keine zweite
	// (verwaiste) Verbindung. Port zu und kein Eintrag stehen oben.
	time.Sleep(300 * time.Millisecond)
	if n := srv.accepted.Load(); n != 1 {
		t.Fatalf("Server sah %d Anmeldungen, erwartet genau 1 (die Erstanmeldung)", n)
	}
}

// TestSSHReconnectDoesNotDialAfterDisconnectDuringWait prüft einen Randfall
// zu Fall 13: Trennt der Nutzer WÄHREND der Wartezeit zwischen zwei
// Versuchen, wird gar nicht erst gewählt (kein unnötiger Verbindungsaufbau
// zu einem Server, den der Nutzer verlassen hat).
func TestSSHReconnectDoesNotDialAfterDisconnectDuringWait(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	port := tnFreePort(t)
	conn.Tunnels = []TunnelConfig{{LocalPort: port, RemotePort: 9, Enabled: true}}
	defer m.Shutdown()
	if _, err := m.ConnectAuto(conn); err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)

	gate := newTnDialGate(false)
	tnInstallGate(m, gate)
	done := tnStartReconnect(m, conn.ID)
	time.Sleep(300 * time.Millisecond) // reconnect steckt jetzt in der Wartezeit
	m.Disconnect(conn.ID)
	tnWaitClosed(t, done, 15*time.Second, "reconnect kehrt nicht zurück")

	if n := gate.calls.Load(); n != 0 {
		t.Fatalf("nach dem Trennen wurde noch %d Mal gewählt", n)
	}
	if _, ok := m.GetStatus(conn.ID); ok {
		t.Fatal("getrennter Eintrag ist wieder da")
	}
	if !tnPortClosed(port) {
		t.Fatal("Tunnel-Port nach Trennen offen")
	}
	if n := srv.accepted.Load(); n != 1 {
		t.Fatalf("Server sah %d Anmeldungen, erwartet nur die erste", n)
	}
}

// TestSSHReconnectDoesNotOverwriteNewerConnection prüft: Trennt der Nutzer
// während des Wählens UND verbindet sofort neu (gleiche ID, anderer Eintrag),
// darf der alte Reconnect den neuen Eintrag nicht überschreiben. Die neue
// Verbindung bleibt unverändert im Manager, ihr Tunnel läuft weiter, die
// verwaiste wird geschlossen.
func TestSSHReconnectDoesNotOverwriteNewerConnection(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	port := tnFreePort(t)
	conn.Tunnels = []TunnelConfig{{LocalPort: port, RemotePort: 9, Enabled: true}}
	defer m.Shutdown()
	if _, err := m.ConnectAuto(conn); err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)

	gate := newTnDialGate(true)
	tnInstallGate(m, gate)
	done := tnStartReconnect(m, conn.ID)
	tnWaitClosed(t, gate.entered, 10*time.Second, "Reconnect wählt nicht")

	m.Disconnect(conn.ID)
	fresh, err := m.ConnectAuto(conn)
	if err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	tnWaitClosed(t, done, 15*time.Second, "reconnect kehrt nicht zurück")

	got, ok := m.GetStatus(conn.ID)
	if !ok || got != fresh {
		t.Fatal("der alte Reconnect hat den neuen Eintrag überschrieben")
	}
	if !m.IsConnected(conn.ID) {
		t.Fatal("neue Verbindung gilt nach dem alten Reconnect als getrennt")
	}
	if tnPortClosed(port) {
		t.Fatal("Tunnel der neuen Verbindung wurde mit dem verwaisten Reconnect geschlossen")
	}
}

// TestSSHReconnectAbortDuringHandshakeBindsNoTunnelPort prüft: Trennt der
// Nutzer MITTEN im SSH-Handshake des Reconnects (der Server nimmt die
// TCP-Verbindung an, sagt aber nichts), bricht der Aufbau sofort ab (nicht erst
// nach dem Handshake-Zeitlimit) und bindet keinen Tunnel-Port: Der Port bleibt
// zu, es gibt keinen Eintrag, und der Server sah nur die Erstanmeldung.
func TestSSHReconnectAbortDuringHandshakeBindsNoTunnelPort(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	port := tnFreePort(t)
	conn.Tunnels = []TunnelConfig{{LocalPort: port, RemotePort: 9, Enabled: true}}
	defer m.Shutdown()
	if _, err := m.ConnectAuto(conn); err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)

	// Stummer Server: nimmt TCP an und hält die Verbindung, schickt nie ein Wort
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var held []net.Conn
	var heldMu sync.Mutex
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			heldMu.Lock()
			held = append(held, c)
			heldMu.Unlock()
		}
	}()
	defer func() {
		silent.Close()
		heldMu.Lock()
		for _, c := range held {
			c.Close()
		}
		heldMu.Unlock()
	}()

	entered := make(chan struct{})
	var once sync.Once
	m.mu.Lock()
	m.dialTCP = func(ctx context.Context, network, _ string) (net.Conn, error) {
		once.Do(func() { close(entered) })
		var d net.Dialer
		return d.DialContext(ctx, network, silent.Addr().String())
	}
	m.mu.Unlock()
	done := tnStartReconnect(m, conn.ID)
	tnWaitClosed(t, entered, 10*time.Second, "Reconnect wählt nicht")
	time.Sleep(300 * time.Millisecond) // der Handshake hängt jetzt am schweigenden Server

	start := time.Now()
	m.Disconnect(conn.ID)
	// Während des Abbruchs darf der Tunnel-Port nie wieder aufgehen
	stopAt := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(stopAt) {
		if !tnPortClosed(port) {
			t.Fatal("während des Abbruchs wurde der Tunnel-Port gebunden")
		}
		time.Sleep(10 * time.Millisecond)
	}
	tnWaitClosed(t, done, 5*time.Second, "reconnect bricht den Handshake nicht ab")
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Abbruch dauerte %v, erwartet sofort", took)
	}
	if !tnPortClosed(port) {
		t.Fatal("Tunnel-Port nach dem Abbruch belegt")
	}
	if _, ok := m.GetStatus(conn.ID); ok {
		t.Fatal("Eintrag nach dem Abbruch wieder da")
	}
	if n := srv.accepted.Load(); n != 1 {
		t.Fatalf("Server sah %d Anmeldungen, erwartet nur die Erstanmeldung", n)
	}
}

// TestSSHReconnectKeepaliveFailureRightAfterAdoptionReconnectsAgain prüft N-a:
// Der Reconnect setzt "reconnecting" und "reconnectCancel" in DERSELBEN Sperre
// zurück, in der er die neue Verbindung übernimmt (nicht erst später im defer).
// Sonst wäre ein Keepalive-Fehler direkt nach dem erfolgreichen Reconnect
// wirkungslos: Der neue Reconnect fände "läuft schon" vor und kehrte sofort
// zurück, die Verbindung bliebe für immer tot.
//
// Die Naht reconnectAdoptedHook wird direkt nach der Übernahme aufgerufen
// (außerhalb der Sperre, vor dem Aufräumen) und macht das kurze Zeitfenster
// prüfbar: Im Hook ist reconnecting schon false, ein dort ausgelöster
// Keepalive-Fehler (keepaliveFailed) markiert die Verbindung als getrennt und
// startet einen NEUEN Reconnect; der verbindet nach ReconnectDelay wieder, und
// danach bleibt kein Rest-Zustand zurück.
func TestSSHReconnectKeepaliveFailureRightAfterAdoptionReconnectsAgain(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	conn.Tunnels = []TunnelConfig{{LocalPort: tnFreePort(t), RemotePort: 9, Enabled: true}}
	defer m.Shutdown()
	if _, err := m.ConnectAuto(conn); err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)

	var stillReconnecting, cancelKept bool
	hookRan := make(chan struct{})
	reconnectAdoptedHook = func(id string) {
		reconnectAdoptedHook = nil // nur beim ersten Mal
		m.mu.RLock()
		if mc := m.connections[id]; mc != nil {
			stillReconnecting = mc.reconnecting
			cancelKept = mc.reconnectCancel != nil
		}
		m.mu.RUnlock()
		// Der neue Keepalive scheitert genau jetzt
		m.keepaliveFailed(id, errors.New("sofort tot"))
		// Dem neuen Reconnect Zeit geben, seine Prüfung zu machen
		time.Sleep(100 * time.Millisecond)
		close(hookRan)
	}
	defer func() { reconnectAdoptedHook = nil }()

	go m.reconnect(conn.ID)
	select {
	case <-hookRan:
	case <-time.After(15 * time.Second):
		t.Fatal("Reconnect übernimmt nicht")
	}
	if stillReconnecting {
		t.Error("nach der Übernahme gilt der Reconnect noch als laufend (reconnecting == true)")
	}
	if cancelKept {
		t.Error("nach der Übernahme ist reconnectCancel noch gesetzt")
	}
	if m.IsConnected(conn.ID) {
		t.Fatal("der Keepalive-Fehler wirkt nicht (Verbindung gilt als verbunden)")
	}
	// Es muss wieder verbunden werden (ReconnectDelay 3 s)
	if !tnWaitFor(15*time.Second, func() bool { return m.IsConnected(conn.ID) }) {
		t.Fatal("Keepalive-Fehler direkt nach der Übernahme: niemand verbindet neu")
	}
	// Der zweite Reconnect ist sauber beendet (kein Rest-Zustand)
	if !tnWaitFor(3*time.Second, func() bool {
		m.mu.RLock()
		defer m.mu.RUnlock()
		mc := m.connections[conn.ID]
		return mc != nil && !mc.reconnecting && mc.reconnectCancel == nil && len(m.runningReconnects[conn.ID]) == 0
	}) {
		t.Fatal("Rest-Zustand nach dem zweiten Reconnect (reconnecting, reconnectCancel oder runningReconnects)")
	}
}

// TestSSHReconnectDoesNotAdoptIntoReplacedEntry prüft die zweite Absicherung
// der Übernahme (zusätzlich zum Abbruch-Kontext): Wird der Eintrag im Manager
// durch einen ANDEREN ersetzt, ohne dass der Reconnect abgebrochen wird (hier
// direkt in der Map, wie ein fremder Schreiber), darf der Reconnect sein
// Ergebnis weder in den fremden Eintrag schreiben noch behalten. Der fremde
// Eintrag bleibt unverändert, die verwaiste Verbindung ist geschlossen und
// ihr Tunnel-Port frei.
func TestSSHReconnectDoesNotAdoptIntoReplacedEntry(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	port := tnFreePort(t)
	conn.Tunnels = []TunnelConfig{{LocalPort: port, RemotePort: 9, Enabled: true}}
	defer m.Shutdown()
	if _, err := m.ConnectAuto(conn); err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)

	gate := newTnDialGate(true)
	tnInstallGate(m, gate)
	done := tnStartReconnect(m, conn.ID)
	tnWaitClosed(t, gate.entered, 10*time.Second, "Reconnect wählt nicht")

	// Fremder Schreiber ersetzt den Eintrag (der Reconnect weiß nichts davon)
	foreign := &ConnectionStatus{Connected: true}
	replacement := &ManagedConnection{Status: foreign, Config: conn}
	m.mu.Lock()
	m.connections[conn.ID] = replacement
	m.mu.Unlock()
	close(gate.release)
	tnWaitClosed(t, done, 20*time.Second, "reconnect kehrt nicht zurück")

	m.mu.RLock()
	current := m.connections[conn.ID]
	var status *ConnectionStatus
	if current != nil {
		status = current.Status
	}
	m.mu.RUnlock()
	if current != replacement || status != foreign {
		t.Fatal("der Reconnect hat den fremden Eintrag verändert oder ersetzt")
	}
	if !tnWaitFor(2*time.Second, func() bool { return tnPortClosed(port) }) {
		t.Fatal("die verworfene Reconnect-Verbindung hält den Tunnel-Port offen")
	}
}
