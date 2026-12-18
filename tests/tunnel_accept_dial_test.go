// Paket main - Tests für Dial-Frist, Accept-Fehler und Goroutinen-Lecks
// des Tunnels (Build 97)
//
// Prüft acceptLoop, nextAcceptDelay, handle (DialContext mit
// tunnelDialTimeout) und dass nach vielen Verbindungen keine Goroutinen
// zurückbleiben. Zeitabhängige Prüfungen haben großzügige Obergrenzen
// (Last auf dem Testrechner), aber enge Untergrenzen nur dort, wo die
// Frist selbst geprüft wird.
//
// @author Kurt Ingwer
// @date   2026-12-18 14:35
package main

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tnSetDialTimeout setzt tunnelDialTimeout für die Dauer des Tests und
// stellt ihn danach wieder her (Paketvariable: nie vergessen, sonst stören
// sich Tests).
//
// @param t - Test
// @param d - neue Frist
// @date   2026-12-18 14:35
func tnSetDialTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := tunnelDialTimeout
	tunnelDialTimeout = d
	t.Cleanup(func() { tunnelDialTimeout = old })
}

// TestTunnelDialTimeoutClosesLocalConnection prüft Fall 6: Hängt der Kanal-
// Aufbau (Netz weg, Keepalive hat es noch nicht bemerkt), muss die lokale
// Verbindung nach tunnelDialTimeout (hier 200 ms) sauber enden, statt ewig zu
// warten. Der Dialer blockiert, bis sein Kontext endet; er muss also einen
// Kontext MIT Frist bekommen.
func TestTunnelDialTimeoutClosesLocalConnection(t *testing.T) {
	tnSetDialTimeout(t, 200*time.Millisecond)
	var hadDeadline atomic.Bool
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if _, ok := ctx.Deadline(); ok {
			hadDeadline.Store(true)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	ln, err := startTunnelWithDialer(ctx, dial, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, nil)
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
	_, closed, rerr := tnReadEnd(c, 5*time.Second)
	elapsed := time.Since(start)
	if !closed {
		t.Fatalf("lokale Verbindung nach %v noch offen (Frist wirkt nicht): %v", elapsed, rerr)
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("lokale Verbindung schon nach %v zu, Frist war 200 ms", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("lokale Verbindung erst nach %v zu, Frist war 200 ms", elapsed)
	}
	if !hadDeadline.Load() {
		t.Fatal("der Dialer bekam keinen Kontext mit Frist")
	}
}

// TestTunnelDialErrorClosesLocalConnectionImmediately prüft: Scheitert der
// Kanal-Aufbau sofort (Server lehnt ab, Ziel-Port zu), wird die lokale
// Verbindung ohne Warten beendet; der Browser sieht sofort einen Fehler.
func TestTunnelDialErrorClosesLocalConnectionImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	ln, err := startTunnelWithDialer(ctx, func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("ssh: rejected: connect failed (Connection refused)")
	}, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, nil)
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
	if _, closed, rerr := tnReadEnd(c, 3*time.Second); !closed || time.Since(start) > 2*time.Second {
		t.Fatalf("lokale Verbindung nicht sofort beendet: beendet=%v nach %v (%v)", closed, time.Since(start), rerr)
	}
}

// tnTempErr ist ein vorübergehender Accept-Fehler (wie EMFILE: zu viele
// offene Dateien).
type tnTempErr struct{}

func (tnTempErr) Error() string   { return "accept tcp: too many open files" }
func (tnTempErr) Timeout() bool   { return false }
func (tnTempErr) Temporary() bool { return true }

// tnFlakyListener liefert zuerst n vorübergehende Fehler, danach echte
// Verbindungen; n < 0 = nie eine Verbindung, immer Fehler. calls zählt die
// Accept-Aufrufe.
type tnFlakyListener struct {
	net.Listener
	left  atomic.Int32
	calls atomic.Int32
}

func (l *tnFlakyListener) Accept() (net.Conn, error) {
	l.calls.Add(1)
	if v := l.left.Load(); v < 0 {
		return nil, tnTempErr{}
	}
	if l.left.Add(-1) >= 0 {
		return nil, tnTempErr{}
	}
	return l.Listener.Accept()
}

