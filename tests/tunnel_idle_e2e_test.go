// Paket main - Regressionstests: Leerlauf-Schließen durch das Ziel kommt beim
// lokalen Programm an (Build 97, Kernszenario des Feldfehlers)
//
// Feldfehler: Ein Browser griff über einen ssh-easy-Tunnel auf phpMyAdmin
// (nginx) zu. Nach mehr als 75 s Leerlauf blieben Anfragen "pending", weil
// nginx die Keep-Alive-Verbindung schloss, ssh-easy das aber nicht an den
// Browser weiterreichte.
//
// Die Tests bilden das mit echten Teilen nach: ein HTTP-Server mit kurzem
// IdleTimeout als Ziel, ein In-Prozess-SSH-Server (direct-tcpip mit
// Halbschluss wie sshd), ein echter ssh.Client und der echte Tunnel
// (startTunnel bzw. über den SSHManager). Alles nur auf 127.0.0.1; der
// Host-Key ist fest auf den Wegwerf-Schlüssel gepinnt.
//
// @author Kurt Ingwer
// @date   2026-12-18 15:15
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/knownhosts"
)

// tnIdleTimeout ist der Leerlauf, nach dem der HTTP-Server (wie nginx mit
// keepalive_timeout) die Verbindung schließt.
const tnIdleTimeout = time.Second

// tnHTTPServer startet einen HTTP-Server mit tnIdleTimeout auf 127.0.0.1 und
// zählt die Anfragen.
//
// @param t - Test
// @return int - Port
// @return *atomic.Int64 - Zähler der bearbeiteten Anfragen
// @date   2026-12-18 15:15
func tnHTTPServer(t *testing.T) (int, *atomic.Int64) {
	t.Helper()
	hits := &atomic.Int64{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		IdleTimeout: tnIdleTimeout,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			fmt.Fprintf(w, "ok %s\n", r.URL.Path)
		}),
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().(*net.TCPAddr).Port, hits
}

// tnRawIdleProbe führt das Kernszenario auf Socket-Ebene aus: persistente
// Verbindung durch den Tunnel, 1. Anfrage, dann Leerlauf länger als der
// IdleTimeout des Servers. Der Client MUSS das Schließen als EOF sehen, bevor
// er die 2. Anfrage schickt (sonst hält ein Browser die tote Verbindung für
// lebendig und wartet "pending").
//
// @param t - Test
// @param tunnelPort - lokaler Tunnel-Port
// @date   2026-12-18 15:15
func tnRawIdleProbe(t *testing.T, tunnelPort int) {
	t.Helper()
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(tunnelPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	br := bufio.NewReader(c)

	fmt.Fprintf(c, "GET /one HTTP/1.1\r\nHost: x\r\nConnection: keep-alive\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("Antwort 1: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "ok /one\n" {
		t.Fatalf("Antwort 1: %q", body)
	}

	// Leerlauf: Der Server schließt nach tnIdleTimeout. Das EOF muss hier
	// ankommen, und zwar ohne dass der Client etwas sendet.
	start := time.Now()
	c.SetReadDeadline(time.Now().Add(tnIdleTimeout + 5*time.Second))
	_, perr := br.Peek(1)
	waited := time.Since(start)
	if !errors.Is(perr, io.EOF) {
		t.Fatalf("Client sieht nach %v Leerlauf kein EOF (Peek: %v): Das Schließen des Ziels wird nicht weitergereicht", waited.Round(time.Millisecond), perr)
	}
	if waited > tnIdleTimeout+3*time.Second {
		t.Fatalf("EOF erst nach %v, der Server schließt nach %v", waited, tnIdleTimeout)
	}
}

// tnClientIdleProbe führt das Kernszenario mit einem net/http-Client aus:
// 1. Anfrage, Leerlauf länger als der IdleTimeout, 2. Anfrage. Der Client muss
// die geschlossene Verbindung bemerkt haben (zweite Anfrage auf NEUER
// Verbindung, nicht in die tote hineingeschrieben) und die 2. Antwort sofort
// bekommen, nicht erst nach dem Zeitlimit.
//
// @param t - Test
// @param tunnelPort - lokaler Tunnel-Port
// @param hits - Zähler des HTTP-Servers
// @date   2026-12-18 15:15
func tnClientIdleProbe(t *testing.T, tunnelPort int, hits *atomic.Int64) {
	t.Helper()
	tr := &http.Transport{MaxIdleConnsPerHost: 1}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	base := "http://127.0.0.1:" + strconv.Itoa(tunnelPort) + "/"
	hitsBefore := hits.Load()

	resp, err := client.Get(base + "a")
	if err != nil {
		t.Fatalf("GET 1: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	time.Sleep(tnIdleTimeout + 1500*time.Millisecond)

	var reused atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) }}
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), http.MethodGet, base+"b", nil)
	start := time.Now()
	resp, err = client.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("GET 2 nach Leerlauf: %v (nach %v)", err, elapsed)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "ok /b\n" {
		t.Fatalf("Antwort 2: %q", body)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("2. Antwort erst nach %v, erwartet sofort", elapsed)
	}
	if reused.Load() {
		t.Fatal("Client schrieb die 2. Anfrage in die tote Verbindung (das Schließen kam nicht an)")
	}
	if got := hits.Load() - hitsBefore; got != 2 {
		t.Fatalf("Server bearbeitete %d Anfragen, erwartet 2", got)
	}
}

