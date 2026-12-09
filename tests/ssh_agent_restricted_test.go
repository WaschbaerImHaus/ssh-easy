// Paket main - Tests: eingeschränkter SSH-Agent der Direktübertragung (Build 94, T1)
//
// Prüft src/ssh_agent_restricted.go (Testfälle TF1.1 bis TF1.5 des Plans
// research/plan-build94.md):
//   - TF1.1 Liste: genau ein Schlüssel; Add/Remove/RemoveAll/Lock/Unlock/
//     Signers immer ErrRestrictedAgentDenied, ohne die Freigabe zu beenden;
//     unbekannte Erweiterungen -> ErrExtensionUnsupported
//   - TF1.2 Signieren ohne session-bind -> NotBound, Freigabe danach tot
//   - TF1.3 session-bind: fremder Host-Key, gekippte Signatur, is_forwarding,
//     leere/zu lange Session-ID, Restbyte, zweites Binden -> abgelehnt
//   - TF1.4 Anmeldeanfrage (RFC 4252): Session-ID, Benutzer, Dienst, Methode,
//     Host-Key-Feld, Restbytes, Schlüssel, Algorithmus und RSA-Flags
//   - TF1.5 Signaturgrenze, Lebensdauer (Fake-Uhr und echter Timer), Close
//   - Wire-Protokoll über net.Pipe mit agent.NewClient und rohen Nachrichten,
//     Grenzen des eigenen Protokoll-Servers (64 KiB, 32 Anfragen)
//
// Die Tests sind absichtlich streng: Jede Ablehnung muss die Freigabe
// beenden (ein Missbrauchsversuch von Server 1 darf keinen zweiten Versuch
// bekommen), und im Log darf nie Schlüsselmaterial stehen.
//
// Geteilte Bausteine (Präfix b94) nutzen auch ssh_agent_restricted_forward_test.go,
// ssh_agent_restricted_target_test.go und ssh_agent_restricted_e2e_test.go.
//
// @author Kurt Ingwer
// @date   2026-12-04 12:30
package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	sshagent "golang.org/x/crypto/ssh/agent"
)

// ---------------------------------------------------------------------------
// Gemeinsame Bausteine (Präfix b94)
// ---------------------------------------------------------------------------

// b94Ed25519 erzeugt einen frischen Ed25519-Schlüssel (privater Teil und Signer).
func b94Ed25519(t testing.TB) (ssh.Signer, ed25519.PrivateKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s, priv
}

// b94Signer liefert nur den Signer eines frischen Ed25519-Schlüssels.
func b94Signer(t testing.TB) ssh.Signer {
	t.Helper()
	s, _ := b94Ed25519(t)
	return s
}

// b94ECDSA erzeugt einen frischen ECDSA-P256-Schlüssel.
func b94ECDSA(t testing.TB) ssh.Signer {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// b94RSACache hält zwei RSA-2048-Schlüssel für alle Tests (Erzeugen dauert
// einige hundert Millisekunden; die Signer sind unveränderlich).
var b94RSACache struct {
	once    sync.Once
	signers [2]ssh.Signer
	err     error
}

// b94RSA liefert einen von zwei zwischengespeicherten RSA-Signern (Index 0/1).
func b94RSA(t testing.TB, index int) ssh.Signer {
	t.Helper()
	b94RSACache.once.Do(func() {
		for i := range b94RSACache.signers {
			priv, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				b94RSACache.err = err
				return
			}
			s, err := ssh.NewSignerFromKey(priv)
			if err != nil {
				b94RSACache.err = err
				return
			}
			b94RSACache.signers[i] = s
		}
	})
	if b94RSACache.err != nil {
		t.Fatal(b94RSACache.err)
	}
	return b94RSACache.signers[index]
}

// b94PlainSigner versteckt SignWithAlgorithm: nur das Signer-Interface bleibt.
type b94PlainSigner struct{ ssh.Signer }

// b94Eventually wartet höchstens 3 s, bis cond wahr ist (Abfrage alle 5 ms).
func b94Eventually(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("Zeitüberschreitung: %s", what)
}

// b94Clock ist eine von mehreren Goroutinen lesbare Fake-Uhr.
type b94Clock struct {
	mu  sync.Mutex
	now time.Time
}

// newB94Clock startet die Fake-Uhr an einem festen Zeitpunkt.
func newB94Clock() *b94Clock { return &b94Clock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)} }

func (c *b94Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *b94Clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// b94UA beschreibt die Daten einer Anmeldeanfrage (RFC 4252, Abschnitt 7),
// wie ssh sie zum Signieren an den Agenten schickt.
type b94UA struct {
	SessionID  []byte
	Type       byte
	User       string
	Service    string
	Method     string
	SigFollows bool
	Algo       string
	PubKey     []byte
	// HostKey - Host-Key-Feld der hostbound-Methode; nil = Feld fehlt
	HostKey []byte
	// Extra - angehängte Restbytes
	Extra []byte
}

// bytes serialisiert die Anfrage (Session-ID als SSH-String vorangestellt).
func (u b94UA) bytes() []byte {
	b := ssh.Marshal(struct {
		SessionID  []byte
		Type       byte
		User       string
		Service    string
		Method     string
		SigFollows bool
		Algo       string
		PubKey     []byte
	}{u.SessionID, u.Type, u.User, u.Service, u.Method, u.SigFollows, u.Algo, u.PubKey})
	if u.HostKey != nil {
		b = append(b, ssh.Marshal(struct{ HostKey []byte }{u.HostKey})...)
	}
	return append(b, u.Extra...)
}

// b94Env ist eine fertige Umgebung: Server 2 mit Benutzer, Host-Key und dem
// einen Schlüssel, dazu ein fremder Schlüssel und eine Session-ID.
type b94Env struct {
	user   ssh.Signer
	host   ssh.Signer
	other  ssh.Signer
	sid    []byte
	target *AgentTarget
}

// b94NewEnv baut die Standardumgebung (alles Ed25519).
func b94NewEnv(t testing.TB) *b94Env {
	t.Helper()
	return b94NewEnvWith(t, b94Signer(t), b94Signer(t))
}

// b94NewEnvWith baut die Umgebung mit gegebenem Benutzer- und Host-Schlüssel.
func b94NewEnvWith(t testing.TB, user, host ssh.Signer) *b94Env {
	t.Helper()
	e := &b94Env{user: user, host: host, other: b94Signer(t), sid: make([]byte, 32)}
	if _, err := rand.Read(e.sid); err != nil {
		t.Fatal(err)
	}
	// Der Pfad ist absichtlich auffällig: er darf nie beim Server ankommen
	tg, err := newAgentTargetFromSigner("bob", "srv2.example", 2223, host.PublicKey(), "/home/geheim-nutzer/.ssh/id_transfer", user)
	if err != nil {
		t.Fatal(err)
	}
	e.target = tg
	return e
}

// grant legt eine Freigabe an und sorgt dafür, dass sie am Testende beendet wird.
func (e *b94Env) grant(t testing.TB, opts RestrictedAgentOptions) *RestrictedAgent {
	t.Helper()
	ra, err := NewRestrictedAgent(e.target, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ra.Close)
	return ra
}

// hostSign signiert data mit dem Host-Schlüssel so, wie ssh es für
// session-bind tut (bei RSA rsa-sha2-256).
func b94HostSign(t testing.TB, host ssh.Signer, data []byte) *ssh.Signature {
	t.Helper()
	var sig *ssh.Signature
	var err error
	if as, ok := host.(ssh.AlgorithmSigner); ok && host.PublicKey().Type() == ssh.KeyAlgoRSA {
		sig, err = as.SignWithAlgorithm(rand.Reader, data, ssh.KeyAlgoRSASHA256)
	} else {
		sig, err = host.Sign(rand.Reader, data)
	}
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// b94BindFields baut den Inhalt von session-bind@openssh.com aus Rohteilen.
func b94BindFields(hostKey, sid, sig []byte, forwarding bool) []byte {
	return ssh.Marshal(sessionBindRequest{HostKey: hostKey, SessionID: sid, Signature: sig, IsForwarding: forwarding})
}

// b94Bind baut ein gültiges session-bind für host und sid (forwarding wählbar).
func b94Bind(t testing.TB, host ssh.Signer, sid []byte, forwarding bool) []byte {
	t.Helper()
	sig := b94HostSign(t, host, sid)
	return b94BindFields(host.PublicKey().Marshal(), sid, ssh.Marshal(sig), forwarding)
}

// bind liefert ein gültiges session-bind von Server 2 für die Standard-Session-ID.
func (e *b94Env) bind(t testing.TB) []byte {
	t.Helper()
	return b94Bind(t, e.host, e.sid, false)
}

// bound legt eine Verbindungssicht an und bindet sie an Server 2.
func (e *b94Env) bound(t testing.TB, ra *RestrictedAgent) sshagent.ExtendedAgent {
	t.Helper()
	c := ra.NewConnection()
	if _, err := c.Extension("session-bind@openssh.com", e.bind(t)); err != nil {
		t.Fatalf("session-bind: %v", err)
	}
	return c
}

// ua baut eine gültige publickey-Anmeldeanfrage; mutate darf Felder ändern.
func (e *b94Env) ua(method string, mutate func(*b94UA)) []byte {
	u := b94UA{
		SessionID:  e.sid,
		Type:       50,
		User:       "bob",
		Service:    "ssh-connection",
		Method:     method,
		SigFollows: true,
		Algo:       e.user.PublicKey().Type(),
		PubKey:     e.user.PublicKey().Marshal(),
	}
	if method == "publickey-hostbound-v00@openssh.com" {
		u.HostKey = e.host.PublicKey().Marshal()
	}
	if mutate != nil {
		mutate(&u)
	}
	return u.bytes()
}

// validUA ist die gültige einfache publickey-Anfrage.
func (e *b94Env) validUA() []byte { return e.ua("publickey", nil) }

// b94WantClosed prüft, dass die Freigabe nach einer Ablehnung tot ist und
// keine Unterschrift geleistet wurde.
func b94WantClosed(t testing.TB, ra *RestrictedAgent) {
	t.Helper()
	if !ra.Closed() {
		t.Error("Freigabe muss nach der Ablehnung beendet sein")
	}
	if n := ra.Signatures(); n != 0 {
		t.Errorf("trotz Ablehnung %d Unterschrift(en)", n)
	}
}

// ---------------------------------------------------------------------------
// TF1.1 - Liste und gesperrte Operationen
// ---------------------------------------------------------------------------

// TestRestrictedAgentListsExactlyOneKey prüft TF1.1: Die Liste enthält genau
// den einen Schlüssel mit dem festen Kommentar (kein Dateipfad) und ist eine
// Kopie (Änderung am Ergebnis darf den Agenten nicht verändern).
func TestRestrictedAgentListsExactlyOneKey(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := ra.NewConnection()
	for i := 0; i < 2; i++ {
		keys, err := c.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) != 1 {
			t.Fatalf("Liste hat %d Schlüssel, erwartet genau 1", len(keys))
		}
		k := keys[0]
		if k.Format != "ssh-ed25519" || !bytes.Equal(k.Blob, e.user.PublicKey().Marshal()) {
			t.Errorf("falscher Schlüssel in der Liste: %s", k.Format)
		}
		if k.Comment != "ssh-easy-transfer" {
			t.Errorf("Kommentar = %q, erwartet ssh-easy-transfer (nie ein Dateipfad)", k.Comment)
		}
		// Ergebnis verändern: der nächste Durchlauf muss wieder stimmen
		for j := range k.Blob {
			k.Blob[j] ^= 0xff
		}
	}
	if ra.Closed() || ra.Signatures() != 0 {
		t.Error("Auflisten darf die Freigabe weder beenden noch Unterschriften zählen")
	}
}

// TestRestrictedAgentDeniesAllChangingOperations prüft TF1.1: Add, Remove,
// RemoveAll, Lock, Unlock und Signers sind immer verboten (Signers würde den
// privaten Schlüssel herausgeben), beenden die Freigabe aber NICHT: ein
// ssh-add auf Server 1 ist harmlos und soll die Übertragung nicht stören.
func TestRestrictedAgentDeniesAllChangingOperations(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := ra.NewConnection()
	_, foreignPriv := b94Ed25519(t)
	ops := map[string]func() error{
		"Add":       func() error { return c.Add(sshagent.AddedKey{PrivateKey: foreignPriv, Comment: "x"}) },
		"Remove":    func() error { return c.Remove(e.user.PublicKey()) },
		"RemoveAll": func() error { return c.RemoveAll() },
		"Lock":      func() error { return c.Lock([]byte("passphrase")) },
		"Unlock":    func() error { return c.Unlock([]byte("passphrase")) },
		"Signers": func() error {
			s, err := c.Signers()
			if s != nil {
				t.Errorf("Signers gab %d Signer heraus (privater Schlüssel!)", len(s))
			}
			return err
		},
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, ErrRestrictedAgentDenied) {
			t.Errorf("%s: erwartet ErrRestrictedAgentDenied, bekam %v", name, err)
		}
	}
	if ra.Closed() {
		t.Fatal("verbotene Operationen dürfen die Freigabe nicht beenden")
	}
	// Danach funktioniert der erlaubte Ablauf unverändert
	bc := e.bound(t, ra)
	data := e.validUA()
	sig, err := bc.Sign(e.user.PublicKey(), data)
	if err != nil {
		t.Fatalf("Signieren nach verbotenen Operationen: %v", err)
	}
	if err := e.user.PublicKey().Verify(data, sig); err != nil {
		t.Errorf("Unterschrift ungültig: %v", err)
	}
}

