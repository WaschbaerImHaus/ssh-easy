// Paket main - Gemeinsame Bausteine der Tunnel-Tests (Build 97)
//
// Hintergrund: Nach mehr als 75 s Leerlauf blieben Browser-Anfragen über
// einen ssh-easy-Tunnel "pending", weil das Schließen durch nginx nicht an
// den Browser weitergereicht wurde (Halbschluss). Diese Datei liefert die
// Bausteine für die Tests dazu:
//   - TCP-Paare auf 127.0.0.1 (ein Ende "Programm", ein Ende "Ziel"),
//   - einen In-Prozess-SSH-Server auf 127.0.0.1:0 mit Wegwerf-Host-Key,
//     der Keepalive-Anfragen beantworten oder verschweigen kann und
//     direct-tcpip (Local Port Forwarding) wie sshd bedient,
//   - eine HOME-Umgebung mit Wegwerf-Schlüssel und festem known_hosts.
//
// Sicherheit: Alles bindet nur an 127.0.0.1. Der Host-Key wird fest auf den
// Wegwerf-Schlüssel geprüft (known_hosts bzw. ssh.FixedHostKey), niemals
// InsecureIgnoreHostKey. HOME zeigt auf einen Temp-Ordner, SSH_AUTH_SOCK ist
// leer: Die echten Schlüssel des Rechners werden nie berührt.
//
// @author Kurt Ingwer
// @date   2026-12-18 14:20
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// tnTCPPair liefert zwei verbundene TCP-Enden auf 127.0.0.1 (a = Dial-Seite,
// b = Accept-Seite). Beide werden am Testende geschlossen.
//
// @param t - Test
// @return *net.TCPConn - Dial-Seite
// @return *net.TCPConn - Accept-Seite
// @date   2026-12-18 14:20
func tnTCPPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()
	a, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b := <-accepted
	if b == nil {
		a.Close()
		t.Fatal("Accept lieferte keine Verbindung")
	}
	t.Cleanup(func() { a.Close(); b.Close() })
	return a.(*net.TCPConn), b.(*net.TCPConn)
}

// tnReadEnd liest, bis die Gegenseite endet oder die Frist abläuft.
// closed ist true bei EOF und bei jedem Fehler außer der Zeitüberschreitung
// (also auch bei RST); false heißt: Die Verbindung blieb offen.
//
// @param c - Verbindung
// @param d - längste Wartezeit
// @return string - bis dahin gelesene Daten
// @return bool - Verbindung beendet (EOF oder Fehler, kein Zeitlimit)
// @return error - nil bei EOF, sonst der Lesefehler
// @date   2026-12-18 14:20
func tnReadEnd(c net.Conn, d time.Duration) (string, bool, error) {
	c.SetReadDeadline(time.Now().Add(d))
	defer c.SetReadDeadline(time.Time{})
	data, err := io.ReadAll(c)
	if err != nil && errors.Is(err, os.ErrDeadlineExceeded) {
		return string(data), false, err
	}
	return string(data), true, err
}

// tnNoHalfClose versteckt CloseWrite einer Verbindung (Ziel, das nur ganz
// geschlossen werden kann). Durch die Einbettung des Interface-Typs hat
// der Wrapper nur noch die Methoden von net.Conn.
type tnNoHalfClose struct{ net.Conn }

// tnFreePort liefert einen gerade freien Port auf 127.0.0.1.
//
// @param t - Test
// @return int - Portnummer
// @date   2026-12-18 14:20
func tnFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

// tnPortClosed meldet, ob auf 127.0.0.1:port niemand mehr lauscht. Geprüft
// wird durch einen Bindeversuch, nicht durch einen Verbindungsaufbau: Eine
// Verbindung zu einem noch offenen Tunnel-Port würde im Tunnel eine
// Goroutine (handle) anlegen, die ohne Gleichlaufpunkt zum Test weiterlaufen
// kann (und tunnelDialTimeout liest). Das stört die Race-Prüfung späterer Tests.
//
// @param port - Portnummer
// @return bool - true, wenn der Port frei zum Binden ist
// @date   2026-12-18 14:20
func tnPortClosed(port int) bool {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// tnWaitFor fragt eine Bedingung alle 10 ms ab, bis sie wahr wird oder die
// Frist abläuft.
//
// @param d - längste Wartezeit
// @param cond - Bedingung
// @return bool - Bedingung wurde wahr
// @date   2026-12-18 14:20
func tnWaitFor(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---------- In-Prozess-SSH-Server ----------

// tnSSHServer ist ein Mini-SSH-Server auf 127.0.0.1:0 mit Wegwerf-Host-Key.
// Er nimmt nur den einen Client-Schlüssel an, lehnt Sitzungskanäle ab und
// bedient direct-tcpip nur zu 127.0.0.1 (wie "ssh -L" gegen sshd).
type tnSSHServer struct {
	// addr - "127.0.0.1:<Port>" des Servers
	addr string
	// hostKey - Wegwerf-Host-Key
	hostKey ssh.Signer
	// answer - Keepalive-Anfragen beantworten (false = nie antworten, tote Leitung)
	answer atomic.Bool
	// accepted - Anzahl abgeschlossener SSH-Anmeldungen
	accepted atomic.Int32
	// ln - Listener (wird am Testende geschlossen)
	ln net.Listener
	// mu schützt conns
	mu sync.Mutex
	// conns - alle angenommenen SSH-Verbindungen (werden am Testende geschlossen)
	conns []*ssh.ServerConn
}

// tnStartSSHServer startet den Server; nur clientPub darf sich anmelden.
//
// @param t - Test
// @param clientPub - erlaubter öffentlicher Schlüssel des Clients
// @return *tnSSHServer - laufender Server
// @date   2026-12-18 14:20
func tnStartSSHServer(t *testing.T, clientPub ssh.PublicKey) *tnSSHServer {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	srv := &tnSSHServer{hostKey: hostSigner}
	srv.answer.Store(true)

	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), clientPub.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("unbekannter Schlüssel")
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.ln = ln
	srv.addr = ln.Addr().String()
	t.Cleanup(func() {
		ln.Close()
		srv.mu.Lock()
		for _, c := range srv.conns {
			c.Close()
		}
		srv.mu.Unlock()
	})

	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serve(raw, cfg)
		}
	}()
	return srv
}

