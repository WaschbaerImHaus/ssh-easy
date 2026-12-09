// Paket main - Tests: Bausteine für die Direktübertragung (Build 94, T6)
//
// Gemeinsame Hilfen der Testdateien filemanager_direct*_test.go:
//   - dxServer: ein Server im Speicher (memFS), der directServer erfüllt. Er
//     zeichnet jeden Befehl auf, beantwortet die festen Prüfbefehle und
//     SIMULIERT rsync: Er liest die Dateiliste aus dem Auftragsordner (wie der
//     echte Befehl --files-from) und kopiert die genannten Einträge samt
//     Inhalt in ein Ziel-memFS - Verzeichnisse rekursiv, wie rsync -r, aber
//     ohne Geräte und Pipes (kein -D). Dadurch fällt auf, wenn ein
//     Verzeichnis mit unsicherem Inhalt fälschlich als Ganzes in der Liste
//     steht: Der Simulator kopiert den Inhalt mit.
//   - dxStartSSH: ein winziger In-Prozess-SSH-Server (nur 127.0.0.1) mit
//     frei wählbarem Exec-Verhalten (Exit-Code, Signal, Hängen) für die
//     echte Sitzungslogik (runDirectSession) und für echte *ssh.ExitError.
//   - dxLog, dxResult und dxRunCopy: Log sammeln, runCopy mit Aufzeichnung
//     jedes Fortschritts (Weg-Anzeige, Zähler).
//
// Alles läuft ohne Netz außerhalb von 127.0.0.1 und ohne Produktivcode zu ändern.
//
// @author Kurt Ingwer
// @date   2026-12-08 11:30
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// ---------------------------------------------------------------------------
// Log
// ---------------------------------------------------------------------------

// dxLog sammelt Logzeilen (threadsicher); add passt zu logf-Feldern.
type dxLog struct {
	mu    sync.Mutex
	lines []string
}

