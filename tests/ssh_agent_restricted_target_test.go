// Paket main - Tests: Ziel des eingeschränkten Agenten (Build 94, T1)
//
// Prüft src/ssh_agent_restricted_target.go und die Merker in src/ssh_manager.go
// (Testfälle TF1.7 und TF1.8 des Plans research/plan-build94.md):
//   - TF1.7 targetKnownHostsFrom/TargetKnownHosts: genau eine Zeile
//     "ssh-easy-target <Typ> <Base64>" für den Host-Key von Server 2, auch
//     bei gehashten Einträgen, Mustern und Port; falscher Port, anderer Schlüssel,
//     @revoked, @cert-authority, Host-Zertifikat, leere/fehlende Datei -> Fehler
//   - TF1.8 NewAgentTarget gegen einen In-Prozess-SSH-Server (nur 127.0.0.1):
//     Anmeldung per Schlüsseldatei -> Pfad und Schlüssel; Passwort und
//     System-Agent -> ErrNoTargetKey; ausgetauschte, gelöschte, verschlüsselte
//     oder umgelenkte Schlüsseldatei -> ErrTargetKeyChanged; nach Close()
//     oder Verbindungsende ist der Eintrag weg
//   - die Merker recordClientHostKey, recordClientKeyAuth, recordKeyAuthFromMethod
//
// Der Test-Server (b94AuthServer) ist ein eigener kleiner SSH-Server mit
// Schlüssel- und Passwort-Anmeldung; startSFTPTestServer kennt nur Passwörter.
//
// @author Kurt Ingwer
// @date   2026-12-04 12:30
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	sshagent "golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// ---------------------------------------------------------------------------
// Bausteine
// ---------------------------------------------------------------------------

// b94AuthLine liefert "<Typ> <Base64>" eines öffentlichen Schlüssels ohne Zeilenende.
func b94AuthLine(key ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

// b94KnownHosts schreibt eine known_hosts-Datei und liefert den Pfad.
func b94KnownHosts(t testing.TB, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// b94TargetFor baut ein Ziel für Host/Port mit gegebenem Host-Key.
func b94TargetFor(t testing.TB, host string, port int, hostKey ssh.PublicKey) *AgentTarget {
	t.Helper()
	tg, err := newAgentTargetFromSigner("bob", host, port, hostKey, "/pfad/zum/schluessel", b94Signer(t))
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

// b94HostCert baut ein Host-Zertifikat für key (von einer Wegwerf-CA signiert).
func b94HostCert(t testing.TB, key ssh.PublicKey) *ssh.Certificate {
	t.Helper()
	cert := &ssh.Certificate{Key: key, CertType: ssh.HostCert, ValidBefore: ssh.CertTimeInfinity, ValidPrincipals: []string{"srv2.example"}}
	if err := cert.SignCert(rand.Reader, b94Signer(t)); err != nil {
		t.Fatal(err)
	}
	return cert
}

// b94HomeEnv richtet ein leeres Home ein (HOME, USERPROFILE), ohne System-Agent.
func b94HomeEnv(t testing.TB) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	// ~/.ssh-easy muss es geben, sonst schreibt der Logger nichts
	for _, dir := range []string{".ssh", ".ssh-easy"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// b94WriteKeyFile schreibt einen privaten Ed25519-Schlüssel im OpenSSH-Format
// (optional mit Passphrase) und liefert den Pfad.
func b94WriteKeyFile(t testing.TB, path string, priv ed25519.PrivateKey, passphrase string) string {
	t.Helper()
	var block *pem.Block
	var err error
	if passphrase != "" {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	} else {
		block, err = ssh.MarshalPrivateKey(priv, "")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// b94AuthServer ist ein In-Prozess-SSH-Server auf 127.0.0.1 mit Schlüssel-
// und Passwort-Anmeldung (Passwort "pw"). Er nimmt keine Kanäle an.
type b94AuthServer struct {
	host ssh.Signer
	ln   net.Listener
	port int
	mu   sync.Mutex
	keys []ssh.PublicKey
	open []net.Conn
}

// startB94AuthServer startet den Server; authorized sind die erlaubten Schlüssel.
func startB94AuthServer(t testing.TB, authorized ...ssh.PublicKey) *b94AuthServer {
	t.Helper()
	srv := &b94AuthServer{host: b94Signer(t), keys: authorized}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			srv.mu.Lock()
			defer srv.mu.Unlock()
			for _, k := range srv.keys {
				if bytes.Equal(k.Marshal(), key.Marshal()) {
					return nil, nil
				}
			}
			return nil, errors.New("Schlüssel nicht erlaubt")
		},
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if string(pw) == "pw" {
				return nil, nil
			}
			return nil, errors.New("falsches Passwort")
		},
	}
	cfg.AddHostKey(srv.host)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.ln = ln
	srv.port = ln.Addr().(*net.TCPAddr).Port
	t.Cleanup(func() {
		_ = ln.Close()
		srv.dropAll()
	})
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			srv.mu.Lock()
			srv.open = append(srv.open, nc)
			srv.mu.Unlock()
			go func() {
				conn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					_ = nc.Close()
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					_ = ch.Reject(ssh.Prohibited, "keine Kanäle")
				}
			}()
		}
	}()
	return srv
}

// dropAll trennt alle bestehenden Verbindungen (Ende von Server 2).
func (s *b94AuthServer) dropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.open {
		_ = c.Close()
	}
	s.open = nil
}

// conn baut die Verbindungsbeschreibung für ssh-easy.
func (s *b94AuthServer) conn(id, keyPath string) Connection {
	return Connection{ID: id, Name: id, Host: "127.0.0.1", Port: s.port, User: "bob", KeyPath: keyPath}
}

