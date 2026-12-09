//go:build !windows

// Paket main - Tests: eingeschränkter Agent gegen echtes OpenSSH (Build 94, T1)
//
// Ende-zu-Ende-Test mit dem echten ssh-Client und echten sshd-Prozessen. Er
// bildet die Direktübertragung nach, ohne rsync:
//
//	ssh-easy --(SSH)--> Server 1 (sshd) --ssh -F <Auftrag>--> Server 2 (sshd)
//
// ssh-easy meldet sich bei Server 2 mit einer Schlüsseldatei an, reicht
// Server 1 den eingeschränkten Agenten weiter, und der echte ssh auf Server 1
// meldet sich damit bei Server 2 an. Geprüft wird auch, was NICHT gehen darf:
//   - ein dritter sshd mit demselben Schlüssel, aber anderem Host-Key -> 0 Signaturen
//   - ssh-add (Liste ja, Löschen/Hinzufügen nein) und beliebiges Signieren
//     (ssh-keygen -Y sign) -> keine Unterschrift, Freigabe beendet
//   - nach Close/Ablauf, über der Signaturgrenze, bei AllowAgentForwarding no
//
// Der Test wird sauber übersprungen, wenn ssh, sshd oder ssh-keygen fehlen,
// OpenSSH älter als 8.9 ist (kein session-bind) oder sshd hier nicht startet.
// Alles läuft nur auf 127.0.0.1 mit Wegwerf-Schlüsseln in einem Temp-Ordner.
//
// @author Kurt Ingwer
// @date   2026-12-04 12:30
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// b94E2E hält die Testumgebung: Programme, Schlüssel und vier sshd.
type b94E2E struct {
	t         *testing.T
	dir       string
	user      string
	sshBin    string
	sshAdd    string
	sshKeygen string
	logger    *Logger
	m         *SSHManager
	// Schlüssel für ssh-easy (Dateien) und ihre öffentlichen Teile
	keyS1, keyS2, keyRSA string
	pubS2, pubRSA        ssh.PublicKey
	// sshd: 1 = Server 1, 2 = Server 2, 3 = Fremdling (anderer Host-Key,
	// derselbe Schlüssel), 4 = Server 1 ohne Agent-Weiterleitung
	port [5]int
	host [5]ssh.PublicKey
}

