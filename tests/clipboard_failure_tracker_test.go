// Tests für Fehlerbehandlung und Meldung der Zwischenablage (Build 96).
//
// Hintergrund: Scheitert das Kopieren vom Server (OSC 52) in die lokale
// Zwischenablage, soll pro Terminal-Sitzung genau EINE Logzeile entstehen
// (ohne den kopierten Inhalt) und nur bei fehlendem Werkzeug später ein
// Hinweis auf der Statusseite erscheinen. Alles hier ist plattformneutral.
//
// Prüft:
//   - clipboardFailureTracker: eine Fehler-Logzeile je Sitzung, Hinweis nur
//     bei errClipboardToolMissing und nur, wenn der LETZTE Versuch daran
//     scheiterte (ein Erfolg nimmt ihn zurück), Sperre der Sitzung nach
//     Zeitlimit und ohne grafische Sitzung, Wayland-Merkmal, race-frei, nil-sicher
//   - kein Klartext und kein Base64 im Log
//   - clipboardErrorNeedsHint und describeClipboardError (Steuerzeichen, Länge)
//   - attachOutputFiltersReporting meldet Fehler aus stdout UND stderr
//
// @author Kurt Ingwer
// @date   2026-12-13 14:00

package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// clipLogCollector sammelt Logzeilen thread-sicher (wie ein Logger).
type clipLogCollector struct {
	mu    sync.Mutex
	lines []string
}

// logf ist die Logfunktion für den Tracker.
//
// @param format - Formatstring
// @param args - Werte
// @date   2026-12-13 14:00
func (c *clipLogCollector) logf(format string, args ...interface{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

// snapshot liefert eine Kopie der bisherigen Zeilen.
//
// @return []string - Logzeilen
// @date   2026-12-13 14:00
func (c *clipLogCollector) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

// clipExitError liefert einen echten *exec.ExitError (umhüllt wie vom Runner).
// Plattformneutral: Der Test-Binary wird mit einem unbekannten Flag gestartet
// und endet sofort mit einem Exit-Code ungleich 0 - es zählt nur der Fehlertyp.
//
// @param t - Testkontext
// @return error - umhüllter *exec.ExitError
// @date   2026-12-13 14:00
func clipExitError(t *testing.T) error {
	t.Helper()
	err := exec.Command(os.Args[0], "-unbekanntes-flag-build96").Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("erwartet *exec.ExitError, erhalten %v", err)
	}
	return fmt.Errorf("xclip: %w", err)
}

// TestClipboardNeedsHintOnlyWhenToolMissing prüft clipboardErrorNeedsHint:
// nur "Werkzeug fehlt" (auch umhüllt) ergibt einen Hinweis. Zeitlimit, keine
// grafische Sitzung, Exit-Code und beliebige Fehler nicht - dort würde
// "installiere xclip" den Nutzer in die Irre führen.
func TestClipboardNeedsHintOnlyWhenToolMissing(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"Werkzeug fehlt", errClipboardToolMissing, true},
		{"Werkzeug fehlt umhüllt", fmt.Errorf("%w (gesucht: xclip, xsel)", errClipboardToolMissing), true},
		{"doppelt umhüllt", fmt.Errorf("a: %w", fmt.Errorf("b: %w", errClipboardToolMissing)), true},
		{"keine grafische Sitzung", errClipboardNoDisplay, false},
		{"Zeitlimit", fmt.Errorf("xclip: %w (2s)", errClipboardToolTimeout), false},
		{"Exit-Code", clipExitError(t), false},
		{"beliebig", errors.New("kaputt"), false},
		{"Text nur ähnlich", errors.New(errClipboardToolMissing.Error()), false},
	}
	for _, c := range cases {
		if got := clipboardErrorNeedsHint(c.err); got != c.want {
			t.Errorf("%s: clipboardErrorNeedsHint = %v, erwartet %v", c.name, got, c.want)
		}
	}
}

