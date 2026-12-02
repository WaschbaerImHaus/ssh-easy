# Optimierungsvorschlaege - ssh-easy

## Umgesetzt (Build 3)

- **TUI aufgeteilt**: In tui_list.go, tui_form.go, tui_status.go, tui_keygen.go
- **SSHManager-Struct**: Zentrale Verbindungsverwaltung mit Mutex-Schutz
- **Connection-Pooling**: Verbindungen werden im Manager gehalten und wiederverwendet
- **Lazy-Loading**: ConfigCache laedt nur bei Dateiaenderungen neu
- **SSH-Agent**: Unterstuetzung ueber SSH_AUTH_SOCK
- **Keepalive**: SSH-Keepalive alle 30 Sekunden
- **Logging**: Datei-basiertes Logging mit Levels (Info, Warn, Error)

## Offen

- ~~**Test `TestSSHTerminalRegistersEmergencyRestore` zu locker**~~ (Build 88) – erledigt in Build 89: prüft den Text des Funktionsliterals bis `})` und verlangt im `defer` `term.Restore` vor `unregister()`.
- ~~**`watchCloseSignals`: erst `onSignal`, dann loggen**~~ (Build 88) – erledigt in Build 89: `onSignal` läuft als Allererstes, das Protokollieren danach.
- ~~**Kopf von `tests/exit_signals_test.go` veraltet**~~ (Build 88) – erledigt in Build 89: Kopf auf die neuen Signaturen und die neue Reihenfolge aktualisiert.
- ~~**UX: Speicherfehler der Datei-Manager-Wahl erst nach dem Schließen sichtbar**~~ (Build 88) – Nutzerentscheidung, erledigt in Build 89: Der Fehler erscheint zusätzlich sofort in der Meldungszeile des Datei-Managers (`fm.message`, gemerkt in `fm.pickErr`); er übersteht Verbindungsaufbau und Passwortabfrage, ein anderer Fehler hat Vorrang.
- ~~**Schlüsselvergabe: Server-Skripte unter fish/csh nicht geprüft**~~ (Build 86) – erledigt in Build 90: geprüft, kein Fehler, keine Codeänderung. Neuer Regressionstest `tests/key_scripts_login_shell_test.go` (`TestKeyScriptsRunUnderLoginShells`, `…LoginShellCounterProbe`, `…FreeOfFishBackslashPairs`) führt beide Skripte unter sh, dash, bash, zsh, ksh, mksh, fish, tcsh und csh aus; fehlende Shell = Skip. Grenze: die rc-Dateien des Servernutzers (`~/.cshrc`, `config.fish`) laufen bei jedem Befehl mit und können das Ergebnis stören.
- ~~**Schlüssel entfernen bricht bei ungültigem UTF-8 oder NUL-Byte in `authorized_keys` ab**~~ (Build 86) – erledigt in Build 89: jedes grep in den Skripten (`src/ssh.go`) läuft mit `LC_ALL=C` und `-a`; GNU grep und BusyBox-grep geprüft.
- ~~**Neutraler Name für `fmDeployMu`/`fmFreshConnection`**~~ (Build 86) – erledigt in Build 90: jetzt `deployMu` und `freshConnection`.
- ~~**`src/ssh_manager.go`: 3 alte gofmt-Abweichungen**~~ (Build 86) – erledigt in Build 90.
- ~~**Datei-Manager: Symlink-Ziele einzeln geprüft**~~ (Build 53) – erledigt in Build 90: `readPanelDir` prüft die Ziele mit bis zu `fmStatParallel` (32) gleichzeitigen Anfragen.
- **Datei-Manager: Meldungen nur in der Infozeile des aktiven Fensters** (Build 53): Lange Meldungen werden bei schmalen Fenstern gekürzt. Alternative: Meldungsdialog in Fenstermitte wie im mc (kommt ohnehin mit den Bestätigungsdialogen für Kopieren/Löschen).
- ~~**Datei-Manager: Verschieben auf demselben Server kopiert**~~ (Build 65) – erledigt in Build 90 (Nutzerentscheidung): Auf demselben Konto (Host, Port und Benutzer gleich, auch bei zwei Einträgen) benennt F6 per `RenameNoReplace` um (`renameMoved`, `sameAccount`/`fmSameAccount`, Prüfdatei); anderer Benutzer weiter Kopieren, wegen Besitzer und Rechten.
- **Datei-Manager: Löschen Eintrag für Eintrag** (Build 65) – in Build 90 teilweise gelöst: Alle Lesezugriffe (Lstat, ReadDir, Kettenprüfung) laufen vorab parallel (`prefetchDelete`, `deleteParallel` 32). Geprüft und gelöscht wird bewusst weiter ein Eintrag nach dem anderen, mit erneuter Kettenprüfung beim Betreten jedes Verzeichnisses (Sicherheitsaudit Build 90). Voll paralleles Löschen ist bewusst nicht gewollt (Nutzerentscheidung); schneller geht es nur über gebündelte Serverbefehle – seit Build 92 auf Linux-Servern mit GNU-rm umgesetzt (siehe „Massenaufrufe per Exec“); der Eintrag-für-Eintrag-Weg bleibt der Rückfall.
- **Editor: Rückgängig (Undo) fehlt** (Build 62): mcedit kennt Strg+U; ein einfacher Undo-Stapel (Kopie der geänderten Zeilen je Schritt) wäre der nächste Komfortschritt.
- ~~**Editor: Suchzeile F7 ohne Einfügen**~~ (Build 89) – erledigt in Build 90: Alle Eingabezeilen des Editors (Suchen, Ersetzen) nehmen Strg+V, Shift+Einfg und Strg+Einfg an (`pasteIntoPrompt`, nur erste Zeile, Steuerzeichen entfallen, Tab → Leerzeichen, Längengrenze).
- ~~**Datei-Manager: Kopieren Datei für Datei**~~ (Build 57) – parallel seit Build 78 (8), 32 Dateien und parallele Verzeichnisse seit Build 81.
- **Datei-Manager: Daten laufen über den lokalen Rechner** (Build 57) – Vorschlag für Build 94, siehe Punkt „Direktübertragung Server → Server“.
- **Datei-Manager: Massenaufrufe per Exec bündeln, wo verfügbar** (Nutzerwunsch Build 90) – teilweise erledigt in Build 92 (Nutzerentscheidung 2026-11-16):
  - ~~Löschen~~ erledigt: `xargs -0 rm -rf --one-file-system --` (`filemanager_delete_bulk.go`, `filemanager_exec.go`), nur Linux + GNU-rm + bestandene KILL-Prüfung, Vorab-Lauf mit Prüfdatei je Verbindung; die Kettenprüfung je Unterverzeichnis übernimmt GNU rm.
  - ~~Verzeichnisse anlegen~~ erledigt: `xargs -0 mkdir -m 0700 --` ab 8 Verzeichnissen unter einem neuen Verzeichnis (`filemanager_dirbatch.go`).
  - `chmod`/`touch` gruppiert: **bewusst nicht umgesetzt.** Kein Zeitgewinn (`setAttributes` läuft schon parallel in den 32 Arbeitern, `Chtimes` bliebe je Eintrag) und ein Sicherheitsrückschritt (GNU `chmod` folgt Symlinks auf der Befehlszeile; heute wirkt chmod auf die exklusive Temp-Datei).
  - Offen: Einlesen eines Fensters per `find -maxdepth 1`; Zählen vor F8 per `find`.
  - Bewusst KEIN tar-Strom über Exec: Dabei fielen Temp-Datei + Umbenennen, Namens- und Pfadprüfungen und die Rückfragen beim Überschreiben weg.
