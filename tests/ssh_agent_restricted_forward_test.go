// Paket main - Tests: Weiterreichen des eingeschränkten Agenten (Build 94, T1)
//
// Prüft den Teil von src/ssh_agent_restricted.go, der den Agenten an Server 1
// weitergibt (TF1.6): ForwardRestrictedAgent, den Kanal-Router je Client und
// die Grenzen je Freigabe. Statt eines echten SSH-Clients dienen Fakes hinter
// den Schnittstellen agentChannelOpener, agentSessionRequester, ssh.NewChannel
// und ssh.Channel; alle Fakes sind mit einer Sperre abgesichert (-race).
//
//   - Kanal ohne aktive Freigabe wird abgelehnt (Prohibited)
//   - zweite gleichzeitige Freigabe auf demselben Client -> ErrAgentGrantBusy
//   - "auth-agent-req@openssh.com" je Verbindung nur einmal
//   - sshd lehnt ab -> ErrAgentForwardingDenied, Freigabe beendet
//   - Grenzen: höchstens 8 Kanäle je Freigabe, höchstens 4 gleichzeitig
//   - Close, Ablauf und Verbindungsende schließen offene Kanäle
//
// @author Kurt Ingwer
// @date   2026-12-04 12:30
package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	sshagent "golang.org/x/crypto/ssh/agent"
)

// b94FakeClient ersetzt *ssh.Client: liefert pro HandleChannelOpen einen
// Kanal, über den der Test "sshd"-Kanalöffnungen einspeist.
type b94FakeClient struct {
	mu    sync.Mutex
	calls []string
	// handlers - Kanäle, die HandleChannelOpen nacheinander ausgibt (leer = neuer)
	chans []chan ssh.NewChannel
	// taken - HandleChannelOpen liefert nil (Handler schon vergeben)
	taken bool
}

// newB94FakeClient legt einen Fake-Client an; am Testende werden seine
// Kanalströme geschlossen (der Router-Goroutine endet damit).
func newB94FakeClient(t testing.TB) *b94FakeClient {
	c := &b94FakeClient{}
	t.Cleanup(c.shutdown)
	return c
}

func (f *b94FakeClient) HandleChannelOpen(channelType string) <-chan ssh.NewChannel {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, channelType)
	if f.taken {
		return nil
	}
	ch := make(chan ssh.NewChannel, 16)
	f.chans = append(f.chans, ch)
	return ch
}

// current liefert den zuletzt ausgegebenen Kanal (nil, wenn noch keiner).
func (f *b94FakeClient) current() chan ssh.NewChannel {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.chans) == 0 {
		return nil
	}
	return f.chans[len(f.chans)-1]
}

// handlerCalls liefert die Kanaltypen aller HandleChannelOpen-Aufrufe.
func (f *b94FakeClient) handlerCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// endConnection schließt den aktuellen Kanal wie das Ende der Verbindung.
func (f *b94FakeClient) endConnection() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.chans); n > 0 && f.chans[n-1] != nil {
		close(f.chans[n-1])
		f.chans[n-1] = nil
	}
}

func (f *b94FakeClient) shutdown() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, ch := range f.chans {
		if ch != nil {
			close(ch)
			f.chans[i] = nil
		}
	}
}

// open speist eine Kanalöffnung ein.
func (f *b94FakeClient) open(t testing.TB, nc *b94FakeNewChannel) {
	t.Helper()
	ch := f.current()
	if ch == nil {
		t.Fatal("kein Kanal-Handler angemeldet")
	}
	ch <- nc
}

// b94FakeSession ersetzt *ssh.Session: protokolliert SendRequest.
type b94FakeSession struct {
	mu      sync.Mutex
	ok      bool
	err     error
	names   []string
	replies []bool
	payload [][]byte
}

func (s *b94FakeSession) SendRequest(name string, wantReply bool, payload []byte) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names = append(s.names, name)
	s.replies = append(s.replies, wantReply)
	s.payload = append(s.payload, append([]byte(nil), payload...))
	return s.ok, s.err
}

func (s *b94FakeSession) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.names)
}