// TestRestrictedAgentUnknownExtensionUnsupported prüft TF1.1: Alle anderen
// Erweiterungen (auch fast gleiche Namen) liefern ErrExtensionUnsupported,
// beenden die Freigabe nicht und verbrauchen den einen Bindungsversuch nicht.
func TestRestrictedAgentUnknownExtensionUnsupported(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := ra.NewConnection()
	for _, name := range []string{"query", "", "Session-Bind@openssh.com", "session-bind@openssh.com ", "session-bind@openssh.com\x00", "restrict-destination-v00@openssh.com", "ssh-easy"} {
		if _, err := c.Extension(name, []byte("irgendwas")); !errors.Is(err, sshagent.ErrExtensionUnsupported) {
			t.Errorf("Erweiterung %q: erwartet ErrExtensionUnsupported, bekam %v", name, err)
		}
	}
	if ra.Closed() {
		t.Fatal("unbekannte Erweiterung darf die Freigabe nicht beenden")
	}
	if _, err := c.Extension("session-bind@openssh.com", e.bind(t)); err != nil {
		t.Errorf("Binden nach unbekannten Erweiterungen: %v", err)
	}
}

// ---------------------------------------------------------------------------
// TF1.2 - Signieren ohne Binden
// ---------------------------------------------------------------------------

