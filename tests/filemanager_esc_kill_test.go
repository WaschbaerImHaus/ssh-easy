// Paket main - Tests: Esc/KILL-Wiederholung mit echtem SSH-Server (Build 94,
// Fix 2026-12-08, Review Fund 2 und 3)
//
// Gegenstück zu filemanager_signal_repeat_test.go (repeatSignal als Einheit):
// Hier läuft der ganze Weg gegen die In-Prozess-Server der Tests.
//   - execFixed (rm-Bündel, SFTP-Testserver filemanager_sftpfs_test.go): Esc
//     bei einem Befehl, dessen erstes KILL "verloren" geht (sshd: killpg vor
//     setsid()), und bei einem Server, der nie antwortet und nie endet.
//   - runDirectSession (rsync, dx-Server filemanager_direct_fake_test.go):
//     erstes TERM verloren, TERM ignoriert und erstes KILL verloren, Esc
//     während der Agent-Weiterleitung.
//
// Die Server bekommen dafür Fehlermodi: sftpTestServer.signalFaults (die
// ersten Signale an einen Befehl gehen verloren, mit FAILURE beantwortet
// oder gar nicht) und den rm-Modus sftpBulkHangKillable; dxSSHServer
// .loseSignals (erstes TERM/KILL verloren, FAILURE) und agentGate (die
// Antwort auf auth-agent-req bleibt aus).
//
// Zeitgrenzen sind großzügig; die Tests laufen mit -race und -count=5.
//
// @author Kurt Ingwer
// @date   2026-12-09 01:10
package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestExecFixedEscRepeatsLostKillUntilItEnds prüft Esc beim rm-Bündel (Review
// Fund 2): Der rm-Befehl läuft (der Vorab-Lauf lief normal, der echte hängt und
// führt nichts aus), das ERSTE KILL geht verloren (der Server verwirft es
// und antwortet FAILURE bzw. gar nicht), das zweite beendet ihn. Erwartet:
// mindestens 2 KILL am rm-Kanal (das erste mit want-reply), der Befehl endet
// per exit-signal KILL und NICHT durch Schließen des Kanals (Schließen beendet
// einen Befehl ohne PTY nicht, rm -rf liefe weiter), nichts gelöscht, der Aufruf
// kehrt sofort zurück. Gegenprobe (alter Stand: ein KILL, dann sofort schließen):
// nur 1 KILL, Ende per "closed" - dieser Test wird rot.
func TestExecFixedEscRepeatsLostKillUntilItEnds(t *testing.T) {
	for _, reply := range []bool{true, false} {
		name := "Server antwortet FAILURE"
		if !reply {
			name = "Server antwortet nie"
		}
		t.Run(name, func(t *testing.T) {
			b := newBulkServer(t)
			b.srv.bulkMode.Store(int32(sftpBulkHangKillable))
			b.srv.bulkNormalRuns.Store(1)
			b.srv.signalFaults(bulkRemoveCommand, 1, reply)
			bulkWrite(t, filepath.Join(b.win, "baum", "x.txt"), "x")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan deleteResult, 1)
			go func() {
				res, _, _ := b.deleteNamesErr(t, ctx, "baum")
				done <- res
			}()
			for i := 0; i < 2; i++ {
				select {
				case <-b.srv.bulkStarted:
				case <-time.After(10 * time.Second):
					t.Fatalf("rm wurde nicht gestartet (Start %d von 2)", i+1)
				}
			}
			begin := time.Now()
			cancel()
			select {
			case res := <-done:
				if !res.cancelled || len(res.failures) != 0 {
					t.Errorf("Ergebnis: abgebrochen %v, Fehler %s", res.cancelled, failureErrors(res.failures))
				}
			case <-time.After(5 * time.Second):
				t.Fatal("runDelete hängt nach Esc")
			}
			if d := time.Since(begin); d > time.Second {
				t.Errorf("Rückkehr nach Esc dauerte %v", d)
			}
			if !sftpWaitUntil(10*time.Second, func() bool { return len(b.srv.endedHow()) >= 1 }) {
				t.Fatalf("der rm-Befehl endete nie; Signale %q", b.srv.signalsSeenFor(bulkRemoveCommand))
			}
			if ended := b.srv.endedHow(); len(ended) != 1 || ended[0] != "signal:KILL" {
				t.Errorf("Ende = %q, erwartet [signal:KILL] (nicht durch Schließen des Kanals)", ended)
			}
			recs := b.srv.signalRecordsFor(bulkRemoveCommand)
			if len(recs) < 2 {
				t.Fatalf("%d Signale am rm-Kanal, erwartet mindestens 2 (das erste ging verloren)", len(recs))
			}
			for i, r := range recs {
				if r.signal != "KILL" {
					t.Errorf("Signal %d = %s, erwartet KILL", i+1, r.signal)
				}
			}
			if !recs[0].wantReply {
				t.Error("erstes KILL ohne want-reply")
			}
			if reply && !recs[1].wantReply {
				t.Error("zweites KILL ohne want-reply, obwohl die erste Antwort (FAILURE) schon da war")
			}
			if !reply && recs[1].wantReply {
				t.Error("zweites KILL mit want-reply, obwohl die erste Antwort noch aussteht")
			}
			if !bulkExists(filepath.Join(b.win, "baum", "x.txt")) {
				t.Error("nach Esc gelöscht")
			}
		})
	}
}

