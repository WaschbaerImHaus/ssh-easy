// Paket main - Tests: Exec-Kanal der Direktübertragung (Build 94, T6)
//
// Prüft runDirectSession (filemanager_direct_exec.go) gegen einen winzigen
// In-Prozess-SSH-Server auf 127.0.0.1 (dxStartSSH): Ausgabe, stdin, Exit-Code
// und Signal, Esc (TERM, dann KILL nach directTermGrace), Agent-Weiterleitung
// (einmal je Verbindung) und die Meldung onEnd (genau einmal, erst nach dem
// Ende des Kanals).
//
// @author Kurt Ingwer
// @date   2026-12-08 13:05
package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// dxEndCounter zählt die Aufrufe von onEnd und merkt den ersten Zeitpunkt.
type dxEndCounter struct {
	n    atomic.Int32
	mu   sync.Mutex
	when time.Time
}

// fn liefert die Funktion für directRunOptions.onEnd.
func (c *dxEndCounter) fn() func() {
	return func() {
		if c.n.Add(1) == 1 {
			c.mu.Lock()
			c.when = time.Now()
			c.mu.Unlock()
		}
	}
}

// TestDirectSessionSuccess prüft den Normalfall: Der Befehl bekommt genau den
// festen Text, stdin kommt vollständig an (auch groß), stdout und stderr
// werden getrennt aufgefangen, Exit 0 ist nil und onEnd kommt genau einmal.
func TestDirectSessionSuccess(t *testing.T) {
	var gotCmd atomic.Value
	var gotIn atomic.Value
	srv := dxStartSSH(t, func(e *dxExec) {
		gotCmd.Store(e.command)
		gotIn.Store(string(dxReadAll(e.ch)))
		_, _ = e.ch.Write([]byte("ausgabe\n"))
		_, _ = e.ch.Stderr().Write([]byte("hinweis\n"))
		e.exit(0)
	})
	client := srv.client(t)
	input := bytes.Repeat([]byte("zeile\n"), 20000)
	var out bytes.Buffer
	stderr := &cappedBuffer{limit: directMaxStderr}
	end := &dxEndCounter{}
	err := runDirectSession(context.Background(), client, "echo fest", input, directRunOptions{stdout: &out, stderr: stderr, onEnd: end.fn()})
	if err != nil {
		t.Fatalf("Fehler = %v, erwartet nil", err)
	}
	if gotCmd.Load() != "echo fest" {
		t.Errorf("Befehl = %v, erwartet den festen Text", gotCmd.Load())
	}
	if got, _ := gotIn.Load().(string); got != string(input) {
		t.Errorf("stdin: %d Bytes angekommen, erwartet %d", len(got), len(input))
	}
	if out.String() != "ausgabe\n" || stderr.String() != "hinweis\n" {
		t.Errorf("stdout/stderr = %q/%q", out.String(), stderr.String())
	}
	dxWait(t, "onEnd", func() bool { return end.n.Load() >= 1 })
	time.Sleep(30 * time.Millisecond)
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd = %d-mal, erwartet genau 1", n)
	}
}

// TestDirectSessionNilOutputsAndInput prüft Randfälle: ohne stdout, stderr,
// onEnd und mit leerem stdin läuft der Befehl trotzdem durch (nichts wird
// blockiert, weil niemand liest).
func TestDirectSessionNilOutputsAndInput(t *testing.T) {
	srv := dxStartSSH(t, func(e *dxExec) {
		_, _ = e.ch.Write(bytes.Repeat([]byte("x"), 1<<20))
		_, _ = e.ch.Stderr().Write(bytes.Repeat([]byte("y"), 1<<20))
		e.exit(0)
	})
	err := runDirectSession(context.Background(), srv.client(t), "x", nil, directRunOptions{})
	if err != nil {
		t.Errorf("Fehler = %v, erwartet nil", err)
	}
}