// add hängt eine formatierte Zeile an.
func (l *dxLog) add(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// all liefert eine Kopie aller Zeilen.
func (l *dxLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// text liefert alle Zeilen mit Zeilenumbruch verbunden.
func (l *dxLog) text() string { return strings.Join(l.all(), "\n") }

// containing liefert die Zeilen, die sub enthalten.
func (l *dxLog) containing(sub string) []string {
	var out []string
	for _, line := range l.all() {
		if strings.Contains(line, sub) {
			out = append(out, line)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Server im Speicher
// ---------------------------------------------------------------------------

// dxCall ist ein aufgezeichneter directRun-Aufruf.
type dxCall struct {
	command string
	input   string
	// agent - der weitergereichte Agent (nil = keiner)
	agent *RestrictedAgent
	// list - bei den rsync-Befehlen: Namen aus der Dateiliste (NUL-getrennt gelesen)
	list []string
	// agentClosedAfterFirstOutput - nur rsync: War die Freigabe nach der
	// ersten Ausgabe schon geschlossen? agentOpenBeforeOutput: davor noch offen?
	agentClosedAfterFirstOutput bool
	agentOpenBeforeOutput       bool
	// agentOpenAtStart - nur bei Befehlen mit Agent: War die Freigabe beim Start aktiv?
	agentOpenAtStart bool
}

// dxServer ist ein Server für den Direktweg: memFS plus Exec-Simulation.
type dxServer struct {
	*memFS
	mu    sync.Mutex
	calls []dxCall
	// handler - wenn gesetzt, bekommt er jeden Befehl zuerst; handled=false
	// lässt den Standard laufen
	handler func(ctx context.Context, command string, input []byte, opts directRunOptions) (handled bool, err error)
	// Antworten der Prüfbefehle
	sourceProbeOut, targetProbeOut string
	// reachErr und reachStderr - Ergebnis der Probeverbindung (mit Agent)
	reachErr    error
	reachStderr string
	// configErr und configStderr - Ergebnis der ssh_config-Prüfung (ohne Agent)
	configErr    error
	configStderr string
	// killBad - KILL-Prüfung scheitert (killWhy ist der Grund)
	killBad   bool
	killWhy   string
	killCalls int
	// execOff - Exec hing schon (fastScanDisabled)
	execOff bool
	// dst - Ziel des simulierten rsync (nil = dasselbe memFS: gleiches Konto)
	dst *memFS
	// rsyncErr - Ergebnis des simulierten rsync nach dem Kopieren
	rsyncErr error
	// tamper - verändert das Ziel nach dem Kopieren (z. B. Datei löschen)
	tamper func(dst *memFS)
	// extraOut - wird vor der ersten Fortschrittszeile ausgegeben
	extraOut string
	// out - ersetzt die Fortschrittsausgabe ganz (nil = Standard)
	out func(w io.Writer, names []string, total int64, files int)
	// started - wird beim Start des simulierten rsync geschlossen
	started     chan struct{}
	startedOnce sync.Once
	// hold - der simulierte rsync läuft, bis der Kontext endet
	hold bool
	// endGate - onEnd wird erst nach dem Schließen dieses Kanals gerufen
	endGate chan struct{}
	// closed - Close wurde gerufen
	closed atomic.Bool
}

// newDXServer baut einen Server über m; dst ist das Ziel der rsync-Simulation.
func newDXServer(m *memFS, dst *memFS) *dxServer {
	return &dxServer{
		memFS: m, dst: dst,
		sourceProbeOut: "Linux\nrsync  version 3.5.2  protocol version 33\nOpenSSH_10.2p1 Ubuntu-2ubuntu3.8, OpenSSL 3.5.5 27 Jan 2026\n",
		targetProbeOut: "Linux\nrsync  version 3.2.7  protocol version 31\n",
		started:        make(chan struct{}),
	}
}

// RealPath liefert für "." das Home wie ein SFTP-Server.
func (s *dxServer) RealPath(p string) (string, error) {
	if p == "." {
		return s.home, nil
	}
	return s.memFS.RealPath(p)
}

// Close merkt das Schließen (das memFS bleibt benutzbar).
func (s *dxServer) Close() error {
	s.closed.Store(true)
	return nil
}

// fastScanDisabled meldet execOff (execOffReporter).
func (s *dxServer) fastScanDisabled() bool { return s.execOff }

// directKillProbe liefert das eingestellte Ergebnis.
func (s *dxServer) directKillProbe(ctx context.Context) (bool, string) {
	s.mu.Lock()
	s.killCalls++
	s.mu.Unlock()
	if s.killBad {
		return false, s.killWhy
	}
	return true, ""
}

// callList liefert eine Kopie der aufgezeichneten Aufrufe.
func (s *dxServer) callList() []dxCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]dxCall(nil), s.calls...)
}

// callsOf liefert die Aufrufe mit genau diesem Befehl.
func (s *dxServer) callsOf(command string) []dxCall {
	var out []dxCall
	for _, c := range s.callList() {
		if c.command == command {
			out = append(out, c)
		}
	}
	return out
}

// rsyncCalls liefert die Aufrufe der beiden rsync-Befehle.
func (s *dxServer) rsyncCalls() []dxCall {
	return append(s.callsOf(directRsyncRemoteCommand), s.callsOf(directRsyncServerCommand)...)
}

// record hängt einen Aufruf an und liefert seinen Index.
func (s *dxServer) record(c dxCall) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
	return len(s.calls) - 1
}

// update ändert einen aufgezeichneten Aufruf.
func (s *dxServer) update(i int, f func(c *dxCall)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.calls[i])
}