- ~~**Datei-Manager: `find` nach dem Neuverbinden erneut versuchen**~~ (Nutzerwunsch 2026-11-16) – erledigt in Build 92 (`filemanager_fastscan_budget.go`): `fastScanBudget` zählt Fehlversuche je Datei-Manager-Fenster; nach dem Neuverbinden bekommt `find` einen neuen Versuch, ab 2 Fehlversuchen oder 3 Netzabrissen (Entscheidung des Leads, gegen einen Server, der Keepalives nie beantwortet) bleibt der Schnellweg bis zum Schließen aus. Lebendprüfung per `keepalive@openssh.com` (3 s) unterscheidet Netzabriss (zählt nicht als Fehlversuch) von hängendem `find`; Esc zählt nie. Bekannte Lücke: Esc bei hängendem Befehl und Neuverbinden vor Ablauf der Schonfrist kostet höchstens einen zusätzlichen Versuch.
- **Datei-Manager: Direktübertragung Server → Server** (Nutzerwunsch Build 90, vorgemerkt für Build 94, verschoben von 93 (Build 93 gehört den Wünschen vom 2026-11-30: freier Platz, Dateifilter, periodisches Neu-Einlesen); ersetzt den alten Punkt „Daten laufen über den lokalen Rechner“): Server 1 verbindet sich selbst mit Server 2 (`rsync` über SSH), die Daten laufen nicht mehr über den PC.
  - Anmeldung über einen eingeschränkten, weitergereichten Agenten: nur mit dem einen Schlüssel für Server 2 und nur für die Dauer der Übertragung; vorher deutlicher Risikohinweis (Nutzer entscheidet, wie bei den F9-Endungen).
  - Die `known_hosts`-Einträge von Server 2 werden mitgegeben (kein ungeprüftes Vertrauen).
  - Rückfall auf den bisherigen Weg über den PC bei: nur Passwort-Anmeldung, Server 2 von Server 1 nicht erreichbar, kein `rsync` auf Server 1, reiner SFTP-Zugang ohne Exec.