// TestDirectSessionExitStatusAndSignal prüft die Fehlerart: Exit-Code ≠ 0 und
// Signal-Ende kommen als *ssh.ExitError an (Code bzw. Signalname), Stderr
// allein ist nie ein Fehler.
func TestDirectSessionExitStatusAndSignal(t *testing.T) {
	var mode atomic.Int32
	srv := dxStartSSH(t, func(e *dxExec) {
		_, _ = e.ch.Stderr().Write([]byte("rsync: Warnung\n"))
		switch mode.Load() {
		case 0:
			e.exit(23)
		case 1:
			e.exitSignal("KILL")
		default:
			e.exit(0)
		}
	})
	client := srv.client(t)
	err := runDirectSession(context.Background(), client, "x", nil, directRunOptions{})
	var exitErr *ssh.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitStatus() != 23 || exitErr.Signal() != "" {
		t.Errorf("Exit 23: Fehler = %v, erwartet *ssh.ExitError mit Code 23", err)
	}
	mode.Store(1)
	err = runDirectSession(context.Background(), client, "x", nil, directRunOptions{})
	if !errors.As(err, &exitErr) || exitErr.Signal() != "KILL" {
		t.Errorf("Signal: Fehler = %v, erwartet *ssh.ExitError mit Signal KILL", err)
	}
	mode.Store(2)
	if err := runDirectSession(context.Background(), client, "x", nil, directRunOptions{}); err != nil {
		t.Errorf("Exit 0 mit stderr: Fehler = %v, erwartet nil", err)
	}
}

// TestDirectSessionStderrIsCapped prüft die Kappung: Ein Server, der mehr
// stderr schickt als directMaxStderr, füllt nie mehr Speicher als das Limit
// (nicht vertrauenswürdig); der Lauf endet trotzdem normal.
func TestDirectSessionStderrIsCapped(t *testing.T) {
	srv := dxStartSSH(t, func(e *dxExec) {
		_, _ = e.ch.Stderr().Write(bytes.Repeat([]byte("e"), 1<<20))
		e.exit(0)
	})
	stderr := &cappedBuffer{limit: directMaxStderr}
	if err := runDirectSession(context.Background(), srv.client(t), "x", nil, directRunOptions{stderr: stderr}); err != nil {
		t.Fatalf("Fehler = %v", err)
	}
	if got := len(stderr.String()); got != directMaxStderr {
		t.Errorf("gespeichert: %d Bytes, erwartet genau %d (Kappung)", got, directMaxStderr)
	}
}

// dxSetGrace verkürzt directTermGrace (150 ms) und stellt den Wert am
// Testende wieder her. Früher wurde der Wert nur EINMAL gesetzt und nie
// zurückgeschrieben (sync.Once), weil runDirectSession ihn in einer
// Hintergrund-Goroutine nach Esc las und -race das Zurückschreiben meldete.
// Seit dem Fix 2026-12-08 liest runDirectSession ihn synchron vor dem Start
// (die Frist der Wiederholung steckt in einem Wert signalRepeat), die
// Hintergrund-Goroutine liest ihn nicht mehr.
func dxSetGrace(t *testing.T) {
	t.Helper()
	old := directTermGrace
	directTermGrace = 150 * time.Millisecond
	t.Cleanup(func() { directTermGrace = old })
}

