# Plan Build 94: Direktübertragung Server → Server (F5/F6)

Stand: 2026-12-02, analyst-requirements. Nur Plan, noch nichts umgesetzt.

## 1. Vorgeschichte (wörtlich)
Quelle: `exports/2026-11-15-export-22.txt.gz` (Zeilen im entpackten Text), dazu OPTIMIZE.md/FEATURES.md.
- Wunsch (2026-11-15, Z. 1–5): „wenn sich der dateimanager mit zwei externen pcs verbindet stehen diese wahrscheinlich gut angebunden in einem rechenzentrum. ist es möglich dass wenn eine seite bereits verbunden ist über einen tunnel dann die zweite verbindungen aufgemacht wird und der remote pc 1 daten direkt an remote pc 2 schickt ohne umweg über den lokalen pc?“
- Reihenfolge (Z. ca. 364): „erledige erstmal alles und mach erst danach auch die direktübertragung server zu server.“
- Zugestimmter Vorschlag (Assistent, Z. ca. 368–392, gekürzt): „ssh-easy reicht Server 1 nur für die Dauer der Übertragung einen Agenten weiter. Der kennt nur den einen Schlüssel für Server 2 und bekommt keine anderen Schlüssel und keinen Zugriff auf deinen echten Agenten. Vor dem Start erscheint ein deutlicher Hinweis, den du bestätigen musst: Wer auf Server 1 Root hat, kann sich in dieser Zeit bei Server 2 anmelden. […] Server 1 bekommt den bekannten Host-Schlüssel von Server 2 mit und prüft ihn streng. […] Rückfall auf den normalen Weg über deinen PC, wenn […] Server 2 ist nur per Passwort erreichbar, Server 1 erreicht Server 2 nicht, rsync fehlt oder es sind reine SFTP-Konten.“
- Nutzerentscheidung (Z. ca. 393): „ok, mach so“
- Dazu im selben Vorschlag (Z. ca. 120): „Die bisherigen Sicherungen müssen auf den Servern nachgebaut werden: Temp-Datei mit Umbenennen, keinem Symlink folgen, Namensprüfung, Rückfragen bei vorhandenen Dateien, Fortschritt. Was rsync dabei zurückmeldet, ist nicht vertrauenswürdig und muss geprüft werden.“ und „Für deine 30000 Verzeichnisse bringt es nichts.“
- Verwandte Entscheidung Build 92 (OPTIMIZE.md): „Bewusst KEIN tar-Strom über Exec: Dabei fielen Temp-Datei + Umbenennen, Namens- und Pfadprüfungen und die Rückfragen beim Überschreiben weg.“
- Verwandte Entscheidung Build 90 (Z. ca. 1174): „ja, host+port+benutzer gleich reicht“ (gleiches Konto für F6-Umbenennen).
- Allgemein: F9-Endungen „Warnung statt Sperre“; Folgenreiches nie per Enter-Enter; `q` = Abbruch.
- Fazit: Risikohinweis VOR JEDEM Start mit Bestätigung ist entschieden (kein Optionen-Schalter nötig). „Keinen Zugriff auf deinen echten Agenten“ ist zugesagt.

