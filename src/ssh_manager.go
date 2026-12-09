// Paket main - SSH-Verbindungsmanager für ssh-easy
//
// Zentraler Manager für SSH-Verbindungen mit Keepalive, Reconnect und
// SSH-Agent-Unterstützung. Implementiert automatische Key-Erkennung:
// Beim Verbinden werden SSH-Agent und alle verfügbaren Keys automatisch
// ausprobiert, ohne den Benutzer nach der Methode zu fragen.
//
// @author Kurt Ingwer
// @date   2026-12-07 13:45
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
	sshagent "golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Keepalive-Konfiguration
const (
	// KeepaliveInterval - Intervall zwischen Keepalive-Paketen
	KeepaliveInterval = 30 * time.Second
	// KeepaliveTimeout - Timeout für Keepalive-Antwort
	KeepaliveTimeout = 10 * time.Second
	// ReconnectMaxRetries - Maximale Anzahl Reconnect-Versuche
	ReconnectMaxRetries = 5
	// ReconnectDelay - Wartezeit zwischen Reconnect-Versuchen
	ReconnectDelay = 3 * time.Second
)

// SSHManager verwaltet alle SSH-Verbindungen zentral.
// Bietet Keepalive-Überwachung, automatischen Reconnect und Logging.
type SSHManager struct {
	// Mutex für thread-sicheren Zugriff auf Verbindungen
	mu sync.RWMutex
	// Aktive Verbindungen (Key = Connection.ID)
	connections map[string]*ManagedConnection
	// Logger-Instanz
	logger *Logger
	// done wird beim Shutdown geschlossen, damit Reconnect-Goroutinen sauber beenden
	done chan struct{}
	// authCache merkt sich welche Auth-Methode zuletzt für welche Verbindung klappte
	authCache *AuthCache
	// resolver löst Hostnamen auf (System-DNS, bei Fehlern öffentliche Server)
	resolver *hostResolver
	// dialTCP baut TCP-Verbindungen auf (austauschbar für Tests)
	dialTCP tcpDialFunc
}

// ManagedConnection erweitert ConnectionStatus um Reconnect-Informationen.
// Das Passwort wird als []byte gehalten (nicht als string), damit es beim
// Disconnect aktiv mit Nullen überschrieben werden kann. Go-Strings sind
// immutable und verbleiben bis zum nächsten GC-Zyklus im Heap.
type ManagedConnection struct {
	// Eingebetteter Verbindungsstatus
	Status *ConnectionStatus
	// Originale Verbindungskonfiguration (für Reconnect)
	Config Connection
	// Passwort/Passphrase (nur im Speicher, für Reconnect).
	// Beim Disconnect wird der Inhalt mit 0 überschrieben.
	password []byte
	// Anzahl bisheriger Reconnect-Versuche
	reconnectCount int
	// Ob Reconnect aktiv versucht wird
	reconnecting bool
}

// clearPassword überschreibt das gespeicherte Passwort mit Nullen.
// Reduziert die Lebensdauer sensibler Daten im RAM deutlich, auch wenn
// andere Kopien (z.B. in der aufrufenden Funktion) nicht beeinflusst werden.
//
// @date   2026-04-19 12:00
func (mc *ManagedConnection) clearPassword() {
	for i := range mc.password {
		mc.password[i] = 0
	}
	mc.password = nil
}

// NewSSHManager erstellt einen neuen SSH-Manager.
// Lädt beim Start den Auth-Cache aus ~/.ssh-easy/auth-cache.json.
//
// @param logger - Logger-Instanz für Protokollierung
// @return *SSHManager - Neuer Manager
// @date   2026-03-23 12:00
func NewSSHManager(logger *Logger) *SSHManager {
	// Auth-Cache-Pfad bestimmen (neben der connections.json)
	cachePath := ""
	if dir, err := GetConfigDir(); err == nil {
		cachePath = filepath.Join(dir, "auth-cache.json")
	}

	return &SSHManager{
		connections: make(map[string]*ManagedConnection),
		logger:      logger,
		done:        make(chan struct{}),
		authCache:   NewAuthCache(cachePath),
		resolver:    newHostResolver(),
		dialTCP:     defaultTCPDial,
	}
}

// Shutdown signalisiert allen laufenden Reconnect-Goroutinen das saubere Beenden.
// Sollte beim Programmende aufgerufen werden.
//
// @date   2026-03-15 00:00
func (m *SSHManager) Shutdown() {
	select {
	case <-m.done:
		// Bereits geschlossen – nichts tun
	default:
		close(m.done)
	}
}

// ConnectAuto verbindet automatisch mit Auth-Cache-Unterstützung:
//  1. Zuerst wird die zuletzt erfolgreiche Methode aus dem Cache probiert (1 Versuch)
//  2. Schlägt diese fehl oder ist kein Eintrag vorhanden: Agent + Keys einzeln durchprobieren
//  3. Die erste funktionierende Methode wird im Cache gespeichert
//  4. Nach 2 aufeinanderfolgenden Cache-Fehlern wird der Eintrag gelöscht
//
// @param conn - Die Verbindungskonfiguration
// @return *ConnectionStatus - Status der aufgebauten Verbindung
// @return error - Fehler wenn keine Methode funktioniert
// @date   2026-10-21 19:45
func (m *SSHManager) ConnectAuto(conn Connection) (*ConnectionStatus, error) {
	ctx, status, err := m.dialAuto(conn)
	if err != nil {
		return nil, err
	}
	m.registerConnection(conn, status, "", ctx)
	return status, nil
}