- **Datei-Manager: Einträge je Verzeichnis nach dem Kopieren abgleichen** (Build 90, aus SECURITY_RISKS.md „find-Schnellweg glaubt einer Stichprobe“): Der `find`-Schnellweg prüft nur eine Stichprobe per SFTP (16 Einträge per Lstat, 8 Verzeichnisse per ReadDir); bei großen Bäumen bleibt eine Abweichung außerhalb unentdeckt. Nach dem Kopieren die Zahl der Einträge je Verzeichnis in Quelle und Ziel vergleichen (und beim Verschieben vor dem Löschen der Quellverzeichnisse) schlösse die Lücke; Kosten: ein ReadDir je Verzeichnis, also das, was der Schnellweg gerade spart. Alternativ: Zahl nur stichprobenartig oder nur bei Verschieben prüfen (`specialist-filemanager`).
- ~~**Datei-Manager: keine Keepalives**~~ (Build 53) – Keepalive mit Timeout seit Build 81 (`watchConnection`); automatischer Reconnect des Dateifensters nach einem Abriss seit Build 90 (`tui_filemanager_reconnect.go`: beim nächsten Einlesen oder Strg+R, genau ein Versuch, Passwortdialog, `lostAfter` erkennt auch eine gestorbene SFTP-Sitzung).
- ~~**Datei-Manager: Download mit Pause nach jedem Block**~~ (Build 81) – seit Build 82 `readChunksAt` (bis zu 4 `ReadAt` gleichzeitig, langsamer Start für kleine Dateien).
- **Datei-Manager: Zielverzeichnis nur zum Aufräumen gelesen** (Build 82): Auf dem lokalen PC und im Zweig mit Einzelprüfung wird ein vorhandenes Zielverzeichnis jetzt einmal ganz gelesen, nur um liegen gebliebene Temp-Dateien vorzumerken (bei 200.000 Einträgen spürbar). Möglich: nur Verzeichnisse lesen, die ohnehin gelesen werden, oder eine Obergrenze vor dem Lesen.
- **Datei-Manager: Rundreisen pro Datei** (Build 81): Anlegen, chmod 0600, Schreiben, Schließen, Rechte+Zeit, Umbenennen = 5 Rundreisen nacheinander. pkg/sftp kann beim Anlegen (OPEN) und Mkdir keine Rechte mitsenden; mit einem eigenen Paket (ATTRS im OPEN) fiele chmod 0600 weg – dann aber ohne Rückfallprüfung `errCannotProtect`, falls der Server die Rechte ignoriert.