## 2. Ist-Stand im Code (v0.93)
- `src/filemanager_copy.go:1-7` (Kopfkommentar): „Die Daten laufen über diesen Rechner: lesen von der Quelle, schreiben aufs Ziel; die Server müssen sich nicht gegenseitig erreichen.“
- Der Weg streamt bereits ohne Zwischendatei auf dem PC: `copyData` (`filemanager_copy.go:813`) öffnet Quelle (`OpenRead`) und Ziel-Temp-Datei (`CreateExclusive`, 0600) und reicht Blöcke durch (`pipeCopyAt`/`readChunksAt`, `filemanager_transfer.go`: 32 Dateien parallel, je 4 Lese- und 4 Schreibblöcke à 2 MiB, 64 MiB Gesamtbudget). Danach `setAttributes` + `RenameOverwrite`.
- Server→Server heißt heute: jedes Byte läuft zweimal über die Leitung des PCs (Download von Server 1 + Upload zu Server 2). Begrenzt durch die PC-Anbindung, nicht durch die Server.
- Gleiches Konto (`fmSameAccount`, `tui_filemanager_copy.go:207`): nur F6 benennt per `RenameNoReplace` um (Build 90). F5 auf demselben Konto läuft ebenfalls über den PC.
- Exec-Infrastruktur vorhanden (Build 90/92, `filemanager_exec.go`): `execFixed` (fester Befehlstext, Daten per stdin), `probeBulk`/`probeBulkVersions`, `probeBulkKill` (Esc muss den Befehl per KILL beenden können), `bulkJobInput` mit `cd -P` + `pwd -P`-Kopfprüfung.
- Agent: `getAgentAuth` (`ssh_manager.go:955`) nutzt nur `SSH_AUTH_SOCK` per Unix-Socket (unter Windows praktisch kein System-Agent). Agent-Forwarding gibt es nirgends. Schlüsseldateien sind unverschlüsselt (keine Passphrase-Abfrage); `auth_cache` merkt sich, welcher Schlüssel bei welcher Verbindung ging.
- Lokal für E2E vorhanden: rsync 3.5.2, OpenSSH 10.2p1 (Client und sshd).

## 3. Was „direkt“ heißen soll (Varianten)
| Variante | Nutzen | Risiko | Bewertung |
|---|---|---|---|
| (a) Server 1 baut selbst eine SSH-Verbindung zu Server 2 auf (rsync über ssh), Anmeldung über einen von ssh-easy weitergereichten, eingeschränkten Agenten | hoch: Daten laufen Server↔Server, PC-Leitung entfällt (bei Heim-DSL oft Faktor 10–100) | Server 1 kann während der Übertragung mit dem Schlüssel von Server 2 als dieser Benutzer auf Server 2 anmelden und Befehle ausführen. Mehr nicht, wenn der Agent wie unten eingeschränkt ist. | **Kern von Build 94** – entspricht dem Nutzerwunsch (OPTIMIZE.md) |
| (b) Gleiches Konto: serverseitig kopieren (lokales `rsync` ohne SSH auf Server 1) | hoch für F5 auf demselben Konto, kein Agent, kein Netz | wie die Exec-Bündel von Build 92 (Befehl auf dem eigenen Konto) | **Standard mit aufnehmen**, gleicher Code wie (a) ohne `-e ssh`; kein Risikohinweis nötig |
| (c) Durchreichen über ssh-easy verbessern | gering: Streaming ohne Zwischendatei und 32 parallele Pipes gibt es schon seit Build 78/81/82 | – | **nicht Teil von Build 94**; bleibt Rückfall |

Gegenläufige Lösungen bewusst NICHT: System-`ssh -A` bzw. ungefiltertes Weiterreichen des System-Agenten (Server 1 könnte mit ALLEN Schlüsseln überall hin); Passwort oder Schlüsseldatei auf Server 1 ablegen (verboten); `StrictHostKeyChecking=no`/`accept-new` auf Server 1 (verboten); tar-Strom (Nutzerentscheidung Build 92).

## 4. Festgelegte Standards (keine Nutzerfrage nötig)
1. **Richtung Push:** rsync läuft auf der Quelle (Server 1), Ziel ist Server 2. Kein automatischer Versuch in Gegenrichtung.
2. **Eingeschränkter Agent (in ssh-easy, reines Go, alle 4 Plattformen):**
   - eigener `agent.ExtendedAgent` in ssh-easy, NICHT der System-Agent. Enthält genau EINEN Schlüssel: die Schlüsseldatei, mit der ssh-easy selbst Server 2 angemeldet hat (aus `auth_cache`/Verbindung). Ist Server 2 nur über den System-Agenten angemeldet: Rückfall (zugesagt: „keinen Zugriff auf deinen echten Agenten“).
   - Nur `List` (dieser eine Schlüssel) und `Sign`; `Add/Remove/RemoveAll/Lock/Unlock/Signers` lehnen ab.
   - **session-bind@openssh.com Pflicht:** Signiert nur, wenn die Sitzung vorher per Erweiterung an GENAU den Host-Key von Server 2 (aus der lokalen known_hosts) gebunden wurde, die Bindungs-Signatur gültig ist, `is_forwarding` = false, und die zu signierenden Daten eine SSH-Userauth-Anfrage mit dieser Session-ID und dem Benutzer von Server 2 sind (siehe Frage F1 zum Fall „Server 1 zu alt“).
   - Höchstens 2 Signaturen pro Übertragung (rsync öffnet eine Verbindung; Reserve für einen Algorithmus-Rückfall), nur zwischen Start und Ende der Übertragung; danach und bei Esc sofort tot.
   - Weitergereicht wird nur auf der Exec-Sitzung des Übertragungsbefehls (`RequestAgentForwarding`); außerhalb des Zeitfensters liefert der Kanal einen leeren Agenten bzw. wird abgelehnt.
