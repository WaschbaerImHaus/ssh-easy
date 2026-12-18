// Paket main - Tests zu den Review-Funden von Build 97 (M1, M2, M3, N1, N2)
//
// Nach dem Review wurden diese Fehler behoben, die hier festgehalten sind:
//   - M1: Enter (oder x und sofort Enter), während ein Reconnect gerade
//     wählt. Der alte Reconnect band Tunnel-Ports und beschlagnahmte das
//     Passwort; die neue Verbindung bekam Tunnelfehler "Port belegt".
//     Jetzt bricht Disconnect den Reconnect ab (auch mitten im Aufbau, ohne
//     Tunnel zu binden), Connect* wartet auf sein Ende, registerConnection
//     gibt einen vorhandenen Eintrag derselben ID frei.
//   - M2: Keepalive. Eine Frist ohne Antwort allein reichte für den Tod der
//     Leitung; ein großer Upload über eine langsame Leitung (Antwort steckt
//     hinter 2 MiB Kanaldaten) wurde fälschlich getrennt. Jetzt: zwei Fristen
//     in Folge (keepaliveMaxMissed) und ein begrenzter Sendebeleg (mehr als
//     16 KiB fertig gesendet, höchstens 3 Verlängerungen).
//   - M3: Die Dial-Frist des Tunnels wächst mit, solange Lebenszeichen
//     kommen (Obergrenze tunnelDialMaxWait); sonst brachen parallele
//     Browser-Anfragen neben einem Download ab.
//   - N1: Ein verspäteter Keepalive-Fehler einer alten Verbindung reißt den
//     neuen Eintrag nicht ab (keepaliveFailedFor prüft Kontext und Status).
//   - N2: Die Fristen tunnelDialTimeout und tunnelDialMaxWait werden beim
//     Start des Tunnels kopiert (kein Lesen aus laufenden Goroutinen).
//
// Zeitgrenzen haben Reserve nach oben (Last auf dem Testrechner); die
// unteren Grenzen sind echte Mindestzeiten (Zeitgeber feuern nie zu früh).
// Alles nur auf 127.0.0.1 mit In-Prozess-SSH-Server und festem Host-Key.
//
// @author Kurt Ingwer
// @date   2026-12-18 17:10
package main

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// tnEcho startet ein Echo-Ziel auf 127.0.0.1 und liefert seinen Port.
//
// @param t - Test
// @return int - Port des Echo-Ziels
// @date   2026-12-18 17:10
func tnEcho(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				io.Copy(c, c)
				c.Close()
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// tnTunnelWorks schickt "ping" durch den lokalen Tunnel-Port und erwartet das
// Echo.
//
// @param port - lokaler Tunnel-Port
// @return error - nil, wenn das Echo ankam
// @date   2026-12-18 17:10
func tnTunnelWorks(port int) error {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 2*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte("ping")); err != nil {
		return err
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		return err
	}
	if string(buf) != "ping" {
		return errors.New("falsches Echo")
	}
	return nil
}

// tnSlowGate ist die Wähl-Naht für M1: Der erste Aufruf (der des Reconnects)
// hängt bis release oder bis sein Kontext endet (wie ein echter net.Dialer),
// alle weiteren sind um slow verzögert. So bekommt ein Reconnect, der nicht
// abgebrochen wird, einen Vorsprung vor der neuen Verbindung.
type tnSlowGate struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
	slow    time.Duration
}

