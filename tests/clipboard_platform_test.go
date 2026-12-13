// Tests für die plattformabhängige Auswahl des Zwischenablage-Weges (Build 96).
//
// Unter Linux und den übrigen Unix-Systemen (außer macOS) sucht ssh-easy das
// Werkzeug bei jedem Zugriff (clipboard_system_unix.go). Windows und macOS
// bleiben bei atotto/clipboard (clipboard_system_other.go). Die beiden Dateien
// müssen sich für jedes Betriebssystem genau ergänzen; sonst gäbe es auf einem
// System zwei Definitionen oder keine. Die Tests laufen auf jedem System, weil
// sie nur Quelltext und die Go-Werkzeugkette befragen.
//
// Prüft:
//   - Build-Tags beider Dateien ergänzen sich für alle bekannten GOOS-Werte
//   - clipboard_system_other.go ruft clipboard.WriteAll/ReadAll von atotto
//   - atotto wird nur dort importiert (sonst käme die Suche-nur-einmal-Falle zurück)
//   - `go list` je GOOS wählt die richtige Datei
//   - Verdrahtung in ssh_terminal.go und tui_status.go (Quelltext ohne Kommentare)
//
// @author Kurt Ingwer
// @date   2026-12-13 14:00

package main

import (
	"context"
	"go/build/constraint"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clipBuildConstraint liest die //go:build-Zeile einer Quelldatei.
//
// @param t - Testkontext
// @param file - Dateiname
// @return constraint.Expr - Ausdruck der Build-Bedingung
// @date   2026-12-13 14:00
func clipBuildConstraint(t *testing.T, file string) constraint.Expr {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if constraint.IsGoBuild(line) {
			expr, err := constraint.Parse(line)
			if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			return expr
		}
		if strings.HasPrefix(line, "package ") {
			break
		}
	}
	t.Fatalf("%s hat keine //go:build-Zeile vor \"package\"", file)
	return nil
}

// clipStripComments liefert den Quelltext ohne Kommentare und ohne Leerraum
// (aus den Tokens zusammengesetzt; der Scanner setzt am Zeilenende ";"
// ein, auch vor "}"). So lassen sich Aufrufe suchen, ohne dass
// ein Kommentar den Test täuscht.
//
// @param t - Testkontext
// @param file - Dateiname
// @return string - Tokens ohne Kommentare, ohne Leerzeichen; Zeilenenden als ";"
// @date   2026-12-13 14:00
func clipStripComments(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f := fset.AddFile(file, fset.Base(), len(data))
	var s scanner.Scanner
	s.Init(f, data, nil, 0)
	var b strings.Builder
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if lit != "" && tok != token.SEMICOLON {
			b.WriteString(lit)
		} else {
			b.WriteString(tok.String())
		}
	}
	return b.String()
}

// TestClipboardBuildTagsComplementary prüft für alle bekannten GOOS-Werte:
// Genau EINE der beiden Dateien gehört zum Bauen. Windows und macOS nehmen
// atotto, Linux und die BSD-Familie die Werkzeugsuche.
func TestClipboardBuildTagsComplementary(t *testing.T) {
	unix := clipBuildConstraint(t, "clipboard_system_unix.go")
	other := clipBuildConstraint(t, "clipboard_system_other.go")
	wantUnix := map[string]bool{"linux": true, "freebsd": true, "netbsd": true, "openbsd": true, "dragonfly": true, "solaris": true}
	for _, goos := range []string{"windows", "darwin", "linux", "freebsd", "netbsd", "openbsd", "dragonfly", "solaris", "aix", "plan9", "js", "wasip1"} {
		has := func(tag string) bool { return tag == goos }
		inUnix, inOther := unix.Eval(has), other.Eval(has)
		if inUnix == inOther {
			t.Errorf("%s: unix=%v other=%v, genau eine Datei muss gelten", goos, inUnix, inOther)
		}
		if inUnix != wantUnix[goos] {
			t.Errorf("%s: unix-Datei gilt=%v, erwartet %v", goos, inUnix, wantUnix[goos])
		}
	}
	// Windows und macOS dürfen nie den Werkzeugweg bekommen
	for _, goos := range []string{"windows", "darwin"} {
		if unix.Eval(func(tag string) bool { return tag == goos }) {
			t.Errorf("%s darf clipboard_system_unix.go nicht bauen", goos)
		}
	}
}