// TestClipboardTrackerFiveFailuresOneLogLine prüft: 5 gescheiterte OSC-52-
// Kopierversuche einer Sitzung ergeben genau 1 Logzeile, und die enthält weder
// den Klartext noch dessen Base64 noch die Sequenz. Der Hinweis wird gemerkt.
func TestClipboardTrackerFiveFailuresOneLogLine(t *testing.T) {
	secret := "GEHEIMES-PASSWORT-123"
	b64 := base64.StdEncoding.EncodeToString([]byte(secret))
	_, restore := stubClipboardWriter(fmt.Errorf("%w (gesucht: xclip, xsel)", errClipboardToolMissing))
	defer restore()
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	var out bytes.Buffer
	w := newOSC52Writer(&out)
	w.onClipboardError = tr.record
	seq := osc52Seq("c", secret)
	for i := 0; i < 5; i++ {
		if _, err := w.Write([]byte("a" + seq + "b")); err != nil {
			t.Fatal(err)
		}
	}
	lines := log.snapshot()
	if len(lines) != 1 {
		t.Fatalf("erwartet genau 1 Logzeile, erhalten %d: %q", len(lines), lines)
	}
	for _, bad := range []string{secret, b64, "\x1b", "52;c"} {
		if strings.Contains(lines[0], bad) {
			t.Errorf("Logzeile enthält %q: %q", bad, lines[0])
		}
	}
	if !strings.Contains(lines[0], "gesucht: xclip, xsel") {
		t.Errorf("Logzeile nennt die gesuchten Werkzeuge nicht: %q", lines[0])
	}
	if !tr.hintNeeded() {
		t.Error("Hinweis erwartet (Werkzeug fehlt)")
	}
	// Alle 5 Sequenzen wurden trotzdem zum Terminal durchgereicht
	if got := strings.Count(out.String(), seq); got != 5 {
		t.Errorf("Sequenz %d-mal durchgereicht, erwartet 5", got)
	}
}

// TestClipboardTrackerHintOnlyForMissing prüft den Hinweis je Fehlerart über
// den ganzen Weg Writer -> Tracker: nur "Werkzeug fehlt" setzt ihn, alle
// anderen Fehler loggen einmal und setzen keinen Hinweis. Nur Zeitlimit und
// "keine grafische Sitzung" sperren die Sitzung.
func TestClipboardTrackerHintOnlyForMissing(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		hint  bool
		block bool
	}{
		{"Werkzeug fehlt", fmt.Errorf("%w (gesucht: xclip)", errClipboardToolMissing), true, false},
		{"Werkzeug fehlt (Typ)", &clipboardToolMissingError{searched: []string{"xclip", "xsel"}}, true, false},
		{"Zeitlimit", fmt.Errorf("xclip: %w (2s)", errClipboardToolTimeout), false, true},
		{"keine grafische Sitzung", errClipboardNoDisplay, false, true},
		{"Exit-Code", clipExitError(t), false, false},
		{"beliebig", errors.New("kaputt"), false, false},
	}
	for _, c := range cases {
		_, restore := stubClipboardWriter(c.err)
		var log clipLogCollector
		tr := newClipboardFailureTracker(log.logf)
		w := newOSC52Writer(&bytes.Buffer{})
		w.onClipboardError = tr.record
		w.Write([]byte(osc52Seq("c", "text")))
		restore()
		if got := tr.hintNeeded(); got != c.hint {
			t.Errorf("%s: hintNeeded = %v, erwartet %v", c.name, got, c.hint)
		}
		if n := len(log.snapshot()); n != 1 {
			t.Errorf("%s: %d Logzeilen, erwartet 1", c.name, n)
		}
		if got := !tr.allowed(); got != c.block {
			t.Errorf("%s: Sitzung gesperrt = %v, erwartet %v", c.name, got, c.block)
		}
	}
}