// directRun beantwortet die festen Befehle des Direktwegs. Wie der echte
// Kanal ruft er opts.onEnd am Ende (bei endGate erst nach dessen Öffnung).
func (s *dxServer) directRun(ctx context.Context, command string, input []byte, opts directRunOptions) error {
	if opts.onEnd != nil {
		end := opts.onEnd
		defer func() {
			if s.endGate == nil {
				end()
				return
			}
			go func() { <-s.endGate; end() }()
		}()
	}
	idx := s.record(dxCall{command: command, input: string(input), agent: opts.agent,
		agentOpenAtStart: opts.agent != nil && !opts.agent.Closed()})
	if s.handler != nil {
		if handled, err := s.handler(ctx, command, input, opts); handled {
			return err
		}
	}
	switch command {
	case directProbeSourceCommand:
		if opts.stdout != nil {
			_, _ = io.WriteString(opts.stdout, s.sourceProbeOut)
		}
		return nil
	case directProbeTargetCommand:
		if opts.stdout != nil {
			_, _ = io.WriteString(opts.stdout, s.targetProbeOut)
		}
		return nil
	case directConfigCommand:
		if opts.stderr != nil && s.configStderr != "" {
			_, _ = io.WriteString(opts.stderr, s.configStderr)
		}
		return s.configErr
	case directReachCommand:
		if opts.stderr != nil && s.reachStderr != "" {
			_, _ = io.WriteString(opts.stderr, s.reachStderr)
		}
		return s.reachErr
	case directRsyncRemoteCommand, directRsyncServerCommand:
		return s.rsync(ctx, idx, input, opts)
	}
	return fmt.Errorf("dxServer: unbekannter Befehl %q", command)
}

// dxCommaInt schreibt n mit Tausenderkommas wie rsync ("1,234,567").
func dxCommaInt(n int64) string {
	s := strconv.FormatInt(n, 10)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}