// dial ist die Naht für SSHManager.dialTCP.
func (g *tnSlowGate) dial(ctx context.Context, network, address string) (net.Conn, error) {
	if g.calls.Add(1) == 1 {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		time.Sleep(g.slow)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// tnSetupM1 baut die Ausgangslage von M1: verbunden mit Tunnel zu einem
// Echo-Ziel und Passwort im Eintrag; ein Reconnect wählt gerade (hängt im Tor).
//
// @param t - Test
// @return *SSHManager - Manager
// @return Connection - Verbindung
// @return int - lokaler Tunnel-Port
// @return *ManagedConnection - der alte Eintrag
// @return *tnSlowGate - das Tor
// @return chan struct{} - wird geschlossen, wenn reconnect zurückkehrt
// @date   2026-12-18 17:10
func tnSetupM1(t *testing.T) (*SSHManager, Connection, int, *ManagedConnection, *tnSlowGate, chan struct{}) {
	t.Helper()
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	port := tnFreePort(t)
	conn.Tunnels = []TunnelConfig{{LocalPort: port, RemotePort: tnEcho(t), Enabled: true}}
	ctx, status, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	m.registerConnection(conn, status, "geheim", ctx)
	if err := tnTunnelWorks(port); err != nil {
		t.Fatalf("Ausgangslage: %v", err)
	}
	m.mu.RLock()
	old := m.connections[conn.ID]
	m.mu.RUnlock()

	gate := &tnSlowGate{entered: make(chan struct{}), release: make(chan struct{}), slow: 300 * time.Millisecond}
	m.mu.Lock()
	m.dialTCP = gate.dial
	m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		m.reconnect(conn.ID)
		close(done)
	}()
	select {
	case <-gate.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("Reconnect wählt nicht")
	}
	return m, conn, port, old, gate, done
}

// tnCheckM1 prüft das Ergebnis von M1: Die neue Verbindung hat keine
// Tunnelfehler, das Echo geht durch den Tunnel, der Eintrag gehört der neuen
// Verbindung, der alte Reconnect ist beendet und das Passwort des alten
// Eintrags ist gelöscht.
func tnCheckM1(t *testing.T, m *SSHManager, conn Connection, port int, old *ManagedConnection, status *ConnectionStatus, err error, done chan struct{}) {
	t.Helper()
	if err != nil {
		t.Fatalf("Verbinden: %v", err)
	}
	if len(status.TunnelErrors) != 0 {
		t.Errorf("neue Verbindung hat Tunnelfehler: %v", status.TunnelErrors)
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Reconnect endet nicht")
	}
	if err := tnTunnelWorks(port); err != nil {
		t.Errorf("Tunnel der neuen Verbindung tot: %v", err)
	}
	if s := m.ConnectedStatus(conn.ID); s != status {
		t.Errorf("Eintrag gehört nicht der neuen Verbindung")
	}
	m.mu.RLock()
	pw := len(old.password)
	m.mu.RUnlock()
	if pw != 0 {
		t.Errorf("Passwort des alten Eintrags nicht gelöscht")
	}
}

// tnConnectResult trägt das Ergebnis eines ConnectAuto aus einer Goroutine.
type tnConnectResult struct {
	status *ConnectionStatus
	err    error
}

// TestSSHReviewM1EnterDuringReconnect prüft M1: Der Nutzer drückt Enter
// (ConnectAuto), während der Reconnect noch wählt. Erwartet: Der Reconnect
// wird abgebrochen und gibt seine Tunnel-Ports nie her, die neue Verbindung
// bekommt ihre Ports ohne Fehler, das Echo geht durch den Tunnel,
// ConnectedStatus ist die neue Verbindung, das alte Passwort ist gelöscht.
func TestSSHReviewM1EnterDuringReconnect(t *testing.T) {
	m, conn, port, old, gate, done := tnSetupM1(t)
	defer m.Shutdown()
	defer m.Disconnect(conn.ID)

	ch := make(chan tnConnectResult, 1)
	go func() {
		s, err := m.ConnectAuto(conn)
		ch <- tnConnectResult{s, err}
	}()
	time.Sleep(100 * time.Millisecond)
	close(gate.release) // ohne Abbruch käme der Reconnect jetzt durch und bände die Ports zuerst
	r := <-ch
	tnCheckM1(t, m, conn, port, old, r.status, r.err, done)
}

// TestSSHReviewM1DisconnectThenEnterDuringReconnect prüft M1 als Regression:
// x (Trennen) und sofort Enter, während der Reconnect wählt. Das Ergebnis muss
// dasselbe sein wie bei Enter allein.
func TestSSHReviewM1DisconnectThenEnterDuringReconnect(t *testing.T) {
	m, conn, port, old, gate, done := tnSetupM1(t)
	defer m.Shutdown()
	defer m.Disconnect(conn.ID)

	m.Disconnect(conn.ID)
	ch := make(chan tnConnectResult, 1)
	go func() {
		s, err := m.ConnectAuto(conn)
		ch <- tnConnectResult{s, err}
	}()
	time.Sleep(100 * time.Millisecond)
	close(gate.release)
	r := <-ch
	tnCheckM1(t, m, conn, port, old, r.status, r.err, done)
}

// TestSSHReviewM1RegisterReleasesOldEntry prüft M1 an der Quelle:
// registerConnection über einen vorhandenen Eintrag derselben ID gibt diesen
// frei (Passwort gelöscht, alter Kontext beendet, alter Client zu), statt ihn
// still zu überschreiben und samt Passwort und Verbindung zu verwaisen.
func TestSSHReviewM1RegisterReleasesOldEntry(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	defer m.Shutdown()

	ctx1, st1, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	m.registerConnection(conn, st1, "geheim", ctx1)
	m.mu.RLock()
	old := m.connections[conn.ID]
	m.mu.RUnlock()

	ctx2, st2, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	m.registerConnection(conn, st2, "", ctx2)
	defer m.Disconnect(conn.ID)

	m.mu.RLock()
	pw := len(old.password)
	m.mu.RUnlock()
	if pw != 0 {
		t.Error("Passwort des alten Eintrags nicht gelöscht")
	}
	if ctx1.Err() == nil {
		t.Error("alte Verbindung nicht geschlossen (Kontext läuft noch)")
	}
	if _, _, err := st1.SSHClient.SendRequest("test", true, nil); err == nil {
		t.Error("alter SSH-Client noch offen")
	}
	if got := m.ConnectedStatus(conn.ID); got != st2 {
		t.Error("Eintrag gehört nicht der zuletzt registrierten Verbindung")
	}
}

// TestSSHReviewM1RegisterSameStatusKeepsConnectionOpen prüft den Randfall:
// Wird derselbe Status ein zweites Mal registriert (kein anderer Status), darf
// registerConnection die laufende Verbindung nicht schließen.
func TestSSHReviewM1RegisterSameStatusKeepsConnectionOpen(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	defer m.Shutdown()
	ctx, st, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	m.registerConnection(conn, st, "", ctx)
	m.registerConnection(conn, st, "", ctx)
	defer m.Disconnect(conn.ID)
	if ctx.Err() != nil || !m.IsConnected(conn.ID) {
		t.Fatal("gleicher Status zweimal registriert: Verbindung fälschlich geschlossen")
	}
}

// ---------- M2: Keepalive ----------

// tnKeepaliveRig baut einen Eintrag mit echtem Client, dessen Server den
// Keepalive nie beantwortet. Die Schleife läuft mit einem Tracker, den der
// Test steuert (touch = Empfang, addWritten = fertig gesendete Bytes).
//
// @param t - Test
// @param interval - Keepalive-Abstand
// @param timeout - Antwortfrist
// @return *SSHManager - Manager
// @return Connection - Verbindung
// @return *linkActivity - Tracker der Schleife
// @date   2026-12-18 17:10
func tnKeepaliveRig(t *testing.T, interval, timeout time.Duration) (*SSHManager, Connection, *linkActivity) {
	t.Helper()
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	srv.answer.Store(false)
	m, conn := tnManager(t, srv, home)
	m.keepaliveInterval, m.keepaliveTimeout = interval, timeout
	_, status, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.connections[conn.ID] = &ManagedConnection{Status: status, Config: conn}
	m.mu.Unlock()
	a := &linkActivity{}
	ctx, cancel := context.WithCancel(withLinkActivity(context.Background(), a))
	go m.keepaliveLoop(ctx, conn.ID)
	t.Cleanup(func() {
		cancel()
		m.Shutdown()
		m.Disconnect(conn.ID)
	})
	return m, conn, a
}

// tnFeed ruft f im Takt every auf, bis stop geschlossen wird.
func tnFeed(stop <-chan struct{}, every time.Duration, f func()) {
	go func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				f()
			}
		}
	}()
}

