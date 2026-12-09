// Paket main - Tests: Vorprüfung der Direktübertragung (Build 94, T6)
//
// Prüft prepareDirect (filemanager_direct.go) mit Fake-Servern: Reihenfolge
// und Ergebnis der Vorprüfung, die eigene Verbindung zu Server 1 je nach
// Anmeldeart (connectSource), die mitgenutzte Fensterverbindung, die Kopie auf
// dem Server bei gleichem Konto, Frist und Esc sowie das Aufräumen nach jedem
// Misserfolg. Die Pakethelfer directTargetFor, directKnownHostsFor und
// directPanelAuthMethod werden ersetzt und am Testende zurückgesetzt.
//
// @author Kurt Ingwer
// @date   2026-12-08 12:40
package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// dxPrep ist der Aufbau für die Vorprüfung: Fensterverbindung (panel), die
// eigene zweite Verbindung (own) und Server 2 (dst).
type dxPrep struct {
	t              *testing.T
	srcMem, dstMem *memFS
	panel, own     *dxServer
	dst            *dxServer
	log            *dxLog
	// connects - Zahl der Aufrufe der Verbindungsfunktion
	connects atomic.Int32
	// method - Anmeldeart des Quellfensters
	method ClientAuthMethod
	// connect - Verbindungsfunktion (nil = keine); Standard liefert own
	connect func(conn Connection) (remoteFS, error)
	// sameAccount - beide Fenster sind dasselbe Konto
	sameAccount bool
	// target - Rückgabe von directTargetFor
	targetErr error
}

// newDXPrep baut den Aufbau und ersetzt die Pakethelfer. Standard: Schlüssel-
// anmeldung am Quellfenster, Server 2 mit gültigem Ziel und known_hosts.
func newDXPrep(t *testing.T) *dxPrep {
	t.Helper()
	p := &dxPrep{t: t, srcMem: newCopySource(), dstMem: newMemFS("/srv/b"), log: &dxLog{}, method: ClientAuthKeyFile}
	p.panel = newDXServer(p.srcMem, p.dstMem)
	p.own = newDXServer(p.srcMem, p.dstMem)
	p.dst = newDXServer(p.dstMem, p.dstMem)
	p.connect = func(conn Connection) (remoteFS, error) {
		p.connects.Add(1)
		return p.own, nil
	}
	target := b94TargetFor(t, "10.0.0.2", 22, b94Signer(t).PublicKey())
	oldTarget, oldKnown, oldAuth := directTargetFor, directKnownHostsFor, directPanelAuthMethod
	t.Cleanup(func() { directTargetFor, directKnownHostsFor, directPanelAuthMethod = oldTarget, oldKnown, oldAuth })
	directTargetFor = func(fsys remoteFS) (*AgentTarget, error) {
		if p.targetErr != nil {
			return nil, p.targetErr
		}
		return target, nil
	}
	directKnownHostsFor = func(*AgentTarget) ([]byte, error) {
		return []byte("ssh-easy-target ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOnlyATestLine\n"), nil
	}
	directPanelAuthMethod = func(remoteFS) ClientAuthMethod { return p.method }
	return p
}

// input baut den Auftrag der Vorprüfung.
func (p *dxPrep) input() directInput {
	in := directInput{
		src: p.panel, dst: p.dst, srcDir: "/home/a", dstDir: "/srv/b",
		srcConn:     Connection{ID: "s1", Name: "s1", Host: "10.0.0.1", Port: 22, User: "a"},
		dstConn:     Connection{ID: "s2", Name: "s2", Host: "10.0.0.2", Port: 22, User: "bob"},
		sameAccount: p.sameAccount, logf: p.log.add,
	}
	if p.sameAccount {
		in.dst = p.panel
	}
	if p.connect != nil {
		in.connect = p.connect
	}
	return in
}

// run führt die Vorprüfung aus.
func (p *dxPrep) run(ctx context.Context) (*directPlan, directReason) {
	return prepareDirect(ctx, p.input())
}

// leftovers liefert alle Pfade des Auftragsordners im Speicher von Server 1.
func (p *dxPrep) leftovers() []string {
	p.srcMem.mu.Lock()
	defer p.srcMem.mu.Unlock()
	var out []string
	for n := range p.srcMem.nodes {
		if strings.Contains(n, directJobPrefix) {
			out = append(out, n)
		}
	}
	return out
}

