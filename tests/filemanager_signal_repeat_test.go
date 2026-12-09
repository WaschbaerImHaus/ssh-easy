// Paket main - Tests: Signale nach Esc wiederholen (Build 94, Fix 2026-12-08,
// Review Fund 2 und 3)
//
// Hintergrund: sshd beantwortet "exec" schon nach fork(), das Kind ruft
// setsid() erst danach auf. Ein Signal (KILL beim rm-Bündel, TERM/KILL beim
// rsync des Direktwegs) davor findet per killpg keine Prozessgruppe und geht
// verloren. Früher ging KILL genau einmal hinaus und der Kanal wurde sofort
// geschlossen - rm -rf löschte weiter, während die Oberfläche "abgebrochen"
// meldete. repeatSignal sendet deshalb jedes Signal mit want-reply (OpenSSH
// antwortet FAILURE, wenn killpg scheitert) und wiederholt es mit Pausen ab
// bulkKillResendFirst, jeweils verdoppelt. Antwortet der Server gar nicht,
// gehen die Folgesignale ohne want-reply hinaus (eine zweite Anfrage mit
// want-reply wartete in x/crypto/ssh hinter der offenen).
//
// Diese Datei prüft repeatSignal als Einheit mit einem Fake-signalRequester
// (kein Netz, keine Goroutinen-Tricks), bulkKillAttemptNote als Tabelle und
// per Quelltext, dass execFixed und runDirectSession nie mehr ein einzelnes
// session.Signal( senden. Die Abläufe mit echtem SSH-Server stehen in
// filemanager_esc_kill_test.go.
//
// Zeitgrenzen sind großzügig (Last auf dem Rechner); die Tests laufen auch
// mit -race und -count=5.
//
// @author Kurt Ingwer
// @date   2026-12-09 01:10
package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// srCall ist eine Anfrage an den Fake.
type srCall struct {
	name      string
	wantReply bool
	payload   []byte
	// at - Zeit seit dem Start des Fakes
	at time.Duration
}

// srFake ist ein signalRequester, der jeden Aufruf aufzeichnet. answer
// bestimmt die Antwort auf Anfragen MIT want-reply (n zählt alle Aufrufe ab
// 1); block=true heißt: die Antwort kommt nie (bis release geschlossen wird,
// dann Fehler wie bei geschlossenem Kanal). Anfragen ohne want-reply kehren
// sofort zurück (false, nil), wie in x/crypto/ssh.
type srFake struct {
	mu      sync.Mutex
	start   time.Time
	calls   []srCall
	answer  func(n int) (block, ok bool, err error)
	release chan struct{}
}

// newSRFake baut den Fake; die Zeitzählung beginnt jetzt, release wird am
// Testende geschlossen (blockierte Antworten enden).
func newSRFake(t *testing.T, answer func(n int) (block, ok bool, err error)) *srFake {
	t.Helper()
	f := &srFake{start: time.Now(), answer: answer, release: make(chan struct{})}
	t.Cleanup(func() { close(f.release) })
	return f
}

// SendRequest zeichnet auf und antwortet nach answer.
func (f *srFake) SendRequest(name string, wantReply bool, payload []byte) (bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, srCall{name: name, wantReply: wantReply, payload: append([]byte(nil), payload...), at: time.Since(f.start)})
	n := len(f.calls)
	f.mu.Unlock()
	if !wantReply {
		return false, nil
	}
	block, ok, err := f.answer(n)
	if block {
		<-f.release
		return false, errors.New("channel closed")
	}
	return ok, err
}

// list liefert eine Kopie der Aufrufe.
func (f *srFake) list() []srCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]srCall(nil), f.calls...)
}

// srSuccess antwortet immer mit SUCCESS.
func srSuccess(int) (bool, bool, error) { return false, true, nil }