3. **known_hosts zwischen den Servern:** ssh-easy legt auf Server 1 per SFTP einen Auftragsordner `~/.ssh-easy-xfer-<16 hex>/` (0700, `O_EXCL`-Dateien 0600) an mit `known_hosts` (nur die Einträge von Server 2 aus der lokalen known_hosts, unter dem festen Alias `ssh-easy-target`) und einer eigenen `ssh_config`: `HostKeyAlias ssh-easy-target`, `StrictHostKeyChecking yes`, `UserKnownHostsFile <Auftragsordner>/known_hosts`, `GlobalKnownHostsFile /dev/null`, `BatchMode yes`, `PasswordAuthentication no`, `KbdInteractiveAuthentication no`, `ForwardAgent no`, `ClearAllForwardings yes`, `ProxyCommand none`, `ProxyJump none`, `ControlMaster no`, `ControlPath none`, `PermitLocalCommand no`, `UpdateHostKeys no`, `IdentitiesOnly no` (nur Agent). Aufruf `ssh -F <Datei>`, damit weder `/etc/ssh/ssh_config` noch `~/.ssh/config` von Server 1 gilt. HostName/Port/User werden streng geprüft (keine Leerzeichen, kein `%`, keine Steuerzeichen, Port numerisch); sonst Rückfall. Folge: Zeigt der Hostname auf Server 1 auf eine andere Maschine (z. B. „localhost“ über einen PC-Tunnel), scheitert die Host-Key-Prüfung → Rückfall, nie ein falsches Ziel. Der Ordner wird am Ende immer gelöscht (auch bei Esc); Reste > 24 h räumt der nächste Lauf auf (wie `stale_temp`).
4. **rsync-Aufruf:** fester Befehlstext (kein Nutzer- oder Serverdatum im Befehl), Basisverzeichnis per stdin wie `bulkJobInput` (`cd -P` + `pwd -P`-Prüfung), Dateiliste NUL-getrennt mit relativen Namen über `--from0 --files-from=<Auftragsordner>/list`, `--protect-args` (Zielpfad wird auf Server 2 nicht von einer Shell gedeutet), `-rlpt` (KEIN `-o -g -D`, keine Geräte/Sockets), `--no-inc-recursive`, `--partial` AUS, `--info=progress2,name0`-artige Ausgabe nur fürs Fortschrittsfenster. Mindestversion rsync 3.1.0 auf BEIDEN Servern (Prüfung `rsync --version` auf Server 1 über dessen Exec, auf Server 2 über ssh-easys eigene Verbindung); < 3.4.0 nur Logzeile (CVE-2024-12084..12088).
5. **Was direkt geht – was nicht (Rückfall auf den PC-Weg, eine Logzeile, kein Fehlerdialog):** nur wenn alle Bedingungen gelten: beide Fenster Server (kein Lokaler PC), beide Linux mit Exec, rsync ≥ 3.1.0 auf beiden, Server 2 per Schlüsseldatei angemeldet (nicht Passwort, nicht System-Agent), Agent-Forwarding von sshd auf Server 1 erlaubt, KILL-Prüfung auf Server 1 bestanden (`probeBulkKill`, sonst liefe rsync nach Esc weiter), Probe-Verbindung Server 1 → Server 2 klappt (`ssh -F … ssh-easy-target true` innerhalb von 10 s), Zieleinträge der obersten Ebene existieren noch NICHT. Vorhandene oberste Ziele gehen über den bisherigen Weg mit den gewohnten Rückfragen (wie Build 90 `renameMoved`). So bleiben die Rückfragen beim Überschreiben vollständig erhalten.
6. **Namen und Rechte:** ssh-easy erfasst die Quelle wie bisher (`scan`/find-Schnellweg, `safeCopyName`, Grenzen) und übergibt NUR geprüfte Namen in der Liste; unsichere Namen werden wie heute gemeldet. Neue oberste Zielverzeichnisse legt ssh-easy vorher selbst über seine SFTP-Verbindung zu Server 2 mit 0700 an (Build-58-Regel), rsync schreibt darunter; echte Rechte setzt am Ende `finishDirs`. Oberste Dateien: rsync legt Temp-Dateien `.<name>.XXXXXX` mit Rechten ≤ 0700 an und benennt um (in der E2E-Probe nachweisen, sonst nur Verzeichnisse direkt).
7. **Server-Ausgaben sind nicht vertrauenswürdig:** Exit-Code und Ausgabe von rsync nur für Fortschritt und Log (bereinigt, `bulkLogText`, Größen per `satAdd` gedeckelt). Erfolg zählt erst nach Gegenprobe über ssh-easys EIGENE SFTP-Verbindung zu Server 2: jede erfasste Datei existiert, ist regulär, gleiche Größe; jedes Verzeichnis existiert; Symlinks als Symlink. Was fehlt oder abweicht: automatisch über den bisherigen Weg nachkopieren (dort greifen die normalen Rückfragen).
8. **F6:** Quelle wird erst nach bestandener Gegenprobe gelöscht, über die vorhandene Löschlogik (`removeMovedDirs` usw.), nie per `rsync --remove-source-files`.
9. **Esc:** KILL an rsync auf Server 1 (Muster `execFixed`), Agent sofort sperren, Auftragsordner löschen, Ergebnis „abgebrochen“; Teilstände bleiben als rsync-Temp-Dateien höchstens bis rsync sie selbst entfernt; kein Fortsetzen.
10. **Fortschritt:** Dialog wie bisher; Kopfzeile zeigt den Weg („Direkt: Server 1 → Server 2“ bzw. „Auf dem Server“). Bytes aus `--info=progress2` (gedeckelt auf die erfasste Gesamtgröße), laufender Name über `sanitizeFileName`.
11. **Gleiches Konto (Variante b):** gleicher Ablauf ohne `-e ssh`, ohne Agent, ohne Auftrags-known_hosts; F5 immer, F6 nur für Einträge, die `renameMoved` nicht umbenennen konnte. Kein Risikohinweis (kein Schlüssel verlässt den PC).
12. **Plattformen:** ssh-easy-Seite reines Go (alle 4 Ziele, auch Windows ohne System-Agent, weil der eingeschränkte Agent in ssh-easy läuft). Server: nur Linux/Unix mit rsync; Windows-OpenSSH-Server, BusyBox ohne rsync, internal-sftp → Rückfall.

