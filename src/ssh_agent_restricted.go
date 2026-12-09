// Paket main - Eingeschränkter SSH-Agent für die Direktübertragung (Build 94)
//
// Zweck: Bei der Direktübertragung Server 1 -> Server 2 baut Server 1 selbst
// eine SSH-Verbindung zu Server 2 auf (rsync über ssh). Anmelden kann er sich
// nur über einen Agenten, den ssh-easy ihm für die Dauer der Übertragung
// weiterreicht. Dieser Agent ist NICHT der System-Agent, sondern ein eigener,
// stark eingeschränkter Agent in reinem Go (läuft auf allen 4 Plattformen):
//
//   - Er kennt genau EINEN Schlüssel: die Schlüsseldatei, mit der ssh-easy
//     selbst Server 2 angemeldet hat (siehe ssh_agent_restricted_target.go).
//   - Erlaubt sind nur "Schlüssel auflisten" und "Signieren". Hinzufügen,
//     Entfernen, Sperren, Entsperren und Signers liefern immer einen Fehler.
//   - Signiert wird nur, wenn die Agent-Verbindung vorher per
//     "session-bind@openssh.com" an GENAU den Host-Key von Server 2 gebunden
//     wurde (Bindungs-Signatur gültig, is_forwarding = false) UND die zu
//     signierenden Daten eine SSH-Anmeldeanfrage (RFC 4252, Abschnitt 7) sind:
//     gebundene Session-ID, Benutzer von Server 2, Dienst "ssh-connection",
//     Methode "publickey" oder "publickey-hostbound-v00@openssh.com" (dann
//     muss das Host-Key-Feld der Host-Key von Server 2 sein), genau dieser
//     öffentliche Schlüssel, passender Algorithmus, keine Restbytes.
//     So kann Root auf Server 1 die Unterschrift nicht für einen anderen
//     Server verwenden, der denselben Schlüssel akzeptiert.
//   - Höchstens MaxSignatures Unterschriften je Freigabe (Standard 2), nur
//     innerhalb der Lebensdauer (Standard 2 min). Close() oder Ablauf machen
//     die Freigabe sofort und endgültig tot; offene Agent-Kanäle werden
//     geschlossen. Jeder abgelehnte Bindungs- oder Signaturversuch beendet
//     die Freigabe ebenfalls (er deutet auf Missbrauch hin).
//
// Ohne session-bind (OpenSSH < 8.9 auf Server 1) wird nie signiert. Das ist
// die Nutzerentscheidung F1 (2026-12-04): dann kein Direktweg, Rückfall.
//
// API für den Datei-Manager (T4), typischer Ablauf:
//
//	target, err := NewAgentTarget(client2)          // TF1.8: Schlüsseldatei von Server 2
//	if err != nil { /* Rückfall: Passwort oder System-Agent */ }
//	kh, err := TargetKnownHosts(target)              // TF1.7: known_hosts-Zeile für Server 1
//	if err != nil { /* Rückfall */ }
//	ra, err := NewRestrictedAgent(target, RestrictedAgentOptions{Logger: log})
//	defer ra.Close()                                 // nach Ende, Fehler und Esc
//	session, _ := client1.NewSession()
//	if err := ForwardRestrictedAgent(client1, session, ra); err != nil {
//		/* errors.Is(err, ErrAgentForwardingDenied): sshd auf Server 1 verbietet es -> Rückfall */
//	}
//	session.Start(festerBefehl) ...                  // ssh -F <Auftrag>/ssh_config ssh-easy-target ...
//	ra.Close()                                       // Zeitfenster sofort schließen
//
// Pro Exec-Sitzung (Probeverbindung, rsync) eine eigene Freigabe anlegen.
// Mehrere Freigaben nacheinander auf demselben Client sind erlaubt; zwei
// gleichzeitig aktive auf demselben Client nicht (ErrAgentGrantBusy).
// Der Kanal-Handler für "auth-agent@openssh.com" wird je Client nur einmal
// angemeldet und lehnt außerhalb einer aktiven Freigabe jeden Kanal ab.
//
// Das Agent-Protokoll wird bewusst NICHT mit agent.ServeAgent bedient:
// ServeAgent schreibt Fehler per log.Printf auf stderr (zerstört die
// Terminal-Oberfläche) und erlaubt Anfragen bis 16 MiB. serveRestrictedAgent
// begrenzt Anfragen auf restrictedAgentMaxMessage und kennt nur die drei
// erlaubten Nachrichtentypen.
//
// Schlüsselmaterial wird nie geloggt und nie auf einen Server geschrieben;
// Server 1 sieht nur den öffentlichen Schlüssel und einzelne Unterschriften.
//
// @author Kurt Ingwer
// @date   2026-12-04 12:15
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	sshagent "golang.org/x/crypto/ssh/agent"
)