// TestRepeatSignalEndedAlreadyClosed prüft: Ist die Sitzung schon beendet
// (ended zu), kehrt repeatSignal sofort mit true zurück und sendet nichts -
// kein Signal an einen Kanal, der nicht mehr da ist.
func TestRepeatSignalEndedAlreadyClosed(t *testing.T) {
	f := newSRFake(t, srSuccess)
	ended := make(chan struct{})
	close(ended)
	if !repeatSignal(f, ssh.SIGKILL, ended, signalRepeat{first: 20 * time.Millisecond, limit: time.Second, afterDelivery: true}) {
		t.Error("repeatSignal = false, erwartet true (Sitzung schon beendet)")
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(f.list()); n != 0 {
		t.Errorf("%d Anfragen an eine beendete Sitzung, erwartet 0", n)
	}
}

// TestRepeatSignalFailureThenSuccessStops prüft den Kernfall des Fixes: Die
// erste Anfrage kommt vor setsid() an (FAILURE), die zweite wird zugestellt
// (SUCCESS). Ohne afterDelivery (TERM-Verhalten) sendet repeatSignal danach
// NICHTS mehr: genau 2 Anfragen, beide mit want-reply. Rückgabe false, wenn
// die Frist abläuft, ohne dass die Sitzung endet; true, wenn ended
// zugeht (dann ebenfalls keine weitere Anfrage).
func TestRepeatSignalFailureThenSuccessStops(t *testing.T) {
	answer := func(n int) (bool, bool, error) { return false, n >= 2, nil }
	rep := signalRepeat{first: 30 * time.Millisecond, limit: 500 * time.Millisecond}
	t.Run("Frist läuft ab", func(t *testing.T) {
		f := newSRFake(t, answer)
		start := time.Now()
		if repeatSignal(f, ssh.SIGTERM, make(chan struct{}), rep) {
			t.Error("repeatSignal = true, erwartet false (Sitzung endete nie)")
		}
		if d := time.Since(start); d < 400*time.Millisecond {
			t.Errorf("Rückkehr nach %v, erwartet erst an der Frist (0,5 s)", d)
		}
		calls := f.list()
		if len(calls) != 2 {
			t.Fatalf("%d Anfragen, erwartet genau 2 (FAILURE, dann SUCCESS)", len(calls))
		}
		for i, c := range calls {
			if !c.wantReply {
				t.Errorf("Anfrage %d ohne want-reply", i+1)
			}
		}
	})
	t.Run("Sitzung endet", func(t *testing.T) {
		f := newSRFake(t, answer)
		ended := make(chan struct{})
		go func() { time.Sleep(200 * time.Millisecond); close(ended) }()
		if !repeatSignal(f, ssh.SIGTERM, ended, rep) {
			t.Error("repeatSignal = false, erwartet true (ended kam vor der Frist)")
		}
		time.Sleep(150 * time.Millisecond)
		if n := len(f.list()); n != 2 {
			t.Errorf("%d Anfragen, erwartet genau 2", n)
		}
	})
}

// TestRepeatSignalStopsAfterFirstSuccess prüft: Wird gleich das erste Signal
// zugestellt, folgt ohne afterDelivery keine zweite Anfrage (TERM: rsync soll
// in Ruhe aufräumen, ein zweites TERM könnte stören).
func TestRepeatSignalStopsAfterFirstSuccess(t *testing.T) {
	f := newSRFake(t, srSuccess)
	repeatSignal(f, ssh.SIGTERM, make(chan struct{}), signalRepeat{first: 30 * time.Millisecond, limit: 350 * time.Millisecond})
	if n := len(f.list()); n != 1 {
		t.Errorf("%d Anfragen nach bestätigter Zustellung, erwartet 1", n)
	}
}

// TestRepeatSignalNoAnswerSendsWithoutWantReply prüft einen Server, der nie
// antwortet: Die erste Anfrage trägt want-reply und bleibt offen; die
// Folgesignale gehen OHNE want-reply hinaus (eine zweite Anfrage mit want-reply
// ginge in x/crypto/ssh gar nicht hinaus) und mit verdoppelten Pausen: nach
// etwa 0,1 / 0,3 / 0,7 s. Erlaubt sind großzügige Fenster; die Pausen wachsen,
// es gibt keine Flut (höchstens 4 Aufrufe in 1,2 s).
func TestRepeatSignalNoAnswerSendsWithoutWantReply(t *testing.T) {
	f := newSRFake(t, func(int) (bool, bool, error) { return true, false, nil })
	if repeatSignal(f, ssh.SIGKILL, make(chan struct{}), signalRepeat{first: 100 * time.Millisecond, limit: 1200 * time.Millisecond, afterDelivery: true}) {
		t.Error("repeatSignal = true, erwartet false (nie ein Ende)")
	}
	calls := f.list()
	if len(calls) < 3 || len(calls) > 4 {
		t.Fatalf("%d Anfragen, erwartet 3 bis 4 (0, 0,1, 0,3, 0,7 s)", len(calls))
	}
	if !calls[0].wantReply {
		t.Error("erste Anfrage ohne want-reply")
	}
	for i, c := range calls[1:] {
		if c.wantReply {
			t.Errorf("Folgesignal %d mit want-reply, erwartet ohne (die erste Antwort steht noch aus)", i+2)
		}
	}
	bounds := [][2]time.Duration{{60 * time.Millisecond, 700 * time.Millisecond}, {200 * time.Millisecond, 1100 * time.Millisecond}, {500 * time.Millisecond, 1250 * time.Millisecond}}
	for i := 1; i < len(calls); i++ {
		if c := calls[i].at; c < bounds[i-1][0] || c > bounds[i-1][1] {
			t.Errorf("Folgesignal %d nach %v, erwartet zwischen %v und %v", i, c, bounds[i-1][0], bounds[i-1][1])
		}
	}
	if len(calls) >= 3 && calls[2].at-calls[1].at <= 100*time.Millisecond {
		t.Errorf("Pause %v nicht länger als die erste: keine Verdopplung", calls[2].at-calls[1].at)
	}
}

// TestRepeatSignalAfterDeliveryKeepsSending prüft afterDelivery=true (KILL):
// Auch nach bestätigter Zustellung geht das Signal weiter hinaus, bis die
// Sitzung endet oder die Frist abläuft (robust gegen Server, die
// "zugestellt" melden, ohne zuzustellen). Mit Pausen 40/80/160/320 ms in
// 700 ms mindestens 4 Anfragen, alle mit want-reply (jede Antwort kam).
func TestRepeatSignalAfterDeliveryKeepsSending(t *testing.T) {
	f := newSRFake(t, srSuccess)
	repeatSignal(f, ssh.SIGKILL, make(chan struct{}), signalRepeat{first: 40 * time.Millisecond, limit: 700 * time.Millisecond, afterDelivery: true})
	calls := f.list()
	if len(calls) < 4 {
		t.Fatalf("%d Anfragen trotz afterDelivery, erwartet mindestens 4", len(calls))
	}
	for i, c := range calls {
		if !c.wantReply {
			t.Errorf("Anfrage %d ohne want-reply", i+1)
		}
	}
}

// TestRepeatSignalErrorAnswerIsRetried prüft: Ein Fehler als Antwort (Kanal
// kaputt, EOF) gilt wie FAILURE und wird bei der nächsten Pause erneut
// versucht - nicht als Zustellung gewertet (auch nicht mit ok=true und Fehler).
func TestRepeatSignalErrorAnswerIsRetried(t *testing.T) {
	f := newSRFake(t, func(int) (bool, bool, error) { return false, true, errors.New("EOF") })
	repeatSignal(f, ssh.SIGTERM, make(chan struct{}), signalRepeat{first: 30 * time.Millisecond, limit: 400 * time.Millisecond})
	if n := len(f.list()); n < 3 {
		t.Errorf("%d Anfragen bei Fehlerantworten, erwartet mindestens 3 (immer wieder fragen)", n)
	}
}

// TestRepeatSignalNameAndPayload prüft Name und Nutzlast: Anfrage "signal"
// mit ssh.Marshal(struct{Signal string}{"KILL"}) - dasselbe Format wie
// Session.Signal in x/crypto/ssh; der Server muss es lesen können.
func TestRepeatSignalNameAndPayload(t *testing.T) {
	for _, sig := range []ssh.Signal{ssh.SIGKILL, ssh.SIGTERM} {
		f := newSRFake(t, srSuccess)
		repeatSignal(f, sig, make(chan struct{}), signalRepeat{first: 20 * time.Millisecond, limit: 60 * time.Millisecond})
		calls := f.list()
		if len(calls) == 0 {
			t.Fatalf("%s: keine Anfrage", sig)
		}
		want := ssh.Marshal(struct{ Signal string }{string(sig)})
		for i, c := range calls {
			if c.name != "signal" {
				t.Errorf("%s: Anfrage %d heißt %q, erwartet \"signal\"", sig, i+1, c.name)
			}
			if !bytes.Equal(c.payload, want) {
				t.Errorf("%s: Nutzlast %x, erwartet %x", sig, c.payload, want)
			}
		}
		var got struct{ Signal string }
		if err := ssh.Unmarshal(calls[0].payload, &got); err != nil || got.Signal != string(sig) {
			t.Errorf("%s: Nutzlast nicht lesbar: %+v, %v", sig, got, err)
		}
	}
}

// TestBulkKillAttemptNote prüft den Zusatz zur Logzeile der KILL-Prüfung
// (Review Fund 4) als Tabelle: ein Versuch bleibt unverändert; bestanden im
// zweiten Versuch heißt "(im zweiten Versuch)" OHNE den Grund des ersten (die
// Zeile soll beim Bestehen keine Warnung enthalten); gescheitert mit
// verschiedenen Gründen nennt den ersten dahinter, mit gleichen heißt es "(auch
// im zweiten Versuch)"; ein leerer erster Grund wird nicht angehängt.
func TestBulkKillAttemptNote(t *testing.T) {
	const a, b = "Signal KILL ohne Wirkung", "Zeitlimit der KILL-Prüfung"
	cases := []struct {
		name        string
		ok          bool
		last, first string
		tries       int
		want        string
	}{
		{"ein Versuch, bestanden", true, "KILL-Prüfung bestanden", "KILL-Prüfung bestanden", 1, "KILL-Prüfung bestanden"},
		{"ein Versuch, gescheitert", false, a, a, 1, a},
		{"null Versuche", false, a, "", 0, a},
		{"bestanden im zweiten Versuch", true, "KILL-Prüfung bestanden", a, 2, "KILL-Prüfung bestanden (im zweiten Versuch)"},
		{"bestanden, erster Grund leer", true, "bestanden", "", 2, "bestanden (im zweiten Versuch)"},
		{"gescheitert, Gründe verschieden", false, b, a, 2, b + "; erster Versuch: " + a},
		{"gescheitert, Gründe gleich", false, a, a, 2, a + " (auch im zweiten Versuch)"},
		{"gescheitert, erster Grund leer", false, a, "", 2, a + " (auch im zweiten Versuch)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := bulkKillAttemptNote(c.ok, c.last, c.first, c.tries)
			if got != c.want {
				t.Errorf("bulkKillAttemptNote = %q, erwartet %q", got, c.want)
			}
			if c.ok && c.tries >= 2 && c.first != "" && strings.Contains(got, c.first) {
				t.Errorf("Zeile %q nennt den Grund des ersten Versuchs, obwohl die Prüfung bestand", got)
			}
		})
	}
}

