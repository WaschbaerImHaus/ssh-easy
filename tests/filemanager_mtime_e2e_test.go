//go:build !windows

// Paket main - Tests: Zeitstempel beim Kopieren gegen echtes OpenSSH (Build 94)
//
// Ende-zu-Ende-Test des Zeitstempel-Fixes mit einem echten sshd und dem echten
// sftp-server (über sftpFS, wie im Programm):
//   - normaler Server: Kopieren in ein leeres Ziel und danach ein zweiter Lauf
//     in den schon vorhandenen Baum - Dateien UND Verzeichnisse tragen die Zeit
//     der Quelle, eine liegen gebliebene Temp-Datei ist weg (und hat die
//     Verzeichniszeit nicht verdorben), eine fremde Datei im Ziel bleibt
//   - Server mit `sftp-server -P setstat,fsetstat` (verweigert Zeit/Rechte):
//     die Daten kommen an, copyResult.attrFailures zählt, der Hinweis erscheint
//     in der Meldung, im Log stehen genau zwei Zeilen
//
// Der Test wird übersprungen, wenn sshd oder sftp-server fehlen oder sshd hier
// nicht startet. Alles läuft nur auf 127.0.0.1 mit Wegwerf-Schlüsseln und
// bekanntem Host-Key (ssh.FixedHostKey) in einem Temp-Ordner. OpenSSH 10.1 und
// neuer legt beim Anmelden <Home>/.ssh/agent an: b94GuardAgentDir räumt das
// wieder auf, falls der Ordner vorher fehlte (nur wenn leer).
//
// @author Kurt Ingwer
// @date   2026-12-08 16:20
package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// mtE2E ist ein Wegwerf-sshd samt Zugangsdaten.
type mtE2E struct {
	t       *testing.T
	port    int
	user    string
	signer  ssh.Signer
	hostKey ssh.PublicKey
}

