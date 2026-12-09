// Paket main - Ziel des eingeschränkten Agenten (Server 2), Build 94
//
// Beantwortet für die Direktübertragung zwei Fragen:
//
//   - TF1.8: Mit welcher Schlüsseldatei ist eine bestehende Verbindung
//     angemeldet, und welchen Host-Key hat ssh-easy dabei geprüft?
//     SSHManager.dialSSH merkt sich je *ssh.Client den tatsächlich
//     akzeptierten Host-Key, dialAuto zusätzlich Pfad und öffentlichen
//     Schlüssel, wenn eine Schlüsseldatei die Anmeldung geschafft hat.
//     Passwort, Keyboard-Interactive und System-Agent hinterlassen KEINEN
//     Schlüssel -> NewAgentTarget liefert ErrNoTargetKey (-> Rückfall).
//     Der Eintrag verschwindet, sobald die Verbindung endet.
//
//   - Anmeldeart (Build 94, 2026-12-07): Jeder Eintrag kennt zusätzlich die
//     tatsächlich erfolgreiche Art der Anmeldung (Passwort, System-Agent,
//     Schlüsseldatei oder unbekannt). Die Direktübertragung spart sich damit
//     den zwecklosen Auto-Versuch bei Passwort-Verbindungen (fail2ban).
//     Gespeichert wird nur die Art, nie ein Passwort oder Schlüssel.
//
//   - TF1.7: Welche known_hosts-Zeile bekommt Server 1 für Server 2?
//     Genau eine Zeile "ssh-easy-target <Host-Key>" mit dem Host-Key, den
//     ssh-easy bei SEINER Verbindung zu Server 2 akzeptiert hat. Vorher wird
//     mit knownhosts (gleiche Regeln wie beim Verbinden: Normalize, gehashte
//     Einträge, Muster, @revoked) geprüft, dass die lokale known_hosts diesen
//     Schlüssel für Host/Port von Server 2 wirklich enthält; sonst Fehler.
//
// @author Kurt Ingwer
// @date   2026-12-07 13:45
package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// targetHostAlias ist der feste Name von Server 2 in der known_hosts- und
// ssh_config-Datei des Auftrags auf Server 1 (HostKeyAlias).
const targetHostAlias = "ssh-easy-target"

// Fehlerwerte der Ziel-Ermittlung.
var (
	// ErrNoTargetKey - Verbindung ist nicht mit einer Schlüsseldatei
	// angemeldet (Passwort, System-Agent, unbekannt) -> Rückfall
	ErrNoTargetKey = errors.New("Verbindung ist nicht mit einer Schlüsseldatei angemeldet")
	// ErrTargetKeyChanged - Schlüsseldatei fehlt, ist verschlüsselt oder
	// enthält nicht mehr den Schlüssel der Anmeldung -> Rückfall
	ErrTargetKeyChanged = errors.New("Schlüsseldatei passt nicht mehr zur Anmeldung")
	// ErrNoKnownHostsEntry - lokale known_hosts enthält den Host-Key von
	// Server 2 nicht (oder er ist widerrufen) -> Rückfall
	ErrNoKnownHostsEntry = errors.New("kein passender known_hosts-Eintrag für Server 2")
)

// ClientAuthMethod ist die Art, mit der sich eine Verbindung tatsächlich
// angemeldet hat. Der Nullwert ist ClientAuthUnknown: Wer die Art nicht
// sicher kennt, trägt nichts ein, und der Aufrufer verhält sich wie bisher
// (z. B. Auto-Anmeldung versuchen).
//
// @date 2026-12-07 13:45
type ClientAuthMethod int

// Anmeldearten einer Verbindung.
const (
	// ClientAuthUnknown - nicht bekannt (nicht registriert, gemischte Liste
	// beim Neu-Verbinden, Server verlangte gar kein Passwort)
	ClientAuthUnknown ClientAuthMethod = iota
	// ClientAuthPassword - Passwort (auch Keyboard-Interactive mit Passwort)
	ClientAuthPassword
	// ClientAuthAgent - System-SSH-Agent
	ClientAuthAgent
	// ClientAuthKeyFile - Schlüsseldatei
	ClientAuthKeyFile
)

// String liefert einen festen englischen Namen (für Log und Fehlersuche).
//
// @return string - "unknown", "password", "agent" oder "keyfile"
// @date 2026-12-07 13:45
func (m ClientAuthMethod) String() string {
	switch m {
	case ClientAuthPassword:
		return "password"
	case ClientAuthAgent:
		return "agent"
	case ClientAuthKeyFile:
		return "keyfile"
	}
	return "unknown"
}