// b94Connect verbindet über SSHManager.ConnectStandalone und schließt am Testende.
func b94Connect(t testing.TB, m *SSHManager, conn Connection, password string) *ssh.Client {
	t.Helper()
	c, err := m.ConnectStandalone(conn, password)
	if err != nil {
		t.Fatalf("Verbindung zu %s: %v", conn.ID, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// b94RegistryHasUser meldet, ob die Merkliste einen Eintrag für diesen
// Benutzernamen enthält (jeder Test nimmt einen eigenen, damit Einträge
// früherer Tests mit wiederverwendetem Port nicht stören).
func b94RegistryHasUser(user string) bool {
	clientAuthRegistry.mu.Lock()
	defer clientAuthRegistry.mu.Unlock()
	for _, info := range clientAuthRegistry.m {
		if info.User == user {
			return true
		}
	}
	return false
}

// b94UniqueUser liefert einen zufälligen Benutzernamen für einen Test.
func b94UniqueUser(t testing.TB) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "u" + hex.EncodeToString(b)
}

// ---------------------------------------------------------------------------
// TF1.7 - known_hosts-Zeile für Server 1
// ---------------------------------------------------------------------------

// TestTargetKnownHostsLineForms prüft TF1.7: Für jede Eintragsform, die
// ssh/knownhosts für Host und Port von Server 2 kennt, kommt genau EINE Zeile
// "ssh-easy-target <Typ> <Base64>\n" heraus: Klartext mit und ohne Port,
// gehasht (|1|...), Kommaliste, Muster, IPv4.
func TestTargetKnownHostsLineForms(t *testing.T) {
	hostKey := b94Signer(t).PublicKey()
	auth := b94AuthLine(hostKey)
	for _, tc := range []struct {
		name string
		host string
		port int
		file string
	}{
		{"Klartext, Port 22", "srv2.example", 22, "srv2.example " + auth},
		{"Klartext, anderer Port", "srv2.example", 2223, "[srv2.example]:2223 " + auth},
		{"gehasht, Port 22", "srv2.example", 22, knownhosts.HashHostname(knownhosts.Normalize("srv2.example:22")) + " " + auth},
		{"gehasht, anderer Port", "srv2.example", 2223, knownhosts.HashHostname(knownhosts.Normalize("srv2.example:2223")) + " " + auth},
		{"Kommaliste", "srv2.example", 22, "other.example,srv2.example,192.0.2.7 " + auth},
		{"Kommaliste mit Port", "srv2.example", 2223, "[other.example]:2223,[srv2.example]:2223 " + auth},
		{"Muster *", "srv2.example", 22, "*.example " + auth},
		{"Muster ?", "srv2.example", 22, "srv?.example " + auth},
		{"Muster mit Port", "srv2.example", 2223, "[*.example]:2223 " + auth},
		{"IPv4", "192.0.2.7", 22, "192.0.2.7 " + auth},
		{"IPv4 mit Port", "192.0.2.7", 2223, "[192.0.2.7]:2223 " + auth},
		{"mit Kommentar am Zeilenende", "srv2.example", 22, "srv2.example " + auth + " Kommentar am Ende"},
		{"zwischen fremden Zeilen", "srv2.example", 22, "# Kommentarzeile\n\nother.example " + b94AuthLine(b94Signer(t).PublicKey()) + "\nsrv2.example " + auth + "\nthird.example " + b94AuthLine(b94Signer(t).PublicKey()) + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := b94KnownHosts(t, tc.file+"\n")
			line, err := targetKnownHostsFrom(path, b94TargetFor(t, tc.host, tc.port, hostKey))
			if err != nil {
				t.Fatalf("Fehler: %v", err)
			}
			want := "ssh-easy-target " + auth + "\n"
			if string(line) != want {
				t.Errorf("Zeile = %q, erwartet %q", line, want)
			}
			if strings.Contains(string(line), tc.host) {
				t.Error("der echte Hostname darf in der Zeile für Server 1 nicht stehen")
			}
		})
	}
}

// TestTargetKnownHostsLineWorksForOpenSSHAlias prüft, dass die Zeile auch
// taugt: Mit knownhosts geladen, akzeptiert sie unter dem Alias genau den
// Host-Key von Server 2 und lehnt jeden anderen ab.
func TestTargetKnownHostsLineWorksForOpenSSHAlias(t *testing.T) {
	hostKey := b94Signer(t).PublicKey()
	path := b94KnownHosts(t, "[srv2.example]:2223 "+b94AuthLine(hostKey)+"\n")
	line, err := targetKnownHostsFrom(path, b94TargetFor(t, "srv2.example", 2223, hostKey))
	if err != nil {
		t.Fatal(err)
	}
	check, err := knownhosts.New(b94KnownHosts(t, string(line)))
	if err != nil {
		t.Fatalf("erzeugte Zeile nicht lesbar: %v", err)
	}
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	if err := check("ssh-easy-target:22", remote, hostKey); err != nil {
		t.Errorf("richtiger Host-Key unter dem Alias abgelehnt: %v", err)
	}
	if err := check("ssh-easy-target:22", remote, b94Signer(t).PublicKey()); err == nil {
		t.Error("fremder Host-Key unter dem Alias akzeptiert")
	}
	if err := check("srv2.example:2223", remote, hostKey); err == nil {
		t.Error("Zeile gilt auch für den echten Hostnamen (sollte nur der Alias sein)")
	}
}

// TestTargetKnownHostsOnlyMatchingKeyTypeLine prüft: Stehen für Server 2 mehrere
// Schlüsseltypen in known_hosts, kommt nur der Schlüssel heraus, den ssh-easy
// bei SEINER Verbindung akzeptiert hat (nicht alle Zeilen, nicht der RSA-Schlüssel).
func TestTargetKnownHostsOnlyMatchingKeyTypeLine(t *testing.T) {
	hostKey := b94Signer(t).PublicKey()
	rsaKey := b94RSA(t, 0).PublicKey()
	path := b94KnownHosts(t, "srv2.example "+b94AuthLine(rsaKey)+"\nsrv2.example "+b94AuthLine(hostKey)+"\nsrv2.example "+b94AuthLine(b94ECDSA(t).PublicKey())+"\n")
	line, err := targetKnownHostsFrom(path, b94TargetFor(t, "srv2.example", 22, hostKey))
	if err != nil {
		t.Fatal(err)
	}
	if string(line) != "ssh-easy-target "+b94AuthLine(hostKey)+"\n" || bytes.Count(line, []byte("\n")) != 1 {
		t.Errorf("Zeile = %q", line)
	}
	// Und umgekehrt: akzeptierter RSA-Schlüssel -> RSA-Zeile
	line, err = targetKnownHostsFrom(path, b94TargetFor(t, "srv2.example", 22, rsaKey))
	if err != nil || !strings.HasPrefix(string(line), "ssh-easy-target ssh-rsa ") {
		t.Errorf("RSA-Zeile = %q, %v", line, err)
	}
}

// TestTargetKnownHostsRejections prüft TF1.7: In allen diesen Fällen enthält
// die lokale known_hosts den Host-Key von Server 2 NICHT (oder nicht gültig)
// -> ErrNoKnownHostsEntry und keine Ausgabe (-> Rückfall auf den PC-Weg).
func TestTargetKnownHostsRejections(t *testing.T) {
	hostKey := b94Signer(t).PublicKey()
	auth := b94AuthLine(hostKey)
	otherAuth := b94AuthLine(b94Signer(t).PublicKey())
	for _, tc := range []struct {
		name string
		file string
		host string
		port int
	}{
		{"falscher Port", "[srv2.example]:2224 " + auth, "srv2.example", 2223},
		{"Port fehlt (Eintrag nur für 22)", "srv2.example " + auth, "srv2.example", 2223},
		{"Eintrag mit Port, gefragt Port 22", "[srv2.example]:2223 " + auth, "srv2.example", 22},
		{"anderer Host", "other.example " + auth, "srv2.example", 22},
		{"anderer Schlüssel (Host-Key geändert)", "srv2.example " + otherAuth, "srv2.example", 22},
		{"gehasht, falscher Port", knownhosts.HashHostname(knownhosts.Normalize("srv2.example:2224")) + " " + auth, "srv2.example", 2223},
		{"widerrufen", "@revoked srv2.example " + auth, "srv2.example", 22},
		{"widerrufen mit Muster", "@revoked * " + auth, "srv2.example", 22},
		{"gültig, aber danach widerrufen", "srv2.example " + auth + "\n@revoked srv2.example " + auth, "srv2.example", 22},
		{"widerrufen, danach gültig", "@revoked srv2.example " + auth + "\nsrv2.example " + auth, "srv2.example", 22},
		{"nur @cert-authority (fremde CA)", "@cert-authority srv2.example " + otherAuth, "srv2.example", 22},
		{"leere Datei", "", "srv2.example", 22},
		{"nur Kommentare", "# nichts\n# hier\n", "srv2.example", 22},
		{"beschädigte Zeile", "srv2.example\n", "srv2.example", 22},
		{"Host mit Zeilenumbruch", "srv2.example " + auth, "srv2.example\nssh-easy-target " + otherAuth, 22},
		{"Host mit Leerzeichen", "srv2.example " + auth, "srv2.example evil", 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := b94KnownHosts(t, tc.file+"\n")
			tg := b94TargetFor(t, tc.host, tc.port, hostKey)
			line, err := targetKnownHostsFrom(path, tg)
			if !errors.Is(err, ErrNoKnownHostsEntry) {
				t.Fatalf("erwartet ErrNoKnownHostsEntry, bekam %v (Zeile %q)", err, line)
			}
			if len(line) != 0 {
				t.Errorf("trotz Fehler eine Ausgabe: %q", line)
			}
		})
	}
}

