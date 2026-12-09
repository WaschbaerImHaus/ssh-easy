//go:build !windows

// Paket main - Tests: oberste Verzeichnisse des Direktwegs gegen echtes
// OpenSSH und echtes rsync (Build 94, Sicherheitsfix 2026-12-08)
//
// Ende-zu-Ende-Test des Anlegens vor rsync (claimDirectTops): Ein Wegwerf-sshd
// auf 127.0.0.1 mit dem echten sftp-server (Umask 022 und 002) und dem echten
// rsync des Rechners. Gleiches Konto (directModeServer), echte UIDs aus den
// SFTP-Antworten. Ohne sshd, sftp-server oder rsync wird der Test übersprungen.
//
// Aufräumen: Der Auftragsordner des Laufs liegt im echten Home des Kontos
// (~/.ssh-easy-xfer-*); geprüft wird nur der EIGENE (andere Läufe laufen
// vielleicht parallel). ~/.ssh/agent legt sshd >= 10.1 an: b94GuardAgentDir
// (in mtStartSSHD) entfernt ihn wieder, wenn er leer zurückbleibt.
//
// @author Kurt Ingwer
// @date   2026-12-09 00:12
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dcE2ERun überträgt einen Baum per Direktweg über einen echten sshd und prüft
// Dateien, Rechte, Zähler und das Aufräumen. umask ist das Argument für
// sftp-server (-u). Mit move wird verschoben: danach muss die Quelle weg sein.
func dcE2ERun(t *testing.T, umask string, move bool) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync fehlt - Ende-zu-Ende-Test übersprungen")
	}
	srv := mtStartSSHD(t, "-u "+umask)
	src, dst := srv.dial(), srv.dial()
	root := t.TempDir()
	srcRoot, dstRoot := filepath.Join(root, "src"), filepath.Join(root, "dst")
	for _, d := range []string{srcRoot + "/projekt/lib/tief", srcRoot + "/zwei", dstRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{"projekt/main.go": "package main", "projekt/lib/x.go": "x", "projekt/lib/tief/y": "yy", "zwei/z": "z", "notiz.txt": "hallo"}
	for p, c := range files {
		if err := os.WriteFile(filepath.Join(srcRoot, p), []byte(c), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	// Verzeichnisrechte ungleich 0700 (rsync legt 0700 an, finishDirs stellt zurück)
	for p, mode := range map[string]os.FileMode{"projekt": 0o750, "projekt/lib": 0o711, "projekt/lib/tief": 0o755, "zwei": 0o755} {
		if err := os.Chmod(filepath.Join(srcRoot, p), mode); err != nil {
			t.Fatal(err)
		}
	}
	home, err := src.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	job, err := createDirectJobDir(src, home)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	logf := func(f string, a ...interface{}) { lines = append(lines, strings.TrimSpace(fmt.Sprintf(f, a...))) }
	plan := &directPlan{mode: directModeServer, server: src, jobDir: job, srcBase: srcRoot, srcDir: srcRoot, dstDir: dstRoot, logf: logf}
	req := copyRequest{src: src, dst: dst, srcDir: srcRoot, dstDir: dstRoot, names: []string{"projekt", "zwei", "notiz.txt"},
		direct: plan, logf: logf, sameHost: false, move: move}
	res, conflicts := runCopySync(t, context.Background(), req, noConflicts(t))
	for _, l := range lines {
		t.Log(l)
	}
	t.Logf("Ergebnis files=%d direct=%d attr=%d Fehler=%v Rückfragen=%v", res.files, res.directFiles, res.attrFailures, res.failures, conflicts)
	if res.directFiles != 5 || res.attrFailures != 0 || len(res.failures) != 0 {
		t.Errorf("nicht alles direkt und fehlerfrei")
	}
	for _, l := range lines {
		if strings.Contains(l, "nicht exklusiv anlegbar") {
			t.Errorf("Anlegen vor rsync gescheitert: %s", l)
		}
	}
	for p, want := range map[string]os.FileMode{"projekt": 0o750, "projekt/lib": 0o711, "projekt/lib/tief": 0o755, "zwei": 0o755, "projekt/main.go": 0o640} {
		fi, err := os.Lstat(filepath.Join(dstRoot, p))
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, erwartet %o", p, fi, err, want)
		}
	}
	for p, want := range files {
		if got, err := os.ReadFile(filepath.Join(dstRoot, p)); err != nil || string(got) != want {
			t.Errorf("%s = %q (%v), erwartet %q", p, got, err, want)
		}
	}
	for _, p := range []string{"projekt", "zwei", "notiz.txt"} {
		_, err := os.Lstat(filepath.Join(srcRoot, p))
		if move && !os.IsNotExist(err) {
			t.Errorf("beim Verschieben liegt %s noch in der Quelle (%v)", p, err)
		}
		if !move && err != nil {
			t.Errorf("beim Kopieren fehlt %s in der Quelle: %v", p, err)
		}
	}
	// Aufräumen läuft im Hintergrund: höchstens 5 s auf den EIGENEN
	// Auftragsordner warten (andere Agents testen parallel)
	gone := false
	for i := 0; i < 100 && !gone; i++ {
		if _, err := os.Lstat(job); os.IsNotExist(err) {
			gone = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !gone {
		t.Errorf("Auftragsordner %s liegt geblieben", job)
	}
}

// TestDirectClaimE2EKeepsPermsUmask022 prüft den Ablauf gegen echtes sshd,
// sftp-server (-u 022) und rsync: 5 Dateien direkt, Verzeichnisrechte wie
// die Quelle (nicht 0700 vom Anlegen), keine Fehler, Auftragsordner entfernt.
func TestDirectClaimE2EKeepsPermsUmask022(t *testing.T) { dcE2ERun(t, "022", false) }

// TestDirectClaimE2EKeepsPermsUmask002 wie Umask 022, aber mit -u 002: Der
// Server legt Verzeichnisse mit 0775 an (Gruppe darf schreiben). Das ist der
// Zweig mit der zusätzlichen Prüfung (Lstat ohne fremdes Schreibrecht,
// ReadDir leer) nach dem chmod 0700 - er muss mit echten UIDs und echtem
// rsync zum Direktweg führen, nicht in den Rückfall.
func TestDirectClaimE2EKeepsPermsUmask002(t *testing.T) { dcE2ERun(t, "002", false) }

// TestDirectClaimE2EMoveUmask002 verschiebt (F6) über den Direktweg: Die
// Besitzerprüfung der Gegenprobe (directOwnerFilter) muss mit den echten UIDs
// des Servers den eigenen Baum belegen, sonst bliebe die Quelle liegen; nach
// dem Lauf ist die Quelle vollständig weg.
func TestDirectClaimE2EMoveUmask002(t *testing.T) { dcE2ERun(t, "002", true) }