// mtFindFile liefert den ersten vorhandenen Pfad (oder den Fund im PATH).
//
// @param name - Programmname für LookPath (leer = nur Pfade)
// @param paths - feste Kandidaten
// @return string - Pfad oder leer
func mtFindFile(name string, paths ...string) string {
	if name != "" {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// mtStartSSHD startet einen sshd auf 127.0.0.1 mit dem sftp-server in
// sftpCmd (Programm samt Argumenten) oder überspringt den Test.
//
// @param t - Test
// @param sftpArgs - zusätzliche Argumente für den sftp-server
// @return *mtE2E - Zugang
func mtStartSSHD(t *testing.T, sftpArgs string) *mtE2E {
	t.Helper()
	sshdBin := mtFindFile("sshd", "/usr/sbin/sshd", "/usr/local/sbin/sshd")
	sftpBin := mtFindFile("", "/usr/lib/openssh/sftp-server", "/usr/libexec/openssh/sftp-server",
		"/usr/lib/ssh/sftp-server", "/usr/libexec/sftp-server", "/usr/lib/sftp-server")
	if sshdBin == "" || sftpBin == "" {
		t.Skip("sshd oder sftp-server fehlt - Ende-zu-Ende-Test übersprungen")
	}
	cur, err := user.Current()
	if err != nil || cur.Username == "" {
		t.Skip("aktueller Benutzer unbekannt")
	}
	b94GuardAgentDir(t, cur.HomeDir)

	dir := t.TempDir()
	userSigner, _ := b94Ed25519(t)
	hostSigner, hostPriv := b94Ed25519(t)
	hostPath := b94WriteKeyFile(t, filepath.Join(dir, "host_key"), hostPriv, "")
	b94WriteAuthorized(t, filepath.Join(dir, "authorized_keys"), userSigner.PublicKey())

	var lastLog string
	for attempt := 0; attempt < 3; attempt++ {
		port := b94FreePort(t)
		conf := filepath.Join(dir, "sshd.conf")
		logPath := filepath.Join(dir, "sshd.log")
		cfg := "ListenAddress 127.0.0.1\n" +
			"Port " + strconv.Itoa(port) + "\n" +
			"HostKey " + hostPath + "\n" +
			"PidFile " + filepath.Join(dir, "sshd.pid") + "\n" +
			"AuthorizedKeysFile " + filepath.Join(dir, "authorized_keys") + "\n" +
			"UsePAM no\nStrictModes no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n" +
			"PubkeyAuthentication yes\nAllowAgentForwarding no\nAllowTcpForwarding no\nX11Forwarding no\n" +
			"PermitTTY no\nLogLevel ERROR\n" +
			"Subsystem sftp " + strings.TrimSpace(sftpBin+" "+sftpArgs) + "\n"
		if err := os.WriteFile(conf, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(sshdBin, "-D", "-f", conf, "-E", logPath)
		if err := cmd.Start(); err != nil {
			t.Skipf("sshd lässt sich nicht starten: %v", err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-exited:
			default:
				if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 200*time.Millisecond); err == nil {
					_ = c.Close()
					return &mtE2E{t: t, port: port, user: cur.Username, signer: userSigner, hostKey: hostSigner.PublicKey()}
				}
				time.Sleep(50 * time.Millisecond)
				continue
			}
			break
		}
		data, _ := os.ReadFile(logPath)
		lastLog = string(data)
	}
	t.Skipf("sshd startet hier nicht (Rechte, /run/sshd?): %s", strings.TrimSpace(lastLog))
	return nil
}

// dial meldet sich mit dem Wegwerf-Schlüssel an und öffnet sftpFS. Scheitert
// die Anmeldung (z. B. gesperrtes Konto), liegt es an der Umgebung: Skip.
//
// @return *sftpFS - Dateisystem des Servers
func (e *mtE2E) dial() *sftpFS {
	e.t.Helper()
	cfg := &ssh.ClientConfig{
		User:            e.user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(e.signer)},
		HostKeyCallback: ssh.FixedHostKey(e.hostKey),
		Timeout:         10 * time.Second,
	}
	client, err := ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(e.port)), cfg)
	if err != nil {
		e.t.Skipf("Anmeldung am Wegwerf-sshd scheitert (Umgebung): %v", err)
	}
	fsys, err := newSFTPFS(client, 10*time.Second, 30*time.Second, func() {})
	if err != nil {
		_ = client.Close()
		e.t.Skipf("SFTP am Wegwerf-sshd nicht verfügbar: %v", err)
	}
	e.t.Cleanup(func() { _ = fsys.Close(); _ = client.Close() })
	return fsys
}

