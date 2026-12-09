//go:build !windows

// Paket main - Tests: feste rsync-Befehle der Direktübertragung mit echter
// Shell und echtem rsync (Build 94, T6)
//
// Führt directRsyncServerCommand und directRsyncRemoteCommand lokal mit
// /bin/sh und dem installierten rsync aus (fehlt rsync: Skip). Der
// Remote-Befehl bekommt ein ssh-Ersatzprogramm im PATH, das den Befehl
// einfach lokal ausführt - so prüft der Test, dass die rsync-Parameter
// stimmen, ohne Netz und ohne Server. Geprüft werden Kopfprüfung (Exit 90 bis
// 92), Listenübertragung mit --from0, Rechte (D0700, -p, -t), Symlinks, keine
// Geräte, kein --delete, nie --remove-source-files und schwierige Namen und
// Pfade (Leerzeichen, führender Bindestrich, Doppelpunkt im Zielpfad).
//
// @author Kurt Ingwer
// @date   2026-12-08 16:20
package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// dxShellEnv ist ein Aufbau für den lokalen Lauf der rsync-Befehle.
type dxShellEnv struct {
	root, src, dst, job string
}

// dxRequireRsync überspringt den Test ohne rsync und liefert den Pfad.
func dxRequireRsync(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("rsync nicht installiert")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh nicht gefunden")
	}
	return p
}

