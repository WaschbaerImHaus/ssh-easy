// Tests für den Hinweistext zur fehlenden Zwischenablage (Build 96,
// txtClipboardToolMissing in i18n_extra.go).
//
// Der Nutzer soll in JEDER Sprache lesen können, welches Programm er
// installieren muss. Die Programmnamen und der Befehl sind keine Wörter einer
// Sprache und stehen darum überall wörtlich da.
//
// Prüft:
//   - 41 Sprachen, jede mit einem eigenen Eintrag (kein stiller Rückfall auf Englisch)
//   - wörtlich: xclip, xsel, wl-clipboard und "sudo apt install xclip"
//   - nicht leer, einzeilig, ohne Steuerzeichen, ohne Platzhalter
//   - außer Englisch nie die englische Kopie
//   - der Zugriff über m.tr liefert den Eintrag der Sprache
//
// @author Kurt Ingwer
// @date   2026-12-13 14:00

package main

import (
	"strings"
	"testing"
	"unicode"
)

// TestClipboardToolMissingTextAllLanguages prüft den Hinweistext in allen 41
// Sprachen direkt in der Tabelle (der Rückfall von extraText auf Englisch würde
// eine fehlende Übersetzung sonst verdecken).
func TestClipboardToolMissingTextAllLanguages(t *testing.T) {
	if len(AvailableLanguages) != 41 {
		t.Fatalf("%d Sprachen, erwartet 41", len(AvailableLanguages))
	}
	english := extraTranslations[LangEnglish][txtClipboardToolMissing]
	if english == "" {
		t.Fatal("englischer Hinweistext fehlt")
	}
	seen := map[string]Language{}
	for _, opt := range AvailableLanguages {
		text, ok := extraTranslations[opt.Code][txtClipboardToolMissing]
		if !ok || strings.TrimSpace(text) == "" {
			t.Errorf("%s (%s): Hinweistext fehlt", opt.Code, opt.English)
			continue
		}
		for _, want := range []string{"xclip", "xsel", "wl-clipboard", "sudo apt install xclip"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: %q enthält nicht wörtlich %q", opt.Code, text, want)
			}
		}
		if strings.Contains(text, "%") {
			t.Errorf("%s: Platzhalter im Hinweistext: %q", opt.Code, text)
		}
		for _, r := range text {
			if unicode.IsControl(r) {
				t.Errorf("%s: Steuerzeichen U+%04X im Hinweistext", opt.Code, r)
			}
		}
		if text != strings.TrimSpace(text) {
			t.Errorf("%s: Leerraum am Rand: %q", opt.Code, text)
		}
		if opt.Code != LangEnglish && text == english {
			t.Errorf("%s: englische Kopie nicht übersetzt", opt.Code)
		}
		if len([]rune(text)) > 200 {
			t.Errorf("%s: %d Zeichen, zu lang für die Statusseite", opt.Code, len([]rune(text)))
		}
		if other, dup := seen[text]; dup {
			t.Errorf("%s und %s haben denselben Text", opt.Code, other)
		}
		seen[text] = opt.Code
	}
	// Die Tabelle enthält keine Sprache, die nicht angeboten wird
	for code, texts := range extraTranslations {
		if _, ok := texts[txtClipboardToolMissing]; !ok {
			continue
		}
		found := false
		for _, opt := range AvailableLanguages {
			if opt.Code == code {
				found = true
			}
		}
		if !found {
			t.Errorf("Hinweistext für nicht angebotene Sprache %q", code)
		}
	}
}

// TestClipboardToolMissingWaylandTextAllLanguages prüft den Hinweistext für
// reines Wayland in allen 41 Sprachen: wörtlich wl-clipboard und "sudo apt
// install wl-clipboard", aber weder xclip noch xsel (ohne X-Server nutzlos),
// nicht leer, einzeilig, ohne Platzhalter, nicht der Text für X11, außer
// Englisch keine englische Kopie.
func TestClipboardToolMissingWaylandTextAllLanguages(t *testing.T) {
	english := extraTranslations[LangEnglish][txtClipboardToolMissingWayland]
	if english == "" {
		t.Fatal("englischer Wayland-Text fehlt")
	}
	seen := map[string]Language{}
	for _, opt := range AvailableLanguages {
		text, ok := extraTranslations[opt.Code][txtClipboardToolMissingWayland]
		if !ok || strings.TrimSpace(text) == "" {
			t.Errorf("%s (%s): Wayland-Text fehlt", opt.Code, opt.English)
			continue
		}
		for _, want := range []string{"wl-clipboard", "sudo apt install wl-clipboard"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: %q enthält nicht wörtlich %q", opt.Code, text, want)
			}
		}
		for _, bad := range []string{"xclip", "xsel", "%"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s: %q enthält %q", opt.Code, text, bad)
			}
		}
		for _, r := range text {
			if unicode.IsControl(r) {
				t.Errorf("%s: Steuerzeichen U+%04X", opt.Code, r)
			}
		}
		if text != strings.TrimSpace(text) {
			t.Errorf("%s: Leerraum am Rand: %q", opt.Code, text)
		}
		if text == extraTranslations[opt.Code][txtClipboardToolMissing] {
			t.Errorf("%s: Wayland-Text gleicht dem X11-Text", opt.Code)
		}
		if opt.Code != LangEnglish && text == english {
			t.Errorf("%s: englische Kopie nicht übersetzt", opt.Code)
		}
		if len([]rune(text)) > 200 {
			t.Errorf("%s: %d Zeichen, zu lang", opt.Code, len([]rune(text)))
		}
		if other, dup := seen[text]; dup {
			t.Errorf("%s und %s haben denselben Text", opt.Code, other)
		}
		seen[text] = opt.Code
	}
}

// TestClipboardToolMissingTextViaModel prüft den Zugriff über m.tr: In jeder
// Sprache liefert er genau den Tabelleneintrag, nie den Schlüssel selbst.
func TestClipboardToolMissingTextViaModel(t *testing.T) {
	m := newListTestModel(t, "A")
	for _, opt := range AvailableLanguages {
		m.language = opt.Code
		got := m.tr(txtClipboardToolMissing)
		if got != extraTranslations[opt.Code][txtClipboardToolMissing] || got == string(txtClipboardToolMissing) {
			t.Errorf("%s: m.tr liefert %q", opt.Code, got)
		}
		gotWayland := m.tr(txtClipboardToolMissingWayland)
		if gotWayland != extraTranslations[opt.Code][txtClipboardToolMissingWayland] || gotWayland == string(txtClipboardToolMissingWayland) {
			t.Errorf("%s: m.tr liefert für Wayland %q", opt.Code, gotWayland)
		}
	}
	m.language = LangDeutsch
	if got := m.tr(txtClipboardToolMissing); !strings.Contains(got, "Kopieren") {
		t.Errorf("Deutsch: %q", got)
	}
}