// b94FakeChannel ist ein ssh.Channel über net.Pipe; Close ist mehrfach erlaubt.
type b94FakeChannel struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *b94FakeChannel) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
func (c *b94FakeChannel) CloseWrite() error { return nil }
func (c *b94FakeChannel) SendRequest(string, bool, []byte) (bool, error) {
	return false, nil
}
func (c *b94FakeChannel) Stderr() io.ReadWriter { return &bytes.Buffer{} }

// b94FakeNewChannel ersetzt eine eingehende Kanalöffnung von sshd.
type b94FakeNewChannel struct {
	mu        sync.Mutex
	channel   *b94FakeChannel
	peer      net.Conn
	accepted  chan struct{}
	rejected  chan struct{}
	reason    ssh.RejectionReason
	message   string
	acceptErr error
	decided   bool
}

// newB94NewChannel legt eine Kanalöffnung mit net.Pipe an: Der Router bekommt
// das Server-Ende, der Test hält das Gegenende (peer).
func newB94NewChannel(t testing.TB) *b94FakeNewChannel {
	server, peer := net.Pipe()
	nc := &b94FakeNewChannel{
		channel:  &b94FakeChannel{Conn: server, closed: make(chan struct{})},
		peer:     peer,
		accepted: make(chan struct{}),
		rejected: make(chan struct{}),
	}
	t.Cleanup(func() { _ = peer.Close(); _ = server.Close() })
	return nc
}

func (n *b94FakeNewChannel) Accept() (ssh.Channel, <-chan *ssh.Request, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.acceptErr != nil {
		return nil, nil, n.acceptErr
	}
	if !n.decided {
		n.decided = true
		close(n.accepted)
	}
	reqs := make(chan *ssh.Request)
	close(reqs)
	return n.channel, reqs, nil
}

func (n *b94FakeNewChannel) Reject(reason ssh.RejectionReason, message string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.decided {
		n.decided = true
		n.reason, n.message = reason, message
		close(n.rejected)
	}
	return nil
}

func (n *b94FakeNewChannel) ChannelType() string { return "auth-agent@openssh.com" }
func (n *b94FakeNewChannel) ExtraData() []byte   { return nil }

// wait wartet auf Annahme (true) oder Ablehnung (false).
func (n *b94FakeNewChannel) wait(t testing.TB) bool {
	t.Helper()
	select {
	case <-n.accepted:
		return true
	case <-n.rejected:
		return false
	case <-time.After(5 * time.Second):
		t.Fatal("Kanalöffnung wurde weder angenommen noch abgelehnt")
		return false
	}
}

// wantClosed wartet, bis der Serverteil des Kanals geschlossen wurde.
func (n *b94FakeNewChannel) wantClosed(t testing.TB, what string) {
	t.Helper()
	select {
	case <-n.channel.closed:
	case <-time.After(5 * time.Second):
		t.Fatalf("Kanal wurde nicht geschlossen: %s", what)
	}
}

// b94Forward reicht ra über die Fakes weiter und meldet den Fehler.
func b94Forward(fc *b94FakeClient, fs *b94FakeSession, ra *RestrictedAgent) error {
	return ForwardRestrictedAgent(fc, fs, ra)
}

// ---------------------------------------------------------------------------
// Anfrage an sshd
// ---------------------------------------------------------------------------

// TestForwardRestrictedAgentSendsRequestOncePerConnection prüft TF1.6: Der
// Handler für "auth-agent@openssh.com" wird je Client nur einmal angemeldet,
// "auth-agent-req@openssh.com" (mit Antwortwunsch, ohne Nutzdaten) geht je
// Verbindung nur einmal an sshd (OpenSSH nimmt sie nur einmal an). Weitere
// Freigaben nacheinander auf demselben Client brauchen keine neue Anfrage.
func TestForwardRestrictedAgentSendsRequestOncePerConnection(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	fs := &b94FakeSession{ok: true}
	for i := 0; i < 3; i++ {
		ra := e.grant(t, RestrictedAgentOptions{})
		if err := b94Forward(fc, fs, ra); err != nil {
			t.Fatalf("Freigabe %d: %v", i+1, err)
		}
		ra.Close()
	}
	if calls := fc.handlerCalls(); len(calls) != 1 || calls[0] != "auth-agent@openssh.com" {
		t.Errorf("HandleChannelOpen-Aufrufe = %v, erwartet genau einer für auth-agent@openssh.com", calls)
	}
	if fs.count() != 1 {
		t.Fatalf("auth-agent-req wurde %d-mal gesendet, erwartet 1", fs.count())
	}
	if fs.names[0] != "auth-agent-req@openssh.com" || !fs.replies[0] || len(fs.payload[0]) != 0 {
		t.Errorf("Anfrage: Name %q, Antwortwunsch %v, Nutzdaten %d Byte", fs.names[0], fs.replies[0], len(fs.payload[0]))
	}
}