// Feste Werte des eingeschränkten Agenten.
const (
	// restrictedAgentDefaultMaxSignatures - Unterschriften je Freigabe:
	// eine für die Anmeldung, eine Reserve (z. B. Algorithmus-Rückfall)
	restrictedAgentDefaultMaxSignatures = 2
	// restrictedAgentDefaultLifetime - Zeitfenster einer Freigabe. Gebraucht
	// wird der Agent nur beim Anmelden; eine laufende rsync-Verbindung ist
	// danach schon angemeldet und braucht ihn nicht mehr.
	restrictedAgentDefaultLifetime = 2 * time.Minute
	// restrictedAgentMaxMessage - größte angenommene Agent-Nachricht. Eine
	// Anmeldeanfrage ist selbst mit RSA-8192-Schlüssel und Host-Key unter
	// 4 KiB; OpenSSH begrenzt auf 256 KiB, ServeAgent sogar erst bei 16 MiB.
	restrictedAgentMaxMessage = 64 << 10
	// restrictedAgentMaxRequests - Anfragen je Agent-Verbindung; ein ssh-Client
	// braucht drei (session-bind, Liste, Signatur)
	restrictedAgentMaxRequests = 32
	// restrictedAgentMaxChannels - Agent-Kanäle je Freigabe insgesamt
	restrictedAgentMaxChannels = 8
	// restrictedAgentMaxOpenChannels - gleichzeitig offene Agent-Kanäle
	restrictedAgentMaxOpenChannels = 4
	// restrictedAgentMaxSessionID - längste Session-ID (wie OpenSSH: 128 Byte)
	restrictedAgentMaxSessionID = 128
	// restrictedAgentKeyComment - Kommentar des einen Schlüssels in der Liste.
	// Fester Text, damit kein lokaler Dateipfad zum Server gelangt.
	restrictedAgentKeyComment = "ssh-easy-transfer"
)

// Namen aus dem SSH- und Agent-Protokoll.
const (
	// agentChannelType - Kanaltyp, über den sshd den weitergereichten Agenten anspricht
	agentChannelType = "auth-agent@openssh.com"
	// agentSessionBindExtension - Erweiterung zum Binden an Session und Host-Key
	agentSessionBindExtension = "session-bind@openssh.com"
	// userauthMethodPublickey - Anmeldemethode nach RFC 4252
	userauthMethodPublickey = "publickey"
	// userauthMethodHostbound - OpenSSH-Variante mit zusätzlichem Host-Key-Feld
	userauthMethodHostbound = "publickey-hostbound-v00@openssh.com"
	// userauthService - Dienst, für den die Anmeldung gilt
	userauthService = "ssh-connection"
	// msgUserauthRequest - SSH_MSG_USERAUTH_REQUEST (RFC 4252)
	msgUserauthRequest = 50
)

// Nachrichtennummern aus PROTOCOL.agent (nur die, die hier gebraucht werden).
const (
	agentMsgFailure             = 5
	agentMsgSuccess             = 6
	agentMsgRequestIdentities   = 11
	agentMsgIdentitiesAnswer    = 12
	agentMsgSignRequest         = 13
	agentMsgSignResponse        = 14
	agentMsgExtension           = 27
	agentMsgExtensionFailure    = 28
	agentSignFlagRSASHA256      = 2
	agentSignFlagRSASHA512      = 4
	restrictedAgentSignFlagMask = agentSignFlagRSASHA256 | agentSignFlagRSASHA512
)

// Fehlerwerte des eingeschränkten Agenten. Aufrufer prüfen mit errors.Is.
var (
	// ErrRestrictedAgentDenied - Operation ist bei diesem Agenten nie erlaubt
	// (Add, Remove, RemoveAll, Lock, Unlock, Signers)
	ErrRestrictedAgentDenied = errors.New("eingeschränkter Agent: Operation nicht erlaubt")
	// ErrRestrictedAgentClosed - Freigabe beendet (Close, Ablauf, Missbrauch)
	ErrRestrictedAgentClosed = errors.New("eingeschränkter Agent: Freigabe beendet")
	// ErrRestrictedAgentNotBound - Signaturwunsch ohne gültiges session-bind
	ErrRestrictedAgentNotBound = errors.New("eingeschränkter Agent: Verbindung nicht per session-bind gebunden")
	// ErrRestrictedAgentBadBind - session-bind ungültig (fremder Host-Key,
	// falsche Signatur, is_forwarding, zweites Binden, Formatfehler)
	ErrRestrictedAgentBadBind = errors.New("eingeschränkter Agent: session-bind abgelehnt")
	// ErrRestrictedAgentBadRequest - zu signierende Daten sind keine passende
	// Anmeldeanfrage für Server 2
	ErrRestrictedAgentBadRequest = errors.New("eingeschränkter Agent: keine passende Anmeldeanfrage")
	// ErrRestrictedAgentLimit - Höchstzahl an Unterschriften erreicht
	ErrRestrictedAgentLimit = errors.New("eingeschränkter Agent: Höchstzahl an Signaturen erreicht")
	// ErrAgentForwardingDenied - sshd auf Server 1 lehnt Agent-Weiterleitung ab
	ErrAgentForwardingDenied = errors.New("Agent-Weiterleitung vom Server abgelehnt")
	// ErrAgentGrantBusy - auf diesem Client ist schon eine Freigabe aktiv,
	// oder diese Freigabe wurde schon weitergereicht
	ErrAgentGrantBusy = errors.New("eingeschränkter Agent: Freigabe bereits aktiv")
)

