// Paket main - Tests: KILL-Prüfung mit erneutem Senden und zweitem Versuch
// (Build 94, Fix 2026-12-08)
//
// Ursache (sshd-Log "session_signal_req: killpg(PID, 9): No such process"):
// sshd beantwortet "exec" schon nach fork(), das Kind ruft setsid() erst danach
// auf. Kommt das Signal KILL vorher an, ist es verloren, und der Prüfbefehl
// schläft weiter; rm bliebe unnötig gesperrt (und der Direktweg fiele über
// lokal zurück). Abhilfe in probeBulkKill / probeBulkKillOnce:
//   - KILL wird erneut gesendet, solange der Befehl läuft (Pausen ab
//     bulkKillResendFirst 100 ms, jeweils verdoppelt);
//   - ein vorübergehender Fehlschlag (kein Ende in der Wartezeit, kein Kanal,
//     Start gescheitert) bekommt EINEN zweiten Versuch (bulkKillProbeAttempts)
//     mit doppelter Wartezeit (bulkKillRetryWait);
//   - eine EINDEUTIGE Antwort (normales Ende, anderes Signal, Exit-Code,
//     erstes Signal nicht sendbar) wird nie wiederholt;
//   - beide Versuche teilen sich die Frist bulkProbeTimeout.
//
// Sicherheit: bestanden ist weiter nur ein Ende mit exit-signal "KILL".
//
// Der Testserver (filemanager_sftpfs_test.go) kennt dafür den Modus
// sftpKillLoseFirst (erstes Signal verworfen, nächstes KILL wie Standard).
// Zeitabhängige Tests nutzen großzügige Obergrenzen (Last auf dem Rechner).
//
// @author Kurt Ingwer
// @date   2026-12-08 22:40
package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// killProbeSignals zählt die Signale, die der Testserver an Kanäle mit dem
// KILL-Prüfbefehl gemeldet bekam.
func killProbeSignals(b *bulkServer) int {
	return len(b.srv.signalsSeenFor(bulkKillProbeCommand))
}

// TestSFTPFSBulkKillRetrySecondSession - Der erste Versuch der KILL-Prüfung
// scheitert (Server ignoriert das Signal), der zweite besteht, weil der Server
// inzwischen Signale zustellt (Modus wechselt nach der ersten Prüfung auf
// "signal"; der Server liest den Modus je Sitzung einmal). Erwartet: rm frei,
// Zeile "KILL-Prüfung bestanden" OHNE "ohne Wirkung" (der Grund des ersten
// Versuchs steht nie im Protokoll), genau 2 Prüfungen. Zeigt, dass ein
// vorübergehender Fehlschlag (kein Ende in der Wartezeit) wiederholt wird.
func TestSFTPFSBulkKillRetrySecondSession(t *testing.T) {
	b := newBulkServer(t)
	bulkKillProbeWait = 300 * time.Millisecond
	b.srv.killMode.Store(int32(sftpKillIgnore))
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Der Server liest den Modus VOR dem Zählen: danach gilt der neue
		// Modus erst für die nächste Sitzung
		if sftpWaitUntil(10*time.Second, func() bool { return b.srv.killProbeCount.Load() >= 1 }) {
			b.srv.killMode.Store(int32(sftpKillSignal))
		}
	}()
	ok, note, err := b.fsys.bulkAvailable(context.Background(), bulkRemoveTree)
	<-done
	if !ok || err != nil {
		t.Errorf("rm frei = %v, %v - erwartet true nach dem zweiten Versuch (Zeile %q)", ok, err, note)
	}
	if !strings.Contains(note, "KILL-Prüfung bestanden") || strings.Contains(note, "ohne Wirkung") {
		t.Errorf("Zeile %q, erwartet \"KILL-Prüfung bestanden\" ohne \"ohne Wirkung\"", note)
	}
	if n := b.srv.killProbeCount.Load(); n != 2 {
		t.Errorf("%d KILL-Prüfungen, erwartet 2", n)
	}
}