// TestClipboardOtherFileCallsAtotto prüft per Quelltext: clipboard_system_other.go
// importiert atotto/clipboard und ruft clipboard.WriteAll(text) bzw.
// clipboard.ReadAll() auf; die Unix-Datei importiert atotto nicht und kein
// anderes Programmstück außer der "other"-Datei nutzt es (sonst käme
// "Werkzeug nur beim Start gesucht" über einen Umweg zurück).
func TestClipboardOtherFileCallsAtotto(t *testing.T) {
	other := clipStripComments(t, "clipboard_system_other.go")
	for _, want := range []string{
		`"github.com/atotto/clipboard"`,
		"funcsystemClipboardWrite(textstring)error{returnclipboard.WriteAll(text)",
		"funcsystemClipboardRead()(string,error){returnclipboard.ReadAll()",
	} {
		if !strings.Contains(other, want) {
			t.Errorf("clipboard_system_other.go enthält nicht %q", want)
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		checked++
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, imp := range parsed.Imports {
			if strings.Contains(imp.Path.Value, "atotto/clipboard") && file != "clipboard_system_other.go" {
				t.Errorf("%s importiert atotto/clipboard", file)
			}
		}
	}
	if checked < 20 {
		t.Errorf("nur %d Quelldateien geprüft", checked)
	}
	unix := clipStripComments(t, "clipboard_system_unix.go")
	if strings.Contains(unix, "atotto") || strings.Contains(unix, "clipboard.WriteAll") || strings.Contains(unix, "clipboard.ReadAll") {
		t.Error("clipboard_system_unix.go darf atotto nicht nutzen")
	}
	if !strings.Contains(unix, "systemClipboard.write(text)") || !strings.Contains(unix, "systemClipboard.read()") {
		t.Error("clipboard_system_unix.go muss den Runner aufrufen")
	}
}

// TestClipboardGoListPerOS prüft mit der Go-Werkzeugkette, welche Dateien je
// Betriebssystem gebaut werden: Windows und macOS bekommen
// clipboard_system_other.go, Linux und FreeBSD clipboard_system_unix.go - nie beide.
// Ohne Go-Werkzeug oder bei Umgebungsfehlern (z. B. Modul-Cache fehlt) wird übersprungen.
func TestClipboardGoListPerOS(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		if _, statErr := os.Stat("/usr/local/go/bin/go"); statErr != nil {
			t.Skip("kein go-Werkzeug gefunden")
		}
		goBin = "/usr/local/go/bin/go"
	}
	cases := []struct {
		goos      string
		wantOther bool
	}{
		{"windows", true}, {"darwin", true}, {"linux", false}, {"freebsd", false},
	}
	for _, c := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		cmd := exec.CommandContext(ctx, goBin, "list", "-f", "{{join .GoFiles \" \"}}", ".")
		cmd.Env = append(os.Environ(), "GOOS="+c.goos, "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Skipf("go list für %s nicht möglich: %v\n%s", c.goos, err, out)
		}
		files := strings.Fields(string(out))
		has := func(name string) bool {
			for _, f := range files {
				if f == name {
					return true
				}
			}
			return false
		}
		if has("clipboard_system_other.go") != c.wantOther || has("clipboard_system_unix.go") == c.wantOther {
			t.Errorf("%s: other=%v unix=%v, erwartet other=%v unix=%v", c.goos,
				has("clipboard_system_other.go"), has("clipboard_system_unix.go"), c.wantOther, !c.wantOther)
		}
		if !has("clipboard_tool.go") || !has("clipboard_paste.go") {
			t.Errorf("%s: clipboard_tool.go und clipboard_paste.go müssen überall gebaut werden: %v", c.goos, files)
		}
	}
}

