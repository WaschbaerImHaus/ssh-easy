// Paket main - Zwischenablage über externe Werkzeuge (wl-clipboard, xclip, xsel)
//
// Hintergrund (Build 96): Unter Linux schrieb ssh-easy die Zwischenablage über
// atotto/clipboard. Diese Bibliothek sucht wl-copy, xclip und xsel nur EINMAL
// beim Programmstart. Fehlte dort jedes Werkzeug (Linux Mint hat standardmäßig
// keins), scheiterte danach jeder Kopierversuch aus der Terminal-Sitzung -
// auch wenn der Nutzer xclip inzwischen nachinstalliert hatte.
//
// Lösung: Das Werkzeug wird bei JEDEM Zugriff neu gesucht (eigene Suche im
// PATH des lokalen Prozesses, nur absolute Einträge, lookPathAbsolute). Der Aufruf läuft mit Zeitlimit, weil er im
// Ausgabeweg der Terminal-Sitzung liegt: Ein hängendes Werkzeug darf die
// Sitzung nicht einfrieren.
//
// Diese Datei ist plattformneutral (keine Build-Tags), damit Suche und
// Aufruf auch dort getestet werden können, wo sie nicht im Einsatz sind.
// Benutzt wird sie unter Linux und den übrigen Unix-Systemen außer macOS
// (clipboard_system_unix.go). Windows und macOS bleiben bei atotto
// (clipboard_system_other.go).
//
// Sicherheit:
//   - Welches Werkzeug läuft, bestimmen nur PATH, DISPLAY und WAYLAND_DISPLAY
//     des LOKALEN Prozesses. Nichts davon kann der Server beeinflussen.
//   - Der Text geht immer über stdin, nie als Argument (Argumente sind für
//     andere Nutzer in der Prozessliste sichtbar).
//   - Fehlermeldungen enthalten nie den Text, nur Werkzeugname und Ursache.
//
// @author Kurt Ingwer
// @date   2026-12-13 13:50

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// clipboardToolTimeout ist die längste Zeit, die ein Werkzeug für einen
// Zugriff auf die Zwischenablage bekommt. Normal sind wenige Millisekunden.
// Danach wird der Prozess beendet und der Zugriff gilt als gescheitert.
const clipboardToolTimeout = 2 * time.Second

// clipboardToolWaitDelay begrenzt das Warten auf Ein-/Ausgabe-Kanäle, die ein
// beendetes Werkzeug (bzw. ein von ihm gestarteter Kindprozess) noch offen
// hält. Danach schließt Go die Kanäle selbst - so bleibt keine Goroutine
// hängen.
const clipboardToolWaitDelay = 500 * time.Millisecond

// Namen der unterstützten Werkzeuge.
const (
	clipboardToolWlCopy  = "wl-copy"
	clipboardToolWlPaste = "wl-paste"
	clipboardToolXclip   = "xclip"
	clipboardToolXsel    = "xsel"
)

// Fehlerarten beim Zugriff auf die Zwischenablage. Die konkreten Fehler
// umhüllen diese Werte (errors.Is), damit Aufrufer sie unterscheiden können.
var (
	// errClipboardToolMissing: grafische Sitzung vorhanden, aber kein
	// passendes Werkzeug im PATH. Nur hier hilft ein Hinweis an den Nutzer.
	errClipboardToolMissing = errors.New("kein Zwischenablage-Werkzeug gefunden")
	// errClipboardNoDisplay: weder DISPLAY noch WAYLAND_DISPLAY gesetzt
	// (z. B. Textkonsole oder ssh-easy selbst über SSH gestartet). Dann
	// kann kein Werkzeug helfen; das Terminal kann OSC 52 evtl. selbst.
	errClipboardNoDisplay = errors.New("keine grafische Sitzung (DISPLAY und WAYLAND_DISPLAY leer)")
	// errClipboardToolTimeout: Werkzeug hat das Zeitlimit überschritten.
	errClipboardToolTimeout = errors.New("Zeitlimit überschritten")
)

