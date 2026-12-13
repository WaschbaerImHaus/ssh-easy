// Tests für die Werkzeugsuche der Zwischenablage (Build 96, clipboard_tool.go).
//
// Hintergrund: Unter Linux schreibt und liest ssh-easy die Zwischenablage über
// wl-copy/wl-paste, xclip oder xsel. Welches Werkzeug gewählt wird, hängt nur
// von DISPLAY, WAYLAND_DISPLAY und dem PATH des LOKALEN Prozesses ab. Die Suche
// ist plattformneutral und läuft hier gegen eine Stub-Suchfunktion.
//
// Prüft:
//   - alle Kombinationen aus DISPLAY, WAYLAND_DISPLAY und vorhandenen
//     Werkzeugen (Schreiben und Lesen) gegen eine unabhängig formulierte Erwartung
//   - Rückfall auf xclip/xsel unter XWayland, wl-copy ohne DISPLAY, kein Werkzeug
//   - Die Fehlermeldung nennt die gesuchten Namen
//   - feste Argumente der Werkzeuge
//   - jeder Aufruf sucht neu (kein Zwischenspeicher)
//
// @author Kurt Ingwer
// @date   2026-12-13 14:00

package main

import (
	"errors"
	"strings"
	"testing"
)

// clipFakeLookPath liefert eine Suchfunktion, die nur die genannten Werkzeuge
// "findet" (Pfad "/fake/<Name>"), und zählt die Suchanfragen.
//
// @param have - Namen der vorhandenen Werkzeuge
// @param asked - Mitschnitt der angefragten Namen (darf nil sein)
// @return func(string) (string, error) - Ersatz für exec.LookPath
// @date   2026-12-13 14:00
func clipFakeLookPath(have map[string]bool, asked *[]string) func(string) (string, error) {
	return func(name string) (string, error) {
		if asked != nil {
			*asked = append(*asked, name)
		}
		if have[name] {
			return "/fake/" + name, nil
		}
		return "", errors.New("nicht gefunden: " + name)
	}
}

// clipExpectedTool ist die unabhängig vom Produktivcode formulierte
// Erwartung: Wayland zuerst (wl-copy bzw. wl-paste), danach xclip, danach
// xsel - die beiden X-Werkzeuge nur mit DISPLAY.
//
// @param env - Umgebung
// @param have - vorhandene Werkzeuge
// @param dir - Richtung
// @return string - Name des erwarteten Werkzeugs, "" = keines
// @date   2026-12-13 14:00
func clipExpectedTool(env clipboardEnv, have map[string]bool, dir clipboardDirection) string {
	wl := "wl-copy"
	if dir == clipboardRead {
		wl = "wl-paste"
	}
	if env.waylandDisplay != "" && have[wl] {
		return wl
	}
	if env.display != "" && have["xclip"] {
		return "xclip"
	}
	if env.display != "" && have["xsel"] {
		return "xsel"
	}
	return ""
}

// TestClipboardFindMatrix prüft ALLE Kombinationen: 4 Umgebungen (weder noch,
// nur DISPLAY, nur WAYLAND_DISPLAY, beide) x 16 Mengen vorhandener Werkzeuge
// x 2 Richtungen. Randfall: Ein Werkzeug, das nicht zur Sitzung passt (wl-copy
// ohne WAYLAND_DISPLAY, xclip ohne DISPLAY), darf nie gewählt werden.
func TestClipboardFindMatrix(t *testing.T) {
	names := []string{"wl-copy", "wl-paste", "xclip", "xsel"}
	envs := []clipboardEnv{
		{},
		{display: ":0"},
		{waylandDisplay: "wayland-0"},
		{waylandDisplay: "wayland-0", display: ":0"},
	}
	for _, env := range envs {
		for mask := 0; mask < 16; mask++ {
			have := map[string]bool{}
			for i, n := range names {
				if mask&(1<<i) != 0 {
					have[n] = true
				}
			}
			for _, dir := range []clipboardDirection{clipboardWrite, clipboardRead} {
				want := clipExpectedTool(env, have, dir)
				tool, err := findClipboardTool(env, clipFakeLookPath(have, nil), dir)
				switch {
				case env.display == "" && env.waylandDisplay == "":
					if !errors.Is(err, errClipboardNoDisplay) {
						t.Errorf("env %+v have %v dir %d: erwartet errClipboardNoDisplay, erhalten %v", env, have, dir, err)
					}
				case want == "":
					if !errors.Is(err, errClipboardToolMissing) {
						t.Errorf("env %+v have %v dir %d: erwartet errClipboardToolMissing, erhalten %v (%q)", env, have, dir, err, tool.name)
					}
					if errors.Is(err, errClipboardNoDisplay) {
						t.Errorf("env %+v: Missing darf nicht als NoDisplay gelten", env)
					}
				default:
					if err != nil || tool.name != want {
						t.Errorf("env %+v have %v dir %d: erwartet %q, erhalten %q (%v)", env, have, dir, want, tool.name, err)
					} else if tool.path != "/fake/"+want {
						t.Errorf("Pfad = %q, erwartet den von LookPath gelieferten", tool.path)
					}
				}
			}
		}
	}
}