// rsync simuliert den Befehl: Kopfprüfung (Auftragsordner, Liste), dann
// Kopieren der Listeneinträge ins Ziel. Gibt Namen und Fortschritt aus.
func (s *dxServer) rsync(ctx context.Context, idx int, input []byte, opts directRunOptions) error {
	lines := strings.Split(string(input), "\n")
	if len(lines) < 3 || lines[0] == "" {
		return dxExit(90)
	}
	j, d, t := lines[0], lines[1], lines[2]
	if info, err := s.memFS.Lstat(d); err != nil || !info.IsDir() {
		return dxExit(91)
	}
	if real, err := s.memFS.RealPath(d); err != nil || real != d {
		return dxExit(92)
	}
	data, ok := s.memFS.content(j + "/list")
	if !ok {
		return dxExit(90)
	}
	var names []string
	for _, n := range strings.Split(strings.TrimSuffix(data, "\x00"), "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	s.update(idx, func(c *dxCall) { c.list = names })
	s.startedOnce.Do(func() { close(s.started) })
	if s.hold {
		<-ctx.Done()
		return context.Cause(ctx)
	}
	dst := s.dst
	if dst == nil {
		dst = s.memFS
	}
	var total int64
	files := 0
	s.memFS.mu.Lock()
	if dst != s.memFS {
		dst.mu.Lock()
	}
	for _, rel := range names {
		dxCopyEntry(s.memFS, path.Join(d, rel), dst, path.Join(t, rel), &total, &files)
	}
	if dst != s.memFS {
		dst.mu.Unlock()
	}
	s.memFS.mu.Unlock()
	if s.tamper != nil {
		s.tamper(dst)
	}
	if opts.stdout != nil {
		if s.extraOut != "" {
			_, _ = io.WriteString(opts.stdout, s.extraOut)
		}
		if s.out != nil {
			s.out(opts.stdout, names, total, files)
		} else {
			for i, n := range names {
				if i == 0 && opts.agent != nil {
					openBefore := !opts.agent.Closed()
					s.update(idx, func(c *dxCall) { c.agentOpenBeforeOutput = openBefore })
				}
				fmt.Fprintf(opts.stdout, "%s\n", n)
				if i == 0 && opts.agent != nil {
					closedAfter := opts.agent.Closed()
					s.update(idx, func(c *dxCall) { c.agentClosedAfterFirstOutput = closedAfter })
				}
			}
			fmt.Fprintf(opts.stdout, "%15s 100%%    1.00MB/s    0:00:01 (xfr#%d, to-chk=0/%d)\r", dxCommaInt(total), files, files)
		}
	}
	return s.rsyncErr
}

// dxCopyEntry kopiert einen Eintrag samt Inhalt (Aufrufer hält die Sperren).
// Wie rsync -rlpt ohne -D: Geräte und Pipes werden übergangen, Verzeichnisse
// bekommen 0700 (--chmod=D0700), fehlende Elternverzeichnisse entstehen mit
// 0700 (implizite Verzeichnisse).
func dxCopyEntry(src *memFS, from string, dst *memFS, to string, total *int64, files *int) {
	n, ok := src.nodes[from]
	if !ok {
		return
	}
	dxEnsureDirs(dst, path.Dir(to))
	switch {
	case n.mode.IsDir():
		if existing, ok := dst.nodes[to]; !ok || !existing.mode.IsDir() {
			dst.nodes[to] = &memNode{mode: fs.ModeDir | 0o700, modTime: n.modTime}
		}
		var children []string
		for p := range src.nodes {
			if p != "/" && path.Dir(p) == from {
				children = append(children, p)
			}
		}
		sort.Strings(children)
		for _, c := range children {
			dxCopyEntry(src, c, dst, path.Join(to, path.Base(c)), total, files)
		}
	case n.mode&fs.ModeSymlink != 0:
		dst.nodes[to] = &memNode{mode: n.mode, target: n.target}
		*files++
	case n.mode.IsRegular():
		dst.nodes[to] = &memNode{mode: n.mode, data: append([]byte(nil), n.data...), modTime: n.modTime}
		*total += int64(len(n.data))
		*files++
	}
	// Geräte, Pipes, Sockets: wie rsync ohne -D nicht übertragen
}

// dxEnsureDirs legt fehlende Verzeichnisse mit 0700 an (Aufrufer hält die Sperre).
func dxEnsureDirs(m *memFS, dir string) {
	if dir == "/" || dir == "." || dir == "" {
		return
	}
	if _, ok := m.nodes[dir]; ok {
		return
	}
	dxEnsureDirs(m, path.Dir(dir))
	m.nodes[dir] = &memNode{mode: fs.ModeDir | 0o700, modTime: time.Unix(1_000_000, 0)}
}

// dxExit liefert einen echten *ssh.ExitError mit diesem Exit-Code (ssh.ExitError
// lässt sich von außen nicht bauen: ein kleiner SSH-Server schickt ihn).
func dxExit(code int) error {
	return dxExitErrorFor(uint32(code), "")
}

// dxSignalError liefert einen *ssh.ExitError, der mit einem Signal endete.
func dxSignalError(signal string) error {
	return dxExitErrorFor(0, signal)
}

var (
	dxExitCacheMu sync.Mutex
	dxExitCache   = map[string]error{}
)

// dxExitErrorFor holt (einmal je Wert) den Fehler von einem Wegwerf-Server.
func dxExitErrorFor(code uint32, signal string) error {
	key := fmt.Sprintf("%d/%s", code, signal)
	dxExitCacheMu.Lock()
	defer dxExitCacheMu.Unlock()
	if err, ok := dxExitCache[key]; ok {
		return err
	}
	srv := dxStartSSHRaw(func(e *dxExec) {
		if signal != "" {
			e.exitSignal(signal)
		} else {
			e.exit(code)
		}
	})
	defer srv.close()
	client, err := srv.dial()
	if err != nil {
		panic("dxExitErrorFor: " + err.Error())
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		panic("dxExitErrorFor: " + err.Error())
	}
	defer session.Close()
	runErr := session.Run("x")
	var exitErr *ssh.ExitError
	if !errors.As(runErr, &exitErr) {
		panic(fmt.Sprintf("dxExitErrorFor: kein ExitError: %v", runErr))
	}
	dxExitCache[key] = runErr
	return runErr
}

// ---------------------------------------------------------------------------
// Winziger SSH-Server
// ---------------------------------------------------------------------------

// dxExec ist ein Exec-Aufruf auf dem Wegwerf-Server.
type dxExec struct {
	command string
	ch      ssh.Channel
	// signals - empfangene "signal"-Anfragen (Namen wie "TERM")
	signals chan string
	srv     *dxSSHServer
	// gone - wird geschlossen, wenn die Sitzung (Kanal oder Verbindung) endet
	gone chan struct{}
}

// exit meldet den Exit-Code und schließt den Kanal.
func (e *dxExec) exit(code uint32) {
	_, _ = e.ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
	_ = e.ch.Close()
}

// exitSignal meldet das Ende durch ein Signal und schließt den Kanal.
func (e *dxExec) exitSignal(name string) {
	_, _ = e.ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
		Signal     string
		CoreDumped bool
		Error      string
		Lang       string
	}{name, false, "", ""}))
	_ = e.ch.Close()
}