// TestSFTPFSBulkKillNoRetryOnVerdict - Eine EINDEUTIGE Antwort des Servers wird
// nicht wiederholt (sonst bekäme ein Server, der Signale ablehnt, zwei Chancen,
// doch noch "bestanden" zu liefern): exit-signal TERM, Exit-Code 137, Exit 0
// nach dem Signal (ForceCommand) und sofortiges Exit 0. Jeweils bleibt rm
// gesperrt und es gibt genau EINE Prüfung.
func TestSFTPFSBulkKillNoRetryOnVerdict(t *testing.T) {
	cases := []struct {
		name string
		mode sftpKillMode
	}{
		{"exit-signal TERM", sftpKillTerm},
		{"Exit-Code 137", sftpKillExitCode},
		{"Exit 0 nach dem Signal", sftpKillExitOnSignal},
		{"sofort Exit 0", sftpKillExitNow},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBulkServer(t)
			bulkKillProbeWait = 300 * time.Millisecond
			b.srv.killMode.Store(int32(c.mode))
			ok, note, err := b.fsys.bulkAvailable(context.Background(), bulkRemoveTree)
			if ok || err != nil {
				t.Errorf("rm frei = %v, %v - erwartet false (Zeile %q)", ok, err, note)
			}
			if n := b.srv.killProbeCount.Load(); n != 1 {
				t.Errorf("%d KILL-Prüfungen, erwartet genau 1 (eindeutige Antwort wird nicht wiederholt)", n)
			}
		})
	}
}

// TestSFTPFSBulkKillRetryBoundedByDeadline - Beide Versuche teilen sich die
// Frist bulkProbeTimeout. Frist 1,5 s, Wartezeit 1 s, Server ignoriert: Der
// erste Versuch endet nach 1 s, der zweite (Wartezeit 2 s) wird von der Frist
// abgeschnitten. Die ganze Prüfung endet höchstens 400 ms nach der Frist (nicht
// erst nach 1 s + 2 s) mit "Zeitlimit der KILL-Prüfung", und der Server sieht
// BEIDE Kanäle geschlossen (killProbeEnded == 2: der abgebrochene Versuch läuft
// nicht als Goroutine mit offenem Kanal weiter).
func TestSFTPFSBulkKillRetryBoundedByDeadline(t *testing.T) {
	b := newBulkServer(t)
	bulkProbeTimeout = 1500 * time.Millisecond
	bulkKillProbeWait = 1 * time.Second
	b.srv.killMode.Store(int32(sftpKillIgnore))
	start := time.Now()
	ok, note, err := b.fsys.bulkAvailable(context.Background(), bulkRemoveTree)
	total := time.Since(start)
	if ok || err != nil {
		t.Errorf("rm frei = %v, %v - erwartet false", ok, err)
	}
	if total > bulkProbeTimeout+400*time.Millisecond {
		t.Errorf("Prüfung dauerte %v, erlaubt sind höchstens Frist %v + 400 ms (Frist nicht geteilt?)", total, bulkProbeTimeout)
	}
	if total < 900*time.Millisecond {
		t.Errorf("Prüfung nach %v fertig, erwartet erst nach dem ersten Versuch (1 s)", total)
	}
	if !strings.Contains(note, "Zeitlimit der KILL-Prüfung") {
		t.Errorf("Zeile %q, erwartet \"Zeitlimit der KILL-Prüfung\"", note)
	}
	// Der Grund des ERSTEN Versuchs steht dahinter (bulkKillAttemptNote): sonst
	// fehlte hinter dem Zeitlimit des abgeschnittenen zweiten Versuchs, dass der
	// Server das Signal schon im ersten ignorierte
	if !strings.Contains(note, "; erster Versuch: Signal KILL ohne Wirkung") {
		t.Errorf("Zeile %q, erwartet \"; erster Versuch: Signal KILL ohne Wirkung\" (Grund des ersten Versuchs)", note)
	}
	// Die Hilfs-Goroutinen lesen bulkKillProbeWait und schließen ihren Kanal
	// zuletzt: Warten, bis der Server beide Kanäle geschlossen sieht (ordnet das
	// Zurücksetzen der Variablen unter -race hinter dieses Lesen)
	if !sftpWaitUntil(10*time.Second, func() bool { return b.srv.killProbeEnded.Load() == 2 }) {
		t.Fatalf("der Server sieht %d von 2 Kanälen der KILL-Prüfung geschlossen", b.srv.killProbeEnded.Load())
	}
	if _, err := b.fsys.Lstat(filepath.ToSlash(b.win)); err != nil {
		t.Errorf("Verbindung nach der KILL-Prüfung unbrauchbar: %v", err)
	}
}

