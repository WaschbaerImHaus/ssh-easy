// Paket main - Tests: Massenbefehle per Exec, reine Funktionen (Build 92)
//
// Prüft die Bausteine aus filemanager_exec.go, die ohne Verbindung testbar sind:
//   - parseBulkProbe: Welche Ausgabe der Prüfung welchen Massenbefehl freigibt
//     (rm nur GNU coreutils, mkdir GNU oder uutils; BusyBox, Cygwin, MSYS und
//     jede unklare Ausgabe geben nichts frei)
//   - validBulkPath, bulkChildPath, bulkInput: Pfadprüfungen vor jedem Befehl
//     (Angriffe: "..", ".", Trennzeichen, NUL, Zeilenumbruch, relative und
//     unbereinigte Pfade, Wurzel, zu große Eingabe)
//   - bulkCommandText: nur feste Befehlstexte, unbekannte Werte liefern nichts
//   - bulkLogText: Serverausgabe wird bereinigt und gekürzt
//   - sftpFS ohne Verbindung und bulkExecerOf (Lokaler PC bietet nie Massenbefehle)
//
// Der Rest (Löschen, Anlegen, echter Server) steht in
// filemanager_bulk_delete_test.go, filemanager_dirbatch_test.go und
// filemanager_exec_sftpfs_test.go.
//
// @author Kurt Ingwer
// @date   2026-12-01 19:52
package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// bulkKeepVars merkt die Grenzen und Schalter der Massenbefehle und stellt
// sie am Ende des Tests wieder her.
func bulkKeepVars(t *testing.T) {
	t.Helper()
	enabled, probe, killWait, maxInput, mkdirMin := bulkEnabled, bulkProbeTimeout, bulkKillProbeWait, bulkMaxInputBytes, bulkMkdirMin
	t.Cleanup(func() {
		bulkEnabled, bulkProbeTimeout, bulkKillProbeWait, bulkMaxInputBytes, bulkMkdirMin = enabled, probe, killWait, maxInput, mkdirMin
	})
}