// clean wartet, bis kein Rest des Auftragsordners mehr da ist.
func (p *dxPrep) clean() {
	p.t.Helper()
	dxWait(p.t, "Auftragsordner aufgeräumt", func() bool { return len(p.leftovers()) == 0 })
}

// TestDirectPrepareRemoteOK prüft den Normalfall Server 1 -> Server 2: Eine
// eigene Verbindung zu Server 1 (die Fensterverbindung bleibt unberührt),
// Auftragsordner mit known_hosts, ssh_config und target.pub, genau eine
// Logzeile mit den Hinweisen, kanonisches Quellverzeichnis. Aufräumen löscht
// den Ordner und schließt NUR die eigene Verbindung.
func TestDirectPrepareRemoteOK(t *testing.T) {
	p := newDXPrep(t)
	plan, reason := p.run(context.Background())
	if reason != directOK || plan == nil {
		t.Fatalf("Ergebnis = %v (Plan %v), erwartet directOK; Log:\n%s", reason, plan, p.log.text())
	}
	if plan.mode != directModeRemote || !plan.ownConn || plan.server != directServer(p.own) || plan.target == nil || plan.srcBase != "/home/a" {
		t.Errorf("Plan = %+v, erwartet remote, eigene Verbindung, Ziel und /home/a", plan)
	}
	if n := p.connects.Load(); n != 1 {
		t.Errorf("Verbindungen = %d, erwartet 1", n)
	}
	if len(p.panel.callList()) != 0 {
		t.Errorf("die Fensterverbindung führte %d Befehle aus, erwartet 0", len(p.panel.callList()))
	}
	for _, name := range []string{directJobKnownHosts, directJobConfig, directJobPublicKey} {
		if _, ok := p.srcMem.content(plan.jobDir + "/" + name); !ok {
			t.Errorf("Datei %s fehlt im Auftragsordner", name)
		}
	}
	if cfg, _ := p.srcMem.content(plan.jobDir + "/" + directJobConfig); !strings.Contains(cfg, "IdentitiesOnly yes") || !strings.Contains(cfg, "StrictHostKeyChecking yes") {
		t.Errorf("ssh_config ohne IdentitiesOnly/StrictHostKeyChecking:\n%s", cfg)
	}
	lines := p.log.all()
	if len(lines) != 1 || !strings.HasPrefix(lines[0], directReasonLog(directOK)) {
		t.Fatalf("Log = %q, erwartet genau eine Zeile mit %q", lines, directReasonLog(directOK))
	}
	for _, want := range []string{"OpenSSH 10.2 auf Server 1", "rsync 3.2.7 auf Server 2 älter als 3.4.0"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("Logzeile ohne %q: %s", want, lines[0])
		}
	}
	// Sicherheitsfix 2026-12-08: bis zum Risikohinweis keine Freigabe des
	// Agenten - die Vorprüfung prüft die ssh_config nur mit „ssh -G“ ohne Agent
	if n := len(p.own.callsOf(directConfigCommand)); n != 1 {
		t.Errorf("ssh_config-Prüfungen = %d, erwartet 1", n)
	}
	if n := len(p.own.callsOf(directReachCommand)); n != 0 {
		t.Errorf("Probeverbindung mit Agent in der Vorprüfung (%d), erwartet erst nach dem Risikohinweis", n)
	}
	for _, c := range p.own.callList() {
		if c.agent != nil {
			t.Errorf("Befehl %q lief in der Vorprüfung mit Agent", c.command)
		}
	}
	plan.discard()
	p.clean()
	dxWait(t, "eigene Verbindung geschlossen", func() bool { return p.own.closed.Load() })
	if p.panel.closed.Load() {
		t.Errorf("die Fensterverbindung wurde geschlossen")
	}
}