// TestRestrictedAgentSignWithoutBindRejected prüft TF1.2: Ohne session-bind
// wird nie signiert (Nutzerentscheidung F1: OpenSSH < 8.9 -> Rückfall). Die
// Ablehnung beendet die Freigabe für ALLE Verbindungen.
func TestRestrictedAgentSignWithoutBindRejected(t *testing.T) {
	for name, sign := range map[string]func(c sshagent.ExtendedAgent, e *b94Env) error{
		"Sign": func(c sshagent.ExtendedAgent, e *b94Env) error {
			_, err := c.Sign(e.user.PublicKey(), e.validUA())
			return err
		},
		"SignWithFlags": func(c sshagent.ExtendedAgent, e *b94Env) error {
			_, err := c.SignWithFlags(e.user.PublicKey(), e.validUA(), 0)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := b94NewEnv(t)
			ra := e.grant(t, RestrictedAgentOptions{})
			good := e.bound(t, ra) // andere Verbindung derselben Freigabe ist gebunden
			c := ra.NewConnection()
			if err := sign(c, e); !errors.Is(err, ErrRestrictedAgentNotBound) {
				t.Fatalf("erwartet ErrRestrictedAgentNotBound, bekam %v", err)
			}
			b94WantClosed(t, ra)
			// Auch die gebundene Verbindung ist jetzt tot
			if _, err := good.Sign(e.user.PublicKey(), e.validUA()); !errors.Is(err, ErrRestrictedAgentClosed) {
				t.Errorf("gebundene Verbindung nach Missbrauch: erwartet Closed, bekam %v", err)
			}
			if _, err := c.List(); !errors.Is(err, ErrRestrictedAgentClosed) {
				t.Errorf("List nach Missbrauch: erwartet Closed, bekam %v", err)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// TF1.3 - session-bind
// ---------------------------------------------------------------------------

// TestRestrictedAgentBindRejections prüft TF1.3: Jedes ungültige session-bind
// wird mit ErrRestrictedAgentBadBind abgelehnt, beendet die Freigabe, und ein
// folgendes Signieren liefert Closed (nie eine Unterschrift).
func TestRestrictedAgentBindRejections(t *testing.T) {
	e := b94NewEnv(t)
	good := e.bind(t)
	goodSig := ssh.Marshal(b94HostSign(t, e.host, e.sid))
	flipped := ssh.Marshal(b94HostSign(t, e.host, e.sid))
	flipped[len(flipped)-1] ^= 1 // letztes Byte der Signatur kippen
	otherSID := append([]byte(nil), e.sid...)
	otherSID[0] ^= 1
	long := bytes.Repeat([]byte{7}, 129)
	cases := map[string][]byte{
		"fremder Host-Key (selbst signiert)":    b94Bind(t, e.other, e.sid, false),
		"Host-Key richtig, Signatur fremd":      b94BindFields(e.host.PublicKey().Marshal(), e.sid, ssh.Marshal(b94HostSign(t, e.other, e.sid)), false),
		"gekippte Signatur":                     b94BindFields(e.host.PublicKey().Marshal(), e.sid, flipped, false),
		"Signatur über andere Session-ID":       b94BindFields(e.host.PublicKey().Marshal(), otherSID, goodSig, false),
		"is_forwarding gesetzt":                 b94Bind(t, e.host, e.sid, true),
		"leere Session-ID":                      b94BindFields(e.host.PublicKey().Marshal(), []byte{}, ssh.Marshal(b94HostSign(t, e.host, []byte{})), false),
		"Session-ID 129 Byte":                   b94BindFields(e.host.PublicKey().Marshal(), long, ssh.Marshal(b94HostSign(t, e.host, long)), false),
		"Restbyte hinter dem Inhalt":            append(append([]byte(nil), good...), 0),
		"abgeschnitten (ohne is_forwarding)":    good[:len(good)-1],
		"abgeschnitten (mitten in Signatur)":    good[:len(good)-10],
		"leerer Inhalt":                         {},
		"Signatur-Feld ist Müll":                b94BindFields(e.host.PublicKey().Marshal(), e.sid, []byte("kein Signaturformat"), false),
		"Signatur-Feld leer":                    b94BindFields(e.host.PublicKey().Marshal(), e.sid, nil, false),
		"Host-Key-Feld ist Müll":                b94BindFields([]byte("Müll"), e.sid, goodSig, false),
		"Host-Key-Feld leer":                    b94BindFields(nil, e.sid, goodSig, false),
		"Host-Key = Benutzerschlüssel":          b94BindFields(e.user.PublicKey().Marshal(), e.sid, ssh.Marshal(b94HostSign(t, e.user, e.sid)), false),
		"Signaturformat nicht zum Host-Key":     b94BindFields(e.host.PublicKey().Marshal(), e.sid, ssh.Marshal(&ssh.Signature{Format: "ssh-rsa", Blob: bytes.Repeat([]byte{1}, 64)}), false),
		"is_forwarding mit gültiger Signatur 2": b94Bind(t, e.host, bytes.Repeat([]byte{9}, 128), true),
	}
	for name, contents := range cases {
		t.Run(name, func(t *testing.T) {
			ra := e.grant(t, RestrictedAgentOptions{})
			c := ra.NewConnection()
			if _, err := c.Extension("session-bind@openssh.com", contents); !errors.Is(err, ErrRestrictedAgentBadBind) {
				t.Fatalf("erwartet ErrRestrictedAgentBadBind, bekam %v", err)
			}
			if _, err := c.Sign(e.user.PublicKey(), e.validUA()); !errors.Is(err, ErrRestrictedAgentClosed) {
				t.Errorf("Signieren nach abgelehntem Binden: erwartet Closed, bekam %v", err)
			}
			b94WantClosed(t, ra)
		})
	}
}

// TestRestrictedAgentBindSessionIDBoundaries prüft die Grenzen der Session-ID:
// 1, 32 und genau 128 Byte (wie OpenSSH) sind erlaubt und signierbar.
func TestRestrictedAgentBindSessionIDBoundaries(t *testing.T) {
	for _, n := range []int{1, 32, 128} {
		t.Run(fmt.Sprintf("%d Byte", n), func(t *testing.T) {
			e := b94NewEnv(t)
			e.sid = bytes.Repeat([]byte{0xA5}, n)
			ra := e.grant(t, RestrictedAgentOptions{})
			c := e.bound(t, ra)
			data := e.validUA()
			sig, err := c.Sign(e.user.PublicKey(), data)
			if err != nil {
				t.Fatalf("Signieren mit Session-ID von %d Byte: %v", n, err)
			}
			if err := e.user.PublicKey().Verify(data, sig); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestRestrictedAgentSecondBindRejected prüft TF1.3: Pro Verbindung gibt es
// nur EINEN Bindungsversuch. Ein zweites Binden (auch mit gültigem Inhalt und
// anderer Session-ID) wird abgelehnt und beendet die Freigabe; so kann Server 1
// eine gebundene Verbindung nicht auf eine andere Sitzung umbinden.
func TestRestrictedAgentSecondBindRejected(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := e.bound(t, ra)
	again := b94Bind(t, e.host, bytes.Repeat([]byte{3}, 32), false)
	if _, err := c.Extension("session-bind@openssh.com", again); !errors.Is(err, ErrRestrictedAgentBadBind) {
		t.Fatalf("zweites Binden: erwartet ErrRestrictedAgentBadBind, bekam %v", err)
	}
	if _, err := c.Sign(e.user.PublicKey(), e.validUA()); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Signieren nach zweitem Binden: erwartet Closed, bekam %v", err)
	}
	b94WantClosed(t, ra)
}

// TestRestrictedAgentFailedBindConsumesAttempt prüft, dass auch ein
// fehlgeschlagener Versuch zählt: Ein anschließendes gültiges Binden auf
// derselben Verbindung kommt nicht mehr durch (die Freigabe ist ohnehin tot).
func TestRestrictedAgentFailedBindConsumesAttempt(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := ra.NewConnection()
	if _, err := c.Extension("session-bind@openssh.com", []byte("Müll")); !errors.Is(err, ErrRestrictedAgentBadBind) {
		t.Fatalf("erwartet BadBind, bekam %v", err)
	}
	if _, err := c.Extension("session-bind@openssh.com", e.bind(t)); err == nil {
		t.Fatal("gültiges Binden nach fehlgeschlagenem Versuch darf nicht gelingen")
	}
	if _, err := c.Sign(e.user.PublicKey(), e.validUA()); err == nil {
		t.Fatal("Signieren nach fehlgeschlagenem Binden darf nicht gelingen")
	}
	b94WantClosed(t, ra)
}

// TestRestrictedAgentBindOnClosedGrant prüft: Auf einer beendeten Freigabe
// meldet das Binden Closed (nicht BadBind) und ändert nichts.
func TestRestrictedAgentBindOnClosedGrant(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := ra.NewConnection()
	ra.Close()
	if _, err := c.Extension("session-bind@openssh.com", e.bind(t)); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("erwartet ErrRestrictedAgentClosed, bekam %v", err)
	}
}

// TestRestrictedAgentBindIsPerConnection prüft: Jede Verbindung hat ihren
// eigenen Bindungszustand. Eine gebundene Sicht A darf nur ihre Session-ID
// signieren; die Session-ID der Sicht B zählt dort nicht (BadRequest).
func TestRestrictedAgentBindIsPerConnection(t *testing.T) {
	e := b94NewEnv(t)
	sidB := bytes.Repeat([]byte{0x42}, 32)

	ra := e.grant(t, RestrictedAgentOptions{MaxSignatures: 5})
	a := e.bound(t, ra)
	b := ra.NewConnection()
	if _, err := b.Extension("session-bind@openssh.com", b94Bind(t, e.host, sidB, false)); err != nil {
		t.Fatal(err)
	}
	dataA, dataB := e.validUA(), e.ua("publickey", func(u *b94UA) { u.SessionID = sidB })
	if _, err := a.Sign(e.user.PublicKey(), dataA); err != nil {
		t.Errorf("A mit eigener Session-ID: %v", err)
	}
	if _, err := b.Sign(e.user.PublicKey(), dataB); err != nil {
		t.Errorf("B mit eigener Session-ID: %v", err)
	}
	if ra.Signatures() != 2 {
		t.Errorf("Unterschriften = %d, erwartet 2 (gemeinsamer Zähler)", ra.Signatures())
	}
	// Quer: A signiert die Anfrage von B -> abgelehnt, Freigabe tot
	if _, err := a.Sign(e.user.PublicKey(), dataB); !errors.Is(err, ErrRestrictedAgentBadRequest) {
		t.Errorf("fremde Session-ID: erwartet BadRequest, bekam %v", err)
	}
	if !ra.Closed() {
		t.Error("Freigabe muss nach dem Querversuch beendet sein")
	}
}

// ---------------------------------------------------------------------------
// TF1.4 - Anmeldeanfrage
// ---------------------------------------------------------------------------

// TestRestrictedAgentSignRejections prüft TF1.4: Alles, was keine passende
// Anmeldeanfrage für Server 2 ist, wird mit ErrRestrictedAgentBadRequest
// abgelehnt, ohne Unterschrift, und beendet die Freigabe.
func TestRestrictedAgentSignRejections(t *testing.T) {
	e := b94NewEnv(t)
	hb := "publickey-hostbound-v00@openssh.com"
	sid2 := append([]byte(nil), e.sid...)
	sid2[len(sid2)-1] ^= 1
	otherPub := e.other.PublicKey()
	cases := map[string][]byte{
		"andere Session-ID":                   e.ua("publickey", func(u *b94UA) { u.SessionID = sid2 }),
		"leere Session-ID":                    e.ua("publickey", func(u *b94UA) { u.SessionID = []byte{} }),
		"Session-ID = Präfix der echten":      e.ua("publickey", func(u *b94UA) { u.SessionID = e.sid[:16] }),
		"anderer Benutzer root":               e.ua("publickey", func(u *b94UA) { u.User = "root" }),
		"Benutzer nur anders geschrieben":     e.ua("publickey", func(u *b94UA) { u.User = "Bob" }),
		"Benutzer mit Leerzeichen":            e.ua("publickey", func(u *b94UA) { u.User = "bob " }),
		"Benutzer mit Nullbyte":               e.ua("publickey", func(u *b94UA) { u.User = "bob\x00" }),
		"leerer Benutzer":                     e.ua("publickey", func(u *b94UA) { u.User = "" }),
		"Dienst ssh-userauth":                 e.ua("publickey", func(u *b94UA) { u.Service = "ssh-userauth" }),
		"Dienst groß geschrieben":             e.ua("publickey", func(u *b94UA) { u.Service = "SSH-CONNECTION" }),
		"Nachrichtentyp 51":                   e.ua("publickey", func(u *b94UA) { u.Type = 51 }),
		"Nachrichtentyp 0":                    e.ua("publickey", func(u *b94UA) { u.Type = 0 }),
		"Methode hostbased":                   e.ua("hostbased", nil),
		"Methode password":                    e.ua("password", nil),
		"Methode none":                        e.ua("none", nil),
		"Methode keyboard-interactive":        e.ua("keyboard-interactive", nil),
		"leere Methode":                       e.ua("", nil),
		"Methode groß geschrieben":            e.ua("PublicKey", nil),
		"ohne Signatur-Kennzeichen":           e.ua("publickey", func(u *b94UA) { u.SigFollows = false }),
		"Restbyte bei publickey":              e.ua("publickey", func(u *b94UA) { u.Extra = []byte{0} }),
		"Host-Key-Feld bei publickey":         e.ua("publickey", func(u *b94UA) { u.HostKey = e.host.PublicKey().Marshal() }),
		"hostbound mit fremdem Host-Key":      e.ua(hb, func(u *b94UA) { u.HostKey = otherPub.Marshal() }),
		"hostbound ohne Host-Key-Feld":        e.ua(hb, func(u *b94UA) { u.HostKey = nil }),
		"hostbound mit leerem Host-Key-Feld":  e.ua(hb, func(u *b94UA) { u.HostKey = []byte{} }),
		"hostbound mit Restbyte":              e.ua(hb, func(u *b94UA) { u.Extra = []byte{1} }),
		"hostbound mit zweitem Feld":          e.ua(hb, func(u *b94UA) { u.Extra = ssh.Marshal(struct{ X []byte }{[]byte("x")}) }),
		"hostbound, Host-Key abgeschnitten":   e.ua(hb, func(u *b94UA) { u.HostKey = e.host.PublicKey().Marshal()[:20] }),
		"hostbound, Host-Key = Benutzerkey":   e.ua(hb, func(u *b94UA) { u.HostKey = e.user.PublicKey().Marshal() }),
		"roher Inhalt (nur die Session-ID)":   e.sid,
		"roher Inhalt (beliebige Daten)":      []byte("beliebige Daten, die Server 1 signiert haben will"),
		"leere Daten":                         {},
		"Daten nil":                           nil,
		"anderer öffentlicher Schlüssel":      e.ua("publickey", func(u *b94UA) { u.PubKey = otherPub.Marshal() }),
		"Schlüsselfeld leer":                  e.ua("publickey", func(u *b94UA) { u.PubKey = []byte{} }),
		"Algorithmus passt nicht (ssh-rsa)":   e.ua("publickey", func(u *b94UA) { u.Algo = "ssh-rsa" }),
		"Algorithmus rsa-sha2-256 bei ed2551": e.ua("publickey", func(u *b94UA) { u.Algo = "rsa-sha2-256" }),
		"Algorithmus leer":                    e.ua("publickey", func(u *b94UA) { u.Algo = "" }),
		"1 MiB Daten":                         bytes.Repeat([]byte{0x50}, 1<<20),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			ra := e.grant(t, RestrictedAgentOptions{})
			c := e.bound(t, ra)
			sig, err := c.Sign(e.user.PublicKey(), data)
			if !errors.Is(err, ErrRestrictedAgentBadRequest) {
				t.Fatalf("erwartet ErrRestrictedAgentBadRequest, bekam %v", err)
			}
			if sig != nil {
				t.Error("trotz Fehler wurde eine Unterschrift geliefert")
			}
			b94WantClosed(t, ra)
		})
	}
}

// TestRestrictedAgentRejectsEveryTruncatedRequest prüft den Randfall
// "abgebrochene Anfrage": Jedes echte Präfix einer gültigen Anmeldeanfrage
// (alle Längen, einfache und hostbound-Form) wird abgelehnt - nie ein Absturz,
// nie eine Unterschrift.
func TestRestrictedAgentRejectsEveryTruncatedRequest(t *testing.T) {
	e := b94NewEnv(t)
	for _, method := range []string{"publickey", "publickey-hostbound-v00@openssh.com"} {
		full := e.ua(method, nil)
		for n := 0; n < len(full); n++ {
			ra := e.grant(t, RestrictedAgentOptions{})
			c := e.bound(t, ra)
			if _, err := c.Sign(e.user.PublicKey(), full[:n]); !errors.Is(err, ErrRestrictedAgentBadRequest) {
				t.Fatalf("%s, Länge %d von %d: erwartet BadRequest, bekam %v", method, n, len(full), err)
			}
			if ra.Signatures() != 0 {
				t.Fatalf("%s, Länge %d: Unterschrift trotz Abbruch", method, n)
			}
			ra.Close()
		}
		// Gegenprobe: die ganze Anfrage geht durch (sonst prüft die Schleife nichts)
		ra := e.grant(t, RestrictedAgentOptions{})
		if _, err := e.bound(t, ra).Sign(e.user.PublicKey(), full); err != nil {
			t.Errorf("%s: vollständige Anfrage abgelehnt: %v", method, err)
		}
	}
}

// TestRestrictedAgentRejectsNilAndForeignKey prüft: Ein anderer oder fehlender
// öffentlicher Schlüssel im Signaturwunsch wird abgelehnt, auch wenn die
// Daten selbst zu diesem anderen Schlüssel passen.
func TestRestrictedAgentRejectsNilAndForeignKey(t *testing.T) {
	e := b94NewEnv(t)
	otherPub := e.other.PublicKey()
	foreignData := e.ua("publickey", func(u *b94UA) { u.PubKey = otherPub.Marshal() })
	for name, call := range map[string]func(c sshagent.ExtendedAgent) error{
		"nil-Schlüssel": func(c sshagent.ExtendedAgent) error {
			_, err := c.Sign(nil, e.validUA())
			return err
		},
		"fremder Schlüssel, fremde Daten": func(c sshagent.ExtendedAgent) error {
			_, err := c.Sign(otherPub, foreignData)
			return err
		},
		"fremder Schlüssel, passende Daten": func(c sshagent.ExtendedAgent) error {
			_, err := c.Sign(otherPub, e.validUA())
			return err
		},
		"eigener Schlüssel, fremde Daten": func(c sshagent.ExtendedAgent) error {
			_, err := c.Sign(e.user.PublicKey(), foreignData)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ra := e.grant(t, RestrictedAgentOptions{})
			c := e.bound(t, ra)
			if err := call(c); !errors.Is(err, ErrRestrictedAgentBadRequest) {
				t.Fatalf("erwartet BadRequest, bekam %v", err)
			}
			b94WantClosed(t, ra)
		})
	}
}

// TestRestrictedAgentSignsBothMethods prüft TF1.4 positiv: publickey und
// publickey-hostbound-v00@openssh.com werden signiert, die Unterschrift ist
// mit dem öffentlichen Schlüssel prüfbar (Ed25519, ECDSA).
func TestRestrictedAgentSignsBothMethods(t *testing.T) {
	for name, user := range map[string]ssh.Signer{"ed25519": b94Signer(t), "ecdsa": b94ECDSA(t)} {
		for _, method := range []string{"publickey", "publickey-hostbound-v00@openssh.com"} {
			t.Run(name+"/"+method, func(t *testing.T) {
				e := b94NewEnvWith(t, user, b94Signer(t))
				ra := e.grant(t, RestrictedAgentOptions{})
				c := e.bound(t, ra)
				data := e.ua(method, nil)
				sig, err := c.Sign(user.PublicKey(), data)
				if err != nil {
					t.Fatal(err)
				}
				if err := user.PublicKey().Verify(data, sig); err != nil {
					t.Errorf("Unterschrift nicht prüfbar: %v", err)
				}
				// Ein anderer Datensatz passt nicht zu dieser Unterschrift
				if err := user.PublicKey().Verify(append(append([]byte(nil), data...), 0), sig); err == nil {
					t.Error("Unterschrift gilt auch für veränderte Daten")
				}
				if ra.Signatures() != 1 || ra.Closed() {
					t.Errorf("Zähler = %d, geschlossen = %v", ra.Signatures(), ra.Closed())
				}
			})
		}
	}
}

// TestRestrictedAgentRSAAlgorithms prüft TF1.4 für RSA: nur rsa-sha2-256 und
// rsa-sha2-512 (Flags 2 und 4) mit dazu passendem Algorithmus-Feld; SHA-1
// (keine Flags), Flag-Mischungen, unbekannte Flags und ein Algorithmus-Feld,
// das nicht zu den Flags passt, werden abgelehnt. Host-Key ist hier RSA.
func TestRestrictedAgentRSAAlgorithms(t *testing.T) {
	user, host := b94RSA(t, 0), b94RSA(t, 1)
	for _, tc := range []struct {
		name  string
		flags sshagent.SignatureFlags
		algo  string
		want  string // erwartetes Signaturformat, "" = abgelehnt
	}{
		{"SHA-256", sshagent.SignatureFlagRsaSha256, "rsa-sha2-256", "rsa-sha2-256"},
		{"SHA-512", sshagent.SignatureFlagRsaSha512, "rsa-sha2-512", "rsa-sha2-512"},
		{"ohne Flags (SHA-1)", 0, "ssh-rsa", ""},
		{"ohne Flags, Feld rsa-sha2-256", 0, "rsa-sha2-256", ""},
		{"beide Flags", sshagent.SignatureFlagRsaSha256 | sshagent.SignatureFlagRsaSha512, "rsa-sha2-512", ""},
		{"altes Flag 1", 1, "ssh-rsa", ""},
		{"Flag 8", 8, "rsa-sha2-256", ""},
		{"Flag 0x80000000", 0x80000000, "rsa-sha2-256", ""},
		{"SHA-256 mit Feld rsa-sha2-512", sshagent.SignatureFlagRsaSha256, "rsa-sha2-512", ""},
		{"SHA-512 mit Feld rsa-sha2-256", sshagent.SignatureFlagRsaSha512, "rsa-sha2-256", ""},
		{"SHA-256 mit Feld ssh-rsa", sshagent.SignatureFlagRsaSha256, "ssh-rsa", ""},
		{"SHA-512 mit Feld ssh-rsa", sshagent.SignatureFlagRsaSha512, "ssh-rsa", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := b94NewEnvWith(t, user, host)
			ra := e.grant(t, RestrictedAgentOptions{})
			c := e.bound(t, ra)
			data := e.ua("publickey", func(u *b94UA) { u.Algo = tc.algo })
			sig, err := c.SignWithFlags(user.PublicKey(), data, tc.flags)
			if tc.want == "" {
				if !errors.Is(err, ErrRestrictedAgentBadRequest) {
					t.Fatalf("erwartet BadRequest, bekam %v", err)
				}
				b94WantClosed(t, ra)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if sig.Format != tc.want {
				t.Errorf("Signaturformat = %q, erwartet %q", sig.Format, tc.want)
			}
			if err := user.PublicKey().Verify(data, sig); err != nil {
				t.Errorf("Unterschrift nicht prüfbar: %v", err)
			}
		})
	}
	// hostbound mit RSA-Host-Key und RSA-Schlüssel
	e := b94NewEnvWith(t, user, host)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := e.bound(t, ra)
	data := e.ua("publickey-hostbound-v00@openssh.com", func(u *b94UA) { u.Algo = "rsa-sha2-512" })
	sig, err := c.SignWithFlags(user.PublicKey(), data, sshagent.SignatureFlagRsaSha512)
	if err != nil {
		t.Fatalf("hostbound mit RSA: %v", err)
	}
	if err := user.PublicKey().Verify(data, sig); err != nil {
		t.Error(err)
	}
}

// TestRestrictedAgentFlagsOnlyForRSA prüft: Bei Ed25519 und ECDSA sind Flags
// unzulässig (ein Server könnte sonst einen Algorithmus-Wechsel erzwingen).
func TestRestrictedAgentFlagsOnlyForRSA(t *testing.T) {
	for name, user := range map[string]ssh.Signer{"ed25519": b94Signer(t), "ecdsa": b94ECDSA(t)} {
		for _, flags := range []sshagent.SignatureFlags{1, 2, 4, 6, 8, 0x80000000} {
			t.Run(fmt.Sprintf("%s/flags=%d", name, flags), func(t *testing.T) {
				e := b94NewEnvWith(t, user, b94Signer(t))
				ra := e.grant(t, RestrictedAgentOptions{})
				c := e.bound(t, ra)
				if _, err := c.SignWithFlags(user.PublicKey(), e.validUA(), flags); !errors.Is(err, ErrRestrictedAgentBadRequest) {
					t.Fatalf("erwartet BadRequest, bekam %v", err)
				}
				b94WantClosed(t, ra)
			})
		}
	}
}

// TestRestrictedAgentRSAWithoutAlgorithmSigner prüft den Randfall: Kann der
// Signer keinen Algorithmus wählen (kein ssh.AlgorithmSigner), wird nicht
// still SHA-1 genommen, sondern abgelehnt und die Freigabe beendet.
func TestRestrictedAgentRSAWithoutAlgorithmSigner(t *testing.T) {
	plain := b94PlainSigner{b94RSA(t, 0)}
	e := b94NewEnvWith(t, plain, b94RSA(t, 1))
	ra := e.grant(t, RestrictedAgentOptions{})
	c := e.bound(t, ra)
	data := e.ua("publickey", func(u *b94UA) { u.Algo = "rsa-sha2-256" })
	if _, err := c.SignWithFlags(plain.PublicKey(), data, sshagent.SignatureFlagRsaSha256); !errors.Is(err, ErrRestrictedAgentBadRequest) {
		t.Fatalf("erwartet BadRequest, bekam %v", err)
	}
	if !ra.Closed() {
		t.Error("Freigabe muss beendet sein")
	}
}

// ---------------------------------------------------------------------------
// TF1.5 - Signaturgrenze, Lebensdauer, Close
// ---------------------------------------------------------------------------

// TestRestrictedAgentThirdSignatureRejected prüft TF1.5: Standard sind genau
// zwei Unterschriften; die dritte wird mit ErrRestrictedAgentLimit abgelehnt
// und beendet die Freigabe.
func TestRestrictedAgentThirdSignatureRejected(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := e.bound(t, ra)
	for i := 1; i <= 2; i++ {
		if _, err := c.Sign(e.user.PublicKey(), e.validUA()); err != nil {
			t.Fatalf("Unterschrift %d: %v", i, err)
		}
	}
	if _, err := c.Sign(e.user.PublicKey(), e.validUA()); !errors.Is(err, ErrRestrictedAgentLimit) {
		t.Fatalf("dritte Unterschrift: erwartet ErrRestrictedAgentLimit, bekam %v", err)
	}
	if ra.Signatures() != 2 {
		t.Errorf("Unterschriften = %d, erwartet 2", ra.Signatures())
	}
	if !ra.Closed() {
		t.Error("Freigabe muss nach Erreichen der Grenze beendet sein")
	}
	if _, err := c.Sign(e.user.PublicKey(), e.validUA()); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("vierte Unterschrift: erwartet Closed, bekam %v", err)
	}
}

// TestRestrictedAgentSignatureLimitOptions prüft MaxSignatures: 1 und 3 werden
// eingehalten; 0 und negative Werte fallen auf den Standard 2 zurück.
func TestRestrictedAgentSignatureLimitOptions(t *testing.T) {
	for _, tc := range []struct{ max, want int }{{1, 1}, {3, 3}, {0, 2}, {-5, 2}} {
		t.Run(fmt.Sprintf("max=%d", tc.max), func(t *testing.T) {
			e := b94NewEnv(t)
			ra := e.grant(t, RestrictedAgentOptions{MaxSignatures: tc.max})
			c := e.bound(t, ra)
			ok := 0
			for i := 0; i < 6; i++ {
				if _, err := c.Sign(e.user.PublicKey(), e.validUA()); err == nil {
					ok++
				}
			}
			if ok != tc.want || ra.Signatures() != tc.want {
				t.Errorf("erfolgreiche Unterschriften = %d (Zähler %d), erwartet %d", ok, ra.Signatures(), tc.want)
			}
		})
	}
}

// TestRestrictedAgentLimitIsSharedAcrossConnections prüft: Der Zähler gehört
// der Freigabe, nicht der Verbindung. Server 1 kann die Grenze nicht umgehen,
// indem er mehrere Agent-Kanäle öffnet.
func TestRestrictedAgentLimitIsSharedAcrossConnections(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	conns := []sshagent.ExtendedAgent{e.bound(t, ra), e.bound(t, ra), e.bound(t, ra)}
	ok := 0
	for _, c := range conns {
		if _, err := c.Sign(e.user.PublicKey(), e.validUA()); err == nil {
			ok++
		}
	}
	if ok != 2 || ra.Signatures() != 2 {
		t.Errorf("erfolgreich = %d, Zähler = %d, erwartet 2", ok, ra.Signatures())
	}
}

// TestRestrictedAgentConcurrentSignsRespectLimit prüft (mit -race): Viele
// gleichzeitige Signaturwünsche überschreiten die Grenze nie. Genau zwei
// gelingen, alle anderen scheitern.
func TestRestrictedAgentConcurrentSignsRespectLimit(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := e.bound(t, ra)
	data := e.validUA()
	const workers = 24
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := c.Sign(e.user.PublicKey(), data); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if ok != 2 || ra.Signatures() != 2 {
		t.Errorf("gleichzeitig erfolgreich = %d, Zähler = %d, erwartet 2", ok, ra.Signatures())
	}
}

// TestRestrictedAgentConcurrentMixedCalls ist ein Rennen-Test (-race): Liste,
// Binden, Signieren, Close und Zustandsabfragen laufen durcheinander. Es darf
// keinen Absturz, keinen Datenwettlauf und nach Close keine Unterschrift geben.
func TestRestrictedAgentConcurrentMixedCalls(t *testing.T) {
	e := b94NewEnv(t)
	bindData, validData := e.bind(t), e.validUA()
	for round := 0; round < 20; round++ {
		ra := e.grant(t, RestrictedAgentOptions{MaxSignatures: 3})
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c := ra.NewConnection()
				_, _ = c.Extension("session-bind@openssh.com", bindData)
				_, _ = c.List()
				_, _ = c.Sign(e.user.PublicKey(), validData)
				_ = ra.Closed()
				_ = ra.Signatures()
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ra.Close()
		}()
		wg.Wait()
		if !ra.Closed() {
			t.Fatal("Freigabe nach Close nicht beendet")
		}
		before := ra.Signatures()
		c := ra.NewConnection()
		if _, err := c.Sign(e.user.PublicKey(), validData); err == nil {
			t.Fatal("nach Close darf nicht mehr signiert werden")
		}
		if ra.Signatures() != before {
			t.Fatal("Zähler stieg nach Close")
		}
	}
}

// TestRestrictedAgentDefaultLifetimeIsTwoMinutes prüft TF1.5 mit Fake-Uhr: Das
// Standardfenster beträgt 2 Minuten. Genau am Ende ist die Freigabe schon tot
// (Before, nicht <=); Liste, Binden und Signieren melden danach Closed.
func TestRestrictedAgentDefaultLifetimeIsTwoMinutes(t *testing.T) {
	e := b94NewEnv(t)
	clock := newB94Clock()
	ra := e.grant(t, RestrictedAgentOptions{Now: clock.Now})
	c := e.bound(t, ra)
	clock.Advance(2*time.Minute - time.Second)
	if ra.Closed() {
		t.Fatal("nach 1:59 muss die Freigabe noch gelten")
	}
	if _, err := c.List(); err != nil {
		t.Errorf("List kurz vor Ablauf: %v", err)
	}
	clock.Advance(time.Second) // genau 2:00
	if !ra.Closed() {
		t.Fatal("genau am Ende der Lebensdauer muss die Freigabe tot sein")
	}
	if _, err := c.List(); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("List nach Ablauf: erwartet Closed, bekam %v", err)
	}
	if _, err := c.Sign(e.user.PublicKey(), e.validUA()); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Sign nach Ablauf: erwartet Closed, bekam %v", err)
	}
	if _, err := ra.NewConnection().Extension("session-bind@openssh.com", e.bind(t)); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Binden nach Ablauf: erwartet Closed, bekam %v", err)
	}
	if ra.Signatures() != 0 {
		t.Error("nach Ablauf wurde unterschrieben")
	}
}