// clipboardDirection unterscheidet Schreiben (Kopieren) und Lesen (Einfügen).
type clipboardDirection int

const (
	// clipboardWrite: Text in die Zwischenablage legen
	clipboardWrite clipboardDirection = iota
	// clipboardRead: Inhalt der Zwischenablage lesen
	clipboardRead
)

// clipboardEnv enthält die Umgebungswerte, die über die Werkzeugwahl
// entscheiden. Sie stammen immer aus der Umgebung des lokalen Prozesses.
type clipboardEnv struct {
	// Wert von WAYLAND_DISPLAY (leer = keine Wayland-Sitzung)
	waylandDisplay string
	// Wert von DISPLAY (leer = kein X-Server, auch kein XWayland)
	display string
}

// localClipboardEnv liest DISPLAY und WAYLAND_DISPLAY des eigenen Prozesses.
//
// @return clipboardEnv - aktuelle Werte (bei jedem Aufruf neu gelesen)
// @date   2026-12-13 13:30
func localClipboardEnv() clipboardEnv {
	return clipboardEnv{
		waylandDisplay: os.Getenv("WAYLAND_DISPLAY"),
		display:        os.Getenv("DISPLAY"),
	}
}

// clipboardTool ist ein gefundenes Werkzeug mit seinen Argumenten.
type clipboardTool struct {
	// Kurzname für Logeinträge (z. B. "xclip")
	name string
	// Vollständiger Pfad aus exec.LookPath
	path string
	// Argumente ohne den Programmnamen
	args []string
}

// clipboardCandidate beschreibt ein mögliches Werkzeug für eine Richtung.
type clipboardCandidate struct {
	// Programmname, nach dem im PATH gesucht wird
	name string
	// Argumente für diese Richtung
	args []string
}

// clipboardCandidates liefert die Werkzeuge in der Reihenfolge, in der sie
// probiert werden:
//  1. wl-copy / wl-paste, wenn WAYLAND_DISPLAY gesetzt ist
//  2. xclip, wenn DISPLAY gesetzt ist
//  3. xsel, wenn DISPLAY gesetzt ist
//
// Unter Wayland mit XWayland (beide Variablen gesetzt) dienen xclip und xsel
// als Rückfall, wenn wl-clipboard fehlt: GNOME (Mutter) und KDE (KWin)
// gleichen die X- und die Wayland-Zwischenablage ab. Ohne DISPLAY würden
// xclip und xsel nur "Can't open display" melden, darum fehlen sie dann.
//
// @param env - DISPLAY und WAYLAND_DISPLAY des lokalen Prozesses
// @param dir - Schreiben oder Lesen
// @return []clipboardCandidate - mögliche Werkzeuge, leer ohne grafische Sitzung
// @date   2026-12-13 13:30
func clipboardCandidates(env clipboardEnv, dir clipboardDirection) []clipboardCandidate {
	var list []clipboardCandidate
	if env.waylandDisplay != "" {
		if dir == clipboardWrite {
			list = append(list, clipboardCandidate{clipboardToolWlCopy, nil})
		} else {
			list = append(list, clipboardCandidate{clipboardToolWlPaste, []string{"--no-newline"}})
		}
	}
	if env.display != "" {
		if dir == clipboardWrite {
			list = append(list,
				clipboardCandidate{clipboardToolXclip, []string{"-in", "-selection", "clipboard"}},
				clipboardCandidate{clipboardToolXsel, []string{"--input", "--clipboard"}},
			)
		} else {
			list = append(list,
				clipboardCandidate{clipboardToolXclip, []string{"-out", "-selection", "clipboard"}},
				clipboardCandidate{clipboardToolXsel, []string{"--output", "--clipboard"}},
			)
		}
	}
	return list
}

// clipboardToolMissingError meldet, dass kein Werkzeug gefunden wurde.
// errors.Is(err, errClipboardToolMissing) ist dafür true.
type clipboardToolMissingError struct {
	// gesuchte Programmnamen in Suchreihenfolge
	searched []string
	// true = reines Wayland (WAYLAND_DISPLAY gesetzt, DISPLAY leer): Dann
	// hilft nur wl-clipboard, xclip/xsel bräuchten einen X-Server
	waylandOnly bool
}