## 5. Teilaufgaben, Zuständige, Abnahmekriterien (als Testfälle)
Reihenfolge: T0 → T1/T3 parallel → T4 → T5/T6 → T7 → T8 → T9 → T10. (Kein Konfigurationsfeld nötig: Bestätigung je Übertragung, nichts gespeichert; `specialist-config` bleibt unbeteiligt.)

**T0 Recherche-Absicherung – `analyst-research`** (kurz, vor T1)
- Belegt (Quelle oder lokaler Versuch mit OpenSSH 10.2): (1) ssh ≥ 8.9 sendet `session-bind@openssh.com` an einen weitergereichten Agenten auch ohne Zielbeschränkung; Feldaufbau. (2) rsync-Temp-Dateien und neu angelegte Verzeichnisse: Rechte während der Übertragung. (3) Verhalten von `--protect-args` bei rsync 3.1–3.5. Ergebnis in `research/rsync-agent-forwarding.md`.

**T1 Eingeschränkter Agent – `specialist-ssh`** (neue Datei z. B. `src/ssh_agent_restricted.go`, Lead trägt sie in ZUSTAENDIGKEITEN.md ein)
- TF1.1 `List` liefert genau den einen Schlüssel; `Add`, `Remove`, `RemoveAll`, `Lock`, `Unlock`, `Signers` liefern Fehler.
- TF1.2 `Sign` ohne vorheriges session-bind → abgelehnt.
- TF1.3 session-bind mit fremdem Host-Key, ungültiger Bindungs-Signatur oder `is_forwarding=1` → abgelehnt, auch danach kein Sign.
- TF1.4 Sign-Daten mit anderer Session-ID, anderem Benutzer, anderem öffentlichen Schlüssel oder ohne Userauth-Aufbau (Byte 50, „ssh-connection“, „publickey“) → abgelehnt.
- TF1.5 Dritte Signatur im selben Lauf → abgelehnt; nach `Close()`/Ablauf → abgelehnt.
- TF1.6 Weitergereicht nur auf der einen Session; ein `auth-agent@openssh.com`-Kanal außerhalb des Zeitfensters bekommt keinen Schlüssel.
- TF1.7 Hilfsfunktion liefert die known_hosts-Zeilen von Server 2 (Host/Port wie `knownhosts.Normalize`) umgeschrieben auf den Alias `ssh-easy-target`; keine Zeile → Fehler (→ Rückfall). Gehashte Einträge werden unterstützt.
- TF1.8 Funktion „mit welchem Schlüssel ist Verbindung X angemeldet?“; Passwort-Anmeldung → „keiner“ (→ Rückfall).