// TestRestrictedAgentCustomAndInvalidLifetime prüft: Eine eigene Lebensdauer
// gilt; 0 und negative Werte fallen auf 2 Minuten zurück (nie "sofort tot"
// und nie "unbegrenzt").
func TestRestrictedAgentCustomAndInvalidLifetime(t *testing.T) {
	e := b94NewEnv(t)
	for _, tc := range []struct {
		name     string
		lifetime time.Duration
		alive    time.Duration // so weit vorspulen: noch offen
		dead     time.Duration // so weit vorspulen: tot
	}{
		{"30 s", 30 * time.Second, 29 * time.Second, 2 * time.Second},
		{"0 = Standard", 0, 119 * time.Second, 2 * time.Second},
		{"negativ = Standard", -time.Hour, 119 * time.Second, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := newB94Clock()
			ra := e.grant(t, RestrictedAgentOptions{Now: clock.Now, Lifetime: tc.lifetime})
			clock.Advance(tc.alive)
			if ra.Closed() {
				t.Fatal("zu früh beendet")
			}
			clock.Advance(tc.dead)
			if !ra.Closed() {
				t.Fatal("nicht rechtzeitig beendet")
			}
		})
	}
}

// TestRestrictedAgentExpiryTimerCloses prüft mit echter Uhr: Nach Ablauf
// beendet der Timer die Freigabe von selbst (nicht erst beim nächsten Aufruf).
// Es wird nichts vorher gebunden, damit ein langsamer Rechner den Test nicht
// stört; danach gibt es für keine Verbindung eine Unterschrift.
func TestRestrictedAgentExpiryTimerCloses(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{Lifetime: 40 * time.Millisecond})
	b94Eventually(t, "Freigabe nach Ablauf beendet", ra.Closed)
	c := ra.NewConnection()
	if _, err := c.Sign(e.user.PublicKey(), e.validUA()); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Sign nach Ablauf: erwartet Closed, bekam %v", err)
	}
	if _, err := c.List(); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("List nach Ablauf: erwartet Closed, bekam %v", err)
	}
}