// Error liefert die Meldung für das Log (ohne Inhalt).
//
// @return string - z. B. "kein Zwischenablage-Werkzeug gefunden (gesucht: xclip, xsel)"
// @date   2026-12-13 13:50
func (e *clipboardToolMissingError) Error() string {
	return fmt.Sprintf("%s (gesucht: %s)", errClipboardToolMissing, strings.Join(e.searched, ", "))
}

// Unwrap macht errors.Is(err, errClipboardToolMissing) möglich.
//
// @return error - errClipboardToolMissing
// @date   2026-12-13 13:50
func (e *clipboardToolMissingError) Unwrap() error {
	return errClipboardToolMissing
}

// clipboardErrorWaylandOnly meldet, ob ein "Werkzeug fehlt"-Fehler aus
// einer reinen Wayland-Sitzung stammt (Hinweis: wl-clipboard installieren).
//
// @param err - Fehler aus dem Schreibversuch
// @return bool - true = reines Wayland ohne wl-copy
// @date   2026-12-13 13:50
func clipboardErrorWaylandOnly(err error) bool {
	var missing *clipboardToolMissingError
	return errors.As(err, &missing) && missing.waylandOnly
}

// lookPathAbsolute sucht ein Programm im PATH des lokalen Prozesses.
// Siehe lookPathAbsoluteIn.
//
// @param name - Programmname ohne Pfad
// @return string - absoluter Pfad
// @return error - nicht gefunden
// @date   2026-12-13 13:50
func lookPathAbsolute(name string) (string, error) {
	return lookPathAbsoluteIn(os.Getenv("PATH"), name)
}

