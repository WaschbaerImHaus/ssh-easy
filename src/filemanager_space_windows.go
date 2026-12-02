// Paket main - Datei-Manager: freier Platz auf dem lokalen PC unter
// Windows (Build 93)
//
// GetDiskFreeSpaceEx liefert "für den Aufrufer frei" (berücksichtigt
// Kontingente) und die Gesamtgröße in Bytes. Ein leeres Wechsellaufwerk
// (DVD, Kartenleser) darf keinen Windows-Fehlerdialog ("Kein Datenträger")
// öffnen: Die Go-Laufzeit schaltet ihn prozessweit ab, zusätzlich wird für
// die Dauer des Aufrufs der Fehlermodus des Threads gesetzt
// (SetThreadErrorMode). Ein hängender Netzpfad hält nur das eigene
// Kommando auf, nie die Oberfläche (höchstens eine Abfrage je Fenster).
//
// @author Kurt Ingwer
// @date   2026-12-01 20:20

//go:build windows

package main

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// spaceSetThreadErrorMode - kernel32!SetThreadErrorMode (ab Windows 7)
var spaceSetThreadErrorMode = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadErrorMode")

// localFreeSpace fragt den freien Platz eines lokalen Pfads ab.
//
// @param native - lokaler Pfad (z. B. "C:\Daten")
// @return fmSpace - freier Platz
// @return bool - false = keine Anzeige (z. B. leeres Laufwerk)
// @date   2026-12-01 20:20
func localFreeSpace(native string) (fmSpace, bool) {
	name, err := windows.UTF16PtrFromString(native)
	if err != nil {
		return fmSpace{}, false
	}
	// Fehlermodus gilt je Thread: Goroutine für die Dauer festhalten
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if spaceSetThreadErrorMode.Find() == nil {
		var old uint32
		mode := uintptr(windows.SEM_FAILCRITICALERRORS | windows.SEM_NOOPENFILEERRORBOX)
		if r, _, _ := spaceSetThreadErrorMode.Call(mode, uintptr(unsafe.Pointer(&old))); r != 0 {
			defer spaceSetThreadErrorMode.Call(uintptr(old), 0)
		}
	}
	var avail, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(name, &avail, &total, &totalFree); err != nil {
		return fmSpace{}, false
	}
	return localSpaceFromBytes(avail, total)
}