// dialAuto baut eine Verbindung per Auto-Auth (Cache, Agent, Schlüssel) auf,
// ohne sie im Manager zu registrieren. Gemeinsame Grundlage für ConnectAuto
// und ConnectStandalone.
//
// @param conn - Die Verbindungskonfiguration
// @return context.Context - Kontext der Verbindung (Tunnel/Keepalive)
// @return *ConnectionStatus - Status der aufgebauten Verbindung
// @return error - Fehler wenn keine Methode funktioniert
// @date   2026-12-07 13:45
func (m *SSHManager) dialAuto(conn Connection) (context.Context, *ConnectionStatus, error) {
	m.logger.Info("Auto-Verbindung zu %s@%s:%d...", conn.User, conn.Host, conn.Port)

	// 1. Gecachte Methode als erstes probieren (spart unnötige Versuche)
	if entry := m.authCache.Get(conn.ID); entry != nil {
		m.logger.Info("Probiere gecachte Auth-Methode für %s: %s", conn.Name, entry.Method)
		if method, pub := m.buildMethodFromCache(conn, entry.Method); method != nil {
			// Genau eine Methode: ihre Art ist die der erfolgreichen Anmeldung
			ctx, status, err := m.dialSSH(conn, []ssh.AuthMethod{method}, InitialConnectTimeout, clientAuthMethodFromCacheKey(entry.Method))
			if err == nil {
				m.logger.Info("Gecachte Methode erfolgreich für %s", conn.Name)
				m.authCache.RecordSuccess(conn.ID, entry.Method)
				recordKeyAuthFromMethod(status.SSHClient, entry.Method, pub)
				return ctx, status, nil
			}
			// Fehlerzähler nur bei echten Auth-Fehlern erhöhen (falscher Schlüssel).
			// Netzwerkfehler (Timeout, refused, …) lassen den Cache unberührt –
			// der Schlüssel ist weiterhin gültig, der Server war nur nicht erreichbar.
			m.logger.Info("Gecachte Methode fehlgeschlagen für %s: %v", conn.Name, err)
			// Server nicht erreichbar: weitere Methoden sind sinnlos -> sofort melden
			if IsNetworkError(err) {
				return nil, nil, err
			}
			if IsSSHAuthError(err) {
				m.authCache.RecordFailure(conn.ID)
			}
		}
	}

	// 2. Alle Methoden einzeln durchprobieren und die funktionierende cachen
	ctx, status, successMethod, successKey, err := m.connectAutoDiscover(conn)
	if err != nil {
		m.logger.Info("Auto-Verbindung fehlgeschlagen für %s: %v", conn.Name, err)
		return nil, nil, err
	}

	// Erfolgreiche Methode für zukünftige Verbindungen merken
	m.authCache.RecordSuccess(conn.ID, successMethod)
	recordKeyAuthFromMethod(status.SSHClient, successMethod, successKey)
	m.logger.Info("Auto-Verbindung zu %s hergestellt (%s)", conn.Name, successMethod)
	return ctx, status, nil
}

// ConnectStandalone baut eine eigenständige SSH-Verbindung ohne Tunnel auf,
// z. B. für den Datei-Manager. Sie wird NICHT im Manager registriert (kein
// Keepalive, kein Reconnect, erscheint nicht als "verbunden" in der Liste);
// der Aufrufer schließt den Client selbst.
// Leeres Passwort = Auto-Auth (Cache, Agent, Schlüssel), sonst Passwort-Auth.
// Die tatsächliche Anmeldeart steht danach in der Merkliste
// (ClientAuthMethodOf / LookupClientAuth), z. B. für die Direktübertragung.
//
// @param conn - Die Verbindungskonfiguration (Tunnel werden ignoriert)
// @param password - Passwort oder leer für Auto-Auth
// @return *ssh.Client - Verbundener SSH-Client
// @return error - Fehler beim Verbindungsaufbau
// @date   2026-12-07 13:45
func (m *SSHManager) ConnectStandalone(conn Connection, password string) (*ssh.Client, error) {
	// Kopie ohne Tunnel: dialSSH startet dann keine Port-Weiterleitungen
	conn.Tunnels = nil

	var status *ConnectionStatus
	var err error
	if password == "" {
		_, status, err = m.dialAuto(conn)
	} else {
		_, status, err = m.dialPassword(conn, password)
	}
	if err != nil {
		return nil, err
	}
	// Kontext wird nur für Tunnel/Keepalive gebraucht - sofort freigeben
	status.Cancel()
	return status.SSHClient, nil
}

// normalizeKeyPath macht aus einem gespeicherten Schlüsselpfad den Pfad, unter
// dem er geladen und im Auth-Cache geführt wird: Tilde auflösen, absolute
// Pfade normalisieren ("~/.ssh/./x" = "/home/u/.ssh/x"). Relative Pfade und
// von expandTilde abgewiesene Pfade ("~/../etc/x") bleiben unverändert;
// filepath.Clean machte aus Letzteren sonst einen Pfad relativ zum
// Arbeitsverzeichnis.
//
// @param path - Gespeicherter Pfad (Tilde-Form, absolut oder relativ)
// @return string - Pfad für Laden und Cache-Schlüssel
// @date   2026-10-28 13:16
func normalizeKeyPath(path string) string {
	expanded := expandTilde(path)
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded)
	}
	return expanded
}

// autoAuthOrder legt die Reihenfolge fest, in der connectAutoDiscover die
// Anmeldearten probiert (Build 86, F5a). Rückgabe sind Cache-Schlüssel:
//  1. "key:" + konfigurierter KeyPath (aufgelöst), falls gesetzt
//  2. "agent", falls ein SSH-Agent läuft
//  3. die übrigen keyFiles als "key:<Pfad>" in der gegebenen Reihenfolge
//
// Der konfigurierte Schlüssel steht VOR dem Agent: Sonst gewinnt nach einer
// Schlüsselvergabe weiter der Agent, und der neue Schlüssel wird nie benutzt.
// Ohne KeyPath bleibt alles wie bisher (Agent, dann ~/.ssh).
// Einträge aus keyFiles, die laut sameKeyPath der KeyPath sind, fallen weg
// (sonst würde er zweimal probiert). keyFiles selbst wird nicht verändert.
// Reine Funktion ohne Netz und ohne Dateizugriff, damit testbar.
//
// @param conn           - Verbindung (nur KeyPath wird gelesen)
// @param agentAvailable - Läuft ein erreichbarer SSH-Agent?
// @param keyFiles       - Weitere Schlüsseldateien (aus discoverSSHKeys)
// @return []string - Cache-Schlüssel in Probierreihenfolge (nil = nichts)
// @date   2026-10-28 13:16
func autoAuthOrder(conn Connection, agentAvailable bool, keyFiles []string) []string {
	var order []string
	if conn.KeyPath != "" {
		order = append(order, authCacheKeyPrefix+normalizeKeyPath(conn.KeyPath))
	}
	if agentAvailable {
		order = append(order, authCacheMethodAgent)
	}
	for _, file := range keyFiles {
		if file == "" || sameKeyPath(conn.KeyPath, file) {
			continue
		}
		order = append(order, authCacheKeyPrefix+normalizeKeyPath(file))
	}
	return order
}

