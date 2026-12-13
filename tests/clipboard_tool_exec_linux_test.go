//go:build linux

// Tests für das Ausführen der Zwischenablage-Werkzeuge (Build 96,
// clipboard_tool.go und clipboard_system_unix.go) mit Stub-Skripten.
//
// Die Stubs sind kleine /bin/sh-Skripte in einem Wegwerf-Ordner, der vorn im
// PATH steht. Der Ordner dahinter enthält nur Links auf sh, cat und sleep: So
// findet der Test sicher nur die eigenen Stubs und nie ein echtes xclip.
// Datei nur unter Linux (Skripte, kill, /proc).
//
// Prüft:
//   - Suche bei jedem Zugriff: nachinstalliertes Werkzeug wirkt ohne neues Objekt
//   - Text nur über stdin (mehr als 64 KiB, UTF-8), nie in den Argumenten
//   - feste Argumente beim Schreiben und Lesen
//   - Zeitlimit: Fehlerart, Dauer, Eltern- und Kindprozess beendet, keine
//     verwaisten Goroutinen, auch mit 1 MiB (blockierte stdin-Pipe)
//   - forkendes Werkzeug (wie xclip): Rückkehr sofort, Kind lebt weiter
//   - Exit-Code 1: Fehler ohne Hinweis und ohne Text in der Meldung
//   - relative PATH-Einträge werden ignoriert
//
// @author Kurt Ingwer
// @date   2026-12-13 14:00

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// clipSandbox ist die Wegwerf-Umgebung für Werkzeug-Stubs.
type clipSandbox struct {
	// Ordner mit den Stub-Skripten (vorn im PATH)
	stubDir string
	// Ordner mit Links auf sh, cat und sleep (hinten im PATH)
	baseDir string
}