// TestTargetKnownHostsMissingAndBrokenFile prüft: Fehlende Datei, Verzeichnis
// statt Datei und leerer Pfad ergeben ErrNoKnownHostsEntry statt eines Absturzes.
func TestTargetKnownHostsMissingAndBrokenFile(t *testing.T) {
	tg := b94TargetFor(t, "srv2.example", 22, b94Signer(t).PublicKey())
	dir := t.TempDir()
	for name, path := range map[string]string{
		"fehlt":        filepath.Join(dir, "gibt-es-nicht"),
		"ist Ordner":   dir,
		"leerer Pfad":  "",
		"Pfad mit NUL": filepath.Join(dir, "a\x00b"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := targetKnownHostsFrom(path, tg); !errors.Is(err, ErrNoKnownHostsEntry) {
				t.Errorf("erwartet ErrNoKnownHostsEntry, bekam %v", err)
			}
		})
	}
}

// TestTargetKnownHostsInvalidTargets prüft die Eingabeprüfung: unvollständige
// Ziele ergeben ErrNoKnownHostsEntry, auch mit einem Host-Zertifikat als
// Host-Key (die Zeile für Server 1 deckte Zertifikate nicht ab).
func TestTargetKnownHostsInvalidTargets(t *testing.T) {
	hostKey := b94Signer(t).PublicKey()
	path := b94KnownHosts(t, "srv2.example "+b94AuthLine(hostKey)+"\n")
	good := b94TargetFor(t, "srv2.example", 22, hostKey)
	with := func(f func(*AgentTarget)) *AgentTarget {
		cp := *good
		f(&cp)
		return &cp
	}
	for name, tg := range map[string]*AgentTarget{
		"nil":             nil,
		"ohne Host-Key":   with(func(a *AgentTarget) { a.HostKey = nil }),
		"ohne Host":       with(func(a *AgentTarget) { a.Host = "" }),
		"Port 0":          with(func(a *AgentTarget) { a.Port = 0 }),
		"Port -1":         with(func(a *AgentTarget) { a.Port = -1 }),
		"Port 65536":      with(func(a *AgentTarget) { a.Port = 65536 }),
		"Host-Zertifikat": with(func(a *AgentTarget) { a.HostKey = b94HostCert(t, hostKey) }),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := targetKnownHostsFrom(path, tg); !errors.Is(err, ErrNoKnownHostsEntry) {
				t.Errorf("erwartet ErrNoKnownHostsEntry, bekam %v", err)
			}
		})
	}
	// Sanity: das unveränderte Ziel funktioniert
	if _, err := targetKnownHostsFrom(path, good); err != nil {
		t.Errorf("gültiges Ziel abgelehnt: %v", err)
	}
}

// TestNewAgentTargetFromSignerValidation prüft die Bauteile: Leere oder
// ungültige Angaben ergeben ErrNoTargetKey, ein Host-Zertifikat
// ErrNoKnownHostsEntry; Grenzports 1 und 65535 sind erlaubt.
func TestNewAgentTargetFromSignerValidation(t *testing.T) {
	signer, hostKey := b94Signer(t), b94Signer(t).PublicKey()
	for name, call := range map[string]func() (*AgentTarget, error){
		"ohne Benutzer": func() (*AgentTarget, error) { return newAgentTargetFromSigner("", "h", 22, hostKey, "/k", signer) },
		"ohne Host":     func() (*AgentTarget, error) { return newAgentTargetFromSigner("u", "", 22, hostKey, "/k", signer) },
		"Port 0":        func() (*AgentTarget, error) { return newAgentTargetFromSigner("u", "h", 0, hostKey, "/k", signer) },
		"Port -1":       func() (*AgentTarget, error) { return newAgentTargetFromSigner("u", "h", -1, hostKey, "/k", signer) },
		"Port 65536":    func() (*AgentTarget, error) { return newAgentTargetFromSigner("u", "h", 65536, hostKey, "/k", signer) },
		"ohne Host-Key": func() (*AgentTarget, error) { return newAgentTargetFromSigner("u", "h", 22, nil, "/k", signer) },
		"ohne Signer":   func() (*AgentTarget, error) { return newAgentTargetFromSigner("u", "h", 22, hostKey, "/k", nil) },
	} {
		if tg, err := call(); !errors.Is(err, ErrNoTargetKey) || tg != nil {
			t.Errorf("%s: erwartet ErrNoTargetKey ohne Ziel, bekam %v / %v", name, tg, err)
		}
	}
	if tg, err := newAgentTargetFromSigner("u", "h", 22, b94HostCert(t, hostKey), "/k", signer); !errors.Is(err, ErrNoKnownHostsEntry) || tg != nil {
		t.Errorf("Host-Zertifikat: erwartet ErrNoKnownHostsEntry, bekam %v / %v", tg, err)
	}
	for _, port := range []int{1, 22, 65535} {
		tg, err := newAgentTargetFromSigner("u", "h", port, hostKey, "/k", signer)
		if err != nil || tg.Port != port || tg.PublicKey == nil || !bytes.Equal(tg.PublicKey.Marshal(), signer.PublicKey().Marshal()) {
			t.Errorf("Port %d: %v / %v", port, tg, err)
		}
	}
}