// newDXShellEnv legt Quelle, Ziel (mit Leerzeichen und Doppelpunkt im Namen)
// und Auftragsordner in einem kanonischen Temp-Ordner an.
func newDXShellEnv(t *testing.T) *dxShellEnv {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &dxShellEnv{root: root, src: filepath.Join(root, "quelle"), dst: filepath.Join(root, "ziel: mit Leerzeichen"), job: filepath.Join(root, ".ssh-easy-xfer-0123456789abcdef")}
	for _, d := range []string{e.src, e.dst, e.job} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// write legt eine Datei mit Inhalt, Rechten und Zeit an.
func (e *dxShellEnv) write(t *testing.T, rel, content string, mode os.FileMode, mtime time.Time) {
	t.Helper()
	p := filepath.Join(e.src, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// list schreibt die NUL-getrennte Dateiliste in den Auftragsordner.
func (e *dxShellEnv) list(t *testing.T, names ...string) {
	t.Helper()
	data := strings.Join(names, "\x00") + "\x00"
	if err := os.WriteFile(filepath.Join(e.job, "list"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// input liefert stdin des Befehls (Auftragsordner, Quelle, Ziel).
func (e *dxShellEnv) input() string { return e.job + "\n" + e.src + "\n" + e.dst + "\n" }

// dxShellResult ist das Ergebnis eines Laufs.
type dxShellResult struct {
	stdout, stderr string
	code           int
}

// dxRunShell führt den festen Befehl wie ein SSH-Exec aus: /bin/sh -c "<Befehl>".
func dxRunShell(t *testing.T, command, stdin string, extraPath string) dxShellResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.Env = os.Environ()
	if extraPath != "" {
		cmd.Env = append(cmd.Env, "PATH="+extraPath+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	err := cmd.Run()
	res := dxShellResult{stdout: out.String(), stderr: errb.String()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		res.code = exitErr.ExitCode()
	default:
		t.Fatalf("Befehl nicht startbar: %v", err)
	}
	return res
}

// dxFakeSSH legt ein ssh-Ersatzprogramm an, das Optionen und Host
// überspringt und den Rest lokal ausführt, und liefert dessen Ordner.
func dxFakeSSH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
# Test-Ersatz für ssh: Optionen (-F datei) und Host überspringen, Rest lokal ausführen
while [ $# -gt 0 ]; do
	case "$1" in
		-F|-o|-p|-l|-i) shift 2 ;;
		-*) shift ;;
		*) break ;;
	esac
done
shift
exec "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// tree liefert alle Pfade unter dir (relativ, sortiert; Verzeichnisse mit "/").
func dxTree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		if info.IsDir() {
			rel += "/"
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// dxFillSource baut den Testbaum der Quelle.
func (e *dxShellEnv) fill(t *testing.T) {
	t.Helper()
	old := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	e.write(t, "projekt/main.go", "package main", 0o640, old)
	e.write(t, "projekt/lib/x.go", "x", 0o644, old)
	e.write(t, "notiz.txt", "hallo", 0o600, old)
	e.write(t, "-minus.txt", "minus", 0o644, old)
	e.write(t, "mit leer zeichen.txt", "leer", 0o644, old)
	e.write(t, "geheim.txt", "nicht kopieren", 0o644, old)
	e.write(t, "projekt2/y.txt", "nicht gelistet", 0o644, old)
	if err := os.Symlink("main.go", filepath.Join(e.src, "projekt", "aktuell")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(e.src, "projekt", "absolut")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(e.src, "projekt", "pipe"), 0o644); err != nil {
		t.Logf("mkfifo nicht möglich: %v", err)
	}
	if err := os.Chmod(filepath.Join(e.src, "projekt"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(e.src, "projekt"), old, old); err != nil {
		t.Fatal(err)
	}
}

// check prüft das Ergebnis der Übertragung gegen die Erwartung.
func (e *dxShellEnv) check(t *testing.T) {
	t.Helper()
	got := strings.Join(dxTree(t, e.dst), "|")
	want := strings.Join([]string{"-minus.txt", "mit leer zeichen.txt", "notiz.txt", "projekt/", "projekt/absolut", "projekt/aktuell", "projekt/lib/", "projekt/lib/x.go", "projekt/main.go"}, "|")
	if got != want {
		t.Errorf("Ziel = %s\nerwartet %s", got, want)
	}
	for rel, content := range map[string]string{"notiz.txt": "hallo", "-minus.txt": "minus", "mit leer zeichen.txt": "leer", "projekt/main.go": "package main", "projekt/lib/x.go": "x"} {
		if b, err := os.ReadFile(filepath.Join(e.dst, rel)); err != nil || string(b) != content {
			t.Errorf("%s = %q (%v), erwartet %q", rel, b, err, content)
		}
	}
	// Rechte: Verzeichnisse 0700 (D0700), Dateien wie in der Quelle (-p), Zeit (-t)
	for _, rel := range []string{"projekt", "projekt/lib"} {
		info, err := os.Stat(filepath.Join(e.dst, rel))
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: Rechte %v (%v), erwartet 0700", rel, info.Mode().Perm(), err)
		}
	}
	for rel, mode := range map[string]os.FileMode{"projekt/main.go": 0o640, "notiz.txt": 0o600, "projekt/lib/x.go": 0o644} {
		info, err := os.Stat(filepath.Join(e.dst, rel))
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: Rechte %v (%v), erwartet %v", rel, info.Mode().Perm(), err, mode)
		}
		if err == nil && !info.ModTime().Equal(time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)) {
			t.Errorf("%s: Zeit %v, erwartet die Zeit der Quelle", rel, info.ModTime())
		}
	}
	// Symlinks bleiben Symlinks mit demselben Ziel
	for rel, target := range map[string]string{"projekt/aktuell": "main.go", "projekt/absolut": "/etc/hostname"} {
		if got, err := os.Readlink(filepath.Join(e.dst, rel)); err != nil || got != target {
			t.Errorf("Symlink %s -> %q (%v), erwartet %q", rel, got, err, target)
		}
	}
	// Quelle unverändert (nie --remove-source-files)
	for _, rel := range []string{"projekt/main.go", "notiz.txt", "geheim.txt", "projekt2/y.txt"} {
		if _, err := os.Lstat(filepath.Join(e.src, rel)); err != nil {
			t.Errorf("Quelle %s fehlt: %v", rel, err)
		}
	}
}

// TestDirectShellServerCommandWithRealRsync führt den Server-Befehl (gleiches
// Konto) mit echtem rsync aus: nur die gelisteten Namen kommen an (auch mit
// Leerzeichen und führendem Bindestrich), ein gelistetes Verzeichnis samt
// Inhalt, Rechte/Zeit/Symlinks wie erwartet, die Pipe nicht (kein -D), ein
// vorhandener fremder Eintrag im Ziel bleibt (kein --delete), die Quelle
// bleibt unberührt, und die Ausgabe lässt sich mit rsyncOutput auswerten.
func TestDirectShellServerCommandWithRealRsync(t *testing.T) {
	dxRequireRsync(t)
	e := newDXShellEnv(t)
	e.fill(t)
	e.list(t, "projekt", "notiz.txt", "-minus.txt", "mit leer zeichen.txt")
	if err := os.WriteFile(filepath.Join(e.dst, "fremd.txt"), []byte("bleibt"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := dxRunShell(t, directRsyncServerCommand, e.input(), "")
	if res.code != 0 {
		t.Fatalf("Exit %d, stderr: %s", res.code, res.stderr)
	}
	// fremd.txt bleibt: kein --delete
	if b, err := os.ReadFile(filepath.Join(e.dst, "fremd.txt")); err != nil || string(b) != "bleibt" {
		t.Errorf("fremd.txt = %q (%v), erwartet unverändert (kein --delete)", b, err)
	}
	_ = os.Remove(filepath.Join(e.dst, "fremd.txt"))
	e.check(t)

	// Ausgabe: Namen und Fortschritt werden von rsyncOutput ausgewertet
	var ev dxRsyncEvents
	out := ev.out()
	_, _ = out.Write([]byte(res.stdout))
	if len(ev.names) == 0 || len(ev.progress) == 0 {
		t.Errorf("Ausgabe nicht auswertbar: Namen %v, Fortschritt %v\n%q", ev.names, ev.progress, res.stdout)
	}
	joined := strings.Join(ev.names, "|")
	for _, want := range []string{"projekt/main.go", "notiz.txt", "-minus.txt", "mit leer zeichen.txt"} {
		if !strings.Contains(joined, want) {
			t.Errorf("Name %q fehlt in der Ausgabe: %v", want, ev.names)
		}
	}
}

// TestDirectShellRemoteCommandWithRealRsync führt den Remote-Befehl mit
// echtem rsync aus, ssh ist ein Ersatz im PATH (führt den Befehl lokal aus).
// Prüft, dass alle Parameter (-s, --chmod, --from0, --files-from, -e) so von
// rsync angenommen werden und dasselbe Ergebnis liefern wie der Server-Befehl
// - auch bei Leerzeichen und Doppelpunkt im Zielpfad (-s schützt den Pfad).
func TestDirectShellRemoteCommandWithRealRsync(t *testing.T) {
	dxRequireRsync(t)
	e := newDXShellEnv(t)
	e.fill(t)
	e.list(t, "projekt", "notiz.txt", "-minus.txt", "mit leer zeichen.txt")
	res := dxRunShell(t, directRsyncRemoteCommand, e.input(), dxFakeSSH(t))
	if res.code != 0 {
		t.Fatalf("Exit %d, stderr: %s\nstdout: %s", res.code, res.stderr, res.stdout)
	}
	e.check(t)
}

// TestDirectShellGuardExitCodes prüft die Kopfprüfung beider Befehle: ohne
// Eingabezeilen Exit 90, nicht vorhandenes Quellverzeichnis Exit 91,
// nicht kanonisches Quellverzeichnis (Symlink im Pfad) Exit 92. In allen Fällen
// wird nichts übertragen.
func TestDirectShellGuardExitCodes(t *testing.T) {
	dxRequireRsync(t)
	fakeSSH := dxFakeSSH(t)
	for name, command := range map[string]string{"Server": directRsyncServerCommand, "Remote": directRsyncRemoteCommand} {
		t.Run(name, func(t *testing.T) {
			e := newDXShellEnv(t)
			e.fill(t)
			e.list(t, "notiz.txt")
			link := filepath.Join(e.root, "link")
			if err := os.Symlink(e.src, link); err != nil {
				t.Fatal(err)
			}
			cases := []struct {
				name  string
				stdin string
				code  int
			}{
				{"leer", "", 90},
				{"nur eine Zeile", e.job + "\n", 90},
				{"zwei Zeilen", e.job + "\n" + e.src + "\n", 90},
				{"Quelle fehlt", e.job + "\n" + filepath.Join(e.root, "gibtsnicht") + "\n" + e.dst + "\n", 91},
				{"Quelle ist eine Datei", e.job + "\n" + filepath.Join(e.src, "notiz.txt") + "\n" + e.dst + "\n", 91},
				{"Symlink im Pfad", e.job + "\n" + link + "\n" + e.dst + "\n", 92},
				{"Punkte im Pfad", e.job + "\n" + e.src + "/projekt/..\n" + e.dst + "\n", 92},
			}
			for _, tc := range cases {
				res := dxRunShell(t, command, tc.stdin, fakeSSH)
				if res.code != tc.code {
					t.Errorf("%s: Exit %d, erwartet %d (stderr: %s)", tc.name, res.code, tc.code, res.stderr)
				}
			}
			if got := dxTree(t, e.dst); len(got) != 0 {
				t.Errorf("Ziel nicht leer nach gescheiterter Kopfprüfung: %v", got)
			}
		})
	}
}

// TestDirectShellExitCodesAreGuardRange prüft, dass die Kopfprüf-Codes
// wirklich im Bereich liegen, den directNothingRan als „nichts lief“ wertet,
// und dass ein rsync-Fehler (fehlende Liste) NICHT in diesen Bereich fällt.
func TestDirectShellExitCodesAreGuardRange(t *testing.T) {
	dxRequireRsync(t)
	e := newDXShellEnv(t)
	e.fill(t)
	// keine Liste: rsync selbst scheitert (Exit 11/23/…, nie 90 bis 92)
	res := dxRunShell(t, directRsyncServerCommand, e.input(), "")
	if res.code == 0 || (res.code >= 90 && res.code <= 92) {
		t.Errorf("Exit %d bei fehlender Liste, erwartet ein rsync-Fehler außerhalb 90..92", res.code)
	}
}

// TestDirectShellNeverWritesOutsideTarget prüft, dass ein Listeneintrag mit
// „..“ oder absolutem Pfad nicht aus dem Ziel ausbricht (rsync verwirft ihn;
// zusätzlich verhindert validBulkRel in ssh-easy solche Listen). Nach dem
// Lauf liegt außerhalb des Ziels nichts Neues.
func TestDirectShellNeverWritesOutsideTarget(t *testing.T) {
	dxRequireRsync(t)
	e := newDXShellEnv(t)
	e.fill(t)
	e.list(t, "../geheim.txt", "/etc/hostname", "notiz.txt")
	before := strings.Join(dxTree(t, e.root), "|")
	res := dxRunShell(t, directRsyncServerCommand, e.input(), "")
	_ = res
	for _, p := range dxTree(t, e.root) {
		if strings.HasPrefix(p, "geheim") || p == "hostname" || strings.Contains(p, "etc") {
			t.Errorf("unerwarteter Eintrag %s außerhalb des Ziels (vorher: %s)", p, before)
		}
	}
	if _, err := os.Lstat(filepath.Join(e.dst, "hostname")); err == nil {
		t.Errorf("absoluter Listeneintrag wurde ins Ziel kopiert")
	}
}

// TestDirectShellRsyncGlobsTargetCanary ist der Kanarienvogel zu
// validDirectRemoteTarget: Er zeigt mit dem echten rsync, dass der
// empfangende rsync bei -s einen Zielpfad mit „*“ als Muster auflöst (Ziel
// „x*“ schreibt nach „xevil“). Das ist der Grund, warum ssh-easy solche Pfade
// nie direkt überträgt. Löst der installierte rsync nicht mehr auf, entfällt der
// Test (Skip) - die Regel in ssh-easy bleibt trotzdem streng.
func TestDirectShellRsyncGlobsTargetCanary(t *testing.T) {
	dxRequireRsync(t)
	e := newDXShellEnv(t)
	e.write(t, "f.txt", "hi", 0o644, time.Now())
	e.list(t, "f.txt")
	if err := os.MkdirAll(filepath.Join(e.root, "xevil"), 0o755); err != nil {
		t.Fatal(err)
	}
	stdin := e.job + "\n" + e.src + "\n" + filepath.Join(e.root, "x*") + "\n"
	res := dxRunShell(t, directRsyncRemoteCommand, stdin, dxFakeSSH(t))
	if _, err := os.Stat(filepath.Join(e.root, "xevil", "f.txt")); err != nil {
		t.Skipf("dieser rsync löst Musterzeichen im Zielpfad nicht auf (Exit %d); Regel bleibt trotzdem streng", res.code)
	}
	if validDirectRemoteTarget(filepath.Join(e.root, "x*")) {
		t.Errorf("validDirectRemoteTarget lässt einen Pfad zu, den rsync als Muster auflöst")
	}
}

// dxRequireSSH überspringt den Test ohne ssh-Client.
func dxRequireSSH(t *testing.T) {
	t.Helper()
	dxRequireRsync(t)
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh nicht installiert")
	}
}

// TestDirectShellConfigCommand führt directConfigCommand mit echter Shell
// und echtem ssh aus (nur "ssh -G", keine Verbindung, kein Agent): Eine
// gültige ssh_config ergibt Exit 0, eine kaputte (unbekannte Option, Syntaxfehler,
// fehlende Datei) Exit 94, ein leeres stdin Exit 90. Die Prüfung läuft vor dem
// Risikohinweis und darf nie etwas anderes tun, als die Datei auszuwerten:
// stdout bleibt leer (nichts wird ausgegeben, ssh -G nach /dev/null), und der
// Auftragsordner bleibt unverändert.
func TestDirectShellConfigCommand(t *testing.T) {
	dxRequireSSH(t)
	good, err := buildDirectSSHConfig(dxJobDir, "10.0.0.2", 22, "bob")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		config string
		absent bool
		stdin  string // leer = Auftragsordner
		code   int
	}{
		{"gültig", string(good), false, "", 0},
		{"unbekannte Option", string(good) + "BogusOption yes\n", false, "", 94},
		{"Syntaxfehler", "Host ssh-easy-target\n\tPort\n", false, "", 94},
		{"ungültiger Port", "Host ssh-easy-target\n\tPort abc\n", false, "", 94},
		{"Datei fehlt", "", true, "", 94},
		{"leeres stdin", string(good), false, "-", 90},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newDXShellEnv(t)
			cfg := filepath.Join(e.job, "ssh_config")
			if !tc.absent {
				if err := os.WriteFile(cfg, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := dxTree(t, e.job)
			stdin := e.job + "\n"
			if tc.stdin == "-" {
				stdin = ""
			}
			res := dxRunShell(t, directConfigCommand, stdin, "")
			if res.code != tc.code {
				t.Errorf("Exit = %d, erwartet %d (stdout %q, stderr %q)", res.code, tc.code, res.stdout, res.stderr)
			}
			if res.stdout != "" {
				t.Errorf("stdout = %q, erwartet leer (ssh -G schreibt nach /dev/null)", res.stdout)
			}
			if after := dxTree(t, e.job); strings.Join(after, "|") != strings.Join(before, "|") {
				t.Errorf("Auftragsordner geändert: vorher %v, nachher %v", before, after)
			}
		})
	}
}

// TestDirectShellConfigCommandNeverConnects belegt, dass die Vorprüfung nicht
// ins Netz geht: Ein ssh-Ersatz im PATH, der jeden Aufruf ohne -G in einer
// Datei vermerkt, wird von directConfigCommand nur mit -G aufgerufen; ein
// Aufruf ohne -G (also eine Anmeldung) wäre ein Fehler. Der Ersatz endet mit
// Exit 0, wenn -G dabei ist.
func TestDirectShellConfigCommandNeverConnects(t *testing.T) {
	dxRequireRsync(t)
	e := newDXShellEnv(t)
	if err := os.WriteFile(filepath.Join(e.job, "ssh_config"), []byte("Host *\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mark := filepath.Join(dir, "log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + mark + "\ncase \" $* \" in *\" -G \"*) exit 0 ;; esac\nexit 77\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	res := dxRunShell(t, directConfigCommand, e.job+"\n", dir)
	if res.code != 0 {
		t.Fatalf("Exit = %d, erwartet 0", res.code)
	}
	data, _ := os.ReadFile(mark)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], " -G ") || !strings.Contains(lines[0], e.job+"/ssh_config") {
		t.Errorf("ssh-Aufrufe = %q, erwartet genau ein „ssh -F <Auftragsordner>/ssh_config -G …“", lines)
	}
	if !strings.HasSuffix(lines[0], "ssh-easy-target") {
		t.Errorf("Aufruf %q, erwartet Ziel ssh-easy-target am Ende", lines[0])
	}
}

// TestDirectShellReachCommandConfigCheck prüft den Konfigurationsteil von
// directReachCommand (erst nach „j“) mit echter Shell: Eine kaputte ssh_config
// endet vor jeder Anmeldung mit Exit 94. (Die Anmeldung selbst ist hier nicht
// prüfbar - kein Server.)
func TestDirectShellReachCommandConfigCheck(t *testing.T) {
	dxRequireSSH(t)
	e := newDXShellEnv(t)
	if err := os.WriteFile(filepath.Join(e.job, "ssh_config"), []byte("BogusOption yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := dxRunShell(t, directReachCommand, e.job+"\n", "")
	if res.code != 94 {
		t.Errorf("Exit = %d, erwartet 94 (stdout %q, stderr %q)", res.code, res.stdout, res.stderr)
	}
	if res := dxRunShell(t, directReachCommand, "", ""); res.code != 90 {
		t.Errorf("leeres stdin: Exit = %d, erwartet 90", res.code)
	}
}