// TestDirectPrepareSharesWindowConnection prüft TF4.9: Ist das Quellfenster
// per Passwort angemeldet, gibt es KEINEN Auto-Versuch (Fehlversuche zählen
// z. B. bei fail2ban) - die Fensterverbindung wird mitgenutzt. Dasselbe, wenn
// keine Verbindungsfunktion da ist, der Versuch scheitert oder eine
// unbrauchbare Verbindung liefert. Die Fensterverbindung wird nie geschlossen,
// der Auftragsordner schon.
func TestDirectPrepareSharesWindowConnection(t *testing.T) {
	cases := []struct {
		name    string
		method  ClientAuthMethod
		connect func(p *dxPrep) func(Connection) (remoteFS, error)
		// connects - erwartete Zahl der Versuche
		connects int32
		note     string
	}{
		{"Passwort: kein Auto-Versuch", ClientAuthPassword, func(p *dxPrep) func(Connection) (remoteFS, error) {
			return p.connect
		}, 0, "Fenster per Passwort angemeldet"},
		{"ohne Verbindungsfunktion", ClientAuthKeyFile, func(p *dxPrep) func(Connection) (remoteFS, error) { return nil }, 0, "keine Verbindungsfunktion"},
		{"Versuch scheitert, kein zweiter Versuch", ClientAuthAgent, func(p *dxPrep) func(Connection) (remoteFS, error) {
			return func(Connection) (remoteFS, error) {
				p.connects.Add(1)
				return nil, errors.New("Zeitüberschreitung\x1b[31m beim Aufbau")
			}
		}, 1, "Zeitüberschreitung"},
		{"keine Exec-Verbindung", ClientAuthUnknown, func(p *dxPrep) func(Connection) (remoteFS, error) {
			return func(Connection) (remoteFS, error) {
				p.connects.Add(1)
				return newMemFS("/x"), nil
			}
		}, 1, "keine Exec-fähige Verbindung"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newDXPrep(t)
			p.method = tc.method
			p.connect = tc.connect(p)
			plan, reason := p.run(context.Background())
			if reason != directOK || plan == nil {
				t.Fatalf("Ergebnis = %v, erwartet directOK; Log:\n%s", reason, p.log.text())
			}
			if plan.ownConn || plan.server != directServer(p.panel) {
				t.Errorf("Plan = %+v, erwartet die Fensterverbindung ohne ownConn", plan)
			}
			if n := p.connects.Load(); n != tc.connects {
				t.Errorf("Verbindungsversuche = %d, erwartet %d", n, tc.connects)
			}
			text := p.log.text()
			if !strings.Contains(text, tc.note) || !strings.Contains(text, "mitgenutzt") {
				t.Errorf("Log ohne %q und „mitgenutzt“:\n%s", tc.note, text)
			}
			if strings.ContainsRune(text, 0x1b) {
				t.Errorf("Log enthält ESC: %q", text)
			}
			if len(p.own.callList()) != 0 {
				t.Errorf("die eigene Verbindung führte Befehle aus")
			}
			plan.discard()
			p.clean()
			time.Sleep(20 * time.Millisecond)
			if p.panel.closed.Load() {
				t.Errorf("die Fensterverbindung wurde nach dem Aufräumen geschlossen")
			}
		})
	}
}

// TestDirectPrepareAutoAttemptForEveryOtherMethod prüft, dass bei Agent,
// Schlüsseldatei und unbekannter Anmeldeart genau EIN Auto-Versuch läuft und
// die eigene Verbindung genommen wird (nur Passwort verzichtet).
func TestDirectPrepareAutoAttemptForEveryOtherMethod(t *testing.T) {
	for _, m := range []ClientAuthMethod{ClientAuthAgent, ClientAuthKeyFile, ClientAuthUnknown} {
		p := newDXPrep(t)
		p.method = m
		plan, reason := p.run(context.Background())
		if reason != directOK || !plan.ownConn || p.connects.Load() != 1 {
			t.Errorf("%v: Ergebnis %v, eigene Verbindung %v, Versuche %d; erwartet OK/true/1", m, reason, plan != nil && plan.ownConn, p.connects.Load())
		}
		if plan != nil {
			plan.discard()
		}
		p.clean()
	}
}