// TestSFTPFSBulkKillResendBackoff - Ignoriert der Server das Signal, sendet
// die Prüfung KILL erneut, aber mit verdoppelten Pausen (0,1 / 0,3 / 0,7 / 1,5 s
// nach dem Start) - ein Server, der Signale ablehnt, bekommt nur wenige
// Anfragen, keine Flut. Wartezeit 800 ms: Versuch 1 (0,8 s) sendet 1 + 3 Mal,
// Versuch 2 (1,6 s) 1 + 4 Mal, zusammen etwa 9. Erlaubt 6 bis 10 (unter Last
// kann eine Nachsendung ausfallen); ohne Verdoppelung (alle 100 ms) wären es
// über 20, ohne erneutes Senden nur 2. Dazu: 2 Prüfungen, rm gesperrt, Zeile
// "ohne Wirkung", die Dauer liegt bei 0,8 s + 1,6 s (doppelte Wartezeit im
// zweiten Versuch).
func TestSFTPFSBulkKillResendBackoff(t *testing.T) {
	b := newBulkServer(t)
	b.srv.killMode.Store(int32(sftpKillIgnore))
	bulkKillProbeWait = 800 * time.Millisecond
	start := time.Now()
	ok, note, err := b.fsys.bulkAvailable(context.Background(), bulkRemoveTree)
	total := time.Since(start)
	if ok || err != nil {
		t.Errorf("rm frei = %v, %v - erwartet false", ok, err)
	}
	// Der zweite Versuch wartet doppelt so lange (bulkKillRetryWait): 0,8 s + 1,6 s.
	// Untergrenze 2,2 s (Last macht es nur länger); mit gleicher Wartezeit wären es 1,6 s
	if total < 2200*time.Millisecond {
		t.Errorf("Prüfung nach %v fertig, erwartet etwa 2,4 s (zweiter Versuch mit doppelter Wartezeit)", total)
	}
	// Erst zählen, wenn der Server beide Kanäle geschlossen sieht: Alle Signale
	// sind dann verarbeitet
	if !sftpWaitUntil(10*time.Second, func() bool { return b.srv.killProbeEnded.Load() == 2 }) {
		t.Fatalf("der Server sieht %d von 2 Kanälen geschlossen", b.srv.killProbeEnded.Load())
	}
	if sigs := killProbeSignals(b); sigs < 6 || sigs > 10 {
		t.Errorf("%d KILL-Signale, erwartet 6 bis 10 (verdoppelte Pausen, zwei Versuche)", sigs)
	}
	if n := b.srv.killProbeCount.Load(); n != 2 {
		t.Errorf("%d KILL-Prüfungen, erwartet 2", n)
	}
	if !strings.Contains(note, "ohne Wirkung") {
		t.Errorf("Zeile %q, erwartet \"ohne Wirkung\"", note)
	}
}

// TestSFTPFSBulkKillLostFirstSignal - Der Kernfall des Fixes: Der Server
// verwirft das ERSTE Signal (sshd: killpg vor setsid()), das nächste KILL
// wirkt. Mit erneutem Senden besteht die Prüfung im ERSTEN Versuch nach rund
// 100 ms: genau 1 Prüfung, mindestens 2 Signale, rm frei, Zeile "bestanden".
// Gegenprobe (Mutant ohne erneutes Senden): Der erste Versuch endet erst nach
// der Wartezeit (2 s) mit "ohne Wirkung", der zweite verliert sein erstes
// Signal wieder - rm bliebe gesperrt, der Test wird rot. Obergrenze der Dauer
// 1 s (weit unter der Wartezeit von 2 s, großzügig gegen Last).
func TestSFTPFSBulkKillLostFirstSignal(t *testing.T) {
	b := newBulkServer(t)
	b.srv.killMode.Store(int32(sftpKillLoseFirst))
	start := time.Now()
	ok, note, err := b.fsys.bulkAvailable(context.Background(), bulkRemoveTree)
	total := time.Since(start)
	if !ok || err != nil || !strings.Contains(note, "KILL-Prüfung bestanden") {
		t.Errorf("rm frei = %v, %v, Zeile %q - erwartet true mit \"KILL-Prüfung bestanden\"", ok, err, note)
	}
	if n := b.srv.killProbeCount.Load(); n != 1 {
		t.Errorf("%d KILL-Prüfungen, erwartet 1 (erneutes Senden statt zweitem Versuch)", n)
	}
	if sigs := killProbeSignals(b); sigs < 2 {
		t.Errorf("%d KILL-Signale, erwartet mindestens 2 (das erste ging verloren)", sigs)
	}
	if total > time.Second {
		t.Errorf("Prüfung dauerte %v, erwartet rund 100 ms (weit unter der Wartezeit %v)", total, bulkKillProbeWait)
	}
}

