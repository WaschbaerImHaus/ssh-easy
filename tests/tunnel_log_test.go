// Paket main - Tests für die Logzeilen des Tunnels (Build 97)
//
// Prüft logThrottled (höchstens eine Zeile je Fehlerart und 30 s, die Zahl
// der unterdrückten Zeilen wird gemeldet) und cleanLogText (Fehlertexte vom
// Server sind nicht vertrauenswürdig: kein Zeilenumbruch, keine Terminal-
// Sequenz, kein Bidi-Zeichen, begrenzte Länge).
//
// Unsichtbare und gefährliche Zeichen stehen im Quelltext nur als
// \u-Escapes (source_hygiene_test.go verbietet sie als echte Zeichen).
//
// @author Kurt Ingwer
// @date   2026-12-18 14:45
package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tnNewLogger legt einen Logger an, der in eine Datei im Temp-Ordner schreibt
// (nie in das echte Log des Nutzers).
//
// @param t - Test
// @return *Logger - Logger
// @return string - Pfad der Logdatei
// @date   2026-12-18 14:45
func tnNewLogger(t *testing.T) (*Logger, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tunnel-test.log")
	return &Logger{filePath: path, enabled: true}, path
}

// tnLogLines liest die Logdatei und liefert ihre nichtleeren Zeilen
// (fehlende Datei = keine Zeilen).
//
// @param t - Test
// @param path - Logdatei
// @return []string - Zeilen
// @date   2026-12-18 14:45
func tnLogLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(data), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// TestTunnelCleanLogTextStripsDangerousCharacters prüft Fall 9: Ein Fehlertext
// mit Zeilenumbruch (gefälschte Logzeile), ESC-Sequenz (Terminal-Befehl),
// U+202E (Rechts-nach-links-Umschalter, "Trojan Source") und U+2028 darf nie
// roh ins Log. Das Ergebnis ist reines druckbares ASCII und kurz.
func TestTunnelCleanLogTextStripsDangerousCharacters(t *testing.T) {
	evil := "a\nb\rc\x1b[31m\x07\x00\u202e\u2028\u200b\u2066" + strings.Repeat("\u00e4", 300)
	got := cleanLogText(evil)
	if strings.ContainsAny(got, "\n\r\x1b\x07\x00") {
		t.Fatalf("Steuerzeichen im Ergebnis: %q", got)
	}
	for _, r := range got {
		if r < 0x20 || r > 0x7e {
			t.Fatalf("Zeichen U+%04X nicht druckbares ASCII: %q", r, got)
		}
	}
	for _, bad := range []string{"\u202e", "\u2028", "\u200b", "\u2066"} {
		if strings.Contains(got, bad) {
			t.Fatalf("gefährliches Zeichen % x roh im Ergebnis: %q", bad, got)
		}
	}
	if len(got) > 6*tunnelLogTextMax+16 {
		t.Fatalf("Länge %d nicht begrenzt (Grenze %d Bytes Eingabe)", len(got), tunnelLogTextMax)
	}
	// Das Ergebnis steht in Anführungszeichen: Der Text lässt sich nicht
	// mit dem Rest der Zeile vermischen.
	if !strings.HasPrefix(got, "\"") || !strings.HasSuffix(got, "\"") {
		t.Fatalf("ohne Anführungszeichen: %q", got)
	}
}

// TestTunnelCleanLogTextKeepsPlainTextAndLimitsLength prüft Randfälle von
// cleanLogText: Normaler Text bleibt lesbar (der Nutzer braucht die Ursache),
// leerer Text ergibt gültige Anführungszeichen, ein sehr langer Text wird
// gekürzt, und die Kürzung zerschneidet kein UTF-8-Zeichen (kein "\x").
func TestTunnelCleanLogTextKeepsPlainTextAndLimitsLength(t *testing.T) {
	if got := cleanLogText("dial tcp 127.0.0.1:80: connection refused"); !strings.Contains(got, "connection refused") {
		t.Fatalf("normaler Text zerstört: %q", got)
	}
	if got := cleanLogText(""); got != "\"\"" {
		t.Fatalf("leerer Text: %q", got)
	}
	long := cleanLogText(strings.Repeat("A", 100000))
	if len(long) > tunnelLogTextMax+16 {
		t.Fatalf("ASCII-Text nicht gekürzt: %d Bytes", len(long))
	}
	if !strings.Contains(long, "...") {
		t.Fatalf("Kürzung nicht erkennbar: %q", long[len(long)-20:])
	}
	// Grenze genau in der Mitte eines zweibyteigen Zeichens (199 + "ä" = Bytes 199/200)
	cut := cleanLogText(strings.Repeat("a", tunnelLogTextMax-1) + strings.Repeat("\u00e4", 50))
	if strings.Contains(cut, "\\x") {
		t.Fatalf("UTF-8-Zeichen an der Kürzung zerschnitten: %q", cut[len(cut)-30:])
	}
	// Ungültiges UTF-8 vom Server wird nie roh ausgegeben
	bad := cleanLogText("\xff\xfe\xc3")
	for _, r := range bad {
		if r < 0x20 || r > 0x7e {
			t.Fatalf("rohes Byte im Ergebnis: %q", bad)
		}
	}
}