// RestrictedAgentOptions steuert eine Freigabe. Nullwerte = Standard.
//
// @date 2026-12-04 12:15
type RestrictedAgentOptions struct {
	// MaxSignatures - höchstens so viele Unterschriften (0 = 2)
	MaxSignatures int
	// Lifetime - Zeitfenster ab NewRestrictedAgent (0 = 2 Minuten)
	Lifetime time.Duration
	// Logger - optional; bekommt Ablehnungsgründe, nie Schlüsselmaterial
	Logger *Logger
	// Now - Uhr für Tests (nil = time.Now)
	Now func() time.Time
}

// RestrictedAgent ist EINE zeitlich begrenzte Freigabe des einen Schlüssels
// für Server 2. Jede Agent-Verbindung (jeder auth-agent-Kanal) bekommt über
// NewConnection eine eigene Sicht mit eigenem session-bind-Zustand; Zähler,
// Zeitfenster und der Schlüssel gehören der Freigabe.
//
// @date 2026-12-04 12:15
type RestrictedAgent struct {
	// mu schützt alle folgenden Felder
	mu sync.Mutex
	// signer - privater Schlüssel (nil nach Close)
	signer ssh.Signer
	// publicKey - öffentlicher Schlüssel als Wire-Format (für Vergleiche)
	publicKey []byte
	// keyType - Schlüsseltyp, z. B. "ssh-ed25519" oder "ssh-rsa"
	keyType string
	// user - Benutzer auf Server 2
	user string
	// hostKey - Host-Key von Server 2 im Wire-Format
	hostKey []byte
	// maxSignatures - Obergrenze der Unterschriften
	maxSignatures int
	// signatures - bisher geleistete Unterschriften
	signatures int
	// deadline - Ende des Zeitfensters
	deadline time.Time
	// now - Uhr (Tests)
	now func() time.Time
	// closed - Freigabe endgültig beendet
	closed bool
	// attached - wurde schon an eine Sitzung weitergereicht
	attached bool
	// channelsTotal - bisher angenommene Agent-Kanäle
	channelsTotal int
	// openChannels - gerade offene Agent-Kanäle (werden bei Close geschlossen)
	openChannels map[io.Closer]struct{}
	// timer - schließt die Freigabe bei Ablauf
	timer *time.Timer
	// logger - optional
	logger *Logger
}

// NewRestrictedAgent legt eine Freigabe für den Schlüssel aus target an.
// Das Zeitfenster beginnt sofort.
//
// @param target - Ziel (Server 2) aus NewAgentTarget
// @param opts   - Grenzen und Logger
// @return *RestrictedAgent - neue Freigabe
// @return error - target unvollständig
// @date 2026-12-04 12:15
func NewRestrictedAgent(target *AgentTarget, opts RestrictedAgentOptions) (*RestrictedAgent, error) {
	if target == nil || target.signer == nil || target.HostKey == nil || target.User == "" {
		return nil, errors.New("eingeschränkter Agent: Ziel unvollständig")
	}
	if !bytes.Equal(target.signer.PublicKey().Marshal(), target.PublicKey.Marshal()) {
		return nil, errors.New("eingeschränkter Agent: Schlüssel passt nicht zum Ziel")
	}
	maxSig := opts.MaxSignatures
	if maxSig <= 0 {
		maxSig = restrictedAgentDefaultMaxSignatures
	}
	lifetime := opts.Lifetime
	if lifetime <= 0 {
		lifetime = restrictedAgentDefaultLifetime
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	ra := &RestrictedAgent{
		signer:        target.signer,
		publicKey:     target.PublicKey.Marshal(),
		keyType:       target.PublicKey.Type(),
		user:          target.User,
		hostKey:       target.HostKey.Marshal(),
		maxSignatures: maxSig,
		deadline:      now().Add(lifetime),
		now:           now,
		openChannels:  make(map[io.Closer]struct{}),
		logger:        opts.Logger,
	}
	// Ablauf schließt aktiv (auch offene Kanäle); usableLocked prüft zusätzlich
	// die Uhr, damit Tests mit eigener Uhr nicht auf den Timer warten müssen
	ra.timer = time.AfterFunc(lifetime, ra.Close)
	return ra, nil
}

// Close beendet die Freigabe sofort und endgültig: keine Liste, keine
// Unterschrift mehr, offene Agent-Kanäle werden geschlossen. Mehrfacher
// Aufruf ist erlaubt.
//
// @date 2026-12-04 12:15
func (ra *RestrictedAgent) Close() {
	ra.mu.Lock()
	if ra.closed {
		ra.mu.Unlock()
		return
	}
	ra.closed = true
	ra.signer = nil
	if ra.timer != nil {
		ra.timer.Stop()
	}
	channels := make([]io.Closer, 0, len(ra.openChannels))
	for ch := range ra.openChannels {
		channels = append(channels, ch)
	}
	ra.openChannels = make(map[io.Closer]struct{})
	ra.mu.Unlock()
	// Kanäle außerhalb der Sperre schließen (Close kann blockieren)
	for _, ch := range channels {
		_ = ch.Close()
	}
}

// Closed meldet, ob die Freigabe beendet ist (Close, Ablauf oder Missbrauch).
//
// @return bool - true = tot
// @date 2026-12-04 12:15
func (ra *RestrictedAgent) Closed() bool {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return !ra.usableLocked()
}

// Signatures liefert die Zahl der bisher geleisteten Unterschriften.
//
// @return int - Anzahl
// @date 2026-12-04 12:15
func (ra *RestrictedAgent) Signatures() int {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return ra.signatures
}

// usableLocked prüft, ob die Freigabe noch gilt. Sperre muss gehalten sein.
//
// @return bool - true = offen und im Zeitfenster
// @date 2026-12-04 12:15
func (ra *RestrictedAgent) usableLocked() bool {
	return !ra.closed && ra.signer != nil && ra.now().Before(ra.deadline)
}

// reject beendet die Freigabe nach einem Missbrauchsversuch und protokolliert
// den Grund (ohne Schlüsselmaterial).
//
// @param err - Ablehnungsgrund
// @return error - derselbe Fehler (für return reject(...))
// @date 2026-12-04 12:15
func (ra *RestrictedAgent) reject(err error) error {
	if ra.logger != nil {
		ra.logger.Warn("Direktübertragung: %v - Agent-Freigabe beendet", err)
	}
	ra.Close()
	return err
}

// NewConnection liefert die Sicht EINER Agent-Verbindung auf die Freigabe.
// Jede Sicht hat ihren eigenen session-bind-Zustand (wie bei OpenSSH je
// Socket-Verbindung). Implementiert agent.ExtendedAgent.
//
// @return sshagent.ExtendedAgent - Agent für genau eine Verbindung
// @date 2026-12-04 12:15
func (ra *RestrictedAgent) NewConnection() sshagent.ExtendedAgent {
	return &restrictedAgentConn{grant: ra}
}

// restrictedAgentConn ist der Agent einer einzelnen Verbindung.
//
// @date 2026-12-04 12:15
type restrictedAgentConn struct {
	// grant - gemeinsame Freigabe (Schlüssel, Zähler, Zeitfenster)
	grant *RestrictedAgent
	// mu schützt die Bindungsfelder
	mu sync.Mutex
	// bindTried - session-bind wurde schon einmal versucht (nur einmal erlaubt)
	bindTried bool
	// sessionID - gebundene Session-ID (nil = nicht gebunden)
	sessionID []byte
}

// List liefert genau den einen Schlüssel, solange die Freigabe gilt.
//
// @return []*sshagent.Key - ein Schlüssel
// @return error - ErrRestrictedAgentClosed nach Ende
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) List() ([]*sshagent.Key, error) {
	ra := c.grant
	ra.mu.Lock()
	defer ra.mu.Unlock()
	if !ra.usableLocked() {
		return nil, ErrRestrictedAgentClosed
	}
	return []*sshagent.Key{{
		Format:  ra.keyType,
		Blob:    append([]byte(nil), ra.publicKey...),
		Comment: restrictedAgentKeyComment,
	}}, nil
}