// TestClipboardFindXWaylandFallback prüft den Rückfall unter XWayland: Fehlt
// wl-clipboard, aber DISPLAY ist gesetzt, dienen xclip und danach xsel (GNOME
// und KDE gleichen die Zwischenablagen ab). wl-copy hat Vorrang, wenn da.
func TestClipboardFindXWaylandFallback(t *testing.T) {
	env := clipboardEnv{waylandDisplay: "wayland-0", display: ":0"}
	for _, dir := range []clipboardDirection{clipboardWrite, clipboardRead} {
		tool, err := findClipboardTool(env, clipFakeLookPath(map[string]bool{"xclip": true, "xsel": true}, nil), dir)
		if err != nil || tool.name != "xclip" {
			t.Errorf("dir %d: ohne wl-clipboard erwartet xclip, erhalten %q (%v)", dir, tool.name, err)
		}
		tool, err = findClipboardTool(env, clipFakeLookPath(map[string]bool{"xsel": true}, nil), dir)
		if err != nil || tool.name != "xsel" {
			t.Errorf("dir %d: nur xsel erwartet xsel, erhalten %q (%v)", dir, tool.name, err)
		}
	}
	tool, err := findClipboardTool(env, clipFakeLookPath(map[string]bool{"wl-copy": true, "xclip": true}, nil), clipboardWrite)
	if err != nil || tool.name != "wl-copy" {
		t.Errorf("wl-copy hat Vorrang vor xclip: erhalten %q (%v)", tool.name, err)
	}
	tool, err = findClipboardTool(env, clipFakeLookPath(map[string]bool{"wl-paste": true, "xclip": true}, nil), clipboardRead)
	if err != nil || tool.name != "wl-paste" {
		t.Errorf("wl-paste hat Vorrang vor xclip: erhalten %q (%v)", tool.name, err)
	}
}

// TestClipboardFindWlCopyWithoutWayland prüft: Nur DISPLAY gesetzt und nur
// wl-copy/wl-paste installiert: Fehler "Werkzeug fehlt" - wl-copy würde ohne
// Wayland-Sitzung selbst scheitern. Umgekehrt wird xclip ohne DISPLAY nie
// gesucht (sonst nur "Can't open display").
func TestClipboardFindWlCopyWithoutWayland(t *testing.T) {
	var asked []string
	_, err := findClipboardTool(clipboardEnv{display: ":0"}, clipFakeLookPath(map[string]bool{"wl-copy": true, "wl-paste": true}, &asked), clipboardWrite)
	if !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("erwartet errClipboardToolMissing, erhalten %v", err)
	}
	for _, n := range asked {
		if strings.HasPrefix(n, "wl-") {
			t.Errorf("%q gesucht, obwohl WAYLAND_DISPLAY leer ist", n)
		}
	}
	asked = nil
	_, err = findClipboardTool(clipboardEnv{waylandDisplay: "wayland-0"}, clipFakeLookPath(map[string]bool{"xclip": true, "xsel": true}, &asked), clipboardRead)
	if !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("erwartet errClipboardToolMissing, erhalten %v", err)
	}
	for _, n := range asked {
		if n == "xclip" || n == "xsel" {
			t.Errorf("%q gesucht, obwohl DISPLAY leer ist", n)
		}
	}
}

// TestClipboardFindNoDisplaySearchesNothing prüft: Ohne grafische Sitzung wird
// gar nicht erst gesucht, und der Fehler ist NoDisplay (kein Hinweis auf
// fehlende Werkzeuge: xclip nachzuinstallieren würde nicht helfen).
func TestClipboardFindNoDisplaySearchesNothing(t *testing.T) {
	var asked []string
	have := map[string]bool{"wl-copy": true, "wl-paste": true, "xclip": true, "xsel": true}
	_, err := findClipboardTool(clipboardEnv{}, clipFakeLookPath(have, &asked), clipboardWrite)
	if !errors.Is(err, errClipboardNoDisplay) || errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("erwartet nur errClipboardNoDisplay, erhalten %v", err)
	}
	if len(asked) != 0 {
		t.Errorf("ohne grafische Sitzung darf nichts gesucht werden: %v", asked)
	}
	if clipboardErrorNeedsHint(err) {
		t.Error("ohne grafische Sitzung darf kein Hinweis erscheinen")
	}
}