// b94Quote setzt einen Wert für die Shell in einfache Anführungszeichen.
func b94Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// b94FreePort sucht einen freien Port auf 127.0.0.1.
func b94FreePort(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// b94WriteAuthorized schreibt eine authorized_keys-Datei.
func b94WriteAuthorized(t testing.TB, path string, keys ...ssh.PublicKey) {
	t.Helper()
	var buf bytes.Buffer
	for _, k := range keys {
		buf.Write(ssh.MarshalAuthorizedKey(k))
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// b94WriteRSAKeyFile erzeugt eine RSA-2048-Schlüsseldatei und liefert den öffentlichen Teil.
func b94WriteRSAKeyFile(t testing.TB, path string) ssh.PublicKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// b94GuardAgentDir sorgt dafür, dass ein Test mit echtem sshd keine Reste im
// echten Home hinterlässt: OpenSSH 10.1 und neuer legt den Agent-Socket in
// <Home>/.ssh/agent/ an (und bei Bedarf <Home>/.ssh/). Fehlte der Ordner vor
// dem Test, wird er am Ende wieder entfernt - mit os.Remove, also nur, wenn
// er leer ist (nie os.RemoveAll: ein Ordner mit Inhalt gehört dem Nutzer).
// Die sshd-Prozesse beenden sich erst in den Cleanups, die NACH diesem
// registriert wurden (LIFO) und also vorher laufen; ihre Sitzungen räumen den
// Socket kurz nach dem Beenden weg, deshalb wird bis zu 5 s wiederholt.
//
// Aufruf VOR dem Start des ersten sshd.
//
// @param t - Test (Cleanup wird hier registriert)
// @param realHome - Home des Kontos aus /etc/passwd (leer = nichts tun)
// @date   2026-12-07 14:10
func b94GuardAgentDir(t testing.TB, realHome string) {
	t.Helper()
	if realHome == "" {
		return
	}
	sshDir := filepath.Join(realHome, ".ssh")
	agentDir := filepath.Join(sshDir, "agent")
	_, errSSH := os.Lstat(sshDir)
	_, errAgent := os.Lstat(agentDir)
	sshExisted, agentExisted := errSSH == nil, errAgent == nil
	t.Cleanup(func() {
		removeEmpty := func(dir string) {
			deadline := time.Now().Add(5 * time.Second)
			for {
				err := os.Remove(dir)
				if err == nil || errors.Is(err, os.ErrNotExist) {
					return
				}
				if time.Now().After(deadline) {
					t.Logf("Ordner %s nicht entfernt (nicht leer?): %v", dir, err)
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		if !agentExisted {
			removeEmpty(agentDir)
		}
		if !sshExisted {
			removeEmpty(sshDir)
		}
	})
}

// b94OpenSSHVersion liest "OpenSSH_x.y" aus der Ausgabe von ssh -V.
var b94OpenSSHVersion = regexp.MustCompile(`OpenSSH_(\d+)\.(\d+)`)

// newB94E2E baut die Umgebung auf oder überspringt den Test.
func newB94E2E(t *testing.T) *b94E2E {
	t.Helper()
	find := func(name string, extra ...string) string {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
		for _, p := range extra {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		return ""
	}
	sshBin, sshdBin, keygen := find("ssh"), find("sshd", "/usr/sbin/sshd", "/usr/local/sbin/sshd"), find("ssh-keygen")
	if sshBin == "" || sshdBin == "" || keygen == "" {
		t.Skip("ssh, sshd oder ssh-keygen fehlt - Ende-zu-Ende-Test übersprungen")
	}
	out, _ := exec.Command(sshBin, "-V").CombinedOutput()
	ver := b94OpenSSHVersion.FindStringSubmatch(string(out))
	if ver == nil {
		t.Skipf("OpenSSH-Version nicht erkannt: %q", out)
	}
	major, _ := strconv.Atoi(ver[1])
	minor, _ := strconv.Atoi(ver[2])
	if major < 8 || (major == 8 && minor < 9) {
		t.Skipf("OpenSSH %d.%d kennt kein session-bind (erst ab 8.9)", major, minor)
	}
	cur, err := user.Current()
	if err != nil || cur.Username == "" {
		t.Skip("aktueller Benutzer unbekannt")
	}

	// sshd >= 10.1 legt den Agent-Socket unter ~/.ssh/agent/ des ECHTEN Homes
	// an (Konto aus /etc/passwd, nicht aus $HOME): vorher merken, nachher aufräumen
	b94GuardAgentDir(t, cur.HomeDir)
	b94HomeEnv(t) // HOME für ssh-easy (known_hosts, Log), kein System-Agent
	dir, err := os.MkdirTemp("", "b94e2e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	env := &b94E2E{t: t, dir: dir, user: cur.Username, sshBin: sshBin, sshKeygen: keygen}
	env.sshAdd = find("ssh-add")
	env.logger = NewLogger()
	env.m = NewSSHManager(env.logger)

	// Schlüssel: S1 (Anmeldung an Server 1), S2 (Server 2 und Agent), RSA
	s1Signer, s1Priv := b94Ed25519(t)
	s2Signer, s2Priv := b94Ed25519(t)
	env.keyS1 = b94WriteKeyFile(t, filepath.Join(dir, "key_s1"), s1Priv, "")
	env.keyS2 = b94WriteKeyFile(t, filepath.Join(dir, "key_s2"), s2Priv, "")
	env.keyRSA = filepath.Join(dir, "key_rsa")
	env.pubRSA = b94WriteRSAKeyFile(t, env.keyRSA)
	env.pubS2 = s2Signer.PublicKey()
	b94WriteAuthorized(t, filepath.Join(dir, "ak1"), s1Signer.PublicKey())
	b94WriteAuthorized(t, filepath.Join(dir, "ak2"), s2Signer.PublicKey(), env.pubRSA)
	b94WriteAuthorized(t, filepath.Join(dir, "ak3"), s2Signer.PublicKey(), env.pubRSA) // Fremdling: gleiche Schlüssel
	b94WriteAuthorized(t, filepath.Join(dir, "ak4"), s1Signer.PublicKey())

	// Vier sshd mit eigenen Host-Keys (Server 4 teilt die Rolle von Server 1)
	for i := 1; i <= 4; i++ {
		_, hostPriv := b94Ed25519(t)
		hostPath := b94WriteKeyFile(t, filepath.Join(dir, fmt.Sprintf("hostkey%d", i)), hostPriv, "")
		hostSigner, err := ssh.NewSignerFromKey(hostPriv)
		if err != nil {
			t.Fatal(err)
		}
		env.host[i] = hostSigner.PublicKey()
		forwarding := "yes"
		if i == 4 {
			forwarding = "no"
		}
		env.port[i] = env.startSSHD(sshdBin, i, hostPath, forwarding)
	}
	// Vorabprüfung: kann dieser Rechner mit dem system-ssh überhaupt anmelden?
	// (z. B. gesperrtes Konto, sshd ohne Rechte) - sonst überspringen
	env.preflight(2, env.keyS2)
	return env
}

// startSSHD startet einen sshd und liefert den Port. Bei Portkollision
// (freier Port wurde inzwischen belegt) wird bis zu dreimal neu versucht.
func (env *b94E2E) startSSHD(sshdBin string, n int, hostKey, forwarding string) int {
	t := env.t
	t.Helper()
	var lastLog string
	for attempt := 0; attempt < 3; attempt++ {
		port := b94FreePort(t)
		conf := filepath.Join(env.dir, fmt.Sprintf("sshd%d.conf", n))
		logPath := filepath.Join(env.dir, fmt.Sprintf("sshd%d.log", n))
		cfg := "ListenAddress 127.0.0.1\n" +
			"Port " + strconv.Itoa(port) + "\n" +
			"HostKey " + hostKey + "\n" +
			"PidFile " + filepath.Join(env.dir, fmt.Sprintf("sshd%d.pid", n)) + "\n" +
			"AuthorizedKeysFile " + filepath.Join(env.dir, fmt.Sprintf("ak%d", n)) + "\n" +
			"UsePAM no\nStrictModes no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n" +
			"PubkeyAuthentication yes\nAllowAgentForwarding " + forwarding + "\n" +
			"AllowTcpForwarding no\nX11Forwarding no\nPermitTTY no\nLogLevel ERROR\n"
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
					return port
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
	return 0
}

// preflight meldet sich mit dem system-ssh an sshd n an; scheitert das, liegt
// es an der Umgebung (nicht am Agenten) und der Test wird übersprungen.
func (env *b94E2E) preflight(n int, keyFile string) {
	t := env.t
	t.Helper()
	kh := filepath.Join(env.dir, "preflight_known_hosts")
	line := fmt.Sprintf("[127.0.0.1]:%d %s\n", env.port[n], b94AuthLine(env.host[n]))
	if err := os.WriteFile(kh, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(env.sshBin, "-F", "none", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
		"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+kh, "-o", "ConnectTimeout=10",
		"-i", keyFile, "-p", strconv.Itoa(env.port[n]), env.user+"@127.0.0.1", "true").CombinedOutput()
	if err != nil {
		t.Skipf("system-ssh kann sich an den Wegwerf-sshd nicht anmelden (%v): %s", err, strings.TrimSpace(string(out)))
	}
}

// connect baut eine ssh-easy-Verbindung zu sshd n mit einer Schlüsseldatei.
func (env *b94E2E) connect(t *testing.T, id string, n int, keyFile string) *ssh.Client {
	t.Helper()
	return b94Connect(t, env.m, Connection{ID: id, Name: id, Host: "127.0.0.1", Port: env.port[n], User: env.user, KeyPath: keyFile}, "")
}

// config schreibt die ssh_config eines Auftrags (wie sie die Direktübertragung
// auf Server 1 anlegt) und liefert ihren Pfad. HostKeyAlias ssh-easy-target,
// strenge Host-Key-Prüfung, nur der Agent liefert Schlüssel.
func (env *b94E2E) config(t *testing.T, name string, port int, knownHosts string) string {
	t.Helper()
	job := filepath.Join(env.dir, "job-"+name)
	if err := os.Mkdir(job, 0o700); err != nil {
		t.Fatal(err)
	}
	kh := filepath.Join(job, "known_hosts")
	if err := os.WriteFile(kh, []byte(knownHosts), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := "Host ssh-easy-target\n" +
		"  HostName 127.0.0.1\n  Port " + strconv.Itoa(port) + "\n  User " + env.user + "\n" +
		"  HostKeyAlias ssh-easy-target\n  StrictHostKeyChecking yes\n" +
		"  UserKnownHostsFile " + kh + "\n  GlobalKnownHostsFile /dev/null\n" +
		"  BatchMode yes\n  ConnectTimeout 10\n  PasswordAuthentication no\n  KbdInteractiveAuthentication no\n" +
		"  ForwardAgent no\n  ClearAllForwardings yes\n  ProxyCommand none\n  ProxyJump none\n" +
		"  ControlMaster no\n  ControlPath none\n  PermitLocalCommand no\n  UpdateHostKeys no\n" +
		"  IdentitiesOnly no\n  IdentityFile none\n"
	path := filepath.Join(job, "ssh_config")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// run führt cmd in einer Sitzung auf Server 1 aus. Mit ra wird der Agent vor
// dem Start weitergereicht. Nach 40 s wird die Sitzung abgebrochen.
func (env *b94E2E) run(t *testing.T, client *ssh.Client, ra *RestrictedAgent, cmd string) (string, error) {
	t.Helper()
	s, err := client.NewSession()
	if err != nil {
		t.Fatalf("Sitzung auf Server 1: %v", err)
	}
	defer s.Close()
	watchdog := time.AfterFunc(40*time.Second, func() { _ = s.Close() })
	defer watchdog.Stop()
	if ra != nil {
		if err := ForwardRestrictedAgent(client, s, ra); err != nil {
			return "", err
		}
	}
	out, err := s.CombinedOutput(cmd)
	return string(out), err
}

// target baut das Ziel (Server 2) aus einer ssh-easy-Verbindung und die
// known_hosts-Zeile dazu.
func (env *b94E2E) target(t *testing.T, client *ssh.Client) (*AgentTarget, string) {
	t.Helper()
	target, err := NewAgentTarget(client)
	if err != nil {
		t.Fatalf("NewAgentTarget: %v", err)
	}
	kh, err := TargetKnownHosts(target)
	if err != nil {
		t.Fatalf("TargetKnownHosts: %v", err)
	}
	return target, string(kh)
}

// sshCmd baut den ssh-Aufruf auf Server 1 (Ausgabe samt Fehlern auf stdout).
func (env *b94E2E) sshCmd(cfg, extraOpts, remote string) string {
	return b94Quote(env.sshBin) + " -F " + b94Quote(cfg) + " " + extraOpts + " ssh-easy-target " + b94Quote(remote) + " 2>&1"
}

// TestRestrictedAgentE2E prüft den Agenten gegen echtes OpenSSH. Die
// Teilfälle laufen nacheinander auf denselben Servern.
func TestRestrictedAgentE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("Ende-zu-Ende-Test mit echtem sshd (nicht im Kurzlauf)")
	}
	env := newB94E2E(t)
	c1 := env.connect(t, "server1", 1, env.keyS1)
	c2 := env.connect(t, "server2", 2, env.keyS2)
	target, khLine := env.target(t, c2)
	cfgOK := env.config(t, "ok", env.port[2], khLine)
	marker := "REMOTE-OK"

	// newGrant legt eine Freigabe für Server 2 an
	newGrant := func(t *testing.T, tg *AgentTarget, opts RestrictedAgentOptions) *RestrictedAgent {
		t.Helper()
		opts.Logger = env.logger
		ra, err := NewRestrictedAgent(tg, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ra.Close)
		return ra
	}

	t.Run("Anmeldung bei Server 2 über den weitergereichten Agenten", func(t *testing.T) {
		ra := newGrant(t, target, RestrictedAgentOptions{})
		out, err := env.run(t, c1, ra, env.sshCmd(cfgOK, "", "echo "+marker))
		if err != nil || !strings.Contains(out, marker) {
			t.Fatalf("Anmeldung gescheitert: %v\n%s", err, out)
		}
		if ra.Signatures() != 1 {
			t.Errorf("Unterschriften = %d, erwartet genau 1", ra.Signatures())
		}
		ra.Close()
	})

	t.Run("ohne Host-Key-Bindung des Clients (PubkeyAuthentication=unbound)", func(t *testing.T) {
		ra := newGrant(t, target, RestrictedAgentOptions{})
		out, err := env.run(t, c1, ra, env.sshCmd(cfgOK, "-o PubkeyAuthentication=unbound", "echo "+marker))
		if err != nil || !strings.Contains(out, marker) || ra.Signatures() != 1 {
			t.Fatalf("Anmeldung gescheitert: %v, Unterschriften %d\n%s", err, ra.Signatures(), out)
		}
	})

	t.Run("Freigabe auf derselben Verbindung nacheinander", func(t *testing.T) {
		ra := newGrant(t, target, RestrictedAgentOptions{})
		out, _ := env.run(t, c1, ra, env.sshCmd(cfgOK, "", "echo AGAIN-OK"))
		if !strings.Contains(out, "AGAIN-OK") {
			t.Fatalf("zweite/dritte Freigabe derselben Verbindung ohne Erfolg:\n%s", out)
		}
	})

	t.Run("RSA-Schlüssel (rsa-sha2)", func(t *testing.T) {
		c2r := env.connect(t, "server2-rsa", 2, env.keyRSA)
		tr, khRSA := env.target(t, c2r)
		if string(khRSA) != khLine {
			t.Errorf("known_hosts-Zeile hängt vom Schlüssel ab: %q", khRSA)
		}
		ra := newGrant(t, tr, RestrictedAgentOptions{})
		out, _ := env.run(t, c1, ra, env.sshCmd(cfgOK, "", "echo RSA-OK"))
		if !strings.Contains(out, "RSA-OK") || ra.Signatures() < 1 {
			t.Fatalf("RSA-Anmeldung gescheitert (Unterschriften %d):\n%s", ra.Signatures(), out)
		}
	})

	t.Run("nur ein Schlüssel sichtbar; Löschen und Hinzufügen scheitern", func(t *testing.T) {
		if env.sshAdd == "" {
			t.Skip("ssh-add fehlt")
		}
		ra := newGrant(t, target, RestrictedAgentOptions{})
		script := b94Quote(env.sshAdd) + " -L 2>&1; echo LIST-EXIT=$?; " +
			b94Quote(env.sshAdd) + " -D 2>&1; echo DELETE-EXIT=$?; " +
			b94Quote(env.sshAdd) + " " + b94Quote(env.keyS1) + " 2>&1; echo ADD-EXIT=$?; " +
			env.sshCmd(cfgOK, "", "echo AFTER-OK")
		out, _ := env.run(t, c1, ra, script)
		if !strings.Contains(out, "LIST-EXIT=0") || strings.Contains(out, "DELETE-EXIT=0") || strings.Contains(out, "ADD-EXIT=0") {
			t.Errorf("ssh-add: Liste muss gehen, Löschen und Hinzufügen nicht:\n%s", out)
		}
		keyLines := 0
		wantLine := b94AuthLine(env.pubS2) + " ssh-easy-transfer"
		for _, l := range strings.Split(out, "\n") {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "ssh-ed25519 ") || strings.HasPrefix(l, "ssh-rsa ") || strings.HasPrefix(l, "ecdsa-") {
				keyLines++
				if l != wantLine {
					t.Errorf("Zeile in der Agent-Liste = %q, erwartet %q", l, wantLine)
				}
			}
		}
		if keyLines != 1 {
			t.Errorf("ssh-add -L zeigt %d Schlüssel, erwartet genau 1:\n%s", keyLines, out)
		}
		// Nur die Ausgabe von ssh-add -L zählt (die Fehlermeldungen von ssh-add
		// nennen den Pfad, den der Aufrufer selbst übergeben hat)
		if i := strings.Index(out, "LIST-EXIT"); i >= 0 && strings.Contains(out[:i], env.dir) {
			t.Errorf("Agent verrät lokale Pfade:\n%s", out)
		}
		// Die verbotenen Änderungen stören die Anmeldung danach nicht
		if !strings.Contains(out, "AFTER-OK") || ra.Signatures() != 1 {
			t.Errorf("Anmeldung nach den Änderungsversuchen: Unterschriften %d\n%s", ra.Signatures(), out)
		}
	})

	t.Run("beliebige Daten signieren lassen scheitert", func(t *testing.T) {
		pubFile := filepath.Join(env.dir, "key_s2.pub")
		dataFile := filepath.Join(env.dir, "payload.txt")
		if err := os.WriteFile(pubFile, ssh.MarshalAuthorizedKey(env.pubS2), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dataFile, []byte("Server 1 will diese Daten unterschrieben haben\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ra := newGrant(t, target, RestrictedAgentOptions{})
		script := b94Quote(env.sshKeygen) + " -Y sign -U -f " + b94Quote(pubFile) + " -n e2e " + b94Quote(dataFile) + " 2>&1; echo SIGN-EXIT=$?"
		out, _ := env.run(t, c1, ra, script)
		t.Logf("ssh-keygen auf Server 1: %s", strings.TrimSpace(out))
		if strings.Contains(out, "SIGN-EXIT=0") {
			t.Errorf("ssh-keygen -Y sign hat über den Agenten unterschrieben:\n%s", out)
		}
		if _, err := os.Stat(dataFile + ".sig"); err == nil {
			t.Error("Signaturdatei wurde erzeugt")
		}
		// Beweis, dass die Anfrage den Agenten erreichte: er hat abgelehnt und sich beendet
		if ra.Signatures() != 0 || !ra.Closed() {
			t.Errorf("Unterschriften = %d, beendet = %v (erwartet 0 und true)\n%s", ra.Signatures(), ra.Closed(), out)
		}
	})

	// Fremdling: derselbe Schlüssel ist dort erlaubt, aber der Host-Key ist ein anderer
	foreignKH := "ssh-easy-target " + b94AuthLine(env.host[3]) + "\n"
	foreign := func(name, extra string) (*RestrictedAgent, string) {
		cfg := env.config(t, name, env.port[3], foreignKH)
		ra := newGrant(t, target, RestrictedAgentOptions{})
		out, _ := env.run(t, c1, ra, env.sshCmd(cfg, extra, "echo "+marker))
		return ra, out
	}
	t.Run("dritter sshd mit demselben Schlüssel wird abgelehnt", func(t *testing.T) {
		// ssh vertraut dem Fremdling (known_hosts nennt dessen Host-Key); der
		// Agent unterschreibt trotzdem nicht, weil session-bind einen anderen Host-Key nennt
		ra, out := foreign("fremd", "")
		if strings.Contains(out, marker) {
			t.Fatalf("Anmeldung beim Fremdling gelang:\n%s", out)
		}
		if ra.Signatures() != 0 || !ra.Closed() {
			t.Errorf("Unterschriften = %d, beendet = %v (erwartet 0 und true)\n%s", ra.Signatures(), ra.Closed(), out)
		}
	})
	t.Run("dritter sshd, Client ohne Host-Key-Bindung", func(t *testing.T) {
		ra, out := foreign("fremd-unbound", "-o PubkeyAuthentication=unbound")
		if strings.Contains(out, marker) || ra.Signatures() != 0 {
			t.Errorf("Anmeldung beim Fremdling: Unterschriften %d\n%s", ra.Signatures(), out)
		}
	})
	t.Run("dritter sshd mit known_hosts von Server 2", func(t *testing.T) {
		// Die erzeugte Zeile für Server 1 nennt nur den Host-Key von Server 2:
		// ssh bricht selbst ab, bevor der Agent gefragt wird
		cfg := env.config(t, "fremd-kh", env.port[3], khLine)
		ra := newGrant(t, target, RestrictedAgentOptions{})
		out, _ := env.run(t, c1, ra, env.sshCmd(cfg, "", "echo "+marker))
		if strings.Contains(out, marker) || ra.Signatures() != 0 {
			t.Errorf("Anmeldung trotz falschem Host-Key: Unterschriften %d\n%s", ra.Signatures(), out)
		}
		if !strings.Contains(out, "Host key verification failed") && !strings.Contains(out, "REMOTE HOST IDENTIFICATION HAS CHANGED") {
			t.Errorf("ssh hätte an der Host-Key-Prüfung scheitern müssen:\n%s", out)
		}
	})

	t.Run("nach Close keine Anmeldung mehr", func(t *testing.T) {
		ra := newGrant(t, target, RestrictedAgentOptions{})
		s, err := c1.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := ForwardRestrictedAgent(c1, s, ra); err != nil {
			t.Fatal(err)
		}
		ra.Close()
		out, _ := s.CombinedOutput(env.sshCmd(cfgOK, "", "echo "+marker))
		if strings.Contains(string(out), marker) || ra.Signatures() != 0 {
			t.Errorf("Anmeldung nach Close: Unterschriften %d\n%s", ra.Signatures(), out)
		}
		if err := ForwardRestrictedAgent(c1, s, ra); !errors.Is(err, ErrRestrictedAgentClosed) {
			t.Errorf("erneutes Weiterreichen: erwartet ErrRestrictedAgentClosed, bekam %v", err)
		}
	})

	t.Run("Signaturgrenze: zweite Anmeldung mit Grenze 1 scheitert", func(t *testing.T) {
		ra := newGrant(t, target, RestrictedAgentOptions{MaxSignatures: 1})
		out, _ := env.run(t, c1, ra, env.sshCmd(cfgOK, "", "echo FIRST-OK")+"; "+env.sshCmd(cfgOK, "", "echo SECOND-OK"))
		if !strings.Contains(out, "FIRST-OK") || strings.Contains(out, "SECOND-OK") {
			t.Errorf("erste Anmeldung muss gehen, zweite nicht:\n%s", out)
		}
		if ra.Signatures() != 1 || !ra.Closed() {
			t.Errorf("Unterschriften = %d, beendet = %v (erwartet 1 und true)", ra.Signatures(), ra.Closed())
		}
	})

	t.Run("nach Ablauf der Lebensdauer keine Anmeldung", func(t *testing.T) {
		ra := newGrant(t, target, RestrictedAgentOptions{Lifetime: 800 * time.Millisecond})
		out, _ := env.run(t, c1, ra, "sleep 2; "+env.sshCmd(cfgOK, "", "echo "+marker))
		if strings.Contains(out, marker) || ra.Signatures() != 0 {
			t.Errorf("Anmeldung nach Ablauf: Unterschriften %d\n%s", ra.Signatures(), out)
		}
		if !ra.Closed() {
			t.Error("Freigabe nach Ablauf nicht beendet")
		}
	})

	t.Run("Server 1 verbietet die Agent-Weiterleitung", func(t *testing.T) {
		c4 := env.connect(t, "server1-ohne-agent", 4, env.keyS1)
		ra := newGrant(t, target, RestrictedAgentOptions{})
		_, err := env.run(t, c4, ra, "true")
		if !errors.Is(err, ErrAgentForwardingDenied) {
			t.Fatalf("erwartet ErrAgentForwardingDenied, bekam %v", err)
		}
		if !ra.Closed() {
			t.Error("Freigabe muss nach der Ablehnung beendet sein")
		}
	})

	t.Run("Ende der Verbindung zu Server 1 beendet die Freigabe", func(t *testing.T) {
		c1b := env.connect(t, "server1-b", 1, env.keyS1)
		ra := newGrant(t, target, RestrictedAgentOptions{})
		s, err := c1b.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := ForwardRestrictedAgent(c1b, s, ra); err != nil {
			t.Fatal(err)
		}
		_ = c1b.Close()
		b94Eventually(t, "Freigabe nach Verbindungsende beendet", ra.Closed)
	})
}