**T3 Texte – `specialist-i18n`** (Eigentümer T4/T5 liefern DE/EN)
- TF3.1 Neue Schlüssel (Risikohinweis mit Hosts/Benutzer als Platzhalter, Weganzeige direkt/auf dem Server, Rückfall-Hinweis im Ergebnis, Gegenprobe-Fehler) in allen 41 Sprachen; `tests/i18n_complete_test.go` und Stop-Hook grün; „|“-Listen behalten ihre Teilezahl.

**T4 Übertragungsweg – `specialist-filemanager`** (neue Datei z. B. `src/filemanager_direct.go`, deckt das Muster `src/filemanager_*.go` ab)
- TF4.1 Entscheidungsfunktion (rein, testbar): Rückfall bei Lokalem PC, Passwort-Anmeldung an Server 2, kein Exec, kein Linux, rsync fehlt/zu alt (je Server), Agent-Forwarding abgelehnt, KILL-Prüfung nicht bestanden, Probeverbindung scheitert, Nutzer wählt im Hinweis „über diesen PC“. Jeder Grund genau eine Logzeile.
- TF4.2 Oberste Einträge mit vorhandenem Ziel gehen über den bisherigen Weg; die anderen direkt; beide Teile in EINEM Ergebnis.
- TF4.3 Befehlstext ist eine Konstante; Basis, Dateiliste und Zielpfad erreichen den Server nur über stdin bzw. die Auftragsdateien. Namen mit Leerzeichen, `'`, `"`, `$()`, `;`, `*`, `-` am Anfang, `:` und Umlauten kommen unverändert an (E2E).
- TF4.4 `ssh_config` des Auftrags: HostName mit Leerzeichen, `%`, Zeilenumbruch oder Steuerzeichen, Port außerhalb 1–65535, Benutzer mit Leerzeichen → Rückfall, keine Datei geschrieben.
- TF4.5 Auftragsordner 0700, Dateien 0600, `O_EXCL`; wird nach Erfolg, Fehler und Esc gelöscht; ein vorhandener Symlink an seiner Stelle → Abbruch des Direktwegs.
- TF4.6 Gegenprobe per SFTP über die Verbindung zu Server 2: fehlende/zu kleine/zu große Datei, Datei statt Verzeichnis → nur diese Einträge über den bisherigen Weg nachkopiert; rsync meldet Exit 0, aber Ziel fehlt → kein Erfolg.
- TF4.7 F6: Quelle bleibt bei jeder Abweichung der Gegenprobe; gelöscht nur Verifiziertes.
- TF4.8 Esc während rsync: Befehl endet (KILL), Agent gesperrt, Auftragsordner weg, Ergebnis „abgebrochen“, kein automatisches Nachkopieren.
- TF4.9 Neue oberste Zielverzeichnisse sind während der Übertragung 0700; danach Originalrechte.
- TF4.10 rsync-Ausgabe mit Steuerzeichen, riesigen Zahlen, ungültigem UTF-8 → Anzeige bereinigt, Fortschritt ≤ 100 %.
- TF4.11 Gleiches Konto, F5: lokales rsync ohne Agent, kein Risikohinweis; F6: zuerst `renameMoved`, Rest direkt.
- TF4.12 Host-Key-Gegenprobe: Server 2 auf 127.0.0.1:2223 eingetragen, Server 1 erreicht unter dem Namen aber einen anderen sshd → Probe scheitert, Rückfall, Log nennt Host-Key-Fehler.