// TestClipboardTrackerHintFollowsLastAttempt prüft: Der Hinweis richtet sich
// nach dem LETZTEN Versuch. "Werkzeug fehlt" setzt ihn, ein späterer Erfolg
// (z. B. xclip nachinstalliert) und ein späterer anderer Fehler nehmen ihn
// zurück; ein erneutes "fehlt" setzt ihn wieder. Die Fehler-Logzeile gibt es
// trotzdem nur einmal.
func TestClipboardTrackerHintFollowsLastAttempt(t *testing.T) {
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	missing := fmt.Errorf("%w (gesucht: xclip)", errClipboardToolMissing)
	tr.record(missing)
	if !tr.hintNeeded() {
		t.Fatal("'Werkzeug fehlt' muss den Hinweis setzen")
	}
	tr.recordSuccess()
	if tr.hintNeeded() {
		t.Fatal("ein Erfolg muss den Hinweis zurücknehmen")
	}
	tr.record(missing)
	if !tr.hintNeeded() {
		t.Fatal("erneutes 'fehlt' muss den Hinweis wieder setzen")
	}
	tr.record(errors.New("anderer Fehler"))
	if tr.hintNeeded() {
		t.Error("ein späterer anderer Fehler (Werkzeug da, aber kaputt) nimmt den Hinweis zurück")
	}
	tr.record(missing)
	tr.record(nil)
	if tr.hintNeeded() {
		t.Error("record(nil) ist ein Erfolg und nimmt den Hinweis zurück")
	}
	if n := len(log.snapshot()); n != 1 {
		t.Errorf("%d Logzeilen, erwartet 1", n)
	}
}

// TestClipboardTrackerDisableAfterTimeout prüft die Sperre der Sitzung: Ein
// Zeitlimit sperrt (allowed() == false), setzt keinen Hinweis und schreibt
// GENAU EINE Logzeile "abgeschaltet" (ist es der erste Fehler, ist es die
// einzige). Danach bleibt die Sitzung gesperrt, auch nach Erfolgsmeldungen
// und weiteren Fehlern, und es kommt keine zweite "abgeschaltet"-Zeile.
// Kommt zuerst "fehlt" (Fehler-Zeile) und dann ein Zeitlimit, sind es zwei
// Zeilen: je eine für Fehler und Sperre, nie mehr.
func TestClipboardTrackerDisableAfterTimeout(t *testing.T) {
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	if !tr.allowed() {
		t.Fatal("neue Sitzung muss erlaubt sein")
	}
	timeout := fmt.Errorf("xclip: %w (2s)", errClipboardToolTimeout)
	tr.record(timeout)
	tr.record(timeout)
	tr.recordSuccess()
	tr.record(errClipboardNoDisplay)
	if tr.allowed() {
		t.Error("nach Zeitlimit muss die Sitzung gesperrt sein")
	}
	if tr.hintNeeded() {
		t.Error("ein Zeitlimit darf keinen Hinweis auslösen")
	}
	lines := log.snapshot()
	if len(lines) != 1 || !strings.Contains(lines[0], "abgeschaltet") {
		t.Errorf("erwartet genau 1 Zeile 'abgeschaltet', erhalten %q", lines)
	}
	if strings.Contains(lines[0], "gescheitert") {
		t.Errorf("Sperrzeile darf nicht als normaler Fehler loggen: %q", lines[0])
	}
	// Erst "fehlt", dann Zeitlimit: zwei Zeilen
	var log2 clipLogCollector
	tr2 := newClipboardFailureTracker(log2.logf)
	tr2.record(&clipboardToolMissingError{searched: []string{"xclip"}})
	tr2.record(timeout)
	tr2.record(timeout)
	l2 := log2.snapshot()
	if len(l2) != 2 || !strings.Contains(l2[0], "gescheitert") || !strings.Contains(l2[1], "abgeschaltet") {
		t.Errorf("erwartet Fehler- und Sperrzeile, erhalten %q", l2)
	}
	if tr2.allowed() {
		t.Error("gesperrt erwartet")
	}
}