// TestParseBulkProbe - Welche Ausgabe der Prüfung gibt welchen Befehl frei.
// Kernregeln: rm NUR aus GNU coreutils (für uutils rm ist der Verzicht auf die
// eigene Kettenprüfung nicht belegt), mkdir aus GNU oder uutils, die erste
// Zeile muss genau "Linux" sein (Cygwin/MSYS/BSD nie), BusyBox liefert keine
// Versionszeile. Randfälle: leer, CRLF, Leerzeichen vor der Zeile, Zeile ohne
// Versionsnummer, Versionszeile an der Stelle der ersten Zeile.
func TestParseBulkProbe(t *testing.T) {
	cases := []struct {
		name       string
		out        string
		rm, mkdir  bool
		wantReason bool
	}{
		{"GNU rm und mkdir", "Linux\nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", true, true, false},
		{"GNU rm, uutils mkdir (Ubuntu 26.04)", "Linux\nrm (GNU coreutils) 9.7\nmkdir (uutils coreutils) 0.10.0\n", true, true, false},
		{"uutils rm und mkdir: nur mkdir", "Linux\nrm (uutils coreutils) 0.10.0\nmkdir (uutils coreutils) 0.10.0\n", false, true, false},
		{"nur uutils rm", "Linux\nrm (uutils coreutils) 0.10.0\n", false, false, false},
		{"BusyBox ohne Versionszeilen", "Linux\n", false, false, false},
		{"BusyBox ohne Zeilenumbruch", "Linux", false, false, false},
		{"GNU rm, BusyBox mkdir", "Linux\nrm (GNU coreutils) 9.4\nmkdir (BusyBox v1.36.1)\n", true, false, false},
		{"nur rm gemeldet", "Linux\nrm (GNU coreutils) 9.4\n", true, false, false},
		{"nur mkdir gemeldet", "Linux\nmkdir (GNU coreutils) 9.4\n", false, true, false},
		{"Reihenfolge egal", "Linux\nmkdir (GNU coreutils) 9.4\nrm (GNU coreutils) 9.4\n", true, true, false},
		{"CRLF-Zeilenenden", "Linux\r\nrm (GNU coreutils) 9.4\r\nmkdir (GNU coreutils) 9.4\r\n", true, true, false},
		{"Cygwin", "CYGWIN_NT-10.0\nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"MSYS", "MSYS_NT-10.0-22631\nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"MINGW", "MINGW64_NT-10.0\nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"Leerzeichen vor Linux", " Linux\nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"Leerzeichen nach Linux", "Linux \nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"kleingeschrieben", "linux\nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"Linux als Wortanfang", "LinuxFoo\nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"Darwin", "Darwin\nrm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"FreeBSD", "FreeBSD\n", false, false, true},
		{"leer", "", false, false, true},
		{"nur Zeilenumbruch", "\n", false, false, true},
		{"Versionszeile statt Linux", "rm (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, false, true},
		{"Versionszeile ohne Versionsnummer", "Linux\nrm (GNU coreutils)\nmkdir (GNU coreutils)\n", false, false, false},
		{"Leerzeichen vor der Versionszeile", "Linux\n rm (GNU coreutils) 9.4\n mkdir (GNU coreutils) 9.4\n", false, false, false},
		{"fremdes Programm mit gleichem Ende", "Linux\nxrm (GNU coreutils) 9.4\nxmkdir (GNU coreutils) 9.4\n", false, false, false},
		{"Programm falsch zugeordnet", "Linux\nmkdir (GNU coreutils) 9.4\nmkdir (GNU coreutils) 9.4\n", false, true, false},
		{"rm mit mkdir-Text", "Linux\nrm (mkdir (GNU coreutils) 9.4\n", false, false, false},
		{"GNU rm-Name in anderem Programm", "Linux\nrmdir (GNU coreutils) 9.4\n", false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rm, mkdir, why := parseBulkProbe(c.out)
			if rm != c.rm || mkdir != c.mkdir {
				t.Errorf("parseBulkProbe(%q) = rm %v, mkdir %v, erwartet rm %v, mkdir %v", c.out, rm, mkdir, c.rm, c.mkdir)
			}
			if (why != "") != c.wantReason {
				t.Errorf("Grund = %q, Grund erwartet: %v", why, c.wantReason)
			}
		})
	}
}

// TestParseBulkProbeReasonIsFixedText - Der Grund fürs Log ist ein fester Text
// und enthält nie Serverausgabe (Angriff: Steuerzeichen und Escape-Folgen in der
// ersten Zeile dürfen nicht ins Log gelangen).
func TestParseBulkProbeReasonIsFixedText(t *testing.T) {
	evil := "CYGWIN\x1b[2J\x07evil\nrm (GNU coreutils) 9\n"
	rm, mkdir, why := parseBulkProbe(evil)
	if rm || mkdir {
		t.Fatalf("freigegeben: rm %v, mkdir %v", rm, mkdir)
	}
	if why == "" || strings.ContainsAny(why, "\x1b\x07") || strings.Contains(why, "evil") || strings.Contains(why, "CYGWIN") {
		t.Errorf("Grund enthält Serverausgabe: %q", why)
	}
}

