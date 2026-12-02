# Projekt-Memory - ssh-easy

## Projektueberblick
- SSH-Verbindungsmanager mit Go TUI (Bubbletea/Lipgloss)
- Local Port Forwarding ueber golang.org/x/crypto/ssh
- Cross-Compilation: Linux/Windows x86/ARM
- Konfiguration: ~/.ssh-easy/connections.json
- Log-Datei: ~/.ssh-easy/ssh-easy.log

## Technologie
- Go 1.27.2 (seit Build 44; go.mod-Minimum 1.26.0)
- Bubbletea v1.3.10, Lipgloss v1.1.0, Bubbles v1.0.0
- golang.org/x/crypto v0.58.0 (Build 44, CVE-Fix)
- OSC 52: src/osc52.go filtert SSH-Ausgabe, schreibt Zwischenablage (conhost kann kein OSC 52)
- Bracketed Paste (Build 47): src/bracketed_paste.go - Tracker hinter dem OSC-52-Filter erkennt ESC[?2004h/l, preparePaste() schliesst Shift+Einfg-Text ein; forwardStdinWithPaste/attachOutputFilters haben dafuer einen pasteMode-Parameter

## Dateistruktur (Build 3)
- src/main.go - Einstiegspunkt (Logger + SSHManager)
- src/types.go - Datenstrukturen (Connection, TunnelConfig, AppConfig)
- src/config.go - JSON laden/speichern (atomar) + ConfigCache
- src/ssh.go - Tunnel-Helfer, Key-Generierung, Disconnect
- src/ssh_manager.go - SSHManager mit Reconnect, Keepalive, Agent
- src/logger.go - Datei-basiertes Logging
- src/tui.go - TUI-Core (Model, Styles, Dispatch)
- src/tui_list.go - Listenansicht
- src/tui_form.go - Formular + Connect
- src/tui_status.go - Statusansicht
- src/tui_keygen.go - Key-Generierung

## Datei-Manager (MC-Modus, ab Build 53, 2026-10-21)
- Letzter Listeneintrag (rowFileManager, Leerzeile davor) -> linke/rechte Verbindung wählen (ab Build 55: Platzhalter "(nicht ausgewählt)" zuerst, Enter darauf wirkungslos = Zwang zur bewussten Wahl; links gewählte rechts ausgeblendet) -> eigene SSH-Verbindungen ohne Tunnel (SSHManager.ConnectStandalone) + SFTP (github.com/pkg/sftp)
- Stand Build 65: F6 Verschieben (runCopy mit move: Quelle erst nach Umbenennen löschen, sameEntry-Prüfdatei gegen "Ziel = Quelle" über zweiten Verbindungseintrag, movesIntoItself), F7 MkDir (safeCopyName), F8 Löschen (runDelete, Bestätigung NUR j/y, kein Enter; Lstat, nie Symlinks folgen). src/ssh-easy aus dem Repo genommen (.gitignore). Build 64: F9 ohne Office-Formate. Build 62: F4 Editor wie mcedit + Hex-Editor (Build 62); F9 mit Erlaubnisliste (Build 61); Betrachter mit mc-F-Tasten + F9 lokal öffnen (Build 60); F3 Ansehen (Build 59), Kopieren gehärtet (Temp-Datei O_EXCL 0600 + posix-rename, Build 58). Build 57: F5 Kopieren (rekursiv, Symlinks als Link, Rechte/Zeit, Rückfrage j/n/a/k/u/g, Fortschritt), Eintrag unter 2 Verbindungen ausgegraut. Davor: Navigation, Tab, F10/q zurück, Markieren (Einfg = Eintrag + weiter, * = alles umkehren wie mc, Dateien UND Verzeichnisse); Menü + F1-F9 nur optisch; 3 Farbmodi vorbereitet (Umschalten später über Optionen)
- Mockups: claude-generated/mc-mockup.html
- Build 66-68: F8 prüft nach ReadDir (Lstat ganze Kette) und vor jedem Remove (Lstat Eltern) IMMER per Lstat, zusätzlich RealPath-Vergleich (remoteFS.RealPath); Fensterverzeichnis selbst darf Symlink sein (ohne RealPath: Vergleich mit Zustand beim Start, Build 69); errDeleteRace. RealPath nie als Ersatz (fail-open, Review Build 67)
- Build 70: "Lokaler PC" (localFS in filemanager_local.go, Pseudo-Verbindung fmLocalConnID, erster Eintrag der Auswahl; Windows: "/" = Laufwerksliste, "/C:/x" = C:\x, ".." über C:\ -> Laufwerke; F5-F8 in der Laufwerksliste gesperrt; validWindowsName + nameValidator; Server->PC markDownloads; Build 71: MOTW vor chmod auf Temp-Datei, Fehler = nicht ablegen; Build 74: Symlinks Server->PC gar nicht mehr anlegen, nur melden). Datei-Manager ab EINER Verbindung (txtFMNeedConnection)
- Build 73: Menüs wie mc (tui_filemanager_menu.go; F9 öffnet Menü des aktiven Fensters; Links/Rechts: Neu einlesen + Strg+R; Datei: F3-F8, *, F10; Optionen: Aussehen + Endungen für F9; "Befehl" entfällt). Einstellungen in AppConfig (file_manager_theme, file_manager_open_extensions). F9-Endungen: keine harte Sperre, Risikohinweis j/y + Rückfrage beim Öffnen. Herunterladen (tar.gz) vom Nutzer GESTRICHEN
- Agents (2026-10-22, überarbeitet): 24 Projekt-Agents in .claude/agents/ – lead-vorarbeiter (opus); specialists tui/filemanager/ssh/terminal/windows/security (opus), config/i18n/release (sonnet); analysts code-review/security-audit (fable), requirements/debug (opus), research (sonnet); worker test-writer/refactorer/docs (sonnet); helper e2e-sshd (sonnet), test-runner/cross-check/screen-preview/git-check/export-reader (haiku). Alle effort high, alle dürfen Subagents starten. Überschneidungsfrei: .claude/agents-shared/ZUSTAENDIGKEITEN.md (Aufgabenarten + Dateitabelle, jede Datei genau ein Eigentümer). Projektwissen aufgeteilt: .claude/CLAUDE.md = Kern (≤ 90 Zeilen), Fachwissen in .claude/rules/*.md (teils mit paths:). Hook .claude/hooks/check-project-structure.py (Stop blockierend + SessionStart) prüft Eigentümer, Längen, paths-Muster, Modell je Ebene, Agent-Werkzeug, Testzahl. Start: claude --agent lead-vorarbeiter. .claude/ ist gitignored (nur lokal).

## Bekannte Probleme
- /tmp auf dem LXC kann volllaufen (Cronjob eingerichtet)
- Locale de_DE.UTF-8 musste manuell generiert werden

## Build
- Build-Nummer in src/build.txt (hochzaehlen bei Aenderung)
- Output: build/ssh-easy (+ Varianten fuer ARM/Windows)

## Build 48 (2026-10-16) - 13 Nutzerwuensche
- Gruppen per Doppelpunkt, scrollbare Liste (15 Zeilen), Auto-Update (u, Standard aus), DNS-Fallback,
  5-s-Timeout + Abbruch bei Netzwerkfehler, Fenstergroesse merken, Tunnel "+N weitere"/rot,
  neue Verbindung ausgewaehlt, Shift+Einfg in Formularen (Windows NUL-Rune), Host+Benutzer bei Passwort
- Bug "erste Taste nach Terminal verschluckt": haengender stdin-Forwarder -> terminal_input*.go
- Alle Texte in 41 Sprachen; tests/i18n_complete_test.go + Stop-Hook .claude/hooks/check-translations.sh
- Offen: Taste g (Keygen) ohne Funktion (BUGS.md)

## Build 51 (2026-10-17) - Signierte Releases + Export
- Scanner 2.0.0: 25 HOCH -> 24 FP (ZWNJ in Kannada/Telugu/Persisch), 1 echt: Auto-Update ohne Signatur
- Fix: src/releasesig (Ed25519, Liste ssh-easy-SHA256SUMS + .sig, Kopfzeile bindet an Release-Tag),
  Signierwerkzeug src/cmd/release-sign, build.sh signiert automatisch
- Privater Schluessel: ~/.config/ssh-easy/release-signing.key (0600, NICHT im Repo, sichern!)
- Oeffentlicher Schluessel eingebettet in src/updater.go (releaseSigningPublicKeyHex)
- Releases haben jetzt 8 Assets (6 Binaries/Setups + SHA256SUMS + .sig) - ohne die beiden lehnt der Updater ab
- Export der Verbindungsliste (Taste E): alle/Auswahl/Gruppe, ohne key_path, AuthType key -> password, 0600, O_EXCL
- tests/source_hygiene_test.go verbietet Bidi/ZWSP/BOM im Quellcode

## Build 52 (2026-10-17) - Import
- Import (Taste I, auch bei leerer Liste): ViewImportFile (Dateiname, Vorschlag neueste Exportdatei) -> ViewImportSelect
- Gemeinsame Auswahlliste src/checklist.go (connChecklist) fuer Export und Import
- Vorhandene Namen: markiert, anfangs abgewaehlt; gewaehlt = ersetzen (lokale ID/CreatedAt/Key bleiben)
- Datei untrusted: 1 MiB, Validate + validGroupName, keine Steuer-/Cf-Zeichen (ZWNJ/ZWJ erlaubt), key_path verworfen, neue IDs

## Build 81 (2026-10-24) - Upload übers Internet + Hänger
- Nutzerbericht: 4-5 statt 40 Mbit beim Kopieren von ~/x (11.869 Dateien, 3.763 Verzeichnisse, 23 GB; 92 % der Bytes in 13 Dateien > 100 MB)
- Messverfahren: Wegwerf-sshd 127.0.0.1:2222 + Go-Proxy mit Latenz und 40-Mbit-Begrenzung (Test im Scratchpad, nicht im Repo); "schwarzes Loch" für tote Leitung
- pipeCopyAt (4 Blöcke per WriteAt gleichzeitig), copyParallel 32, setAttributes, dirJob (Verzeichnisse parallel, Einträge warten auf 0700-Elternverzeichnis), finishDirs ebenenweise parallel
- watchConnection/newSFTPFS: Keepalive 15 s, Timeout 45 s, dann client.Close; errConnectionLost + txtFMErrConnectionLost
- Fable-Audit: MITTEL behoben vor Release (gescheitertes Mkdir + Lstat durch untergeschobenen Symlink -> fremder Ordner); Review: Keepalive wertet jetzt auch eingehende Daten (activityReader), Esc nach Ablaufende = abgebrochen, dirPending-Grenze
- Offen: Temp-Datei nach Abriss bleibt liegen (BUGS.md), Download-Pausen pro Block (OPTIMIZE.md)

## Build 82 (2026-10-26) - Download-Tempo, Temp-Aufräumen, eine Verbindung
- readChunksAt: Quellen mit io.ReaderAt bis zu 4 Blöcke gleichzeitig, langsamer Start (erst nach vollem 1. Block), copyPipeChunks 10; Messung 40 ms: 35,7 -> 38,8 Mbit/s, kleine Dateien unverändert
- Temp-Aufräumen (filemanager_stale_temp.go): vormerken in listTarget, löschen am Laufende nach Lstat-Vergleich; 24 h, Server nur 0600, max. 100/Lauf, Log über copyRequest.logf
- Audit MITTEL behoben: Prüfdatei sameEntry eigener Name (.ssh-easy-probe-), fail-closed (errMoveCheckFailed)
- Nutzerwunsch: "Datei-Manager (eine Verbindung)" (rowFileManagerSingle, fm.single): ein Fenster, F5/F6 entfallen, Menüs Fenster/Datei/Optionen; F7/F8 bleiben (Auslegung, Nutzer informiert)
- Container-Neustart 2026-10-26 05:00 unterbrach die vorige Sitzung (kein Programmfehler); Sanitize-Lauf scheitert seit jeher mit "Not logged in" wegen --bare (sanitize.sh, Nutzer informiert)

## Build 83 (2026-10-27) - Windows-Setup blieb still auf alter Version
- Nutzer: "bleibt auf Build 81 hängen". Release v0.82 war korrekt; Setup: Delete der laufenden/gesperrten ssh-easy.exe scheiterte, File entpackte ssh-easy-windows-amd64.exe daneben, Rename still gescheitert, Exit 0 (typisch beim Auto-Update: Setup startet, während ssh-easy sich beendet)
- Fix: RemoveOldBinary (Delete -> Rename .old/.oldN -> warten 30 s still / 3 s UI -> Rückfrage -> Abort, Exit 2) -> RunOldUninstaller (ExecWait mit _?=, erst nach der Prüfung) -> File /oname=ssh-easy.exe; DisplayVersion aus -DVERSION/-DBUILD (vorher immer "0.15.0 (Build 15)")
- Prüfen: debugging/installer_wine_check.sh (wine + wine32:i386 im LXC installiert, 6 Fälle)
- Nutzer strich die offenen Punkte (3 Features + Bug Taste g); "X während SSH-Sitzung" steht noch unter Offen (nachgefragt)

## Build 84 (2026-10-27) - Hauptmenü m, Kopie c, Reset r, sofort speichern
- m: showMenu (Standard aus, Hinweis "m:Menü", Update-Status bleibt sichtbar), listChromeLines 14
- c: connection_copy.go nextCopyName (" #N", erste freie Zahl ab 2, vorhandenes " #N" ersetzt); keine Schlüssel. Build 85: Host wird mitkopiert (Nutzerwunsch), Fokus auf Name wie bei n
- r: console_state.go, consoleDefaults = Stand beim Start vor applyStartup*; Standardwerte werden als 0 gespeichert
- Sofort speichern: handleWindowPoll + consoleStateSaver im SSH-Terminal (alle 2 s); updateConfig mit configUpdateMu/configFileMu
- Fable-Review: r in der Statusansicht (Schlüssel löschen) jetzt mit j/y-Rückfrage; WT-Schrift = nicht steuerbar
- README: g-Taste entfernt (funktionierte seit langem nicht)

## Build 86 (2026-10-30) - Schlüssel nach jeder Anmeldung, Merken und aussetzen
- Nutzerentscheidung: JEDE erfolgreiche Anmeldung (Passwort, Agent, anderer Schlüssel aus ~/.ssh; Hauptablauf und Datei-Manager) vergibt einer Verbindung ohne eigenen Schlüssel ungefragt einen - bewusst auch nach Agent-Login. Datei ~/.ssh/id_ed25519_<Host>_<Benutzer>[_N], OHNE Passphrase (muss im README stehen). Vorher nur nach Passwort-Eingabe, Verbindungen blieben auf "password"
- Nutzerentscheidung "Merken und aussetzen": nach Entfernen des Schlüssels (Statusansicht r, j) und nach 2 gescheiterten Versuchen (autoKeyMaxFailures) keine Vergabe mehr für diese Verbindung (AutoKeyOff/AutoKeyFailures, nicht im Export); Passwort-Anmeldung versucht es wieder und schaltet ein
- Code: connectionNeedsOwnKey + autoDeployKeyFunc (tui.go, Naht für Tests), autoAuthOrder (eigener Schlüssel vor Agent), autoKeyName (_2, _3 je Verbindung), updateKeyFields (schreibt nur eigene Felder), autoDeployMu; Sperr-Reihenfolge deployMu (bis Build 89 fmDeployMu, ab Build 90 umbenannt) -> autoDeployMu -> configUpdateMu -> configFileMu; tui_filemanager_keydeploy.go für den Datei-Manager
- c/e: Tunnel behalten Zielport und Ein/Aus (vorher 8080->80 still zu 8080->8080), e behält Schlüssel/Anmeldeart/Erstelldatum, c: Cursor am Feldende, lange Namen gekürzt (" #N" in 50 Zeichen)
- authorized_keys: keine Doppelten, fehlender Zeilenumbruch, Rechte 700/600, Entfernen auch als einziger Eintrag; geteilte Schlüssel werden nicht gelöscht
- Datei-Manager-Meldungen überschreiben sich nicht mehr
- Fable-Review Runde 2/3: Liste nach gescheitertem Versuch neu laden und vor jeder Vergabe frisch aus der Konfiguration prüfen (Aussetzen greift in der Sitzung, e setzt Zähler nicht zurück); auskommentierter Schlüssel zählt nicht als vorhanden; alte Temp-Datei kann authorized_keys nicht überschreiben; BusyBox-grep verschweigt Schreibfehler -> Zeilenabgleich vor dem Ersetzen (Fehler gab es schon vor Build 86)
- Bewusst offen: aktive Zeile mit from=/restrict,command= gilt als "schon vorhanden" (BUGS.md Offen); OPTIMIZE.md: fish/csh ungeprüft, neutraler Name für fmDeployMu/fmFreshConnection, 3 gofmt-Abweichungen in ssh_manager.go (alle drei in Build 90 erledigt, siehe unten)
- 823 Tests in 49 Dateien

## Build 87 (2026-10-31) - Verbindung merken, ein Datei-Manager, Update beim Schließen
- Nutzerentscheidung: Schalter v „Verbindung merken“ im Menü (m), Standard AUS. Nur wenn an, werden die zuletzt mit Enter gewählte Verbindung und die letzte Wahl links/rechts im Datei-Manager sofort gespeichert und beim Start vorausgewählt. Ausschalten löscht die Werte; gelöschte Verbindung in der Vorauswahl wird ignoriert; nicht im Export (AppConfig: RememberSelection, LastConnectionID, FileManagerLastLeft/-Right; rememberLocalPC = "local-pc", rememberNone = "none")
- Nutzerentscheidung: KEIN Platzhalter "(nicht ausgewählt)" mehr in der Datei-Manager-Auswahl (links wie rechts); Cursor auf dem ersten Eintrag bzw. der gemerkten Wahl
- Nutzerentscheidung: nur noch EIN Eintrag "Datei-Manager", nur ab 1 Verbindung; rein lokaler Datei-Manager ohne Verbindung entfällt; rechts "(keine)" = ein Fenster (ersetzt den Eintrag "eine Verbindung")
- Nutzerentscheidung: bei genau einer Verbindung wird rechts TROTZDEM gefragt (sonst kein Kopieren Server <-> PC)
- r löscht jetzt IMMER auch die gemerkte Auswahl; ohne steuerbare Konsole nur die Auswahl, mit Hinweis (txtSelectionResetOnly)
- Bugfix (Nutzerwunsch): Update wird auch beim Schließkreuz/Alt+F4 installiert, auch in der SSH-Sitzung. Ursachen: SIGHUP unter Linux unbehandelt; Windows CTRL_CLOSE_EVENT + 5-s-Grenze + UAC-Dialog blockiert; Bubbletea verwirft Signale während tea.Exec und ruft nach Run() signal.Stop. Fix: exit_signals*.go (closeSignals, exitTasks, watchCloseSignals, exitCodeFor), Updater: installOnExit/ApplyOnExit/applyMu, Windows-Helfer `--install-update` (updater_helper.go), icon_windows.go init() überspringt den Helfer. Grenze: Abmelden/Herunterfahren gibt Windows keine Gelegenheit. Unter Windows vom Nutzer noch zu bestätigen
- Speichern von Auto-Update-Schalter, Sprache, Datei-Manager-Optionen und Schriftgröße läuft über updateConfig (gesperrt)
- 7 neue Texte (txtFMEntry, txtFMNone, txtRememberOn/Off, txtHelpMenuExtra, txtConsoleResetAll, txtSelectionResetOnly), alte entfernt, alle 41 Sprachen
- 899 Tests in 54 Dateien

## Build 88 (2026-11-01) - Nacharbeiten aus dem Fable-Review von Build 87
- Keine neuen Texte, keine neuen Nutzerentscheidungen
- Notfall-Schließen (`runEmergency(deadline)`): Terminal wiederherstellen -> apply -> disconnect/cleanup/persist in EINER Goroutine mit gemeinsamem Zeitlimit `emergencyStepsTimeout` (750 ms, vorher `emergencyPersistTimeout`). Hängende Verbindung hält das Update nicht mehr auf
- `registerEmergencyRestore`/`runEmergencyRestore` (exit_signals.go): ssh_terminal.go meldet nach `term.MakeRaw` die Wiederherstellung an (Raw- und VT-Modus), Abmelden im Defer. Shell bleibt bei Kreuz/kill nicht mehr im Raw-Modus
- `watchCloseSignals(sigs, onSignal, quit, ...)`: `onSignal` setzt `closeRequested` synchron VOR `go quit()` (Linux: kein gelegentlicher Exit-Code 1 mehr). Falle: `TestMainSetsCloseRequestedInOnSignal` sucht das erste `p.Run()` in main.go - nie in Kommentaren davor schreiben
- Update-Helfer: `touchSetupDir` (Änderungszeit des Setup-Ordners beim Helfer-Start), Ordnervergleich exakt (kein `EqualFold`), Log „Update-Helfer für v0.N gestartet“ statt „installiert“
- Datei-Manager-Wahl: Speicherfehler (`fmSavePickChoice` gibt error zurück) wird angezeigt, Verbindung wird trotzdem aufgebaut. Import (`applyImport`) speichert über `updateConfig`
- 931 Tests in 54 Dateien

## Build 89 (2026-11-07) - Notfall-Reihenfolge, Editor-Einfügen, LC_ALL=C
- Notfall-Schließen (`exit_signals*.go`): Reihenfolge restore → apply → cleanup → persist → disconnect (disconnect zuletzt). Danach wartet `runEmergency(deadline, allDone)` im Restbudget auf `allDone`; kommt es nicht: Logeintrag „ssh-easy beendet (Notfall-Ablauf)“, zweites Restore aus der Momentaufnahme, unter Unix zusätzlich `emergencyResetSequence` (Bracketed Paste aus, Alt-Screen verlassen, Maus-Modi aus, Cursor zeigen) über `emergencyTerminalReset`, Limit `emergencyResetWriteTimeout` 250 ms, dann `exit(0)`. Budget 2,5 s (Windows 2,25 s, kein Terminalfolgen-Write). `watchCloseSignals` ruft `onSignal` vor dem ersten Logeintrag. Behebt die beiden NIEDRIG-Bugs aus Build 88
- `src/ssh.go`: jedes grep in den authorized_keys-Skripten mit `LC_ALL=C` und `-a` (Latin-1, NUL-Bytes; GNU und BusyBox geprüft)
- Datei-Manager-Wahl: Speicherfehler zusätzlich sofort in `fm.message` (Nutzerentscheidung), gemerkt in `fm.pickErr`, übersteht Verbindungsaufbau und Passwortabfrage; ein anderer Fehler hat Vorrang
- F4-Editor Einfügen (Nutzerwunsch): Strg+V, Shift+Einfg, Strg+Einfg (`src/tui_filemanager_editpaste.go`). Unix: ESC[2;2~ / ESC[2;5~ in `tui.go` an den Editor; Windows: NUL-Rune + `GetAsyncKeyState` (`ctrlInsertPressed`). `cleanEditPaste`: CRLF/CR → LF, Steuerzeichen außer Tab/LF raus (auch bei Bracketed Paste). Grenze `fmViewMaxBytes` (16 MiB in Bytes, CRLF zählt doppelt), frühe Ablehnung über 4× die Grenze, Meldung `txtFMEditPasteTooLarge`. Nur Textmodus; in den Fenstern markiert Strg+Einfg weiter
- Editor-Anzeige: U+2028/U+2029 als „?“ (Inhalt unverändert)
- Windows, Strg+Einfg bei langem Halten von Strg: Nutzer hat unter Windows 11 geprüft (2026-11-07), fügt nur einmal ein; vermuteter Bug geschlossen (nicht reproduzierbar)
- Offen: OPTIMIZE: Suchzeile F7 im Editor ohne Einfügen
- Tests: Testschärfe `TestSSHTerminalRegistersEmergencyRestore`, Kopf von `tests/exit_signals_test.go` aktualisiert
- 977 Tests in 56 Dateien

## Build 90 (2026-11-16; Arbeiten 12.-15.11.) - Schnelles Erfassen, Umbenennen beim Verschieben, Neu verbinden, Signatur
- Nutzerentscheidung: Datei `LICENSE` (MIT, Copyright (c) 2026 Kurt Ingwer); README.md/README.de.md verweisen im Abschnitt License/Lizenz darauf. Vorher stand nur "MIT" im README
- Umbenennung ohne Verhaltensänderung: `fmDeployMu` -> `deployMu`, `fmFreshConnection` -> `freshConnection` (beide werden auch vom Hauptablauf genutzt); `src/ssh_manager.go` gofmt-sauber. OPTIMIZE.md: beide Punkte erledigt
- Schlüsselskripte (`deployKeyScript`/`removeKeyScript`) unter fish/tcsh/csh geprüft: kein Fehler, keine Codeänderung. Neuer Regressionstest `tests/key_scripts_login_shell_test.go` (`TestKeyScriptsRunUnderLoginShells`, `…LoginShellCounterProbe`, `…FreeOfFishBackslashPairs`; fehlende Shell = Skip). Grenze: rc-Dateien des Servernutzers (`~/.cshrc`, `config.fish`) laufen mit
- Ersatz-Signaturschlüssel (Rotation): `releaseBackupSigningPublicKeysHex` in `src/updater.go`, `releasesig.VerifyAny` + `releasesig.ParsePublicKeysHex`, `Updater.signingKeys` (vorher `signingKey`). Gültig ist die Signatur jedes eingebetteten Schlüssels. Privater Ersatzschlüssel: `~/.config/ssh-easy/release-signing-backup.key` (Nutzer sichert ihn offline und löscht ihn danach aus dem LXC). NIE neu erzeugen, nie ausgeben. Rotation: Release mit dem Ersatz signieren (`SSH_EASY_SIGNING_KEY`), im selben Release neuen Ersatz einbetten
- `build.sh`: optionale Authenticode-Signatur (`osslsigncode`, SHA-256, RFC 3161, `verify`) über `SSH_EASY_CODESIGN_PKCS12`/`_PASSFILE`/`_PASSWORD`/`_TSA`/`_CAFILE`. Ohne Zertifikat übersprungen, Fehlkonfiguration bricht ab. Zertifikat fehlt noch (Optionen: `research/authenticode-optionen.md`)
- Editor F4: Einfügen (Strg+V, Shift+Einfg, Strg+Einfg) auch in die Eingabezeilen (F7 Suchen, F4 Ersetzen; `pasteIntoPrompt`): nur erste Zeile, Steuerzeichen weg, Tab -> Leerzeichen, `CharLimit` bleibt, unberührte Vorbelegung wird ersetzt; nicht in Ja/Nein-Dialogen; in der Hex-Ansicht nimmt die Eingabezeile es an (Text nicht). OPTIMIZE-Punkt erledigt
- Erfassen vor F5/F6 (Nutzerbericht: 30.000 leere Verzeichnisse, "Zählen dauerte unendlich"): `filemanager_scan.go` (zwei Schritte: paralleles Vorlesen mit `copyParallel` = 32 Arbeitern in einen `scanEntry`-Baum, dann `assemble` in EINER Goroutine in der alten Reihenfolge mit Grenzen, Namen, Fehlern). `filemanager_fastscan.go`: ein `find -P … -printf` über einen Exec-Kanal derselben SSH-Verbindung (`ListTree`), Startpfade NUL-getrennt über stdin an `xargs -0` (kein Quoting, fish/csh-fest), Befehlstext fest ohne Nutzerdaten; Ausgabe untrusted (Feld-, Gesamt-, Eintrags-, Tiefen-, Zeitgrenzen, `fastScanMaxBytes` 256 MiB, `fastScanTimeout` 10 min, `fastScanIdleTimeout` 30 s); jeder Name durch `safeCopyName`/`fsAcceptsName`; Startpfade per SFTP-RealPath kanonisch und in `validTreeStarts` geprüft (kein `-delete`); Rückfall auf SFTP bei kein Exec, BusyBox ohne -printf, Exit-Code, stderr, Limits, Abweichung. `filemanager_fastscan_sample.go`: Stichprobe (16 Lstat, davon 4 tiefste; 8 ReadDir bis 256 Kinder), jede Abweichung -> SFTP
- E2E-Messwerte (ca. 30 ms Latenz): 30.000 Verzeichnisse mit find 0,34 s, mit SFTP 119 s; vorher streng seriell weit länger (der Auftraggeber nannte etwa das 60-Fache des SFTP-Rückfalls von 119 s; Bezug genannt, aber durch keine Messung belegt). Anzeige `txtFMCopyScanned` ("Erfasse … %d Dateien, %d Verzeichnisse", ersetzt `txtFMCopyScanning`) und `txtFMMoveCleanup` ("Entferne leere Quellverzeichnisse … %d/%d"); Zeilen werden umbrochen
- Nachtrag (Punkt 8 des Auftrags): Leerlauf-Wächter (`idleReader`) läuft schon VOR `ListTree` (hängt schon das Öffnen des Exec-Kanals); nach hängendem Kanal, Leerlauf- oder Zeitlimit schaltet `disableFastScan` den Schnellweg für die Verbindung bis Sitzungsende ab (Interface `fastScanSwitch`, `sftpFS.noFastScan`/`disableFastScanForSession`/`fastScanDisabled`), sonst kostete jedes F5/F6 wieder bis 30 s + 5 s. Neu verbinden übernimmt die Abschaltung (`inheritFastScanOff`); Esc wirkt sofort (`runTreeList` in eigener Goroutine); hängt der Kanal nach `fastScanAbortGrace` (5 s) noch, trennt `AbortTreeList` die Verbindung (`errTreeListHung` -> `errConnectionLost`); find-Daten zählen als Lebenszeichen für `watchConnection`
- F6 auf demselben Konto (Nutzerentscheidung, auch bei zwei Einträgen): `copyRequest.sameAccount` (`fmSameAccount`: Host ohne Groß-/Kleinschreibung, Port, Benutzer), `renameMoved` in `filemanager_move.go`, Schnittstelle `noReplaceRenamer`/`RenameNoReplace` (sftpFS: SSH_FXP_RENAME, bewusst NICHT posix-rename@openssh.com, das ersetzt; localFS: `renameat2` RENAME_NOREPLACE in `filemanager_rename_linux.go`, `MoveFileEx` ohne Ersetzen unter Windows, `filemanager_rename_other.go` meldet nicht unterstützt). Prüfdatei `.ssh-easy-probe-…` einmal pro Lauf beweist dasselbe Dateisystem; jeder Fehler -> still Kopierweg; Ziel vorhanden -> Kopierweg (nie ersetzen). `copyResult.renamed`, `copiedNames` behält umbenannte Namen auch nach Abbruch; Texte `txtFMMoveDoneOne`/`txtFMMoveDoneEntries`. Anderer Benutzer: weiter kopieren (Besitzer/Rechte). OPTIMIZE-Punkt erledigt
- Schneller und sicherer: `remoteFS.RemoveDir` (SFTP RMDIR bzw. rmdir; kein unlink-Versuch wie `Remove`), `removeMovedDirs` löscht leere Quellverzeichnisse ebenenweise parallel, tiefste zuerst, nur per `RemoveDir`; `readPanelDir` prüft Symlink-Ziele parallel (`fmStatParallel` 32); F8 liest vorab parallel (`prefetchDelete`, `deleteParallel` 32), Prüfen und `Remove` in EINER Goroutine, Kettenprüfung `unchanged(top, p, true)` beim Betreten jedes Verzeichnisses (Audit F1); nur sichere Namen zählen zur Eintragsgrenze `copyMaxEntries` (SFTP, find und Löschen); Geschwister nach Namen sortiert
- Neu verbinden nach Verbindungsabriss (`tui_filemanager_reconnect.go`): `fmReadPanelCmd` liest ein Fenster und verbindet bei Bedarf neu (genau ein Versuch pro Aktion, Pfad bleibt); `sftpFS.lostAfter` bewertet Fehler (SFTP-Status = Verbindung lebt; EOF/Netzfehler bis `fmLostGrace` 1 s auf die Überwachung warten; `lostCh`/`markLost`), erkennt auch eine gestorbene reine SFTP-Sitzung; Anmeldung über `m.fmConnect` = `ConnectStandalone` (known_hosts Pflicht, Auto-Auth), sonst Dialog `fmDialogReconnect` (Passwort nur für diesen Versuch); Host-Key geändert/Netzfehler nur Meldung; Texte `txtFMReconnected/Failed/Title/Prompt/Help`. Laufende oder abgebrochene Kopien werden nie fortgesetzt. OPTIMIZE-Punkt erledigt
- Bugs (BUGS.md): Abbruch beim Erfassen galt als Erfolg; `overlayAt` ersetzt ein an der rechten Kastenkante halb verdecktes breites Zeichen (CJK) durch ein Leerzeichen (Dialogzeilen waren 1 Spalte zu breit, seit Build 89 oder früher); `osslsigncode` schreibt nicht in eine vorhandene Datei (Signatur wäre nie gelungen)
- Sicherheitsaudit Build 90 (Details SECURITY_FIXED.md, nicht von worker-docs gepflegt): F8-Kettenprüfung, `RemoveDir`, Stichprobe, Esc/Zeitgrenzen des Schnellwegs unabhängig vom Server, `validTreeStarts`, `releasesig.ValidPublicKey` (schwache Schlüssel abgelehnt), Signierpasswort nicht mehr in der Umgebung der Kindprozesse. `build.sh`: frühe Prüfung `codesign_check_config` ganz am Anfang von main (vor Tests und Builds), Uninstall.exe wird über NSIS `!uninstfinalize` (NSIS >= 3.08 Pflicht, `-DSIGN_UNINSTALLER=1`, `SSH_EASY_SIGN_SCRIPT`) mitsigniert, `SSH_EASY_CODESIGN_PASSFILE` bevorzugt, `SSH_EASY_BUILD_SOURCE_ONLY=1` lädt das Skript für Tests ohne Bau
- Vorgemerkt (OPTIMIZE.md; in Build 91 auf 92/93 verschoben): Build 91 Massenaufrufe per Exec bündeln (rm/rmdir, mkdir, chmod/touch, find -maxdepth 1, Zählen vor F8; kein tar-Strom); Build 92 Direktübertragung Server -> Server (rsync mit eingeschränktem, weitergereichtem Agenten, Risikohinweis, Rückfall); Einträge je Verzeichnis nach dem Kopieren abgleichen (gegen die Stichproben-Grenze)
- Bewusst offen: Zertifikat für Authenticode fehlt (`research/authenticode-optionen.md`); voll paralleles Löschen nicht gewollt (Nutzerentscheidung)
- 1240 Tests in 72 Dateien (gezählt am 2026-11-16, nach den Tests von specialist-filemanager: `filemanager_fastscan_switch_test.go`, `filemanager_sftpfs_test.go` mit In-Prozess-SSH/SFTP-Server)

## Build 91 (2026-11-16) - Windows-Kreuz installiert Update, Wiederholungssuche, Log
- Nutzerbericht 2026-11-16: Schließen mit dem Kreuz unter Windows installierte kein Update, `q` schon. Ursache (belegt): `AllocConsole` (`icon_windows.go` `init()`, nötig für das Taskleisten-Icon) setzt laut Microsoft die Ctrl-Handler-Tabelle zurück. Gos Handler war vorher registriert (`runtime.goenvs`), niemand meldete neu an. Windows beendete den Prozess beim Kreuz daher sofort (seit Build 35): kein Trennen, kein Aufräumen der F9-Kopien, kein Speichern von Schrift/Fenstergröße, kein Update, kein Logeintrag
- Die Annahme aus Build 87 (BUGS.md Punkt 3, "Das Signal erreichte main.go") war unter Windows nie geprüft und ist falsch; in BUGS.md vermerkt. Lehre: Windows-Verhalten nie aus der Go-Dokumentation ableiten, solange `AllocConsole`/`FreeConsole` im Spiel ist
- Fix: `src/exit_signals_console.go` (plattformneutral, unter Linux testbar: `consoleCtrlEventSignal`, `closeEventRelay`, `consoleCloseRelay`, `handleConsoleCtrlEvent`, `consoleCtrlHoldTimeout` 10 s, `logConsoleCtrlRegistration`), Anmeldung `registerConsoleCtrlHandler` in `icon_windows.go` nach `AllocConsole` (`consoleCtrlRegistrationState`). CLOSE/LOGOFF/SHUTDOWN = SIGTERM über das Relay an `watchCloseSignals` (LOGOFF/SHUTDOWN kommen vermutlich nie an: user32.dll geladen); Strg+C/Strg+Pause unverändert. Log "Konsolen-Handler registriert" (bei Fehler Warnung)
- Bestätigt vom Nutzer 2026-11-16 18:17 (Windows 11, v0.91, Kreuz im Hauptmenü): Log „Konsolen-Handler registriert“, „Signal terminated: Fenster wird geschlossen, normales Ende angefordert“, „Kein Update vorgemerkt“, „ssh-easy v0.91 beendet (PID 1860)“; das Update auf v0.91 kam per `q` mit „Update-Helfer: Setup gestartet“ an. Noch offen: Kreuz im Datei-Manager und in der SSH-Sitzung, conhost vs. Windows Terminal, Alt+F4, Kreuz mit bereitliegendem Update (nächstes Release).
- Update-Suche wiederholt sich alle 6 h, solange kein Update bereitliegt (`updateRecheckInterval`, `scheduleRecheckCmd`, `handleRecheckTick`; `updateResultMsg{tick, gen}`, `Updater.recheckGen` gegen doppelte Wecker, `cancelRechecks` beim Umschalten von Auto-Update). Keine Suche beim Schließen; ein schon vorgemerktes Update wird nicht durch ein neueres ersetzt
- Logs: Startzeile "ssh-easy v0.N gestartet (os/arch, PID n)", Endzeile mit PID (`formatStartLogLine`/`formatExitLogLine` in main.go), Ergebnis jeder Update-Suche, `ApplyOnExit` meldet "Kein Update vorgemerkt" bzw. "Auto-Update aus, nichts installiert" einmal je Beenden
- README (beide Sprachen): Abschnitt Auto-Update (6 h, Kreuz-Fehler bis Build 90) und Log-Datei (PowerShell 5: `Get-Content ... -Tail 40 -Encoding UTF8`, sonst "Ã¼" statt "ü")
- Build 91 ist ein Bugfix-Build: OPTIMIZE.md/FEATURES.md verschoben - Massenaufrufe per Exec und `find` nach Neuverbinden erneut versuchen auf Build 92, Direktübertragung Server -> Server auf Build 93
- 1296 Tests in 75 Dateien (gezählt 2026-11-16; neu: `exit_signals_console_test.go` 13, `updater_recheck_test.go` 35, `startup_log_line_test.go` 6)

## Build 92 (2026-11-30) - find nach Neuverbinden, Exec-Bündel (rm, mkdir), Kopierfenster, Anzeigebreite
- `find` nach dem Neuverbinden (Nutzerwunsch 2026-11-16): `fastScanBudget` (`src/filemanager_fastscan_budget.go`) zählt Fehlversuche je Datei-Manager-Fenster; `inheritFastScanOff` reicht dasselbe Budget an die neue Verbindung. Ab `fastScanMaxFailures` (2) Fehlversuchen oder `fastScanMaxLiveDrops` (3) Netzabrissen bleibt der Schnellweg bis zum Schließen aus. Lebendprüfung `keepalive@openssh.com` (`fastScanLiveTimeout` 3 s) in eigenen Goroutinen: antwortet die Verbindung, liegt es an find (zählt); sonst Netzabriss (zählt nicht als Fehlversuch). Ohne Prüfmöglichkeit oder bei unklarem Fehler zählt es (konservativ). Esc zählt nie. **Lead-Entscheidung Netzabriss-Grenze 3:** Ein Server, der find hängen lässt und nie auf globale Anfragen antwortet, gälte sonst jedes Mal als Netzabriss und bekäme nach jedem Neuverbinden einen neuen Versuch (je 30 + 5 s und eine Trennung). Bekannte Lücke: Esc bei hängendem Befehl und Neuverbinden vor Ablauf der Schonfrist kostet höchstens einen zusätzlichen Versuch
- Exec-Bündel (Nutzerentscheidung 2026-11-16), gemeinsame Regeln in `src/filemanager_exec.go`: nur Server (`sftpFS`), nur Linux, feste Befehlstexte (`bulkCommand` ist eine Aufzählung), Pfade NUL-getrennt über stdin an `xargs -0`, immer `--`, jeder Pfad vorher geprüft (`validBulkPath`, `bulkChildPath`); stderr/Exit-Code nie geglaubt (Lstat prüft nach), nur bereinigt ins Log. Einmalige Prüfung je Verbindung (`bulkProbeCommand`, höchstens 5 s `bulkProbeTimeout`; übersprungen, wenn der find-Schnellweg schon aus ist). Bei jedem Fehler stiller Rückfall auf den SFTP-Weg, nur eine Logzeile
  - **rm nur aus GNU coreutils, mkdir aus GNU oder uutils (Lead-Entscheidung):** Ubuntu 26.04 liefert rm aus GNU, mkdir aus uutils; uutils-rm ist für das Löschen NICHT freigegeben
  - **KILL-Prüfung (`probeBulkKill`, Lead-Entscheidung):** rm wird erst freigegeben, wenn ein harmloser Befehl (`sleep 30`) auf genau diesem Weg nachweislich mit Signal KILL endet. Grund: Esc kehrt sofort zurück, KILL geht im Hintergrund an rm; bei `ForceCommand`/`command=` lehnt sshd Signale ab, OpenSSH < 7.9 kennt sie nicht - rm löschte nach Esc weiter. mkdir braucht das nicht. Restrisiko: Ein Wrapper, der Signale schluckt, den Prüfbefehl aber selbst mit KILL beendet, besteht die Prüfung
  - **Vorab-Lauf (`verifyBulkTree`, Lead-Entscheidung):** vor dem ersten echten rm je Verbindung derselbe feste Befehl mit NUR einer Prüfdatei (`.ssh-easy-probe-<hex>.tmp`, per SFTP angelegt, 0600, exklusiv); sie muss danach per SFTP-Lstat eindeutig „nicht vorhanden“ sein, sonst sehen Exec und SFTP verschiedene Bäume (Bind-Mount, Container, Wrapper) und rm ist gesperrt, bevor irgendetwas Echtes gelöscht wird. Die Prüfdatei ist auch im echten Aufruf der letzte Pfad
- F8 (`filemanager_delete_bulk.go`): oberste Einträge werden wie bisher geprüft (Name, Fensterverzeichnis, Lstat, kein Symlink, RealPath, Kette; ohne RealPath kein rm); die Kettenprüfung je Unterverzeichnis übernimmt GNU rm (openat/fts, O_NOFOLLOW, `--one-file-system`, `--preserve-root` Standard). Danach Lstat je Eintrag; was noch existiert, läuft über den bisherigen Weg mit den bisherigen Fehlermeldungen. Keine Grenze `copyMaxEntries`, kein Gesamtzeitlimit. Texte `txtFMDeleteServerBusy` („Löscht auf dem Server …“), `txtFMDeleteDoneServer` („Auf dem Server gelöscht“, keine Zahl). Gemessen gegen echten OpenSSH 10.2: 50.000 Dateien in 105 ms; Esc bei 240.000 Einträgen beendet rm; ForceCommand/command= sperren rm; fremder Baum per Bind-Mount sperrt rm vor jedem echten Löschen
- F5/F6 Server-Ziel (`filemanager_dirbatch.go`): `xargs -0 mkdir -m 0700 --` für alle Verzeichnisse unter einem NEU angelegten X (ab `bulkMkdirMin` 8, X muss per Lstat 0700 und echtes Verzeichnis sein, UID gemerkt). Eltern vor Kindern, Lstat-Gegenprobe nach Exit 0, sonst Rückfall je Verzeichnis. Fremde vorhandene Verzeichnisse übernimmt der Rückfall nur bei 0700 UND gleicher UID (`privateRealDir`, `fileOwnerUID`); sonst Fehler wie bis Build 91
- **chmod bewusst NICHT gebündelt:** kein Zeitgewinn (läuft in `setAttributes` schon parallel) und Sicherheitsrückschritt (GNU chmod folgt Symlinks auf der Befehlszeile; heute wirkt es auf die exklusive Temp-Datei)
- Kopierfenster (Nutzerfehler 2026-11-30): Ursache war, dass der Name beim Verteilen an die 32 Arbeiter gesetzt wurde. `filemanager_progress.go`: `beginActive`/`endActive`, angezeigt wird die zuletzt begonnene, noch laufende Datei, höchstens alle `copyProgressInterval` (100 ms, Zeitgeber holt Zurückgehaltenes nach), am Ende kein Name
- Anzeigebreite (Nutzerfehler 2026-11-30): lipgloss misst nach Graphem-Clustern, VTE/conhost nach `wcwidth`, tmux/Windows Terminal wieder anders; Folge: Zeilen brechen um, Bildschirm rollt 2 Zeilen oder Rest verschiebt sich um 1. `sanitizeFileName` ruft jetzt `displaySafeText` (`filemanager_display.go`): Zeichen ohne eindeutige Breite (Hautfarbe, ZWJ, Variationsselektoren, Flaggen, indische Vokalzeichen) werden in Anzeige und Log zu „?“, echte Namen bleiben unverändert; Umlaute, Akzente, CJK, Rahmenzeichen („Ambiguous“) bleiben. Vorher 455 fehlerhafte Zeilen in den Testansichten, jetzt 0. Offen (BUGS.md): F4-Editor `editRuneDisplay` hat dasselbe Problem (Test `filemanager_editbuf_test.go` erwartet U+200D unverändert); kombinierende Akzente im alten conhost nur vom Nutzer unter Windows zu prüfen
- Nutzerwünsche 2026-11-30 (FEATURES.md, offen): Build 93: freier Platz je Pfad (statvfs@openssh.com bzw. Betriebssystem), Dateifilter für Auflistung und Auswahl (wie mc „+“/„-“), periodisches Neu-Einlesen ohne Cursorsprung (gleiche Höhe auf derselben Datei, fehlt sie: die nächste, hinter dem Ende: die letzte). Build 94 (verschoben von 93): Direktübertragung Server -> Server
- Offen in OPTIMIZE.md: Einlesen per `find -maxdepth 1`, Zählen vor F8 per find
- Testmuster (rules/tests.md): Hintergrund-Goroutinen vor dem Zurücksetzen von Paketvariablen abwarten (`budgetSetup`/`newBulkServer`); kein `t.Fatal` aus fremden Goroutinen; Testläufe parallel arbeitender Agents in Scratchpad-Kopien (für build.sh-Tests die Wurzeldateien mitkopieren)
- 1413 Tests in 88 Dateien (gezählt 2026-11-30; neu: 13 Dateien `filemanager_{fastscan_budget,sftpfs_budget,exec,exec_sftpfs,bulk_delete,bulk_delete_ui,bulk_kill,bulk_probe,dirbatch,dirbatch_tree,progress,display,display_ops}_test.go`)

### Nachtrag Build 92 (2026-12-01)
- **Sicherheitsfix Vorfahren-Tausch (rm/mkdir):** Der feste Befehl liest die Basis per stdin, `cd -P`, `pwd -P` muss gleich der Basis sein (Exit 92), Prüfdatei `[ -f ./p ]` (Exit 93), dann `exec xargs -0 rm -rf --one-file-system --` mit relativen `./name`-Pfaden; mkdir analog. Exit 90-93 → `bulkGuardError`, 92/93 sperren das Bündel (`bulkGuardDisables`). Eingabe `bulkJobInput` (`validBulkBase`, `validBulkRel`, `isBulkProbeName`). Nach rm Lstat je Eintrag + `panelDirStillValid`, sonst `errDeleteRace` (`bulkOutcome`). Nachgestellt wurde das Löschen von `/etc/ssl`. Geprüft mit dash, bash, zsh, fish, tcsh/csh, BusyBox. Details: `.claude/rules/filemanager-exec.md`
- **Anzeige ergänzt:** Schnellweg `displayFastRanges` (nach Updates von lipgloss/go-runewidth neu prüfen!), Prüfung je Graphem-Cluster, `cachedTerminalWidth`/`displayRuneTable`, Devanagari-Virama + ZWNJ → „?“ („हिन्दी“ → „ह?न्‌द?“), übrige Hangul-L-Jamo → „?“, `guardDisplayEdges` an Anfang und Ende
- **F3-Betrachter:** Aufbereitung im Lade-Cmd (`fmViewLoadedMsg` mit lines/raw/maxWidth), Abbruch über stop; Suche auf Roh- und Anzeigezeilen (`matchViewLine`, `lowerToOriginalOffset`); 16 MiB Deutsch 689 → 23 ms, Hindi 3,1 s → 765 ms; Tabstopp/Umbruch mit `cachedTerminalWidth` (Thai-Tonzeichen verschoben vorher den Tabstopp)
- **Zu prüfen vom Nutzer unter Windows 11:** Hindi-/Thai-Namen im Datei-Manager und kombinierende Akzente in conhost (BUGS.md)
- **Falle:** `filemanager_bulk_shell_test.go` braucht `/bin/sh` und GNU rm; weitere Shells werden übersprungen, wenn nicht installiert
- 1467 Tests in 93 Dateien (gezählt 2026-12-01; neu seit 30.11.: `filemanager_{bulk_shell,bulk_guard,display_fast,view_load,view_tab}_test.go`)
- Offen: F4-Editor `editRuneDisplay` (BUGS.md)

## Build 93 (2026-12-02) - Freier Platz, Listenfilter, Auswahl per Muster, automatisches Neueinlesen (noch nicht veröffentlicht; v0.92 ist aktuell)
- Nutzerwünsche 2026-11-30 (Punkte 3-5), Nutzerentscheidungen 2026-12-01. Fachwissen: `.claude/rules/filemanager-list.md`; Quellkommentare in `filemanager_filter.go`, `filemanager_space*.go`, `tui_filemanager_auto.go`, `tui_filemanager_filter.go` sind maßgeblich
- **Freier Platz** rechts in der untersten Rahmenzeile („87G/196G (44%)“, frei/gesamt, Bavail, Basis 1024 abgerundet, `formatSpaceSize`). Server nur per SFTP-Erweiterung `statvfs@openssh.com` (ohne sie keine Anzeige, kein Exec); Anfragefehler → für die Verbindung aus, unplausible Werte → einmal ausgeblendet. `computeFreeSpace` rechnet selbst (`bits.Mul64`), `pkg/sftp` TotalSpace/FreeSpace nicht benutzt (Überlauf, Bfree). Lokal Linux `unix.Statfs`, Windows `GetDiskFreeSpaceEx` mit `SetThreadErrorMode`, sonst keine Anzeige. Höchstens eine Abfrage je Fenster, nach dem Neuverbinden neu (Verbindungsnummer `conn`)
- **Listenfilter**: F9 → Links/Rechts → „Filter …“; Shell-Muster `*` `?` `[..]` (`path.Match` auf dem Rohnamen), ohne Groß-/Kleinschreibung, mehrere mit `;`, ohne Joker Teilstring; Verzeichnisse und `..` immer sichtbar; `filePanel.all` (alle) und `entries` (sichtbar); Anzeige links unten „Filter: *.jpg (5/9)“ hat Vorrang vor dem Platz; je Fenster bis zum Schließen, nicht gespeichert; Ausgeblendetes verliert die Markierung, F3-F8 und `*` nur auf Sichtbares; ungültiges Muster lässt den Dialog offen
- **Auswahl per Muster**: `+` auswählen, `-` abwählen (auch im Menü Datei). Nutzerentscheidung 2026-12-01: nur Dateien; Verzeichnisse nur mit Muster, das auf `/` endet; `..` und Ausgeblendetes nie
- **Automatisches Neueinlesen**: Schalter „Automatisch neu einlesen“ im Menü Optionen, Standard an (Nutzerentscheidung 2026-12-01), `AppConfig.FileManagerAutoRefreshOff`, nicht im Export. Intervall 10 × Lesedauer in [5 s, 60 s], Lesedauer > 15 s → aus bis zum Einlesen von Hand; Pause bei Dialog/Menü/Betrachter/Editor/Kopieren/Löschen; kein Neuverbinden, kein Passwortdialog, Abriss einmal gemeldet; `panel.loading` nicht gesetzt, `readSeq` verwirft Veraltetes; Zeitgeber-Kette mit Generationsnummer; Nachrichten über `fmAsyncMsg` (ein Fall in `tui.go`). Lokaler PC ebenso
- **Cursorregel** (Strg+R, automatisch, Neuladen nach F4-F8 und Passwort-Neuverbinden im selben Verzeichnis): gleiche Datei in gleicher Bildschirmzeile; fehlt sie → nächster Eintrag der Sortierung, sonst letzter; Versatz begrenzt; Markierungen über Name + Art (`entryKey`)
- **Im Review gefunden und behoben**: `applyListing` suchte den Fokus-Namen in der ungefilterten Liste (Cursor unter Filter auf falschem Eintrag, F8-Risiko; Audit-Fund); `formatSpaceSize` rundete bei `MaxUint64` auf „16E“ auf (jetzt nur Ganzzahlen). Audit und Code-Review danach ohne ausnutzbaren Fund
- 15 neue Texte in allen 41 Sprachen; neue Quelldateien `filemanager_filter.go`, `filemanager_space.go` (+ `_linux`, `_windows`, `_other`), `tui_filemanager_auto.go`, `tui_filemanager_filter.go`
- **Zu prüfen vom Nutzer unter Windows 11**: Platzanzeige für lokales Laufwerk, leeres Wechsellaufwerk (kein Fehlerdialog), Netzlaufwerk (BUGS.md, Offen)
- **Falle in Tests**: `runCmd` verwirft `fmAutoArmMsg`/`fmAutoTickMsg`/`fmSpaceMsg`; `space.busy` bleibt nach dem Öffnen `true`; `tea.Tick` nie ausführen; Statfs-Test nur unter Linux (rules/tests.md)
- Offen: Build 94 Direktübertragung Server -> Server (FEATURES.md, OPTIMIZE.md)
- 1599 Tests in 100 Dateien (gezählt 2026-12-02, Endstand Build 93; neu: `filemanager_{screenrow,filter,filter_ui,space,space_linux,space_reconnect,auto_refresh}_test.go`)

## Letzte Aenderung
- 2026-03-07: Build 3 - SSHManager, Reconnect, Agent, Keepalive, Logging, TUI-Split