// TestClipboardTrackerDisableNoDisplay prüft: errClipboardNoDisplay sperrt die
// Sitzung ebenfalls (ohne grafische Sitzung wird es während der Sitzung nicht
// besser). clipboardToolMissingError sperrt NICHT, auch nicht unter reinem
// Wayland und auch nicht nach vielen Versuchen: Dann läuft nur die billige
// Suche, und ein nachinstalliertes Werkzeug wirkt.
func TestClipboardTrackerDisableNoDisplay(t *testing.T) {
	tr := newClipboardFailureTracker(nil)
	tr.record(errClipboardNoDisplay)
	if tr.allowed() {
		t.Error("NoDisplay muss sperren")
	}
	if tr.hintNeeded() || tr.hintWaylandOnly() {
		t.Error("NoDisplay darf keinen Hinweis auslösen")
	}
	for _, e := range []error{
		&clipboardToolMissingError{searched: []string{"xclip", "xsel"}},
		&clipboardToolMissingError{searched: []string{"wl-copy"}, waylandOnly: true},
		fmt.Errorf("%w (gesucht: xclip)", errClipboardToolMissing),
	} {
		tr := newClipboardFailureTracker(nil)
		for i := 0; i < 20; i++ {
			tr.record(e)
		}
		if !tr.allowed() {
			t.Errorf("%v darf die Sitzung nicht sperren", e)
		}
	}
	// Exit-Code und beliebige Fehler sperren ebenfalls nicht
	tr2 := newClipboardFailureTracker(nil)
	tr2.record(clipExitError(t))
	tr2.record(errors.New("kaputt"))
	if !tr2.allowed() {
		t.Error("Exit-Code darf nicht sperren")
	}
	// nil-Tracker erlaubt immer
	var nilTracker *clipboardFailureTracker
	if !nilTracker.allowed() {
		t.Error("nil-Tracker muss erlauben")
	}
}

// TestClipboardTrackerWaylandOnly prüft das Wayland-Merkmal über die echte
// Suche: Reines Wayland ohne wl-copy (WAYLAND_DISPLAY, kein DISPLAY) ergibt
// hintWaylandOnly(); mit DISPLAY (XWayland) und unter reinem X11 nicht. Das
// Merkmal folgt dem letzten Versuch (Wechsel der Umgebung, Erfolg).
func TestClipboardTrackerWaylandOnly(t *testing.T) {
	none := clipFakeLookPath(nil, nil)
	missingFor := func(env clipboardEnv) error {
		_, err := findClipboardTool(env, none, clipboardWrite)
		if !errors.Is(err, errClipboardToolMissing) {
			t.Fatalf("env %+v: %v", env, err)
		}
		return err
	}
	tr := newClipboardFailureTracker(nil)
	tr.record(missingFor(clipboardEnv{waylandDisplay: "wayland-0"}))
	if !tr.hintNeeded() || !tr.hintWaylandOnly() {
		t.Errorf("reines Wayland: hint=%v wayland=%v, erwartet true/true", tr.hintNeeded(), tr.hintWaylandOnly())
	}
	tr.record(missingFor(clipboardEnv{waylandDisplay: "wayland-0", display: ":0"}))
	if !tr.hintNeeded() || tr.hintWaylandOnly() {
		t.Errorf("XWayland: hint=%v wayland=%v, erwartet true/false", tr.hintNeeded(), tr.hintWaylandOnly())
	}
	tr.record(missingFor(clipboardEnv{display: ":0"}))
	if !tr.hintNeeded() || tr.hintWaylandOnly() {
		t.Errorf("X11: hint=%v wayland=%v, erwartet true/false", tr.hintNeeded(), tr.hintWaylandOnly())
	}
	tr.record(missingFor(clipboardEnv{waylandDisplay: "wayland-0"}))
	tr.recordSuccess()
	if tr.hintNeeded() || tr.hintWaylandOnly() {
		t.Error("ein Erfolg muss beide Merkmale zurücknehmen")
	}
	// Das Wayland-Merkmal gibt es nie ohne Hinweis
	tr.record(errors.New("kaputt"))
	if tr.hintWaylandOnly() {
		t.Error("ohne Hinweis kein Wayland-Merkmal")
	}
	var nilTracker *clipboardFailureTracker
	if nilTracker.hintWaylandOnly() {
		t.Error("nil-Tracker meldet keinen Hinweis")
	}
	// Der Fehlertyp selbst
	if !clipboardErrorWaylandOnly(&clipboardToolMissingError{waylandOnly: true}) ||
		!clipboardErrorWaylandOnly(fmt.Errorf("umhüllt: %w", &clipboardToolMissingError{waylandOnly: true})) {
		t.Error("clipboardErrorWaylandOnly erkennt den Typ nicht")
	}
	if clipboardErrorWaylandOnly(&clipboardToolMissingError{}) || clipboardErrorWaylandOnly(errClipboardToolMissing) || clipboardErrorWaylandOnly(nil) {
		t.Error("clipboardErrorWaylandOnly meldet fälschlich true")
	}
}

