// Paket main - Tests: Disconnect gegen reconnect, ConnectedStatus,
// releaseConnection (Build 97)
//
// Hintergrund: Disconnect (Nutzer trennt) und reconnect (Keepalive hat die
// Leitung als tot erkannt) laufen in verschiedenen Goroutinen auf demselben
// Status. Früher schrieben beide Connected und das Passwort ohne gemeinsame
// Sperre, ein Datenwettlauf. Seit Build 97 gilt: Löschen aus der Map,
// clearPassword und Connected=false geschehen in EINER Schreibsperre, das
// Schließen (releaseConnection) außerhalb; reconnect kopiert das Passwort
// unter der Lesesperre.
//
// Die Wettlauftests sind nur mit -race aussagekräftig; ohne -race prüfen sie
// wenigstens, dass nichts hängt oder abstürzt.
//
// @author Kurt Ingwer
// @date   2026-12-18 16:05
package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

// tnConnectManaged verbindet über dialSSH und registriert mit Passwort, damit
// reconnect auch den Passwortweg (managed.password) nimmt.
//
// @param t - Test
// @param m - Manager
// @param conn - Verbindung
// @return *ConnectionStatus - Status der Verbindung
// @date   2026-12-18 16:05
func tnConnectManaged(t *testing.T, m *SSHManager, conn Connection) *ConnectionStatus {
	t.Helper()
	ctx, status, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	m.registerConnection(conn, status, "geheim", ctx)
	return status
}

// TestSSHDisconnectRacesReconnectStart prüft Fall 1 (30 Durchläufe, aussagekräftig
// unter -race): reconnect, Disconnect und zwei Dauerleser (IsConnected, ConnectedStatus, Status) starten
// gleichzeitig auf derselben Verbindung; weitere Wählversuche scheitern sofort.
// Am Ende beendet Shutdown das Warten von reconnect. Beide Schreiber (Disconnect
// und der Reconnect-Start) setzen Connected und schließen denselben Status.
func TestSSHDisconnectRacesReconnectStart(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	for i := 0; i < 30; i++ {
		m, conn := tnManager(t, srv, home)
		status := tnConnectManaged(t, m, conn)
		// Vor dem Start der Goroutinen setzen: kein Wettlauf auf dem Feld selbst
		m.dialTCP = func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("netz weg")
		}

		var wg, readers sync.WaitGroup
		start := make(chan struct{})
		readStop := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			m.reconnect(conn.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			m.Disconnect(conn.ID)
		}()
		// Dauerleser: lesen ununterbrochen, auch NACH dem Trennen (nur dann
		// sieht der Race-Detektor einen Schreibzugriff, der außerhalb der
		// Sperre stattfand)
		readers.Add(2)
		for r := 0; r < 2; r++ {
			go func() {
				defer readers.Done()
				<-start
				seen := 0
				for {
					select {
					case <-readStop:
						return
					default:
						m.IsConnected(conn.ID)
						m.ConnectedStatus(conn.ID)
						// Der Status selbst (auch nach dem Entfernen aus der
						// Map) wird unter der Lesesperre gelesen, wie es die
						// Oberfläche über einen gemerkten Zeiger täte
						m.mu.RLock()
						if status.Connected {
							seen++ // echte Verwendung, damit der Zugriff nicht wegoptimiert wird
						}
						m.mu.RUnlock()
					}
				}
			}()
		}
		close(start)
		// reconnect wartet ReconnectDelay; Shutdown beendet das Warten
		time.Sleep(20 * time.Millisecond)
		m.Shutdown()
		wg.Wait()
		time.Sleep(5 * time.Millisecond)
		close(readStop)
		readers.Wait()
		if m.IsConnected(conn.ID) {
			t.Fatalf("Durchlauf %d: nach Disconnect noch verbunden", i)
		}
	}
}

// TestSSHDisconnectWhileReconnectDials prüft Fall 2: Der Nutzer trennt,
// während reconnect gerade wählt. Danach liest reconnect das Passwort, das
// Disconnect gerade gelöscht hat (clearPassword); das muss unter der Sperre
// geschehen. Der Wähl-Ersatz meldet sich über einen Kanal, schläft 100 ms und
// scheitert dann; er empfängt nach dem Signal NICHTS mehr, damit keine
// künstliche Reihenfolge zwischen Disconnect und Passwortlesen entsteht, die
// der Race-Detektor als Ordnung anerkennen würde. reconnect muss enden und die
// Verbindung als getrennt gelten.
func TestSSHDisconnectWhileReconnectDials(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	tnConnectManaged(t, m, conn)

	entered := make(chan struct{}, 8)
	m.dialTCP = func(context.Context, string, string) (net.Conn, error) {
		entered <- struct{}{}
		time.Sleep(100 * time.Millisecond)
		return nil, errors.New("netz weg")
	}
	done := make(chan struct{})
	go func() {
		m.reconnect(conn.ID)
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("reconnect wählt nicht")
	}
	m.Disconnect(conn.ID)
	// reconnect sieht beim nächsten Durchlauf die Trennung (oder Shutdown)
	m.Shutdown()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("reconnect endet nicht")
	}
	if m.IsConnected(conn.ID) {
		t.Fatal("nach Disconnect noch verbunden")
	}
	if _, ok := m.GetStatus(conn.ID); ok {
		t.Fatal("Eintrag nach Disconnect wieder da")
	}
}