// Sign signiert ohne Flags (siehe SignWithFlags).
//
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return c.SignWithFlags(key, data, 0)
}

// SignWithFlags signiert data nur, wenn alle Bedingungen erfüllt sind (siehe
// Kopfkommentar). Jede Ablehnung beendet die ganze Freigabe.
//
// @param key   - gewünschter Schlüssel (muss der eine sein)
// @param data  - zu signierende Daten (SSH-Anmeldeanfrage)
// @param flags - RSA-Hashwahl (SHA-256/512); bei anderen Typen 0
// @return *ssh.Signature - Unterschrift
// @return error - Ablehnungsgrund
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) SignWithFlags(key ssh.PublicKey, data []byte, flags sshagent.SignatureFlags) (*ssh.Signature, error) {
	ra := c.grant
	c.mu.Lock()
	sessionID := c.sessionID
	c.mu.Unlock()

	ra.mu.Lock()
	if !ra.usableLocked() {
		ra.mu.Unlock()
		return nil, ErrRestrictedAgentClosed
	}
	publicKey, keyType, user, hostKey := ra.publicKey, ra.keyType, ra.user, ra.hostKey
	ra.mu.Unlock()

	if key == nil || !bytes.Equal(key.Marshal(), publicKey) {
		return nil, ra.reject(fmt.Errorf("%w: fremder Schlüssel", ErrRestrictedAgentBadRequest))
	}
	if sessionID == nil {
		return nil, ra.reject(ErrRestrictedAgentNotBound)
	}
	algo, err := restrictedSignAlgorithm(keyType, flags)
	if err != nil {
		return nil, ra.reject(err)
	}
	if err := checkUserauthRequest(data, sessionID, user, publicKey, keyType, algo, hostKey); err != nil {
		return nil, ra.reject(err)
	}

	// Zähler und Schlüssel erst unmittelbar vor dem Signieren unter Sperre
	// belegen: zwei gleichzeitige Anfragen können die Grenze nicht überschreiten
	ra.mu.Lock()
	if !ra.usableLocked() {
		ra.mu.Unlock()
		return nil, ErrRestrictedAgentClosed
	}
	if ra.signatures >= ra.maxSignatures {
		ra.mu.Unlock()
		return nil, ra.reject(ErrRestrictedAgentLimit)
	}
	ra.signatures++
	signer := ra.signer
	ra.mu.Unlock()

	if algo != "" {
		algSigner, ok := signer.(ssh.AlgorithmSigner)
		if !ok {
			return nil, ra.reject(fmt.Errorf("%w: Algorithmus nicht unterstützt", ErrRestrictedAgentBadRequest))
		}
		return algSigner.SignWithAlgorithm(rand.Reader, data, algo)
	}
	return signer.Sign(rand.Reader, data)
}