// TestRestrictedAgentCloseIsFinal prüft: Close ist endgültig und mehrfach (auch
// gleichzeitig) aufrufbar; danach gibt es weder Liste noch Bindung noch
// Unterschrift, auch nicht für eine zuvor gebundene Verbindung.
func TestRestrictedAgentCloseIsFinal(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	c := e.bound(t, ra)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); ra.Close() }()
	}
	wg.Wait()
	ra.Close()
	if !ra.Closed() {
		t.Fatal("Closed() nach Close() false")
	}
	if _, err := c.List(); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("List: erwartet Closed, bekam %v", err)
	}
	if _, err := c.Sign(e.user.PublicKey(), e.validUA()); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Sign: erwartet Closed, bekam %v", err)
	}
	if _, err := ra.NewConnection().Extension("session-bind@openssh.com", e.bind(t)); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Binden: erwartet Closed, bekam %v", err)
	}
	if ra.Signatures() != 0 {
		t.Error("nach Close wurde unterschrieben")
	}
}

// TestNewRestrictedAgentValidation prüft die Eingaben: unvollständige Ziele
// und ein Schlüssel, der nicht zum Ziel passt, ergeben einen Fehler statt
// einer Freigabe (nie ein halbfertiger Agent).
func TestNewRestrictedAgentValidation(t *testing.T) {
	e := b94NewEnv(t)
	full := *e.target
	mutate := func(f func(*AgentTarget)) *AgentTarget {
		cp := full
		f(&cp)
		return &cp
	}
	for name, target := range map[string]*AgentTarget{
		"nil":                     nil,
		"leeres Ziel":             {},
		"ohne privaten Schlüssel": mutate(func(a *AgentTarget) { a.signer = nil }),
		"ohne Host-Key":           mutate(func(a *AgentTarget) { a.HostKey = nil }),
		"ohne Benutzer":           mutate(func(a *AgentTarget) { a.User = "" }),
		"Schlüssel passt nicht":   mutate(func(a *AgentTarget) { a.PublicKey = e.other.PublicKey() }),
	} {
		t.Run(name, func(t *testing.T) {
			ra, err := NewRestrictedAgent(target, RestrictedAgentOptions{})
			if err == nil {
				ra.Close()
				t.Fatal("Fehler erwartet")
			}
			if ra != nil {
				t.Error("trotz Fehler eine Freigabe geliefert")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Protokollierung
// ---------------------------------------------------------------------------

// TestRestrictedAgentRejectLogsReasonWithoutKeyMaterial prüft: Jede Ablehnung
// steht (mit Grund) im Log, aber Schlüsselmaterial nie: weder der private
// Schlüssel noch öffentlicher Schlüssel, Host-Key, Session-ID oder
// Signaturen, weder als Base64 noch als Hex.
func TestRestrictedAgentRejectLogsReasonWithoutKeyMaterial(t *testing.T) {
	userSigner, userPriv := b94Ed25519(t)
	hostSigner, hostPriv := b94Ed25519(t)
	e := b94NewEnvWith(t, userSigner, hostSigner)
	logPath := filepath.Join(t.TempDir(), "agent.log")
	logger := &Logger{filePath: logPath, enabled: true}

	// Ablehnungen verschiedener Art
	for _, run := range []func(){
		func() { // ohne Binden
			ra := e.grant(t, RestrictedAgentOptions{Logger: logger})
			_, _ = ra.NewConnection().Sign(e.user.PublicKey(), e.validUA())
		},
		func() { // fremder Host-Key
			ra := e.grant(t, RestrictedAgentOptions{Logger: logger})
			_, _ = ra.NewConnection().Extension("session-bind@openssh.com", b94Bind(t, e.other, e.sid, false))
		},
		func() { // falscher Benutzer
			ra := e.grant(t, RestrictedAgentOptions{Logger: logger})
			_, _ = e.bound(t, ra).Sign(e.user.PublicKey(), e.ua("publickey", func(u *b94UA) { u.User = "root" }))
		},
		func() { // Grenze
			ra := e.grant(t, RestrictedAgentOptions{Logger: logger, MaxSignatures: 1})
			c := e.bound(t, ra)
			_, _ = c.Sign(e.user.PublicKey(), e.validUA())
			_, _ = c.Sign(e.user.PublicKey(), e.validUA())
		},
	} {
		run()
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("Log nicht geschrieben: %v", err)
	}
	log := string(raw)
	if n := strings.Count(log, "Agent-Freigabe beendet"); n != 4 {
		t.Errorf("Log enthält %d Ablehnungen, erwartet 4:\n%s", n, log)
	}
	secrets := map[string][]byte{
		"privater Schlüssel (Seed)":   userPriv.Seed(),
		"privater Schlüssel (voll)":   userPriv,
		"Host-Schlüssel (Seed)":       hostPriv.Seed(),
		"öffentlicher Schlüssel":      e.user.PublicKey().Marshal(),
		"Host-Key":                    e.host.PublicKey().Marshal(),
		"Session-ID":                  e.sid,
		"Host-Key-Rohbytes ohne Typ":  []byte(e.host.PublicKey().(ssh.CryptoPublicKey).CryptoPublicKey().(ed25519.PublicKey)),
		"Schlüssel-Rohbytes ohne Typ": []byte(e.user.PublicKey().(ssh.CryptoPublicKey).CryptoPublicKey().(ed25519.PublicKey)),
	}
	for name, secret := range secrets {
		for enc, text := range map[string]string{
			"base64": base64.StdEncoding.EncodeToString(secret),
			"hex":    hex.EncodeToString(secret),
		} {
			if strings.Contains(log, text) {
				t.Errorf("%s steht (%s) im Log", name, enc)
			}
		}
	}
	for _, leak := range []string{"geheim-nutzer", "id_transfer"} {
		if strings.Contains(log, leak) {
			t.Errorf("Dateipfad-Teil %q steht im Log", leak)
		}
	}
}

// ---------------------------------------------------------------------------
// Wire-Protokoll
// ---------------------------------------------------------------------------

// b94Serve bedient eine Verbindung der Freigabe über net.Pipe. Rückgabe: das
// Client-Ende und ein Kanal mit dem Ende-Grund von Serve.
func b94Serve(t testing.TB, ra *RestrictedAgent) (net.Conn, <-chan error) {
	t.Helper()
	server, client := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- ra.Serve(server)
		_ = server.Close() // wie der Router: Kanal nach Serve schließen
	}()
	t.Cleanup(func() { _ = client.Close() })
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))
	return client, done
}

// b94Roundtrip sendet eine rohe Agent-Nachricht und liefert die Antwort ohne Längenfeld.
func b94Roundtrip(t testing.TB, c net.Conn, payload []byte) []byte {
	t.Helper()
	msg := binary.BigEndian.AppendUint32(nil, uint32(len(payload)))
	msg = append(msg, payload...)
	if _, err := c.Write(msg); err != nil {
		t.Fatalf("Schreiben: %v", err)
	}
	var l [4]byte
	if _, err := io.ReadFull(c, l[:]); err != nil {
		t.Fatalf("Antwortlänge: %v", err)
	}
	n := binary.BigEndian.Uint32(l[:])
	if n == 0 || n > 1<<20 {
		t.Fatalf("unsinnige Antwortlänge %d", n)
	}
	reply := make([]byte, n)
	if _, err := io.ReadFull(c, reply); err != nil {
		t.Fatalf("Antwort: %v", err)
	}
	return reply
}

// b94WaitServe wartet auf das Ende von Serve und liefert dessen Fehler.
func b94WaitServe(t testing.TB, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Serve endete nicht")
		return nil
	}
}

// TestRestrictedAgentWireFullFlow prüft den ganzen Ablauf über das echte
// Agent-Protokoll (net.Pipe + agent.NewClient, wie es ssh tut): Liste, Binden,
// Signieren, RSA-Flags; Änderungsversuche scheitern, ohne die Freigabe zu beenden.
func TestRestrictedAgentWireFullFlow(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	conn, done := b94Serve(t, ra)
	cl := sshagent.NewClient(conn).(sshagent.ExtendedAgent)

	keys, err := cl.List()
	if err != nil || len(keys) != 1 || keys[0].Comment != "ssh-easy-transfer" || !bytes.Equal(keys[0].Blob, e.user.PublicKey().Marshal()) {
		t.Fatalf("Liste über das Protokoll: %v, %v", keys, err)
	}
	_, priv := b94Ed25519(t)
	if err := cl.Add(sshagent.AddedKey{PrivateKey: priv}); err == nil {
		t.Error("Add über das Protokoll gelang")
	}
	if err := cl.Remove(e.user.PublicKey()); err == nil {
		t.Error("Remove über das Protokoll gelang")
	}
	if err := cl.RemoveAll(); err == nil {
		t.Error("RemoveAll über das Protokoll gelang")
	}
	if err := cl.Lock([]byte("x")); err == nil {
		t.Error("Lock über das Protokoll gelang")
	}
	if err := cl.Unlock([]byte("x")); err == nil {
		t.Error("Unlock über das Protokoll gelang")
	}
	if _, err := cl.Signers(); err != nil {
		// Der Client-Signers holt nur die Liste; er enthält keinen privaten Schlüssel
		t.Logf("Signers (Client-Seite): %v", err)
	}
	if ra.Closed() {
		t.Fatal("Änderungsversuche haben die Freigabe beendet")
	}
	if _, err := cl.Extension("query", nil); err == nil {
		t.Error("query wurde nicht abgelehnt")
	}
	if _, err := cl.Extension("session-bind@openssh.com", e.bind(t)); err != nil {
		t.Fatalf("session-bind über das Protokoll: %v", err)
	}
	data := e.validUA()
	sig, err := cl.Sign(e.user.PublicKey(), data)
	if err != nil {
		t.Fatalf("Sign über das Protokoll: %v", err)
	}
	if err := e.user.PublicKey().Verify(data, sig); err != nil {
		t.Errorf("Unterschrift: %v", err)
	}
	// Beenden: nächste Anfrage bekommt eine Fehlerantwort und Serve endet
	ra.Close()
	if _, err := cl.List(); err == nil {
		t.Error("List nach Close gelang")
	}
	if err := b94WaitServe(t, done); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Serve-Ende = %v, erwartet ErrRestrictedAgentClosed", err)
	}
}