// TestDirectPrepareFailures prüft jeden Grund der Vorprüfung samt
// Aufräumen: Es gibt keinen Plan, genau EINE Logzeile mit dem festen Text,
// der Auftragsordner ist weg, die eigene Verbindung ist geschlossen und die
// Fensterverbindung bleibt offen. Frühe Gründe starten gar keine Verbindung.
func TestDirectPrepareFailures(t *testing.T) {
	linuxRsync := func(s *dxServer, v string) {
		s.sourceProbeOut = "Linux\n" + v
	}
	cases := []struct {
		name   string
		setup  func(p *dxPrep)
		reason directReason
		// connects - erwartete Verbindungsversuche
		connects int32
		// ownClosed - die eigene Verbindung muss danach geschlossen sein
		ownClosed bool
	}{
		{"Server 2 ist kein Exec-Server", func(p *dxPrep) {}, directNoServer, 0, false},
		{"Exec hing schon", func(p *dxPrep) { p.panel.execOff = true }, directExecOff, 0, false},
		{"kein Schlüssel für Server 2", func(p *dxPrep) { p.targetErr = ErrNoTargetKey }, directNoTargetKey, 0, false},
		{"Host-Zertifikat statt known_hosts", func(p *dxPrep) { p.targetErr = ErrNoKnownHostsEntry }, directKnownHosts, 0, false},
		{"Server 2 ohne Linux", func(p *dxPrep) { p.dst.targetProbeOut = "FreeBSD\n" }, directNoExec, 0, false},
		{"rsync auf Server 2 zu alt", func(p *dxPrep) {
			p.dst.targetProbeOut = "Linux\nrsync  version 3.0.9  protocol version 30\n"
		}, directRsyncTarget, 0, false},
		{"rsync auf Server 2 fehlt", func(p *dxPrep) { p.dst.targetProbeOut = "Linux\n" }, directRsyncTarget, 0, false},
		{"Versuch scheitert, Fenster ohne ssh", func(p *dxPrep) {
			p.connect = func(Connection) (remoteFS, error) { p.connects.Add(1); return nil, errors.New("nein") }
			p.panel.sourceProbeOut = "Linux\nrsync  version 3.2.7  protocol version 31\n"
		}, directOpenSSHOld, 1, false},
		{"rsync auf Server 1 fehlt", func(p *dxPrep) { linuxRsync(p.own, "OpenSSH_9.6p1\n") }, directRsyncSource, 1, true},
		{"rsync auf Server 1 zu alt", func(p *dxPrep) {
			linuxRsync(p.own, "rsync  version 3.0.9  protocol version 30\nOpenSSH_9.6p1\n")
		}, directRsyncSource, 1, true},
		{"OpenSSH 8.8 auf Server 1", func(p *dxPrep) {
			linuxRsync(p.own, "rsync  version 3.2.7  protocol version 31\nOpenSSH_8.8p1\n")
		}, directOpenSSHOld, 1, true},
		{"KILL wirkt nicht", func(p *dxPrep) { p.own.killBad, p.own.killWhy = true, "bleibt am Leben" }, directKillUnsafe, 1, true},
		{"Home mit Zeilenumbruch", func(p *dxPrep) { p.own.home = "/home/a\nb" }, directJobDirFailed, 1, true},
		{"ssh_config abgelehnt (Exit 94)", func(p *dxPrep) {
			p.own.configErr = dxExit(94)
			p.own.configStderr = "/x/ssh_config: line 3: Bad configuration option: foo\r\nsonstwas\x1b[31m\n"
		}, directProbeFailed, 1, true},
		{"ssh_config: Exit 90", func(p *dxPrep) { p.own.configErr = dxExit(90) }, directProbeFailed, 1, true},
		{"Zielpfad mit Muster *", func(p *dxPrep) {}, directTargetPattern, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newDXPrep(t)
			tc.setup(p)
			in := p.input()
			if tc.reason == directNoServer {
				in.dst = p.dstMem
			}
			if tc.reason == directTargetPattern {
				in.dstDir = "/srv/b*"
			}
			plan, reason := prepareDirect(context.Background(), in)
			if reason != tc.reason || plan != nil {
				t.Fatalf("Ergebnis = %v (Plan %v), erwartet %v ohne Plan; Log:\n%s", reason, plan, tc.reason, p.log.text())
			}
			if n := p.connects.Load(); n != tc.connects {
				t.Errorf("Verbindungsversuche = %d, erwartet %d", n, tc.connects)
			}
			lines := p.log.all()
			if len(lines) != 1 || !strings.HasPrefix(lines[0], directReasonLog(tc.reason)) {
				t.Errorf("Log = %q, erwartet genau eine Zeile mit %q", lines, directReasonLog(tc.reason))
			}
			for _, l := range lines {
				if strings.ContainsAny(l, "\x1b\r\n") {
					t.Errorf("Logzeile enthält Steuerzeichen: %q", l)
				}
			}
			p.clean()
			if tc.ownClosed {
				dxWait(t, "eigene Verbindung geschlossen", func() bool { return p.own.closed.Load() })
			}
			if p.panel.closed.Load() {
				t.Errorf("die Fensterverbindung wurde geschlossen")
			}
		})
	}
}