**T5 Oberfläche im Datei-Manager – `specialist-filemanager`** (`tui_filemanager_copy.go`, ggf. `tui_filemanager_ops.go`)
- TF5.1 Nach der F5/F6-Bestätigung und NUR wenn alle Vorprüfungen (TF4.1) bestanden sind: Risikohinweis „Wer auf <Server 1> Root hat, kann sich während der Übertragung als <Benutzer> bei <Server 2> anmelden.“ Tasten: j/y = direkt, n = über diesen PC, q/Esc = abbrechen; Enter bewirkt nichts. Nichts wird gespeichert, der Hinweis kommt bei jedem Start. Gleiches Konto: kein Hinweis.
- TF5.2 Die Vorprüfungen laufen mit Wartedialog (Esc bricht ab) und höchstens 15 s; scheitert eine, kommt kein Hinweis, die Übertragung startet sofort über den PC (eine Logzeile, im Ergebnis ein kurzer Grund).
- TF5.3 Fortschrittsdialog zeigt den tatsächlichen Weg; Ergebnis nennt Teil-Rückfälle (z. B. „3 Einträge über diesen PC“).
- TF5.4 Server-Namen im Hinweis über `sanitizeFileName`/`displaySafeText`.
- TF5.5 Layout bei 80×24 und in CJK-Sprachen (helper-screen-preview).

**T6 Dauerhafte Tests – `worker-test-writer`**
- Alle TF1–TF5 als Go-Tests in `tests/`; Agent-Tests mit echten Ed25519-Schlüsseln und selbst gebautem session-bind; Fakes für Exec (`execFixed`) analog `filemanager_bulk_*_test.go`; Gegenproben: Tests TF1.2–1.5 und TF4.3/4.4 scheitern ohne die jeweilige Prüfung.

**T7 E2E – `helper-e2e-sshd`**
- Zwei Wegwerf-sshd auf 127.0.0.1:2222 und :2223 (verschiedene Host-Keys, Wegwerf-Schlüssel, `AllowAgentForwarding yes`), lokaler rsync 3.5.2: 1.000 kleine Dateien + 1 Datei 200 MiB direkt kopieren und verschieben; Namen aus TF4.3; Esc mitten im Lauf; sshd 1 mit `AllowAgentForwarding no` → Rückfall; falscher Host-Key → Rückfall; Rechte während der Übertragung (TF4.9). Zeit gegenüber dem PC-Weg messen.

**T8 Prüfung – `analyst-code-review` und `analyst-security-audit`** (Fable)
- Review ohne offene Funde; Audit ausdrücklich zu: Agent-Missbrauch durch Server 1, Befehls-/Options-Injektion (rsync, ssh -F), known_hosts-Umgehung, Vorfahren-Tausch des Basis- und Auftragsordners, Datenverlust bei F6.

**T9 Doku – `worker-docs`**
- README/README.de (Abschnitt Direktübertragung mit Risiko in Klartext), CHANGELOG (englisch), FEATURES (Build 94 erledigt), OPTIMIZE (Punkte „Direktübertragung“ und „Daten laufen über den lokalen Rechner“ abschließen; Folgepunkt „vorhandene Ziele zusammenführen per Dateiliste“), MEMORY.md, `.claude/rules/filemanager-direct.md` (neu, Pfadangaben) bzw. Ergänzung `rules/filemanager.md`, dev-log.