// TestRestrictedAgentWireRSA prüft die RSA-Flags über das Protokoll: Der
// agent.Client sendet die Flags im Signaturwunsch, die Unterschrift ist
// rsa-sha2-512 und prüfbar.
func TestRestrictedAgentWireRSA(t *testing.T) {
	user, host := b94RSA(t, 0), b94RSA(t, 1)
	e := b94NewEnvWith(t, user, host)
	ra := e.grant(t, RestrictedAgentOptions{})
	conn, _ := b94Serve(t, ra)
	cl := sshagent.NewClient(conn).(sshagent.ExtendedAgent)
	if _, err := cl.Extension("session-bind@openssh.com", e.bind(t)); err != nil {
		t.Fatal(err)
	}
	data := e.ua("publickey", func(u *b94UA) { u.Algo = "rsa-sha2-512" })
	sig, err := cl.SignWithFlags(user.PublicKey(), data, sshagent.SignatureFlagRsaSha512)
	if err != nil {
		t.Fatal(err)
	}
	if sig.Format != "rsa-sha2-512" || user.PublicKey().Verify(data, sig) != nil {
		t.Errorf("Unterschrift: Format %q", sig.Format)
	}
}

// TestRestrictedAgentWireListHidesFilePath prüft: In der rohen Antwort auf
// "Identitäten auflisten" stehen nur Schlüssel und fester Kommentar, kein
// lokaler Pfad (er würde Server 1 verraten, wo der Schlüssel liegt).
func TestRestrictedAgentWireListHidesFilePath(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	conn, _ := b94Serve(t, ra)
	reply := b94Roundtrip(t, conn, []byte{11})
	if reply[0] != 12 {
		t.Fatalf("Antworttyp = %d, erwartet 12", reply[0])
	}
	for _, leak := range []string{"geheim-nutzer", "id_transfer", "/home", "srv2.example"} {
		if bytes.Contains(reply, []byte(leak)) {
			t.Errorf("Antwort enthält %q", leak)
		}
	}
	if !bytes.Contains(reply, []byte("ssh-easy-transfer")) {
		t.Error("fester Kommentar fehlt")
	}
}