// TestClipboardTerminalWiring prüft die Verdrahtung ohne laufende Sitzung (die
// sich ohne echten SSH-Server nicht treiben lässt), im Quelltext ohne
// Kommentare:
//   - Run legt EINEN Tracker mit t.logf an, übergibt dessen record an die
//     Ausgabefilter und speichert am Ende hintNeeded() in clipboardHint
//   - die Statusseite setzt cmd.logf und gibt den Hinweis in terminalDoneMsg weiter
//   - die Oberfläche löscht den Hinweis in den drei Nachrichten und bei jeder Taste
func TestClipboardTerminalWiring(t *testing.T) {
	term := clipStripComments(t, "ssh_terminal.go")
	for _, want := range []string{
		"clipFailures:=newClipboardFailureTracker(t.logf)",
		"deferfunc(){t.clipboardHint.Store(clipFailures.hintNeeded());t.clipboardHintWayland.Store(clipFailures.hintWaylandOnly());}()",
		"attachOutputFiltersReporting(session,os.Stdout,os.Stderr,pasteMode,clipFailures)",
		"func(t*sshTerminalCmd)clipboardHintWaylandOnly()bool{returnt.clipboardHintWayland.Load();}",
		"func(t*sshTerminalCmd)clipboardHintNeeded()bool{returnt.clipboardHint.Load();}",
	} {
		if !strings.Contains(term, want) {
			t.Errorf("ssh_terminal.go enthält nicht %q", want)
		}
	}
	if strings.Count(term, "newClipboardFailureTracker(") != 1 {
		t.Error("ssh_terminal.go muss genau einen Tracker je Sitzung anlegen")
	}
	if strings.Contains(term, "attachOutputFilters(session") {
		t.Error("ssh_terminal.go nutzt noch den Filter ohne Fehlermeldung")
	}
	status := clipStripComments(t, "tui_status.go")
	for _, want := range []string{
		"cmd.logf=m.sshManager.logger.Warn",
		"returnterminalDoneMsg{err:err,clipboardHint:cmd.clipboardHintNeeded(),clipboardHintWayland:cmd.clipboardHintWaylandOnly(),}",
	} {
		if !strings.Contains(status, want) {
			t.Errorf("tui_status.go enthält nicht %q", want)
		}
	}
	// Die Taste löscht den Hinweis ganz am Anfang des Tasten-Handlers
	if !strings.Contains(status, "func(mAppModel)handleStatusKeys(msgtea.KeyMsg)(tea.Model,tea.Cmd){m.statusNotice=\"\"") {
		t.Error("handleStatusKeys muss den Hinweis als Erstes löschen")
	}
	ui := clipStripComments(t, "tui.go")
	if got := strings.Count(ui, `m.statusNotice=""`); got < 3 {
		t.Errorf("tui.go löscht den Hinweis %d-mal, erwartet mindestens 3 (terminalDoneMsg, sshKeyRemovedMsg, sshConnectedMsg)", got)
	}
	if !strings.Contains(ui, "ifmsg.clipboardHint{ifmsg.clipboardHintWayland{m.statusNotice=m.tr(txtClipboardToolMissingWayland);}else{m.statusNotice=m.tr(txtClipboardToolMissing);};}") {
		t.Error("tui.go setzt den Hinweis nicht aus terminalDoneMsg.clipboardHint/clipboardHintWayland")
	}
}

// TestClipboardTerminalCmdHintDefault prüft den Anfangszustand der Sitzung:
// Ohne Fehler meldet sie keinen Hinweis; das Merkmal ist atomar lesbar.
func TestClipboardTerminalCmdHintDefault(t *testing.T) {
	cmd := &sshTerminalCmd{}
	if cmd.clipboardHintNeeded() {
		t.Error("neue Sitzung darf keinen Hinweis melden")
	}
	cmd.clipboardHint.Store(true)
	if !cmd.clipboardHintNeeded() {
		t.Error("gesetzter Hinweis wird nicht gelesen")
	}
	// Jede Sitzung hat ihr eigenes Merkmal (einmal je Terminal-Sitzung)
	if (&sshTerminalCmd{}).clipboardHintNeeded() {
		t.Error("das Merkmal darf nicht zwischen Sitzungen geteilt werden")
	}
}