// dxSSHServer ist der Wegwerf-Server (nur 127.0.0.1, keine Anmeldung nötig).
type dxSSHServer struct {
	ln      net.Listener
	hostKey ssh.Signer
	port    int
	handler func(e *dxExec)
	mu      sync.Mutex
	conns   []net.Conn
	wg      sync.WaitGroup
	// agentAllow - Antwort auf auth-agent-req@openssh.com
	agentAllow atomic.Bool
	// agentReqs - Zahl der angenommenen und abgelehnten auth-agent-req
	agentReqs atomic.Int32
	// execs - Zahl der gestarteten Exec-Aufrufe
	execs atomic.Int32
	// failSignals - je Sitzung gehen die ersten N Signale mit diesem Namen
	// "verloren" (sshd: killpg vor setsid() des Kindes): Sie erreichen den
	// Befehl nicht und werden mit FAILURE beantwortet, wenn sie want-reply
	// tragen (Build 94, Esc/KILL). Setzen mit loseSignals, unter sigMu
	failSignals map[string]int
	// agentGate - wenn gesetzt, antwortet der Server auf auth-agent-req erst,
	// wenn der Kanal geschlossen ist (die Weiterleitung hängt); agentSeen
	// (wenn gesetzt) wird beim Eintreffen der Anfrage geschlossen
	agentGate chan struct{}
	agentSeen chan struct{}
	agentOnce sync.Once
	// sigLog - ALLE eingegangenen Signalanfragen aller Sitzungen in der
	// Reihenfolge des Eintreffens (auch verlorene), mit want-reply-Flag
	sigMu  sync.Mutex
	sigLog []dxSignalSeen
}

// dxSignalSeen ist eine am Server eingegangene Signalanfrage.
type dxSignalSeen struct {
	name      string
	wantReply bool
	// lost - das Signal ging "verloren" (FAILURE, nicht zugestellt)
	lost bool
}

// loseSignals lässt die ersten n Signale mit diesem Namen je Sitzung
// "verloren" gehen (FAILURE, nicht zugestellt).
func (s *dxSSHServer) loseSignals(name string, n int) {
	s.sigMu.Lock()
	if s.failSignals == nil {
		s.failSignals = map[string]int{}
	}
	s.failSignals[name] = n
	s.sigMu.Unlock()
}

// signalNames liefert die eingegangenen Signalnamen, durch Komma verbunden.
func (s *dxSSHServer) signalNames() string {
	s.sigMu.Lock()
	defer s.sigMu.Unlock()
	names := make([]string, 0, len(s.sigLog))
	for _, e := range s.sigLog {
		names = append(names, e.name)
	}
	return strings.Join(names, ",")
}

// signalLog liefert eine Kopie der eingegangenen Signalanfragen.
func (s *dxSSHServer) signalLog() []dxSignalSeen {
	s.sigMu.Lock()
	defer s.sigMu.Unlock()
	return append([]dxSignalSeen(nil), s.sigLog...)
}