// restrictedSignAlgorithm bestimmt den Signaturalgorithmus aus Schlüsseltyp
// und Flags. RSA nur mit SHA-256/512 (kein SHA-1), andere Typen ohne Flags.
//
// @param keyType - Typ des einen Schlüssels
// @param flags   - Flags der Signaturanfrage
// @return string - Algorithmus für SignWithAlgorithm ("" = Standard des Typs)
// @return error - unzulässige Kombination
// @date 2026-12-04 12:15
func restrictedSignAlgorithm(keyType string, flags sshagent.SignatureFlags) (string, error) {
	if uint32(flags)&^restrictedAgentSignFlagMask != 0 {
		return "", fmt.Errorf("%w: unbekannte Flags", ErrRestrictedAgentBadRequest)
	}
	if keyType != ssh.KeyAlgoRSA {
		if flags != 0 {
			return "", fmt.Errorf("%w: Flags nur bei RSA", ErrRestrictedAgentBadRequest)
		}
		return "", nil
	}
	switch flags {
	case agentSignFlagRSASHA256:
		return ssh.KeyAlgoRSASHA256, nil
	case agentSignFlagRSASHA512:
		return ssh.KeyAlgoRSASHA512, nil
	}
	return "", fmt.Errorf("%w: RSA nur mit SHA-256 oder SHA-512", ErrRestrictedAgentBadRequest)
}

// userauthRequestHead ist der feste Anfang einer publickey-Anmeldeanfrage
// mit Signatur (RFC 4252, Abschnitt 7), wie sie der Client signieren lässt.
type userauthRequestHead struct {
	SessionID  []byte
	Type       byte
	User       string
	Service    string
	Method     string
	SigFollows bool
	Algorithm  string
	PublicKey  []byte
	Rest       []byte `ssh:"rest"`
}

// checkUserauthRequest prüft, ob data genau eine Anmeldeanfrage für Server 2
// mit dem einen Schlüssel in der gebundenen Sitzung ist (Aufbau wie
// parse_userauth_request in OpenSSHs ssh-agent.c, aber strenger: Benutzer,
// Session-ID und Host-Key werden immer geprüft).
//
// @param data       - zu signierende Daten
// @param sessionID  - gebundene Session-ID
// @param user       - erwarteter Benutzer auf Server 2
// @param publicKey  - der eine öffentliche Schlüssel (Wire-Format)
// @param keyType    - dessen Typ
// @param algo       - Algorithmus aus den Flags ("" = keyType)
// @param hostKey    - Host-Key von Server 2 (Wire-Format)
// @return error - nil = passt
// @date 2026-12-04 12:15
func checkUserauthRequest(data, sessionID []byte, user string, publicKey []byte, keyType, algo string, hostKey []byte) error {
	var req userauthRequestHead
	if err := ssh.Unmarshal(data, &req); err != nil {
		return fmt.Errorf("%w: Aufbau", ErrRestrictedAgentBadRequest)
	}
	if !bytes.Equal(req.SessionID, sessionID) {
		return fmt.Errorf("%w: andere Session-ID", ErrRestrictedAgentBadRequest)
	}
	if req.Type != msgUserauthRequest {
		return fmt.Errorf("%w: keine Anmeldeanfrage", ErrRestrictedAgentBadRequest)
	}
	if req.User != user {
		return fmt.Errorf("%w: anderer Benutzer", ErrRestrictedAgentBadRequest)
	}
	if req.Service != userauthService {
		return fmt.Errorf("%w: anderer Dienst", ErrRestrictedAgentBadRequest)
	}
	if !req.SigFollows {
		return fmt.Errorf("%w: ohne Signatur", ErrRestrictedAgentBadRequest)
	}
	wantAlgo := algo
	if wantAlgo == "" {
		wantAlgo = keyType
	}
	if req.Algorithm != wantAlgo {
		return fmt.Errorf("%w: anderer Algorithmus", ErrRestrictedAgentBadRequest)
	}
	if !bytes.Equal(req.PublicKey, publicKey) {
		return fmt.Errorf("%w: anderer Schlüssel", ErrRestrictedAgentBadRequest)
	}
	switch req.Method {
	case userauthMethodPublickey:
		if len(req.Rest) != 0 {
			return fmt.Errorf("%w: Restbytes", ErrRestrictedAgentBadRequest)
		}
	case userauthMethodHostbound:
		var tail struct {
			HostKey []byte
		}
		// Unmarshal lehnt Restbytes nach dem Host-Key-Feld selbst ab
		if err := ssh.Unmarshal(req.Rest, &tail); err != nil {
			return fmt.Errorf("%w: Host-Key-Feld", ErrRestrictedAgentBadRequest)
		}
		if !bytes.Equal(tail.HostKey, hostKey) {
			return fmt.Errorf("%w: anderer Host-Key", ErrRestrictedAgentBadRequest)
		}
	default:
		return fmt.Errorf("%w: andere Methode", ErrRestrictedAgentBadRequest)
	}
	return nil
}