// TestEscSignalsOnlyThroughRepeatSignalInSource prüft per Quelltext (ohne
// Kommentare), dass der Abbruch nie auf ein einzelnes Signal zurückfällt:
// weder execFixed noch runDirectSession rufen session.Signal( auf, beide
// rufen repeatSignal auf (execFixed nur KILL, runDirectSession TERM dann
// KILL), und der Start des Befehls wird nach dem Abbruch verhindert: das
// aborted-Kennzeichen wird VOR session.Run gelesen. execFixed schließt den
// Kanal erst nach repeatSignal (Kanal ended). Sonst ginge ein vor setsid()
// verlorenes Signal wieder unter.
func TestEscSignalsOnlyThroughRepeatSignalInSource(t *testing.T) {
	read := func(file string) string {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return stripGoComments(string(raw))
	}
	exec := read("filemanager_exec.go")
	direct := read("filemanager_direct_exec.go")
	fixed, ok := funcBodyByLine(exec, "func (s *sftpFS) execFixed(")
	if !ok {
		t.Fatal("execFixed nicht gefunden")
	}
	session, ok := funcBodyByLine(direct, "func runDirectSession(")
	if !ok {
		t.Fatal("runDirectSession nicht gefunden")
	}
	for name, body := range map[string]string{"execFixed": fixed, "runDirectSession": session} {
		if strings.Contains(body, ".Signal(") {
			t.Errorf("%s sendet noch ein einzelnes Signal (.Signal() statt repeatSignal", name)
		}
		if !strings.Contains(body, "repeatSignal(") {
			t.Errorf("%s ruft repeatSignal nicht auf", name)
		}
		if !strings.Contains(body, "ended := make(chan struct{})") || !strings.Contains(body, "close(ended)") {
			t.Errorf("%s ohne Kanal ended (Ende der Sitzung)", name)
		}
	}
	if !strings.Contains(fixed, "repeatSignal(session, ssh.SIGKILL, ended, kill)") {
		t.Error("execFixed wiederholt KILL nicht über repeatSignal")
	}
	if !strings.Contains(session, "repeatSignal(session, ssh.SIGTERM, ended, term)") || !strings.Contains(session, "repeatSignal(session, ssh.SIGKILL, ended, kill)") {
		t.Error("runDirectSession sendet nicht TERM und danach KILL über repeatSignal")
	}
	// aborted wird VOR dem Start geprüft (Esc während Kanal öffnen/Agent)
	for name, c := range map[string]struct{ body, check string }{
		"execFixed":        {fixed, "if aborted {"},
		"runDirectSession": {session, "stop := aborted"},
	} {
		check, run := strings.LastIndex(c.body, c.check), strings.Index(c.body, "session.Run(")
		if check < 0 || run < 0 || check > run {
			t.Errorf("%s: Prüfung %q (Stelle %d) nicht vor session.Run (Stelle %d)", name, c.check, check, run)
		}
	}
	// Der Kanal wird erst nach der Wiederholung geschlossen
	if i, j := strings.Index(fixed, "repeatSignal("), strings.Index(fixed, "_ = session.Close()"); i < 0 || j < i {
		t.Errorf("execFixed schließt den Kanal nicht erst nach repeatSignal (Stellen %d, %d)", i, j)
	}
}