// TestValidBulkPath - Ein Pfad für einen Massenbefehl ist absolut, bereinigt,
// nicht "/" und ohne NUL, Zeilenumbruch und Wagenrücklauf. Gültige Pfade gehen
// durch, auch mit führendem "-", Leerzeichen, Umlauten und Punkten.
func TestValidBulkPath(t *testing.T) {
	valid := []string{
		"/a", "/home/a/projekt", "/a/b/c", "/-rf", "/a/-n", "/a b/c d", "/Bücher/ä", "/.hidden", "/a/..a", "/a/a..",
		"/a/" + strings.Repeat("x", 255), "/a\\b", "/a:b", "/a\tb", "/a*b?c",
	}
	for _, p := range valid {
		if !validBulkPath(p) {
			t.Errorf("validBulkPath(%q) = false, erwartet true", p)
		}
	}
	invalid := map[string]string{
		"":              "leer",
		"/":             "Wurzel",
		"a":             "relativ",
		"a/b":           "relativ mit Trenner",
		"./a":           "relativ mit Punkt",
		"-rf":           "wie eine Option",
		".":             "Punkt",
		"..":            "zwei Punkte",
		"/..":           "Wurzel-Elternverzeichnis (nicht bereinigt)",
		"/a/..":         "endet auf ..",
		"/a/../b":       "enthält ..",
		"/a/./b":        "enthält .",
		"/a/.":          "endet auf .",
		"/a//b":         "doppelter Trenner",
		"//a":           "doppelter Trenner am Anfang",
		"/a/":           "endet auf /",
		"/a/b/":         "endet auf / (tiefer)",
		"/a\x00b":       "NUL",
		"/a\nb":         "Zeilenumbruch",
		"/a\rb":         "Wagenrücklauf",
		"/a\n":          "Zeilenumbruch am Ende",
		"\n/a":          "Zeilenumbruch am Anfang",
		"/a\x00":        "NUL am Ende",
		"/a/b\n/etc":    "zwei Pfade in einem",
		"/a/b\x00/etc":  "zwei Pfade per NUL",
		" /a":           "Leerzeichen vor dem Pfad",
		"~":             "Tilde",
		"~/a":           "Tilde als Heimat",
		"\\\\server\\a": "Windows-UNC",
	}
	for p, why := range invalid {
		if validBulkPath(p) {
			t.Errorf("validBulkPath(%q) = true (%s), erwartet false", p, why)
		}
	}
}

// TestBulkChildPath - Der Pfad eines Eintrags ist exakt Verzeichnis + "/" +
// Name. Abgelehnt werden unsichere Namen und unsaubere Verzeichnisse; die
// Wurzel als Verzeichnis ergibt "/name" (nie "//name").
func TestBulkChildPath(t *testing.T) {
	type pair struct{ dir, name, want string }
	good := []pair{
		{"/home/a", "projekt", "/home/a/projekt"},
		{"/", "name", "/name"},
		{"/home/a", "-rf", "/home/a/-rf"},
		{"/home/a", "--no-preserve-root", "/home/a/--no-preserve-root"},
		{"/home/a", "a b", "/home/a/a b"},
		{"/home/a", ".hidden", "/home/a/.hidden"},
		{"/home/a", "..a", "/home/a/..a"},
		{"/home/a", "a..", "/home/a/a.."},
		{"/home/a", "Bücher", "/home/a/Bücher"},
		{"/home/a", strings.Repeat("n", 255), "/home/a/" + strings.Repeat("n", 255)},
		{"/a", "b:c", "/a/b:c"},
	}
	for _, c := range good {
		got, ok := bulkChildPath(c.dir, c.name)
		if !ok || got != c.want {
			t.Errorf("bulkChildPath(%q, %q) = %q, %v - erwartet %q", c.dir, c.name, got, ok, c.want)
		}
	}
	badNames := map[string]string{
		"":         "leer",
		".":        "Punkt",
		"..":       "zwei Punkte",
		"a/b":      "Trenner",
		"/a":       "absolut",
		"a/":       "endet auf /",
		"a\\b":     "Backslash",
		"\\":       "nur Backslash",
		"a\x00b":   "NUL",
		"a\nb":     "Zeilenumbruch",
		"a\rb":     "Wagenrücklauf",
		"a\tb":     "Tabulator (Steuerzeichen)",
		"a\x1bb":   "ESC",
		"a\x7fb":   "DEL",
		"a\u0085b": "NEL (C1-Steuerzeichen)",
		"../b":     "Elternverzeichnis davor",
		"b/..":     "Elternverzeichnis dahinter",
	}
	for name, why := range badNames {
		if p, ok := bulkChildPath("/home/a", name); ok {
			t.Errorf("bulkChildPath(\"/home/a\", %q) = %q (%s), erwartet Ablehnung", name, p, why)
		}
		if p, ok := bulkChildPath("/", name); ok {
			t.Errorf("bulkChildPath(\"/\", %q) = %q (%s), erwartet Ablehnung", name, p, why)
		}
	}
	badDirs := map[string]string{
		"":           "leer",
		"home/a":     "relativ",
		".":          "Punkt",
		"..":         "zwei Punkte",
		"/home/a/":   "endet auf /",
		"/home//a":   "doppelter Trenner",
		"/home/./a":  "enthält .",
		"/home/../a": "enthält ..",
		"/home/a\n":  "Zeilenumbruch",
		"/home/\x00": "NUL",
		"/home/a\r":  "Wagenrücklauf",
		"//":         "doppelte Wurzel",
	}
	for dir, why := range badDirs {
		if p, ok := bulkChildPath(dir, "x"); ok {
			t.Errorf("bulkChildPath(%q, \"x\") = %q (%s), erwartet Ablehnung", dir, p, why)
		}
	}
}

