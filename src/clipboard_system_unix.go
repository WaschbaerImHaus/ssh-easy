//go:build linux || freebsd || netbsd || openbsd || dragonfly || solaris

// Paket main - Zwischenablage unter Linux und den übrigen Unix-Systemen (ohne macOS)
//
// Statt atotto/clipboard (sucht die Werkzeuge nur einmal beim Start) wird
// hier bei jedem Zugriff neu gesucht (clipboard_tool.go). So wirkt ein
// nachinstalliertes xclip ohne Neustart von ssh-easy. Die Build-Tags
// entsprechen denen von atotto/clipboard für den Unix-Weg.
//
// @author Kurt Ingwer
// @date   2026-12-13 13:30

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// systemClipboard ist der Runner für die lokale Zwischenablage.
var systemClipboard = newClipboardRunner()

// systemClipboardWrite legt Text in die Zwischenablage (wl-copy, xclip, xsel).
//
// @param text - bereits bereinigter Text
// @return error - Fehler ohne den Text
// @date   2026-12-13 13:30
func systemClipboardWrite(text string) error {
	return systemClipboard.write(text)
}

// systemClipboardRead liest die Zwischenablage (wl-paste, xclip, xsel).
//
// @return string - Inhalt
// @return error - Fehler
// @date   2026-12-13 13:30
func systemClipboardRead() (string, error) {
	return systemClipboard.read()
}

// configureClipboardProcess startet das Werkzeug in einer eigenen
// Prozessgruppe. Beim Zeitlimit wird die ganze Gruppe beendet - auch
// Kindprozesse, die ein hängendes Werkzeug gestartet hat. Ohne Zeitlimit
// bleibt der Hintergrundprozess von xclip/xsel/wl-copy unberührt (er hält
// die Auswahl, bis ein anderes Programm sie übernimmt).
//
// @param cmd - mit exec.CommandContext erzeugter, noch nicht gestarteter Prozess
// @date   2026-12-13 13:50
func configureClipboardProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Ist der Elternprozess schon eingesammelt (Ende genau an der
		// Zeitgrenze), darf die Gruppe NICHT mehr beendet werden: Sonst
		// träfe es den gerade geforkten Hintergrundprozess von xclip/xsel,
		// der die Auswahl hält. os.ErrProcessDone zurückgeben = kein Fehler.
		if err := cmd.Process.Signal(syscall.Signal(0)); errors.Is(err, os.ErrProcessDone) {
			return err
		}
		// Negative PID = ganze Prozessgruppe
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			// Gruppe nicht mehr da: Prozess war schon beendet
			return cmd.Process.Kill()
		}
		return nil
	}
}