// TestDirectSessionEscTermThenKill prüft Esc bei einem Befehl, der TERM
// ignoriert: Der Aufruf kehrt sofort mit der Abbruchursache zurück, an den
// Befehl geht zuerst TERM, nach directTermGrace KILL und dann das Schließen
// des Kanals; erst danach kommt onEnd (genau einmal).
func TestDirectSessionEscTermThenKill(t *testing.T) {
	dxSetGrace(t)
	var seen []string
	var seenMu sync.Mutex
	started := make(chan struct{})
	srv := dxStartSSH(t, func(e *dxExec) {
		close(started)
		deadline := time.After(10 * time.Second)
		for {
			select {
			case s := <-e.signals:
				seenMu.Lock()
				seen = append(seen, s)
				seenMu.Unlock()
				if s == "KILL" {
					// Wie ein echter Prozess: KILL beendet ihn
					e.exitSignal("KILL")
					return
				}
			case <-e.gone:
				return
			case <-deadline:
				return
			}
		}
	})
	client := srv.client(t)
	ctx, cancel := context.WithCancel(context.Background())
	end := &dxEndCounter{}
	res := make(chan error, 1)
	go func() {
		res <- runDirectSession(ctx, client, "x", nil, directRunOptions{onEnd: end.fn()})
	}()
	<-started
	begin := time.Now()
	cancel()
	select {
	case err := <-res:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Fehler = %v, erwartet context.Canceled", err)
		}
		if d := time.Since(begin); d > 100*time.Millisecond {
			t.Errorf("Esc wartete %v, erwartet sofortige Rückkehr", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runDirectSession kehrt nach Esc nicht zurück")
	}
	if end.n.Load() != 0 {
		t.Errorf("onEnd schon vor dem Ende des Kanals gerufen")
	}
	dxWait(t, "TERM und KILL angekommen", func() bool {
		seenMu.Lock()
		defer seenMu.Unlock()
		return len(seen) >= 2
	})
	seenMu.Lock()
	order := strings.Join(seen, ",")
	seenMu.Unlock()
	if order != "TERM,KILL" {
		t.Errorf("Signale = %s, erwartet TERM,KILL", order)
	}
	dxWait(t, "onEnd nach dem Schließen", func() bool { return end.n.Load() >= 1 })
	end.mu.Lock()
	if end.when.Sub(begin) < 120*time.Millisecond {
		t.Errorf("onEnd nach %v, erwartet erst nach directTermGrace", end.when.Sub(begin))
	}
	end.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd = %d-mal, erwartet genau 1", n)
	}
}

// TestDirectSessionEscTermIsEnough prüft: Beendet sich der Befehl auf TERM
// von selbst (rsync räumt seine Temp-Dateien auf), folgt KEIN KILL, und onEnd
// kommt sofort nach dem Ende.
func TestDirectSessionEscTermIsEnough(t *testing.T) {
	dxSetGrace(t)
	var seen []string
	var seenMu sync.Mutex
	started := make(chan struct{})
	srv := dxStartSSH(t, func(e *dxExec) {
		close(started)
		select {
		case s := <-e.signals:
			seenMu.Lock()
			seen = append(seen, s)
			seenMu.Unlock()
			e.exitSignal(s)
		case <-e.gone:
		}
	})
	client := srv.client(t)
	ctx, cancel := context.WithCancel(context.Background())
	end := &dxEndCounter{}
	res := make(chan error, 1)
	go func() { res <- runDirectSession(ctx, client, "x", nil, directRunOptions{onEnd: end.fn()}) }()
	<-started
	cancel()
	<-res
	dxWait(t, "onEnd", func() bool { return end.n.Load() >= 1 })
	time.Sleep(500 * time.Millisecond)
	seenMu.Lock()
	defer seenMu.Unlock()
	if strings.Join(seen, ",") != "TERM" {
		t.Errorf("Signale = %v, erwartet nur TERM", seen)
	}
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd = %d-mal, erwartet genau 1", n)
	}
}

// TestDirectSessionCancelledBeforeStart prüft Esc vor dem Start: Es wird
// nichts gestartet (kein Exec auf dem Server), die Ursache kommt zurück und
// onEnd genau einmal.
func TestDirectSessionCancelledBeforeStart(t *testing.T) {
	srv := dxStartSSH(t, func(e *dxExec) { e.exit(0) })
	client := srv.client(t)
	cause := errors.New("eigene Ursache")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	end := &dxEndCounter{}
	err := runDirectSession(ctx, client, "x", nil, directRunOptions{onEnd: end.fn()})
	if !errors.Is(err, cause) {
		t.Errorf("Fehler = %v, erwartet die Abbruchursache", err)
	}
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd = %d-mal, erwartet genau 1", n)
	}
	time.Sleep(50 * time.Millisecond)
	if n := srv.execs.Load(); n != 0 {
		t.Errorf("Exec-Aufrufe = %d, erwartet 0", n)
	}
}