**T10 Build und Release – `specialist-release` (Vorbereitung), `lead-vorarbeiter` (Commit, Push, Release v0.94)**
- `src/build.txt` 93 → 94; alle Tests grün; 4 Binaries + 2 Setups; 8 Assets.

## 6. Entscheidungsfragen an den Nutzer
**F1 – Server 1 mit OpenSSH älter als 8.9 (kein `session-bind`), z. B. Debian 11 (8.4), Ubuntu 20.04 (8.2), RHEL 9 (8.7):**
Ohne session-bind kann der eingeschränkte Agent nicht prüfen, für WELCHEN Server er unterschreibt. Root auf Server 1 könnte die eine Unterschrift dann für jeden Server nutzen, der diesen Schlüssel akzeptiert (nicht nur Server 2).
- (A) **Empfehlung:** Dann nicht direkt, sondern automatisch über den PC (Logzeile, kurzer Grund im Ergebnis). Sicher; ältere Server profitieren nicht.
- (B) Erlauben, wenn Server 2 mit einem eigenen ssh-easy-Schlüssel (Build 86, je Verbindung) angemeldet ist, der sonst nirgends hinterlegt ist; der Risikohinweis nennt zusätzlich „auch andere Server mit diesem Schlüssel“. ssh-easy kann aber nicht prüfen, ob der Schlüssel wirklich nur auf Server 2 liegt.
- (C) Immer erlauben, nur mit erweitertem Hinweis.

Alles andere ist mit Standard festgelegt (Abschnitt 4); änderbar, wenn der Nutzer widerspricht – besonders: Hinweis bei jedem Start (statt Schalter), vorhandene Ziele weiter über den PC, System-Agent → Rückfall, gleiches Konto ohne Hinweis direkt auf dem Server.

## 7. Folgepunkte für OPTIMIZE.md (nicht Build 94)
- Vorhandene Zielverzeichnisse zusammenführen: Rückfragen zuerst in ssh-easy klären, dann rsync nur mit der aufgelösten Dateiliste.
- Server 2 nur über den System-Agenten: gefilterte Weiterleitung genau eines Schlüssels (bräuchte neue Zustimmung, weil „kein Zugriff auf den echten Agenten“ zugesagt ist).
- Gegenrichtung (Pull: Server 2 holt von Server 1), wenn nur diese Richtung erreichbar ist.

## 8. Nutzerentscheidung F1 (2026-12-04)
„Automatisch über den PC (Empfohlen)“: OpenSSH auf Server 1 älter als 8.9 (kein `session-bind@openssh.com`) → kein Direktweg, automatischer Rückfall auf den PC-Weg (Logzeile, kurzer Grund im Ergebnis).

## 9. Nutzerwunsch (2026-12-07, wörtlich)
„ich verschiebe gerade 80gb in 300000 dateien von server 1 nach server 2. du hattest es doch so gebaut dass server 1 dann von sich aus den trasfer macht und nicht erst als download zu mir kommt und dann erst zu server 2. zeige auch an wie du dateien verschickst: "über lokal" "über remote"“
- Klargestellt: Bis v0.93 läuft Server → Server immer über den PC; der Direktweg kommt erst mit Build 94.
- Neu für T5 (ersetzt TF5.3): Der Fortschrittsdialog zeigt bei JEDER Übertragung den Weg an – „über lokal“ (Daten laufen über diesen PC) bzw. „über remote“ (Server 1 schickt direkt an Server 2, oder Kopie auf dem Server bei gleichem Konto). Beim Wechsel (Teil-Rückfall) wechselt die Anzeige mit; das Ergebnis nennt beide Anteile. Texte in 41 Sprachen.
- Größenordnung 300.000 Dateien / 80 GB ist ein Pflicht-Testfall für Speicher und Startzeit (E2E T7 mindestens 100.000 kleine Dateien).