// ClientAuthInfo beschreibt, wie ssh-easy eine Verbindung angemeldet hat.
//
// @date 2026-12-07 13:45
type ClientAuthInfo struct {
	// User - Benutzer der Anmeldung
	User string
	// Host - Host wie in der Verbindung eingetragen (vor DNS-Auflösung)
	Host string
	// Port - Port der Verbindung
	Port int
	// HostKey - Host-Key, den ssh-easy beim ersten Schlüsseltausch akzeptiert hat
	HostKey ssh.PublicKey
	// KeyPath - Schlüsseldatei der Anmeldung ("" = keine: Passwort/Agent)
	KeyPath string
	// PublicKey - öffentlicher Schlüssel der Anmeldung (nil = keiner)
	PublicKey ssh.PublicKey
	// Method - tatsächlich erfolgreiche Anmeldeart (nur die Art, kein Geheimnis)
	Method ClientAuthMethod
}

// clientAuthRegistry hält ClientAuthInfo je lebender Verbindung.
var clientAuthRegistry = struct {
	mu sync.Mutex
	m  map[*ssh.Client]*ClientAuthInfo
}{m: make(map[*ssh.Client]*ClientAuthInfo)}

// clientAuthEntryLocked liefert den Eintrag einer Verbindung und legt ihn
// bei Bedarf an. Nur ein NEU angelegter Eintrag bekommt einen Wächter, der
// ihn beim Ende der Verbindung entfernt; so kann die Reihenfolge der Merker
// (Host-Key, Anmeldeart) beliebig sein, ohne dass etwas verloren geht.
// Aufrufer hält clientAuthRegistry.mu.
//
// @param client - Verbindung (nicht nil)
// @return *ClientAuthInfo - vorhandener oder neuer Eintrag
// @date 2026-12-07 13:45
func clientAuthEntryLocked(client *ssh.Client) *ClientAuthInfo {
	if info, ok := clientAuthRegistry.m[client]; ok {
		return info
	}
	info := &ClientAuthInfo{}
	clientAuthRegistry.m[client] = info
	// Wächter: Endet die Verbindung (auch schon vorher), fliegt der Eintrag raus
	go func() {
		_ = client.Wait()
		forgetClientAuth(client)
	}()
	return info
}

// recordClientHostKey trägt eine neue Verbindung mit ihrem geprüften
// Host-Key ein und entfernt den Eintrag, sobald die Verbindung endet.
// Ein schon vorhandener Eintrag (z. B. mit Anmeldeart) wird ergänzt,
// nicht ersetzt.
//
// @param client  - neue Verbindung
// @param conn    - Verbindungsdaten (User, Host, Port)
// @param hostKey - akzeptierter Host-Key (nil = nichts eintragen)
// @date 2026-12-07 13:45
func recordClientHostKey(client *ssh.Client, conn Connection, hostKey ssh.PublicKey) {
	if client == nil || hostKey == nil {
		return
	}
	clientAuthRegistry.mu.Lock()
	defer clientAuthRegistry.mu.Unlock()
	info := clientAuthEntryLocked(client)
	info.User = conn.User
	info.Host = conn.Host
	info.Port = conn.Port
	info.HostKey = hostKey
}

// recordClientAuthMethod vermerkt die tatsächlich erfolgreiche Anmeldeart.
// Legt den Eintrag bei Bedarf an (Reihenfolge zu recordClientHostKey egal).
// ClientAuthUnknown ändert nichts: Eine bekannte Art wird nie durch
// "unbekannt" überschrieben.
//
// @param client - Verbindung
// @param method - Anmeldeart
// @date 2026-12-07 13:45
func recordClientAuthMethod(client *ssh.Client, method ClientAuthMethod) {
	if client == nil || method == ClientAuthUnknown {
		return
	}
	clientAuthRegistry.mu.Lock()
	defer clientAuthRegistry.mu.Unlock()
	clientAuthEntryLocked(client).Method = method
}