// TestDirectSessionDeadlineCause prüft, dass bei einer Frist
// context.DeadlineExceeded zurückkommt (die Vorprüfung unterscheidet Frist und
// Esc).
func TestDirectSessionDeadlineCause(t *testing.T) {
	dxSetGrace(t)
	srv := dxStartSSH(t, func(e *dxExec) {
		select {
		case <-e.signals:
		case <-e.gone:
		case <-time.After(5 * time.Second):
		}
		e.exit(0)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := runDirectSession(ctx, srv.client(t), "x", nil, directRunOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Fehler = %v, erwartet context.DeadlineExceeded", err)
	}
}

// TestDirectSessionClosedConnection prüft: Ist die Verbindung schon zu, kommt
// ein Fehler (kein Hängen, kein Absturz) und onEnd trotzdem genau einmal.
func TestDirectSessionClosedConnection(t *testing.T) {
	srv := dxStartSSH(t, func(e *dxExec) { e.exit(0) })
	client := srv.client(t)
	_ = client.Close()
	end := &dxEndCounter{}
	err := runDirectSession(context.Background(), client, "x", nil, directRunOptions{onEnd: end.fn()})
	if err == nil {
		t.Errorf("Fehler = nil, erwartet einen Fehler bei geschlossener Verbindung")
	}
	dxWait(t, "onEnd", func() bool { return end.n.Load() >= 1 })
	time.Sleep(30 * time.Millisecond)
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd = %d-mal, erwartet genau 1", n)
	}
}

// TestDirectSessionAgentForwardedOncePerConnection prüft die Weiterleitung
// des eingeschränkten Agenten: sshd bekommt die Anfrage nur beim ERSTEN Befehl
// einer Verbindung (genau eine auth-agent-req), spätere Befehle derselben
// Verbindung laufen mit neuer Freigabe ohne neue Anfrage.
func TestDirectSessionAgentForwardedOncePerConnection(t *testing.T) {
	srv := dxStartSSH(t, func(e *dxExec) { e.exit(0) })
	client := srv.client(t)
	target := b94TargetFor(t, "10.0.0.2", 22, b94Signer(t).PublicKey())
	for i := 0; i < 3; i++ {
		ra, err := NewRestrictedAgent(target, RestrictedAgentOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := runDirectSession(context.Background(), client, "x", nil, directRunOptions{agent: ra}); err != nil {
			t.Fatalf("Lauf %d: Fehler = %v", i, err)
		}
		ra.Close()
	}
	if n := srv.agentReqs.Load(); n != 1 {
		t.Errorf("auth-agent-req = %d, erwartet genau 1 je Verbindung", n)
	}
	if n := srv.execs.Load(); n != 3 {
		t.Errorf("Exec-Aufrufe = %d, erwartet 3", n)
	}
}

// TestDirectSessionAgentDenied prüft: Lehnt sshd die Weiterleitung ab, kommt
// ErrAgentForwardingDenied, der Befehl wird NIE gestartet (kein Exec), die
// Freigabe ist beendet und onEnd kommt genau einmal.
func TestDirectSessionAgentDenied(t *testing.T) {
	srv := dxStartSSH(t, func(e *dxExec) { e.exit(0) })
	srv.agentAllow.Store(false)
	target := b94TargetFor(t, "10.0.0.2", 22, b94Signer(t).PublicKey())
	ra, err := NewRestrictedAgent(target, RestrictedAgentOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ra.Close()
	end := &dxEndCounter{}
	err = runDirectSession(context.Background(), srv.client(t), "x", nil, directRunOptions{agent: ra, onEnd: end.fn()})
	if !errors.Is(err, ErrAgentForwardingDenied) {
		t.Errorf("Fehler = %v, erwartet ErrAgentForwardingDenied", err)
	}
	if n := srv.execs.Load(); n != 0 {
		t.Errorf("Exec-Aufrufe = %d, erwartet 0 (nach Ablehnung nie starten)", n)
	}
	if !ra.Closed() {
		t.Errorf("Freigabe nach Ablehnung noch offen")
	}
	dxWait(t, "onEnd", func() bool { return end.n.Load() >= 1 })
}

// TestDirectSessionAgentClosedOrBusy prüft die Randfälle der Freigabe: Eine
// schon geschlossene Freigabe ergibt ErrRestrictedAgentClosed, eine zweite
// Nutzung derselben Freigabe ErrAgentGrantBusy - beide ohne den Befehl zu
// starten.
func TestDirectSessionAgentClosedOrBusy(t *testing.T) {
	srv := dxStartSSH(t, func(e *dxExec) { e.exit(0) })
	client := srv.client(t)
	target := b94TargetFor(t, "10.0.0.2", 22, b94Signer(t).PublicKey())

	closed, err := NewRestrictedAgent(target, RestrictedAgentOptions{})
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if err := runDirectSession(context.Background(), client, "x", nil, directRunOptions{agent: closed}); !errors.Is(err, ErrRestrictedAgentClosed) {
		t.Errorf("geschlossene Freigabe: Fehler = %v, erwartet ErrRestrictedAgentClosed", err)
	}

	used, err := NewRestrictedAgent(target, RestrictedAgentOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer used.Close()
	if err := runDirectSession(context.Background(), client, "x", nil, directRunOptions{agent: used}); err != nil {
		t.Fatalf("erste Nutzung: Fehler = %v", err)
	}
	if err := runDirectSession(context.Background(), client, "x", nil, directRunOptions{agent: used}); !errors.Is(err, ErrAgentGrantBusy) {
		t.Errorf("zweite Nutzung: Fehler = %v, erwartet ErrAgentGrantBusy", err)
	}
	if n := srv.execs.Load(); n != 1 {
		t.Errorf("Exec-Aufrufe = %d, erwartet 1", n)
	}
}

// TestDirectSessionRsyncOutputLive prüft die Verdrahtung von rsyncOutput mit
// dem echten Kanal: Namen (\n) und Fortschritt (\r) kommen in beliebig
// zerstückelten Stücken an und lösen die Rückrufe in der richtigen
// Reihenfolge aus.
func TestDirectSessionRsyncOutputLive(t *testing.T) {
	srv := dxStartSSH(t, func(e *dxExec) {
		for _, piece := range []string{"projekt/ma", "in.go\n", "         12", "  50%    1.00MB/s    0:00:01 (xfr#1, to-chk=1/2)\r", "notiz.txt\n", "         27 100%    1.00MB/s    0:00:01 (xfr#2, to-chk=0/2)\r"} {
			_, _ = e.ch.Write([]byte(piece))
			time.Sleep(2 * time.Millisecond)
		}
		e.exit(0)
	})
	ev := &dxRsyncEvents{}
	if err := runDirectSession(context.Background(), srv.client(t), "x", nil, directRunOptions{stdout: ev.out()}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ev.names, "|"); got != "projekt/main.go|notiz.txt" {
		t.Errorf("Namen = %q, erwartet projekt/main.go|notiz.txt", got)
	}
	if got := strings.Join(ev.progress, "|"); got != "12/1|27/2" {
		t.Errorf("Fortschritt = %q, erwartet 12/1|27/2", got)
	}
}

// TestSFTPFSDirectRunWithoutClient prüft den Randfall einer SFTP-Verbindung
// ohne SSH-Client (Fake, getrennt): Es kommt errBulkUnsupported, onEnd genau
// einmal, und die KILL-Prüfung meldet „keine SSH-Verbindung“, statt
// abzustürzen.
func TestSFTPFSDirectRunWithoutClient(t *testing.T) {
	s := &sftpFS{}
	end := &dxEndCounter{}
	err := s.directRun(context.Background(), "x", nil, directRunOptions{onEnd: end.fn()})
	if !errors.Is(err, errBulkUnsupported) {
		t.Errorf("Fehler = %v, erwartet errBulkUnsupported", err)
	}
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd = %d-mal, erwartet 1", n)
	}
	if ok, why := s.directKillProbe(context.Background()); ok || why == "" {
		t.Errorf("directKillProbe = %v/%q, erwartet false mit Grund", ok, why)
	}
}