// TestClipboardTrackerNoFailureNoHint prüft den Ruhezustand: Ohne Fehler kein
// Hinweis und keine Logzeile; record(nil) zählt nicht als Fehler.
func TestClipboardTrackerNoFailureNoHint(t *testing.T) {
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	if tr.hintNeeded() {
		t.Error("neuer Tracker darf keinen Hinweis melden")
	}
	tr.record(nil)
	if tr.hintNeeded() || len(log.snapshot()) != 0 {
		t.Error("record(nil) darf weder loggen noch einen Hinweis setzen")
	}
	// Danach zählt der erste echte Fehler weiterhin als erster
	tr.record(errors.New("x"))
	if len(log.snapshot()) != 1 {
		t.Error("nach record(nil) muss der erste echte Fehler loggen")
	}
}

// TestClipboardTrackerConcurrent prüft gleichzeitige Aufrufe (stdout- und
// stderr-Filter laufen in zwei Goroutinen). 64 Aufrufer mit "Werkzeug fehlt"
// ergeben genau 1 Logzeile und den Hinweis; 64 Aufrufer mit Zeitlimit und
// "keine grafische Sitzung" ergeben genau 1 Zeile (Sperre), keinen Hinweis und
// eine gesperrte Sitzung. Unter -race darf nichts melden.
func TestClipboardTrackerConcurrent(t *testing.T) {
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr.record(fmt.Errorf("%w (gesucht: xclip)", errClipboardToolMissing))
			_ = tr.hintNeeded()
			_ = tr.hintWaylandOnly()
			_ = tr.allowed()
		}()
	}
	wg.Wait()
	if n := len(log.snapshot()); n != 1 {
		t.Errorf("%d Logzeilen, erwartet genau 1", n)
	}
	if !tr.hintNeeded() || !tr.allowed() {
		t.Error("Hinweis und erlaubt erwartet")
	}

	var log2 clipLogCollector
	tr2 := newClipboardFailureTracker(log2.logf)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				tr2.record(fmt.Errorf("xclip: %w", errClipboardToolTimeout))
			} else {
				tr2.record(errClipboardNoDisplay)
			}
			tr2.recordSuccess()
			_ = tr2.allowed()
		}(i)
	}
	wg.Wait()
	if n := len(log2.snapshot()); n != 1 {
		t.Errorf("gemischt: %d Logzeilen, erwartet genau 1: %q", n, log2.snapshot())
	}
	if tr2.allowed() {
		t.Error("die Sitzung muss gesperrt sein")
	}
}