// TestExecFixedEscDeadlineClosesChannel prüft die Frist (Review Fund 2): Der
// Server beantwortet kein Signal und beendet den Befehl nie. execFixed sendet
// KILL weiter, bis bulkKillRetryWait(bulkKillProbeWait) = 2 * bulkKillProbeWait
// abgelaufen ist, und schließt dann den Kanal - nicht sofort (sonst ginge ein
// verlorenes KILL unter) und nicht nie (Kanal, Goroutine und Befehl blieben
// liegen). bulkKillProbeWait wird auf 0,3 s verkürzt (Frist 0,6 s); der Test
// wartet auf die Hintergrund-Goroutine (bulkSetup), bevor der Wert
// zurückgesetzt wird. Auch Esc selbst kehrt sofort zurück.
func TestExecFixedEscDeadlineClosesChannel(t *testing.T) {
	b := newBulkServer(t)
	bulkKillProbeWait = 300 * time.Millisecond
	b.srv.bulkMode.Store(int32(sftpBulkHang))
	b.srv.bulkNormalRuns.Store(1)
	bulkWrite(t, filepath.Join(b.win, "baum", "x.txt"), "x")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan deleteResult, 1)
	go func() {
		res, _, _ := b.deleteNamesErr(t, ctx, "baum")
		done <- res
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-b.srv.bulkStarted:
		case <-time.After(10 * time.Second):
			t.Fatalf("rm wurde nicht gestartet (Start %d von 2)", i+1)
		}
	}
	// Der Vorab-Lauf hat seinen Kanal schon geschlossen; gezählt wird der zweite
	before := len(b.srv.closedTimes(bulkRemoveCommand))
	begin := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runDelete hängt nach Esc")
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Rückkehr nach Esc dauerte %v", d)
	}
	if !sftpWaitUntil(10*time.Second, func() bool { return len(b.srv.closedTimes(bulkRemoveCommand)) > before }) {
		t.Fatal("der rm-Kanal wurde nie geschlossen (Frist nicht beachtet)")
	}
	closed := b.srv.closedTimes(bulkRemoveCommand)[before].Sub(begin)
	if closed < 500*time.Millisecond || closed > 3*time.Second {
		t.Errorf("Kanal nach %v geschlossen, erwartet rund 0,6 s (2 * bulkKillProbeWait)", closed)
	}
	recs := b.srv.signalRecordsFor(bulkRemoveCommand)
	if len(recs) < 3 || len(recs) > 4 {
		t.Errorf("%d KILL bis zur Frist, erwartet 3 bis 4 (0, 0,1, 0,3 s; ohne Antwort ohne want-reply)", len(recs))
	}
	for i, r := range recs {
		if r.signal != "KILL" || (i > 0 && r.wantReply) {
			t.Errorf("Signal %d = %+v, erwartet KILL (Folgesignale ohne want-reply)", i+1, r)
		}
	}
	if ended := b.srv.endedHow(); len(ended) != 0 {
		t.Errorf("Ende %q, erwartet keines (der Server beendet nie)", ended)
	}
	if !bulkExists(filepath.Join(b.win, "baum", "x.txt")) {
		t.Error("nach Esc gelöscht")
	}
}