// TestRestrictedAgentWireRawReplies prüft rohe Antworttypen: Alles außer
// Liste, Signieren und Erweiterung bekommt SSH_AGENT_FAILURE (5), ohne die
// Freigabe zu beenden; fehlerhaft aufgebaute Anfragen ebenso.
func TestRestrictedAgentWireRawReplies(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	conn, _ := b94Serve(t, ra)
	// 17 Add, 18 Remove, 19 RemoveAll, 22 Lock, 23 Unlock, 25/26 Add/Constrained,
	// 1 und 3 alte v1-Nachrichten, 0 und 99 unbekannt
	for _, typ := range []byte{0, 1, 3, 17, 18, 19, 22, 23, 25, 26, 99, 200} {
		reply := b94Roundtrip(t, conn, []byte{typ, 1, 2, 3})
		if len(reply) != 1 || reply[0] != 5 {
			t.Errorf("Nachrichtentyp %d: Antwort %v, erwartet [5]", typ, reply)
		}
	}
	// Liste mit überzähligem Byte, Signaturwunsch ohne Inhalt, Erweiterung ohne Namen
	for name, payload := range map[string][]byte{
		"Liste mit Restbyte":      {11, 0},
		"Signaturwunsch leer":     {13},
		"Signaturwunsch Müll":     {13, 0, 0, 0, 5, 'a', 'b'},
		"Erweiterung ohne Namen":  {27},
		"Erweiterung Namenslänge": {27, 0, 0, 0xff, 0xff},
	} {
		if reply := b94Roundtrip(t, conn, payload); len(reply) != 1 || reply[0] != 5 {
			t.Errorf("%s: Antwort %v, erwartet [5]", name, reply)
		}
	}
	if ra.Closed() {
		t.Error("harmlose Fehlanfragen haben die Freigabe beendet")
	}
	// Unbekannte Erweiterung: SSH_AGENT_FAILURE; ungültiges Binden: nie SUCCESS
	ext := func(name string, contents []byte) []byte {
		return append(ssh.Marshal(struct {
			Type byte
			Name string
		}{27, name}), contents...)
	}
	if reply := b94Roundtrip(t, conn, ext("query", nil)); len(reply) != 1 || reply[0] != 5 {
		t.Errorf("query: Antwort %v, erwartet [5]", reply)
	}
	if ra.Closed() {
		t.Fatal("query hat die Freigabe beendet")
	}
	if reply := b94Roundtrip(t, conn, ext("session-bind@openssh.com", []byte("Müll"))); reply[0] == 6 {
		t.Error("ungültiges Binden wurde mit SUCCESS beantwortet")
	}
}