// TestDirectPrepareConfigDetailInLog prüft, dass der Grund der abgelehnten
// ssh_config (letzte aussagekräftige stderr-Zeile von ssh -G) bereinigt im
// Log steht - ein Server kann Steuerzeichen schicken.
func TestDirectPrepareConfigDetailInLog(t *testing.T) {
	p := newDXPrep(t)
	p.own.configErr = dxExit(94)
	p.own.configStderr = "@@@@@@ WARNUNG @@@@@@\nBad configuration option: foo\x1b]0;boese\x07\n"
	_, reason := p.run(context.Background())
	if reason != directProbeFailed {
		t.Fatalf("Ergebnis = %v, erwartet directProbeFailed", reason)
	}
	text := p.log.text()
	if !strings.Contains(text, "Exit 94") || !strings.Contains(text, "Bad configuration option: foo") {
		t.Errorf("Log ohne Exit-Code und Grund:\n%s", text)
	}
	if strings.ContainsAny(text, "\x1b\x07") {
		t.Errorf("Log enthält Steuerzeichen: %q", text)
	}
	p.clean()
}

// TestDirectPrepareNeverUsesAgent prüft die Sicherheitsregel der Vorprüfung
// (Sicherheitsfix 2026-12-08) über alle Ausgänge: Weder bei Erfolg noch bei
// einem Fehlschlag bekommt Server 1 in der Vorprüfung eine Freigabe des
// Agenten, und die Probeverbindung (ssh zu Server 2) läuft nie. Auch ein
// Server, der die Weiterleitung ablehnen WÜRDE, merkt davon nichts.
func TestDirectPrepareNeverUsesAgent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(p *dxPrep)
	}{
		{"Erfolg", func(p *dxPrep) {}},
		{"Weiterleitung würde abgelehnt", func(p *dxPrep) { p.own.reachErr = ErrAgentForwardingDenied }},
		{"Server 2 würde unerreichbar sein", func(p *dxPrep) { p.own.reachErr = dxExit(255) }},
		{"ssh_config abgelehnt", func(p *dxPrep) { p.own.configErr = dxExit(94) }},
		{"KILL unsicher", func(p *dxPrep) { p.own.killBad = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newDXPrep(t)
			tc.setup(p)
			plan, _ := p.run(context.Background())
			if plan != nil {
				plan.discard()
			}
			for _, srv := range []*dxServer{p.own, p.panel, p.dst} {
				for _, c := range srv.callList() {
					if c.agent != nil || c.command == directReachCommand {
						t.Errorf("Befehl %q mit Agent=%v in der Vorprüfung", c.command, c.agent != nil)
					}
				}
			}
			p.clean()
		})
	}
}

// TestDirectPrepareDeadlineAndEsc prüft TF5.2: Ist die Frist der Vorprüfung
// um, ist das Ergebnis directTimeout, bei Esc directAborted; beides ohne
// Plan. Eine hängende Verbindung blockiert die Vorprüfung nicht: Kommt die
// Verbindung nach der Frist doch noch, wird sie im Hintergrund geschlossen.
func TestDirectPrepareDeadlineAndEsc(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mkCtx  func() (context.Context, context.CancelFunc)
		reason directReason
	}{
		{"Frist", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 60*time.Millisecond)
		}, directTimeout},
		{"Esc", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(60*time.Millisecond, cancel)
			return ctx, cancel
		}, directAborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newDXPrep(t)
			release := make(chan struct{})
			p.connect = func(Connection) (remoteFS, error) {
				p.connects.Add(1)
				<-release
				return p.own, nil
			}
			ctx, cancel := tc.mkCtx()
			defer cancel()
			start := time.Now()
			plan, reason := p.run(ctx)
			if reason != tc.reason || plan != nil {
				t.Fatalf("Ergebnis = %v (Plan %v), erwartet %v", reason, plan, tc.reason)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("Vorprüfung dauerte %v, erwartet kurz nach der Frist/Esc", d)
			}
			close(release)
			dxWait(t, "späte Verbindung geschlossen", func() bool { return p.own.closed.Load() })
			p.clean()
		})
	}
}