// dxStartSSHRaw startet den Server ohne Testbezug (Aufrufer ruft close).
func dxStartSSHRaw(handler func(e *dxExec)) *dxSSHServer {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		panic(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	srv := &dxSSHServer{ln: ln, hostKey: signer, port: ln.Addr().(*net.TCPAddr).Port, handler: handler}
	srv.agentAllow.Store(true)
	srv.wg.Add(1)
	go func() {
		defer srv.wg.Done()
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			srv.mu.Lock()
			srv.conns = append(srv.conns, nc)
			srv.mu.Unlock()
			srv.wg.Add(1)
			go func() {
				defer srv.wg.Done()
				srv.serve(nc, cfg)
			}()
		}
	}()
	return srv
}

// dxStartSSH startet den Server und schließt ihn am Testende.
func dxStartSSH(t testing.TB, handler func(e *dxExec)) *dxSSHServer {
	t.Helper()
	srv := dxStartSSHRaw(handler)
	t.Cleanup(srv.close)
	return srv
}

// serve bedient eine Verbindung.
func (s *dxSSHServer) serve(nc net.Conn, cfg *ssh.ServerConfig) {
	conn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		_ = nc.Close()
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		if nch.ChannelType() != "session" {
			_ = nch.Reject(ssh.UnknownChannelType, "nur Sitzungen")
			continue
		}
		ch, creqs, err := nch.Accept()
		if err != nil {
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.session(ch, creqs)
		}()
	}
}

// session bedient die Anfragen einer Sitzung.
func (s *dxSSHServer) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	exec := &dxExec{ch: ch, signals: make(chan string, 16), srv: s, gone: make(chan struct{})}
	defer close(exec.gone)
	// sigN zählt die Signale dieser Sitzung je Name (für failSignals)
	sigN := map[string]int{}
	for req := range reqs {
		switch req.Type {
		case "exec":
			var p struct{ Command string }
			if err := ssh.Unmarshal(req.Payload, &p); err != nil {
				_ = req.Reply(false, nil)
				continue
			}
			exec.command = p.Command
			s.execs.Add(1)
			_ = req.Reply(true, nil)
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.handler(exec)
			}()
		case "signal":
			var p struct{ Name string }
			lost := false
			if err := ssh.Unmarshal(req.Payload, &p); err == nil {
				sigN[p.Name]++
				s.sigMu.Lock()
				lost = sigN[p.Name] <= s.failSignals[p.Name]
				s.sigLog = append(s.sigLog, dxSignalSeen{name: p.Name, wantReply: req.WantReply, lost: lost})
				s.sigMu.Unlock()
				if !lost {
					select {
					case exec.signals <- p.Name:
					default:
					}
				}
			}
			if req.WantReply {
				_ = req.Reply(!lost, nil)
			}
		case "auth-agent-req@openssh.com":
			s.agentReqs.Add(1)
			if s.agentSeen != nil {
				s.agentOnce.Do(func() { close(s.agentSeen) })
			}
			if s.agentGate != nil {
				<-s.agentGate
			}
			_ = req.Reply(s.agentAllow.Load(), nil)
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

// dial verbindet einen ssh.Client (ohne Anmeldung, Host-Key fest).
func (s *dxSSHServer) dial() (*ssh.Client, error) {
	return ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.port)), &ssh.ClientConfig{
		User:            "bob",
		HostKeyCallback: ssh.FixedHostKey(s.hostKey.PublicKey()),
		Timeout:         5 * time.Second,
	})
}