// lookPathAbsoluteIn sucht name in den Ordnern einer PATH-Liste.
//
// Anders als exec.LookPath: Leere und relative Einträge (".", "bin")
// werden übersprungen. exec.LookPath liefert beim ersten Treffer in einem
// relativen Eintrag exec.ErrDot und bricht dort ab - bei PATH=".:/usr/bin"
// würde /usr/bin/xclip dann nie gefunden. Ein Programm aus dem aktuellen
// Ordner (z. B. einem heruntergeladenen Verzeichnis) wird hier nie benutzt.
// Treffer muss eine reguläre, ausführbare Datei sein (Symlinks werden
// aufgelöst, z. B. /etc/alternatives).
//
// @param pathList - Inhalt von PATH
// @param name - Programmname ohne Pfad
// @return string - absoluter Pfad des ersten Treffers
// @return error - exec.ErrNotFound, wenn nichts passt
// @date   2026-12-13 13:50
func lookPathAbsoluteIn(pathList, name string) (string, error) {
	// Namen mit Pfadtrenner sind keine Programmnamen
	if name == "" || strings.ContainsAny(name, `/\`) {
		return "", exec.ErrNotFound
	}
	for _, dir := range filepath.SplitList(pathList) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		return candidate, nil
	}
	return "", exec.ErrNotFound
}

// findClipboardTool sucht das erste vorhandene Werkzeug. Wird bei jedem
// Zugriff neu aufgerufen, damit ein nachinstalliertes Werkzeug sofort wirkt.
// Fehlt jedes Werkzeug, wird kein Prozess gestartet - die Suche kostet nur
// einige stat-Aufrufe.
//
// @param env - DISPLAY und WAYLAND_DISPLAY des lokalen Prozesses
// @param lookPath - Suchfunktion (lookPathAbsolute, in Tests ersetzbar)
// @param dir - Schreiben oder Lesen
// @return clipboardTool - gefundenes Werkzeug mit vollem Pfad
// @return error - errClipboardNoDisplay oder *clipboardToolMissingError
// @date   2026-12-13 13:50
func findClipboardTool(env clipboardEnv, lookPath func(string) (string, error), dir clipboardDirection) (clipboardTool, error) {
	candidates := clipboardCandidates(env, dir)
	if len(candidates) == 0 {
		return clipboardTool{}, errClipboardNoDisplay
	}
	names := make([]string, 0, len(candidates))
	for _, c := range candidates {
		names = append(names, c.name)
		path, err := lookPath(c.name)
		if err != nil || path == "" {
			continue
		}
		return clipboardTool{name: c.name, path: path, args: c.args}, nil
	}
	return clipboardTool{}, &clipboardToolMissingError{
		searched:    names,
		waylandOnly: env.waylandDisplay != "" && env.display == "",
	}
}

// clipboardRunner führt Werkzeuge für die Zwischenablage aus. Felder sind
// austauschbar, damit Tests Umgebung, Suche und Zeitlimit vorgeben können.
type clipboardRunner struct {
	// Liefert DISPLAY/WAYLAND_DISPLAY (Standard: localClipboardEnv)
	env func() clipboardEnv
	// Sucht ein Programm im PATH (Standard: lookPathAbsolute)
	lookPath func(string) (string, error)
	// Zeitlimit je Aufruf (Standard: clipboardToolTimeout)
	timeout time.Duration
	// Wartezeit auf offene Kanäle nach Prozessende (Standard: clipboardToolWaitDelay)
	waitDelay time.Duration
}

// newClipboardRunner erzeugt einen Runner mit den Standardwerten.
//
// @return *clipboardRunner - Runner für die lokale Zwischenablage
// @date   2026-12-13 13:50
func newClipboardRunner() *clipboardRunner {
	return &clipboardRunner{
		env:       localClipboardEnv,
		lookPath:  lookPathAbsolute,
		timeout:   clipboardToolTimeout,
		waitDelay: clipboardToolWaitDelay,
	}
}

// command baut den Prozess für ein Werkzeug mit Zeitlimit.
//
// stdout und stderr bleiben beim Schreiben nil (= Nullgerät): xclip, xsel und
// wl-copy laufen nach dem Lesen von stdin als Besitzer der Auswahl im
// Hintergrund weiter (Fork). Ein Kanal zu uns würde von diesem Kindprozess
// offen gehalten, und Wait käme erst nach dessen Ende zurück. So wartet Wait
// nur auf das Ende des Elternprozesses - wie bei atotto.
//
// @param ctx - Kontext mit Zeitlimit
// @param tool - gefundenes Werkzeug
// @return *exec.Cmd - vorbereiteter, noch nicht gestarteter Prozess
// @date   2026-12-13 13:30
func (r *clipboardRunner) command(ctx context.Context, tool clipboardTool) *exec.Cmd {
	cmd := exec.CommandContext(ctx, tool.path, tool.args...)
	cmd.WaitDelay = r.waitDelay
	// Plattformabhängig: eigene Prozessgruppe, beim Zeitlimit wird die
	// ganze Gruppe beendet (auch hängende Kindprozesse)
	configureClipboardProcess(cmd)
	return cmd
}

// classify wandelt den Fehler eines Werkzeugaufrufs in einen kurzen Grund
// ohne Inhalt um.
//
// @param ctx - Kontext des Aufrufs (Zeitlimit abgelaufen?)
// @param tool - aufgerufenes Werkzeug
// @param err - Fehler aus Run (nil = Erfolg)
// @return error - nil oder Fehler mit Werkzeugnamen
// @date   2026-12-13 13:30
func (r *clipboardRunner) classify(ctx context.Context, tool clipboardTool, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w (%s)", tool.name, errClipboardToolTimeout, r.timeout)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", tool.name, err)
	}
	return nil
}

// write legt text in die Zwischenablage. Das Werkzeug wird dafür jedes Mal
// neu gesucht.
//
// @param text - bereits bereinigter Text
// @return error - nil bei Erfolg, sonst Fehler ohne den Text
// @date   2026-12-13 13:30
func (r *clipboardRunner) write(text string) error {
	tool, err := findClipboardTool(r.env(), r.lookPath, clipboardWrite)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	cmd := r.command(ctx, tool)
	// Text über stdin: Go schreibt ihn in einer eigenen Goroutine und
	// schließt danach den Kanal (EOF für das Werkzeug). Hängt das Werkzeug,
	// beendet das Zeitlimit den Prozess und WaitDelay den Kanal.
	cmd.Stdin = strings.NewReader(text)
	return r.classify(ctx, tool, cmd.Run())
}

// read liest die Zwischenablage. Das Werkzeug wird dafür jedes Mal neu
// gesucht.
//
// @return string - Inhalt der Zwischenablage
// @return error - nil bei Erfolg, sonst Fehler
// @date   2026-12-13 13:30
func (r *clipboardRunner) read() (string, error) {
	tool, err := findClipboardTool(r.env(), r.lookPath, clipboardRead)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	cmd := r.command(ctx, tool)
	var out bytes.Buffer
	// Beim Lesen brauchen wir stdout. Lese-Werkzeuge forken nicht; hält ein
	// Kindprozess den Kanal trotzdem offen, greift WaitDelay.
	cmd.Stdout = &out
	if err := r.classify(ctx, tool, cmd.Run()); err != nil {
		return "", err
	}
	return out.String(), nil
}

// clipboardErrorNeedsHint meldet, ob dem Nutzer ein Hinweis hilft: nur wenn
// eine grafische Sitzung da ist, aber kein Werkzeug gefunden wurde.
// Bei fehlender grafischen Sitzung, Zeitlimit oder Exit-Code != 0 hilft
// "installiere xclip" nicht (bzw. das Terminal kann OSC 52 vielleicht selbst).
//
// @param err - Fehler aus dem Schreibversuch
// @return bool - true = Hinweis anzeigen
// @date   2026-12-13 13:30
func clipboardErrorNeedsHint(err error) bool {
	return errors.Is(err, errClipboardToolMissing)
}

// clipboardErrorDisablesSession meldet, ob nach diesem Fehler in der
// laufenden Terminal-Sitzung kein Werkzeug mehr aufgerufen werden soll:
//   - Zeitlimit: Hängt das Werkzeug (z. B. eingefrorener X-Server oder
//     Compositor), würde jede weitere OSC-52-Sequenz die Ausgabe wieder
//     2 s anhalten. Ein Server könnte so mit vielen kurzen Sequenzen
//     exit, Verbindungsende und Alt+F4 blockieren.
//   - Keine grafische Sitzung: wird während der Sitzung nicht besser.
//
// Bei "Werkzeug fehlt" bleibt das Kopieren erlaubt: Dann läuft nur die
// billige Suche ohne Prozessstart, und ein nachinstalliertes xclip wirkt.
//
// @param err - Fehler aus dem Schreibversuch
// @return bool - true = Kopieren für diese Sitzung abschalten
// @date   2026-12-13 13:50
func clipboardErrorDisablesSession(err error) bool {
	return errors.Is(err, errClipboardToolTimeout) || errors.Is(err, errClipboardNoDisplay)
}

// clipboardErrorReasonMax ist die Höchstlänge (in Zeichen) eines Grundes im Log.
const clipboardErrorReasonMax = 200

// describeClipboardError macht aus einem Fehler einen kurzen, bereinigten
// Grund für das Log: Steuerzeichen werden entfernt, die Länge begrenzt.
// Die Fehler dieser Datei enthalten nie den kopierten Text; die Bereinigung
// schützt das Log zusätzlich vor fremden Fehlertexten (z. B. von atotto).
//
// @param err - Fehler (nil = leerer Text)
// @return string - einzeiliger Grund
// @date   2026-12-13 13:30
func describeClipboardError(err error) string {
	if err == nil {
		return ""
	}
	reason := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return ' '
		}
		return r
	}, err.Error())
	reason = strings.TrimSpace(reason)
	if runes := []rune(reason); len(runes) > clipboardErrorReasonMax {
		reason = string(runes[:clipboardErrorReasonMax]) + "..."
	}
	return reason
}