// TestClipboardFindMissingNamesSearched prüft die Meldung bei fehlendem
// Werkzeug: Sie nennt genau die gesuchten Namen, in der Suchreihenfolge, und
// ist umhüllt (errors.Is). Randfall: Leere Pfade ("", nil) zählen als nicht gefunden.
func TestClipboardFindMissingNamesSearched(t *testing.T) {
	cases := []struct {
		env  clipboardEnv
		dir  clipboardDirection
		want string
		not  []string
	}{
		{clipboardEnv{display: ":0"}, clipboardWrite, "gesucht: xclip, xsel", []string{"wl-copy", "wl-paste"}},
		{clipboardEnv{display: ":0"}, clipboardRead, "gesucht: xclip, xsel", []string{"wl-copy", "wl-paste"}},
		{clipboardEnv{waylandDisplay: "w"}, clipboardWrite, "gesucht: wl-copy)", []string{"xclip", "xsel"}},
		{clipboardEnv{waylandDisplay: "w"}, clipboardRead, "gesucht: wl-paste)", []string{"xclip", "xsel"}},
		{clipboardEnv{waylandDisplay: "w", display: ":0"}, clipboardWrite, "gesucht: wl-copy, xclip, xsel", nil},
		{clipboardEnv{waylandDisplay: "w", display: ":0"}, clipboardRead, "gesucht: wl-paste, xclip, xsel", nil},
	}
	for _, c := range cases {
		_, err := findClipboardTool(c.env, clipFakeLookPath(nil, nil), c.dir)
		if !errors.Is(err, errClipboardToolMissing) {
			t.Errorf("env %+v: erwartet errClipboardToolMissing, erhalten %v", c.env, err)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("env %+v dir %d: Meldung %q enthält nicht %q", c.env, c.dir, err.Error(), c.want)
		}
		for _, n := range c.not {
			if strings.Contains(err.Error(), n) {
				t.Errorf("env %+v: Meldung %q nennt unpassendes Werkzeug %q", c.env, err.Error(), n)
			}
		}
	}
	// Leerer Pfad ohne Fehler = nicht gefunden
	empty := func(string) (string, error) { return "", nil }
	if _, err := findClipboardTool(clipboardEnv{display: ":0"}, empty, clipboardWrite); !errors.Is(err, errClipboardToolMissing) {
		t.Errorf("leerer Pfad muss als fehlend gelten: %v", err)
	}
}

// TestClipboardFindArgs prüft die festen Argumente jedes Werkzeugs. Der Text
// kommt später über stdin; hier darf kein Platz dafür in den Argumenten sein.
func TestClipboardFindArgs(t *testing.T) {
	env := clipboardEnv{waylandDisplay: "w", display: ":0"}
	cases := []struct {
		have map[string]bool
		dir  clipboardDirection
		env  clipboardEnv
		name string
		args string
	}{
		{map[string]bool{"wl-copy": true}, clipboardWrite, env, "wl-copy", ""},
		{map[string]bool{"xclip": true}, clipboardWrite, env, "xclip", "-in -selection clipboard"},
		{map[string]bool{"xsel": true}, clipboardWrite, env, "xsel", "--input --clipboard"},
		{map[string]bool{"wl-paste": true}, clipboardRead, env, "wl-paste", "--no-newline"},
		{map[string]bool{"xclip": true}, clipboardRead, env, "xclip", "-out -selection clipboard"},
		{map[string]bool{"xsel": true}, clipboardRead, env, "xsel", "--output --clipboard"},
	}
	for _, c := range cases {
		tool, err := findClipboardTool(c.env, clipFakeLookPath(c.have, nil), c.dir)
		if err != nil || tool.name != c.name {
			t.Errorf("%s: erhalten %q (%v)", c.name, tool.name, err)
			continue
		}
		if got := strings.Join(tool.args, " "); got != c.args {
			t.Errorf("%s dir %d: Argumente %q, erwartet %q", c.name, c.dir, got, c.args)
		}
	}
}

// TestClipboardFindLooksUpEveryTime prüft: findClipboardTool merkt sich nichts.
// Erst fehlt das Werkzeug, dann ist es da, dann wieder weg: Das Ergebnis folgt
// jedes Mal der aktuellen Suche (Kern von Build 96: nachinstalliertes xclip
// wirkt ohne Neustart).
func TestClipboardFindLooksUpEveryTime(t *testing.T) {
	have := map[string]bool{}
	env := clipboardEnv{display: ":0"}
	lp := clipFakeLookPath(have, nil)
	if _, err := findClipboardTool(env, lp, clipboardWrite); !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("1. Aufruf: %v", err)
	}
	have["xclip"] = true
	if tool, err := findClipboardTool(env, lp, clipboardWrite); err != nil || tool.name != "xclip" {
		t.Fatalf("2. Aufruf nach Installation: %q %v", tool.name, err)
	}
	delete(have, "xclip")
	if _, err := findClipboardTool(env, lp, clipboardWrite); !errors.Is(err, errClipboardToolMissing) {
		t.Fatalf("3. Aufruf nach Entfernen: %v", err)
	}
}

// TestClipboardLocalEnvReadsEveryCall prüft: localClipboardEnv liest DISPLAY
// und WAYLAND_DISPLAY bei jedem Aufruf neu aus dem Prozess (nicht beim Start).
func TestClipboardLocalEnvReadsEveryCall(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if env := localClipboardEnv(); env.display != "" || env.waylandDisplay != "" {
		t.Fatalf("leere Umgebung: %+v", env)
	}
	t.Setenv("DISPLAY", ":7")
	t.Setenv("WAYLAND_DISPLAY", "wayland-9")
	if env := localClipboardEnv(); env.display != ":7" || env.waylandDisplay != "wayland-9" {
		t.Fatalf("gesetzte Umgebung: %+v", env)
	}
}