// serve bedient eine SSH-Verbindung: Global Requests (Keepalive) und Kanäle.
//
// @param raw - rohe TCP-Verbindung
// @param cfg - Serverkonfiguration
// @date   2026-12-18 14:20
func (s *tnSSHServer) serve(raw net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(raw, cfg)
	if err != nil {
		raw.Close()
		return
	}
	s.mu.Lock()
	s.conns = append(s.conns, sc)
	s.mu.Unlock()
	s.accepted.Add(1)
	defer sc.Close()

	go func() {
		for r := range reqs {
			// Stumme Leitung: nie antworten (auch nicht mit "false")
			if s.answer.Load() && r.WantReply {
				r.Reply(true, nil)
			}
		}
	}()
	for nc := range chans {
		if nc.ChannelType() != "direct-tcpip" {
			// Jede Ablehnung ist eine Antwort an den Client (= Datenfluss)
			nc.Reject(ssh.Prohibited, "nur direct-tcpip")
			continue
		}
		go tnForward(nc)
	}
}

// tnForward verbindet einen direct-tcpip-Kanal mit dem Ziel und gibt den
// Halbschluss in beide Richtungen weiter, wie sshd es tut: Schließt das Ziel
// seine Senderichtung, geht ein Kanal-EOF zum Client; ein Kanal-EOF vom Client
// wird zum FIN am Ziel. Nur Ziele auf 127.0.0.1 werden bedient.
//
// @param nc - eingehende Kanalanfrage
// @date   2026-12-18 14:20
func tnForward(nc ssh.NewChannel) {
	var req struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	if err := ssh.Unmarshal(nc.ExtraData(), &req); err != nil || req.Host != "127.0.0.1" {
		nc.Reject(ssh.ConnectionFailed, "nur 127.0.0.1")
		return
	}
	target, err := net.Dial("tcp", net.JoinHostPort(req.Host, strconv.Itoa(int(req.Port))))
	if err != nil {
		nc.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	ch, chReqs, err := nc.Accept()
	if err != nil {
		target.Close()
		return
	}
	go ssh.DiscardRequests(chReqs)

	finished := make(chan struct{}, 2)
	go func() {
		io.Copy(ch, target)
		ch.CloseWrite()
		finished <- struct{}{}
	}()
	go func() {
		io.Copy(target, ch)
		if tc, ok := target.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
		finished <- struct{}{}
	}()
	<-finished
	<-finished
	ch.Close()
	target.Close()
}

// tnEnv richtet HOME im Temp-Ordner mit Wegwerf-Schlüssel ein und schaltet den
// SSH-Agent ab. Liefert den Signer des Client-Schlüssels und den HOME-Pfad.
//
// @param t - Test (setzt HOME und SSH_AUTH_SOCK bis zum Ende)
// @return ssh.Signer - Signer des Client-Schlüssels
// @return string - HOME-Ordner
// @date   2026-12-18 14:20
func tnEnv(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(home, ".ssh", "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0600); err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer, home
}

// tnManager baut einen SSHManager und die Verbindung zum Testserver. Der
// Host-Key des Servers steht fest in known_hosts (nur dieser Schlüssel wird
// akzeptiert).
//
// @param t - Test
// @param srv - Testserver
// @param home - HOME-Ordner aus tnEnv
// @return *SSHManager - Manager (Logger nil)
// @return Connection - Verbindung mit ID "tn"
// @date   2026-12-18 14:20
func tnManager(t *testing.T, srv *tnSSHServer, home string) (*SSHManager, Connection) {
	t.Helper()
	host, portText, err := net.SplitHostPort(srv.addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	line := knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, srv.hostKey.PublicKey())
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(line+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m := NewSSHManager(nil)
	conn := Connection{
		ID: "tn", Name: "tn", Host: host, Port: port, User: "u",
		KeyPath: filepath.Join(home, ".ssh", "id_ed25519"),
	}
	return m, conn
}

// tnDialClient meldet sich direkt (ohne SSHManager) am Testserver an und
// prüft den Host-Key fest gegen den Wegwerf-Schlüssel.
//
// @param t - Test
// @param srv - Testserver
// @param signer - Client-Schlüssel
// @return *ssh.Client - verbundener Client (wird am Testende geschlossen)
// @date   2026-12-18 14:20
func tnDialClient(t *testing.T, srv *tnSSHServer, signer ssh.Signer) *ssh.Client {
	t.Helper()
	client, err := ssh.Dial("tcp", srv.addr, &ssh.ClientConfig{
		User:            "u",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(srv.hostKey.PublicKey()),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}