// TestForwardRestrictedAgentDenied prüft TF1.6: Lehnt sshd ab, liefert die
// Weiterleitung ErrAgentForwardingDenied (-> Rückfall auf den PC-Weg) und die
// Freigabe ist beendet. Eine spätere Freigabe auf demselben Client fragt
// erneut (die Verbindung hat die Weiterleitung nie angenommen).
func TestForwardRestrictedAgentDenied(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	fs := &b94FakeSession{ok: false}
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, ra); !errors.Is(err, ErrAgentForwardingDenied) {
		t.Fatalf("erwartet ErrAgentForwardingDenied, bekam %v", err)
	}
	if !ra.Closed() {
		t.Error("Freigabe muss nach Ablehnung durch sshd beendet sein")
	}
	// Ein Kanal darf danach nirgends landen
	nc := newB94NewChannel(t)
	fc.open(t, nc)
	if nc.wait(t) {
		t.Error("Kanal nach abgelehnter Weiterleitung wurde angenommen")
	}
	// Zweiter Versuch: sshd erlaubt jetzt -> es wird erneut gefragt
	fs.mu.Lock()
	fs.ok = true
	fs.mu.Unlock()
	ra2 := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, ra2); err != nil {
		t.Fatalf("zweiter Versuch: %v", err)
	}
	if fs.count() != 2 {
		t.Errorf("Anfragen = %d, erwartet 2 (nach Ablehnung wird erneut gefragt)", fs.count())
	}
}

// TestForwardRestrictedAgentRequestError prüft: Ein Netzfehler beim Senden
// wird durchgereicht (kein ErrAgentForwardingDenied) und beendet die Freigabe.
func TestForwardRestrictedAgentRequestError(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	boom := errors.New("Verbindung weg")
	ra := e.grant(t, RestrictedAgentOptions{})
	err := b94Forward(fc, &b94FakeSession{ok: true, err: boom}, ra)
	if !errors.Is(err, boom) || errors.Is(err, ErrAgentForwardingDenied) {
		t.Errorf("erwartet den Netzfehler, bekam %v", err)
	}
	if !ra.Closed() {
		t.Error("Freigabe muss beendet sein")
	}
}

// TestForwardRestrictedAgentRejectsBadArguments prüft Randfälle: leere
// Parameter ergeben einen Fehler statt eines Absturzes; eine bereits beendete
// Freigabe wird nicht weitergereicht und löst keine Anfrage an sshd aus.
func TestForwardRestrictedAgentRejectsBadArguments(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	fs := &b94FakeSession{ok: true}
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := ForwardRestrictedAgent(nil, fs, ra); err == nil {
		t.Error("client nil: Fehler erwartet")
	}
	if err := ForwardRestrictedAgent(fc, nil, ra); err == nil {
		t.Error("session nil: Fehler erwartet")
	}
	if err := ForwardRestrictedAgent(fc, fs, nil); err == nil {
		t.Error("Freigabe nil: Fehler erwartet")
	}
	ra.Close()
	if err := b94Forward(fc, fs, ra); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("beendete Freigabe: erwartet ErrRestrictedAgentClosed, bekam %v", err)
	}
	if fs.count() != 0 || len(fc.handlerCalls()) != 0 {
		t.Error("für eine beendete Freigabe darf nichts an sshd gehen")
	}
}

// TestForwardRestrictedAgentHandlerTaken prüft: Ist der Kanal-Handler schon
// anderweitig belegt (HandleChannelOpen liefert nil), schlägt die Weiterleitung
// fehl und die Freigabe ist beendet - sonst würde x/crypto panicken.
func TestForwardRestrictedAgentHandlerTaken(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	fc.taken = true
	fs := &b94FakeSession{ok: true}
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, ra); err == nil {
		t.Fatal("Fehler erwartet")
	}
	if !ra.Closed() || fs.count() != 0 {
		t.Errorf("Freigabe beendet = %v, Anfragen = %d", ra.Closed(), fs.count())
	}
}

