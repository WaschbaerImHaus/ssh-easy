//go:build linux

// Tests für den ganzen Weg OSC 52 / Einfügen -> echtes Werkzeug (Build 96,
// Linux). Der Ausgabestrom der Terminal-Sitzung liegt im Weg des
// Zwischenablage-Werkzeugs; ein hängendes oder fehlendes Werkzeug darf ihn
// nie verfälschen oder festhalten.
//
// Prüft (mit Stub-Werkzeugen aus clipboard_tool_exec_linux_test.go):
//   - osc52Writer mit hängendem Werkzeug: "vorher + Sequenz + nachher" kommt
//     vollständig an, Folgeschreibvorgänge laufen weiter, eine Logzeile
//   - osc52Writer mit fehlendem Werkzeug und ohne grafische Sitzung
//   - Werkzeug nachinstalliert: die nächste Sequenz wird verschluckt
//   - der Inhalt steht weder im Log noch in der Meldung
//   - Einfügen (Shift+Einfg) über das Werkzeug: Inhalt kommt an, bei
//     hängendem oder fehlendem Werkzeug läuft die Eingabe weiter
//
// @author Kurt Ingwer
// @date   2026-12-13 14:00

package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// clipUseSystemRunner richtet die Umgebung für den echten Einstieg ein
// (writeClipboard/readClipboard -> systemClipboard) und stellt alles nach dem
// Test zurück: Umgebung (DISPLAY), das Zeitlimit des gemeinsamen Runners und
// beide Funktionszeiger.
//
// @param t - Testkontext
// @param timeout - Zeitlimit für den Test (0 = unverändert)
// @param env - Umgebung des Prozesses
// @return *clipSandbox - Sandbox mit Stub-Ordner im PATH
// @date   2026-12-13 14:00
func clipUseSystemRunner(t *testing.T, timeout time.Duration, env clipboardEnv) *clipSandbox {
	t.Helper()
	sb := newClipSandbox(t)
	t.Setenv("DISPLAY", env.display)
	t.Setenv("WAYLAND_DISPLAY", env.waylandDisplay)
	oldWrite, oldRead := writeClipboard, readClipboard
	oldTimeout, oldDelay := systemClipboard.timeout, systemClipboard.waitDelay
	writeClipboard = func(text string) error { return systemClipboardWrite(text) }
	readClipboard = func() (string, error) { return systemClipboardRead() }
	if timeout > 0 {
		systemClipboard.timeout = timeout
		systemClipboard.waitDelay = 200 * time.Millisecond
	}
	t.Cleanup(func() {
		writeClipboard, readClipboard = oldWrite, oldRead
		systemClipboard.timeout, systemClipboard.waitDelay = oldTimeout, oldDelay
	})
	return sb
}