// TestTunnelIdleCloseReachesClientRawSocket ist die E2E-Regression (Fall 14,
// Socket-Ebene) mit echtem ssh.Client und startTunnel: Der Server schließt die
// ruhende Verbindung nach 1 s, der Client sieht EOF.
func TestTunnelIdleCloseReachesClientRawSocket(t *testing.T) {
	signer, _ := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	client := tnDialClient(t, srv, signer)
	httpPort, _ := tnHTTPServer(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	ln, err := startTunnel(ctx, client, TunnelConfig{LocalPort: port, RemotePort: httpPort, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	tnRawIdleProbe(t, port)
}

// TestTunnelIdleCloseNetHTTPClientGetsSecondAnswerImmediately ist die E2E-
// Regression (Fall 14, net/http-Client): Die 2. Anfrage nach dem Leerlauf
// geht auf eine neue Verbindung und wird sofort beantwortet.
func TestTunnelIdleCloseNetHTTPClientGetsSecondAnswerImmediately(t *testing.T) {
	signer, _ := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	client := tnDialClient(t, srv, signer)
	httpPort, hits := tnHTTPServer(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	ln, err := startTunnel(ctx, client, TunnelConfig{LocalPort: port, RemotePort: httpPort, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	tnClientIdleProbe(t, port, hits)
}

// TestTunnelIdleCloseThroughSSHManager prüft dasselbe Szenario über den
// Produktivweg: SSHManager.ConnectAuto richtet den Tunnel ein (known_hosts mit
// dem festen Wegwerf-Host-Key, eigener Schlüssel, kein Agent).
func TestTunnelIdleCloseThroughSSHManager(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	httpPort, hits := tnHTTPServer(t)
	port := tnFreePort(t)
	conn.Tunnels = []TunnelConfig{{LocalPort: port, RemotePort: httpPort, Enabled: true}}
	defer m.Shutdown()
	status, err := m.ConnectAuto(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect(conn.ID)
	if len(status.TunnelErrors) != 0 {
		t.Fatalf("Tunnelfehler: %v", status.TunnelErrors)
	}
	tnRawIdleProbe(t, port)
	tnClientIdleProbe(t, port, hits)
}

// TestTunnelUploadAfterTargetEOFThroughRealChannel prüft über einen echten
// SSH-Kanal: Schickt das Ziel Antwort und EOF, bevor der Client fertig
// gesendet hat (z. B. früher Fehler 413 bei einem Upload), muss der Client das
// EOF sehen UND danach seine 2 MiB vollständig loswerden; der Halbschluss darf
// die Gegenrichtung nicht abschneiden.
func TestTunnelUploadAfterTargetEOFThroughRealChannel(t *testing.T) {
	signer, _ := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	client := tnDialClient(t, srv, signer)

	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	received := make(chan int64, 1)
	go func() {
		c, err := target.Accept()
		if err != nil {
			received <- -1
			return
		}
		defer c.Close()
		c.Write([]byte("fertig\n"))
		c.(*net.TCPConn).CloseWrite()
		n, _ := io.Copy(io.Discard, c)
		received <- n
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	ln, err := startTunnel(ctx, client, TunnelConfig{LocalPort: port, RemotePort: target.Addr().(*net.TCPAddr).Port, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go func() {
		chunk := make([]byte, 64*1024)
		for i := 0; i < 32; i++ { // 2 MiB
			if _, err := c.Write(chunk); err != nil {
				return
			}
		}
		c.(*net.TCPConn).CloseWrite()
	}()
	got, closed, rerr := tnReadEnd(c, 10*time.Second)
	if got != "fertig\n" || !closed || rerr != nil {
		t.Fatalf("Gruß %q, beendet=%v, err=%v (erwartet fertig + sauberes EOF)", got, closed, rerr)
	}
	select {
	case n := <-received:
		if n != 2<<20 {
			t.Fatalf("Ziel erhielt %d von %d Bytes (Upload abgeschnitten)", n, 2<<20)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Ziel hat das Ende des Uploads nie gesehen")
	}
}

// TestTunnelRejectedChannelClosesLocalConnection prüft über einen echten
// SSH-Kanal: Lauscht auf dem Server nichts am Zielport, lehnt der Server den
// Kanal ab; der lokale Client sieht sofort ein Ende statt zu warten.
func TestTunnelRejectedChannelClosesLocalConnection(t *testing.T) {
	signer, _ := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	client := tnDialClient(t, srv, signer)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	ln, err := startTunnel(ctx, client, TunnelConfig{LocalPort: port, RemotePort: tnFreePort(t), Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	if _, closed, rerr := tnReadEnd(c, 5*time.Second); !closed {
		t.Fatalf("lokale Verbindung blieb offen: %v", rerr)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("Ende erst nach %v", time.Since(start))
	}
}

// TestTunnelServerKeyIsPinnedInTestKit stellt sicher, dass die Testumgebung
// den Host-Key wirklich prüft (kein InsecureIgnoreHostKey im Testaufbau): Nennt
// known_hosts für die Adresse des Servers einen ANDEREN Schlüssel, darf sich der
// Manager nicht verbinden (MITM-Warnung). So bleibt auch der Testaufbau selbst
// der Projektregel treu.
func TestTunnelServerKeyIsPinnedInTestKit(t *testing.T) {
	signer, home := tnEnv(t)
	srv := tnStartSSHServer(t, signer.PublicKey())
	other := tnStartSSHServer(t, signer.PublicKey())
	m, conn := tnManager(t, srv, home)
	line := knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, other.hostKey.PublicKey())
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(line+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown()
	if _, err := m.ConnectAuto(conn); err == nil {
		defer m.Disconnect(conn.ID)
		t.Fatal("Verbindung trotz fremdem Host-Key in known_hosts zustande gekommen")
	}
}