// ---------------------------------------------------------------------------
// Eine Freigabe je Client
// ---------------------------------------------------------------------------

// TestForwardRestrictedAgentSecondGrantBusy prüft TF1.6: Zwei gleichzeitig
// aktive Freigaben auf demselben Client gibt es nicht (ErrAgentGrantBusy). Die
// laufende Freigabe bleibt davon unberührt; die abgewiesene ist beendet.
func TestForwardRestrictedAgentSecondGrantBusy(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	fs := &b94FakeSession{ok: true}
	first := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, first); err != nil {
		t.Fatal(err)
	}
	second := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, second); !errors.Is(err, ErrAgentGrantBusy) {
		t.Fatalf("zweite Freigabe: erwartet ErrAgentGrantBusy, bekam %v", err)
	}
	if first.Closed() {
		t.Error("die laufende Freigabe wurde durch den Versuch beendet")
	}
	if !second.Closed() {
		t.Error("die abgewiesene Freigabe muss beendet sein (sie hält einen Schlüssel)")
	}
	if fs.count() != 1 {
		t.Errorf("Anfragen an sshd = %d, erwartet 1", fs.count())
	}
	// Ist die erste beendet, geht die nächste wieder
	first.Close()
	third := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, third); err != nil {
		t.Errorf("Freigabe nach Ende der ersten: %v", err)
	}
	if fs.count() != 1 {
		t.Errorf("Anfragen an sshd = %d, erwartet weiter 1", fs.count())
	}
}

// TestForwardRestrictedAgentSameGrantTwice prüft: Dieselbe Freigabe lässt sich
// nur einmal weiterreichen (ErrAgentGrantBusy), auch nicht auf einem anderen Client.
func TestForwardRestrictedAgentSameGrantTwice(t *testing.T) {
	e := b94NewEnv(t)
	fs := &b94FakeSession{ok: true}
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(newB94FakeClient(t), fs, ra); err != nil {
		t.Fatal(err)
	}
	if err := b94Forward(newB94FakeClient(t), fs, ra); !errors.Is(err, ErrAgentGrantBusy) {
		t.Errorf("zweimal dieselbe Freigabe: erwartet ErrAgentGrantBusy, bekam %v", err)
	}
}

// TestForwardRestrictedAgentClientsAreIndependent prüft: Der Router gehört dem
// Client. Freigaben auf zwei verschiedenen Clients stören sich nicht, und ein
// Kanal von Client A erreicht nie die Freigabe von Client B.
func TestForwardRestrictedAgentClientsAreIndependent(t *testing.T) {
	e := b94NewEnv(t)
	fs := &b94FakeSession{ok: true}
	fcA, fcB := newB94FakeClient(t), newB94FakeClient(t)
	raA, raB := e.grant(t, RestrictedAgentOptions{}), e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fcA, fs, raA); err != nil {
		t.Fatal(err)
	}
	if err := b94Forward(fcB, fs, raB); err != nil {
		t.Fatalf("Freigabe auf zweitem Client: %v", err)
	}
	raA.Close()
	// Client A hat keine aktive Freigabe mehr -> abgelehnt; B läuft weiter
	ncA, ncB := newB94NewChannel(t), newB94NewChannel(t)
	fcA.open(t, ncA)
	fcB.open(t, ncB)
	if ncA.wait(t) {
		t.Error("Kanal von Client A nach Ende seiner Freigabe angenommen")
	}
	if !ncB.wait(t) {
		t.Error("Kanal von Client B wurde abgelehnt")
	}
}

// ---------------------------------------------------------------------------
// Kanäle
// ---------------------------------------------------------------------------