// recordClientKeyAuth vermerkt die Schlüsseldatei, mit der die Anmeldung
// gelang, und setzt die Anmeldeart auf ClientAuthKeyFile. Ohne vorherigen
// Eintrag passiert nichts.
//
// @param client    - Verbindung
// @param keyPath   - Schlüsseldatei (absolut)
// @param publicKey - öffentlicher Schlüssel daraus
// @date 2026-12-07 13:45
func recordClientKeyAuth(client *ssh.Client, keyPath string, publicKey ssh.PublicKey) {
	if client == nil || keyPath == "" || publicKey == nil {
		return
	}
	clientAuthRegistry.mu.Lock()
	defer clientAuthRegistry.mu.Unlock()
	if info, ok := clientAuthRegistry.m[client]; ok {
		info.KeyPath = keyPath
		info.PublicKey = publicKey
		info.Method = ClientAuthKeyFile
	}
}

// forgetClientAuth entfernt den Eintrag einer Verbindung.
//
// @param client - Verbindung
// @date 2026-12-04 12:15
func forgetClientAuth(client *ssh.Client) {
	clientAuthRegistry.mu.Lock()
	delete(clientAuthRegistry.m, client)
	clientAuthRegistry.mu.Unlock()
}

// LookupClientAuth liefert die Anmeldedaten einer lebenden Verbindung (TF1.8).
// KeyPath == "" heißt: nicht per Schlüsseldatei angemeldet; Method nennt
// die Anmeldeart (ClientAuthUnknown, wenn nicht sicher bekannt).
//
// @param client - Verbindung
// @return ClientAuthInfo - Kopie der Daten
// @return bool - false = unbekannte oder beendete Verbindung
// @date 2026-12-07 13:45
func LookupClientAuth(client *ssh.Client) (ClientAuthInfo, bool) {
	clientAuthRegistry.mu.Lock()
	defer clientAuthRegistry.mu.Unlock()
	info, ok := clientAuthRegistry.m[client]
	if !ok {
		return ClientAuthInfo{}, false
	}
	return *info, true
}

// ClientAuthMethodOf liefert die Anmeldeart einer Verbindung.
// Nicht registriert, schon beendet oder nil -> ClientAuthUnknown.
//
// @param client - Verbindung (darf nil sein)
// @return ClientAuthMethod - Anmeldeart
// @date 2026-12-07 13:45
func ClientAuthMethodOf(client *ssh.Client) ClientAuthMethod {
	if client == nil {
		return ClientAuthUnknown
	}
	info, ok := LookupClientAuth(client)
	if !ok {
		return ClientAuthUnknown
	}
	return info.Method
}

// AgentTarget beschreibt Server 2 für den eingeschränkten Agenten: wer, wo,
// welcher Host-Key, welcher Schlüssel. Der private Schlüssel bleibt intern.
//
// @date 2026-12-04 12:15
type AgentTarget struct {
	// User - Benutzer auf Server 2
	User string
	// Host - Host von Server 2 wie in ssh-easy eingetragen
	Host string
	// Port - Port von Server 2
	Port int
	// HostKey - von ssh-easy geprüfter Host-Key von Server 2
	HostKey ssh.PublicKey
	// KeyPath - Schlüsseldatei (nur für Log/Anzeige; nie zum Server)
	KeyPath string
	// PublicKey - öffentlicher Schlüssel, den der Agent anbietet
	PublicKey ssh.PublicKey
	// signer - privater Schlüssel (nie herausgeben, nie loggen)
	signer ssh.Signer
}

// NewAgentTarget baut das Ziel aus der bestehenden Verbindung zu Server 2.
// Lädt die Schlüsseldatei neu und prüft, dass sie noch den Schlüssel der
// Anmeldung enthält.
//
// @param client - ssh-easys Verbindung zu Server 2
// @return *AgentTarget - Ziel
// @return error - ErrNoTargetKey oder ErrTargetKeyChanged (-> Rückfall)
// @date 2026-12-04 12:15
func NewAgentTarget(client *ssh.Client) (*AgentTarget, error) {
	info, ok := LookupClientAuth(client)
	if !ok || info.KeyPath == "" || info.PublicKey == nil || info.HostKey == nil {
		return nil, ErrNoTargetKey
	}
	signer, err := loadUnencryptedSigner(info.KeyPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTargetKeyChanged, err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), info.PublicKey.Marshal()) {
		return nil, ErrTargetKeyChanged
	}
	return newAgentTargetFromSigner(info.User, info.Host, info.Port, info.HostKey, info.KeyPath, signer)
}