// TestClipboardOSC52HangingToolDisablesSession prüft den Angriff/Randfall
// "Werkzeug hängt" über den echten Weg (Tracker an den Filter gehängt): Ein
// Stub, der 30 s schläft, wird ein einziges Mal gestartet. 50 Sequenzen
// dauern zusammen höchstens Zeitlimit + WaitDelay + Reserve (ohne Sperre wären
// es 50 x Zeitlimit - ein Server könnte so die Ausgabe beliebig lange anhalten).
// Alle Sequenzen und der Text dazwischen stehen unverändert in der Ausgabe;
// es gibt genau EINE Logzeile "abgeschaltet" ohne Klartext und Base64; die
// Sitzung ist gesperrt, es gibt keinen Hinweis (Installieren hilft nicht).
func TestClipboardOSC52HangingToolDisablesSession(t *testing.T) {
	sb := clipUseSystemRunner(t, 300*time.Millisecond, clipX11)
	pids := sb.file("pids")
	count := sb.file("count")
	clipKillOnCleanup(t, pids)
	sb.stub(t, "xclip", `echo x >> `+count+`; sleep 30 & echo "$$ $!" > `+pids+`; wait`)

	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	var out bytes.Buffer
	w := newOSC52Writer(&out)
	tr.attach(w)
	seqST := "\x1b]52;c;aGFsbG8=\x1b\\"
	seqBEL := osc52Seq("c", "zweiter Text")
	var want strings.Builder
	err, elapsed := clipTimed(t, 30*time.Second, func() error {
		for i := 0; i < 50; i++ {
			seq := seqST
			if i%2 == 1 {
				seq = seqBEL
			}
			chunk := fmt.Sprintf("vor%d", i) + seq + fmt.Sprintf("nach%d;", i)
			want.WriteString(chunk)
			if _, err := w.Write([]byte(chunk)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != want.String() {
		t.Errorf("Ausgabe weicht ab (%d statt %d Bytes)", out.Len(), want.Len())
	}
	if limit := 300*time.Millisecond + 200*time.Millisecond + 500*time.Millisecond; elapsed > limit {
		t.Errorf("50 Sequenzen dauerten %v (erlaubt %v): die Sitzung wurde nicht gesperrt", elapsed, limit)
	}
	lines := log.snapshot()
	if len(lines) != 1 || !strings.Contains(lines[0], "abgeschaltet") {
		t.Fatalf("erwartet genau 1 Logzeile 'abgeschaltet': %q", lines)
	}
	for _, bad := range []string{"hallo", "aGFsbG8", "zweiter", "\x1b"} {
		if strings.Contains(lines[0], bad) {
			t.Errorf("Logzeile enthält %q: %q", bad, lines[0])
		}
	}
	if tr.allowed() {
		t.Error("die Sitzung muss gesperrt sein")
	}
	if tr.hintNeeded() {
		t.Error("ein hängendes Werkzeug darf keinen Hinweis auslösen")
	}
	if data, _ := os.ReadFile(count); strings.Count(string(data), "x") != 1 {
		t.Errorf("Werkzeug %d-mal gestartet, erwartet genau 1 Mal", strings.Count(string(data), "x"))
	}
	for _, pid := range clipReadPids(t, pids, 2) {
		if !clipWaitGone(pid) {
			t.Errorf("Prozess %d lebt noch", pid)
		}
	}
	// Dieselbe Sitzung bleibt gesperrt, auch wenn das Werkzeug jetzt geht
	clip := sb.file("clip")
	sb.stub(t, "xclip", "cat > "+clip)
	out.Reset()
	if _, err := w.Write([]byte("a" + seqST + "b")); err != nil {
		t.Fatal(err)
	}
	if out.String() != "a"+seqST+"b" {
		t.Errorf("gesperrte Sitzung: Ausgabe %q", out.String())
	}
	if _, err := os.Stat(clip); err == nil {
		t.Error("in der gesperrten Sitzung wurde ein Werkzeug gestartet")
	}
	// Eine NEUE Sitzung (neuer Tracker, neuer Filter) nutzt das Werkzeug ohne Neustart
	tr2 := newClipboardFailureTracker(log.logf)
	var out2 bytes.Buffer
	w2 := newOSC52Writer(&out2)
	tr2.attach(w2)
	if _, err := w2.Write([]byte("a" + seqST + "b")); err != nil {
		t.Fatal(err)
	}
	if out2.String() != "ab" {
		t.Errorf("neue Sitzung: Ausgabe %q, erwartet \"ab\"", out2.String())
	}
	if data, _ := os.ReadFile(clip); string(data) != "hallo" {
		t.Errorf("Zwischenablage %q, erwartet \"hallo\"", data)
	}
	if !tr2.allowed() || tr2.hintNeeded() {
		t.Error("neue Sitzung: erlaubt und ohne Hinweis erwartet")
	}
}

// TestClipboardOSC52MissingToolOutputComplete prüft "Werkzeug fehlt": Die
// Ausgabe bleibt vollständig und sofort verfügbar, der Tracker merkt den
// Hinweis, die Sitzung bleibt erlaubt (billige Suche), und nach dem
// Nachinstallieren funktioniert dieselbe Sitzung; der Erfolg nimmt den
// Hinweis zurück. Insgesamt eine Fehler-Logzeile.
func TestClipboardOSC52MissingToolOutputComplete(t *testing.T) {
	sb := clipUseSystemRunner(t, 0, clipX11)
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	var out bytes.Buffer
	w := newOSC52Writer(&out)
	tr.attach(w)
	seq := osc52Seq("c", "Text")
	for i := 0; i < 3; i++ {
		if _, err := w.Write([]byte("v" + seq + "n")); err != nil {
			t.Fatal(err)
		}
	}
	if want := strings.Repeat("v"+seq+"n", 3); out.String() != want {
		t.Errorf("Ausgabe %q, erwartet %q", out.String(), want)
	}
	if !tr.hintNeeded() || tr.hintWaylandOnly() {
		t.Errorf("Hinweis (X11) erwartet: hint=%v wayland=%v", tr.hintNeeded(), tr.hintWaylandOnly())
	}
	if !tr.allowed() {
		t.Error("'Werkzeug fehlt' darf die Sitzung nicht sperren")
	}
	lines := log.snapshot()
	if len(lines) != 1 || !strings.Contains(lines[0], "gesucht: xclip, xsel") || strings.Contains(lines[0], "VGV4dA") {
		t.Errorf("Logzeilen: %q", lines)
	}
	// Nachinstalliert
	clip := sb.file("clip")
	sb.stub(t, "xsel", "cat > "+clip)
	out.Reset()
	if _, err := w.Write([]byte("v" + seq + "n")); err != nil {
		t.Fatal(err)
	}
	if out.String() != "vn" {
		t.Errorf("nach der Installation: %q, erwartet \"vn\"", out.String())
	}
	if data, _ := os.ReadFile(clip); string(data) != "Text" {
		t.Errorf("Zwischenablage %q", data)
	}
	if tr.hintNeeded() {
		t.Error("der Erfolg muss den Hinweis zurücknehmen")
	}
	if n := len(log.snapshot()); n != 1 {
		t.Errorf("%d Logzeilen, erwartet weiterhin 1", n)
	}
}

// TestClipboardOSC52SuccessResetsHint prüft den Wechsel über den echten Weg:
// Werkzeug fehlt -> Hinweis; Stub anlegen -> kein Hinweis; Stub löschen ->
// wieder Hinweis. Insgesamt nur 1 Fehler-Logzeile, die Sitzung bleibt erlaubt.
func TestClipboardOSC52SuccessResetsHint(t *testing.T) {
	sb := clipUseSystemRunner(t, 0, clipX11)
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	w := newOSC52Writer(&bytes.Buffer{})
	tr.attach(w)
	seq := []byte(osc52Seq("c", "Text"))
	step := func(label string, wantHint bool) {
		t.Helper()
		if _, err := w.Write(seq); err != nil {
			t.Fatal(err)
		}
		if tr.hintNeeded() != wantHint {
			t.Fatalf("%s: hintNeeded = %v, erwartet %v", label, tr.hintNeeded(), wantHint)
		}
	}
	step("fehlt", true)
	sb.stub(t, "xclip", "cat > /dev/null")
	step("Stub angelegt", false)
	sb.remove(t, "xclip")
	step("Stub gelöscht", true)
	if n := len(log.snapshot()); n != 1 {
		t.Errorf("%d Logzeilen, erwartet 1: %q", n, log.snapshot())
	}
	if !tr.allowed() {
		t.Error("die Sitzung muss erlaubt bleiben")
	}
}

// TestClipboardOSC52WaylandOnlyHint prüft das Wayland-Merkmal über den echten
// Weg: Nur WAYLAND_DISPLAY, kein Werkzeug -> hintWaylandOnly; mit DISPLAY
// (XWayland) und unter reinem X11 -> nicht. Ein Erfolg nimmt beides zurück.
func TestClipboardOSC52WaylandOnlyHint(t *testing.T) {
	cases := []struct {
		name string
		env  clipboardEnv
		want bool
	}{
		{"reines Wayland", clipboardEnv{waylandDisplay: "wayland-0"}, true},
		{"XWayland", clipboardEnv{waylandDisplay: "wayland-0", display: ":0"}, false},
		{"X11", clipX11, false},
	}
	for _, c := range cases {
		sb := clipUseSystemRunner(t, 0, c.env)
		tr := newClipboardFailureTracker(nil)
		w := newOSC52Writer(&bytes.Buffer{})
		tr.attach(w)
		if _, err := w.Write([]byte(osc52Seq("c", "Text"))); err != nil {
			t.Fatal(err)
		}
		if !tr.hintNeeded() || tr.hintWaylandOnly() != c.want {
			t.Errorf("%s: hint=%v wayland=%v, erwartet true/%v", c.name, tr.hintNeeded(), tr.hintWaylandOnly(), c.want)
		}
		if c.env.waylandDisplay != "" && c.env.display == "" {
			sb.stub(t, "wl-copy", "cat > /dev/null")
			if _, err := w.Write([]byte(osc52Seq("c", "Text"))); err != nil {
				t.Fatal(err)
			}
			if tr.hintNeeded() || tr.hintWaylandOnly() {
				t.Errorf("%s: Erfolg muss beide Merkmale zurücknehmen", c.name)
			}
		}
	}
}

// TestClipboardOSC52NoDisplayNoHint prüft "keine grafische Sitzung" (z. B.
// ssh-easy selbst über SSH gestartet): Die Sequenz geht an das Terminal, es
// gibt eine Logzeile, aber keinen Hinweis (xclip würde nichts ändern).
func TestClipboardOSC52NoDisplayNoHint(t *testing.T) {
	sb := clipUseSystemRunner(t, 0, clipboardEnv{})
	sb.stub(t, "xclip", "cat > "+sb.file("clip"))
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	var out bytes.Buffer
	w := newOSC52Writer(&out)
	tr.attach(w)
	seq := osc52Seq("c", "Text")
	for i := 0; i < 3; i++ {
		if _, err := w.Write([]byte("v" + seq + "n")); err != nil {
			t.Fatal(err)
		}
	}
	if out.String() != strings.Repeat("v"+seq+"n", 3) {
		t.Errorf("Ausgabe %q", out.String())
	}
	if tr.hintNeeded() {
		t.Error("ohne grafische Sitzung darf kein Hinweis erscheinen")
	}
	if tr.allowed() {
		t.Error("ohne grafische Sitzung muss die Sitzung gesperrt werden")
	}
	if len(log.snapshot()) != 1 {
		t.Errorf("Logzeilen: %q", log.snapshot())
	}
	if _, err := os.Stat(sb.file("clip")); err == nil {
		t.Error("das Werkzeug wurde ohne grafische Sitzung gestartet")
	}
}

// TestClipboardOSC52LogNeverHasContent prüft über den echten Weg mit einem
// Werkzeug, das Exit 1 meldet und den Text auf stderr zurückgibt: Weder im
// Log noch im Fehlertext tauchen Klartext, Base64 oder die Sequenz auf.
func TestClipboardOSC52LogNeverHasContent(t *testing.T) {
	sb := clipUseSystemRunner(t, 0, clipX11)
	sb.stub(t, "xclip", `cat >&2; exit 1`)
	secret := "TOPSECRET-Passwort-\u00e4\u00f6\u00fc-123"
	b64 := base64.StdEncoding.EncodeToString([]byte(secret))
	var log clipLogCollector
	tr := newClipboardFailureTracker(log.logf)
	w := newOSC52Writer(&bytes.Buffer{})
	var seen []error
	w.onClipboardError = func(err error) { seen = append(seen, err); tr.record(err) }
	w.onClipboardSuccess = tr.recordSuccess
	for i := 0; i < 3; i++ {
		if _, err := w.Write([]byte(osc52Seq("c", secret))); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("%d Fehler gemeldet, erwartet 3", len(seen))
	}
	all := strings.Join(log.snapshot(), "\n")
	for _, err := range seen {
		all += "\n" + err.Error() + "\n" + describeClipboardError(err)
		if clipboardErrorNeedsHint(err) {
			t.Error("Exit-Code darf keinen Hinweis auslösen")
		}
	}
	for _, bad := range []string{secret, "TOPSECRET", b64, "\x1b"} {
		if strings.Contains(all, bad) {
			t.Errorf("Log oder Fehler enthält %q:\n%s", bad, all)
		}
	}
	if len(log.snapshot()) != 1 {
		t.Errorf("Logzeilen: %q", log.snapshot())
	}
}

// TestClipboardPasteThroughSystemTool prüft das Einfügen über das echte
// Werkzeug: Shift+Einfg wird durch den Inhalt ersetzt (UTF-8, Zeilenumbruch
// als CR), Text davor und danach bleibt in Reihenfolge.
func TestClipboardPasteThroughSystemTool(t *testing.T) {
	sb := clipUseSystemRunner(t, 0, clipWayland)
	sb.stub(t, "wl-paste", `printf 'Gr\303\274\303\237e\nZeile2'`)
	var out bytes.Buffer
	in := append(append([]byte("vor"), shiftInsertSeq...), []byte("nach")...)
	forwardStdinWithPaste(bytes.NewReader(in), &out, nil, nil)
	if want := "vorGr\u00fc\u00dfe\rZeile2nach"; out.String() != want {
		t.Errorf("Ausgabe %q, erwartet %q", out.String(), want)
	}
}

// TestClipboardPasteHangingOrMissingToolContinues prüft die Eingabe bei
// hängendem Werkzeug (Einfügen nach dem Zeitlimit abgebrochen, Tippen läuft
// weiter) und bei fehlendem Werkzeug (Sequenz verschluckt, sofort weiter).
func TestClipboardPasteHangingOrMissingToolContinues(t *testing.T) {
	sb := clipUseSystemRunner(t, 300*time.Millisecond, clipX11)
	pids := sb.file("pids")
	clipKillOnCleanup(t, pids)
	in := append(append([]byte("vor"), shiftInsertSeq...), []byte("nach")...)

	// fehlt
	var out bytes.Buffer
	forwardStdinWithPaste(bytes.NewReader(in), &out, nil, nil)
	if out.String() != "vornach" {
		t.Errorf("Werkzeug fehlt: Ausgabe %q", out.String())
	}
	// hängt
	sb.stub(t, "xclip", `sleep 30 & echo "$$ $!" > `+pids+`; wait`)
	out.Reset()
	_, elapsed := clipTimed(t, 15*time.Second, func() error {
		forwardStdinWithPaste(bytes.NewReader(in), &out, nil, nil)
		return nil
	})
	if out.String() != "vornach" {
		t.Errorf("Werkzeug hängt: Ausgabe %q", out.String())
	}
	if elapsed > 2*time.Second {
		t.Errorf("Einfügen dauerte %v", elapsed)
	}
	for _, pid := range clipReadPids(t, pids, 2) {
		if !clipWaitGone(pid) {
			t.Errorf("Prozess %d lebt noch", pid)
		}
	}
	// Der Fehlertext wird nie als Eingabe eingefügt
	if strings.Contains(out.String(), "Zeitlimit") {
		t.Errorf("Fehlertext in der Eingabe: %q", out.String())
	}
}