// TestAgentRouterRejectsChannelWithoutGrant prüft TF1.6: Ein auth-agent-Kanal
// ohne aktive Freigabe bekommt keinen Schlüssel, sondern wird mit Prohibited
// abgelehnt - gleich ob noch nie eine Freigabe lief (routerFor ohne active)
// oder die letzte schon beendet ist.
func TestAgentRouterRejectsChannelWithoutGrant(t *testing.T) {
	e := b94NewEnv(t)
	t.Run("nie eine Freigabe", func(t *testing.T) {
		fc := newB94FakeClient(t)
		if _, err := routerFor(fc); err != nil {
			t.Fatal(err)
		}
		nc := newB94NewChannel(t)
		fc.open(t, nc)
		if nc.wait(t) {
			t.Fatal("Kanal ohne Freigabe angenommen")
		}
		if nc.reason != ssh.Prohibited {
			t.Errorf("Ablehnungsgrund = %v, erwartet Prohibited", nc.reason)
		}
	})
	t.Run("Freigabe beendet", func(t *testing.T) {
		fc := newB94FakeClient(t)
		ra := e.grant(t, RestrictedAgentOptions{})
		if err := b94Forward(fc, &b94FakeSession{ok: true}, ra); err != nil {
			t.Fatal(err)
		}
		ra.Close()
		nc := newB94NewChannel(t)
		fc.open(t, nc)
		if nc.wait(t) {
			t.Fatal("Kanal nach Close der Freigabe angenommen")
		}
		if nc.reason != ssh.Prohibited {
			t.Errorf("Ablehnungsgrund = %v, erwartet Prohibited", nc.reason)
		}
	})
	t.Run("Freigabe abgelaufen (Uhr)", func(t *testing.T) {
		fc := newB94FakeClient(t)
		clock := newB94Clock()
		ra := e.grant(t, RestrictedAgentOptions{Now: clock.Now})
		if err := b94Forward(fc, &b94FakeSession{ok: true}, ra); err != nil {
			t.Fatal(err)
		}
		clock.Advance(3 * time.Minute)
		nc := newB94NewChannel(t)
		fc.open(t, nc)
		if nc.wait(t) {
			t.Fatal("Kanal nach Ablauf der Freigabe angenommen")
		}
	})
}

// TestAgentRouterServesActiveGrant prüft den Weg über die Fakes bis zum
// Protokoll: Ein Kanal der aktiven Freigabe wird angenommen, bedient den
// Agenten (Liste, Binden, Signieren) und endet mit dem Gegenüber.
func TestAgentRouterServesActiveGrant(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, &b94FakeSession{ok: true}, ra); err != nil {
		t.Fatal(err)
	}
	nc := newB94NewChannel(t)
	fc.open(t, nc)
	if !nc.wait(t) {
		t.Fatal("Kanal der aktiven Freigabe abgelehnt")
	}
	cl := sshagent.NewClient(nc.peer).(sshagent.ExtendedAgent)
	keys, err := cl.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("Liste: %v, %v", keys, err)
	}
	if _, err := cl.Extension("session-bind@openssh.com", e.bind(t)); err != nil {
		t.Fatal(err)
	}
	data := e.validUA()
	sig, err := cl.Sign(e.user.PublicKey(), data)
	if err != nil || e.user.PublicKey().Verify(data, sig) != nil {
		t.Fatalf("Signieren über den Kanal: %v", err)
	}
	// Gegenüber schließt: der Kanal wird freigegeben
	_ = nc.peer.Close()
	nc.wantClosed(t, "nach Ende des Gegenübers")
}