// connectAutoDiscover probiert Auth-Methoden einzeln in der Reihenfolge von
// autoAuthOrder durch (konfigurierter Key -> Agent -> alle Keys aus ~/.ssh/)
// und gibt die erste erfolgreiche zurück.
// Liefert auch den Cache-Schlüssel der erfolgreichen Methode und bei einer
// Schlüsseldatei deren öffentlichen Schlüssel (für die Direktübertragung,
// ssh_agent_restricted_target.go; beim Agent nil).
// Ein Netzwerkfehler (Ziel nicht erreichbar) bricht sofort ab, statt jede
// weitere Methode mit eigenem Timeout zu probieren.
//
// @param conn - Verbindungskonfiguration
// @return context.Context - Kontext der neuen Verbindung
// @return *ConnectionStatus - Verbindungsstatus
// @return string - Cache-Schlüssel der erfolgreichen Methode
// @return ssh.PublicKey - Schlüssel der erfolgreichen Schlüsseldatei (Agent: nil)
// @return error - Fehler wenn keine Methode funktioniert
// @date   2026-12-07 13:45
func (m *SSHManager) connectAutoDiscover(conn Connection) (context.Context, *ConnectionStatus, string, ssh.PublicKey, error) {
	// Wurde mindestens ein Verbindungsversuch unternommen?
	attempted := false

	// Agent nur einmal öffnen; die Reihenfolge bestimmt autoAuthOrder
	agentAuth, agentErr := m.getAgentAuth()
	absExclude := ""
	if conn.KeyPath != "" {
		absExclude = expandTilde(conn.KeyPath)
	}
	order := autoAuthOrder(conn, agentErr == nil, discoverSSHKeys(absExclude, m.logger))
	configuredKey := ""
	if conn.KeyPath != "" {
		configuredKey = authCacheKeyPrefix + normalizeKeyPath(conn.KeyPath)
	}

	for _, method := range order {
		var auth ssh.AuthMethod
		var pub ssh.PublicKey
		label := ""
		if method == authCacheMethodAgent {
			auth = agentAuth
			label = "SSH-Agent"
		} else {
			absPath := strings.TrimPrefix(method, authCacheKeyPrefix)
			signers := m.loadKeysFromPaths([]string{absPath})
			if len(signers) == 0 {
				// Nicht ladbar (fehlt, Passphrase, kaputt): kein Versuch
				continue
			}
			auth = ssh.PublicKeys(signers...)
			// Ein Pfad ergibt höchstens einen Schlüssel: gelingt der Versuch,
			// hat genau dieser Schlüssel angemeldet
			pub = signers[0].PublicKey()
			label = "Key " + absPath
			if method == configuredKey {
				label = "Konfigurierter Key " + conn.KeyPath
			}
		}
		attempted = true
		// Je Versuch genau eine Methode: Agent oder Schlüsseldatei steht fest
		ctx, status, err := m.dialSSH(conn, []ssh.AuthMethod{auth}, InitialConnectTimeout, clientAuthMethodFromCacheKey(method))
		if err == nil {
			m.logger.Info("%s erfolgreich für %s", label, conn.Name)
			return ctx, status, method, pub, nil
		}
		m.logger.Info("%s fehlgeschlagen: %v", label, err)
		// Ziel nicht erreichbar (z.B. PC ausgeschaltet): nicht jede weitere
		// Methode mit eigenem Timeout probieren, sondern sofort abbrechen
		if IsNetworkError(err) {
			return nil, nil, "", nil, err
		}
	}
	if agentErr != nil {
		m.logger.Info("SSH-Agent nicht verfügbar: %v", agentErr)
	}

	// Kein einziger Verbindungsversuch möglich (kein Agent, keine Schlüssel)?
	// Dann wenigstens die Erreichbarkeit prüfen - sonst würde bei einem
	// ausgeschalteten Ziel-PC erst nach der Passworteingabe ein Fehler kommen.
	if !attempted {
		probe, _, err := dialResolved(context.Background(), m.resolver, m.dialTCP, conn.Host, conn.Port, InitialConnectTimeout)
		if err != nil {
			m.logger.Info("%s nicht erreichbar: %v", conn.Name, err)
			return nil, nil, "", nil, err
		}
		probe.Close()
	}

	return nil, nil, "", nil, fmt.Errorf("keine SSH-Schlüssel oder Agent verfügbar")
}

// discoverSSHKeys listet alle Dateien aus ~/.ssh/ die wie SSH-Private-Keys
// aussehen. Schutzmaßnahmen:
//   - Symlinks werden ignoriert (Symlink-Escape verhindern)
//   - Nur reguläre Dateien
//   - .pub-Dateien werden übersprungen (öffentliche Schlüssel)
//   - Inhaltsprüfung: Datei muss mit einem PEM-Marker beginnen
//     ("-----BEGIN" bzw. "-----BEGIN OPENSSH"). Dateinamen-basierte Blacklist
//     war unvollständig und konnte andere Dateien (z.B. "rc", "config.old")
//     fälschlicherweise als Key öffnen.
//
// @param excludePath - Bereits separat geprüfter Pfad wird übersprungen
// @param logger      - Logger für Skip-Meldungen
// @return []string   - Absolute Pfade zu PEM-artigen Dateien
// @date   2026-04-19 12:00
func discoverSSHKeys(excludePath string, logger *Logger) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	sshDir := filepath.Join(home, ".ssh")
	entries, err := os.ReadDir(sshDir)
	if err != nil {
		return nil
	}

	var paths []string
	for _, entry := range entries {
		// Nur reguläre Dateien: Verzeichnisse, Symlinks, Sockets etc. auslassen.
		// entry.Type() liefert die Datei-Typ-Bits ohne dem Filesystem zu folgen,
		// d.h. Symlinks werden erkannt (und verworfen) ohne auf das Ziel zuzugreifen.
		if !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		// Öffentliche Schlüssel sind nicht authentifizierungsfähig
		if strings.HasSuffix(name, ".pub") {
			continue
		}
		absPath := filepath.Join(sshDir, name)
		if absPath == excludePath {
			continue // bereits unter Schritt 2 probiert
		}
		// Whitelist per Inhalt: nur echte PEM-Dateien durchlassen
		if !looksLikePEMKey(absPath) {
			continue
		}
		paths = append(paths, absPath)
	}
	return paths
}

// looksLikePEMKey prüft ob eine Datei mit einem PEM-Header beginnt.
// Das deckt sowohl klassisches OpenSSH-Format ("-----BEGIN OPENSSH PRIVATE KEY-----")
// als auch ältere PKCS#1/PKCS#8-Formate ("-----BEGIN RSA PRIVATE KEY-----" etc.) ab.
// Nur die ersten Bytes werden gelesen – spart IO und verhindert dass Nicht-Key-Dateien
// komplett geparst werden.
//
// @param path - Zu prüfender Dateipfad
// @return bool - true wenn Datei mit einem PEM-Marker beginnt
// @date   2026-04-19 12:00
func looksLikePEMKey(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	// 11 Bytes reichen für "-----BEGIN " – der universelle Präfix jedes PEM-Headers.
	buf := make([]byte, 11)
	n, _ := f.Read(buf)
	return n == 11 && string(buf) == "-----BEGIN "
}