// TestExecFixedEscWhileOpeningNeverRuns prüft Esc, während der Kanal noch
// geöffnet wird (der Server beantwortet die Kanal-Anfrage lange nicht):
// execFixed kehrt sofort mit context.Canceled zurück. Wird der Kanal
// später doch angenommen, wird der Befehl NIE gestartet (kein exec am Server):
// execFixed prüft aborted unter der Sperre unmittelbar vor Run. Ohne diese
// Prüfung liefe rm -rf los, nachdem die Oberfläche "abgebrochen" gemeldet hat;
// das einzige KILL käme vor dem Start des Befehls an.
func TestExecFixedEscWhileOpeningNeverRuns(t *testing.T) {
	b := newBulkServer(t)
	b.srv.hangOpens.Store(true)
	opens := b.srv.sessionOpens.Load()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res := make(chan error, 1)
	go func() { res <- b.fsys.execFixed(ctx, bulkRemoveCommand, []byte("x"), nil) }()
	if !sftpWaitUntil(5*time.Second, func() bool { return b.srv.sessionOpens.Load() > opens }) {
		t.Fatal("der Kanal wurde nie angefragt")
	}
	cancel()
	select {
	case err := <-res:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Fehler = %v, erwartet context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("execFixed kehrt nach Esc nicht zurück (wartet auf das Öffnen des Kanals)")
	}
	if n := b.srv.acceptHeld(); n != 1 {
		t.Fatalf("%d zurückgehaltene Kanäle angenommen, erwartet 1", n)
	}
	// Der Kanal wird geschlossen, ohne dass ein Befehl ankam
	if !sftpWaitUntil(5*time.Second, func() bool { return len(b.srv.closedTimes("")) >= 1 }) {
		t.Error("der nachträglich angenommene Kanal wurde nicht geschlossen")
	}
	time.Sleep(200 * time.Millisecond)
	select {
	case cmd := <-b.srv.execSeen:
		t.Errorf("Befehl %q nach Esc gestartet", cmd)
	default:
	}
	if got := b.srv.bulkRunsOf(""); len(got) != 0 {
		t.Errorf("%d rm-/mkdir-Läufe am Server, erwartet 0", len(got))
	}
}

// dxRecorder merkt, wie ein Befehl des dx-Servers endete (threadsicher).
type dxRecorder struct {
	mu    sync.Mutex
	ended []string
}

// add merkt ein Ende.
func (r *dxRecorder) add(how string) {
	r.mu.Lock()
	r.ended = append(r.ended, how)
	r.mu.Unlock()
}

// list liefert eine Kopie.
func (r *dxRecorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ended...)
}