// TestDirectPrepareExpiredBeforeStart prüft den Randfall: Ein schon
// beendeter Kontext ergibt sofort das passende Ergebnis, ohne eine einzige
// Verbindung oder einen Befehl.
func TestDirectPrepareExpiredBeforeStart(t *testing.T) {
	p := newDXPrep(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, reason := p.run(ctx); reason != directAborted {
		t.Errorf("Ergebnis = %v, erwartet directAborted", reason)
	}
	dctx, dcancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer dcancel()
	if _, reason := p.run(dctx); reason != directTimeout {
		t.Errorf("Ergebnis = %v, erwartet directTimeout", reason)
	}
	if p.connects.Load() != 0 || len(p.panel.callList()) != 0 || len(p.dst.callList()) != 0 {
		t.Errorf("Verbindungen/Befehle trotz beendetem Kontext")
	}
}

// TestDirectPrepareSameAccount prüft die Kopie auf dem Server (gleiches
// Konto): keine Ziel-Prüfungen, kein Agent, keine zweite Verbindung - die
// Fensterverbindung wird benutzt (nicht geschlossen), die Prüfdatei im Ziel
// ist danach weg. Sieht Server 1 das Zielverzeichnis nicht (anderer Rechner
// hinter demselben Namen) oder lässt es sich nicht beschreiben, ist das
// directProbeFailed.
func TestDirectPrepareSameAccount(t *testing.T) {
	p := newDXPrep(t)
	p.sameAccount = true
	oldTarget := directTargetFor
	directTargetFor = func(remoteFS) (*AgentTarget, error) {
		t.Error("directTargetFor bei gleichem Konto aufgerufen")
		return nil, ErrNoTargetKey
	}
	defer func() { directTargetFor = oldTarget }()
	p.srcMem.addDir("/home/a/ziel", 0o755)
	in := p.input()
	in.dstDir = "/home/a/ziel"
	plan, reason := prepareDirect(context.Background(), in)
	if reason != directOK || plan == nil {
		t.Fatalf("Ergebnis = %v, erwartet directOK; Log:\n%s", reason, p.log.text())
	}
	if plan.mode != directModeServer || plan.ownConn || plan.server != directServer(p.panel) || plan.target != nil {
		t.Errorf("Plan = %+v, erwartet Server-Form ohne eigene Verbindung und ohne Ziel", plan)
	}
	if p.connects.Load() != 0 || len(p.panel.callsOf(directReachCommand)) != 0 {
		t.Errorf("Verbindungen/Erreichbarkeitsprobe bei gleichem Konto: %d/%d", p.connects.Load(), len(p.panel.callsOf(directReachCommand)))
	}
	for _, name := range []string{directJobKnownHosts, directJobConfig, directJobPublicKey} {
		if dxHas(p.srcMem, plan.jobDir+"/"+name) {
			t.Errorf("Datei %s im Auftragsordner, erwartet keine bei gleichem Konto", name)
		}
	}
	for n := range p.srcMem.nodes {
		if strings.Contains(n, copyProbePrefix) || strings.Contains(n, ".ssh-easy-probe") {
			t.Errorf("Prüfdatei %s blieb liegen", n)
		}
	}
	plan.discard()
	p.clean()
	dxWait(t, "Aufräumen", func() bool { return !dxHas(p.srcMem, plan.jobDir) })
	if p.panel.closed.Load() {
		t.Errorf("die Fensterverbindung wurde geschlossen")
	}

	// Server 1 sieht das Zielverzeichnis nicht: anderer Speicher
	q := newDXPrep(t)
	q.sameAccount = true
	in2 := q.input()
	in2.dst = q.dst
	_, reason = prepareDirect(context.Background(), in2)
	if reason != directProbeFailed {
		t.Errorf("Ziel unsichtbar: Ergebnis = %v, erwartet directProbeFailed", reason)
	}
	for n := range q.dstMem.nodes {
		if strings.Contains(n, ".ssh-easy-probe") {
			t.Errorf("Prüfdatei %s im Ziel blieb liegen", n)
		}
	}
	q.clean()

	// Ziel nicht beschreibbar
	r := newDXPrep(t)
	r.sameAccount = true
	in3 := r.input()
	in3.dstDir = "/gibt/es/nicht"
	_, reason = prepareDirect(context.Background(), in3)
	if reason != directProbeFailed {
		t.Errorf("Ziel nicht beschreibbar: Ergebnis = %v, erwartet directProbeFailed", reason)
	}
	r.clean()
}

// TestDirectPrepareCleansStaleJobs prüft, dass die Vorprüfung alte
// Auftragsordner (über 24 h) im Home von Server 1 aufräumt, bevor sie einen
// neuen anlegt - und frische (laufender Auftrag einer zweiten Instanz) stehen
// lässt.
func TestDirectPrepareCleansStaleJobs(t *testing.T) {
	p := newDXPrep(t)
	oldJob := p.srcMem.home + "/" + directJobPrefix + "0123456789abcdef"
	freshJob := p.srcMem.home + "/" + directJobPrefix + "fedcba9876543210"
	p.srcMem.addDir(oldJob, 0o700)
	p.srcMem.addFile(oldJob+"/list", "x", 0o600, time.Now().Add(-48*time.Hour))
	p.srcMem.nodes[oldJob].modTime = time.Now().Add(-48 * time.Hour)
	p.srcMem.addDir(freshJob, 0o700)
	p.srcMem.nodes[freshJob].modTime = time.Now()
	plan, reason := p.run(context.Background())
	if reason != directOK {
		t.Fatalf("Ergebnis = %v, erwartet directOK", reason)
	}
	if dxHas(p.srcMem, oldJob) {
		t.Errorf("alter Auftragsordner blieb liegen")
	}
	if !dxHas(p.srcMem, freshJob) {
		t.Errorf("frischer Auftragsordner einer anderen Instanz wurde gelöscht")
	}
	plan.discard()
	dxWait(t, "eigener Ordner weg", func() bool { return !dxHas(p.srcMem, plan.jobDir) })
}

// TestDirectPrepareTargetPatternSameAccount prüft: Bei gleichem Konto
// verhindern Musterzeichen im Zielpfad den Direktweg nicht (der Pfad geht
// nur durch den lokalen rsync des Servers, keine zweite Auflösung auf
// Server 2); bei Server 1 -> Server 2 gilt directTargetPattern, ohne dass
// eine Verbindung aufgebaut oder ein Ziel befragt wird.
func TestDirectPrepareTargetPatternSameAccount(t *testing.T) {
	p := newDXPrep(t)
	p.sameAccount = true
	p.srcMem.addDir("/home/a/ziel*", 0o755)
	in := p.input()
	in.dstDir = "/home/a/ziel*"
	plan, reason := prepareDirect(context.Background(), in)
	if reason != directOK || plan == nil {
		t.Fatalf("gleiches Konto: Ergebnis = %v, erwartet directOK", reason)
	}
	plan.discard()
	p.clean()

	q := newDXPrep(t)
	calledTarget := false
	directTargetFor = func(remoteFS) (*AgentTarget, error) { calledTarget = true; return nil, ErrNoTargetKey }
	in2 := q.input()
	in2.dstDir = "/srv/[b]"
	if _, reason := prepareDirect(context.Background(), in2); reason != directTargetPattern {
		t.Errorf("remote: Ergebnis = %v, erwartet directTargetPattern", reason)
	}
	if calledTarget || q.connects.Load() != 0 || len(q.dst.callList()) != 0 {
		t.Errorf("remote: Ziel befragt %v, Verbindungen %d, Befehle %d; erwartet nichts", calledTarget, q.connects.Load(), len(q.dst.callList()))
	}
}