// buildMethodFromCache erstellt eine ssh.AuthMethod aus einem Cache-Eintrag.
// Gibt nil zurück wenn die Methode nicht mehr verfügbar ist (z.B. Key-Datei gelöscht).
// Bei einer Schlüsseldatei kommt zusätzlich deren öffentlicher Schlüssel mit
// (für die Direktübertragung); beim Agent ist er nil.
//
// @param conn   - Verbindungskonfiguration (für Agent-Auth nicht benötigt)
// @param method - Cache-Schlüssel ("agent" oder "key:/pfad")
// @return ssh.AuthMethod - Bereitgestellte Auth-Methode oder nil
// @return ssh.PublicKey - Schlüssel der Datei oder nil
// @date   2026-12-04 12:15
func (m *SSHManager) buildMethodFromCache(conn Connection, method string) (ssh.AuthMethod, ssh.PublicKey) {
	switch {
	case method == authCacheMethodAgent:
		// SSH-Agent erneut verbinden (Socket-Verbindung ist kurzlebig)
		auth, err := m.getAgentAuth()
		if err != nil {
			return nil, nil
		}
		return auth, nil

	case strings.HasPrefix(method, authCacheKeyPrefix):
		// Schlüsseldatei laden (Pfad steht nach dem Präfix)
		keyPath := method[len(authCacheKeyPrefix):]
		signers := m.loadKeysFromPaths([]string{keyPath})
		if len(signers) == 0 {
			return nil, nil // Datei fehlt oder verschlüsselt
		}
		return ssh.PublicKeys(signers...), signers[0].PublicKey()
	}

	return nil, nil
}

// recordKeyAuthFromMethod vermerkt für die Direktübertragung, mit welcher
// Schlüsseldatei eine Verbindung angemeldet wurde (nur "key:<Pfad>" mit
// bekanntem Schlüssel; Agent und Passwort hinterlassen nichts).
//
// @param client - neue Verbindung
// @param method - Cache-Schlüssel der erfolgreichen Methode
// @param pub    - öffentlicher Schlüssel der Datei (nil = nichts vermerken)
// @date   2026-12-04 12:15
func recordKeyAuthFromMethod(client *ssh.Client, method string, pub ssh.PublicKey) {
	if pub == nil || !strings.HasPrefix(method, authCacheKeyPrefix) {
		return
	}
	recordClientKeyAuth(client, strings.TrimPrefix(method, authCacheKeyPrefix), pub)
}

// clientAuthMethodFromCacheKey übersetzt einen Auth-Cache-Schlüssel in die
// Anmeldeart der Verbindungs-Merkliste: "agent" -> ClientAuthAgent,
// "key:<Pfad>" -> ClientAuthKeyFile, alles andere -> ClientAuthUnknown.
//
// @param method - Cache-Schlüssel der Methode
// @return ClientAuthMethod - Anmeldeart
// @date   2026-12-07 13:45
func clientAuthMethodFromCacheKey(method string) ClientAuthMethod {
	switch {
	case method == authCacheMethodAgent:
		return ClientAuthAgent
	case strings.HasPrefix(method, authCacheKeyPrefix) && len(method) > len(authCacheKeyPrefix):
		return ClientAuthKeyFile
	}
	return ClientAuthUnknown
}

// trackedPasswordAuth liefert Passwort-Anmeldung, die in used vermerkt, ob
// das Passwort wirklich an den Server ging. Nimmt der Server schon die
// Methode "none" an, bleibt used false (Anmeldeart dann unbekannt).
//
// @param password - Passwort (wird nicht kopiert oder gespeichert)
// @param used     - wird true, sobald der Client das Passwort abfragt
// @return ssh.AuthMethod - Methode "password"
// @date   2026-12-07 13:45
func trackedPasswordAuth(password string, used *atomic.Bool) ssh.AuthMethod {
	return ssh.PasswordCallback(func() (string, error) {
		used.Store(true)
		return password, nil
	})
}

// trackedKeyboardInteractiveAuth beantwortet jede Frage mit dem Passwort
// (Server, die Keyboard-Interactive statt Password nutzen) und vermerkt in
// used, ob dabei wirklich eine Frage beantwortet wurde. Runden ohne Frage
// (nur Hinweistext) zählen nicht als Passwort-Anmeldung.
//
// @param password - Passwort (wird nicht kopiert oder gespeichert)
// @param used     - wird true, sobald mindestens eine Frage beantwortet wird
// @return ssh.AuthMethod - Methode "keyboard-interactive"
// @date   2026-12-07 13:45
func trackedKeyboardInteractiveAuth(password string, used *atomic.Bool) ssh.AuthMethod {
	return ssh.KeyboardInteractive(
		func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range questions {
				answers[i] = password
			}
			if len(questions) > 0 {
				used.Store(true)
			}
			return answers, nil
		},
	)
}

// ClearAuthCache löscht den Auth-Cache-Eintrag für eine Verbindung manuell.
// Nützlich wenn der Nutzer den gespeicherten Schlüssel zurücksetzen möchte.
//
// @param connID - Connection.ID der betroffenen Verbindung
// @date   2026-03-23 12:00
func (m *SSHManager) ClearAuthCache(connID string) {
	m.authCache.Remove(connID)
	m.logger.Info("Auth-Cache für Verbindung %s gelöscht", connID)
}

// ConnectWithPassword verbindet mit Passwort-Authentifizierung.
// Wird aufgerufen wenn die automatische Key-Authentifizierung fehlgeschlagen ist.
//
// @param conn - Die Verbindungskonfiguration
// @param password - Das eingegebene Passwort
// @return *ConnectionStatus - Status der aufgebauten Verbindung
// @return error - Fehler beim Verbindungsaufbau
// @date   2026-10-21 19:45
func (m *SSHManager) ConnectWithPassword(conn Connection, password string) (*ConnectionStatus, error) {
	ctx, status, err := m.dialPassword(conn, password)
	if err != nil {
		return nil, err
	}
	m.registerConnection(conn, status, password, ctx)
	return status, nil
}

// dialPassword baut eine Verbindung per Passwort (bzw. Keyboard-Interactive)
// auf, ohne sie im Manager zu registrieren. Ging das Passwort wirklich an
// den Server, wird die Verbindung als ClientAuthPassword vermerkt; nahm der
// Server schon "none" an, bleibt die Anmeldeart unbekannt.
//
// @param conn - Die Verbindungskonfiguration
// @param password - Das eingegebene Passwort
// @return context.Context - Kontext der Verbindung (Tunnel/Keepalive)
// @return *ConnectionStatus - Status der aufgebauten Verbindung
// @return error - Fehler beim Verbindungsaufbau
// @date   2026-12-07 13:45
func (m *SSHManager) dialPassword(conn Connection, password string) (context.Context, *ConnectionStatus, error) {
	m.logger.Info("Passwort-Verbindung zu %s@%s:%d ...", conn.User, conn.Host, conn.Port)

	// Passwort, dann Keyboard-Interactive für Server, die das statt Password
	// verwenden. Die Callbacks referenzieren password direkt - keine
	// zusätzliche Kopie im Speicher. Go-Strings sind immutable, daher lässt
	// sich password selbst nicht clearen; die Closures sind aber nur gültig,
	// bis der Handshake zurückkehrt.
	var passwordUsed atomic.Bool
	methods := []ssh.AuthMethod{
		trackedPasswordAuth(password, &passwordUsed),
		trackedKeyboardInteractiveAuth(password, &passwordUsed),
	}

	ctx, status, err := m.dialSSH(conn, methods, InitialConnectTimeout, ClientAuthUnknown)
	if err != nil {
		m.logger.Error("Passwort-Verbindung zu %s fehlgeschlagen: %v", conn.Name, err)
		return nil, nil, err
	}
	// Nur Passwort-Methoden im Angebot: wurde das Passwort abgefragt, hat
	// es die Anmeldung geschafft
	if passwordUsed.Load() {
		recordClientAuthMethod(status.SSHClient, ClientAuthPassword)
	}

	m.logger.Info("Passwort-Verbindung zu %s hergestellt", conn.Name)
	return ctx, status, nil
}

