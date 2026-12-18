// Paket main - Tests für linkActivity (Lebenszeichen der SSH-Leitung, Build 97)
//
// linkActivity merkt sich, wann zuletzt Bytes vom Server ankamen. Der
// Keepalive stützt sich darauf: Eine ausbleibende Antwort allein beweist keine
// tote Leitung, solange noch Daten eintreffen. Fehler hier ergäben entweder
// Fehlalarme (Verbindung ohne Grund getrennt) oder übersehene tote Leitungen.
//
// @author Kurt Ingwer
// @date   2026-12-18 15:25
package main

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// TestLinkActivityTouchAndSeenSince prüft die Zeitlogik: Vor dem ersten
// Empfang meldet seenSince nichts, nach touch() alles seit einer früheren
// Marke, aber nichts seit einer späteren. Randfall: ein Tracker nil (Kontext
// ohne Tracker) meldet nie Aktivität, stürzt aber nicht ab.
func TestLinkActivityTouchAndSeenSince(t *testing.T) {
	a := &linkActivity{}
	// Marke etwas nach dem Anlegen: Es kam noch nichts an
	time.Sleep(2 * time.Millisecond)
	mark := a.now()
	if a.seenSince(mark) {
		t.Fatal("Aktivität gemeldet, obwohl nichts ankam")
	}
	time.Sleep(2 * time.Millisecond)
	a.touch()
	if !a.seenSince(mark) {
		t.Fatal("Empfang nach der Marke nicht gemeldet")
	}
	time.Sleep(2 * time.Millisecond)
	later := a.now()
	if a.seenSince(later) {
		t.Fatal("alter Empfang zählt für eine spätere Marke")
	}
	var none *linkActivity
	if none.seenSince(0) {
		t.Fatal("nil-Tracker meldet Aktivität")
	}
}

// TestLinkActivityWrapDialCountsReceivedBytesOnly prüft wrapDial: Empfangene
// Bytes zählen, Senden nicht (der Client schickt auch auf toter Leitung
// weiter, das beweist kein Leben), und ein Lesen ohne Daten (EOF) zählt nicht.
func TestLinkActivityWrapDialCountsReceivedBytesOnly(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	serverSide := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		serverSide <- c
	}()

	a := &linkActivity{}
	dial := a.wrapDial(func(ctx context.Context, network, address string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	})
	conn, err := dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	srv := <-serverSide
	defer srv.Close()

	time.Sleep(2 * time.Millisecond)
	mark := a.now()

	// Senden zählt nicht
	if _, err := conn.Write([]byte("raus")); err != nil {
		t.Fatal(err)
	}
	if a.seenSince(mark) {
		t.Fatal("Senden zählt als Lebenszeichen")
	}

	// Empfangen zählt
	srv.Write([]byte("rein"))
	buf := make([]byte, 16)
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if n, err := conn.Read(buf); err != nil || string(buf[:n]) != "rein" {
		t.Fatalf("Lesen: %q %v", buf[:n], err)
	}
	if !a.seenSince(mark) {
		t.Fatal("Empfang nicht als Lebenszeichen gezählt")
	}

	// Lesen ohne Bytes (EOF) zählt nicht
	time.Sleep(2 * time.Millisecond)
	mark = a.now()
	srv.Close()
	if n, err := conn.Read(buf); n != 0 || err == nil {
		t.Fatalf("erwartet EOF, bekam %d %v", n, err)
	}
	if a.seenSince(mark) {
		t.Fatal("EOF ohne Bytes zählt als Lebenszeichen")
	}
}

// TestLinkActivityWrapDialPassesErrorsThrough prüft den Randfall: Scheitert
// der Verbindungsaufbau, kommt der Fehler unverändert zurück und es wird
// keine halbfertige Verbindung eingewickelt.
func TestLinkActivityWrapDialPassesErrorsThrough(t *testing.T) {
	boom := errors.New("kein Netz")
	a := &linkActivity{}
	dial := a.wrapDial(func(context.Context, string, string) (net.Conn, error) { return nil, boom })
	conn, err := dial(context.Background(), "tcp", "127.0.0.1:1")
	if !errors.Is(err, boom) || conn != nil {
		t.Fatalf("erwartet Fehler ohne Verbindung, bekam %v %v", conn, err)
	}
}

// TestLinkActivityContextRoundTrip prüft den Transport über den Kontext
// (dialSSH -> keepaliveLoop): derselbe Tracker kommt zurück; ohne Eintrag
// (oder mit fremdem Wert) nil.
func TestLinkActivityContextRoundTrip(t *testing.T) {
	if linkActivityFrom(context.Background()) != nil {
		t.Fatal("Tracker aus leerem Kontext")
	}
	a := &linkActivity{}
	ctx := withLinkActivity(context.Background(), a)
	if linkActivityFrom(ctx) != a {
		t.Fatal("anderer Tracker zurückbekommen")
	}
	// Tiefer verschachtelter Kontext behält den Tracker
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	if linkActivityFrom(child) != a {
		t.Fatal("Tracker im abgeleiteten Kontext verloren")
	}
}

// TestLinkActivityWrittenBytesCountsCompletedWrites prüft den Sendebeleg
// (Review Build 97): Jedes abgeschlossene Write der umhüllten Verbindung
// erhöht writtenBytes um die geschriebenen Bytes, Empfang ändert die Summe
// nicht. Randfälle: addWritten ignoriert 0, negative Werte und nil-Tracker;
// writtenBytes eines nil-Trackers ist 0.
func TestLinkActivityWrittenBytesCountsCompletedWrites(t *testing.T) {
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
	a := &linkActivity{}
	dial := a.wrapDial(func(ctx context.Context, network, address string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	})
	conn, err := dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	srv := <-accepted
	defer srv.Close()

	before := a.writtenBytes()
	if _, err := conn.Write(make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(make([]byte, 234)); err != nil {
		t.Fatal(err)
	}
	if got := a.writtenBytes() - before; got != 1234 {
		t.Fatalf("writtenBytes wuchs um %d, erwartet 1234", got)
	}
	// Empfang zählt nicht als gesendet
	srv.Write([]byte("rein"))
	buf := make([]byte, 8)
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Read(buf); err != nil {
		t.Fatal(err)
	}
	if got := a.writtenBytes() - before; got != 1234 {
		t.Fatalf("Empfang änderte writtenBytes: %d", got)
	}

	a.addWritten(0)
	a.addWritten(-5)
	if got := a.writtenBytes() - before; got != 1234 {
		t.Fatalf("0 oder negative Werte änderten die Summe: %d", got)
	}
	var none *linkActivity
	none.addWritten(10)
	if none.writtenBytes() != 0 {
		t.Fatal("nil-Tracker zählt")
	}
}
