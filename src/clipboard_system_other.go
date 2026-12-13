//go:build !(linux || freebsd || netbsd || openbsd || dragonfly || solaris)

// Paket main - Zwischenablage unter Windows und macOS
//
// Hier bleibt es beim bisherigen Weg über atotto/clipboard:
// Windows nutzt die Win32-API direkt, macOS ruft pbcopy/pbpaste bei jedem
// Zugriff neu auf. Das Problem "Werkzeug nur beim Start gesucht" gibt es
// auf diesen Systemen nicht.
//
// @author Kurt Ingwer
// @date   2026-12-13 13:30

package main

import (
	"os/exec"

	"github.com/atotto/clipboard"
)

// systemClipboardWrite legt Text über atotto/clipboard in die Zwischenablage.
//
// @param text - bereits bereinigter Text
// @return error - Fehler von atotto
// @date   2026-12-13 13:30
func systemClipboardWrite(text string) error {
	return clipboard.WriteAll(text)
}

// systemClipboardRead liest die Zwischenablage über atotto/clipboard.
//
// @return string - Inhalt
// @return error - Fehler von atotto
// @date   2026-12-13 13:30
func systemClipboardRead() (string, error) {
	return clipboard.ReadAll()
}

// configureClipboardProcess tut hier nichts: Der Werkzeug-Runner aus
// clipboard_tool.go wird auf diesen Systemen nicht benutzt. Beim Zeitlimit
// beendet exec.CommandContext den Prozess selbst.
//
// @param cmd - Prozess (unverändert)
// @date   2026-12-13 13:30
func configureClipboardProcess(cmd *exec.Cmd) {}