// TestBulkChildPathNeverEscapesDirectory - Für jede Namenskombination liegt ein
// angenommener Pfad direkt unter dem Verzeichnis (Elternverzeichnis und Name
// stimmen), nie darüber oder daneben. Zufällige Kombinationen aus
// Trennern, Punkten und Buchstaben (feste Reihenfolge, kein Zufall).
func TestBulkChildPathNeverEscapesDirectory(t *testing.T) {
	parts := []string{"a", ".", "..", "/", "\\", "-", " ", "\n", "\x00", "b"}
	count := 0
	var walk func(prefix string, depth int)
	walk = func(prefix string, depth int) {
		if depth > 0 {
			for _, dir := range []string{"/srv/x", "/"} {
				p, ok := bulkChildPath(dir, prefix)
				if !ok {
					continue
				}
				count++
				if !validBulkPath(p) {
					t.Errorf("bulkChildPath(%q, %q) = %q ist kein gültiger Pfad", dir, prefix, p)
				}
				if strings.Contains(prefix, "/") || prefix == "." || prefix == ".." {
					t.Errorf("bulkChildPath(%q, %q) nahm einen unsicheren Namen an: %q", dir, prefix, p)
				}
				wantDir := dir
				if got := p[:strings.LastIndex(p, "/")]; got != strings.TrimSuffix(wantDir, "/") {
					t.Errorf("Pfad %q liegt nicht direkt unter %q", p, dir)
				}
			}
		}
		if depth == 4 {
			return
		}
		for _, part := range parts {
			walk(prefix+part, depth+1)
		}
	}
	walk("", 0)
	if count == 0 {
		t.Error("kein Name angenommen: Test prüft nichts")
	}
}

// TestBulkInput - Die NUL-getrennte Eingabe für xargs -0: jeder Pfad endet auf
// ein NUL, die Reihenfolge bleibt. Abgelehnt (errBulkPath): leere Liste, ein
// ungültiger Pfad irgendwo in der Liste (dann nichts), zu große Eingabe. Die
// Grenze gilt genau: bulkMaxInputBytes Bytes sind erlaubt, ein Byte mehr nicht.
func TestBulkInput(t *testing.T) {
	bulkKeepVars(t)
	got, err := bulkInput([]string{"/a/x", "/a/-rf", "/b c"})
	if err != nil {
		t.Fatalf("gültige Liste: %v", err)
	}
	if want := "/a/x\x00/a/-rf\x00/b c\x00"; string(got) != want {
		t.Errorf("Eingabe = %q, erwartet %q", got, want)
	}
	for name, list := range map[string][]string{
		"leer":                 nil,
		"leere Liste":          {},
		"leerer Pfad":          {""},
		"relativ":              {"a/b"},
		"Wurzel":               {"/"},
		"Punkte":               {"/a/.."},
		"ungültig am Ende":     {"/a/x", "/a/y\n"},
		"ungültig am Anfang":   {"/a\x00/etc", "/a/y"},
		"ungereinigt in Mitte": {"/a/x", "/a/./y", "/a/z"},
	} {
		in, err := bulkInput(list)
		if !errors.Is(err, errBulkPath) || in != nil {
			t.Errorf("%s: bulkInput = %q, %v - erwartet errBulkPath ohne Eingabe", name, in, err)
		}
	}
	// Grenze: "/ab" + NUL = 4 Bytes
	bulkMaxInputBytes = 8
	if _, err := bulkInput([]string{"/ab", "/cd"}); err != nil {
		t.Errorf("genau am Limit (8 Bytes): %v", err)
	}
	if _, err := bulkInput([]string{"/ab", "/cde"}); !errors.Is(err, errBulkPath) {
		t.Errorf("ein Byte über dem Limit: %v, erwartet errBulkPath", err)
	}
	if _, err := bulkInput([]string{"/abcdefghijk"}); !errors.Is(err, errBulkPath) {
		t.Errorf("ein einzelner zu langer Pfad: %v, erwartet errBulkPath", err)
	}
}