// TestBulkKillRetryConstantsInSource - Laufzeitwerte und Quelltext (Kommentare
// entfernt) halten die Zahlen des Fixes fest: bulkKillProbeAttempts 2,
// bulkKillResendFirst 100 ms, bulkKillProbeWait 2 s, bulkProbeTimeout 5 s; die
// Wartezeit des zweiten Versuchs ist das Doppelte (bulkKillRetryWait). Im
// Quelltext: Schleife über die Versuche, Abbruch bei Erfolg, eindeutiger
// Antwort (retry false) und abgelaufener Frist; erneutes Senden mit
// verdoppelter Pause; nur "kein Ende in der Wartezeit", "kein Kanal" und
// "Start gescheitert" sind wiederholbar (retry true), "Signal nicht gesendet",
// jedes Urteil und das Zeitlimit nicht. Bestanden bleibt nur Signal KILL.
func TestBulkKillRetryConstantsInSource(t *testing.T) {
	attempts := bulkKillProbeAttempts
	if attempts != 2 {
		t.Errorf("bulkKillProbeAttempts = %d, erwartet 2", attempts)
	}
	if bulkKillResendFirst != 100*time.Millisecond {
		t.Errorf("bulkKillResendFirst = %v, erwartet 100ms", bulkKillResendFirst)
	}
	if bulkKillProbeWait != 2*time.Second {
		t.Errorf("bulkKillProbeWait = %v, erwartet 2s", bulkKillProbeWait)
	}
	if bulkProbeTimeout != 5*time.Second {
		t.Errorf("bulkProbeTimeout = %v, erwartet 5s", bulkProbeTimeout)
	}
	if bulkKillResendFirst >= bulkKillProbeWait {
		t.Errorf("bulkKillResendFirst %v nicht kürzer als die Wartezeit %v", bulkKillResendFirst, bulkKillProbeWait)
	}
	if got := bulkKillRetryWait(300 * time.Millisecond); got != 600*time.Millisecond {
		t.Errorf("bulkKillRetryWait(300ms) = %v, erwartet 600ms", got)
	}
	raw, err := os.ReadFile("filemanager_exec.go")
	if err != nil {
		t.Fatal(err)
	}
	src := stripGoComments(string(raw))
	for _, want := range []string{
		"const bulkKillProbeAttempts = 2",
		"bulkKillResendFirst = 100 * time.Millisecond",
		"bulkKillProbeWait = 2 * time.Second",
		"bulkProbeTimeout = 5 * time.Second",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Quelltext ohne %q", want)
		}
	}
	probe, ok := funcBodyByLine(src, "func (s *sftpFS) probeBulkKill(")
	if !ok {
		t.Fatal("probeBulkKill nicht gefunden")
	}
	for _, want := range []string{
		"attempt <= bulkKillProbeAttempts",
		"if ok || !retry || ctx.Err() != nil {",
		"wait = bulkKillRetryWait(wait)",
	} {
		if !strings.Contains(probe, want) {
			t.Errorf("probeBulkKill ohne %q", want)
		}
	}
	if retryFn, ok := funcBodyByLine(src, "func bulkKillRetryWait("); !ok || !strings.Contains(retryFn, "return 2 * wait") {
		t.Error("bulkKillRetryWait verdoppelt die Wartezeit nicht")
	}
	once, ok := funcBodyByLine(src, "func (s *sftpFS) probeBulkKillOnce(")
	if !ok {
		t.Fatal("probeBulkKillOnce nicht gefunden")
	}
	if !strings.Contains(once, "resend *= 2") || !strings.Contains(once, "again.Reset(resend)") {
		t.Error("probeBulkKillOnce sendet KILL nicht mit verdoppelter Pause erneut")
	}
	// retry-Kennzeichen der einzelnen Ausgänge
	for _, c := range []struct {
		name, pattern string
	}{
		{"kein Kanal wiederholbar", `kein Exec-Kanal: "[^\n]*, true\}`},
		{"Start gescheitert wiederholbar", `Start gescheitert: "[^\n]*, true\}`},
		{"kein Ende in der Wartezeit wiederholbar", `ForceCommand oder OpenSSH vor 7\.9\?\)", true\}`},
		{"Signal nicht gesendet eindeutig", `Signal nicht gesendet: "[^\n]*, false\}`},
		{"Urteil eindeutig", `outcome\{ok, why, false\}`},
		{"Zeitlimit eindeutig", `outcome\{false, deadline, false\}`},
	} {
		if !regexp.MustCompile(c.pattern).MatchString(once) {
			t.Errorf("%s: Muster %q fehlt in probeBulkKillOnce", c.name, c.pattern)
		}
	}
	verdict, ok := funcBodyByLine(src, "func bulkKillVerdict(")
	if !ok || !strings.Contains(verdict, `exitErr.Signal() == "KILL"`) {
		t.Error("bulkKillVerdict gibt rm nicht nur bei Signal KILL frei")
	}
}