// dxEscSession startet runDirectSession gegen den Server (handler siehe
// dxStartSSH), wartet auf den Start des Befehls und löst Esc aus. Liefert die
// Zeit von Esc bis zur Rückkehr, den Fehler und den onEnd-Zähler.
func dxEscSession(t *testing.T, srv *dxSSHServer, started <-chan struct{}) (time.Time, *dxEndCounter, error) {
	t.Helper()
	client := srv.client(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	end := &dxEndCounter{}
	res := make(chan error, 1)
	go func() { res <- runDirectSession(ctx, client, "x", nil, directRunOptions{onEnd: end.fn()}) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Befehl nicht gestartet")
	}
	begin := time.Now()
	cancel()
	var err error
	select {
	case err = <-res:
	case <-time.After(2 * time.Second):
		t.Fatal("runDirectSession kehrt nach Esc nicht zurück")
	}
	return begin, end, err
}

// TestDirectSessionEscFirstTermLostRepeatsTerm prüft Esc, wenn das erste TERM
// verloren geht (sshd: killpg vor setsid(), Antwort FAILURE): TERM wird nach
// kurzer Pause erneut gesendet (genau "TERM,TERM"), rsync endet auf das zweite
// (er räumt seine Temp-Dateien selbst auf), KEIN KILL, und das Ende kommt
// deutlich vor directTermGrace (hier 3 s, Ende nach etwa 0,1 s). Früher ging das
// verlorene TERM unter, und erst KILL nach der Frist beendete rsync ohne
// Aufräumen. onEnd kommt genau einmal.
func TestDirectSessionEscFirstTermLostRepeatsTerm(t *testing.T) {
	old := directTermGrace
	directTermGrace = 3 * time.Second
	defer func() { directTermGrace = old }()
	rec := &dxRecorder{}
	started := make(chan struct{})
	srv := dxStartSSH(t, func(e *dxExec) {
		close(started)
		select {
		case s := <-e.signals:
			rec.add("signal:" + s)
			e.exitSignal(s)
		case <-e.gone:
			rec.add("closed")
		}
	})
	srv.loseSignals("TERM", 1)
	begin, end, err := dxEscSession(t, srv, started)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Fehler = %v, erwartet context.Canceled", err)
	}
	dxWait(t, "onEnd", func() bool { return end.n.Load() >= 1 })
	end.mu.Lock()
	took := end.when.Sub(begin)
	end.mu.Unlock()
	if took > 1500*time.Millisecond {
		t.Errorf("Ende nach %v, erwartet deutlich vor directTermGrace (3 s)", took)
	}
	// Länger warten als jede Pause: nach dem Ende darf nichts mehr kommen
	time.Sleep(500 * time.Millisecond)
	if got := srv.signalNames(); got != "TERM,TERM" {
		t.Errorf("Signale = %q, erwartet genau \"TERM,TERM\" (kein KILL)", got)
	}
	log := srv.signalLog()
	if len(log) == 2 && (!log[0].lost || !log[0].wantReply || log[1].lost || !log[1].wantReply) {
		t.Errorf("Signal-Log %+v, erwartet: erstes verloren mit want-reply, zweites zugestellt mit want-reply", log)
	}
	if got := rec.list(); len(got) != 1 || got[0] != "signal:TERM" {
		t.Errorf("Ende = %q, erwartet [signal:TERM]", got)
	}
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd %d Mal, erwartet genau 1", n)
	}
}