// TestBulkCommandText - Es gibt nur zwei feste Texte; ein unbekannter Wert
// liefert nichts (nie ein zusammengesetzter oder leerer Befehl). Beide Texte
// enthalten "--" vor den Pfaden (ein Name mit führendem "-" ist so nie eine
// Option), rm trägt --one-file-system (kein Verlassen des Dateisystems) und
// mkdir kein -p (nie in Vorhandenes schreiben). Die Pfade stehen nie im Befehl.
// Audit Build 92: Beide Texte wechseln vor xargs per "cd -P" in das erste
// stdin-Verzeichnis und belegen es mit "pwd -P" (Exit 92); nur rm verlangt
// danach die Prüfdatei als reguläre Datei ohne Symlink (Exit 93). Der Befehl
// endet in "exec xargs" (kein weiterer Prozess dazwischen, KILL trifft xargs).
// Der Text bleibt frei von "!" (History-Ersetzung der csh) und ohne
// Anführungszeichen außer dem äußeren Paar.
func TestBulkCommandText(t *testing.T) {
	rm, ok := bulkCommandText(bulkRemoveTree)
	if !ok || rm != bulkRemoveCommand {
		t.Errorf("bulkRemoveTree = %q, %v", rm, ok)
	}
	mk, ok := bulkCommandText(bulkMakeDirs)
	if !ok || mk != bulkMkdirCommand {
		t.Errorf("bulkMakeDirs = %q, %v", mk, ok)
	}
	for _, unknown := range []bulkCommand{0, -1, 3, 4, 99, 1 << 20} {
		if text, ok := bulkCommandText(unknown); ok || text != "" {
			t.Errorf("bulkCommandText(%d) = %q, %v - erwartet leer und false", unknown, text, ok)
		}
	}
	for name, text := range map[string]string{"rm": rm, "mkdir": mk} {
		if !strings.HasSuffix(text, " --'") {
			t.Errorf("%s: Befehl endet nicht auf \" --'\" (Namen mit führendem - wären Optionen): %q", name, text)
		}
		if !strings.Contains(text, "xargs -0 ") {
			t.Errorf("%s: Pfade nicht NUL-getrennt über xargs -0: %q", name, text)
		}
		if !strings.HasPrefix(text, "sh -c 'LC_ALL=C; export LC_ALL; IFS= read -r d || exit 90; cd -P -- \"$d\" || exit 91; [ \"$(pwd -P)\" = \"$d\" ] || exit 92; ") {
			t.Errorf("%s: Befehl nicht Login-Shell-unabhängig, ohne LC_ALL=C oder ohne festes Arbeitsverzeichnis (read, cd -P, pwd -P): %q", name, text)
		}
		if !strings.Contains(text, "; exec xargs -0 ") {
			t.Errorf("%s: Befehl endet nicht in \"exec xargs -0\": %q", name, text)
		}
		// Außer dem äußeren Paar '...' kein Anführungszeichen ', kein Umbruch,
		// kein Platzhalter und kein ! (csh-History); $ und " nur in den
		// bekannten Kopfteilen "$d" und "$(pwd -P)" bzw. "./$p"
		inner := strings.TrimSuffix(strings.TrimPrefix(text, "sh -c '"), "'")
		if strings.ContainsAny(inner, "'%{}`\n!") {
			t.Errorf("%s: Platzhalter, Hochkomma, Umbruch oder ! im festen Text: %q", name, text)
		}
		for _, lit := range []string{"\"$d\"", "\"$(pwd -P)\"", "\"./$p\""} {
			inner = strings.ReplaceAll(inner, lit, "")
		}
		if strings.ContainsAny(inner, "$\"") {
			t.Errorf("%s: unbekannte Variable oder Anführungszeichen im festen Text: %q", name, text)
		}
	}
	if !strings.Contains(rm, " rm -rf --one-file-system -- ") && !strings.HasSuffix(rm, " rm -rf --one-file-system --'") {
		t.Errorf("rm-Befehl ohne rm -rf --one-file-system --: %q", rm)
	}
	if strings.Contains(rm, "--no-preserve-root") {
		t.Errorf("rm-Befehl hebt den Schutz der Wurzel auf: %q", rm)
	}
	if !strings.HasSuffix(mk, " mkdir -m 0700 --'") {
		t.Errorf("mkdir-Befehl ohne -m 0700 --: %q", mk)
	}
	if strings.Contains(mk, " -p") || strings.Contains(mk, "--parents") {
		t.Errorf("mkdir-Befehl mit -p (würde Vorhandenes still hinnehmen): %q", mk)
	}
	// rm: Prüfdatei (zweite Zeile) als reguläre Datei ohne Symlink, Exit 93;
	// mkdir liest keine zweite Zeile
	for _, want := range []string{"IFS= read -r p || exit 90", "[ -f \"./$p\" ] || exit 93", "[ -h \"./$p\" ] && exit 93"} {
		if !strings.Contains(rm, want) {
			t.Errorf("rm-Befehl ohne Prüfdatei-Prüfung %q: %q", want, rm)
		}
		if strings.Contains(mk, want) {
			t.Errorf("mkdir-Befehl mit Prüfdatei-Prüfung %q: %q", want, mk)
		}
	}
	// Die Kopfprüfung steht VOR xargs (nichts läuft vor der Prüfung)
	for name, text := range map[string]string{"rm": rm, "mkdir": mk} {
		if strings.Index(text, "exit 92") > strings.Index(text, "xargs") {
			t.Errorf("%s: pwd-Prüfung steht nicht vor xargs: %q", name, text)
		}
	}
	if strings.Index(rm, "exit 93") > strings.Index(rm, "xargs") {
		t.Errorf("rm: Prüfdatei-Prüfung steht nicht vor xargs: %q", rm)
	}
	// Die Prüfung ist ein dritter fester Text, kein Massenbefehl
	if !strings.Contains(bulkProbeCommand, "uname -s") || !strings.Contains(bulkProbeCommand, "rm --version") || !strings.Contains(bulkProbeCommand, "mkdir --version") {
		t.Errorf("Prüfbefehl liest nicht uname, rm und mkdir: %q", bulkProbeCommand)
	}
}