// client verbindet und schließt am Testende.
func (s *dxSSHServer) client(t testing.TB) *ssh.Client {
	t.Helper()
	c, err := s.dial()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// close beendet Listener und Verbindungen und wartet auf die Goroutinen.
func (s *dxSSHServer) close() {
	_ = s.ln.Close()
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

// dxReadAll liest den Kanal bis zum Ende.
func dxReadAll(ch ssh.Channel) []byte {
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, ch)
	return buf.Bytes()
}

// ---------------------------------------------------------------------------
// runCopy mit Aufzeichnung
// ---------------------------------------------------------------------------

// dxResult sammelt alles, was runCopy meldet.
type dxResult struct {
	res       copyResult
	progress  []copyProgress
	conflicts []string
}

// routes liefert die Folge der angezeigten Wege (aufeinanderfolgende gleiche
// Werte nur einmal).
func (r dxResult) routes() []copyRoute {
	var out []copyRoute
	for _, p := range r.progress {
		if len(out) == 0 || out[len(out)-1] != p.route {
			out = append(out, p.route)
		}
	}
	return out
}

// lastRoute liefert den zuletzt angezeigten Weg.
func (r dxResult) lastRoute() copyRoute {
	if len(r.progress) == 0 {
		return copyRouteNone
	}
	return r.progress[len(r.progress)-1].route
}

// dxRunCopy führt runCopy aus und zeichnet jeden Fortschritt auf. Rückfragen
// beantwortet answer (nil = unerwartet, Fehler und Abbruch).
func dxRunCopy(t *testing.T, ctx context.Context, req copyRequest, answer func(path string) copyConflictAnswer) dxResult {
	t.Helper()
	events := make(chan copyEvent, 1024)
	answers := make(chan copyConflictAnswer, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCopy(ctx, req, events, answers)
	}()
	var out dxResult
	timeout := time.After(20 * time.Second)
	for {
		select {
		case ev := <-events:
			switch {
			case ev.progress != nil:
				out.progress = append(out.progress, *ev.progress)
			case ev.conflict != "":
				out.conflicts = append(out.conflicts, ev.conflict)
				if answer == nil {
					t.Errorf("unerwartete Rückfrage für %s", ev.conflict)
					answers <- copyAnswerAbort
				} else {
					answers <- answer(ev.conflict)
				}
			case ev.result != nil:
				out.res = *ev.result
				<-done
				return out
			}
		case <-timeout:
			t.Fatal("runCopy hängt (20 s)")
		}
	}
}

// dxWait wartet bis zu 5 s auf eine Bedingung.
func dxWait(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("Zeitüberschreitung: %s", what)
}

// dxHas meldet, ob ein Knoten im memFS existiert.
func dxHas(m *memFS, p string) bool { return m.node(p) != nil }

// dxFixture ist die übliche Anordnung: Quelle (Server 1) und Ziel (Server 2).
type dxFixture struct {
	srcMem, dstMem *memFS
	src            *dxServer
	dst            *dxServer
	log            *dxLog
}

// newDXFixture baut Quelle (newCopySource, Home /home/a) und Ziel (/srv/b).
// Der simulierte rsync der Quelle schreibt ins Ziel.
func newDXFixture() *dxFixture {
	f := &dxFixture{srcMem: newCopySource(), dstMem: newMemFS("/srv/b"), log: &dxLog{}}
	f.dst = newDXServer(f.dstMem, f.dstMem)
	f.src = newDXServer(f.srcMem, f.dstMem)
	return f
}

// plan legt einen Auftragsordner auf der Quelle an und liefert den Plan.
func (f *dxFixture) plan(t testing.TB, mode directMode) *directPlan {
	t.Helper()
	job, err := createDirectJobDir(f.src, f.srcMem.home)
	if err != nil {
		t.Fatal(err)
	}
	p := &directPlan{mode: mode, server: f.src, jobDir: job, srcBase: "/home/a", srcDir: "/home/a", dstDir: "/srv/b", logf: f.log.add}
	if mode == directModeRemote {
		p.target = b94TargetFor(t, "10.0.0.2", 22, b94Signer(t).PublicKey())
	}
	return p
}

// request baut den Kopierauftrag Quelle -> Ziel mit dem Plan.
func (f *dxFixture) request(plan *directPlan, names ...string) copyRequest {
	return copyRequest{
		src: f.src, dst: f.dstMem, srcDir: "/home/a", dstDir: "/srv/b",
		names: names, direct: plan, logf: f.log.add,
	}
}