// TestTunnelLogThrottledOneLinePerKindAndReportsSuppressed prüft Fall 10:
// Hundert gleichartige Fehler in kurzer Zeit ergeben genau eine Zeile; ein
// anderer Fehlertyp wird unabhängig geloggt; nach Ablauf von 30 s kommt die
// nächste Zeile mit der Zahl der unterdrückten. Kurz davor (29 s) bleibt es
// still. Ohne Drosselung füllt ein Browser mit vielen Verbindungen zu einem
// toten Ziel das Log.
func TestTunnelLogThrottledOneLinePerKindAndReportsSuppressed(t *testing.T) {
	logger, path := tnNewLogger(t)
	fw := tnNewForwarder(context.Background(), nil, logger)

	for i := 0; i < 100; i++ {
		fw.logThrottled("dial", "Ziel nicht erreichbar %d", i)
	}
	lines := tnLogLines(t, path)
	if len(lines) != 1 || !strings.Contains(lines[0], "Ziel nicht erreichbar 0") {
		t.Fatalf("erwartet genau 1 Zeile (die erste), bekam %d: %q", len(lines), lines)
	}

	// Andere Fehlerart: eigene Zeile
	fw.logThrottled("accept", "Annahme gescheitert")
	if lines = tnLogLines(t, path); len(lines) != 2 {
		t.Fatalf("andere Fehlerart muss eigene Zeile bekommen: %q", lines)
	}

	// 29 s später: noch gedrosselt
	fw.logMu.Lock()
	fw.lastLog["dial"] = time.Now().Add(-29 * time.Second)
	fw.logMu.Unlock()
	fw.logThrottled("dial", "zu früh")
	if lines = tnLogLines(t, path); len(lines) != 2 {
		t.Fatalf("nach 29 s darf noch keine neue Zeile kommen: %q", lines)
	}

	// 31 s später: neue Zeile mit der Zahl der unterdrückten (99 + 1 von eben)
	fw.logMu.Lock()
	fw.lastLog["dial"] = time.Now().Add(-31 * time.Second)
	fw.logMu.Unlock()
	fw.logThrottled("dial", "wieder da")
	lines = tnLogLines(t, path)
	if len(lines) != 3 {
		t.Fatalf("nach 31 s muss eine neue Zeile kommen: %q", lines)
	}
	last := lines[2]
	if !strings.Contains(last, "wieder da") || !strings.Contains(last, "(100 weitere") {
		t.Fatalf("unterdrückte Zeilen nicht gemeldet (erwartet 100): %q", last)
	}

	// Danach beginnt das Zählen von vorn
	fw.logThrottled("dial", "noch einmal")
	fw.logMu.Lock()
	fw.lastLog["dial"] = time.Now().Add(-31 * time.Second)
	fw.logMu.Unlock()
	fw.logThrottled("dial", "und weiter")
	lines = tnLogLines(t, path)
	if len(lines) != 4 || !strings.Contains(lines[3], "(1 weitere") {
		t.Fatalf("Zähler nicht zurückgesetzt: %q", lines)
	}
}

// TestTunnelLogThrottledWithoutLoggerIsSilent prüft den Randfall "kein Logger":
// kein Absturz, keine Datei.
func TestTunnelLogThrottledWithoutLoggerIsSilent(t *testing.T) {
	fw := tnNewForwarder(context.Background(), nil, nil)
	for i := 0; i < 5; i++ {
		fw.logThrottled("dial", "egal %d", i)
	}
}

// TestTunnelDialFailuresLogOneCleanLine prüft Fall 9 und 10 gemeinsam über den
// echten Tunnel: 20 Verbindungen zu einem Ziel, dessen Fehlertext (vom Server
// kontrolliert) einen Zeilenumbruch, eine ESC-Sequenz und U+202E enthält,
// ergeben genau EINE Logzeile ohne diese Zeichen.
func TestTunnelDialFailuresLogOneCleanLine(t *testing.T) {
	logger, path := tnNewLogger(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	port := tnFreePort(t)
	evil := errors.New("ssh: rejected: boom\n2026-01-01 00:00:00 [ERROR] gefälscht\x1b[2J\u202e")
	ln, err := startTunnelWithDialer(ctx, func(context.Context, string, string) (net.Conn, error) {
		return nil, evil
	}, TunnelConfig{LocalPort: port, RemotePort: 1, Enabled: true}, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	for i := 0; i < 20; i++ {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		tnReadEnd(c, 3*time.Second)
		c.Close()
	}
	// Die Logzeile entsteht erst nach dem Schließen der lokalen Verbindung
	if !tnWaitFor(3*time.Second, func() bool { return len(tnLogLines(t, path)) >= 1 }) {
		t.Fatal("gar keine Logzeile für den Dial-Fehler")
	}
	time.Sleep(200 * time.Millisecond)
	lines := tnLogLines(t, path)
	if len(lines) != 1 {
		t.Fatalf("%d Logzeilen für 20 gleiche Fehler, erwartet 1: %q", len(lines), lines)
	}
	raw, _ := os.ReadFile(path)
	if strings.ContainsAny(string(raw), "\x1b\u202e") {
		t.Fatalf("ESC oder U+202E roh im Log: %q", raw)
	}
	if !strings.Contains(lines[0], "Verbindung zum Ziel fehlgeschlagen") {
		t.Fatalf("Logzeile ohne Beschreibung: %q", lines[0])
	}
}