// TestBulkLogText - Text vom Server (stderr, Fehler) ist im Log bereinigt und
// gekürzt: keine Steuerzeichen, keine Umbrüche, höchstens 300 Zeichen plus
// Auslassung, gültiges UTF-8. Angriffe: Escape-Folgen, Umlenkung des Textes
// (U+202E), ungültige Bytes, sehr lange Zeilen.
func TestBulkLogText(t *testing.T) {
	rlo := string(rune(0x202e))
	in := "rm: cannot remove \x1b[2J\x07'x'\nline2\r\x00" + rlo + "end\xff\xfe"
	out := bulkLogText(in)
	if strings.ContainsAny(out, "\x1b\x07\n\r\x00") || strings.Contains(out, rlo) {
		t.Errorf("Steuerzeichen im Log: %q", out)
	}
	if !utf8.ValidString(out) {
		t.Errorf("kein gültiges UTF-8: %q", out)
	}
	if !strings.Contains(out, "rm: cannot remove") {
		t.Errorf("lesbarer Teil fehlt: %q", out)
	}
	if got := bulkLogText(""); got != "" {
		t.Errorf("leer = %q", got)
	}
	short := strings.Repeat("ä", 300)
	if got := bulkLogText(short); got != short {
		t.Errorf("genau 300 Zeichen wurden verändert (%d Zeichen)", utf8.RuneCountInString(got))
	}
	long := bulkLogText(strings.Repeat("x", 10000))
	if n := utf8.RuneCountInString(long); n != 301 || !strings.HasSuffix(long, "…") {
		t.Errorf("langer Text: %d Zeichen, Ende %q - erwartet 300 + Auslassung", n, long[max(0, len(long)-6):])
	}
	// Kürzen schneidet nie mitten in ein Zeichen
	wide := bulkLogText(strings.Repeat("中", 5000))
	if !utf8.ValidString(wide) || utf8.RuneCountInString(wide) != 301 {
		t.Errorf("breite Zeichen: %d Zeichen, gültig %v", utf8.RuneCountInString(wide), utf8.ValidString(wide))
	}
}