// TestTargetKnownHostsFromHome prüft TargetKnownHosts (~/.ssh/known_hosts):
// mit Eintrag eine Zeile, ohne Datei und ohne Eintrag ErrNoKnownHostsEntry.
func TestTargetKnownHostsFromHome(t *testing.T) {
	home := b94HomeEnv(t)
	hostKey := b94Signer(t).PublicKey()
	tg := b94TargetFor(t, "srv2.example", 2223, hostKey)
	if _, err := TargetKnownHosts(tg); !errors.Is(err, ErrNoKnownHostsEntry) {
		t.Errorf("ohne known_hosts: erwartet ErrNoKnownHostsEntry, bekam %v", err)
	}
	kh := filepath.Join(home, ".ssh", "known_hosts")
	if err := os.WriteFile(kh, []byte("[other.example]:2223 "+b94AuthLine(hostKey)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := TargetKnownHosts(tg); !errors.Is(err, ErrNoKnownHostsEntry) {
		t.Errorf("ohne Eintrag: erwartet ErrNoKnownHostsEntry, bekam %v", err)
	}
	if err := os.WriteFile(kh, []byte("[srv2.example]:2223 "+b94AuthLine(hostKey)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := TargetKnownHosts(tg)
	if err != nil || string(line) != "ssh-easy-target "+b94AuthLine(hostKey)+"\n" {
		t.Errorf("Zeile = %q, %v", line, err)
	}
}

// ---------------------------------------------------------------------------
// TF1.8 - Anmeldung merken
// ---------------------------------------------------------------------------

// TestAgentTargetFromKeyFileLogin prüft TF1.8: Nach der Anmeldung per
// Schlüsseldatei kennt die Merkliste Pfad, öffentlichen Schlüssel, Host-Key,
// Benutzer, Host und Port; NewAgentTarget liefert daraus das Ziel, und der
// eingeschränkte Agent signiert damit eine Anmeldung bei genau diesem Server.
func TestAgentTargetFromKeyFileLogin(t *testing.T) {
	home := b94HomeEnv(t)
	userSigner, userPriv := b94Ed25519(t)
	keyPath := b94WriteKeyFile(t, filepath.Join(home, "schluessel", "id_server2"), userPriv, "")
	srv := startB94AuthServer(t, userSigner.PublicKey())
	m := NewSSHManager(NewLogger())
	c := b94Connect(t, m, srv.conn("s2", keyPath), "")

	info, ok := LookupClientAuth(c)
	if !ok {
		t.Fatal("Verbindung nicht in der Merkliste")
	}
	if info.KeyPath != keyPath {
		t.Errorf("KeyPath = %q, erwartet %q", info.KeyPath, keyPath)
	}
	if info.PublicKey == nil || !bytes.Equal(info.PublicKey.Marshal(), userSigner.PublicKey().Marshal()) {
		t.Error("öffentlicher Schlüssel der Anmeldung stimmt nicht")
	}
	if info.HostKey == nil || !bytes.Equal(info.HostKey.Marshal(), srv.host.PublicKey().Marshal()) {
		t.Error("Host-Key stimmt nicht mit dem des Servers überein")
	}
	if info.User != "bob" || info.Host != "127.0.0.1" || info.Port != srv.port {
		t.Errorf("Benutzer/Host/Port = %s/%s/%d", info.User, info.Host, info.Port)
	}
	// Lookup liefert eine Kopie
	info.KeyPath = "/geaendert"
	if again, _ := LookupClientAuth(c); again.KeyPath != keyPath {
		t.Error("Änderung an der Kopie hat die Merkliste verändert")
	}

	target, err := NewAgentTarget(c)
	if err != nil {
		t.Fatal(err)
	}
	if target.User != "bob" || target.Host != "127.0.0.1" || target.Port != srv.port || target.KeyPath != keyPath {
		t.Errorf("Ziel: %s@%s:%d %s", target.User, target.Host, target.Port, target.KeyPath)
	}
	if !bytes.Equal(target.HostKey.Marshal(), srv.host.PublicKey().Marshal()) || !bytes.Equal(target.PublicKey.Marshal(), userSigner.PublicKey().Marshal()) {
		t.Error("Schlüssel im Ziel stimmen nicht")
	}

	// Ende zu Ende: Freigabe aus dem Ziel signiert für genau diesen Server
	ra, err := NewRestrictedAgent(target, RestrictedAgentOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ra.Close()
	e := &b94Env{user: userSigner, host: srv.host, other: b94Signer(t), sid: bytes.Repeat([]byte{5}, 32)}
	conn := e.bound(t, ra)
	data := e.validUA()
	sig, err := conn.Sign(userSigner.PublicKey(), data)
	if err != nil || userSigner.PublicKey().Verify(data, sig) != nil {
		t.Fatalf("Signieren mit dem Ziel aus der Anmeldung: %v", err)
	}

	// Und die known_hosts-Zeile für Server 1 kommt aus dem TOFU-Eintrag der Anmeldung
	line, err := TargetKnownHosts(target)
	if err != nil || string(line) != "ssh-easy-target "+b94AuthLine(srv.host.PublicKey())+"\n" {
		t.Errorf("known_hosts-Zeile = %q, %v", line, err)
	}
}

// TestAgentTargetFromDiscoveredKey prüft TF1.8 für den Fall ohne eingetragenen
// Schlüssel: Findet die automatische Anmeldung einen Schlüssel in ~/.ssh,
// wird dessen Pfad gemerkt.
func TestAgentTargetFromDiscoveredKey(t *testing.T) {
	home := b94HomeEnv(t)
	userSigner, userPriv := b94Ed25519(t)
	keyPath := b94WriteKeyFile(t, filepath.Join(home, ".ssh", "id_ed25519"), userPriv, "")
	srv := startB94AuthServer(t, userSigner.PublicKey())
	m := NewSSHManager(NewLogger())
	c := b94Connect(t, m, srv.conn("s2", ""), "")
	info, ok := LookupClientAuth(c)
	if !ok || info.KeyPath == "" {
		t.Fatalf("Schlüsseldatei nicht gemerkt: %+v", info)
	}
	a, errA := os.Stat(info.KeyPath)
	b, errB := os.Stat(keyPath)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Errorf("gemerkter Pfad %q ist nicht %q", info.KeyPath, keyPath)
	}
	if _, err := NewAgentTarget(c); err != nil {
		t.Errorf("NewAgentTarget: %v", err)
	}
}

// TestAgentTargetFromCachedMethod prüft den Zweig "gecachte Methode": Die
// zweite Verbindung derselben ID nimmt den Auth-Cache (key:<Pfad>) und merkt
// die Schlüsseldatei trotzdem.
func TestAgentTargetFromCachedMethod(t *testing.T) {
	home := b94HomeEnv(t)
	userSigner, userPriv := b94Ed25519(t)
	keyPath := b94WriteKeyFile(t, filepath.Join(home, "id_cached"), userPriv, "")
	srv := startB94AuthServer(t, userSigner.PublicKey())
	m := NewSSHManager(NewLogger())
	first := b94Connect(t, m, srv.conn("cached", keyPath), "")
	if _, err := NewAgentTarget(first); err != nil {
		t.Fatalf("erste Verbindung: %v", err)
	}
	second := b94Connect(t, m, srv.conn("cached", keyPath), "")
	info, ok := LookupClientAuth(second)
	if !ok || info.KeyPath != keyPath || info.PublicKey == nil {
		t.Fatalf("zweite Verbindung (Cache): %+v", info)
	}
	logData, _ := os.ReadFile(filepath.Join(home, ".ssh-easy", "ssh-easy.log"))
	if !strings.Contains(string(logData), "Gecachte Methode erfolgreich") {
		t.Error("die zweite Verbindung hat den Auth-Cache nicht benutzt (Test prüft den falschen Zweig)")
	}
	if _, err := NewAgentTarget(second); err != nil {
		t.Errorf("NewAgentTarget nach Cache-Anmeldung: %v", err)
	}
}

// TestAgentTargetPasswordLoginHasNoKey prüft TF1.8: Eine Passwort-Anmeldung
// kennt den Host-Key, aber keinen Schlüssel -> ErrNoTargetKey (Rückfall).
// Das Passwort selbst darf nirgends in der Merkliste stehen.
func TestAgentTargetPasswordLoginHasNoKey(t *testing.T) {
	b94HomeEnv(t)
	srv := startB94AuthServer(t)
	m := NewSSHManager(NewLogger())
	c := b94Connect(t, m, srv.conn("pw", ""), "pw")
	info, ok := LookupClientAuth(c)
	if !ok || info.HostKey == nil {
		t.Fatalf("Host-Key der Passwort-Verbindung nicht gemerkt: %+v", info)
	}
	if info.KeyPath != "" || info.PublicKey != nil {
		t.Errorf("Passwort-Anmeldung hat einen Schlüssel hinterlassen: %+v", info)
	}
	if _, err := NewAgentTarget(c); !errors.Is(err, ErrNoTargetKey) {
		t.Errorf("erwartet ErrNoTargetKey, bekam %v", err)
	}
}

// TestAgentTargetSystemAgentLoginHasNoKey prüft TF1.8 und das Versprechen
// "kein Zugriff auf deinen echten Agenten": Eine Anmeldung über den System-
// Agenten hinterlässt keinen Schlüssel -> ErrNoTargetKey.
func TestAgentTargetSystemAgentLoginHasNoKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("System-Agent über Unix-Socket")
	}
	home := b94HomeEnv(t)
	agentSigner, agentPriv := b94Ed25519(t)
	// Eigener kurzer Socket-Pfad (Unix-Sockets vertragen höchstens ~100 Zeichen)
	sockDir, err := os.MkdirTemp("", "ag")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	ln, err := net.Listen("unix", filepath.Join(sockDir, "a.sock"))
	if err != nil {
		t.Skipf("Unix-Socket nicht möglich: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	keyring := sshagent.NewKeyring()
	if err := keyring.Add(sshagent.AddedKey{PrivateKey: agentPriv}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = sshagent.ServeAgent(keyring, nc); _ = nc.Close() }()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", ln.Addr().String())
	_ = home
	srv := startB94AuthServer(t, agentSigner.PublicKey())
	m := NewSSHManager(NewLogger())
	c := b94Connect(t, m, srv.conn("agent", ""), "")
	info, ok := LookupClientAuth(c)
	if !ok || info.HostKey == nil {
		t.Fatalf("Verbindung nicht gemerkt: %+v", info)
	}
	if info.KeyPath != "" || info.PublicKey != nil {
		t.Errorf("Agent-Anmeldung hat einen Schlüssel hinterlassen: %+v", info)
	}
	if _, err := NewAgentTarget(c); !errors.Is(err, ErrNoTargetKey) {
		t.Errorf("erwartet ErrNoTargetKey, bekam %v", err)
	}
}

// TestAgentTargetUnknownClient prüft TF1.8: Eine Verbindung, die ssh-easy nicht
// aufgebaut hat (und nil), ist unbekannt -> ErrNoTargetKey, kein Absturz.
func TestAgentTargetUnknownClient(t *testing.T) {
	b94HomeEnv(t)
	srv := startB94AuthServer(t)
	if _, err := NewAgentTarget(nil); !errors.Is(err, ErrNoTargetKey) {
		t.Errorf("nil: erwartet ErrNoTargetKey, bekam %v", err)
	}
	if _, ok := LookupClientAuth(nil); ok {
		t.Error("nil darf nicht in der Merkliste stehen")
	}
	foreign, err := ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.port)), &ssh.ClientConfig{
		User:            "bob",
		Auth:            []ssh.AuthMethod{ssh.Password("pw")},
		HostKeyCallback: ssh.FixedHostKey(srv.host.PublicKey()),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if _, ok := LookupClientAuth(foreign); ok {
		t.Error("fremde Verbindung steht in der Merkliste")
	}
	if _, err := NewAgentTarget(foreign); !errors.Is(err, ErrNoTargetKey) {
		t.Errorf("fremde Verbindung: erwartet ErrNoTargetKey, bekam %v", err)
	}
}

// TestAgentTargetKeyFileChanged prüft TF1.8: Die Schlüsseldatei wird bei jedem
// NewAgentTarget NEU gelesen. Ausgetauscht, gelöscht, verschlüsselt, leer,
// kaputt, durch einen Link oder Ordner ersetzt -> ErrTargetKeyChanged
// (Rückfall); ohne Inhalt der Datei in der Fehlermeldung. Wieder
// hergestellt -> geht wieder.
func TestAgentTargetKeyFileChanged(t *testing.T) {
	home := b94HomeEnv(t)
	userSigner, userPriv := b94Ed25519(t)
	keyPath := b94WriteKeyFile(t, filepath.Join(home, "id_login"), userPriv, "")
	original, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := startB94AuthServer(t, userSigner.PublicKey())
	m := NewSSHManager(NewLogger())
	c := b94Connect(t, m, srv.conn("changed", keyPath), "")
	if _, err := NewAgentTarget(c); err != nil {
		t.Fatalf("Ausgangslage: %v", err)
	}
	restore := func() {
		_ = os.RemoveAll(keyPath)
		if err := os.WriteFile(keyPath, original, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, otherPriv := b94Ed25519(t)
	const marker = "GEHEIMER-INHALT-4711"

	cases := map[string]func(){
		"durch anderen Schlüssel ersetzt": func() { b94WriteKeyFile(t, keyPath+".neu", otherPriv, ""); _ = os.Rename(keyPath+".neu", keyPath) },
		"gelöscht":                        func() { _ = os.Remove(keyPath) },
		"leer":                            func() { _ = os.WriteFile(keyPath, nil, 0o600) },
		"Müll mit Marker":                 func() { _ = os.WriteFile(keyPath, []byte(marker+"\nkein Schlüssel\n"), 0o600) },
		"abgeschnitten":                   func() { _ = os.WriteFile(keyPath, original[:len(original)/2], 0o600) },
		"mit Passphrase verschlüsselt": func() {
			b94WriteKeyFile(t, keyPath+".neu", userPriv, "passphrase")
			_ = os.Rename(keyPath+".neu", keyPath)
		},
		"durch Ordner ersetzt": func() { _ = os.Remove(keyPath); _ = os.Mkdir(keyPath, 0o700) },
	}
	if runtime.GOOS != "windows" {
		cases["durch Link auf denselben Schlüssel ersetzt"] = func() {
			// Link auf eine Datei mit dem RICHTIGEN Schlüssel: trotzdem abgelehnt
			real := filepath.Join(home, "id_real")
			_ = os.WriteFile(real, original, 0o600)
			_ = os.Remove(keyPath)
			if err := os.Symlink(real, keyPath); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			change()
			defer restore()
			target, err := NewAgentTarget(c)
			if !errors.Is(err, ErrTargetKeyChanged) {
				t.Fatalf("erwartet ErrTargetKeyChanged, bekam %v", err)
			}
			if target != nil {
				t.Error("trotz Fehler ein Ziel geliefert")
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("Fehlermeldung enthält den Dateiinhalt: %v", err)
			}
		})
	}
	// Nach dem Zurücksetzen und bei gleichem Inhalt (neu geschrieben, neue
	// Zeitmarke) geht es wieder: es zählt der Schlüssel, nicht die Datei
	restore()
	if _, err := NewAgentTarget(c); err != nil {
		t.Errorf("nach Wiederherstellung: %v", err)
	}
}

// TestAgentTargetEntryRemovedWhenConnectionEnds prüft TF1.8: Der Eintrag
// verschwindet mit der Verbindung - bei Close() und wenn Server 2 trennt.
// Danach ist NewAgentTarget ErrNoTargetKey. Andere Verbindungen bleiben stehen.
func TestAgentTargetEntryRemovedWhenConnectionEnds(t *testing.T) {
	home := b94HomeEnv(t)
	userSigner, userPriv := b94Ed25519(t)
	keyPath := b94WriteKeyFile(t, filepath.Join(home, "id_login"), userPriv, "")
	srvA := startB94AuthServer(t, userSigner.PublicKey())
	srvB := startB94AuthServer(t, userSigner.PublicKey())
	m := NewSSHManager(NewLogger())
	a := b94Connect(t, m, srvA.conn("a", keyPath), "")
	b := b94Connect(t, m, srvB.conn("b", keyPath), "")
	for name, c := range map[string]*ssh.Client{"A": a, "B": b} {
		if _, ok := LookupClientAuth(c); !ok {
			t.Fatalf("Verbindung %s nicht gemerkt", name)
		}
	}

	// A: Close()
	_ = a.Close()
	b94Eventually(t, "Eintrag von A nach Close() weg", func() bool { _, ok := LookupClientAuth(a); return !ok })
	if _, err := NewAgentTarget(a); !errors.Is(err, ErrNoTargetKey) {
		t.Errorf("A nach Close: erwartet ErrNoTargetKey, bekam %v", err)
	}
	if _, ok := LookupClientAuth(b); !ok {
		t.Fatal("Eintrag von B verschwand mit A")
	}
	// B: Server trennt
	srvB.dropAll()
	b94Eventually(t, "Eintrag von B nach Trennung weg", func() bool { _, ok := LookupClientAuth(b); return !ok })
	if _, err := NewAgentTarget(b); !errors.Is(err, ErrNoTargetKey) {
		t.Errorf("B nach Trennung: erwartet ErrNoTargetKey, bekam %v", err)
	}
}

// TestClientAuthFailedConnectLeavesNoEntry prüft: Eine fehlgeschlagene
// Anmeldung (falsches Passwort, nicht erlaubter Schlüssel) hinterlässt nichts
// in der Merkliste.
func TestClientAuthFailedConnectLeavesNoEntry(t *testing.T) {
	home := b94HomeEnv(t)
	_, strangerPriv := b94Ed25519(t)
	keyPath := b94WriteKeyFile(t, filepath.Join(home, "id_fremd"), strangerPriv, "")
	srv := startB94AuthServer(t) // erlaubt keinen Schlüssel
	m := NewSSHManager(NewLogger())
	user := b94UniqueUser(t)
	badPW, badKey := srv.conn("bad-pw", ""), srv.conn("bad-key", keyPath)
	badPW.User, badKey.User = user, user
	if c, err := m.ConnectStandalone(badPW, "falsch"); err == nil {
		_ = c.Close()
		t.Fatal("falsches Passwort wurde akzeptiert")
	}
	if c, err := m.ConnectStandalone(badKey, ""); err == nil {
		_ = c.Close()
		t.Fatal("nicht erlaubter Schlüssel wurde akzeptiert")
	}
	time.Sleep(50 * time.Millisecond) // späte Aufräumer abwarten
	if b94RegistryHasUser(user) {
		t.Error("fehlgeschlagene Anmeldung hat einen Eintrag hinterlassen")
	}
}

// TestRecordClientAuthHelpers prüft die Merker einzeln: Nichts wird ohne
// Host-Key-Eintrag vermerkt; leere Pfade, fehlende Schlüssel, der Cache-Name
// "agent" und fremde Namen ändern nichts; nur "key:<Pfad>" mit Schlüssel.
func TestRecordClientAuthHelpers(t *testing.T) {
	b94HomeEnv(t)
	srv := startB94AuthServer(t)
	m := NewSSHManager(NewLogger())
	c := b94Connect(t, m, srv.conn("helpers", ""), "pw")
	pub := b94Signer(t).PublicKey()
	keyPath := filepath.Join(t.TempDir(), "id_x")

	// Ohne Eintrag: nichts passiert (kein Absturz, kein neuer Eintrag)
	forgetClientAuth(c)
	recordClientKeyAuth(c, keyPath, pub)
	recordKeyAuthFromMethod(c, "key:"+keyPath, pub)
	if _, ok := LookupClientAuth(c); ok {
		t.Fatal("Schlüssel ohne Host-Key-Eintrag vermerkt")
	}
	recordClientHostKey(nil, Connection{User: "u", Host: "h", Port: 1}, pub)
	recordClientHostKey(c, Connection{User: "u", Host: "h", Port: 1}, nil)
	if _, ok := LookupClientAuth(c); ok {
		t.Fatal("nil-Parameter erzeugten einen Eintrag")
	}
	recordClientKeyAuth(nil, keyPath, pub)

	// Mit Eintrag
	recordClientHostKey(c, Connection{User: "u", Host: "h", Port: 7}, pub)
	info, ok := LookupClientAuth(c)
	if !ok || info.User != "u" || info.Host != "h" || info.Port != 7 || info.KeyPath != "" {
		t.Fatalf("Host-Key-Eintrag: %+v", info)
	}
	for name, call := range map[string]func(){
		"leerer Pfad":         func() { recordClientKeyAuth(c, "", pub) },
		"ohne Schlüssel":      func() { recordClientKeyAuth(c, keyPath, nil) },
		"Methode agent":       func() { recordKeyAuthFromMethod(c, "agent", pub) },
		"Methode ohne key:":   func() { recordKeyAuthFromMethod(c, keyPath, pub) },
		"key: ohne Schlüssel": func() { recordKeyAuthFromMethod(c, "key:"+keyPath, nil) },
		"leere Methode":       func() { recordKeyAuthFromMethod(c, "", pub) },
	} {
		call()
		if got, _ := LookupClientAuth(c); got.KeyPath != "" || got.PublicKey != nil {
			t.Errorf("%s: Schlüssel wurde trotzdem vermerkt: %+v", name, got)
		}
	}
	recordKeyAuthFromMethod(c, "key:"+keyPath, pub)
	if got, _ := LookupClientAuth(c); got.KeyPath != keyPath || got.PublicKey == nil || !bytes.Equal(got.PublicKey.Marshal(), pub.Marshal()) {
		t.Errorf("key:<Pfad> nicht vermerkt: %+v", got)
	}
}

// TestRecordClientHostKeyConcurrent prüft mit -race: Viele Verbindungen
// werden gleichzeitig eingetragen, abgefragt und vergessen.
func TestRecordClientHostKeyConcurrent(t *testing.T) {
	b94HomeEnv(t)
	srv := startB94AuthServer(t)
	m := NewSSHManager(NewLogger())
	user := b94UniqueUser(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			conn := srv.conn("conc"+strconv.Itoa(i), "")
			conn.User = user
			c, err := m.ConnectStandalone(conn, "pw")
			if err != nil {
				t.Errorf("Verbindung %d: %v", i, err)
				return
			}
			if _, ok := LookupClientAuth(c); !ok {
				t.Errorf("Verbindung %d nicht gemerkt", i)
			}
			_ = c.Close()
		}(i)
	}
	wg.Wait()
	b94Eventually(t, "alle Einträge nach Close entfernt", func() bool { return !b94RegistryHasUser(user) })
}

// ---------------------------------------------------------------------------
// TF4.12 - Anmeldeart der Verbindung (ClientAuthMethod)
// ---------------------------------------------------------------------------

// b94KIServer ist ein In-Prozess-SSH-Server (nur 127.0.0.1), der NUR
// Keyboard-Interactive anbietet. mode "frage": eine Frage, richtige Antwort
// "pw"; "info": nur ein Hinweistext ohne Frage, danach angenommen.
func b94KIServer(t testing.TB, mode string) (port int, hostKey ssh.PublicKey) {
	t.Helper()
	host := b94Signer(t)
	cfg := &ssh.ServerConfig{
		KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			if mode == "info" {
				_, err := client("", "Willkommen auf dem Testserver", nil, nil)
				return nil, err
			}
			answers, err := client("", "", []string{"Passwort: "}, []bool{false})
			if err != nil {
				return nil, err
			}
			if len(answers) == 1 && answers[0] == "pw" {
				return nil, nil
			}
			return nil, errors.New("falsche Antwort")
		},
	}
	cfg.AddHostKey(host)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				conn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					_ = nc.Close()
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					_ = ch.Reject(ssh.Prohibited, "keine Kanäle")
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, host.PublicKey()
}

// b94StartAgent startet einen System-Agenten mit einem Schlüssel auf einem
// Unix-Socket (kurzer Pfad), setzt SSH_AUTH_SOCK und liefert den öffentlichen
// Schlüssel. Ohne Unix-Sockets: Skip.
func b94StartAgent(t *testing.T) ssh.PublicKey {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("System-Agent über Unix-Socket")
	}
	signer, priv := b94Ed25519(t)
	sockDir, err := os.MkdirTemp("", "ag")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	ln, err := net.Listen("unix", filepath.Join(sockDir, "a.sock"))
	if err != nil {
		t.Skipf("Unix-Socket nicht möglich: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	keyring := sshagent.NewKeyring()
	if err := keyring.Add(sshagent.AddedKey{PrivateKey: priv}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = sshagent.ServeAgent(keyring, nc); _ = nc.Close() }()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", ln.Addr().String())
	return signer.PublicKey()
}

// TestClientAuthMethodStrings prüft die festen Namen der Anmeldearten (Log und
// Fehlersuche) und dass der Nullwert „unbekannt“ ist: Wer nichts einträgt,
// verhält sich wie bisher.
func TestClientAuthMethodStrings(t *testing.T) {
	var zero ClientAuthMethod
	if zero != ClientAuthUnknown {
		t.Errorf("Nullwert = %v, erwartet ClientAuthUnknown", zero)
	}
	for m, want := range map[ClientAuthMethod]string{
		ClientAuthUnknown: "unknown", ClientAuthPassword: "password", ClientAuthAgent: "agent", ClientAuthKeyFile: "keyfile",
		ClientAuthMethod(99): "unknown", ClientAuthMethod(-1): "unknown",
	} {
		if got := m.String(); got != want {
			t.Errorf("%d.String() = %q, erwartet %q", int(m), got, want)
		}
	}
}

// TestClientAuthMethodFromCacheKey prüft die Übersetzung des Auth-Cache-
// Schlüssels in die Anmeldeart: "agent" -> Agent, "key:<Pfad>" -> Schlüsseldatei,
// alles andere (leer, „key:“ ohne Pfad, Passwort, fremde Namen, andere
// Schreibweise) -> unbekannt. Falsch positiv wäre gefährlich: Eine Passwort-
// Anmeldung darf nie als Schlüsseldatei gelten.
func TestClientAuthMethodFromCacheKey(t *testing.T) {
	for in, want := range map[string]ClientAuthMethod{
		"agent": ClientAuthAgent, "key:/home/u/.ssh/id": ClientAuthKeyFile, "key:x": ClientAuthKeyFile,
		"": ClientAuthUnknown, "key:": ClientAuthUnknown, "password": ClientAuthUnknown, "Agent": ClientAuthUnknown,
		"KEY:/x": ClientAuthUnknown, " agent": ClientAuthUnknown, "agent ": ClientAuthUnknown, "keyfile": ClientAuthUnknown,
	} {
		if got := clientAuthMethodFromCacheKey(in); got != want {
			t.Errorf("clientAuthMethodFromCacheKey(%q) = %v, erwartet %v", in, got, want)
		}
	}
}

// TestLegacyClientAuthMethod prüft die Anmeldeart für Connect (Legacy): Schlüssel
// -> Schlüsseldatei, Agent -> Agent, Passwort bewusst unbekannt (fail-safe:
// ssh.Password verrät nicht, ob der Server das Passwort verlangt hat).
func TestLegacyClientAuthMethod(t *testing.T) {
	for typ, want := range map[AuthMethod]ClientAuthMethod{
		AuthKey: ClientAuthKeyFile, AuthAgent: ClientAuthAgent, AuthPassword: ClientAuthUnknown, AuthMethod("sonstwas"): ClientAuthUnknown, AuthMethod(""): ClientAuthUnknown,
	} {
		if got := legacyClientAuthMethod(typ); got != want {
			t.Errorf("legacyClientAuthMethod(%q) = %v, erwartet %v", typ, got, want)
		}
	}
}

// TestClientAuthMethodRegisteredByLogin prüft TF4.12 mit echten Anmeldungen
// über ConnectStandalone: Schlüsseldatei (eingetragen, gefunden in ~/.ssh,
// aus dem Auth-Cache) -> Schlüsseldatei; Passwort -> Passwort. Der Merker
// stimmt also mit dem überein, was der Server tatsächlich angenommen hat.
func TestClientAuthMethodRegisteredByLogin(t *testing.T) {
	home := b94HomeEnv(t)
	userSigner, userPriv := b94Ed25519(t)
	keyPath := b94WriteKeyFile(t, filepath.Join(home, "schluessel", "id_server"), userPriv, "")
	srv := startB94AuthServer(t, userSigner.PublicKey())
	m := NewSSHManager(NewLogger())

	if got := ClientAuthMethodOf(b94Connect(t, m, srv.conn("s-key", keyPath), "")); got != ClientAuthKeyFile {
		t.Errorf("Schlüsseldatei eingetragen: %v, erwartet keyfile", got)
	}
	// Gleiche ID noch einmal: jetzt aus dem Auth-Cache
	if got := ClientAuthMethodOf(b94Connect(t, m, srv.conn("s-key", keyPath), "")); got != ClientAuthKeyFile {
		t.Errorf("Schlüsseldatei aus dem Cache: %v, erwartet keyfile", got)
	}
	if got := ClientAuthMethodOf(b94Connect(t, m, srv.conn("s-pw", ""), "pw")); got != ClientAuthPassword {
		t.Errorf("Passwort: %v, erwartet password", got)
	}
}

// TestClientAuthMethodDiscoveredKey prüft den Fall „Schlüssel in ~/.ssh
// gefunden“: Die Art ist Schlüsseldatei, auch ohne eingetragenen Pfad.
func TestClientAuthMethodDiscoveredKey(t *testing.T) {
	home := b94HomeEnv(t)
	userSigner, userPriv := b94Ed25519(t)
	b94WriteKeyFile(t, filepath.Join(home, ".ssh", "id_ed25519"), userPriv, "")
	srv := startB94AuthServer(t, userSigner.PublicKey())
	m := NewSSHManager(NewLogger())
	if got := ClientAuthMethodOf(b94Connect(t, m, srv.conn("s-disc", ""), "")); got != ClientAuthKeyFile {
		t.Errorf("gefundener Schlüssel: %v, erwartet keyfile", got)
	}
}

// TestClientAuthMethodSystemAgent prüft: Eine Anmeldung über den System-Agenten
// ist „Agent“ - frisch gefunden und aus dem Auth-Cache; ein Schlüssel wird dabei
// NICHT vermerkt.
func TestClientAuthMethodSystemAgent(t *testing.T) {
	b94HomeEnv(t)
	pub := b94StartAgent(t)
	srv := startB94AuthServer(t, pub)
	m := NewSSHManager(NewLogger())
	first := b94Connect(t, m, srv.conn("s-agent", ""), "")
	if got := ClientAuthMethodOf(first); got != ClientAuthAgent {
		t.Errorf("Agent frisch: %v, erwartet agent", got)
	}
	second := b94Connect(t, m, srv.conn("s-agent", ""), "")
	if got := ClientAuthMethodOf(second); got != ClientAuthAgent {
		t.Errorf("Agent aus dem Cache: %v, erwartet agent", got)
	}
	if info, _ := LookupClientAuth(second); info.KeyPath != "" || info.PublicKey != nil {
		t.Errorf("Agent-Anmeldung hinterließ einen Schlüssel: %+v", info)
	}
}

// TestClientAuthMethodPasswordNeverAsked prüft die Vorsicht beim Passwort: Nimmt
// der Server die Anmeldung schon mit „none“ an, wurde das Passwort nie
// abgefragt - die Art bleibt „unbekannt“ (nie fälschlich „Passwort“). Ein Server mit nur
// Keyboard-Interactive und einer Frage ergibt „Passwort“, ein Server, der nur
// einen Hinweistext zeigt, bleibt „unbekannt“.
func TestClientAuthMethodPasswordNeverAsked(t *testing.T) {
	b94HomeEnv(t)
	m := NewSSHManager(NewLogger())

	none := dxStartSSH(t, func(e *dxExec) { e.exit(0) })
	conn := Connection{ID: "none", Name: "none", Host: "127.0.0.1", Port: none.port, User: "bob"}
	// Host-Key des Wegwerf-Servers in known_hosts bekannt machen (TOFU-Frage vermeiden)
	b94TrustHost(t, none.port, none.hostKey.PublicKey())
	if got := ClientAuthMethodOf(b94Connect(t, m, conn, "geheim")); got != ClientAuthUnknown {
		t.Errorf("Server ohne Anmeldung: %v, erwartet unknown", got)
	}

	port, hostKey := b94KIServer(t, "frage")
	b94TrustHost(t, port, hostKey)
	if got := ClientAuthMethodOf(b94Connect(t, m, Connection{ID: "ki", Name: "ki", Host: "127.0.0.1", Port: port, User: "bob"}, "pw")); got != ClientAuthPassword {
		t.Errorf("Keyboard-Interactive mit Frage: %v, erwartet password", got)
	}

	port2, hostKey2 := b94KIServer(t, "info")
	b94TrustHost(t, port2, hostKey2)
	if got := ClientAuthMethodOf(b94Connect(t, m, Connection{ID: "ki2", Name: "ki2", Host: "127.0.0.1", Port: port2, User: "bob"}, "pw")); got != ClientAuthUnknown {
		t.Errorf("Keyboard-Interactive ohne Frage: %v, erwartet unknown", got)
	}
}

// b94TrustHost trägt den Host-Key eines Wegwerf-Servers in die known_hosts des
// Test-Homes ein, damit die Anmeldung ohne Rückfrage zum neuen Host-Key läuft.
func b94TrustHost(t testing.TB, port int, key ssh.PublicKey) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	line := knownhosts.Line([]string{net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}, key)
	f, err := os.OpenFile(filepath.Join(home, ".ssh", "known_hosts"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

// TestClientAuthMethodLegacyConnect prüft Connect (Legacy, ohne Auto-Auth):
// Schlüssel -> Schlüsseldatei, Agent -> Agent, Passwort -> unbekannt (auch
// bei richtigem Passwort: fail-safe, die Art ließe sich nicht belegen).
func TestClientAuthMethodLegacyConnect(t *testing.T) {
	home := b94HomeEnv(t)
	userSigner, userPriv := b94Ed25519(t)
	keyPath := b94WriteKeyFile(t, filepath.Join(home, "id_legacy"), userPriv, "")
	agentPub := b94StartAgent(t)
	srv := startB94AuthServer(t, userSigner.PublicKey(), agentPub)
	m := NewSSHManager(NewLogger())
	t.Cleanup(m.DisconnectAll)
	for _, tc := range []struct {
		name string
		typ  AuthMethod
		pw   string
		want ClientAuthMethod
	}{
		{"legacy-key", AuthKey, "", ClientAuthKeyFile},
		{"legacy-agent", AuthAgent, "", ClientAuthAgent},
		{"legacy-pw", AuthPassword, "pw", ClientAuthUnknown},
	} {
		conn := srv.conn(tc.name, keyPath)
		conn.AuthType = tc.typ
		status, err := m.Connect(conn, tc.pw)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := ClientAuthMethodOf(status.SSHClient); got != tc.want {
			t.Errorf("%s: Anmeldeart %v, erwartet %v", tc.name, got, tc.want)
		}
	}
}

// TestClientAuthMethodConnectWithPassword prüft ConnectWithPassword (registrierte
// Verbindung per Passwort): Anmeldeart Passwort; ein falsches Passwort ergibt
// keinen Eintrag.
func TestClientAuthMethodConnectWithPassword(t *testing.T) {
	b94HomeEnv(t)
	srv := startB94AuthServer(t)
	m := NewSSHManager(NewLogger())
	t.Cleanup(m.DisconnectAll)
	status, err := m.ConnectWithPassword(srv.conn("pw-reg", ""), "pw")
	if err != nil {
		t.Fatal(err)
	}
	if got := ClientAuthMethodOf(status.SSHClient); got != ClientAuthPassword {
		t.Errorf("Anmeldeart %v, erwartet password", got)
	}
	if _, err := m.ConnectWithPassword(srv.conn("pw-bad", ""), "falsch"); err == nil {
		t.Errorf("falsches Passwort wurde angenommen")
	}
}

// TestClientAuthMethodUnknownClients prüft die Randfälle von ClientAuthMethodOf:
// nil, eine fremde (nicht von ssh-easy aufgebaute) Verbindung und eine schon
// beendete Verbindung sind „unbekannt“.
func TestClientAuthMethodUnknownClients(t *testing.T) {
	b94HomeEnv(t)
	srv := startB94AuthServer(t)
	if got := ClientAuthMethodOf(nil); got != ClientAuthUnknown {
		t.Errorf("nil: %v, erwartet unknown", got)
	}
	foreign, err := ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.port)), &ssh.ClientConfig{
		User: "bob", Auth: []ssh.AuthMethod{ssh.Password("pw")},
		HostKeyCallback: ssh.FixedHostKey(srv.host.PublicKey()), Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if got := ClientAuthMethodOf(foreign); got != ClientAuthUnknown {
		t.Errorf("fremde Verbindung: %v, erwartet unknown", got)
	}
	m := NewSSHManager(NewLogger())
	c, err := m.ConnectStandalone(srv.conn("ended", ""), "pw")
	if err != nil {
		t.Fatal(err)
	}
	if got := ClientAuthMethodOf(c); got != ClientAuthPassword {
		t.Fatalf("lebende Verbindung: %v, erwartet password", got)
	}
	_ = c.Close()
	b94Eventually(t, "Eintrag nach dem Ende der Verbindung weg", func() bool { return ClientAuthMethodOf(c) == ClientAuthUnknown })
}

// TestRecordClientAuthMethodRules prüft die Merk-Regeln: „unbekannt“ und nil
// ändern nichts (eine bekannte Art wird nie überschrieben), eine neue
// bekannte Art ersetzt die alte, die Reihenfolge zu recordClientHostKey ist
// egal (Eintrag wird bei Bedarf angelegt und bleibt ergänzbar).
func TestRecordClientAuthMethodRules(t *testing.T) {
	b94HomeEnv(t)
	srv := startB94AuthServer(t)
	c := b94Connect(t, NewSSHManager(NewLogger()), srv.conn("rules", ""), "pw")
	recordClientAuthMethod(nil, ClientAuthAgent)
	recordClientAuthMethod(c, ClientAuthUnknown)
	if got := ClientAuthMethodOf(c); got != ClientAuthPassword {
		t.Errorf("nach Unknown: %v, erwartet password (nie überschreiben)", got)
	}
	recordClientAuthMethod(c, ClientAuthAgent)
	if got := ClientAuthMethodOf(c); got != ClientAuthAgent {
		t.Errorf("nach Agent: %v, erwartet agent", got)
	}
	info, _ := LookupClientAuth(c)
	if info.HostKey == nil || info.User != "bob" {
		t.Errorf("Host-Key und Benutzer gingen verloren: %+v", info)
	}
	// Reihenfolge: erst die Art, dann der Host-Key - beides bleibt erhalten
	other, err := ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.port)), &ssh.ClientConfig{
		User: "bob", Auth: []ssh.AuthMethod{ssh.Password("pw")}, HostKeyCallback: ssh.FixedHostKey(srv.host.PublicKey()), Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	recordClientAuthMethod(other, ClientAuthKeyFile)
	recordClientHostKey(other, Connection{User: "bob", Host: "h", Port: 5}, srv.host.PublicKey())
	got, ok := LookupClientAuth(other)
	if !ok || got.Method != ClientAuthKeyFile || got.HostKey == nil || got.Host != "h" {
		t.Errorf("umgekehrte Reihenfolge: %+v (da: %v), erwartet Art und Host-Key", got, ok)
	}
}