// Connect baut eine SSH-Verbindung mit expliziter Auth-Methode auf (Legacy).
// Wird für gespeicherte Verbindungen mit bekanntem AuthType verwendet.
//
// @param conn - Die Verbindungskonfiguration
// @param password - Passwort oder Key-Passphrase
// @return *ConnectionStatus - Status der aufgebauten Verbindung
// @return error - Fehler beim Verbindungsaufbau
// @date   2026-12-07 13:45
func (m *SSHManager) Connect(conn Connection, password string) (*ConnectionStatus, error) {
	m.logger.Info("Verbinde zu %s@%s:%d ...", conn.User, conn.Host, conn.Port)

	authMethods, err := m.buildAuthMethods(conn, password)
	if err != nil {
		m.logger.Error("Auth fehlgeschlagen für %s: %v", conn.Name, err)
		return nil, fmt.Errorf("Authentifizierung fehlgeschlagen: %w", err)
	}

	ctx, status, err := m.dialSSH(conn, authMethods, InitialConnectTimeout, legacyClientAuthMethod(conn.AuthType))
	if err != nil {
		m.logger.Error("SSH-Verbindung zu %s fehlgeschlagen: %v", conn.Name, err)
		return nil, fmt.Errorf("SSH-Verbindung zu %s fehlgeschlagen: %w", conn.Name, err)
	}

	m.logger.Info("SSH-Verbindung zu %s hergestellt", conn.Name)
	m.registerConnection(conn, status, password, ctx)
	return status, nil
}

// legacyClientAuthMethod liefert die Anmeldeart für Connect (Legacy): Dort
// steht genau eine Methode im Angebot. Schlüssel -> ClientAuthKeyFile,
// Agent -> ClientAuthAgent. Passwort bleibt ClientAuthUnknown (fail-safe):
// ssh.Password verrät nicht, ob der Server das Passwort überhaupt verlangt hat.
//
// @param authType - konfigurierte Auth-Art der Verbindung
// @return ClientAuthMethod - Anmeldeart
// @date   2026-12-07 13:45
func legacyClientAuthMethod(authType AuthMethod) ClientAuthMethod {
	switch authType {
	case AuthKey:
		return ClientAuthKeyFile
	case AuthAgent:
		return ClientAuthAgent
	}
	return ClientAuthUnknown
}

// dialSSH stellt die eigentliche SSH-TCP-Verbindung her und startet Tunnel.
// Gibt den Kontext für Keepalive zurück (wird benötigt um Keepalive zu stoppen).
// Namensauflösung mit DNS-Fallback und TCP-Frist: siehe net_dial.go.
//
// @param conn - Verbindungskonfiguration
// @param methods - SSH-Authentifizierungsmethoden
// @param timeout - Frist für den TCP-Aufbau (5 s beim ersten Verbinden)
// @param authKind - Anmeldeart, wenn sie schon vor dem Verbinden sicher
//
//	feststeht (genau eine Methode); sonst ClientAuthUnknown
//
// @return context.Context - Kontext (für Keepalive-Loop)
// @return *ConnectionStatus - Verbindungsstatus
// @return error - Fehler beim Verbinden (Netzwerkfehler als *networkError)
// @date   2026-12-07 13:45
func (m *SSHManager) dialSSH(conn Connection, methods []ssh.AuthMethod, timeout time.Duration, authKind ClientAuthMethod) (context.Context, *ConnectionStatus, error) {
	// Konfiguration erst nach der Namensauflösung bauen: Stammt die Adresse
	// vom öffentlichen Fallback-DNS, wird keinem unbekannten Host-Key vertraut
	// Der beim ersten Schlüsseltausch akzeptierte Host-Key wird gemerkt
	// (Direktübertragung: session-bind muss genau diesen Key nennen)
	var verifiedHostKey ssh.PublicKey
	newConfig := func(viaFallback bool) (*ssh.ClientConfig, error) {
		hostKeyCallback, err := m.getHostKeyCallback(!viaFallback)
		if err != nil {
			return nil, fmt.Errorf("HostKey-Prüfung fehlgeschlagen: %w", err)
		}
		return &ssh.ClientConfig{
			User: conn.User,
			Auth: methods,
			HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
				if err := hostKeyCallback(hostname, remote, key); err != nil {
					return err
				}
				if verifiedHostKey == nil {
					verifiedHostKey = key
				}
				return nil
			},
			Timeout: timeout,
		}, nil
	}

	client, err := dialSSHClient(m.resolver, m.dialTCP, conn.Host, conn.Port, timeout, newConfig)
	if err != nil {
		return nil, nil, err
	}
	recordClientHostKey(client, conn, verifiedHostKey)
	recordClientAuthMethod(client, authKind)

	ctx, cancel := context.WithCancel(context.Background())

	status := &ConnectionStatus{
		Connected:    true,
		SSHClient:    client,
		Listeners:    make([]net.Listener, 0),
		TunnelErrors: make(map[int]string),
		Cancel:       cancel,
	}

	// Tunnel starten (nur aktivierte)
	for _, tunnel := range conn.Tunnels {
		if !tunnel.Enabled {
			continue
		}
		listener, err := startTunnel(ctx, client, tunnel)
		if err != nil {
			m.logger.Warn("Tunnel localhost:%d fehlgeschlagen: %v", tunnel.LocalPort, err)
			status.TunnelErrors[tunnel.LocalPort] = err.Error()
			continue
		}
		m.logger.Info("Tunnel localhost:%d -> remote:%d gestartet", tunnel.LocalPort, tunnel.RemotePort)
		status.Listeners = append(status.Listeners, listener)
	}

	return ctx, status, nil
}