// sessionBindRequest ist der Inhalt von session-bind@openssh.com
// (PROTOCOL.agent): Host-Key, Session-ID, Signatur, is_forwarding.
type sessionBindRequest struct {
	HostKey      []byte
	SessionID    []byte
	Signature    []byte
	IsForwarding bool
}

// Extension verarbeitet session-bind@openssh.com; alle anderen Erweiterungen
// gelten als nicht unterstützt.
//
// @param extensionType - Name der Erweiterung
// @param contents      - Inhalt (ohne Namen)
// @return []byte - nil = Erfolg (SSH_AGENT_SUCCESS)
// @return error - Ablehnung
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) Extension(extensionType string, contents []byte) ([]byte, error) {
	if extensionType != agentSessionBindExtension {
		return nil, sshagent.ErrExtensionUnsupported
	}
	return nil, c.bind(contents)
}

// bind prüft ein session-bind und merkt sich bei Erfolg die Session-ID.
// Nur EIN Bindungsversuch je Verbindung; jede Ablehnung beendet die Freigabe.
//
// @param contents - Inhalt der Erweiterung
// @return error - nil = gebunden
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) bind(contents []byte) error {
	ra := c.grant
	ra.mu.Lock()
	if !ra.usableLocked() {
		ra.mu.Unlock()
		return ErrRestrictedAgentClosed
	}
	hostKey := ra.hostKey
	ra.mu.Unlock()

	c.mu.Lock()
	if c.bindTried {
		c.mu.Unlock()
		return ra.reject(fmt.Errorf("%w: zweites Binden", ErrRestrictedAgentBadBind))
	}
	c.bindTried = true
	c.mu.Unlock()

	var req sessionBindRequest
	if err := ssh.Unmarshal(contents, &req); err != nil {
		return ra.reject(fmt.Errorf("%w: Aufbau", ErrRestrictedAgentBadBind))
	}
	if len(req.SessionID) == 0 || len(req.SessionID) > restrictedAgentMaxSessionID {
		return ra.reject(fmt.Errorf("%w: Session-ID-Länge", ErrRestrictedAgentBadBind))
	}
	if req.IsForwarding {
		return ra.reject(fmt.Errorf("%w: is_forwarding gesetzt", ErrRestrictedAgentBadBind))
	}
	if !bytes.Equal(req.HostKey, hostKey) {
		return ra.reject(fmt.Errorf("%w: fremder Host-Key", ErrRestrictedAgentBadBind))
	}
	key, err := ssh.ParsePublicKey(req.HostKey)
	if err != nil {
		return ra.reject(fmt.Errorf("%w: Host-Key unlesbar", ErrRestrictedAgentBadBind))
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(req.Signature, &sig); err != nil {
		return ra.reject(fmt.Errorf("%w: Signatur unlesbar", ErrRestrictedAgentBadBind))
	}
	if err := key.Verify(req.SessionID, &sig); err != nil {
		return ra.reject(fmt.Errorf("%w: Signatur ungültig", ErrRestrictedAgentBadBind))
	}

	c.mu.Lock()
	c.sessionID = append([]byte(nil), req.SessionID...)
	c.mu.Unlock()
	return nil
}

// Add ist nie erlaubt.
//
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) Add(sshagent.AddedKey) error { return ErrRestrictedAgentDenied }

// Remove ist nie erlaubt.
//
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) Remove(ssh.PublicKey) error { return ErrRestrictedAgentDenied }

// RemoveAll ist nie erlaubt.
//
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) RemoveAll() error { return ErrRestrictedAgentDenied }

// Lock ist nie erlaubt.
//
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) Lock([]byte) error { return ErrRestrictedAgentDenied }

// Unlock ist nie erlaubt.
//
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) Unlock([]byte) error { return ErrRestrictedAgentDenied }

// Signers ist nie erlaubt (würde den privaten Schlüssel herausgeben).
//
// @date 2026-12-04 12:15
func (c *restrictedAgentConn) Signers() ([]ssh.Signer, error) { return nil, ErrRestrictedAgentDenied }

// Serve bedient EINE Agent-Verbindung (z. B. einen auth-agent-Kanal) mit
// einer frischen Verbindungssicht, bis der Gegenüber schließt, eine Grenze
// überschritten wird oder die Freigabe endet.
//
// @param rw - Verbindung (Kanal, net.Pipe in Tests)
// @return error - Grund des Endes (io.EOF = normal)
// @date 2026-12-04 12:15
func (ra *RestrictedAgent) Serve(rw io.ReadWriter) error {
	return serveRestrictedAgent(ra.NewConnection(), rw, ra.Closed)
}

