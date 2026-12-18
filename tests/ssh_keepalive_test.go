// Paket main - Tests für den Keepalive mit Antwortfrist (Build 97)
//
// Hintergrund: Früher wartete SendRequest auf einer toten Leitung (Netz weg,
// kein RST) bis zum TCP-Timeout des Betriebssystems (Linux rund 15 Minuten);
// so lange blieben alle Tunnel tot und es gab keinen Reconnect. Seit Build 97
// gilt: Kommt nach keepaliveTimeout keine Antwort UND seit dem Senden kein
// einziges Byte vom Server, ist die Verbindung tot. Kommen noch Daten an
// (Antwort steckt hinter einem vollen Download-Fenster), wird weiter gewartet.
//
// Die Tests laufen gegen den In-Prozess-SSH-Server (tunnel_testkit_test.go);
// "stumm" heißt: Er liest Keepalive-Anfragen, antwortet aber nie. Die Frist
// wird über die Testnähte SSHManager.keepaliveInterval/keepaliveTimeout
// verkürzt. Nach einer erkannten Trennung startet der Manager nach
// ReconnectDelay (3 s) einen Reconnect; die Tests enden vorher und beenden
// den Manager mit Shutdown.
//
// @author Kurt Ingwer
// @date   2026-12-18 14:55
package main

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// TestSSHKeepaliveConstantsAndDefaults prüft die Vorgaben: Antwortfrist 20 s
// (tot erkannt nach höchstens 30 s + 20 s = 50 s) und dass die Testnähte bei
// 0 auf die Konstanten zurückfallen.
func TestSSHKeepaliveConstantsAndDefaults(t *testing.T) {
	if KeepaliveInterval != 30*time.Second || KeepaliveTimeout != 20*time.Second {
		t.Fatalf("Keepalive %v / Frist %v, erwartet 30 s / 20 s", KeepaliveInterval, KeepaliveTimeout)
	}
	m := &SSHManager{}
	if m.keepaliveIntervalOrDefault() != KeepaliveInterval || m.keepaliveTimeoutOrDefault() != KeepaliveTimeout {
		t.Fatal("ohne Testnaht müssen die Konstanten gelten")
	}
	m.keepaliveInterval, m.keepaliveTimeout = 7*time.Millisecond, 9*time.Millisecond
	if m.keepaliveIntervalOrDefault() != 7*time.Millisecond || m.keepaliveTimeoutOrDefault() != 9*time.Millisecond {
		t.Fatal("Testnaht wird nicht verwendet")
	}
	m.keepaliveInterval, m.keepaliveTimeout = -time.Second, -time.Second
	if m.keepaliveIntervalOrDefault() != KeepaliveInterval || m.keepaliveTimeoutOrDefault() != KeepaliveTimeout {
		t.Fatal("negative Werte müssen auf die Konstanten zurückfallen")
	}
}

// TestSSHKeepaliveDetectsSilentServerButNotAnsweringOne prüft Fall 11: Ein
// antwortender Server gilt über viele Keepalive-Runden als verbunden (kein
// Fehlalarm); wird er stumm, ist die Verbindung nach Intervall + Frist als
// getrennt markiert. Ohne Antwortfrist bliebe sie "verbunden", bis das
// Betriebssystem die Leitung nach Minuten aufgibt.
func TestSSHKeepaliveDetectsSilentServerButNotAnsweringOne(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	m.keepaliveInterval = 150 * time.Millisecond
	m.keepaliveTimeout = 600 * time.Millisecond
	defer m.Shutdown()
	if _, err := m.ConnectAuto(conn); err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)

	// Etwa 10 Keepalive-Runden mit Antwort: nie als tot melden
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !m.IsConnected(conn.ID) {
			t.Fatal("antwortender Server fälschlich als tot erkannt")
		}
		time.Sleep(20 * time.Millisecond)
	}

	srv.answer.Store(false)
	start := time.Now()
	if !tnWaitFor(5*time.Second, func() bool { return !m.IsConnected(conn.ID) }) {
		t.Fatal("stumme Leitung nicht erkannt (Keepalive ohne Antwortfrist)")
	}
	if took := time.Since(start); took < 300*time.Millisecond {
		t.Fatalf("schon nach %v als tot gemeldet, Frist ist 600 ms", took)
	}
}