// registerConnection registriert eine Verbindung im Manager und startet Keepalive.
// Das Passwort wird als Byte-Kopie gehalten, damit es später aktiv gelöscht werden kann.
//
// @param conn - Verbindungskonfiguration
// @param status - Verbindungsstatus
// @param password - Passwort (für Reconnect, leerer String wenn nicht verfügbar)
// @param ctx - Kontext für Keepalive-Loop
// @date   2026-04-19 12:00
func (m *SSHManager) registerConnection(conn Connection, status *ConnectionStatus, password string, ctx context.Context) {
	// String → []byte kopiert den Inhalt in ein beschreibbares Slice.
	// Nur so kann clearPassword() den Speicher später wirklich überschreiben.
	var pwCopy []byte
	if password != "" {
		pwCopy = []byte(password)
	}

	managed := &ManagedConnection{
		Status:   status,
		Config:   conn,
		password: pwCopy,
	}

	m.mu.Lock()
	m.connections[conn.ID] = managed
	m.mu.Unlock()

	go m.keepaliveLoop(ctx, conn.ID)
}

// buildAutoAuthMethods sammelt alle verfügbaren Auth-Methoden automatisch:
// SSH-Agent + alle unverschlüsselten Keys aus ~/.ssh/
// Den konfigurierten Key (conn.KeyPath) probiert er zuerst.
//
// @param conn - Verbindungskonfiguration (für bevorzugten Key-Pfad)
// @return []ssh.AuthMethod - Gesammelte Auth-Methoden
// @date   2026-03-15 00:00
func (m *SSHManager) buildAutoAuthMethods(conn Connection) []ssh.AuthMethod {
	var methods []ssh.AuthMethod

	// 1. SSH-Agent versuchen (falls laufend)
	if agentAuth, err := m.getAgentAuth(); err == nil {
		methods = append(methods, agentAuth)
		m.logger.Info("SSH-Agent für Auto-Auth verfügbar")
	}

	// 2. Konfigurierten Key bevorzugt laden (falls angegeben)
	if conn.KeyPath != "" {
		if signers := m.loadKeysFromPaths([]string{conn.KeyPath}); len(signers) > 0 {
			methods = append(methods, ssh.PublicKeys(signers...))
		}
	}

	// 3. Alle anderen unverschlüsselten Keys aus ~/.ssh/ laden
	if signers := m.loadAllSSHKeys(conn.KeyPath); len(signers) > 0 {
		methods = append(methods, ssh.PublicKeys(signers...))
	}

	return methods
}

// loadAllSSHKeys lädt alle SSH-Private-Keys aus ~/.ssh/ die keine Passphrase haben.
// excludePath wird übersprungen (bereits separat geladen).
// Verwendet discoverSSHKeys für sichere Dateierkennung (Symlink-Filter + PEM-Whitelist).
//
// @param excludePath - Pfad der übersprungen werden soll (leer = nichts überspringen)
// @return []ssh.Signer - Geladene Signierer
// @date   2026-04-19 12:00
func (m *SSHManager) loadAllSSHKeys(excludePath string) []ssh.Signer {
	absExclude := ""
	if excludePath != "" {
		absExclude = expandTilde(excludePath)
	}
	return m.loadKeysFromPaths(discoverSSHKeys(absExclude, m.logger))
}

// loadKeysFromPaths lädt SSH-Private-Keys aus den angegebenen Pfaden.
// Verschlüsselte Keys werden still übersprungen.
//
// @param paths - Pfade zu den Key-Dateien
// @return []ssh.Signer - Erfolgreich geladene Signierer
// @date   2026-03-15 00:00
func (m *SSHManager) loadKeysFromPaths(paths []string) []ssh.Signer {
	var signers []ssh.Signer
	for _, path := range paths {
		path = expandTilde(path)

		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		signer, err := ssh.ParsePrivateKey(data)
		if err != nil {
			// Verschlüsselter Key (passphrase-protected) - still überspringen
			m.logger.Info("SSH-Key %s ist verschlüsselt oder ungültig, überspringe", filepath.Base(path))
			continue
		}
		m.logger.Info("SSH-Key geladen: %s", path)
		signers = append(signers, signer)
	}
	return signers
}

// expandTilde löst eine Tilde am Anfang eines Pfades zum Home-Verzeichnis auf.
// Blockiert Path-Traversal-Versuche: "~/../etc/passwd" würde sonst auf
// /etc/passwd expandieren. Liegt das Ergebnis außerhalb des Home-Verzeichnisses,
// wird der Original-Pfad unverändert zurückgegeben.
//
// @param path - Pfad mit möglicher Tilde
// @return string - Absoluter Pfad (oder Original bei Traversal-Versuch)
// @date   2026-04-19 12:00
func expandTilde(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}

	// filepath.Join normalisiert (.. aufgelöst) und Clean() entfernt Doppelpunkte.
	// Nach Normalisierung prüfen ob Ergebnis noch unter Home liegt.
	expanded := filepath.Join(home, path[2:])

	absExpanded, err1 := filepath.Abs(expanded)
	absHome, err2 := filepath.Abs(home)
	if err1 != nil || err2 != nil {
		return path
	}

	// Gültig: expanded == home ODER expanded beginnt mit home + Separator.
	// Ohne Separator-Check würde "/home/foo2" fälschlich als Treffer für "/home/foo" zählen.
	if absExpanded != absHome && !strings.HasPrefix(absExpanded, absHome+string(filepath.Separator)) {
		// Path-Traversal-Versuch → Original unverändert zurückgeben
		return path
	}
	return expanded
}

// IsSSHAuthError prüft ob ein Fehler ein SSH-Authentifizierungsfehler ist.
// Wird verwendet um zu entscheiden ob ein Passwort abgefragt werden soll.
//
// @param err - Zu prüfender Fehler
// @return bool - Ob es ein Auth-Fehler ist
// @date   2026-03-15 00:00
func IsSSHAuthError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "unable to authenticate") ||
		strings.Contains(msg, "no supported methods remain") ||
		strings.Contains(msg, "Permission denied") ||
		strings.Contains(msg, "permission denied")
}

// IsNetworkError prüft ob ein Fehler ein Netzwerkfehler ist (kein Auth-Fehler).
//
// @param err - Zu prüfender Fehler
// @return bool - Ob es ein Netzwerkfehler ist
// @date   2026-10-16 10:00
func IsNetworkError(err error) bool {
	if err == nil {
		return false
	}
	// Typisierter Fehler aus net_dial.go (DNS, TCP, Handshake-Timeout)
	var netErr *networkError
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "no route to host") ||
		strings.Contains(msg, "i/o timeout") ||
		strings.Contains(msg, "network unreachable") ||
		strings.Contains(msg, "connection timed out") ||
		strings.Contains(msg, "no such host") ||
		strings.Contains(msg, "dial tcp") && strings.Contains(msg, "timeout")
}