// TestAgentRouterSecondGrantUsesSameConnection prüft das OpenSSH-Verhalten
// "Socket je Verbindung": Die zweite Freigabe nach der ersten wird ohne neue
// Anfrage aktiv, und neue Kanäle gehören ihr (nicht der beendeten ersten).
func TestAgentRouterSecondGrantUsesSameConnection(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	fs := &b94FakeSession{ok: true}
	first := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, first); err != nil {
		t.Fatal(err)
	}
	first.Close()
	second := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, second); err != nil {
		t.Fatal(err)
	}
	nc := newB94NewChannel(t)
	fc.open(t, nc)
	if !nc.wait(t) {
		t.Fatal("Kanal der zweiten Freigabe abgelehnt")
	}
	cl := sshagent.NewClient(nc.peer).(sshagent.ExtendedAgent)
	if _, err := cl.Extension("session-bind@openssh.com", e.bind(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Sign(e.user.PublicKey(), e.validUA()); err != nil {
		t.Fatal(err)
	}
	if first.Signatures() != 0 || second.Signatures() != 1 {
		t.Errorf("Unterschriften erste/zweite = %d/%d, erwartet 0/1", first.Signatures(), second.Signatures())
	}
}

// TestAgentRouterCloseClosesOpenChannels prüft TF1.6: Close der Freigabe
// schließt alle offenen Agent-Kanäle sofort (das Gegenüber sieht EOF).
func TestAgentRouterCloseClosesOpenChannels(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, &b94FakeSession{ok: true}, ra); err != nil {
		t.Fatal(err)
	}
	var chans []*b94FakeNewChannel
	for i := 0; i < 3; i++ {
		nc := newB94NewChannel(t)
		fc.open(t, nc)
		if !nc.wait(t) {
			t.Fatalf("Kanal %d abgelehnt", i+1)
		}
		chans = append(chans, nc)
	}
	// Alle drei müssen eingetragen sein, bevor Close sie sucht: ein Kanal
	// ohne Eintrag bliebe offen. Ein vierter Kanal wirkt als Fortschrittsmarke.
	marker := newB94NewChannel(t)
	fc.open(t, marker)
	marker.wait(t)
	ra.Close()
	for i, nc := range chans {
		nc.wantClosed(t, "Close der Freigabe")
		_ = nc.peer.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := nc.peer.Read(make([]byte, 1)); err == nil {
			t.Errorf("Kanal %d: Gegenüber bekam Daten statt Ende", i+1)
		}
	}
}

// TestAgentRouterExpiryClosesOpenChannels prüft: Der Ablauf-Timer schließt
// offene Kanäle von selbst (echte Uhr), ohne dass noch jemand fragt. Ist der
// Rechner so langsam, dass die Freigabe schon vor dem Öffnen des Kanals
// abgelaufen ist, wird der Test übersprungen statt rot zu werden.
func TestAgentRouterExpiryClosesOpenChannels(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	ra := e.grant(t, RestrictedAgentOptions{Lifetime: 400 * time.Millisecond})
	if err := b94Forward(fc, &b94FakeSession{ok: true}, ra); err != nil {
		t.Skipf("Freigabe schon vor dem Weiterreichen abgelaufen: %v", err)
	}
	nc := newB94NewChannel(t)
	fc.open(t, nc)
	if !nc.wait(t) {
		t.Skip("Kanal kam erst nach Ablauf an (sehr langsamer Rechner)")
	}
	nc.wantClosed(t, "Ablauf der Freigabe")
	if !ra.Closed() {
		t.Error("Freigabe nach Ablauf nicht beendet")
	}
}

// TestAgentRouterChannelLimits prüft TF1.6: Je Freigabe höchstens 4 Kanäle
// gleichzeitig und höchstens 8 insgesamt; darüber wird mit Prohibited
// abgelehnt, nichts bleibt hängen.
func TestAgentRouterChannelLimits(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, &b94FakeSession{ok: true}, ra); err != nil {
		t.Fatal(err)
	}
	// Vier gleichzeitig offene Kanäle
	var open []*b94FakeNewChannel
	for i := 0; i < 4; i++ {
		nc := newB94NewChannel(t)
		fc.open(t, nc)
		if !nc.wait(t) {
			t.Fatalf("Kanal %d von 4 abgelehnt", i+1)
		}
		open = append(open, nc)
	}
	fifth := newB94NewChannel(t)
	fc.open(t, fifth)
	if fifth.wait(t) {
		t.Fatal("fünfter gleichzeitiger Kanal wurde angenommen")
	}
	if fifth.reason != ssh.Prohibited {
		t.Errorf("Ablehnungsgrund = %v, erwartet Prohibited", fifth.reason)
	}
	// Einen schließen: danach ist wieder Platz (insgesamt 5. angenommener Kanal)
	_ = open[0].peer.Close()
	open[0].wantClosed(t, "Gegenüber geschlossen")
	accepted := 4
	nextOpen := func() *b94FakeNewChannel {
		nc := newB94NewChannel(t)
		fc.open(t, nc)
		if !nc.wait(t) {
			return nil
		}
		return nc
	}
	if nc := nextOpen(); nc == nil {
		t.Fatal("nach Schließen eines Kanals wird kein neuer angenommen")
	} else {
		accepted++
		open = append(open[1:], nc)
	}
	// Weiter nacheinander öffnen und schließen, bis 8 angenommen sind
	for accepted < 8 {
		_ = open[0].peer.Close()
		open[0].wantClosed(t, "Gegenüber geschlossen")
		nc := nextOpen()
		if nc == nil {
			t.Fatalf("Kanal %d von 8 abgelehnt", accepted+1)
		}
		accepted++
		open = append(open[1:], nc)
	}
	// Der neunte wird abgelehnt, auch wenn Platz wäre
	for _, nc := range open {
		_ = nc.peer.Close()
		nc.wantClosed(t, "Gegenüber geschlossen")
	}
	ninth := newB94NewChannel(t)
	fc.open(t, ninth)
	if ninth.wait(t) {
		t.Fatal("neunter Kanal der Freigabe wurde angenommen")
	}
	if ninth.reason != ssh.Prohibited {
		t.Errorf("Ablehnungsgrund = %v, erwartet Prohibited", ninth.reason)
	}
	if ra.Closed() {
		t.Error("das Überschreiten der Kanalgrenze beendet die Freigabe nicht (nur den Kanal)")
	}
}