// serveRestrictedAgent spricht das Agent-Protokoll (PROTOCOL.agent) für die
// drei erlaubten Nachrichten; alles andere bekommt SSH_AGENT_FAILURE.
//
// @param a      - Agent der Verbindung
// @param rw     - Verbindung
// @param closed - meldet das Ende der Freigabe (beendet die Schleife)
// @return error - Grund des Endes
// @date 2026-12-04 12:15
func serveRestrictedAgent(a sshagent.ExtendedAgent, rw io.ReadWriter, closed func() bool) error {
	var length [4]byte
	for requests := 0; ; requests++ {
		if requests >= restrictedAgentMaxRequests {
			return errors.New("eingeschränkter Agent: zu viele Anfragen")
		}
		if _, err := io.ReadFull(rw, length[:]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(length[:])
		if n == 0 || n > restrictedAgentMaxMessage {
			return fmt.Errorf("eingeschränkter Agent: Nachrichtenlänge %d", n)
		}
		req := make([]byte, n)
		if _, err := io.ReadFull(rw, req); err != nil {
			return err
		}
		reply := restrictedAgentReply(a, req)
		binary.BigEndian.PutUint32(length[:], uint32(len(reply)))
		if _, err := rw.Write(append(length[:], reply...)); err != nil {
			return err
		}
		if closed != nil && closed() {
			return ErrRestrictedAgentClosed
		}
	}
}

// restrictedAgentReply erzeugt die Antwort auf eine Agent-Anfrage.
//
// @param a   - Agent der Verbindung
// @param req - Anfrage ohne Längenfeld (erstes Byte = Nachrichtentyp)
// @return []byte - Antwort ohne Längenfeld
// @date 2026-12-04 12:15
func restrictedAgentReply(a sshagent.ExtendedAgent, req []byte) []byte {
	failure := []byte{agentMsgFailure}
	switch req[0] {
	case agentMsgRequestIdentities:
		if len(req) != 1 {
			return failure
		}
		keys, err := a.List()
		if err != nil {
			return failure
		}
		out := ssh.Marshal(struct {
			Type    byte
			NumKeys uint32
		}{agentMsgIdentitiesAnswer, uint32(len(keys))})
		for _, k := range keys {
			out = append(out, ssh.Marshal(struct {
				Blob    []byte
				Comment string
			}{k.Blob, k.Comment})...)
		}
		return out

	case agentMsgSignRequest:
		var msg struct {
			KeyBlob []byte `sshtype:"13"`
			Data    []byte
			Flags   uint32
		}
		if err := ssh.Unmarshal(req, &msg); err != nil {
			return failure
		}
		key, err := ssh.ParsePublicKey(msg.KeyBlob)
		if err != nil {
			return failure
		}
		sig, err := a.SignWithFlags(key, msg.Data, sshagent.SignatureFlags(msg.Flags))
		if err != nil {
			return failure
		}
		return ssh.Marshal(struct {
			Type    byte
			SigBlob []byte
		}{agentMsgSignResponse, ssh.Marshal(sig)})

	case agentMsgExtension:
		var msg struct {
			ExtensionType string `sshtype:"27"`
			Contents      []byte `ssh:"rest"`
		}
		if err := ssh.Unmarshal(req, &msg); err != nil {
			return failure
		}
		_, err := a.Extension(msg.ExtensionType, msg.Contents)
		if err == nil {
			return []byte{agentMsgSuccess}
		}
		if errors.Is(err, sshagent.ErrExtensionUnsupported) {
			return failure
		}
		return []byte{agentMsgExtensionFailure}
	}
	// Hinzufügen, Entfernen, Sperren, alte v1-Nachrichten, Unbekanntes
	return failure
}

// agentChannelOpener ist der Teil von *ssh.Client, den die Weiterleitung
// braucht (austauschbar in Tests).
type agentChannelOpener interface {
	HandleChannelOpen(channelType string) <-chan ssh.NewChannel
}

// agentForwardRouter nimmt die auth-agent-Kanäle EINES Clients an und gibt
// sie an die gerade aktive Freigabe weiter. Er wird je Client nur einmal
// angemeldet (x/crypto erlaubt nur einen Handler je Kanaltyp) und bleibt bis
// zum Ende der Verbindung; ohne aktive Freigabe lehnt er jeden Kanal ab.
//
// @date 2026-12-04 12:15
type agentForwardRouter struct {
	// mu schützt active und forwarded
	mu sync.Mutex
	// active - aktuelle Freigabe (nil oder beendet = Kanäle ablehnen)
	active *RestrictedAgent
	// forwarded - sshd hat die Weiterleitung auf dieser Verbindung schon
	// einmal angenommen. OpenSSH-sshd nimmt "auth-agent-req@openssh.com" nur
	// EINMAL je Verbindung an (session.c, session_auth_agent_req:
	// "static int called"); der Socket gilt danach für alle Sitzungen dieser
	// Verbindung, bis sie endet. Eine zweite Anfrage würde abgelehnt.
	forwarded bool
}

// agentRouters ordnet jedem Client seinen Router zu.
var agentRouters = struct {
	mu sync.Mutex
	m  map[agentChannelOpener]*agentForwardRouter
}{m: make(map[agentChannelOpener]*agentForwardRouter)}

// routerFor liefert den Router eines Clients und meldet ihn beim ersten
// Aufruf als Kanal-Handler an.
//
// @param client - SSH-Verbindung zu Server 1
// @return *agentForwardRouter - Router
// @return error - Kanaltyp schon anderweitig belegt
// @date 2026-12-04 12:15
func routerFor(client agentChannelOpener) (*agentForwardRouter, error) {
	agentRouters.mu.Lock()
	defer agentRouters.mu.Unlock()
	if r, ok := agentRouters.m[client]; ok {
		return r, nil
	}
	channels := client.HandleChannelOpen(agentChannelType)
	if channels == nil {
		return nil, errors.New("eingeschränkter Agent: Kanal-Handler bereits vergeben")
	}
	r := &agentForwardRouter{}
	agentRouters.m[client] = r
	go func() {
		for nc := range channels {
			r.handle(nc)
		}
		// Verbindung beendet: Router vergessen, Freigabe beenden
		agentRouters.mu.Lock()
		if agentRouters.m[client] == r {
			delete(agentRouters.m, client)
		}
		agentRouters.mu.Unlock()
		r.mu.Lock()
		active := r.active
		r.active = nil
		r.mu.Unlock()
		if active != nil {
			active.Close()
		}
	}()
	return r, nil
}

// handle nimmt einen auth-agent-Kanal an, wenn eine Freigabe aktiv ist und
// ihre Kanalgrenzen es erlauben; sonst wird er abgelehnt.
//
// @param nc - neuer Kanal vom Server
// @date 2026-12-04 12:15
func (r *agentForwardRouter) handle(nc ssh.NewChannel) {
	r.mu.Lock()
	ra := r.active
	r.mu.Unlock()
	if ra == nil {
		_ = nc.Reject(ssh.Prohibited, "agent forwarding not active")
		return
	}
	ra.mu.Lock()
	if !ra.usableLocked() || ra.channelsTotal >= restrictedAgentMaxChannels ||
		len(ra.openChannels) >= restrictedAgentMaxOpenChannels {
		ra.mu.Unlock()
		_ = nc.Reject(ssh.Prohibited, "agent forwarding not active")
		return
	}
	ra.channelsTotal++
	ra.mu.Unlock()

	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)

	// Kanal eintragen, damit Close() ihn schließen kann; endete die Freigabe
	// in der Zwischenzeit, sofort schließen
	ra.mu.Lock()
	if !ra.usableLocked() {
		ra.mu.Unlock()
		_ = ch.Close()
		return
	}
	ra.openChannels[ch] = struct{}{}
	ra.mu.Unlock()

	go func() {
		_ = ra.Serve(ch)
		ra.mu.Lock()
		delete(ra.openChannels, ch)
		ra.mu.Unlock()
		_ = ch.Close()
	}()
}