// TestSSHConnectedStatusOnlyWhileConnected prüft Fall 3: ConnectedStatus liefert
// nur bei bestehender Verbindung einen Status (mit SSHClient): unbekannte ID
// nil; verbunden Status; nach keepaliveFailed nil; nach Disconnect nil. Die
// Oberfläche (Taste t) entscheidet damit unter der Sperre, ob sie ein Terminal
// öffnen darf.
func TestSSHConnectedStatusOnlyWhileConnected(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	defer m.Shutdown()

	if m.ConnectedStatus(conn.ID) != nil {
		t.Fatal("unbekannte ID liefert Status")
	}
	status := tnConnectManaged(t, m, conn)
	got := m.ConnectedStatus(conn.ID)
	if got == nil || got.SSHClient == nil || got != status {
		t.Fatal("verbundene ID liefert nicht den Status mit SSHClient")
	}

	m.keepaliveFailed(conn.ID, errors.New("keine Antwort")) // Connected=false, Reconnect startet
	if m.ConnectedStatus(conn.ID) != nil {
		t.Fatal("nach keepaliveFailed wird ein Status geliefert")
	}
	m.Disconnect(conn.ID)
	if m.ConnectedStatus(conn.ID) != nil {
		t.Fatal("nach Disconnect wird ein Status geliefert")
	}
}

// TestSSHConnectedStatusEntryWithoutStatus prüft den Randfall: Ein Eintrag ohne
// Status (Reconnect hat noch keinen) liefert nil statt eines Absturzes.
func TestSSHConnectedStatusEntryWithoutStatus(t *testing.T) {
	_, _ = tnEnv(t)
	m := NewSSHManager(nil)
	defer m.Shutdown()
	m.connections["leer"] = &ManagedConnection{}
	if m.ConnectedStatus("leer") != nil {
		t.Fatal("Eintrag ohne Status liefert Status")
	}
}

// TestSSHReleaseConnectionIsIdempotentAndConcurrencySafe prüft Fall 4:
// releaseConnection zweimal hintereinander und dann gleichzeitig aus mehreren
// Goroutinen auf demselben Status: kein Absturz, kein Wettlauf; danach ist der
// Tunnel-Port frei, der Kontext beendet und der SSH-Client zu. Connected
// fasst die Funktion NICHT an (das gehört in die Sperre des Aufrufers).
func TestSSHReleaseConnectionIsIdempotentAndConcurrencySafe(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	port := tnFreePort(t)
	conn.Tunnels = []TunnelConfig{{LocalPort: port, RemotePort: 9, Enabled: true}}
	defer m.Shutdown()

	ctx, status, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	if tnPortClosed(port) {
		t.Fatal("Ausgangslage: Tunnel-Port nicht offen")
	}

	releaseConnection(status)
	releaseConnection(status)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			releaseConnection(status)
		}()
	}
	wg.Wait()

	if !tnPortClosed(port) {
		t.Fatal("Tunnel-Port nach releaseConnection nicht frei")
	}
	if ctx.Err() == nil {
		t.Fatal("Kontext nach releaseConnection nicht beendet")
	}
	if !status.Connected {
		t.Fatal("releaseConnection hat Connected verändert (gehört in die Sperre des Aufrufers)")
	}
	// Der Client ist wirklich zu: Eine neue Anfrage scheitert
	if _, _, err := status.SSHClient.SendRequest("test", true, nil); err == nil {
		t.Fatal("SSH-Client nach releaseConnection noch offen")
	}
}

// TestSSHReleaseConnectionIgnoresNilAndEmptyStatus prüft die Randfälle von
// releaseConnection und DisconnectSSH: nil wird ignoriert, ein leerer Status
// (kein Cancel, keine Listener, kein Client) ebenso; DisconnectSSH setzt
// zusätzlich Connected=false.
func TestSSHReleaseConnectionIgnoresNilAndEmptyStatus(t *testing.T) {
	releaseConnection(nil)
	releaseConnection(&ConnectionStatus{})
	DisconnectSSH(nil)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	status := &ConnectionStatus{Connected: true, Listeners: []net.Listener{ln}}
	DisconnectSSH(status)
	if status.Connected {
		t.Fatal("DisconnectSSH lässt Connected auf true")
	}
	if !tnPortClosed(port) {
		t.Fatal("Listener nach DisconnectSSH nicht geschlossen")
	}
}

// TestSSHConnectedStatusReadsUnderLock prüft den Datenwettlauf (nur mit -race
// aussagekräftig): ConnectedStatus liest Connected unter der Lesesperre,
// während ein Schreiber es unter der Schreibsperre umschaltet (wie
// keepaliveFailed und Reconnect).
func TestSSHConnectedStatusReadsUnderLock(t *testing.T) {
	_, _ = tnEnv(t)
	m := NewSSHManager(nil)
	defer m.Shutdown()
	status := &ConnectionStatus{Connected: true}
	m.connections["x"] = &ManagedConnection{Status: status}

	stop := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if s := m.ConnectedStatus("x"); s != nil && s != status {
						t.Error("fremder Status geliefert")
					}
				}
			}
		}()
	}
	for i := 0; i < 3000; i++ {
		m.mu.Lock()
		status.Connected = i%2 == 0
		m.mu.Unlock()
	}
	close(stop)
	readers.Wait()
}