// TestDirectSessionEscTermIgnoredFirstKillLost prüft die zweite Stufe: rsync
// ignoriert TERM (festhängend), nach directTermGrace folgt KILL, das erste KILL
// geht verloren (FAILURE), das zweite beendet. Erwartet: "TERM,KILL,KILL" (TERM
// wird nach bestätigter Zustellung nicht wiederholt), Ende per exit-signal
// KILL und nicht durch Schließen, frühestens nach der Frist, onEnd genau
// einmal und erst nach dem Ende.
func TestDirectSessionEscTermIgnoredFirstKillLost(t *testing.T) {
	dxSetGrace(t)
	rec := &dxRecorder{}
	started := make(chan struct{})
	srv := dxStartSSH(t, func(e *dxExec) {
		close(started)
		for {
			select {
			case s := <-e.signals:
				if s == "KILL" {
					rec.add("signal:KILL")
					e.exitSignal("KILL")
					return
				}
				// TERM wird ignoriert
			case <-e.gone:
				rec.add("closed")
				return
			}
		}
	})
	srv.loseSignals("KILL", 1)
	begin, end, err := dxEscSession(t, srv, started)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Fehler = %v, erwartet context.Canceled", err)
	}
	dxWait(t, "onEnd", func() bool { return end.n.Load() >= 1 })
	end.mu.Lock()
	took := end.when.Sub(begin)
	end.mu.Unlock()
	if took < directTermGrace || took > 5*time.Second {
		t.Errorf("Ende nach %v, erwartet nach der Frist (%v) und weit unter 5 s", took, directTermGrace)
	}
	time.Sleep(500 * time.Millisecond)
	if got := srv.signalNames(); !strings.HasPrefix(got, "TERM,KILL,KILL") {
		t.Errorf("Signale = %q, erwartet \"TERM,KILL,KILL\" (TERM einmal, das erste KILL verloren)", got)
	}
	if got := strings.Count(srv.signalNames(), "TERM"); got != 1 {
		t.Errorf("%d TERM, erwartet 1 (nach bestätigter Zustellung nicht wiederholen)", got)
	}
	if got := rec.list(); len(got) != 1 || got[0] != "signal:KILL" {
		t.Errorf("Ende = %q, erwartet [signal:KILL] (nicht durch Schließen des Kanals)", got)
	}
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd %d Mal, erwartet genau 1", n)
	}
}

// TestDirectSessionEscDuringAgentRequestNeverStarts prüft Esc, während der
// Agent weitergereicht wird (die Antwort des Servers auf auth-agent-req bleibt
// aus; ForwardRestrictedAgent ist eine Rundreise): runDirectSession kehrt
// sofort mit context.Canceled zurück; nachdem die Antwort doch kommt, wird der
// Befehl NIE gestartet (0 Exec-Aufrufe) - früher lief rsync dann trotzdem los
// und sein einziges KILL konnte vor setsid() verloren gehen. onEnd kommt genau
// einmal, und zwar erst, wenn die Weiterleitung zurück ist.
func TestDirectSessionEscDuringAgentRequestNeverStarts(t *testing.T) {
	dxSetGrace(t)
	srv := dxStartSSH(t, func(e *dxExec) {
		<-e.gone
	})
	srv.agentGate = make(chan struct{})
	srv.agentSeen = make(chan struct{})
	var gateOnce sync.Once
	openGate := func() { gateOnce.Do(func() { close(srv.agentGate) }) }
	// Läuft VOR dem Schließen des Servers (später angemeldet): sonst wartete es
	// auf die gesperrte Anfrage
	t.Cleanup(openGate)
	client := srv.client(t)
	target := b94TargetFor(t, "10.0.0.2", 22, b94Signer(t).PublicKey())
	ra, err := NewRestrictedAgent(target, RestrictedAgentOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ra.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	end := &dxEndCounter{}
	res := make(chan error, 1)
	go func() {
		res <- runDirectSession(ctx, client, "rsync", nil, directRunOptions{agent: ra, onEnd: end.fn()})
	}()
	select {
	case <-srv.agentSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("keine auth-agent-req angekommen")
	}
	cancel()
	select {
	case err := <-res:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Fehler = %v, erwartet context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runDirectSession wartet nach Esc auf die Weiterleitung")
	}
	if n := end.n.Load(); n != 0 {
		t.Errorf("onEnd %d Mal vor dem Ende der Weiterleitung, erwartet erst danach", n)
	}
	openGate()
	dxWait(t, "onEnd", func() bool { return end.n.Load() >= 1 })
	time.Sleep(300 * time.Millisecond)
	if n := srv.execs.Load(); n != 0 {
		t.Errorf("Exec-Aufrufe = %d nach Esc während der Agent-Weiterleitung, erwartet 0", n)
	}
	if n := end.n.Load(); n != 1 {
		t.Errorf("onEnd %d Mal, erwartet genau 1", n)
	}
}