// tnDeadAfter wartet höchstens max, bis die Verbindung nicht mehr als
// verbunden gilt, und liefert die Wartezeit (-1 = blieb verbunden).
func tnDeadAfter(m *SSHManager, id string, max time.Duration) time.Duration {
	start := time.Now()
	for time.Since(start) < max {
		if !m.IsConnected(id) {
			return time.Since(start)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return -1
}

// TestSSHReviewM2UploadSendOnlyExtendsBounded prüft M2: Ein Upload (nur
// Senden, der Server antwortet nie, alle 20 ms 8 KiB) hält die Verbindung über
// die ersten Fristen (Sendebeleg), aber nur begrenzt. Zeitplan (Abstand
// 100 ms, Frist 200 ms): Prüfungen bei 300, 500, 700 ms = 3 Verlängerungen,
// 900 und 1100 ms = 2 verpasste Fristen, tot bei etwa 1,1 s. Ohne Sendebeleg
// wäre sie schon bei 500 ms tot, ohne Begrenzung nie.
func TestSSHReviewM2UploadSendOnlyExtendsBounded(t *testing.T) {
	m, conn, a := tnKeepaliveRig(t, 100*time.Millisecond, 200*time.Millisecond)
	start := time.Now()
	stop := make(chan struct{})
	defer close(stop)
	tnFeed(stop, 20*time.Millisecond, func() { a.addWritten(8 * 1024) })

	time.Sleep(800 * time.Millisecond)
	if !m.IsConnected(conn.ID) {
		t.Fatalf("Upload ohne Empfang nach %v schon als tot erkannt (Sendebeleg wirkt nicht)", time.Since(start))
	}
	if tnDeadAfter(m, conn.ID, 4*time.Second) < 0 {
		t.Fatal("Verlängerung allein durch Senden ist nicht begrenzt")
	}
	if total := time.Since(start); total < 1000*time.Millisecond {
		t.Fatalf("tot schon nach %v, Zeitplan sieht frühestens etwa 1,1 s vor", total)
	}
}

// TestSSHReviewM2UploadWithWindowAdjustStaysConnected prüft M2: Ein Upload, bei
// dem alle 350 ms etwas ankommt (Fensteranpassung des Servers), bleibt
// dauerhaft verbunden: Jeder Empfang setzt die Zähler zurück.
func TestSSHReviewM2UploadWithWindowAdjustStaysConnected(t *testing.T) {
	m, conn, a := tnKeepaliveRig(t, 100*time.Millisecond, 200*time.Millisecond)
	stop := make(chan struct{})
	defer close(stop)
	tnFeed(stop, 20*time.Millisecond, func() { a.addWritten(8 * 1024) })
	tnFeed(stop, 350*time.Millisecond, a.touch)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !m.IsConnected(conn.ID) {
			t.Fatal("Upload mit Fensteranpassungen als tot erkannt")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSSHReviewM2DeadLineNeedsTwoDeadlines prüft M2: Eine tote Leitung (kein
// Verkehr) gilt erst nach ZWEI Fristen in Folge als tot, nicht schon nach der
// ersten (eine einzelne verpasste Frist, etwa nach dem Aufwachen aus dem
// Ruhezustand, löst keinen Reconnect aus). Zeitplan: Senden bei 100 ms, Frist
// 300 ms, tot bei etwa 700 ms; die Untergrenze ist 600 ms.
func TestSSHReviewM2DeadLineNeedsTwoDeadlines(t *testing.T) {
	m, conn, _ := tnKeepaliveRig(t, 100*time.Millisecond, 300*time.Millisecond)
	start := time.Now()
	if tnDeadAfter(m, conn.ID, 4*time.Second) < 0 {
		t.Fatal("tote Leitung nicht erkannt")
	}
	if total := time.Since(start); total < 600*time.Millisecond {
		t.Fatalf("schon nach %v (einer Frist) als tot erkannt, erwartet erst nach zwei Fristen (etwa 700 ms)", total)
	}
}

// TestSSHReviewM2SmallWritesDoNotExtend prüft M2: Kleine Sendungen (500 Bytes
// alle 50 ms, rund 2,5 KiB je Frist) sind kein Lebensbeweis; sie passen auch
// auf toter Leitung in den Sendepuffer. Die Leitung gilt nach etwa 500 ms als
// tot, nicht erst nach den Verlängerungen (1,1 s).
func TestSSHReviewM2SmallWritesDoNotExtend(t *testing.T) {
	m, conn, a := tnKeepaliveRig(t, 100*time.Millisecond, 200*time.Millisecond)
	stop := make(chan struct{})
	defer close(stop)
	tnFeed(stop, 50*time.Millisecond, func() { a.addWritten(500) })
	d := tnDeadAfter(m, conn.ID, 4*time.Second)
	if d < 0 {
		t.Fatal("tote Leitung mit kleinen Sendungen nicht erkannt")
	}
	if d > 950*time.Millisecond {
		t.Fatalf("kleine Sendungen verlängern die Frist: tot erst nach %v (erwartet etwa 500 ms)", d)
	}
}

// ---------- M3: Dial-Frist wächst mit ----------

// tnSetDialMaxWait setzt tunnelDialMaxWait für die Dauer des Tests.
func tnSetDialMaxWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := tunnelDialMaxWait
	tunnelDialMaxWait = d
	t.Cleanup(func() { tunnelDialMaxWait = old })
}

// tnDialDuration misst, wie lange ein hängender Kanal-Aufbau durch den Tunnel
// dauert (Frist 200 ms, Obergrenze 1 s). feed steuert das Lebenszeichen des
// Trackers im Kontext des Tunnels.
//
// @param t - Test
// @param feed - startet die Lebenszeichen (nil = keine)
// @return time.Duration - Dauer bis der Dialer abgebrochen wurde
// @date   2026-12-18 17:10
func tnDialDuration(t *testing.T, feed func(a *linkActivity, stop <-chan struct{})) time.Duration {
	t.Helper()
	tnSetDialTimeout(t, 200*time.Millisecond)
	tnSetDialMaxWait(t, time.Second)
	a := &linkActivity{}
	ctx, cancel := context.WithCancel(withLinkActivity(context.Background(), a))
	defer cancel()
	result := make(chan time.Duration, 1)
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		start := time.Now()
		<-ctx.Done()
		result <- time.Since(start)
		return nil, ctx.Err()
	}
	port := tnFreePort(t)
	ln, err := startTunnelWithDialer(ctx, dial, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	stop := make(chan struct{})
	defer close(stop)
	if feed != nil {
		feed(a, stop)
	}
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case d := <-result:
		return d
	case <-time.After(6 * time.Second):
		t.Fatal("der Kanal-Aufbau wird nie abgebrochen (keine Obergrenze)")
	}
	return 0
}

// TestTunnelDialGraceNoActivityEndsAfterOneStep prüft M3: Ohne Lebenszeichen
// endet der Kanal-Aufbau nach einer Frist (200 ms), nicht später.
func TestTunnelDialGraceNoActivityEndsAfterOneStep(t *testing.T) {
	d := tnDialDuration(t, nil)
	if d < 150*time.Millisecond || d > 700*time.Millisecond {
		t.Fatalf("ohne Lebenszeichen endete der Aufbau nach %v, erwartet etwa 200 ms", d)
	}
}

// TestTunnelDialGraceExtendsWhileReceivingButCapped prüft M3: Kommt alle 50 ms
// etwas an, wird die Frist immer wieder verlängert, aber nur bis zur
// Obergrenze (1 s). Ohne Verlängerung wäre schon nach 200 ms Schluss, ohne
// Obergrenze nie.
func TestTunnelDialGraceExtendsWhileReceivingButCapped(t *testing.T) {
	d := tnDialDuration(t, func(a *linkActivity, stop <-chan struct{}) {
		tnFeed(stop, 50*time.Millisecond, a.touch)
	})
	if d < 900*time.Millisecond || d > 2*time.Second {
		t.Fatalf("mit Empfang endete der Aufbau nach %v, erwartet etwa 1 s (Obergrenze)", d)
	}
}

// TestTunnelDialGraceEndsWhenReceivingStops prüft M3: Hört der Empfang nach
// 450 ms auf, endet der Aufbau bei der nächsten Prüfung ohne Lebenszeichen
// (Prüfungen bei 200, 400, 600, 800 ms: bei 600 ms zählt der Empfang bei
// 450 ms noch, bei 800 ms nicht mehr), also deutlich vor der Obergrenze.
func TestTunnelDialGraceEndsWhenReceivingStops(t *testing.T) {
	d := tnDialDuration(t, func(a *linkActivity, stop <-chan struct{}) {
		start := time.Now()
		tnFeed(stop, 50*time.Millisecond, func() {
			if time.Since(start) < 450*time.Millisecond {
				a.touch()
			}
		})
	})
	if d < 590*time.Millisecond || d > 950*time.Millisecond {
		t.Fatalf("Empfang endete nach 450 ms, der Aufbau nach %v; erwartet 600 bis 800 ms", d)
	}
}

// TestTunnelDialGraceSendProofAlsoExtends prüft M3: Auch ein großer Upload
// (mehr als 16 KiB je Frist fertig gesendet, nichts empfangen) verlängert die
// Frist des Kanal-Aufbaus, begrenzt durch die Obergrenze.
func TestTunnelDialGraceSendProofAlsoExtends(t *testing.T) {
	d := tnDialDuration(t, func(a *linkActivity, stop <-chan struct{}) {
		tnFeed(stop, 20*time.Millisecond, func() { a.addWritten(8 * 1024) })
	})
	if d < 900*time.Millisecond || d > 2*time.Second {
		t.Fatalf("mit Upload endete der Aufbau nach %v, erwartet etwa 1 s (Obergrenze)", d)
	}
}

// ---------- N1 und N2 ----------

// TestSSHReviewN1StaleKeepaliveFailureIgnored prüft N1: Ein verspäteter
// Keepalive-Fehler einer alten Verbindung (anderer Status oder schon
// beendeter Kontext) reißt den gesunden neuen Eintrag nicht ab. Nur ein
// laufender Kontext mit dem aktuellen Status trennt.
func TestSSHReviewN1StaleKeepaliveFailureIgnored(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	defer m.Shutdown()

	_, st1, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseConnection(st1)
	ctx2, st2, err := m.dialSSH(conn, m.buildAutoAuthMethods(conn), 5*time.Second, ClientAuthUnknown)
	if err != nil {
		t.Fatal(err)
	}
	m.registerConnection(conn, st2, "", ctx2)
	defer m.Disconnect(conn.ID)

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	// Fehler der ALTEN Verbindung: anderer Status, Kontext beendet
	m.keepaliveFailedFor(ended, conn.ID, st1, errors.New("veraltet"))
	// anderer Status, aber Kontext läuft noch
	m.keepaliveFailedFor(context.Background(), conn.ID, st1, errors.New("fremder Status"))
	// aktueller Status, aber Kontext beendet
	m.keepaliveFailedFor(ended, conn.ID, st2, errors.New("Kontext beendet"))
	// kein Status überwacht
	m.keepaliveFailedFor(context.Background(), conn.ID, nil, errors.New("ohne Status"))
	// unbekannte ID
	m.keepaliveFailedFor(context.Background(), "gibt-es-nicht", st2, errors.New("unbekannt"))
	time.Sleep(50 * time.Millisecond)
	if !m.IsConnected(conn.ID) {
		t.Fatal("ein veralteter Keepalive-Fehler hat den neuen Eintrag abgerissen")
	}

	// Aktueller Status mit laufendem Kontext: wirkt
	m.keepaliveFailedFor(context.Background(), conn.ID, st2, errors.New("echt"))
	if m.IsConnected(conn.ID) {
		t.Fatal("der echte Keepalive-Fehler wirkt nicht")
	}
}

// TestTunnelDialLimitsCopiedAtStart prüft N2 (nur mit -race aussagekräftig):
// Die Fristen werden beim Start des Tunnels kopiert. Schreibt ein Test (oder
// später eine Einstellung) die Variablen, während 30 Verbindungen
// angenommen werden, darf der Race-Detektor nichts melden.
func TestTunnelDialLimitsCopiedAtStart(t *testing.T) {
	oldTimeout, oldMax := tunnelDialTimeout, tunnelDialMaxWait
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	ln, err := startTunnelWithDialer(ctx, func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("zu")
	}, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	stop := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			tunnelDialTimeout = time.Duration(i%5+1) * time.Second
			tunnelDialMaxWait = time.Duration(i%7+1) * time.Minute
			time.Sleep(time.Millisecond)
		}
	}()
	for i := 0; i < 30; i++ {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		// Der Dialer scheitert sofort: die Verbindung wird gleich beendet
		if _, closed, rerr := tnReadEnd(c, 3*time.Second); !closed {
			t.Fatalf("Verbindung %d blieb offen: %v", i, rerr)
		}
		c.Close()
	}
	close(stop)
	<-writerDone
	tunnelDialTimeout, tunnelDialMaxWait = oldTimeout, oldMax
}

// TestSSHReviewKeepaliveConstants hält die Review-Vorgaben fest: zwei
// verpasste Fristen, drei Verlängerungen nur durch Senden, Sendebeleg ab mehr
// als 16 KiB, Obergrenze des Kanal-Aufbaus 60 s bei 10 s Schrittweite.
func TestSSHReviewKeepaliveConstants(t *testing.T) {
	if keepaliveMaxMissed != 2 {
		t.Errorf("keepaliveMaxMissed = %d, erwartet 2", keepaliveMaxMissed)
	}
	if keepaliveMaxSendOnlyExtensions != 3 {
		t.Errorf("keepaliveMaxSendOnlyExtensions = %d, erwartet 3", keepaliveMaxSendOnlyExtensions)
	}
	if keepaliveSendProofBytes != 16*1024 {
		t.Errorf("keepaliveSendProofBytes = %d, erwartet 16384", keepaliveSendProofBytes)
	}
	if tunnelDialTimeout != 10*time.Second || tunnelDialMaxWait != 60*time.Second {
		t.Errorf("Dial-Fristen %v / %v, erwartet 10 s / 60 s", tunnelDialTimeout, tunnelDialMaxWait)
	}
}