- **Log-Rotation**: Automatische Rotation/Komprimierung der Log-Datei
- **Config-Backup**: Vor Aenderungen Backup der Config-Datei erstellen
- **Terminal-Groesse**: TUI an Fenstergroesse anpassen (responsive Layout)
- **Verbindungs-Timeout konfigurierbar**: Seit Build 48 fest 5 s (erster Verbindungsaufbau) bzw. 10 s (Reconnect) – ggf. in connections.json einstellbar machen
- **Auth-Methoden in einem Handshake**: ConnectAuto baut für jeden Schlüssel eine eigene SSH-Verbindung auf (wegen Auth-Cache-Zuordnung). Ein einziger Handshake mit allen Methoden + PublicKeysCallback, der den erfolgreichen Signer merkt, spart bei vielen Keys deutlich Zeit
- ~~**Auto-Update signieren**~~ – erledigt in Build 51 (Ed25519-signierte Prüfsummenliste, `src/releasesig`).
  - ~~Schlüsselrotation~~ – erledigt in Build 90: Ersatzschlüssel eingebettet (`releaseBackupSigningPublicKeysHex`, `releasesig.VerifyAny`), siehe rules/build-release.md.
  - Authenticode-Signatur der Windows-EXEs gegen die UAC-Meldung „Unbekannter Herausgeber“: in Build 90 in `build.sh` vorbereitet (optional, `osslsigncode`), **Zertifikat fehlt** (siehe `research/authenticode-optionen.md`).
- **Fenstergröße unter Linux**: Optional per xterm-Sequenz `CSI 8;h;w t` wiederherstellen (nur Terminals, die das unterstützen)
- **i18n vereinheitlichen**: Translations-Struct (41 × ~80 Felder) schrittweise in die Schlüssel-Tabelle aus i18n_extra.go überführen
- **Datei-Manager: automatisches Neueinlesen billiger machen** (Build 93): Das Neueinlesen liest das ganze Verzeichnis samt Symlink-Prüfung, auch wenn sich nichts geändert hat (Intervall = 10 × Lesedauer begrenzt die Last bei großen Verzeichnissen). Idee: vorab nur die Änderungszeit des Verzeichnisses per `Stat` fragen und nur bei Änderung lesen. Vorsicht: Die Änderungszeit eines Verzeichnisses ändert sich nicht, wenn sich nur Größe oder Zeit einer Datei darin ändern, und manche Server liefern sie ungenau; deshalb nur als Vorstufe mit gelegentlichem vollem Lesen. Nicht eilig, solange das Intervall die Last begrenzt.
- **Datei-Manager: Platzanzeige ohne `statvfs@openssh.com`** (Build 93): Server, deren SFTP-Server die Erweiterung nicht kennt, zeigen keinen freien Platz. Ein `df` per Exec wurde bewusst nicht gebaut (kein Exec für eine reine Anzeige; neue Angriffsfläche, siehe Exec-Regeln in `rules/filemanager-exec.md`). Nur wieder aufgreifen, wenn der Nutzer es wünscht.
- **Dateigröße `tui_filemanager_auto.go`** (Build 93, 418 Zeilen): enthält Zeitgeber-Kette, Lesekommando und Platzabfrage. Bei weiterem Wachstum Platzabfrage in `tui_filemanager_space.go` auslagern (verhaltensgleich, `worker-refactorer`).