// mtMakeTree legt unter root/baum einen Baum mit Dateien (leer, klein, mittel,
// groß), verschachtelten Verzeichnissen und einem Symlink an und setzt für
// jeden Eintrag eine eigene alte Zeit (Dateien zuerst, Verzeichnisse von innen
// nach außen, damit keine Änderung die Zeit überschreibt).
//
// @param t - Test
// @param root - Wurzel
// @return map[string]time.Time - Zeit je Pfad (relativ zu root, ohne Symlink)
func mtMakeTree(t *testing.T, root string) map[string]time.Time {
	t.Helper()
	sizes := map[string]int{
		"baum/leer.txt": 0, "baum/klein.txt": 10, "baum/a/mittel.bin": 300 << 10,
		"baum/a/b/gross.bin": 3 << 20, "baum/a/b/c/d.txt": 3,
	}
	var rels []string
	for rel := range sizes {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		data := bytes.Repeat([]byte(rel[len(rel)-1:]), sizes[rel])
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("klein.txt", filepath.Join(root, "baum", "link")); err != nil {
		t.Fatal(err)
	}
	times := map[string]time.Time{}
	base := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for i, rel := range rels {
		times[rel] = base.Add(time.Duration(i) * 37 * time.Second)
	}
	dirs := []string{"baum/a/b/c", "baum/a/b", "baum/a", "baum"} // tief zuerst
	for i, rel := range dirs {
		times[rel] = base.Add(time.Duration(100+i) * time.Hour)
	}
	for rel, mt := range times {
		if err := os.Chtimes(filepath.Join(root, rel), mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	return times
}

// mtCheckTimes vergleicht die Zeiten (ganze Sekunden, so viel liefert SFTP)
// aller Einträge unter root mit der Erwartung.
//
// @param t - Test
// @param root - Wurzel des Ziels
// @param want - erwartete Zeit je relativem Pfad
func mtCheckTimes(t *testing.T, root string, want map[string]time.Time) {
	t.Helper()
	bad := 0
	for rel, mt := range want {
		info, err := os.Lstat(filepath.Join(root, rel))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			bad++
			continue
		}
		if info.ModTime().Unix() != mt.Unix() {
			bad++
			if bad <= 10 {
				t.Errorf("%s: Zeit %v, erwartet %v (Verzeichnis: %v)", rel, info.ModTime().UTC(), mt.UTC(), info.IsDir())
			}
		}
	}
}

// mtE2ERequest baut den Auftrag baum: srcRoot -> dstRoot über zwei SFTP-Sitzungen.
//
// @return copyRequest - Auftrag
func mtE2ERequest(src, dst remoteFS, srcRoot, dstRoot string, lg *mtLog) copyRequest {
	return copyRequest{src: src, dst: dst, srcDir: srcRoot, dstDir: dstRoot, names: []string{"baum"}, logf: lg.logf}
}

// TestE2ECopyKeepsTimesRealSFTP - Gegen einen echten sshd: Der erste Lauf in
// ein leeres Ziel und ein zweiter Lauf in den vorhandenen Baum (mit fremder
// Datei und liegen gebliebener Temp-Datei, beides ändert Verzeichniszeiten)
// liefern Dateien und Verzeichnisse mit der Zeit der Quelle. attrFailures
// bleibt 0, kein Logeintrag zu Zeit/Rechte.
func TestE2ECopyKeepsTimesRealSFTP(t *testing.T) {
	srv := mtStartSSHD(t, "")
	src, dst := srv.dial(), srv.dial()
	root := t.TempDir()
	srcRoot, dstRoot := filepath.Join(root, "src"), filepath.Join(root, "dst")
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	want := mtMakeTree(t, srcRoot)
	wantDst := map[string]time.Time{}
	for rel, mt := range want {
		wantDst[rel] = mt
	}
	lg := &mtLog{}

	res, _ := runCopySync(t, context.Background(), mtE2ERequest(src, dst, srcRoot, dstRoot, lg), noConflicts(t))
	if len(res.failures) != 0 || res.cancelled || res.attrFailures != 0 {
		t.Fatalf("Lauf 1: Fehler %v, abgebrochen %v, attrFailures %d", res.failures, res.cancelled, res.attrFailures)
	}
	mtCheckTimes(t, dstRoot, wantDst)
	if data, err := os.ReadFile(filepath.Join(dstRoot, "baum/a/b/gross.bin")); err != nil || len(data) != 3<<20 {
		t.Errorf("gross.bin: %d Bytes, Fehler %v", len(data), err)
	}

	// Zweiter Lauf in den vorhandenen Baum: fremde Datei und alte Temp-Datei
	// verändern die Verzeichniszeiten (und die Temp-Datei wird gelöscht)
	foreign := filepath.Join(dstRoot, "baum/a/fremd.txt")
	stale := filepath.Join(dstRoot, "baum/a/b/"+mtStaleName)
	for p, data := range map[string]string{foreign: "bleibt", stale: "halb"} {
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	res, _ = runCopySync(t, context.Background(), mtE2ERequest(src, dst, srcRoot, dstRoot, lg), mtOverwriteAll)
	if len(res.failures) != 0 || res.cancelled || res.attrFailures != 0 {
		t.Fatalf("Lauf 2: Fehler %v, abgebrochen %v, attrFailures %d", res.failures, res.cancelled, res.attrFailures)
	}
	mtCheckTimes(t, dstRoot, wantDst)
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Errorf("liegen gebliebene Temp-Datei noch da: %v", err)
	}
	if data, err := os.ReadFile(foreign); err != nil || string(data) != "bleibt" {
		t.Errorf("fremde Datei: %q, %v", data, err)
	}
	if lines := lg.matching("Zeit/Rechte"); len(lines) != 0 {
		t.Errorf("Logzeilen zu Zeit/Rechte trotz gesetzter Zeiten: %q", lines)
	}
	if link, err := os.Readlink(filepath.Join(dstRoot, "baum/link")); err != nil || link != "klein.txt" {
		t.Errorf("Symlink: %q, %v", link, err)
	}
}

// TestE2ESetstatDeniedCountsAttrFailures - Ein Server, dessen sftp-server
// setstat und fsetstat verweigert (`-P setstat,fsetstat`, wie manche NAS und
// Cloud-SFTP): Die Daten kommen vollständig an, kein Kopierfehler, aber
// attrFailures zählt (> 0), die Meldung trägt den Hinweis, und im Log stehen
// genau zwei Zeilen. Gegenprobe im selben Test: Die Zeit am Ziel IST nicht die
// der Quelle (der Server hat sie wirklich verweigert, der Test ist nicht leer).
func TestE2ESetstatDeniedCountsAttrFailures(t *testing.T) {
	srv := mtStartSSHD(t, "-P setstat,fsetstat")
	src, dst := srv.dial(), srv.dial()
	root := t.TempDir()
	srcRoot, dstRoot := filepath.Join(root, "src"), filepath.Join(root, "dst")
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	want := mtMakeTree(t, srcRoot)
	lg := &mtLog{}

	res, _ := runCopySync(t, context.Background(), mtE2ERequest(src, dst, srcRoot, dstRoot, lg), noConflicts(t))
	if len(res.failures) != 0 || res.cancelled {
		t.Fatalf("Fehler %v, abgebrochen %v - verweigerte Zeit ist kein Kopierfehler", res.failures, res.cancelled)
	}
	if res.attrFailures == 0 {
		t.Fatal("attrFailures = 0, obwohl der Server setstat verweigert")
	}
	if strings.Join(res.copiedNames, ",") != "baum" {
		t.Errorf("copiedNames = %v", res.copiedNames)
	}
	for rel := range want {
		if strings.HasSuffix(rel, ".txt") || strings.HasSuffix(rel, ".bin") {
			a, errA := os.ReadFile(filepath.Join(srcRoot, rel))
			b, errB := os.ReadFile(filepath.Join(dstRoot, rel))
			if errA != nil || errB != nil || !bytes.Equal(a, b) {
				t.Errorf("%s: Inhalt weicht ab (%v, %v)", rel, errA, errB)
			}
		}
	}
	if info, err := os.Lstat(filepath.Join(dstRoot, "baum/klein.txt")); err != nil || info.ModTime().Unix() == want["baum/klein.txt"].Unix() {
		t.Errorf("klein.txt trägt die Quellzeit - setstat wurde gar nicht verweigert? (%v)", err)
	}
	lines := lg.matching("Zeit/Rechte")
	if len(lines) != 2 {
		t.Errorf("%d Logzeilen zu Zeit/Rechte, erwartet 2: %q", len(lines), lines)
	}
	if !strings.Contains(strings.Join(lines, "\n"), fmt.Sprintf("%d Einträgen", res.attrFailures)) {
		t.Errorf("Summenzeile mit %d fehlt: %q", res.attrFailures, lines)
	}
	if msg := mtFinish(t, LangDeutsch, res); !strings.HasSuffix(msg, fmt.Sprintf(extraText(LangDeutsch, txtFMCopyAttrFailed), res.attrFailures)) {
		t.Errorf("Meldung ohne Hinweis: %q", msg)
	}
	// Keine Temp-Dateien am Ziel
	_ = filepath.Walk(dstRoot, func(p string, info os.FileInfo, err error) error {
		if err == nil && strings.Contains(info.Name(), copyTempPrefix) {
			t.Errorf("Temp-Datei übrig: %s", p)
		}
		return nil
	})
}