// TestSSHKeepaliveNoFalseAlarmWhileDataFlowsThenDetectsDeadLine prüft Fall 12:
// Der Server antwortet dem Keepalive nicht, schickt aber laufend andere Daten
// (hier: Ablehnungen auf Kanal-Anfragen, wie ein voller Download die Antwort
// aufhält). Solange Bytes ankommen, lebt die Leitung: kein Fehlalarm über viele
// Fristen hinweg. Hören die Daten auf, muss die tote Leitung trotzdem erkannt
// werden. Das trennt "Leitung tot" von "Antwort steckt hinter Daten".
func TestSSHKeepaliveNoFalseAlarmWhileDataFlowsThenDetectsDeadLine(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	m.keepaliveInterval = 150 * time.Millisecond
	m.keepaliveTimeout = 800 * time.Millisecond
	defer m.Shutdown()
	status, err := m.ConnectAuto(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)
	srv.answer.Store(false)

	stop := make(chan struct{})
	var flow sync.WaitGroup
	flow.Add(1)
	go func() {
		defer flow.Done()
		for {
			select {
			case <-stop:
				return
			case <-time.After(40 * time.Millisecond):
				// Die Ablehnung des Servers ist Datenverkehr zum Client
				status.SSHClient.OpenChannel("session", nil)
			}
		}
	}()

	// Mehr als 3 volle Fristen mit Datenfluss ohne Keepalive-Antwort
	deadline := time.Now().Add(2800 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !m.IsConnected(conn.ID) {
			close(stop)
			flow.Wait()
			t.Fatal("Fehlalarm: als tot erkannt, obwohl laufend Daten ankommen")
		}
		time.Sleep(20 * time.Millisecond)
	}

	close(stop)
	flow.Wait()
	start := time.Now()
	if !tnWaitFor(6*time.Second, func() bool { return !m.IsConnected(conn.ID) }) {
		t.Fatal("tote Leitung nach Ende des Datenflusses nicht erkannt")
	}
	t.Logf("nach Ende des Datenflusses erkannt nach %v", time.Since(start).Round(time.Millisecond))
}

// TestSSHKeepaliveFailedForUnknownConnectionDoesNothing prüft den Randfall:
// Meldet der Keepalive einer schon getrennten Verbindung (Eintrag weg) einen
// Fehler, gibt es weder Absturz noch Reconnect.
func TestSSHKeepaliveFailedForUnknownConnectionDoesNothing(t *testing.T) {
	_, _ = tnEnv(t)
	m := NewSSHManager(nil)
	defer m.Shutdown()
	m.keepaliveFailed("gibt-es-nicht", errors.New("egal"))
	time.Sleep(50 * time.Millisecond)
	if len(m.connections) != 0 {
		t.Fatal("Eintrag aus dem Nichts entstanden")
	}
}

// TestSSHKeepaliveFailedMarksDisconnectedUnderLock prüft: keepaliveFailed
// markiert genau die betroffene Verbindung als getrennt und lässt andere
// unberührt. (Den Reconnect danach beendet Shutdown, bevor er wählt.)
func TestSSHKeepaliveFailedMarksDisconnectedUnderLock(t *testing.T) {
	_, _ = tnEnv(t)
	m := NewSSHManager(nil)
	a := &ConnectionStatus{Connected: true}
	b := &ConnectionStatus{Connected: true}
	m.connections["a"] = &ManagedConnection{Status: a, Config: Connection{ID: "a", Name: "a"}}
	m.connections["b"] = &ManagedConnection{Status: b, Config: Connection{ID: "b", Name: "b"}}
	m.keepaliveFailed("a", errors.New("keine Antwort"))
	m.Shutdown() // der Reconnect-Lauf von "a" bricht in seiner Wartezeit ab
	if m.IsConnected("a") {
		t.Fatal("a noch als verbunden gemeldet")
	}
	if !m.IsConnected("b") {
		t.Fatal("b fälschlich getrennt")
	}
}

// TestSSHIsConnectedReadsUnderLock prüft den Datenwettlauf (nur mit -race
// aussagekräftig): Keepalive und Reconnect schreiben Connected unter der
// Schreibsperre; IsConnected muss es unter der Lesesperre lesen. Ohne die
// Sperre meldet der Race-Detektor hier einen Wettlauf.
func TestSSHIsConnectedReadsUnderLock(t *testing.T) {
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
					m.IsConnected("x")
					m.IsConnected("fehlt")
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

	// Randfälle: unbekannte ID und Eintrag ohne Status
	if m.IsConnected("fehlt") {
		t.Fatal("unbekannte ID gilt als verbunden")
	}
	m.mu.Lock()
	m.connections["leer"] = &ManagedConnection{}
	m.mu.Unlock()
	if m.IsConnected("leer") {
		t.Fatal("Eintrag ohne Status gilt als verbunden")
	}
}