// TestSFTPFSBulkWithoutConnection - Ein sftpFS ohne SSH-Verbindung (Fake-Zustand)
// bietet nie Massenbefehle an und führt nie einen aus, auch kein Absturz.
func TestSFTPFSBulkWithoutConnection(t *testing.T) {
	bulkKeepVars(t)
	fsys := &sftpFS{}
	for _, cmd := range []bulkCommand{bulkRemoveTree, bulkMakeDirs, bulkCommand(0), bulkCommand(77)} {
		ok, note, err := fsys.bulkAvailable(context.Background(), cmd)
		if ok || note != "" || err != nil {
			t.Errorf("bulkAvailable(%d) = %v, %q, %v - erwartet false ohne Meldung", cmd, ok, note, err)
		}
		if err := fsys.runBulk(context.Background(), cmd, []string{"/a/b"}); !errors.Is(err, errBulkUnsupported) {
			t.Errorf("runBulk(%d) ohne Verbindung = %v, erwartet errBulkUnsupported", cmd, err)
		}
	}
	// Abgeschaltet: auch ohne Verbindung nichts, und der Aufrufer sieht keinen Fehler
	bulkEnabled = false
	if ok, _, err := fsys.bulkAvailable(context.Background(), bulkRemoveTree); ok || err != nil {
		t.Errorf("bulkEnabled = false: %v, %v", ok, err)
	}
}

// bulkSpyFS ist ein Dateisystem, das Massenbefehle anbietet (nur für den Test
// von bulkExecerOf).
type bulkSpyFS struct{ *memFS }

func (b *bulkSpyFS) bulkAvailable(context.Context, bulkCommand) (bool, string, error) {
	return true, "", nil
}
func (b *bulkSpyFS) runBulk(context.Context, bulkCommand, []string) error { return nil }

// TestBulkExecerOf - Nur Dateisysteme, die bulkExecer sind, bekommen
// Massenbefehle; der Lokale PC und der Speicher-Fake nie. Mit bulkEnabled =
// false gibt es keinen Ausführer mehr. Der Lokale PC kann das Interface nicht
// einmal erfüllen (Regel: nur Server, nie der Lokale PC).
func TestBulkExecerOf(t *testing.T) {
	bulkKeepVars(t)
	local, _ := newLocalTestFS(t)
	if bulkExecerOf(local) != nil {
		t.Error("localFS bietet Massenbefehle an")
	}
	if _, ok := any(local).(bulkExecer); ok {
		t.Error("localFS implementiert bulkExecer")
	}
	if bulkExecerOf(newMemFS("/home/a")) != nil {
		t.Error("memFS bietet Massenbefehle an")
	}
	if bulkExecerOf(nil) != nil {
		t.Error("nil bietet Massenbefehle an")
	}
	spy := &bulkSpyFS{newMemFS("/home/a")}
	if bulkExecerOf(spy) == nil {
		t.Error("bulkExecer wird nicht erkannt")
	}
	if bulkExecerOf(&sftpFS{}) == nil {
		t.Error("sftpFS wird nicht als bulkExecer erkannt")
	}
	bulkEnabled = false
	if bulkExecerOf(spy) != nil || bulkExecerOf(&sftpFS{}) != nil {
		t.Error("bulkEnabled = false: trotzdem ein Ausführer")
	}
}