// Disconnect trennt eine SSH-Verbindung und entfernt sie aus dem Manager.
// Das gespeicherte Passwort wird dabei mit Nullen überschrieben, damit es
// nicht länger als nötig im Speicher verbleibt.
//
// @param id - ID der zu trennenden Verbindung
// @date   2026-04-19 12:00
func (m *SSHManager) Disconnect(id string) {
	m.mu.Lock()
	managed, ok := m.connections[id]
	if ok {
		delete(m.connections, id)
	}
	m.mu.Unlock()

	if !ok {
		return
	}

	// Passwort aus dem Speicher löschen (Defense-in-Depth gegen RAM-Dumps)
	managed.clearPassword()

	if managed.Status == nil {
		return
	}

	m.logger.Info("Trenne Verbindung %s", managed.Config.Name)
	DisconnectSSH(managed.Status)
}

// DisconnectAll trennt alle aktiven Verbindungen.
//
// @date   2026-03-15 00:00
func (m *SSHManager) DisconnectAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.connections))
	for id := range m.connections {
		ids = append(ids, id)
	}
	m.mu.Unlock()

	for _, id := range ids {
		m.Disconnect(id)
	}
}

// GetStatus gibt den Verbindungsstatus für eine ID zurück.
//
// @param id - Verbindungs-ID
// @return *ConnectionStatus - Status oder nil
// @return bool - Ob die Verbindung existiert
// @date   2026-03-15 00:00
func (m *SSHManager) GetStatus(id string) (*ConnectionStatus, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	managed, ok := m.connections[id]
	if !ok {
		return nil, false
	}
	return managed.Status, true
}

// IsConnected prüft ob eine Verbindung aktiv ist.
//
// @param id - Verbindungs-ID
// @return bool - Ob verbunden
// @date   2026-03-15 00:00
func (m *SSHManager) IsConnected(id string) bool {
	status, ok := m.GetStatus(id)
	return ok && status != nil && status.Connected
}

// GetUsedLocalPorts gibt alle lokalen Ports zurück, die von anderen aktiven
// Verbindungen (nicht excludeID) als Tunnel-Listener belegt sind.
// Schlüssel = lokaler Port, Wert = Name der belegenden Verbindung.
//
// @param excludeID - Diese Verbindungs-ID wird übersprungen (eigene Ports)
// @return map[int]string - Port → Verbindungsname
// @date   2026-03-28 14:00
func (m *SSHManager) GetUsedLocalPorts(excludeID string) map[int]string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	used := make(map[int]string)
	for id, managed := range m.connections {
		if id == excludeID {
			continue
		}
		if managed.Status == nil || !managed.Status.Connected {
			continue
		}
		// Aktive Tunnel-Listener: Adresse auslesen und Port extrahieren
		for _, listener := range managed.Status.Listeners {
			if listener == nil {
				continue
			}
			addr := listener.Addr().String() // "127.0.0.1:8080"
			if _, portStr, err := net.SplitHostPort(addr); err == nil {
				var port int
				if _, err := fmt.Sscanf(portStr, "%d", &port); err == nil {
					used[port] = managed.Config.Name
				}
			}
		}
	}
	return used
}

// buildAuthMethods erstellt SSH-Authentifizierungsmethoden für eine bestimmte
// konfigurierte Auth-Methode (wird für gespeicherte Konfigurationen verwendet).
//
// @param conn - Verbindungskonfiguration
// @param password - Passwort oder Passphrase
// @return []ssh.AuthMethod - Auth-Methoden
// @return error - Fehler
// @date   2026-03-15 00:00
func (m *SSHManager) buildAuthMethods(conn Connection, password string) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod

	switch conn.AuthType {
	case AuthPassword:
		// Passwort-Authentifizierung
		methods = append(methods, ssh.Password(password))

	case AuthKey:
		// SSH-Schlüssel lesen
		keyData, err := os.ReadFile(expandTilde(conn.KeyPath))
		if err != nil {
			return nil, fmt.Errorf("SSH-Schlüssel %s konnte nicht gelesen werden: %w", conn.KeyPath, err)
		}

		var signer ssh.Signer
		if password != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(keyData, []byte(password))
		} else {
			signer, err = ssh.ParsePrivateKey(keyData)
		}
		if err != nil {
			return nil, fmt.Errorf("SSH-Schlüssel konnte nicht geparst werden: %w", err)
		}
		methods = append(methods, ssh.PublicKeys(signer))

	case AuthAgent:
		// SSH-Agent-Authentifizierung
		agentAuth, err := m.getAgentAuth()
		if err != nil {
			return nil, fmt.Errorf("SSH-Agent nicht verfügbar: %w", err)
		}
		methods = append(methods, agentAuth)
	}

	return methods, nil
}

// getAgentAuth stellt eine Verbindung zum SSH-Agent her und gibt die
// Authentifizierungsmethode zurück.
//
// @return ssh.AuthMethod - Agent-basierte Authentifizierung
// @return error - Fehler bei Agent-Verbindung
// @date   2026-03-15 00:00
func (m *SSHManager) getAgentAuth() (ssh.AuthMethod, error) {
	// SSH_AUTH_SOCK Umgebungsvariable lesen
	socketPath := os.Getenv("SSH_AUTH_SOCK")
	if socketPath == "" {
		return nil, fmt.Errorf("SSH_AUTH_SOCK nicht gesetzt - SSH-Agent läuft nicht")
	}

	// Verbindung zum Agent-Socket aufbauen
	agentConn, err := net.Dial("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("Verbindung zum SSH-Agent fehlgeschlagen: %w", err)
	}

	// Agent-Client erstellen
	agentClient := sshagent.NewClient(agentConn)

	return ssh.PublicKeysCallback(agentClient.Signers), nil
}