// newClipSandbox legt beide Ordner an und setzt PATH auf "stub:base". Fehlt
// sh, cat oder sleep auf dem Rechner, wird der Test übersprungen.
//
// @param t - Testkontext (t.Setenv stellt PATH nach dem Test zurück)
// @return *clipSandbox - Umgebung
// @date   2026-12-13 14:00
func newClipSandbox(t *testing.T) *clipSandbox {
	t.Helper()
	s := &clipSandbox{stubDir: t.TempDir(), baseDir: t.TempDir()}
	for _, name := range []string{"sh", "cat", "sleep"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s fehlt: %v", name, err)
		}
		if err := os.Symlink(real, filepath.Join(s.baseDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", s.stubDir+":"+s.baseDir)
	return s
}

// stub legt ein ausführbares Skript im Stub-Ordner an (überschreibt ein altes).
//
// @param t - Testkontext
// @param name - Werkzeugname (z. B. "xclip")
// @param body - Skriptinhalt nach der Shebang-Zeile
// @date   2026-12-13 14:00
func (s *clipSandbox) stub(t *testing.T, name, body string) {
	t.Helper()
	path := filepath.Join(s.stubDir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// remove löscht ein Stub-Skript wieder.
//
// @param t - Testkontext
// @param name - Werkzeugname
// @date   2026-12-13 14:00
func (s *clipSandbox) remove(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(s.stubDir, name)); err != nil {
		t.Fatal(err)
	}
}

// file liefert einen Dateipfad im Stub-Ordner (für Mitschnitte der Stubs).
//
// @param name - Dateiname
// @return string - voller Pfad
// @date   2026-12-13 14:00
func (s *clipSandbox) file(name string) string {
	return filepath.Join(s.stubDir, name)
}

// runner erzeugt einen Runner mit fester Umgebung, der exec.LookPath nutzt
// (also den PATH der Sandbox).
//
// @param env - DISPLAY und WAYLAND_DISPLAY
// @return *clipboardRunner - Runner
// @date   2026-12-13 14:00
func (s *clipSandbox) runner(env clipboardEnv) *clipboardRunner {
	r := newClipboardRunner()
	r.env = func() clipboardEnv { return env }
	return r
}

// clipX11 und clipWayland sind die Standardumgebungen der Tests.
var (
	clipX11     = clipboardEnv{display: ":0"}
	clipWayland = clipboardEnv{waylandDisplay: "wayland-0"}
)

// clipPidGone meldet, ob ein Prozess nicht mehr läuft. Ein Zombie (beendet,
// aber noch nicht von init eingesammelt) zählt als beendet: Er führt nichts mehr aus.
//
// @param pid - Prozessnummer
// @return bool - true = beendet
// @date   2026-12-13 14:00
func clipPidGone(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return errors.Is(err, syscall.ESRCH)
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	i := bytes.LastIndexByte(stat, ')')
	return i >= 0 && i+2 < len(stat) && stat[i+2] == 'Z'
}

// clipWaitGone wartet bis zu 3 s darauf, dass ein Prozess beendet ist.
//
// @param pid - Prozessnummer
// @return bool - true = beendet
// @date   2026-12-13 14:00
func clipWaitGone(pid int) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if clipPidGone(pid) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return clipPidGone(pid)
}

// clipReadPids liest die Prozessnummern, die ein Stub in eine Datei schrieb.
// Wartet bis zu 2 s, bis die Datei die erwartete Zahl an Nummern enthält.
//
// @param t - Testkontext
// @param path - Datei des Stubs
// @param count - erwartete Anzahl
// @return []int - Prozessnummern
// @date   2026-12-13 14:00
func clipReadPids(t *testing.T, path string, count int) []int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		fields := strings.Fields(string(data))
		if len(fields) >= count || time.Now().After(deadline) {
			var pids []int
			for _, f := range fields {
				n, err := strconv.Atoi(f)
				if err != nil || n <= 1 {
					t.Fatalf("ungültige Prozessnummer %q in %q", f, data)
				}
				pids = append(pids, n)
			}
			if len(pids) < count {
				t.Fatalf("Stub schrieb nur %d von %d Prozessnummern (%q)", len(pids), count, data)
			}
			return pids
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// clipKillOnCleanup beendet beim Testende alle Prozesse aus einer Pid-Datei
// (falls ein Fehler im Produktivcode sie am Leben ließ), damit nichts übrig bleibt.
//
// @param t - Testkontext
// @param path - Datei mit Prozessnummern
// @date   2026-12-13 14:00
func clipKillOnCleanup(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(func() {
		data, _ := os.ReadFile(path)
		for _, f := range strings.Fields(string(data)) {
			if n, err := strconv.Atoi(f); err == nil && n > 1 {
				_ = syscall.Kill(n, syscall.SIGKILL)
			}
		}
	})
}

// clipTimed führt f in einer Goroutine aus und gibt nach höchstens guard auf:
// So scheitert ein Test mit fehlendem Zeitlimit, statt zu hängen.
//
// @param t - Testkontext
// @param guard - längste Wartezeit des Tests
// @param f - auszuführender Aufruf
// @return error - Ergebnis von f
// @return time.Duration - Dauer
// @date   2026-12-13 14:00
func clipTimed(t *testing.T, guard time.Duration, f func() error) (error, time.Duration) {
	t.Helper()
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err, time.Since(start)
	case <-time.After(guard):
		t.Fatalf("Aufruf hing länger als %v: kein wirksames Zeitlimit", guard)
		return nil, 0
	}
}

// clipBigText liefert UTF-8-Text von über 64 KiB mit Mehrbyte-Zeichen,
// Zeilenumbrüchen und einem Merkmal, das nie in Argumenten stehen darf.
//
// @return string - Text (ca. 800 KiB)
// @date   2026-12-13 14:00
func clipBigText() string {
	return strings.Repeat("Gr\u00fc\u00dfe \u20ac \U0001F600 GEHEIMTEXT-96\n", 20000)
}

// TestClipboardRunnerInstalledAfterStart prüft den Kern von Build 96: Das
// Werkzeug wird bei JEDEM Zugriff neu gesucht. Dasselbe Runner-Objekt scheitert
// erst mit "Werkzeug fehlt" (Meldung nennt xclip und xsel), gelingt nach dem
// Anlegen des Stubs, und scheitert wieder, wenn der Stub verschwindet.
// Gilt für Schreiben und Lesen.
func TestClipboardRunnerInstalledAfterStart(t *testing.T) {
	sb := newClipSandbox(t)
	r := sb.runner(clipX11)
	err := r.write("x")
	if !errors.Is(err, errClipboardToolMissing) || !strings.Contains(err.Error(), "xclip, xsel") {
		t.Fatalf("vor der Installation: %v", err)
	}
	if _, err := r.read(); !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("Lesen vor der Installation: %v", err)
	}
	sb.stub(t, "xclip", "cat > "+sb.file("out"))
	if err := r.write("hallo"); err != nil {
		t.Fatalf("nach der Installation: %v", err)
	}
	if data, _ := os.ReadFile(sb.file("out")); string(data) != "hallo" {
		t.Errorf("Inhalt %q", data)
	}
	sb.stub(t, "xclip", "printf lesen")
	if got, err := r.read(); err != nil || got != "lesen" {
		t.Fatalf("Lesen nach der Installation: %q %v", got, err)
	}
	sb.remove(t, "xclip")
	if err := r.write("x"); !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("nach dem Entfernen: %v", err)
	}
	// xsel als Ersatz wird ebenfalls ohne Neustart entdeckt
	sb.stub(t, "xsel", "cat > "+sb.file("out2"))
	if err := r.write("ersatz"); err != nil {
		t.Fatalf("xsel als Ersatz: %v", err)
	}
	if data, _ := os.ReadFile(sb.file("out2")); string(data) != "ersatz" {
		t.Errorf("xsel-Inhalt %q", data)
	}
}