// tnNewForwarder baut einen Weiterleiter ohne echten Listener (für acceptLoop-Tests).
//
// @param ctx - Kontext
// @param dial - Kanal-Öffner
// @param logger - Log (nil = keins)
// @return *tunnelForwarder - Weiterleiter
// @date   2026-12-18 14:35
func tnNewForwarder(ctx context.Context, dial tunnelDialFunc, logger *Logger) *tunnelForwarder {
	return &tunnelForwarder{
		ctx: ctx, dial: dial, remoteAddr: "127.0.0.1:1", localPort: 1,
		logger: logger, lastLog: make(map[string]time.Time),
	}
}

// TestTunnelAcceptSurvivesTemporaryErrors prüft Fall 7 (erster Teil): Nach 3
// vorübergehenden Accept-Fehlern (EMFILE o. ä.) leitet der Tunnel weiter. Früher
// endete die Schleife beim ersten Fehler, der Tunnel starb still und der Port
// blieb ohne Annahme.
func TestTunnelAcceptSurvivesTemporaryErrors(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer inner.Close()
	l := &tnFlakyListener{Listener: inner}
	l.left.Store(3)

	remote, target := tnTCPPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fw := tnNewForwarder(ctx, func(context.Context, string, string) (net.Conn, error) { return remote, nil }, nil)
	finished := make(chan struct{})
	go func() {
		fw.acceptLoop(l)
		close(finished)
	}()

	c, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("hallo"))
	c.(*net.TCPConn).CloseWrite()
	got, closed, rerr := tnReadEnd(target, 5*time.Second)
	if got != "hallo" || !closed {
		t.Fatalf("nach Accept-Fehlern keine Weiterleitung: %q beendet=%v err=%v", got, closed, rerr)
	}
	if n := l.calls.Load(); n < 4 {
		t.Fatalf("nur %d Accept-Aufrufe, erwartet mindestens 4 (3 Fehler + 1 Erfolg)", n)
	}
	cancel()
	inner.Close()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("acceptLoop endet nicht nach ctx-Ende")
	}
}

// TestTunnelAcceptErrorsBackOffAndLogOnce prüft Fall 7 (zweiter Teil): Bei
// Dauerfehlern dreht die Schleife nicht heiß (Wartezeit wächst), schreibt
// höchstens eine Logzeile und endet sofort, wenn der Kontext endet.
func TestTunnelAcceptErrorsBackOffAndLogOnce(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer inner.Close()
	l := &tnFlakyListener{Listener: inner}
	l.left.Store(-1) // immer Fehler

	logger, logPath := tnNewLogger(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fw := tnNewForwarder(ctx, nil, logger)
	finished := make(chan struct{})
	go func() {
		fw.acceptLoop(l)
		close(finished)
	}()

	time.Sleep(400 * time.Millisecond)
	calls := l.calls.Load()
	// Wartezeiten 5, 10, 20, 40, 80, 160 ms: in 400 ms sind es etwa 7 Aufrufe.
	// Ohne Wartezeit wären es Millionen.
	if calls < 3 || calls > 40 {
		t.Fatalf("%d Accept-Aufrufe in 400 ms: Wartezeit zwischen den Versuchen fehlt oder Schleife steht", calls)
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("acceptLoop endet nicht nach ctx-Ende")
	}
	lines := tnLogLines(t, logPath)
	if len(lines) != 1 {
		t.Fatalf("%d Logzeilen für Dauerfehler, erwartet genau 1: %q", len(lines), lines)
	}
}

// TestTunnelAcceptLoopEndsOnClosedListener prüft: Wird der Listener
// geschlossen (Trennen), endet acceptLoop sofort und ohne Logzeile; das ist
// kein Fehler, der wiederholt würde.
func TestTunnelAcceptLoopEndsOnClosedListener(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	logger, logPath := tnNewLogger(t)
	fw := tnNewForwarder(context.Background(), nil, logger)
	finished := make(chan struct{})
	go func() {
		fw.acceptLoop(inner)
		close(finished)
	}()
	time.Sleep(50 * time.Millisecond)
	inner.Close()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("acceptLoop endet nicht nach Schließen des Listeners")
	}
	if lines := tnLogLines(t, logPath); len(lines) != 0 {
		t.Fatalf("Schließen des Listeners ist kein Fehler, aber Log: %q", lines)
	}
}