## 10. Nutzerwunsch (2026-12-07, wörtlich): Rückfrage blockiert nicht
„sollte es eine rückfrage wegen überschreiben geben dann kopiere im hintergrund weiter bei denen wo nichts überschrieben wird. so dass diese eine datei nicht alles aufhält.“
Ist-Stand: `copyRegular`/`copySymlink` rufen im Verteiler `resolveConflict` → `r.ask` auf; der Verteiler wartet auf die Antwort, neue Aufträge stocken (nur laufende Arbeiter machen weiter).
Festgelegte Standards (T11, `specialist-filemanager`, vor T4):
- Konflikt-Einträge (Ziel existiert, Policy „fragen“) kommen in eine Warteschlange; der Verteiler arbeitet sofort weiter mit allen konfliktfreien Einträgen. Die Rückfragen erscheinen nacheinander in Erfassungsreihenfolge, während im Hintergrund weiterkopiert wird (Fortschritt läuft sichtbar weiter).
- „Alle“/„Keine“/„alle wenn neuer“/„alle wenn größer“ gelten auch für schon wartende Einträge.
- Vor dem Überschreiben wird das Ziel neu per Lstat geprüft (es kann sich in der Wartezeit geändert haben); Vergleich neuer/größer mit dem frischen Stand; Ziel inzwischen Verzeichnis → Typfehler wie bisher.
- Verzeichnisse: vorhandenes Verzeichnis wird wie bisher ohne Rückfrage zusammengeführt. Wartende Kinder halten das Elternverzeichnis „offen“: F6 löscht Quellverzeichnisse und `finishDirs` setzt Rechte erst, wenn auch die wartenden Einträge darunter erledigt sind.
- Esc in der Rückfrage bricht wie bisher den ganzen Vorgang ab.
- Speicher: Warteschlange höchstens 100.000 Einträge, danach wartet der Verteiler (Gegendruck).
- Ende: Der Vorgang ist erst fertig, wenn Warteschlange leer und alle Arbeiter fertig sind.
- Gilt für alle Wege (über lokal, später über remote: vorhandene oberste Ziele laufen ohnehin über den PC-Weg).

## 11. Korrekturen aus T0 (research/rsync-agent-forwarding.md, 2026-12-07) – gelten vor Abschnitt 4
- Ausgabe: `--info=progress2,name1` (name0 liefert keine Namen); `LC_ALL=C.UTF-8` im festen Befehl; Zahlenparser entfernt alle Nichtziffern; rsync maskiert Steuerzeichen selbst (`\#ooo`), trotzdem bereinigen.
- Rechte: `--chmod=D0700` setzen → alle Verzeichnisse während der Übertragung 0700; `finishDirs` setzt danach die Originalrechte ALLER Verzeichnisse (nicht nur der obersten). Temp-Dateien sind 0600/0700.
- ssh_config: `IdentitiesOnly yes` + `IdentityFile <Auftragsordner>/target.pub` (0600) statt `IdentitiesOnly no`; Vorprüfung `ssh -F <datei> -G ssh-easy-target` (unbekannte Option → Exit 255 → Rückfall). Optionsliste laut research-Datei Abschnitt 4.
- `-s` (`--protect-args`) Pflicht, NICHT `--secluded-args`.
- Weiterreichen: sshd nimmt `auth-agent-req` nur einmal je Verbindung an (T1) → je Übertragung eigene Verbindung zu Server 1 (ConnectStandalone), danach schließen. Signaturgrenze: je Freigabe (Probe und rsync getrennt) oder MaxSignatures 3.
- sshd ≥ 10.1 legt den Socket unter `~/.ssh/agent/`; Home nicht beschreibbar → Rückfall.
- Große Bäume: Liste NICHT in Teile aufteilen; wo der Scan keine unsicheren Namen fand, Verzeichnisse statt Einzelnamen übergeben; Notbremse/Aufteilung nach obersten Quellverzeichnissen erst ab ~2 Mio. Einträgen. 300.000 Dateien: ~31 MiB je Seite, Start ~6 s.
- CVE-Versionen nur für Logzeile/Hinweis, keine Sperre (Distributions-Backports).