// TestClipboardTrackerNilSafe prüft nil-Sicherheit: Ein nil-Tracker und ein
// Tracker ohne Logfunktion dürfen nie abstürzen (der Writer ruft record auch
// dann, wenn die Sitzung keinen Logger hat).
func TestClipboardTrackerNilSafe(t *testing.T) {
	var nilTracker *clipboardFailureTracker
	nilTracker.record(errClipboardToolMissing)
	nilTracker.record(nil)
	if nilTracker.hintNeeded() {
		t.Error("nil-Tracker darf keinen Hinweis melden")
	}
	// Methodenwert eines nil-Trackers als Rückruf des Writers
	_, restore := stubClipboardWriter(errClipboardToolMissing)
	defer restore()
	w := newOSC52Writer(&bytes.Buffer{})
	w.onClipboardError = nilTracker.record
	if _, err := w.Write([]byte(osc52Seq("c", "x"))); err != nil {
		t.Fatalf("Write mit nil-Tracker: %v", err)
	}
	// attach mit nil-Tracker und nil-Filter
	fresh := newOSC52Writer(&bytes.Buffer{})
	nilTracker.attach(fresh)
	newClipboardFailureTracker(nil).attach(nil)
	if fresh.onClipboardError != nil || fresh.onClipboardSuccess != nil || fresh.clipboardAllowed != nil {
		t.Error("attach mit nil-Tracker darf den Filter nicht verändern")
	}
	nilTracker.recordSuccess()
	// Tracker ohne Logfunktion merkt sich den Hinweis trotzdem
	tr := newClipboardFailureTracker(nil)
	tr.record(errClipboardToolMissing)
	tr.record(errClipboardToolMissing)
	if !tr.hintNeeded() {
		t.Error("Tracker ohne logf muss den Hinweis trotzdem merken")
	}
}

// TestClipboardNoCallbackNoCrash prüft: Ohne onClipboardError (nil) bleibt das
// Durchreichen bei einem Fehler unverändert und stürzt nicht ab.
func TestClipboardNoCallbackNoCrash(t *testing.T) {
	_, restore := stubClipboardWriter(errors.New("kaputt"))
	defer restore()
	var out bytes.Buffer
	w := newOSC52Writer(&out)
	seq := osc52Seq("c", "text")
	if _, err := w.Write([]byte("v" + seq + "n")); err != nil {
		t.Fatal(err)
	}
	if out.String() != "v"+seq+"n" {
		t.Errorf("Ausgabe %q, erwartet %q", out.String(), "v"+seq+"n")
	}
}

// TestClipboardAttachReportingBothStreams prüft attachOutputFiltersReporting:
// Fehler beim Kopieren aus stdout UND aus stderr der Session erreichen
// denselben Tracker, ebenso Erfolge und die Sperre; mit nil-Tracker und über
// attachOutputFilters bleibt der Filter ohne Meldung benutzbar.
func TestClipboardAttachReportingBothStreams(t *testing.T) {
	_, restore := stubClipboardWriter(fmt.Errorf("%w (gesucht: xclip)", errClipboardToolMissing))
	defer restore()
	var outBuf, errBuf bytes.Buffer
	session := &ssh.Session{}
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	flush := attachOutputFiltersReporting(session, &outBuf, &errBuf, nil, tr)
	seq := osc52Seq("c", "text")
	if _, err := session.Stdout.Write([]byte("o" + seq)); err != nil {
		t.Fatal(err)
	}
	if !tr.hintNeeded() {
		t.Error("Fehler aus stdout nicht gemeldet")
	}
	tr2 := newClipboardFailureTracker(nil)
	session2 := &ssh.Session{}
	flush2 := attachOutputFiltersReporting(session2, &outBuf, &errBuf, nil, tr2)
	if _, err := session2.Stderr.Write([]byte("e" + seq)); err != nil {
		t.Fatal(err)
	}
	if !tr2.hintNeeded() {
		t.Error("Fehler aus stderr nicht gemeldet")
	}
	flush()
	flush2()
	if !strings.Contains(outBuf.String(), seq) || !strings.Contains(errBuf.String(), seq) {
		t.Errorf("Sequenzen nicht durchgereicht: out=%q err=%q", outBuf.String(), errBuf.String())
	}
	// Erfolg über stderr nimmt den Hinweis zurück (derselbe Tracker)
	restore()
	_, restoreOK := stubClipboardWriter(nil)
	defer restoreOK()
	session4 := &ssh.Session{}
	flush4 := attachOutputFiltersReporting(session4, &outBuf, &errBuf, nil, tr)
	if _, err := session4.Stderr.Write([]byte(seq)); err != nil {
		t.Fatal(err)
	}
	if tr.hintNeeded() {
		t.Error("Erfolg aus stderr muss den Hinweis zurücknehmen")
	}
	flush4()
	// nil-Tracker: kein Absturz, Filter unverändert
	session5 := &ssh.Session{}
	flush5 := attachOutputFiltersReporting(session5, &bytes.Buffer{}, &bytes.Buffer{}, nil, nil)
	if _, err := session5.Stdout.Write([]byte(seq)); err != nil {
		t.Fatal(err)
	}
	flush5()
	// Ohne Rückruf: kein Absturz
	session3 := &ssh.Session{}
	flush3 := attachOutputFilters(session3, &bytes.Buffer{}, &bytes.Buffer{}, nil)
	if _, err := session3.Stdout.Write([]byte(seq)); err != nil {
		t.Fatal(err)
	}
	flush3()
}