// TestClipboardSystemRunnerSearchesEachTime prüft dasselbe über den echten
// Einstieg (systemClipboardWrite/-Read mit DISPLAY aus der Prozessumgebung):
// ohne Stub Fehler "fehlt", mit Stub Erfolg, ohne Neustart und ohne neues Objekt.
func TestClipboardSystemRunnerSearchesEachTime(t *testing.T) {
	sb := newClipSandbox(t)
	t.Setenv("DISPLAY", ":0")
	t.Setenv("WAYLAND_DISPLAY", "")
	if err := systemClipboardWrite("x"); !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("ohne Werkzeug: %v", err)
	}
	if _, err := systemClipboardRead(); !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("Lesen ohne Werkzeug: %v", err)
	}
	sb.stub(t, "xclip", "cat > "+sb.file("out"))
	if err := systemClipboardWrite("jetzt da"); err != nil {
		t.Fatalf("mit Werkzeug: %v", err)
	}
	if data, _ := os.ReadFile(sb.file("out")); string(data) != "jetzt da" {
		t.Errorf("Inhalt %q", data)
	}
	// Umgebung wird ebenfalls bei jedem Zugriff gelesen
	t.Setenv("DISPLAY", "")
	if err := systemClipboardWrite("x"); !errors.Is(err, errClipboardNoDisplay) {
		t.Fatalf("ohne DISPLAY: %v", err)
	}
}