// agentSessionRequester ist der Teil von *ssh.Session, den die Weiterleitung
// braucht (austauschbar in Tests).
type agentSessionRequester interface {
	SendRequest(name string, wantReply bool, payload []byte) (bool, error)
}

// ForwardRestrictedAgent reicht die Freigabe ra über die Sitzung session der
// Verbindung client (Server 1) weiter: Router anmelden, ra aktivieren, dann
// "auth-agent-req@openssh.com" auf dieser Sitzung senden. Vor dem Start des
// Befehls aufrufen. Lehnt sshd ab, wird ra beendet und
// ErrAgentForwardingDenied geliefert (-> Rückfall).
//
// Wichtig (OpenSSH-Verhalten, lokal mit 10.2 belegt): sshd legt den
// Agent-Socket je VERBINDUNG an, nicht je Sitzung, nimmt die Anfrage nur
// einmal an und setzt SSH_AUTH_SOCK danach in JEDER weiteren Sitzung dieser
// Verbindung. Wurde auf client schon weitergeleitet, wird daher nicht erneut
// gefragt, sondern nur ra aktiviert. Außerhalb einer aktiven Freigabe lehnt
// der Router jeden Agent-Kanal ab. Empfehlung: für jede Übertragung eine
// eigene Verbindung zu Server 1 (ConnectStandalone) öffnen und danach
// schließen; dann verschwindet auch der Socket auf Server 1.
//
// @param client  - Verbindung zu Server 1 (*ssh.Client)
// @param session - Exec-Sitzung des Übertragungsbefehls (*ssh.Session)
// @param ra      - Freigabe (nur einmal weiterreichbar)
// @return error - ErrAgentGrantBusy, ErrAgentForwardingDenied oder Netzfehler
// @date 2026-12-04 12:15
func ForwardRestrictedAgent(client agentChannelOpener, session agentSessionRequester, ra *RestrictedAgent) error {
	if client == nil || session == nil || ra == nil {
		return errors.New("eingeschränkter Agent: Parameter fehlt")
	}
	ra.mu.Lock()
	if !ra.usableLocked() {
		ra.mu.Unlock()
		return ErrRestrictedAgentClosed
	}
	if ra.attached {
		ra.mu.Unlock()
		return ErrAgentGrantBusy
	}
	ra.attached = true
	ra.mu.Unlock()

	r, err := routerFor(client)
	if err != nil {
		ra.Close()
		return err
	}
	r.mu.Lock()
	if r.active != nil && !r.active.Closed() {
		r.mu.Unlock()
		ra.Close()
		return ErrAgentGrantBusy
	}
	r.active = ra
	forwarded := r.forwarded
	r.mu.Unlock()
	if forwarded {
		// Socket besteht schon (siehe oben); nur die Freigabe ist neu
		return nil
	}

	ok, err := session.SendRequest("auth-agent-req@openssh.com", true, nil)
	if err == nil && !ok {
		err = ErrAgentForwardingDenied
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if r.active == ra {
			r.active = nil
		}
		// Close außerhalb von r.mu ist nicht nötig: Close nimmt nur ra.mu
		ra.Close()
		return err
	}
	r.forwarded = true
	return nil
}