// TestTunnelNextAcceptDelaySequence prüft Fall 7 (dritter Teil): Die Folge
// der Wartezeiten ist 5 ms, 10 ms, 20 ms ... und wächst höchstens bis 1 s.
// Randfälle: 0 und negative Werte beginnen neu bei 5 ms, ein Wert über der
// Obergrenze fällt auf 1 s zurück, die Obergrenze bleibt stabil.
func TestTunnelNextAcceptDelaySequence(t *testing.T) {
	want := []time.Duration{
		5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond,
		40 * time.Millisecond, 80 * time.Millisecond, 160 * time.Millisecond,
		320 * time.Millisecond, 640 * time.Millisecond, time.Second, time.Second, time.Second,
	}
	var d time.Duration
	for i, w := range want {
		d = nextAcceptDelay(d)
		if d != w {
			t.Fatalf("Schritt %d: %v, erwartet %v", i+1, d, w)
		}
	}
	if got := nextAcceptDelay(-time.Hour); got != 5*time.Millisecond {
		t.Fatalf("negativer Wert: %v, erwartet 5ms", got)
	}
	if got := nextAcceptDelay(time.Hour); got != time.Second {
		t.Fatalf("riesiger Wert: %v, erwartet höchstens 1s", got)
	}
	// Nie über der Obergrenze, egal wie oft
	d = 0
	for i := 0; i < 100; i++ {
		d = nextAcceptDelay(d)
		if d > time.Second || d <= 0 {
			t.Fatalf("Wartezeit %v außerhalb von (0, 1s]", d)
		}
	}
}

// TestTunnelNoGoroutineLeakAfterManyConnections prüft Fall 8: Nach 50
// vollständigen Verbindungen, 10 abgebrochenen (RST mitten im Transfer) und
// dem Ende des Kontexts sind alle Goroutinen des Tunnels wieder weg. Ein Leck
// pro Verbindung würde bei einem Browser mit vielen Keep-Alive-Verbindungen
// den Speicher füllen.
func TestTunnelNoGoroutineLeakAfterManyConnections(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Echo-Server: spiegelt, gibt das Ende weiter, räumt selbst auf
	var echoWG sync.WaitGroup
	echoWG.Add(1)
	go func() {
		defer echoWG.Done()
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			echoWG.Add(1)
			go func() {
				defer echoWG.Done()
				defer c.Close()
				io.Copy(c, c)
				c.(*net.TCPConn).CloseWrite()
				io.Copy(io.Discard, c)
			}()
		}
	}()

	runtime.GC()
	time.Sleep(100 * time.Millisecond)
	base := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	port := tnFreePort(t)
	var d net.Dialer
	ln, err := startTunnelWithDialer(ctx, func(dctx context.Context, _, _ string) (net.Conn, error) {
		return d.DialContext(dctx, "tcp", echo.Addr().String())
	}, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			c.Write([]byte("ping"))
			c.(*net.TCPConn).CloseWrite()
			if got, _, _ := tnReadEnd(c, 5*time.Second); got != "ping" {
				t.Errorf("Echo: %q", got)
			}
		}()
	}
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				t.Error(err)
				return
			}
			c.Write([]byte("abbruch"))
			c.(*net.TCPConn).SetLinger(0)
			c.Close()
		}()
	}
	wg.Wait()

	cancel()
	echo.Close()
	echoWG.Wait()
	ok := tnWaitFor(5*time.Second, func() bool { return runtime.NumGoroutine() <= base })
	if !ok {
		buf := make([]byte, 1<<16)
		n := runtime.Stack(buf, true)
		t.Fatalf("Goroutinen-Leck: %d > Ausgangswert %d\n%s", runtime.NumGoroutine(), base, strings.TrimSpace(string(buf[:n])))
	}
}