// newAgentTargetFromSigner baut ein Ziel aus Einzelteilen (Tests, E2E).
//
// @param user    - Benutzer auf Server 2
// @param host    - Host von Server 2
// @param port    - Port von Server 2
// @param hostKey - Host-Key von Server 2
// @param keyPath - Schlüsseldatei (nur Anzeige)
// @param signer  - privater Schlüssel
// @return *AgentTarget - Ziel
// @return error - Teil fehlt oder Host-Key ist ein Zertifikat
// @date 2026-12-04 12:15
func newAgentTargetFromSigner(user, host string, port int, hostKey ssh.PublicKey, keyPath string, signer ssh.Signer) (*AgentTarget, error) {
	if user == "" || host == "" || port <= 0 || port > 65535 || hostKey == nil || signer == nil {
		return nil, ErrNoTargetKey
	}
	// Host-Zertifikate: die known_hosts-Zeile für Server 1 deckte sie nicht ab
	if _, isCert := hostKey.(*ssh.Certificate); isCert {
		return nil, fmt.Errorf("%w: Host-Zertifikat", ErrNoKnownHostsEntry)
	}
	return &AgentTarget{
		User:      user,
		Host:      host,
		Port:      port,
		HostKey:   hostKey,
		KeyPath:   keyPath,
		PublicKey: signer.PublicKey(),
		signer:    signer,
	}, nil
}

// loadUnencryptedSigner lädt einen unverschlüsselten privaten Schlüssel.
// Symlinks und Nicht-Dateien werden abgelehnt (wie discoverSSHKeys).
//
// @param path - Schlüsseldatei
// @return ssh.Signer - Schlüssel
// @return error - fehlt, kein reguläre Datei, verschlüsselt, ungültig
// @date 2026-12-04 12:15
func loadUnencryptedSigner(path string) (ssh.Signer, error) {
	path = expandTilde(path)
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("keine reguläre Datei")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		// Fehlertext nicht weiterreichen: er könnte Teile der Datei nennen
		return nil, errors.New("Schlüssel verschlüsselt oder ungültig")
	}
	return signer, nil
}

// defaultKnownHostsPath liefert ~/.ssh/known_hosts (wie getHostKeyCallback).
//
// @return string - Pfad
// @return error - Home-Verzeichnis unbekannt
// @date 2026-12-04 12:15
func defaultKnownHostsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ssh", "known_hosts"), nil
}

// TargetKnownHosts liefert den Inhalt der known_hosts-Datei des Auftrags
// auf Server 1 aus der lokalen ~/.ssh/known_hosts (TF1.7).
//
// @param target - Server 2
// @return []byte - eine Zeile "ssh-easy-target <Typ> <Base64>\n"
// @return error - ErrNoKnownHostsEntry
// @date 2026-12-04 12:15
func TargetKnownHosts(target *AgentTarget) ([]byte, error) {
	path, err := defaultKnownHostsPath()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoKnownHostsEntry, err)
	}
	return targetKnownHostsFrom(path, target)
}

// targetKnownHostsFrom prüft mit knownhosts (Normalize, gehashte Einträge,
// Muster, @revoked), dass path den Host-Key von target für Host/Port enthält,
// und liefert ihn als Zeile unter dem Alias ssh-easy-target.
//
// @param path   - lokale known_hosts-Datei
// @param target - Server 2
// @return []byte - Zeile mit Zeilenumbruch
// @return error - ErrNoKnownHostsEntry
// @date 2026-12-04 12:15
func targetKnownHostsFrom(path string, target *AgentTarget) ([]byte, error) {
	if target == nil || target.HostKey == nil || target.Host == "" || target.Port <= 0 || target.Port > 65535 {
		return nil, ErrNoKnownHostsEntry
	}
	if _, isCert := target.HostKey.(*ssh.Certificate); isCert {
		return nil, fmt.Errorf("%w: Host-Zertifikat", ErrNoKnownHostsEntry)
	}
	check, err := knownhosts.New(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoKnownHostsEntry, err)
	}
	address := net.JoinHostPort(target.Host, strconv.Itoa(target.Port))
	// remote wird von knownhosts nur ohne address gebraucht, muss aber TCP sein
	remote := &net.TCPAddr{IP: net.IPv4zero, Port: target.Port}
	if err := check(address, remote, target.HostKey); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrNoKnownHostsEntry, knownhosts.Normalize(address))
	}
	return []byte(knownhosts.Line([]string{targetHostAlias}, target.HostKey) + "\n"), nil
}