// TestClipboardDescribeNil prüft: nil ergibt einen leeren Grund.
func TestClipboardDescribeNil(t *testing.T) {
	if got := describeClipboardError(nil); got != "" {
		t.Errorf("describeClipboardError(nil) = %q", got)
	}
}

// TestClipboardDescribeControlChars prüft die Bereinigung des Grundes fürs
// Log: C0 (inkl. NUL, ESC, CR, LF), DEL und C1 (U+0080 bis U+009F) werden zu
// Leerzeichen; NBSP (U+00A0) und normale Umlaute bleiben. Angriff: Ein
// fremder Fehlertext mit ESC-Sequenz oder Zeilenumbruch könnte sonst
// Logzeilen fälschen oder das Terminal des Betrachters steuern.
func TestClipboardDescribeControlChars(t *testing.T) {
	in := "a\x00b\x1b[31mc\x7fd\u0085e\u009bf\r\ng hä\tx"
	got := describeClipboardError(errors.New(in))
	want := "a b [31mc d e f  g hä x"
	if got != want {
		t.Errorf("describeClipboardError = %q, erwartet %q", got, want)
	}
	for _, r := range got {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			t.Errorf("Steuerzeichen U+%04X übrig in %q", r, got)
		}
	}
	// Alle C0- und C1-Zeichen einzeln
	for r := rune(0); r < 0xa0; r++ {
		if r >= 0x20 && r < 0x7f {
			continue
		}
		out := describeClipboardError(errors.New("x" + string(r) + "y"))
		if out != "x y" {
			t.Errorf("U+%04X: %q, erwartet \"x y\"", r, out)
		}
	}
	// Rand wird getrimmt, Ergebnis ist einzeilig
	if got := describeClipboardError(errors.New("\n\n  abc \r\n")); got != "abc" {
		t.Errorf("Rand nicht getrimmt: %q", got)
	}
}

// TestClipboardDescribeLength prüft die Längenbegrenzung: höchstens 200 Zeichen
// plus "...". Genau 200 bleibt unverändert, 201 wird gekürzt. Mehrbyte-Zeichen
// werden nie mitten im Zeichen geschnitten (gültiges UTF-8).
func TestClipboardDescribeLength(t *testing.T) {
	exact := strings.Repeat("x", 200)
	if got := describeClipboardError(errors.New(exact)); got != exact {
		t.Errorf("200 Zeichen verändert: Länge %d", len(got))
	}
	got := describeClipboardError(errors.New(exact + "y"))
	if got != exact+"..." {
		t.Errorf("201 Zeichen: Länge %d, Ende %q", len(got), got[len(got)-5:])
	}
	long := describeClipboardError(errors.New(strings.Repeat("x", 5000)))
	if len(long) != 203 || !strings.HasSuffix(long, "...") {
		t.Errorf("5000 Zeichen: Länge %d", len(long))
	}
	multi := describeClipboardError(errors.New(strings.Repeat("ä€", 300)))
	if !utf8.ValidString(multi) {
		t.Error("Kürzung hat ein Zeichen zerschnitten")
	}
	if n := utf8.RuneCountInString(multi); n != 203 {
		t.Errorf("Mehrbyte: %d Zeichen, erwartet 203", n)
	}
}