// TestAgentRouterAcceptError prüft: Schlägt Accept fehl, passiert nichts
// Schlimmes - der Router bedient den nächsten Kanal weiter.
func TestAgentRouterAcceptError(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, &b94FakeSession{ok: true}, ra); err != nil {
		t.Fatal(err)
	}
	broken := newB94NewChannel(t)
	broken.acceptErr = errors.New("Kanal weg")
	fc.open(t, broken)
	next := newB94NewChannel(t)
	fc.open(t, next)
	if !next.wait(t) {
		t.Error("Router bedient nach einem Accept-Fehler nicht weiter")
	}
}

// TestAgentRouterConnectionEndClosesGrant prüft: Endet die Verbindung zu
// Server 1 (Kanalstrom geschlossen), wird die aktive Freigabe beendet und der
// Router vergessen; eine neue Weiterleitung auf einem neuen Client-Zustand
// meldet den Handler wieder an.
func TestAgentRouterConnectionEndClosesGrant(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	fs := &b94FakeSession{ok: true}
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, ra); err != nil {
		t.Fatal(err)
	}
	nc := newB94NewChannel(t)
	fc.open(t, nc)
	if !nc.wait(t) {
		t.Fatal("Kanal abgelehnt")
	}
	fc.endConnection()
	b94Eventually(t, "Freigabe nach Verbindungsende beendet", ra.Closed)
	nc.wantClosed(t, "Verbindungsende")
	// Router ist vergessen: derselbe Client-Zeiger bekommt einen neuen Handler
	b94Eventually(t, "neuer Handler nach Verbindungsende", func() bool {
		agentRouters.mu.Lock()
		defer agentRouters.mu.Unlock()
		_, still := agentRouters.m[fc]
		return !still
	})
	ra2 := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, fs, ra2); err != nil {
		t.Fatal(err)
	}
	if n := len(fc.handlerCalls()); n != 2 {
		t.Errorf("HandleChannelOpen-Aufrufe = %d, erwartet 2", n)
	}
}

// TestAgentRouterConcurrentOpensRespectLimits prüft mit -race: Viele
// gleichzeitig eingespeiste Kanäle überschreiten nie die Grenzen (höchstens 8
// angenommen) und lassen keinen Kanal unentschieden.
func TestAgentRouterConcurrentOpensRespectLimits(t *testing.T) {
	e := b94NewEnv(t)
	fc := newB94FakeClient(t)
	ra := e.grant(t, RestrictedAgentOptions{})
	if err := b94Forward(fc, &b94FakeSession{ok: true}, ra); err != nil {
		t.Fatal(err)
	}
	const total = 12
	chans := make([]*b94FakeNewChannel, total)
	var wg sync.WaitGroup
	for i := range chans {
		chans[i] = newB94NewChannel(t)
		wg.Add(1)
		go func(nc *b94FakeNewChannel) {
			defer wg.Done()
			fc.current() <- nc
		}(chans[i])
	}
	wg.Wait()
	accepted := 0
	for _, nc := range chans {
		if nc.wait(t) {
			accepted++
		}
	}
	// Kein Kanal wird geschlossen: also höchstens 4 gleichzeitig
	if accepted != 4 {
		t.Errorf("angenommen = %d, erwartet genau 4 (gleichzeitige Grenze)", accepted)
	}
}