// TestClipboardRunnerNoDisplayRunsNothing prüft: Ohne DISPLAY und
// WAYLAND_DISPLAY wird kein Prozess gestartet, auch wenn Stubs im PATH liegen.
func TestClipboardRunnerNoDisplayRunsNothing(t *testing.T) {
	sb := newClipSandbox(t)
	marker := sb.file("lief")
	for _, n := range []string{"xclip", "xsel", "wl-copy", "wl-paste"} {
		sb.stub(t, n, "echo gelaufen > "+marker)
	}
	r := sb.runner(clipboardEnv{})
	if err := r.write("x"); !errors.Is(err, errClipboardNoDisplay) {
		t.Fatalf("write: %v", err)
	}
	if _, err := r.read(); !errors.Is(err, errClipboardNoDisplay) {
		t.Fatalf("read: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("ein Werkzeug wurde ohne grafische Sitzung gestartet")
	}
}

// TestClipboardRunnerStdinAndArgs prüft für jedes Schreib-Werkzeug: Der Text
// (über 64 KiB, UTF-8, mit Zeilenumbrüchen) kommt unverändert per stdin an,
// die Argumente sind genau die festen, und der Text steht NIE in den
// Argumenten (Prozessliste für andere Nutzer sichtbar). Randfall: leerer Text.
func TestClipboardRunnerStdinAndArgs(t *testing.T) {
	big := clipBigText()
	if len(big) <= 64*1024 {
		t.Fatal("Testtext zu klein")
	}
	cases := []struct {
		tool string
		env  clipboardEnv
		args string
	}{
		{"xclip", clipX11, "-in -selection clipboard"},
		{"xsel", clipX11, "--input --clipboard"},
		{"wl-copy", clipWayland, ""},
	}
	for _, c := range cases {
		for _, text := range []string{big, "", "kurz GEHEIMTEXT-96"} {
			sb := newClipSandbox(t)
			// Anzahl, dann jedes Argument in eckigen Klammern: so sind Anzahl
			// und Reihenfolge eindeutig (auch ohne Argumente bei wl-copy)
			sb.stub(t, c.tool, `{ printf '%s:' "$#"; [ "$#" -gt 0 ] && printf '[%s]' "$@"; } > `+sb.file("args")+"; cat > "+sb.file("stdin"))
			if err := sb.runner(c.env).write(text); err != nil {
				t.Fatalf("%s: %v", c.tool, err)
			}
			got, _ := os.ReadFile(sb.file("stdin"))
			if string(got) != text {
				t.Errorf("%s: stdin hat %d Bytes, erwartet %d", c.tool, len(got), len(text))
			}
			args, _ := os.ReadFile(sb.file("args"))
			want := strconv.Itoa(len(strings.Fields(c.args))) + ":"
			for _, a := range strings.Fields(c.args) {
				want += "[" + a + "]"
			}
			if string(args) != want {
				t.Errorf("%s: Argumente %q, erwartet %q", c.tool, args, want)
			}
			if strings.Contains(string(args), "GEHEIMTEXT") {
				t.Errorf("%s: Text steht in den Argumenten: %.80q", c.tool, args)
			}
		}
	}
}

// TestClipboardRunnerReadArgsAndOutput prüft das Lesen für jedes Werkzeug: feste
// Argumente (-out, --output, --no-newline), Ausgabe unverändert (über 64 KiB,
// UTF-8, ohne abschließenden Umbruch) und kein Text auf stdin.
func TestClipboardRunnerReadArgsAndOutput(t *testing.T) {
	big := clipBigText() + "ohne Umbruch am Ende"
	cases := []struct {
		tool string
		env  clipboardEnv
		args string
	}{
		{"xclip", clipX11, "-out -selection clipboard"},
		{"xsel", clipX11, "--output --clipboard"},
		{"wl-paste", clipWayland, "--no-newline"},
	}
	for _, c := range cases {
		sb := newClipSandbox(t)
		if err := os.WriteFile(sb.file("inhalt"), []byte(big), 0o600); err != nil {
			t.Fatal(err)
		}
		sb.stub(t, c.tool, `echo "$@" > `+sb.file("args")+"; cat "+sb.file("inhalt"))
		got, err := sb.runner(c.env).read()
		if err != nil {
			t.Fatalf("%s: %v", c.tool, err)
		}
		if got != big {
			t.Errorf("%s: gelesen %d Bytes, erwartet %d", c.tool, len(got), len(big))
		}
		args, _ := os.ReadFile(sb.file("args"))
		if strings.TrimSpace(string(args)) != c.args {
			t.Errorf("%s: Argumente %q, erwartet %q", c.tool, strings.TrimSpace(string(args)), c.args)
		}
	}
}

// TestClipboardRunnerTimeoutKillsTree prüft das Zeitlimit mit einem
// schlafenden Werkzeug, das einen schlafenden Kindprozess startet und stdin nie
// liest: Fehlerart Zeitlimit, Dauer unter Limit + WaitDelay + Reserve, Eltern-
// UND Kindprozess beendet, Goroutinen nicht mehr als vorher. Einmal mit
// kleinem Text und einmal mit 1 MiB (die stdin-Pipe ist dann blockiert und
// Go wartet auf das Schreiben). Auch beim Lesen.
func TestClipboardRunnerTimeoutKillsTree(t *testing.T) {
	sb := newClipSandbox(t)
	pids := sb.file("pids")
	clipKillOnCleanup(t, pids)
	r := sb.runner(clipX11)
	r.timeout = 400 * time.Millisecond
	r.waitDelay = 200 * time.Millisecond
	bound := r.timeout + r.waitDelay + 600*time.Millisecond

	// Aufwärmen mit einem harmlosen Werkzeug, damit einmalig gestartete
	// Hintergrund-Goroutinen nicht als Leck zählen
	sb.stub(t, "xclip", "cat > /dev/null")
	if err := r.write("warm"); err != nil {
		t.Fatalf("Aufwärmen: %v", err)
	}
	sb.stub(t, "xclip", `sleep 30 & echo "$$ $!" > `+pids+`; wait`)
	time.Sleep(100 * time.Millisecond)
	before := runtime.NumGoroutine()

	type try struct {
		name string
		run  func() error
	}
	tries := []try{
		{"schreiben klein", func() error { return r.write("klein") }},
		{"schreiben 1 MiB", func() error { return r.write(strings.Repeat("a", 1<<20)) }},
		{"lesen", func() error { _, err := r.read(); return err }},
	}
	for _, tc := range tries {
		_ = os.Remove(pids)
		err, elapsed := clipTimed(t, 10*time.Second, tc.run)
		if !errors.Is(err, errClipboardToolTimeout) {
			t.Fatalf("%s: erwartet errClipboardToolTimeout, erhalten %v", tc.name, err)
		}
		if elapsed > bound {
			t.Errorf("%s: dauerte %v, erlaubt %v", tc.name, elapsed, bound)
		}
		if elapsed < r.timeout-50*time.Millisecond {
			t.Errorf("%s: kehrte nach %v zurück, vor dem Zeitlimit %v", tc.name, elapsed, r.timeout)
		}
		if clipboardErrorNeedsHint(err) {
			t.Errorf("%s: Zeitlimit darf keinen Hinweis auslösen", tc.name)
		}
		if !strings.Contains(err.Error(), "xclip") {
			t.Errorf("%s: Meldung nennt das Werkzeug nicht: %v", tc.name, err)
		}
		for i, pid := range clipReadPids(t, pids, 2) {
			if !clipWaitGone(pid) {
				role := []string{"Elternprozess", "Kindprozess"}[i]
				t.Errorf("%s: %s %d lebt noch", tc.name, role, pid)
			}
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		buf := make([]byte, 1<<16)
		t.Errorf("Goroutinen %d -> %d:\n%s", before, after, buf[:runtime.Stack(buf, true)])
	}
}

// TestClipboardRunnerForkingToolReturnsFast prüft ein Werkzeug nach Art von
// xclip, xsel und wl-copy: liest stdin, startet einen Hintergrundprozess (der
// die Auswahl hält) und beendet sich. write muss sofort zurückkehren (unter
// 300 ms, nicht erst nach dem Ende des Kindes) und darf das Kind NICHT beenden.
func TestClipboardRunnerForkingToolReturnsFast(t *testing.T) {
	sb := newClipSandbox(t)
	pidFile := sb.file("pid")
	clipKillOnCleanup(t, pidFile)
	sb.stub(t, "xclip", "cat > "+sb.file("out")+"; sleep 5 & echo $! > "+pidFile+"; exit 0")
	err, elapsed := clipTimed(t, 10*time.Second, func() error { return sb.runner(clipX11).write("hallo") })
	if err != nil {
		t.Fatal(err)
	}
	if elapsed > 300*time.Millisecond {
		t.Errorf("write wartete auf den Hintergrundprozess: %v", elapsed)
	}
	if data, _ := os.ReadFile(sb.file("out")); string(data) != "hallo" {
		t.Errorf("Inhalt %q", data)
	}
	pid := clipReadPids(t, pidFile, 1)[0]
	if clipPidGone(pid) {
		t.Error("der Hintergrundprozess (hält die Auswahl) wurde beendet")
	}
}

// TestClipboardRunnerReadChildHoldingStdout prüft den Randfall beim Lesen: Ein
// Kindprozess hält stdout offen, obwohl das Werkzeug fertig ist. read darf
// dann nicht bis zum Ende des Kindes (5 s) warten, sondern kehrt nach
// höchstens WaitDelay + Reserve zurück (und lässt keine Goroutine zurück).
func TestClipboardRunnerReadChildHoldingStdout(t *testing.T) {
	sb := newClipSandbox(t)
	pidFile := sb.file("pid")
	clipKillOnCleanup(t, pidFile)
	r := sb.runner(clipX11)
	r.waitDelay = 200 * time.Millisecond
	sb.stub(t, "xclip", "cat > /dev/null")
	if err := r.write("warm"); err != nil {
		t.Fatalf("Aufwärmen: %v", err)
	}
	sb.stub(t, "xclip", "printf inhalt; sleep 5 & echo $! > "+pidFile+"; exit 0")
	time.Sleep(100 * time.Millisecond)
	before := runtime.NumGoroutine()
	_, elapsed := clipTimed(t, 10*time.Second, func() error { _, err := r.read(); return err })
	if elapsed > r.waitDelay+600*time.Millisecond {
		t.Errorf("read wartete %v auf das Kind (WaitDelay %v)", elapsed, r.waitDelay)
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Errorf("Goroutinen %d -> %d", before, after)
	}
}

// TestClipboardRunnerExitCodeOne prüft Exit-Code 1 (z. B. "Can't open display"):
// Schreiben und Lesen liefern einen Fehler (*exec.ExitError, umhüllt), kein
// Hinweis, keine Zeitlimit-Meldung, und der kopierte Text steht nirgends in
// der Meldung - auch nicht, wenn das Werkzeug ihn auf stderr zurückgibt.
// Beim Lesen wird teilweise ausgegebener Inhalt verworfen.
func TestClipboardRunnerExitCodeOne(t *testing.T) {
	sb := newClipSandbox(t)
	secret := "GEHEIMES-PASSWORT-4711"
	sb.stub(t, "xclip", `cat >&2; echo "Error: Can't open display" >&2; exit 1`)
	r := sb.runner(clipX11)
	err := r.write(secret)
	if err == nil {
		t.Fatal("Exit-Code 1 muss ein Fehler sein")
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Errorf("erwartet *exec.ExitError mit Code 1, erhalten %v", err)
	}
	if clipboardErrorNeedsHint(err) || errors.Is(err, errClipboardToolTimeout) || errors.Is(err, errClipboardNoDisplay) {
		t.Errorf("falsche Fehlerart: %v", err)
	}
	for _, text := range []string{err.Error(), describeClipboardError(err)} {
		if strings.Contains(text, secret) || strings.Contains(text, "GEHEIM") || strings.Contains(text, "display") {
			t.Errorf("Meldung enthält Text oder stderr: %q", text)
		}
		if !strings.Contains(text, "xclip") {
			t.Errorf("Meldung nennt das Werkzeug nicht: %q", text)
		}
	}
	sb.stub(t, "xclip", `printf halbfertig; exit 1`)
	got, err := r.read()
	if err == nil || got != "" {
		t.Errorf("Lesen mit Exit 1: %q %v, erwartet Fehler und leeren Inhalt", got, err)
	}
	if clipboardErrorNeedsHint(err) {
		t.Error("Exit-Code beim Lesen darf keinen Hinweis auslösen")
	}
}

// TestClipboardRunnerIgnoresRelativePath prüft die Sicherheitsregel: Ein
// relativer PATH-Eintrag (".") wird nie benutzt. Liegt im aktuellen Ordner ein
// ausführbares "xclip", gilt das Werkzeug trotzdem als fehlend - ein
// untergeschobenes Programm im Arbeitsordner läuft nicht. Steht danach ein
// ABSOLUTER Eintrag mit einem echten xclip im PATH, wird dieses gefunden und
// ausgeführt (exec.LookPath bräche beim "." mit ErrDot ab und fände es nie).
func TestClipboardRunnerIgnoresRelativePath(t *testing.T) {
	sb := newClipSandbox(t)
	marker := sb.file("lief")
	sb.stub(t, "xclip", "echo gelaufen > "+marker)
	t.Chdir(sb.stubDir)
	t.Setenv("PATH", "."+":"+sb.baseDir)
	err := sb.runner(clipX11).write("x")
	if !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("erwartet errClipboardToolMissing, erhalten %v", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("das Programm aus dem aktuellen Ordner wurde ausgeführt")
	}
	// Absoluter Eintrag hinter "." und "bin": der echte Stub läuft, nicht der im Arbeitsordner
	real := t.TempDir()
	realMarker := filepath.Join(real, "echt")
	if err := os.WriteFile(filepath.Join(real, "xclip"), []byte("#!/bin/sh\necho echt > "+realMarker+"\ncat > /dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", ".:bin::"+real+":"+sb.baseDir)
	if err := sb.runner(clipX11).write("x"); err != nil {
		t.Fatalf("mit absolutem Eintrag hinter dem relativen: %v", err)
	}
	if _, statErr := os.Stat(realMarker); statErr != nil {
		t.Error("der Stub aus dem absoluten Eintrag lief nicht")
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("das Programm aus dem aktuellen Ordner wurde ausgeführt")
	}
}

// TestClipboardLookPathAbsoluteIn prüft die eigene PATH-Suche: Übersprungen
// werden leere und relative Einträge (".", "bin"), nicht ausführbare Dateien,
// Ordner namens xclip und kaputte Links; der erste passende ABSOLUTE Eintrag
// gewinnt (auch über einen Link aufgelöst). Nur ".:bin" findet nichts
// (exec.ErrNotFound). Namen mit "/" oder "\" und der leere Name werden
// abgelehnt. Gegenprobe: exec.LookPath meldet für denselben PATH exec.ErrDot.
func TestClipboardLookPathAbsoluteIn(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	if err := os.MkdirAll(filepath.Join(cwd, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\n")
	for _, d := range []string{cwd, filepath.Join(cwd, "bin")} {
		if err := os.WriteFile(filepath.Join(d, "xclip"), script, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	notExec := t.TempDir()
	if err := os.WriteFile(filepath.Join(notExec, "xclip"), script, 0o644); err != nil {
		t.Fatal(err)
	}
	dirNamed := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirNamed, "xclip"), 0o755); err != nil {
		t.Fatal(err)
	}
	broken := t.TempDir()
	if err := os.Symlink(filepath.Join(broken, "gibt-es-nicht"), filepath.Join(broken, "xclip")); err != nil {
		t.Fatal(err)
	}
	abs := t.TempDir()
	if err := os.WriteFile(filepath.Join(abs, "xclip"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	pathList := ".:bin::" + notExec + ":" + dirNamed + ":" + broken + ":" + abs
	got, err := lookPathAbsoluteIn(pathList, "xclip")
	if err != nil || got != filepath.Join(abs, "xclip") {
		t.Fatalf("erhalten %q (%v), erwartet %q", got, err, filepath.Join(abs, "xclip"))
	}
	if !filepath.IsAbs(got) {
		t.Errorf("Ergebnis nicht absolut: %q", got)
	}
	// Nur relative und leere Einträge: nichts gefunden
	for _, only := range []string{".:bin", ".", "bin", "", "::", ":.:"} {
		if got, err := lookPathAbsoluteIn(only, "xclip"); !errors.Is(err, exec.ErrNotFound) || got != "" {
			t.Errorf("PATH %q: erhalten %q (%v), erwartet exec.ErrNotFound", only, got, err)
		}
	}
	// Link auf eine ausführbare Datei zählt
	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(abs, "xclip"), filepath.Join(linkDir, "xsel")); err != nil {
		t.Fatal(err)
	}
	if got, err := lookPathAbsoluteIn(linkDir, "xsel"); err != nil || got != filepath.Join(linkDir, "xsel") {
		t.Errorf("Link: erhalten %q (%v)", got, err)
	}
	// Reihenfolge: der erste passende absolute Eintrag gewinnt
	second := t.TempDir()
	if err := os.WriteFile(filepath.Join(second, "xclip"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := lookPathAbsoluteIn(second+":"+abs, "xclip"); got != filepath.Join(second, "xclip") {
		t.Errorf("Reihenfolge: %q", got)
	}
	// Namen mit Pfadtrenner und leerer Name
	for _, name := range []string{"", "../" + filepath.Base(abs) + "/xclip", "/bin/sh", abs + "/xclip", `a\b`, `..\xclip`, "./xclip", "bin/xclip"} {
		if got, err := lookPathAbsoluteIn(abs+":/usr/bin:/bin", name); !errors.Is(err, exec.ErrNotFound) || got != "" {
			t.Errorf("Name %q: erhalten %q (%v), erwartet Ablehnung", name, got, err)
		}
	}
	// lookPathAbsolute liest PATH bei jedem Aufruf neu
	t.Setenv("PATH", abs)
	if got, err := lookPathAbsolute("xclip"); err != nil || got != filepath.Join(abs, "xclip") {
		t.Errorf("lookPathAbsolute: %q (%v)", got, err)
	}
	t.Setenv("PATH", ".")
	if _, err := lookPathAbsolute("xclip"); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("lookPathAbsolute mit PATH=\".\": %v", err)
	}
	// Gegenprobe: exec.LookPath bricht am relativen Eintrag mit ErrDot ab
	t.Setenv("PATH", pathList)
	if _, err := exec.LookPath("xclip"); !errors.Is(err, exec.ErrDot) {
		t.Errorf("exec.LookPath: %v, erwartet exec.ErrDot", err)
	}
	// Der Standard-Runner nutzt die eigene Suche
	if _, err := newClipboardRunner().lookPath("xclip"); err != nil {
		t.Errorf("der Standard-Runner findet xclip trotz relativem PATH-Eintrag nicht: %v", err)
	}
}

// TestClipboardRunnerMissingToolIsCheap prüft: Ein fehlendes Werkzeug kostet
// nur die Suche. 10.000 systemClipboardWrite-Aufrufe liefern errClipboardToolMissing
// in unter 2 s, ohne dass ein Prozess gestartet wird: Der Zähl-Stub eines
// NICHT gesuchten Werkzeugs (wl-copy bei reinem X11) wird nie ausgeführt, ein
// nicht ausführbares xclip und ein Ordner namens xsel gelten als fehlend, und
// die Zahl offener Dateien wächst nicht.
func TestClipboardRunnerMissingToolIsCheap(t *testing.T) {
	sb := clipUseSystemRunner(t, 0, clipX11)
	counter := sb.file("zaehler")
	sb.stub(t, "wl-copy", "echo x >> "+counter)
	sb.stub(t, "wl-paste", "echo x >> "+counter)
	if err := os.WriteFile(sb.file("xclip"), []byte("#!/bin/sh\necho x >> "+counter+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sb.file("xsel"), 0o755); err != nil {
		t.Fatal(err)
	}
	fds := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skip("kein /proc")
		}
		return len(entries)
	}
	before := fds()
	start := time.Now()
	for i := 0; i < 10000; i++ {
		if err := systemClipboardWrite("x"); !errors.Is(err, errClipboardToolMissing) {
			t.Fatalf("Aufruf %d: %v", i, err)
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("10.000 Aufrufe dauerten %v (erlaubt 2 s)", elapsed)
	}
	if _, err := systemClipboardRead(); !errors.Is(err, errClipboardToolMissing) {
		t.Errorf("Lesen: %v", err)
	}
	if _, err := os.Stat(counter); err == nil {
		t.Error("es wurde ein Prozess gestartet")
	}
	if after := fds(); after > before+2 {
		t.Errorf("offene Dateien %d -> %d", before, after)
	}
}

// TestClipboardCancelAfterExitKeepsChild prüft configureClipboardProcess: Ist
// der Elternprozess schon eingesammelt (Ende genau an der Zeitgrenze), tötet
// Cancel die Gruppe NICHT mehr: Der Hintergrundprozess von xclip/xsel, der
// die Auswahl hält, lebt weiter, und Cancel liefert os.ErrProcessDone. Läuft
// der Prozess noch, beendet Cancel dagegen die ganze Gruppe (Eltern und Kind).
func TestClipboardCancelAfterExitKeepsChild(t *testing.T) {
	sb := newClipSandbox(t)
	pidFile := sb.file("pid")
	clipKillOnCleanup(t, pidFile)
	sb.stub(t, "xclip", "cat > /dev/null; sleep 30 & echo $! > "+pidFile+"; exit 0")
	r := sb.runner(clipX11)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := r.command(ctx, clipboardTool{name: "xclip", path: sb.file("xclip")})
	cmd.Stdin = strings.NewReader("x")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	child := clipReadPids(t, pidFile, 1)[0]
	// Die Gruppe (Pgid = Pid des Elternprozesses) besteht noch durch das Kind
	if err := syscall.Kill(-cmd.Process.Pid, 0); err != nil {
		t.Fatalf("Prozessgruppe nicht mehr da: %v", err)
	}
	if err := cmd.Cancel(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("Cancel nach Prozessende = %v, erwartet os.ErrProcessDone", err)
	}
	time.Sleep(50 * time.Millisecond)
	if clipPidGone(child) {
		t.Fatal("Cancel nach dem Ende hat den Hintergrundprozess getötet")
	}

	// Gegenprobe: bei laufendem Prozess beendet Cancel die ganze Gruppe
	runPids := sb.file("run-pids")
	clipKillOnCleanup(t, runPids)
	sb.stub(t, "xclip", `sleep 30 & echo "$$ $!" > `+runPids+`; wait`)
	cmd2 := r.command(ctx, clipboardTool{name: "xclip", path: sb.file("xclip")})
	if err := cmd2.Start(); err != nil {
		t.Fatal(err)
	}
	pids := clipReadPids(t, runPids, 2)
	if err := cmd2.Cancel(); err != nil {
		t.Fatalf("Cancel bei laufendem Prozess: %v", err)
	}
	_ = cmd2.Wait()
	for _, pid := range pids {
		if !clipWaitGone(pid) {
			t.Errorf("Prozess %d lebt nach Cancel noch", pid)
		}
	}
}