// TestRestrictedAgentWireRandomMessagesNeverSign prüft mit einer festen
// Zufallsfolge (Startwert 94, reproduzierbar): Beliebige Nachrichten an eine
// ungebundene Verbindung führen nie zu SUCCESS (6) oder einer Unterschrift
// (14) und nie zu einem Absturz.
func TestRestrictedAgentWireRandomMessagesNeverSign(t *testing.T) {
	e := b94NewEnv(t)
	rng := mrand.New(mrand.NewPCG(94, 94))
	for i := 0; i < 300; i++ {
		payload := make([]byte, 1+rng.IntN(300))
		for j := range payload {
			payload[j] = byte(rng.IntN(256))
		}
		payload[0] = byte(rng.IntN(40))
		ra := e.grant(t, RestrictedAgentOptions{})
		conn, done := b94Serve(t, ra)
		reply := b94Roundtrip(t, conn, payload)
		if reply[0] == 6 || reply[0] == 14 {
			t.Fatalf("Nachricht %d (%x...) ergab Antworttyp %d", i, payload[:min(8, len(payload))], reply[0])
		}
		_ = conn.Close()
		<-done
		ra.Close()
	}
}

// TestRestrictedAgentServeMessageLimits prüft die Grenzen des eigenen
// Protokoll-Servers: Länge 0 und alles über 64 KiB beendet die Verbindung
// sofort mit Fehler (kein Puffer von Megabytes), genau 64 KiB wird bedient.
func TestRestrictedAgentServeMessageLimits(t *testing.T) {
	e := b94NewEnv(t)
	t.Run("genau 64 KiB wird bedient", func(t *testing.T) {
		ra := e.grant(t, RestrictedAgentOptions{})
		conn, _ := b94Serve(t, ra)
		payload := make([]byte, 64<<10)
		payload[0] = 11 // Liste, aber mit Überlänge -> FAILURE
		reply := b94Roundtrip(t, conn, payload)
		if len(reply) != 1 || reply[0] != 5 {
			t.Errorf("Antwort %v, erwartet [5]", reply)
		}
	})
	for name, n := range map[string]uint32{
		"64 KiB + 1":          64<<10 + 1,
		"16 MiB (ServeAgent)": 16 << 20,
		"4 GiB - 1":           0xffffffff,
		"Länge 0":             0,
	} {
		t.Run(name, func(t *testing.T) {
			ra := e.grant(t, RestrictedAgentOptions{})
			conn, done := b94Serve(t, ra)
			// Nur das Längenfeld senden: Serve darf den Rumpf nicht erst abwarten
			if _, err := conn.Write(binary.BigEndian.AppendUint32(nil, n)); err != nil {
				t.Fatal(err)
			}
			err := b94WaitServe(t, done)
			if err == nil || errors.Is(err, io.EOF) {
				t.Errorf("Serve-Ende = %v, erwartet Längenfehler", err)
			}
			if ra.Closed() {
				t.Error("ein Längenfehler beendet die Verbindung, nicht die Freigabe")
			}
		})
	}
}

// TestRestrictedAgentServeRequestLimit prüft: Höchstens 32 Anfragen je
// Verbindung (ein ssh braucht drei). Die ersten 32 werden beantwortet, danach
// endet Serve mit Fehler, ohne eine 33. Anfrage zu lesen.
func TestRestrictedAgentServeRequestLimit(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	conn, done := b94Serve(t, ra)
	for i := 1; i <= 32; i++ {
		if reply := b94Roundtrip(t, conn, []byte{11}); reply[0] != 12 {
			t.Fatalf("Anfrage %d: Antworttyp %d", i, reply[0])
		}
	}
	err := b94WaitServe(t, done)
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Serve-Ende nach 32 Anfragen = %v, erwartet Anfragen-Grenze", err)
	}
	// Neue Verbindung derselben Freigabe: eigener Zähler
	conn2, _ := b94Serve(t, ra)
	if reply := b94Roundtrip(t, conn2, []byte{11}); reply[0] != 12 {
		t.Error("zweite Verbindung wird nach Grenze der ersten nicht mehr bedient")
	}
}

// TestRestrictedAgentServeAbortMidMessage prüft Abbruch mitten im Vorgang: Das
// Gegenüber schließt nach dem Längenfeld, mitten im Rumpf oder ohne ein Byte;
// Serve endet mit Fehler (nie hängend, nie Absturz) und die Freigabe bleibt.
func TestRestrictedAgentServeAbortMidMessage(t *testing.T) {
	e := b94NewEnv(t)
	for name, partial := range map[string][]byte{
		"sofort geschlossen":     nil,
		"halbes Längenfeld":      {0, 0},
		"Länge ohne Rumpf":       {0, 0, 0, 10},
		"Rumpf nur zur Hälfte":   {0, 0, 0, 10, 13, 1, 2},
		"Rumpf fast vollständig": {0, 0, 0, 3, 11, 0},
	} {
		t.Run(name, func(t *testing.T) {
			ra := e.grant(t, RestrictedAgentOptions{})
			conn, done := b94Serve(t, ra)
			if len(partial) > 0 {
				if _, err := conn.Write(partial); err != nil {
					t.Fatal(err)
				}
			}
			_ = conn.Close()
			if err := b94WaitServe(t, done); err == nil {
				t.Error("Serve endete ohne Fehler")
			}
			if ra.Closed() {
				t.Error("Verbindungsabbruch hat die Freigabe beendet")
			}
		})
	}
}

// TestRestrictedAgentServeStopsAfterGrantEnds prüft: Nach dem Ende der
// Freigabe endet Serve mit ErrRestrictedAgentClosed. Serve prüft das Ende erst
// NACH einer Antwort; ob die nächste Anfrage noch beantwortet wird (Fehler)
// oder die Verbindung schon zu ist, hängt vom Zeitablauf ab - beides ist
// richtig, eine Unterschrift oder Liste gibt es in keinem Fall mehr.
func TestRestrictedAgentServeStopsAfterGrantEnds(t *testing.T) {
	e := b94NewEnv(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	conn, done := b94Serve(t, ra)
	if reply := b94Roundtrip(t, conn, []byte{11}); reply[0] != 12 {
		t.Fatalf("Antworttyp %d", reply[0])
	}
	ra.Close()
	// Anfrage nach Close: Schreiben/Lesen darf scheitern, eine Antwort ist nur ein Fehler
	req := binary.BigEndian.AppendUint32(nil, 1)
	req = append(req, 11)
	if _, err := conn.Write(req); err == nil {
		var l [4]byte
		if _, err := io.ReadFull(conn, l[:]); err == nil {
			reply := make([]byte, binary.BigEndian.Uint32(l[:]))
			if _, err := io.ReadFull(conn, reply); err == nil && reply[0] != 5 {
				t.Errorf("Antwort nach Close: Typ %d, erwartet 5 (Fehler)", reply[0])
			}
		}
	}
	if err := b94WaitServe(t, done); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("Serve-Ende = %v, erwartet ErrRestrictedAgentClosed", err)
	}
}