// getHostKeyCallback erstellt einen HostKey-Callback.
// known_hosts MUSS existieren. Neue Hosts werden automatisch hinzugefügt
// (nur wenn allowNewHosts), geänderte Keys werden abgelehnt (MITM-Schutz).
//
// @param allowNewHosts - false wenn die Adresse vom öffentlichen Fallback-
//
//	DNS stammt: dann wird ein unbekannter Key abgelehnt (untrustedHostError)
//
// @return ssh.HostKeyCallback - Callback-Funktion
// @return error - Fehler wenn known_hosts nicht verfügbar
// @date   2026-10-16 11:00
func (m *SSHManager) getHostKeyCallback(allowNewHosts bool) (ssh.HostKeyCallback, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("Home-Verzeichnis nicht ermittelbar: %w", err)
	}

	sshDir := home + "/.ssh"
	knownHostsPath := sshDir + "/known_hosts"

	// SSH-Verzeichnis erstellen falls nötig
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		return nil, fmt.Errorf("SSH-Verzeichnis konnte nicht erstellt werden: %w", err)
	}

	// known_hosts erstellen falls nötig
	if _, err := os.Stat(knownHostsPath); os.IsNotExist(err) {
		if err := os.WriteFile(knownHostsPath, []byte{}, 0600); err != nil {
			return nil, fmt.Errorf("known_hosts konnte nicht erstellt werden: %w", err)
		}
		// Unter Windows wirkt 0600 nicht - DACL-Härtung nachziehen
		_ = restrictFilePermissions(knownHostsPath)
		m.logger.Info("known_hosts erstellt: %s", knownHostsPath)
	}

	// known_hosts-Callback erstellen
	hostKeyCallback, err := knownhosts.New(knownHostsPath)
	if err != nil {
		return nil, fmt.Errorf("known_hosts konnte nicht geladen werden: %w", err)
	}

	// Wrapper: unbekannte Hosts automatisch hinzufügen,
	// geänderte Keys ablehnen (MITM-Schutz)
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := hostKeyCallback(hostname, remote, key)
		if err != nil {
			knownHostsErr, ok := err.(*knownhosts.KeyError)
			if ok && len(knownHostsErr.Want) == 0 {
				// Neuer Host über öffentlichen Fallback-DNS: Adresse könnte
				// gefälscht sein -> nicht automatisch vertrauen
				if !allowNewHosts {
					m.logger.Warn("Unbekannter Host-Key für %s über Fallback-DNS - abgelehnt", hostname)
					return &untrustedHostError{Hostname: hostname}
				}
				// Neuer Host - Key speichern
				m.logger.Info("Neuer Host-Key gespeichert für %s", hostname)
				return appendKnownHost(knownHostsPath, hostname, key)
			}
			// Key geändert - MITM-Warnung!
			m.logger.Error("HOST-KEY GEÄNDERT für %s - möglicher MITM-Angriff!", hostname)
			return &HostKeyChangedError{Hostname: hostname}
		}
		return nil
	}, nil
}

// keepaliveLoop sendet regelmäßig Keepalive-Pakete und erkennt
// Verbindungsabbrüche. Bei Abbruch wird automatisch ein Reconnect versucht.
//
// @param ctx - Kontext zum Beenden
// @param connID - ID der zu überwachenden Verbindung
// @date   2026-03-15 00:00
func (m *SSHManager) keepaliveLoop(ctx context.Context, connID string) {
	ticker := time.NewTicker(KeepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.mu.RLock()
			managed, ok := m.connections[connID]
			m.mu.RUnlock()

			if !ok || managed.Status == nil || !managed.Status.Connected {
				return
			}

			// Keepalive-Paket senden (SSH Global Request)
			_, _, err := managed.Status.SSHClient.SendRequest("keepalive@ssh-easy", true, nil)
			if err != nil {
				m.logger.Warn("Keepalive fehlgeschlagen für %s: %v", managed.Config.Name, err)
				managed.Status.Connected = false

				// Reconnect versuchen
				go m.reconnect(connID)
				return
			}
		}
	}
}

// reconnect versucht eine abgebrochene Verbindung wiederherzustellen.
// Maximal ReconnectMaxRetries Versuche mit ReconnectDelay Pause.
// Verwendet Auto-Auth (Agent + alle Schlüssel) dann gespeichertes Passwort.
// Anmeldeart: Auto-Auth bietet eine gemischte Liste an (Agent und Schlüssel
// in einem Versuch) -> ClientAuthUnknown; das Passwort -> ClientAuthPassword,
// wenn der Server es wirklich abgefragt hat.
//
// @param connID - ID der wiederherzustellenden Verbindung
// @date   2026-12-07 13:45
func (m *SSHManager) reconnect(connID string) {
	m.mu.Lock()
	managed, ok := m.connections[connID]
	if !ok {
		m.mu.Unlock()
		return
	}

	// Prüfen ob bereits Reconnect läuft
	if managed.reconnecting {
		m.mu.Unlock()
		return
	}
	managed.reconnecting = true
	managed.reconnectCount = 0
	m.mu.Unlock()

	m.logger.Info("Starte Reconnect für %s...", managed.Config.Name)

	// Alte Verbindung aufräumen
	DisconnectSSH(managed.Status)

	for i := 0; i < ReconnectMaxRetries; i++ {
		m.mu.RLock()
		_, stillExists := m.connections[connID]
		m.mu.RUnlock()

		if !stillExists {
			// Verbindung wurde manuell gelöscht
			return
		}

		m.logger.Info("Reconnect-Versuch %d/%d fuer %s",
			i+1, ReconnectMaxRetries, managed.Config.Name)

		// Abbrechbares Warten: endet entweder nach ReconnectDelay oder beim Shutdown
		select {
		case <-time.After(ReconnectDelay):
		case <-m.done:
			m.logger.Info("Reconnect für %s durch Shutdown abgebrochen", managed.Config.Name)
			return
		}

		// Auto-Auth versuchen (Agent + alle Schlüssel)
		autoMethods := m.buildAutoAuthMethods(managed.Config)
		var status *ConnectionStatus
		var ctx context.Context
		var err error

		if len(autoMethods) > 0 {
			// Gemischte Liste: welche Methode gewann, ist nicht sicher bestimmbar
			ctx, status, err = m.dialSSH(managed.Config, autoMethods, ReconnectDialTimeout, ClientAuthUnknown)
		}

		// Falls Auto fehlschlägt und Passwort bekannt: Passwort versuchen.
		// string()-Konvertierung erstellt eine temporäre Kopie für ssh.Password();
		// das []byte im ManagedConnection bleibt die einzige persistent gehaltene Version
		// und kann bei Disconnect überschrieben werden.
		if (err != nil || len(autoMethods) == 0) && len(managed.password) > 0 {
			m.logger.Info("Auto-Reconnect fehlgeschlagen, versuche Passwort...")
			var passwordUsed atomic.Bool
			pwMethods := []ssh.AuthMethod{trackedPasswordAuth(string(managed.password), &passwordUsed)}
			ctx, status, err = m.dialSSH(managed.Config, pwMethods, ReconnectDialTimeout, ClientAuthUnknown)
			if err == nil && passwordUsed.Load() {
				recordClientAuthMethod(status.SSHClient, ClientAuthPassword)
			}
		}

		if err != nil {
			m.logger.Warn("Reconnect %d fehlgeschlagen: %v", i+1, err)
			continue
		}

		// Reconnect erfolgreich
		m.mu.Lock()
		if existingManaged, ok := m.connections[connID]; ok {
			existingManaged.Status = status
			existingManaged.reconnecting = false
			existingManaged.reconnectCount = i + 1
		}
		m.mu.Unlock()

		m.logger.Info("Reconnect erfolgreich für %s nach %d Versuchen", managed.Config.Name, i+1)

		// Keepalive-Loop fuer neue Verbindung starten
		go m.keepaliveLoop(ctx, connID)
		return
	}

	m.logger.Error("Reconnect fehlgeschlagen für %s nach %d Versuchen",
		managed.Config.Name, ReconnectMaxRetries)

	m.mu.Lock()
	if existingManaged, ok := m.connections[connID]; ok {
		existingManaged.reconnecting = false
	}
	m.mu.Unlock()
}
