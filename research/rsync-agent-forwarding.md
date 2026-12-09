# T0: rsync + Agent-Forwarding für Build 94 (Direktübertragung Server → Server)

Stand: 2026-12-07 (analyst-research). Gehört zu `research/plan-build94.md` (Abschnitte 4, 5/T0, 8).
Alle Versuche liefen lokal auf 127.0.0.1 mit Wegwerf-sshd (Ports 2222/2223, nicht root), OpenSSH 10.2p1,
rsync 3.5.2 und selbst gebauten rsync 3.1.3 / 3.2.3 / 3.2.7 (Quellen von download.samba.org, im Scratchpad gebaut).
Versuchsprogramm: kleines Go-Programm mit `x/crypto/ssh/agent`, das jede Agent-Anfrage protokolliert (nur Labor).

Gliederung: 1 session-bind und userauth-Nachricht, 2 rsync-Rechte (Versuch), 3 rsync-Optionen/Versionen/CVEs,
4 `ssh -F`-Optionsliste, 5 große Bäume (300.000 Dateien / 80 GB), 6 Abweichungen vom Plan.

---------------------------------------------------------------------------------------------------

## 1. session-bind@openssh.com und userauth-Signatur (knapp; T1 ist umgesetzt)

Quellen
- PROTOCOL.agent (Stand master, $OpenBSD 1.26 2026/06/02): https://raw.githubusercontent.com/openssh/openssh-portable/master/PROTOCOL.agent
- PROTOCOL (Abschnitt 3.1 „publickey-hostbound-v00@openssh.com“): https://raw.githubusercontent.com/openssh/openssh-portable/master/PROTOCOL
- Quelltext des Clients: `sshconnect2.c` (`get_agent_identities`, `sign_and_send_pubkey`), `clientloop.c` (`client_request_agent`), `authfd.c` (`ssh_agent_bind_hostkey`), jeweils master.
- Release-Notes 8.9 (2022-02-23): https://www.openssh.com/txt/release-8.9 („add a system for restricting forwarding and use of keys added to ssh-agent“, `PubkeyAuthentication yes|no|unbound|host-bound`). Gegenprobe: Tag `V_8_8_P1` enthält weder „session-bind“ in PROTOCOL.agent noch `ssh_agent_bind_hostkey` in sshconnect2.c, Tag `V_8_9_P1` beides. => **ssh-Client ≥ 8.9 ist die Untergrenze für session-bind.**
- Release-Notes 10.1: https://www.openssh.com/txt/release-10.1 (Agent-Sockets liegen jetzt unter `~/.ssh/agent/`, nicht mehr in `/tmp`; gilt auch für den von sshd weitergereichten Socket).

Kernaussagen (alle per Versuch bestätigt, Protokoll unten)
1. **Auch ohne Zielbeschränkung** (`ssh-add -h` nie benutzt, Fake-Agent kennt keine Constraints) sendet ssh ≥ 8.9 `session-bind` – in `get_agent_identities()` (wird von `pubkey_prepare()` genau einmal je ssh-Prozess/Verbindung aufgerufen, `static int prepared`), und zwar auf derselben Agent-Verbindung VOR `REQUEST_IDENTITIES` und VOR jedem Sign. Reihenfolge im Versuch: bind → request identities → sign. Genau eine Bindung je Verbindung.
2. Feldaufbau (PROTOCOL.agent): `byte 27 (SSH_AGENTC_EXTENSION)`, `string "session-bind@openssh.com"`, `string hostkey` (öffentlicher Host-Key-Blob des Servers, mit dem ssh verbunden ist), `string session identifier` (Exchange-Hash H der ersten Schlüsselvereinbarung, 32 Byte bei den üblichen SHA-256-KEX), `string signature` (SSH-Signatur-Blob des Servers über genau diese Session-ID, so wie sie in KEXDH/KEXECDH_REPLY kam: `string format, string blob`), `bool is_forwarding`. Nachricht im Versuch 179 Byte lang (ed25519-Host-Key).
3. Was signiert der Host-Key: den **Exchange-Hash = Session-ID** (`pk.Verify(sessionid, sig)` im Versuch erfolgreich). Der Agent kann also ohne eigenes Wissen prüfen: Signatur gültig für `hostkey` über `session id`, und `hostkey` == Host-Key von Server 2 aus der lokalen known_hosts.
4. **is_forwarding:** ssh auf Server 1 sendet für seine EIGENE Verbindung zu Server 2 `is_forwarding = 0` (Bindung „für Benutzer-Authentifizierung“). `is_forwarding = 1` sendet nur ein ssh-Client, wenn er selbst einen Agent-Kanal weiterreicht (`client_request_agent`, ForwardAgent=yes) – bei uns verboten (`ForwardAgent no`) und im Versuch nie gesehen. Der Server-1-ssh-Client bindet also NICHT die Verbindung PC → Server 1 (die gehört ssh-easy selbst, ein Go-Client sendet nichts dergleichen); der Agent sieht auf dem weitergereichten Kanal nur die Bindung Server 1 → Server 2.
5. **Bindung ist nur „best effort“ im Client:** Antwortet der Agent auf `session-bind` mit FAILURE, loggt ssh nur `debug2: ... agent refused operation`, fragt trotzdem die Schlüssel ab und lässt signieren (Versuch mit `LAB_NOBIND`). Folge: Der eingeschränkte Agent MUSS „keine Bindung → kein Sign“ selbst erzwingen (so geplant). `session-bind` selbst muss mit SUCCESS beantwortet werden (in Go: `Extension(...)` gibt `nil, nil` zurück → SUCCESS; Fehler → `SSH_AGENT_EXTENSION_FAILURE`, unbekannte Erweiterung → `ErrExtensionUnsupported` → FAILURE).
6. **Zu signierende Daten** (`sign_and_send_pubkey`, jeweils vollständig im Versuch mitgeschnitten):
   ```
   string  session identifier        (Länge 32 -> auf der Leitung 4+32 Byte)
   byte    50 (SSH2_MSG_USERAUTH_REQUEST)
   string  user name
   string  "ssh-connection"
   string  "publickey"  ODER  "publickey-hostbound-v00@openssh.com"
   bool    TRUE (1)
   string  public key algorithm name   (ssh-ed25519 | rsa-sha2-256 | rsa-sha2-512 | ssh-rsa)
   string  public key blob
   [string server host key blob]       nur bei hostbound
   ```
   Längen im Versuch: ed25519 hostbound 235 Byte (Hostkey-Feld 51 Byte), ed25519 unbound 154 Byte, rsa-3072 hostbound 592 Byte (Schlüsselblob 407), rsa unbound 511 Byte. Der Sign-Request des Agenten trägt zusätzlich `flags`: ed25519 = 0, RSA: `2` = rsa-sha2-256, `4` = rsa-sha2-512 (Algorithmusname in den Daten stimmt damit überein: `alg="rsa-sha2-512"` bei flags=4; mit `-o PubkeyAcceptedAlgorithms=rsa-sha2-256` flags=2). Der Agent muss also Algorithmus aus den Daten UND flags abgleichen und mit dem passenden Verfahren signieren (`SignWithAlgorithm`).
7. **Hostbound** wird von ssh benutzt, sobald der Server `publickey-hostbound@openssh.com` per EXT_INFO anbietet (OpenSSH-sshd ≥ 8.9); sonst bzw. mit `-o PubkeyAuthentication=unbound` das alte „publickey“ ohne Hostkey-Feld. **Der Agent muss beide Formen annehmen**: bei „publickey-hostbound-v00@openssh.com“ ein zusätzliches Feld mit dem Host-Key-Blob, der mit dem gebundenen Host-Key übereinstimmen MUSS (Mehrwert: Server 2 sieht denselben Host-Key). Die Bindung (Session-ID) wird in beiden Formen geprüft; session-bind wird auch im unbound-Fall gesendet (Versuch).
8. Wiederholung: Wiederholt ssh die Anmeldung (z. B. 2. Schlüssel, Algorithmus-Rückfall `fallback_sigtype`), gibt es weitere Sign-Anfragen auf derselben Agent-Verbindung mit derselben Bindung. „Höchstens 2 Signaturen“ (Plan 4.2) ist damit richtig; beachten: ssh versucht bei `SSH_ERR_SIGN_ALG_UNSUPPORTED` einmal einen anderen Algorithmus.
9. **Go-Hinweis (wichtig für T1):** `agent.ForwardToAgent(client, keyring)` bedient alle Kanäle mit derselben `Agent`-Instanz → Bindungszustand würde zwischen Kanälen geteilt. Besser selbst `client.HandleChannelOpen("auth-agent@openssh.com")` und je Kanal eine neue Agent-Instanz mit eigenem Bindungszustand an `agent.ServeAgent(inst, ch)` geben (so im Versuch). Bindung gilt „für die Lebenszeit der Verbindung“ = Kanal.
10. sshd stellt `SSH_AUTH_SOCK` auch für **exec-Sitzungen** (ohne PTY) bereit, wenn vorher `auth-agent-req@openssh.com` angefordert wurde (Versuch: `echo $SSH_AUTH_SOCK` im Exec). Bei sshd ≥ 10.1 liegt der Socket unter `~/.ssh/agent/` – ist das Home nicht beschreibbar, scheitert die Weiterleitung → Rückfall (dieselbe Behandlung wie „AllowAgentForwarding no“).
11. **Abwärtskompatibilität (Nutzerentscheidung F1):** `ssh -V` auf Server 1 (Ausgabe auf stderr, z. B. `OpenSSH_8.9p1 Ubuntu-3ubuntu0.10, OpenSSL ...`) auslesen und < 8.9 → Rückfall. Die Versionsprüfung ist nur eine Abkürzung: Der Agent verweigert ohnehin jeden Sign ohne Bindung, die Probe-Anmeldung (`ssh ... true`) würde dann scheitern → Rückfall. Distributions-Backports von session-bind sind unwahrscheinlich, deshalb lieber auf die Probe verlassen als auf die Versionsnummer allein (Version nur als Hinweistext im Log).

Versuchsprotokoll (Auszug, `ssh -F cfg1 ssh-easy-target` mit SSH_AUTH_SOCK auf den Fake-Agenten, sshd 2 auf 127.0.0.1:2223)
```
EXTENSION "session-bind@openssh.com" len=179
  session-bind: hostkey=ssh-ed25519 SHA256:jDnq... sessionid_len=32 sigformat="ssh-ed25519" sigverify=<nil> is_forwarding=0
REQUEST_IDENTITIES -> 1 Schluessel (ssh-ed25519)
SIGN_REQUEST flags=0 keytype=ssh-ed25519 datalen=235
  session-id len=32 / byte=50
  user="claude-code" service="ssh-connection" method="publickey-hostbound-v00@openssh.com" has_signature=1 alg="ssh-ed25519" pubkeyblob=51 bytes
  EXTRA hostkey field present: 51 bytes, trailing=0   (== Host-Key von Server 2)
RSA-3072: flags=4 alg="rsa-sha2-512" datalen=592 ; mit PubkeyAcceptedAlgorithms=rsa-sha2-256: flags=2 alg="rsa-sha2-256"
unbound (-o PubkeyAuthentication=unbound): method="publickey", datalen 154 (ed25519) / 511 (rsa), kein Hostkey-Feld; session-bind trotzdem gesendet
Kette PC(Go-Client, ForwardAgent) -> sshd 2222 (Server 1) -> ssh -F cfg -> sshd 2223 (Server 2):
  genau ein Agent-Kanal (ch1): bind(is_forwarding=0) -> identities -> sign (235 Byte hostbound), Anmeldung klappt
Agent lehnt bind ab: ssh macht trotzdem weiter und sendet SIGN_REQUEST (debug2 "agent refused operation")
```

---------------------------------------------------------------------------------------------------

## 2. Rechte von rsync-Temp-Dateien und neuen Verzeichnissen bei `-rlpt` (Versuch)

Aufbau: `rsync -rlpt -s --no-inc-recursive --bwlimit=3000 --from0 --files-from=… -e "ssh -F cfg" --rsync-path="umask NNN; rsync" quelle/ ziel:/…/` gegen Wegwerf-sshd; ein Abfrageprozess listet alle 50 ms `find … -printf '%y %m %P'` und hält je Pfad die zeitliche Folge der Modi fest. Quellen: Dateien 0644/0600/0755/0666/0640 (je 2 MB), Verzeichnisse 0755/0750/0777/0700/0555 mit Unterverzeichnissen. Getestet mit rsync 3.1.3, 3.2.3, 3.2.7, 3.5.2 (jeweils Client und Server derselben Version), Server-umask 022 und 000 – **alle Versionen verhalten sich gleich**.

Ergebnis Dateien
- Temp-Datei `.name.XXXXXX` (mkstemp im Zielverzeichnis, gleicher Ordner): **0600**; bei ausführbarer Quelle (Besitzer-x) **0700**; nie Gruppen- oder Fremdrechte, auch nicht bei Quelle 0666/0644 und Server-umask 000. Das war „≤ 0700“ im Plan – bestätigt.
- Die endgültigen Rechte (`-p`) werden auf die Temp-Datei gesetzt, DANACH wird umbenannt: der endgültige Name erscheint sofort mit dem Quellmodus (kein Zwischenzustand mit falschen Rechten am Zielnamen sichtbar).
- Eine vorhandene Zieldatei wird nie in-place beschrieben (ohne `--inplace`/`--append`); ohne `--partial` bleibt nach Abbruch höchstens `.name.XXXXXX` (0600) liegen, bis rsync es beim Beenden selbst löscht (bei SIGKILL bleibt es liegen → Aufräumen durch ssh-easy: Muster `.<name>.??????` im Zielordner, vgl. `stale_temp`).

Ergebnis Verzeichnisse (**Abweichung vom Plan 4.6/TF4.9**)
- Neue Unterverzeichnisse bekommen **sofort den Quellmodus** (auch 0777/0755), nicht 0700 – unabhängig von der Server-umask (0777 blieb 0777 bei umask 022). Nur schreibgeschützte Quellverzeichnisse (0555) werden zunächst mit 0755 angelegt und am Ende auf 0555 gesetzt.
- **Ein von ssh-easy vorher mit 0700 angelegtes oberstes Zielverzeichnis, das als Eintrag in der Liste steht, setzt rsync sofort auf den Quellmodus** (Versuch: `d755: 700 -> 755`, `d777: 700 -> 777`, `dRO: 700 -> 755 -> 555`). Mit `-rlpt` allein gilt „oberstes Verzeichnis bleibt während der Übertragung 0700“ also NICHT.
- `--no-perms` hilft nicht (neue Verzeichnisse behalten dennoch Quellmodus minus umask) und würde die Dateirechte verlieren.
- **Lösung (belegt in 3.1.3, 3.2.3, 3.2.7, 3.5.2): `--chmod=D0700`.** Alle Verzeichnisse – oberste wie tiefe, vorhandene wie neue – sind während der gesamten Übertragung 0700 und bleiben es auch am Ende; die Dateien behalten ihre Quellrechte (`-p`, die `F`-Seite ist von `D0700` unberührt). Konsequenz: `finishDirs` (bzw. ein neuer Nachlauf) muss die Originalrechte ALLER Verzeichnisse setzen (bottom-up, über die SFTP-Verbindung zu Server 2, Modi aus der Quellerfassung), nicht nur die der obersten. Bleibt ein Abbruch, stehen Verzeichnisse auf 0700 – sicher, aber der Ergebnisdialog sollte das erwähnen.
- Zeiten der Verzeichnisse setzt rsync selbst (`-t`); `--chmod` ändert sie nicht.

Versuchsprotokoll (3.5.2, Auszug „Modi in zeitlicher Folge“)
```
rsync -rlpt:           d755: 700 -> 755    d777: 700 -> 777   dRO: 700 -> 755 -> 555   d755/sub777: 777  (neu)
rsync -rlpt --chmod=D0700:  d755: 700  d777: 700  dRO: 700  d755/sub755: 700  d755/sub777: 700   (immer)
rsync -rlpt --no-perms:     d755: 700 (!)  d755/sub755: 755  d755/sub777: 755   (Quellrechte weg)
Dateien: .f644.XXXXXX 600 | .f666.XXXXXX 600 | .f600.XXXXXX 600 | .f755.XXXXXX 700 ; Zielname erscheint direkt als 644/666/600/755
```

---------------------------------------------------------------------------------------------------

## 3. rsync: Optionen, Versionen, CVEs

Quellen
- NEWS rsync (upstream, master, abgerufen 2026-12-04): https://raw.githubusercontent.com/RsyncProject/rsync/master/NEWS.md – aktuell 3.5.2 (2026-11-04), 3.5.1 (2026-09-21), 3.5.0 (2026-08-13), 3.4.4 (2026-06-08), 3.4.3 (2026-05-20), 3.4.2 (2026-04-28), 3.4.1/3.4.0 (2025-01-16/15); `master` = 4.0.0 (unveröffentlicht).
- CERT-Meldung zu 3.4.0: https://kb.cert.org/vuls/id/952657
- Gegenprobe 3.4.3: oss-security 2026-05-20 https://openwall.com/lists/oss-security/2026/05/20/6 ; Debian DSA-6282 https://security-tracker.debian.org/tracker/DSA-6282 (Debian-Pakete behalten die Versionsnummer: bookworm `3.2.7-1+deb12u5`, trixie `3.4.1+ds1-5+deb13u3` enthalten die Fixes) ; Red Hat RHSA-2026:26332 (RHEL 10 auf 3.4.4).

### 3.1 `--protect-args` / `-s` / `--secluded-args` (Versuch + NEWS)
- `-s`/`--protect-args`: seit **3.0.0**; Argumente (Zielpfad) gehen über das Protokoll statt über die Befehlszeile der Remote-Shell; nur `*?[` bleiben Platzhalter („only interprets basic wildcard special shell characters“, NEWS 3.0.0). Bei einem **Ziel** (Empfangsseite) wird nicht expandiert (Versuch: Zielordner `…/dest "x" $(touch PWNED) ;*[z] ü` wurde wörtlich angelegt).
- 3.2.4 (2022-04): neue Standard-Maskierung: der Client setzt vor „shell-aktive“ Zeichen einen Backslash (auch Leerzeichen); `--old-args`/`RSYNC_OLD_ARGS` stellt das alte Verhalten wieder her. 3.2.4 behob außerdem „--protect-args: user could specify the arg in the protected-arg list and short-circuit some of the arg-sanitizing code“ (Sicherheitsfix).
- 3.2.6 (2022-09): `--protect-args` heißt jetzt `--secluded-args`; der alte Name bleibt, `-s` bleibt; Umgebungsvariable `RSYNC_PROTECT_ARGS` unverändert. Configure-Option `--with-secluded-args` macht es zum Standard der Distribution.
- 3.3/3.4/3.5: kein Wechsel der Semantik. 3.5.0 ff. härtet die Argumentquotierung („missing newline/CR in remote-shell argument quoting“, CVE-2026-53790) und `safe_arg()`.
- **Empfehlung: immer `-s` (die kurze Form), nicht `--secluded-args`** (letzteres kennt rsync < 3.2.6 nicht). Matrix-Versuch (Client × Server aus {3.1.3, 3.2.3, 3.2.7, 3.5.2}, 16 Paare, hier Ziel mit Leerzeichen, Anführungszeichen, `$()`, `;`, `*[z]`, `ü`):
  - mit `-s`: 16/16 Paare rc=0, keine Befehlsausführung, Inhalt vollständig;
  - ohne `-s`: Client **3.1.3 und 3.2.3 führen den Befehl `$(touch …)` auf dem Zielserver aus (PWNED=YES) und scheitern**; Clients ≥ 3.2.7 kommen dank Standard-Maskierung klar (8/8). => `-s` ist für Server 1 mit rsync 3.1–3.2.3 sicherheitsrelevant (Debian 11 = 3.2.3, RHEL 9 = 3.2.3, Ubuntu 20.04/RHEL 8 = 3.1.3 – Paketversionen aus dem Gedächtnis, nicht nachgeprüft).
  - Server-Seite: `-s` verlangt auf Server 2 rsync ≥ 3.0; ältere werden durch die Mindestversion 3.1.0 ausgeschlossen.
- Wichtig: Das Zielverzeichnis NICHT als `host:pfad` mit Leerzeichen zusammenbauen, sondern als ein Argument (`ssh-easy-target:/pfad/…`); Pfad nach den Sicherheitsregeln des Plans aus stdin/Auftragsdatei einlesen. Der Host-Teil `ssh-easy-target` ist eine Konstante.
- Beim Aufruf mit `-e "ssh -F <datei>"` wird der `-e`-String von rsync an Leerzeichen getrennt (Anführungszeichen gehen); die Auftragsdatei liegt unter `~/.ssh-easy-xfer-<hex>/` (kein Leerzeichen, wenn `~` aufgelöst wird; `cd -P`/`pwd -P` des Plans beachten: Home-Pfade mit Leerzeichen sind selten, aber möglich → Pfad in Einzelanführungszeichen mit Ausnahmeregel `'` → Rückfall).

### 3.2 `--from0 --files-from` mit relativen Namen (Versuch, alle 4 Versionen)
- Erwartetes Verhalten bestätigt: `cd quelle && rsync -rlpt -s --from0 --files-from=liste ./ ziel:/…/`. Die Namen sind **wörtlich** (kein Globbing, kein Shell): `-dash`, `co:lon`, `d*[x]`, `[br]*?`, `back\slash`, Namen mit Leerzeichen, `'`, `"`, `$(id)`, `;`, Umlaute, **Zeilenumbruch im Namen** – alle kamen unverändert an (10/10 Einträge, auch Symlinks absolut/relativ als Symlink).
- Mit `--files-from` ist `-r` NICHT mehr implizit (es gilt `-d`): **`-r` ausdrücklich angeben** (im Plan mit `-rlpt` bereits so), sonst werden Verzeichnisse in der Liste nur als leere Verzeichnisse angelegt. `--files-from` schaltet `-R` (relative Pfade) ein; Ziel entsteht als `ziel/<Name aus der Liste>`, Zwischenverzeichnisse werden „implizit“ mit den Rechten der Quelle angelegt (→ auch von `--chmod=D0700` erfasst).
- NUL-getrennt (`--from0`) ist Pflicht (Zeilenumbrüche in Namen); die Liste muss mit NUL enden oder darf ohne Abschluss enden (Fix in 3.2.6: „--files-from file that ends without a line-terminating character“) – **immer mit NUL abschließen**.
- 3.5.1: Pfade von `--files-from` gelten für lokale und Remote-Shell-Läufe als „operator-supplied“ (kein Fehler für unsere Nutzung); 3.5.0 (CVE-2026-53802) folgt Symlink-Komponenten im Pfad der Listendatei nur, wenn sie root oder dem eigenen Benutzer gehören → Auftragsordner unter dem eigenen Home ist unkritisch; ein Symlink im Pfad des Auftragsordners, der anderen gehört, kann ab 3.5.0 abgelehnt werden (ist ohnehin Abbruch lt. TF4.5).
- Bekannte Falle: `--files-from` mit Eintrag `.` oder leerem Namen; ssh-easy darf keinen leeren Namen und keinen Namen mit Anfang `/` oder Bestandteil `..` in die Liste schreiben (rsync lehnt sie nur teilweise ab) – `safeCopyName`/`insideDir` vorher.

### 3.3 Ausgabeformat (`--info=progress2`, `name0`/`name1`) (Versuch, Live-Mitschnitt über ssh-Pipe)
- **Abweichung:** `--info=name0` gibt gar keine Namen aus. Für „laufender Name“ im Fortschrittsdialog ist **`--info=progress2,name1`** nötig (name1 = jede übertragene Datei und jedes neue Verzeichnis `sub/`, einmal, beim Start der Datei). `name0` nur nehmen, wenn kein Name gezeigt werden soll.
- Die Ausgabe kommt **live** (kein Puffern durch ssh/Exec; `--outbuf` nicht nötig; Ankunftszeiten im Mitschnitt 0,1 s / 0,6 s / 1,1 s / 2,2 s …).
- Format einer Fortschrittszeile (stdout, Trenner `\r`, nicht `\n`; die letzte Zeile wird mehrfach wiederholt und endet mit `\n`):
  ```
  \r<Leerzeichen><Bytes gesamt>  <Prozent>%  <Rate>/s  <Restzeit> [ (xfr#<n>, to-chk=<rest>/<gesamt>)]
  3.1.x:   "      1,000,000  14%    1.73MB/s    0:00:00 (xfr#1, to-chk=4/5)"
  3.2.4+:  Zahlentrenner lokal (de_DE: "1.000.000", sonst ","); Dezimalpunkt lokal ("1,73MB/s")
  3.5.x:   Byte-Zahl mit Suffix "B": "1.000.000B  14%   1,81MB/s"
  ```
  **Parser:** Prozent per `(\d+)%`; Bytes = die Ziffern VOR dem Prozentwert (alle Nichtziffern entfernen, Suffix `B` ignorieren); Rate und Restzeit ignorieren. Mit **`LC_ALL=C.UTF-8` im festen Befehl** (belegt: 3.1.3/3.5.2 liefern dann `7,000,006` bzw. `7,000,006B`) bleiben Zahlen ASCII; existiert die Locale nicht, fällt rsync auf C zurück – dann werden Nicht-ASCII-Namen als `\#303\#274` ausgegeben (siehe unten) – Anzeige trotzdem sicher.
- `to-chk=<rest>/<gesamt>`: bei `--no-inc-recursive` ist `<gesamt>` die Zahl ALLER Listeneinträge (Dateien + Verzeichnisse + Symlinks, auch implizite); nützlich als Zählerfortschritt. Prozent beziehen sich bei `--no-inc-recursive` auf die Gesamtgröße der Liste (ohne diese Option wächst die Gesamtzahl während des Laufs, Prozent springen); NEWS 4.0.0: „Without incremental recursion, the progress2 percentage … leave out files that needed no transfer“. => `--no-inc-recursive` bleibt richtig.
- **Namen in der Ausgabe sind von rsync schon maskiert**, auch in 3.1.3: Steuerzeichen und `\` → `\#ooo` (Oktal), z. B. Name mit Zeilenumbruch + ESC erscheint als `ctl\#012nl\#033[31mred.bin`; 3.5.2 maskiert zusätzlich Terminal-Steuerzeichen in stdout/stderr/Log (NEWS 3.5.2). Nicht darauf verlassen: trotzdem durch `sanitizeFileName` und Längengrenze; `\#ooo` darf als Anzeigetext bleiben. Fehlermeldungen von rsync (stderr, Server 2 kann sie beeinflussen) nur über `bulkLogText`.
- Weitere Zeilen auf stdout/stderr, die der Parser ignorieren muss: Fehlerzeilen `rsync: …`, `rsync error: … (code N) at …`.
- Exit-Codes (rsync(1)): 0 ok, 23 Teilfehler (Datei nicht lesbar – Gegenprobe entscheidet), 24 Quelldatei verschwunden, 12 Protokolldatenstrom, 30/35 Zeitüberschreitung, 127 Befehl nicht gefunden (kein rsync auf Server 2). Zur Entscheidung nur als Hinweis, Erfolg zählt nach Gegenprobe (Plan 4.7).

### 3.4 Mindestversion und benötigte Optionen
| Option | seit rsync | Quelle |
|---|---|---|
| `-s` / `--protect-args` | 3.0.0 | NEWS 3.0.0 (Fehler bei leerem Pfad/Daemon bis 3.0.5) |
| `--no-inc-recursive`, `--from0`, `--files-from`, `--chmod` | 3.0.0 (`--files-from` 2.6.x, `--chmod` 2.6.7) | NEWS |
| `--info=FLAGS` inkl. `progress2`, `name0/name1` | **3.1.0** | NEWS 3.1.0 (2013-09) |
| `--secluded-args` | 3.2.6 | NEWS 3.2.6 – NICHT verwenden |
| `--mkpath` | 3.2.3 | nicht verwenden |
- **Mindestversion 3.1.0 auf beiden Servern ist richtig** (Plan 4.4); der echte Engpass ist `--info=progress2` und `-s`. 3.0.x hätte keinen `--info`. Ubuntu 20.04 und RHEL 8 (3.1.3) bleiben damit möglich – dort ist `-s` Pflicht (siehe 3.1, Versuch).
- Server 1 kann `rsync` hinter einem Alias/`~/.bashrc` verändert haben: im Befehl `command -v rsync`, `--version` prüfen, Pfad als Konstante `rsync` (PATH); `RSYNC_RSH`, `RSYNC_PROXY`, `RSYNC_CONNECT_PROG` aus der Umgebung werden durch `-e` überschrieben bzw. nur für Daemon-URLs benutzt; `RSYNC_OLD_ARGS`/`RSYNC_PROTECT_ARGS` sind mit `-s` unerheblich.
- Weitere sinnvolle feste Optionen: `--timeout=60` (I/O-Zeitüberschreitung; in Kombination mit `ServerAliveInterval` in der ssh_config), `--no-motd` ist bei ssh nicht nötig, **kein** `-z` (Daten sind meist schon komprimiert, kostet CPU auf Server 1), **kein** `--partial`, kein `--inplace`, kein `--delete`, kein `--remove-source-files`.

### 3.5 CVEs (rsync) und Fixstände
Quelle: NEWS.md (oben), im Wortlaut der Release-Notes; CVE-Nummern 2026 stammen aus diesen Notes (VulnCheck als CNA), 3.4.3-Fälle durch oss-security/Debian/Red Hat gegengeprüft; die 3.5.0/3.5.2-Nummern habe ich nur in NEWS.md gesehen.
| Version fixt | CVE | Kurz | für uns |
|---|---|---|---|
| **3.4.0** (2025-01-15) | CVE-2024-12084 | Heap-Überlauf bei Checksum-Header | beide Rollen; Server 2 als Empfänger/Server 1 als Sender |
| 3.4.0 | CVE-2024-12085 | Info-Leak (uninitialisierter Stack) | beide |
| 3.4.0 | CVE-2024-12086 | „Server leaks arbitrary client files“ | **Client = Server 1 ist Sender** → böser Server 2 könnte Dateien von Server 1 abfragen; Mindestversion 3.4.0 nur als Hinweis (Plan: Logzeile) |
| 3.4.0 | CVE-2024-12087 / -12088 | Symlink-Schreiben außerhalb des Ziels; `--safe-links`-Umgehung | betrifft Client als Empfänger (Pull), bei Push nur Server 2 als Empfänger (eigener Server) |
| 3.4.0 | CVE-2024-12747 | Symlink-Race | beide |
| 3.4.3 (2026-05-20) | CVE-2026-29518, -43617, -43618, -43619, -43620, -45232 | TOCTOU-Symlink-Race (Daemon ohne chroot), Hostname-ACL, Integer-Überlauf im Kompressions-Token-Decoder (HIGH, Speicher-Leck), Symlink-Races, OOB-Read im Empfänger (DoS; Workaround `--no-inc-recursive`), 1-Byte-Überlauf im HTTP-CONNECT-Proxy | -43618/-43620 „bei normalem Pull“; bei Push ist der Client Sender – nur Server 2 als Empfänger betroffen |
| 3.5.0 (2026-08-13) | 33 Fixes, u. a. CVE-2026-53790 (Befehls-/Argumentinjektion, auch „missing newline/CR in remote-shell argument quoting“), -53796 (chdir ins Ziel racebar), -53797 (Sender öffnet Dateien nach Pfad), -53802/-53803 (Symlinks in operator-supplied Dateien/Logs), -70456 (read_args OOB-Write), -70461/-70458 | Pfad- und Daemon-Protokoll-Härtung | 3.5.0 hat Regressionen, 3.5.1/3.5.2 beheben Pfadfehler (`--files-from`!) |
| 3.5.2 (2026-11-04) | CVE-2026-119741 (so geschrieben in NEWS), Escapen von Steuerzeichen in Ausgaben, `--files-from`-Fehler bei Daemon | – | – |
**Empfehlung für den Code:** Untergrenze 3.1.0 (Funktion); Logzeile „rsync < 3.4.0 (CVE-2024-12084..12088 offen)“; zusätzlich „rsync < 3.4.4“ nur als Info im Log (Distributionen patchen zurück, z. B. Debian bookworm bleibt bei `3.2.7-1+deb12uN`; die Versionsnummer allein beweist kein Fehlen des Fixes). Keine harte Sperre (Nutzerlinie „Warnung statt Sperre“); der Risikohinweis ist ohnehin vor jedem Start.
**Zur Einordnung der Rollen:** Bei Push ist der rsync auf Server 1 der Sender (Client), der auf Server 2 der Empfänger (Server-Rolle). Server 1 ist vom Nutzer als halbvertraut modelliert (Root dort kann sowieso Server 2 erreichen); sicherheitsrelevant bleibt vor allem, dass ein bösartiger Server 1 → Server 2 nur mit dem einen Agent-Schlüssel anmelden kann, nicht rsync-Fehler.

---------------------------------------------------------------------------------------------------

## 4. `ssh -F`-Optionsliste, die ab OpenSSH 8.9 sicher funktioniert

Quellen/Belege: `readconf.c` der Tags V_7_4_P1, V_7_9_P1, V_8_4_P1, V_8_6_P1, V_8_7_P1, V_8_9_P1, V_9_0_P1, V_9_6_P1, V_9_9_P1, V_10_0_P1, V_10_2_P1 (https://raw.githubusercontent.com/openssh/openssh-portable/<Tag>/readconf.c): Schlüsselwort-Tabelle `keywords[]` auf Vorhandensein geprüft; `ssh.c` (`load_public_identity_files`); lokaler Versuch mit OpenSSH 10.2p1.

Befunde
1. **Unbekannte Option bricht ab (belegt):** `ssh -F datei -G x` mit `FooBarOption yes` → `line 2: Bad configuration option: foobaroption` + `terminating, 1 bad configuration options`, **Exit 255**. Bei Optionen, die nur in dieser Build nicht einkompiliert sind (z. B. `GSSAPIAuthentication` ohne GSS, `oUnsupported`), kommt nur eine Fehlerzeile `Unsupported option` und ssh läuft weiter.
2. **Korrektur an der Aufgabenstellung:** `KbdInteractiveAuthentication` ist beim **ssh-Client** uralt (steht in readconf.c schon in V_7_4_P1; `ChallengeResponseAuthentication` ist dort die ältere Schreibweise und in 10.x nur noch ein Alias auf dasselbe Schlüsselwort). Die Umbenennung in 8.7 betraf die **sshd_config** (Server). Ab 8.9 kein Problem.
3. Erst später hinzugekommene Optionen (alle NICHT in der Liste): `KnownHostsCommand` (8.5), `RefuseConnection` (10.2). `PubkeyAcceptedAlgorithms` (8.5, vorher `PubkeyAcceptedKeyTypes`) und `SetEnv` (7.8) nicht verwenden bzw. nicht nötig.
4. **`IdentityFile none` ist ein Sonderwert** (ssh.c `load_public_identity_files`: `strcasecmp(…, "none") == 0` → Eintrag wird übersprungen; gilt in 8.9 und 10.2). Er unterdrückt die Standard-Schlüsseldateien (`~/.ssh/id_rsa, id_ecdsa, id_ecdsa_sk, id_ed25519, id_ed25519_sk` bei 10.2; mehr bei älteren), weil dann `num_identity_files != 0` ist. Versuch: `IdentitiesOnly no` + `IdentityFile none` → Anmeldung nur mit dem Agent-Schlüssel (`Offering public key … agent`), keine Dateien versucht. **Aber:** `IdentitiesOnly yes` + `IdentityFile none` → „Permission denied“ (kein Agent-Schlüssel wird angeboten, weil nichts passt).
5. **Abweichung vom Plan 4.3 (`IdentitiesOnly no`, „nur Agent“):** Ohne jedes `IdentityFile` fügt ssh die Standardschlüssel des Benutzers auf Server 1 hinzu (`ssh -G` zeigt `identityfile ~/.ssh/id_rsa …`). Die Agent-Schlüssel kommen zwar zuerst, aber falls der Agent-Schlüssel abgelehnt wird, würden Dateischlüssel von Server 1 versucht. Besser **`IdentitiesOnly yes` + `IdentityFile <Auftragsordner>/target.pub`** (der öffentliche Teil des einen Schlüssels, 0600 – bei 0644 meldet ssh „bad permissions“): ssh bietet dann nur den passenden Agent-Schlüssel an (Versuch: Agent mit anderem Schlüssel → kein Sign; mit dem passenden → Anmeldung klappt) und ruft den Agenten nie für andere Schlüssel auf. Alternative `IdentitiesOnly no` + `IdentityFile none` funktioniert auch, lässt aber alle Schlüssel des Agenten zu (unser Agent hat ohnehin nur einen).

Empfohlene Optionsliste (geprüft: `ssh -F` + `-G` + echte Anmeldung unter 10.2p1; alle Schlüsselwörter in `readconf.c` von 8.9, 9.6 und 10.2 vorhanden; GSS-Option weggelassen, weil Standard „no“ und Fehlerzeile bei Builds ohne GSS):
```
Host ssh-easy-target
  HostName <geprüft>
  Port <1-65535>
  User <geprüft>
  HostKeyAlias ssh-easy-target
  StrictHostKeyChecking yes
  UserKnownHostsFile <Auftragsordner>/known_hosts
  GlobalKnownHostsFile /dev/null
  UpdateHostKeys no
  VerifyHostKeyDNS no
  BatchMode yes
  PreferredAuthentications publickey
  PubkeyAuthentication yes
  PasswordAuthentication no
  KbdInteractiveAuthentication no
  HostbasedAuthentication no
  IdentitiesOnly yes
  IdentityFile <Auftragsordner>/target.pub
  ForwardAgent no
  ForwardX11 no
  ClearAllForwardings yes
  ProxyCommand none
  ProxyJump none
  ControlMaster no
  ControlPath none
  PermitLocalCommand no
  RequestTTY no
  LogLevel ERROR
  ConnectTimeout 10
  ServerAliveInterval 15
  ServerAliveCountMax 4
  Compression no
```
Anmerkungen
- `ProxyCommand none`/`ProxyJump none`/`ControlPath none` sind in 8.9–10.2 gültig (`parse_jump`/`ProxyCommand` kennen „none“, `ControlPath none` seit jeher). `PubkeyAuthentication yes` lässt Host-Binding (hostbound) automatisch zu; nicht auf `unbound` stellen.
- `HostKeyAlias` + Port ≠ 22: die known_hosts-Zeile lautet einfach `ssh-easy-target <typ> <schlüssel>` OHNE `[host]:port`. Versuch mit Port 2223: Anmeldung klappt. Falsche Zeile → `REMOTE HOST IDENTIFICATION HAS CHANGED`, `Host key verification failed.`, Exit 255; leere known_hosts → `No ED25519 host key is known for ssh-easy-target and you have requested strict checking.`, Exit 255 (TF4.12 belegt).
- ssh wählt die Host-Key-Algorithmen nach den in known_hosts vorhandenen Schlüsseltypen (nur `ssh-ed25519`-Zeile → nur ed25519 verhandelt); Zeilen für Server 2 mit mehreren Typen alle übernehmen. Host-Zertifikate (`@cert-authority`) nicht übernehmen (würden Cert-Algorithmen wählen und der Agent sähe ein Zertifikat als Host-Key; im Zweifel Rückfall).
- Vorabprüfung ohne Anmeldung: `ssh -F <datei> -G ssh-easy-target` (seit 6.8) liefert Exit 255 bei jedem Konfigurationsfehler → billiger Test, ob die Datei auf Server 1 akzeptiert wird; die Probe `ssh -F … ssh-easy-target true` bleibt für Erreichbarkeit/Host-Key/Agent nötig.
- Vor der ssh_config: `ssh -V` (stderr) liefert `OpenSSH_<major>.<minor>p<n>`; < 8.9 → Rückfall (F1).

Gesamtkette (Versuch, ein Lauf): `ssh -A` (echter Agent) → sshd „Server 1“ (Exec ohne PTY) → `LC_ALL=C.UTF-8 rsync -rlpt -s --no-inc-recursive --chmod=D0700 --info=progress2,name1 --from0 --files-from=… -e 'ssh -F cfg' ./ ssh-easy-target:/…/` → sshd „Server 2“: rc=0, Namen mit `-` am Anfang und Leerzeichen korrekt, Verzeichnis 0700 (`--chmod=D0700`), Datei 664.

---------------------------------------------------------------------------------------------------

## 5. Große Bäume: 300.000 Dateien / 80 GB

Versuch: 30 Verzeichnisse × 100 Unterverzeichnisse × 100 Dateien (je 1 KiB, Dateiname ~35 Zeichen), tmpfs, rsync 3.5.2 auf beiden Seiten über ssh (Server 2 = Wegwerf-sshd), warmer Cache, `-rlpt -s --chmod=D0700 --info=progress2,name0`; Speicher = höchster RSS (`/usr/bin/time -f %M`) von Sender (Server 1) und Empfänger (Server 2). Gesamtzeit ist hier ohne Netz und ohne Plattenlatenz, nur für den Vergleich.
| Fall | Gesamt | 1. Fortschritt | RSS Sender | RSS Empfänger |
|---|---|---|---|---|
| A: 30 Verzeichniseinträge, inkrementell (Standard) | 3,8 s | 0,1 s | 9 MiB | 10 MiB |
| B: 30 Verzeichniseinträge, `--no-inc-recursive` | 5,0 s | 1,25 s | 31 MiB | 28 MiB |
| C: 300.000 Einzeldateien in der Liste, inkrementell | 9,0 s | 5,3 s | 24 MiB | 10 MiB |
| D: 300.000 Einzeldateien, `--no-inc-recursive` | 10,1 s | 6,4 s | 31 MiB | 28 MiB |
| E: 30 Läufe à 10.000 Einzeldateien, `--no-inc-recursive` | 15,3 s | 0,3 s (je Lauf) | 9 MiB | 8 MiB |
Auswertung
- Speicher: rund **75–100 Byte je Listeneintrag** und Seite bei `--no-inc-recursive` (22 MiB mehr bei 300.000). Hochgerechnet (linear, nicht gemessen): 3 Mio. Einträge ≈ 300 MiB, 10 Mio. ≈ 1 GiB je Seite. **Die 80 GB selbst kosten keinen Speicher** (kein Delta bei neuen Dateien; Daten werden gestreamt); sie bestimmen nur die Dauer (Bandbreite). ssh-Rekeying (alle 1–4 GiB bzw. nach Zeit) braucht den Agenten nicht – Signatur-Budget unverändert.
- Startzeit: Liste mit `--no-inc-recursive` 1,25 s (nur Verzeichniseinträge) bis ~6 s (300.000 Einzelnamen: der Sender führt für jeden Namen `lstat` aus und legt implizite Verzeichnisse an); bei kaltem Cache und echten Platten länger. Der Fortschrittsdialog muss vor dem ersten Byte „Liste wird aufgebaut …“ zeigen (Esc muss gehen).
- **Empfehlung: KEINE Aufteilung in Teile von 10.000.** Gründe: (1) Speicher bei 300.000 Einträgen mit ~30 MiB harmlos; (2) jede Teil-Übertragung ist eine neue ssh-Verbindung mit eigener Bindung und eigener Signatur → das Budget „höchstens 2 Signaturen“ müsste auf 2 je Teil steigen (Agent weniger streng), jede Verbindung kostet im WAN ca. 0,3–1 s; im Versuch +5 s (15,3 s statt 10,1 s) schon lokal; (3) die Gegenprobe läuft ohnehin getrennt über SFTP. Aufteilen nur als Notbremse oberhalb ca. **2 Mio. Einträge** (≈ 200 MiB je Seite) – dann nach obersten Quellenverzeichnissen, nicht nach festen 10.000.
- **Lieber Verzeichnisse als Einträge übergeben, wo der Scan keine unsicheren Namen fand** (Fall B statt D: Startzeit 1,25 s statt 6,4 s, Liste in Bytes statt ~13 MB, die per SFTP erst zu Server 1 müssten). Einzelne Namen nur für Unterbäume, in denen `safeCopyName` etwas abgelehnt hat (oder dort mit `--exclude-from`=NUL-Liste `--from0` die unsicheren Namen ausnehmen – Gegenprobe prüft ohnehin). Das setzt voraus, dass der Scan und rsync dieselbe Dateimenge sehen; Dateien, die inzwischen neu hinzukamen, meldet die Gegenprobe nicht (nur Erfasstes wird geprüft) – im Ergebnis als „bei rsync zusätzlich übertragen“ zählen oder ignorieren; Entscheidung für T4.
- 300.000 Dateien ×1 KiB: Durchsatz ist nicht Speicher-, sondern Latenz-/Dateisystembegrenzt; bei WAN-RTT zählt, dass rsync die Pipeline füllt (`--no-inc-recursive` ändert das nicht).
- `--timeout=60` + `ServerAliveInterval 15` verhindern ewiges Hängen bei toter Verbindung; Esc = KILL auf Server 1 genügt sonst.

---------------------------------------------------------------------------------------------------

## 6. Abweichungen vom Plan (Zusammenfassung)

1. **`--info=name0` → `--info=progress2,name1`** (Plan 4.4/4.10): name0 liefert keinen laufenden Namen. Parser für Zahlen mit Trennern und `B`-Suffix; `LC_ALL=C.UTF-8` im festen Befehl.
2. **Oberstes Zielverzeichnis 0700 bleibt bei `-rlpt` NICHT 0700** (Plan 4.6, TF4.9): rsync setzt es sofort auf den Quellmodus. Lösung `--chmod=D0700` (belegt für 3.1.3–3.5.2); `finishDirs` muss dann ALLE Verzeichnisse auf die Originalrechte setzen. Temp-Dateien: 0600/0700 bestätigt.
3. **`IdentitiesOnly no` → `IdentitiesOnly yes` + `IdentityFile <Auftrag>/target.pub`** (Plan 4.3): sonst probiert ssh die Standardschlüssel von Server 1. `IdentityFile none` ist ein gültiger Sonderwert (nur zusammen mit `IdentitiesOnly no`).
4. **`KbdInteractiveAuthentication` ist beim Client uralt** – kein Problem ab 8.9; die Aufgabenstellung verwechselte es mit sshd_config 8.7. Fehlende/unbekannte Optionen brechen mit Exit 255 ab (belegt); Vorabprüfung `ssh -F … -G`.
5. **`-s` ist Pflicht** (Plan hat es bereits): Clients 3.1.3/3.2.3 (Ubuntu 20.04, RHEL 8/9, Debian 11) führen sonst `$()`-Teile des Zielpfads auf Server 2 aus (belegt). Nicht `--secluded-args` (erst 3.2.6).
6. **session-bind:** Bindung kommt vom ssh-Client ≥ 8.9 immer (auch ohne Zielbeschränkung, auch bei „unbound“), aber nur als „best effort“; Agent muss „keine Bindung → kein Sign“ selbst erzwingen und beide userauth-Formen (publickey / publickey-hostbound-v00 mit zusätzlichem Hostkey-Feld) prüfen; RSA-Sign-Flags 2/4 beachten; Go-`ForwardToAgent` teilt die Agent-Instanz zwischen Kanälen (je Kanal eigene Instanz verwenden).
7. **Agent-Sockets bei sshd ≥ 10.1 unter `~/.ssh/agent/`** (nicht `/tmp`): nicht beschreibbares Home → Weiterleitung scheitert → Rückfall.
8. **Große Bäume:** keine Aufteilung in 10.000er-Teile; Verzeichniseinträge statt Einzelnamen, wo der Scan sauber ist; Notbremse erst bei ~2 Mio. Einträgen.
9. **Versionsangaben in CVE-Warnungen** sind wegen Distributions-Backports unzuverlässig → nur Logzeile/Hinweis, keine Sperre.

Aufgabenvorschläge: (a) T4: Befehlstext mit `LC_ALL=C.UTF-8`, `-s`, `--chmod=D0700`, `--info=progress2,name1`, `--no-inc-recursive`, `--timeout=60`, Parser für `\r`-getrennte Zeilen; (b) T1/T4: ssh_config laut Abschnitt 4 (`IdentitiesOnly yes` + `target.pub` 0600) und `ssh -F … -G` als Vorprüfung; (c) T4: Nachlauf, der alle Verzeichnisrechte nach der Gegenprobe setzt (bottom-up); (d) T6: Parser-Tests mit den drei Ausgabeformaten (3.1.x, 3.2.4+ lokalisiert, 3.5.x mit `B`) und `\#ooo`-Namen; (e) T7: Matrix rsync 3.1.3/3.2.3 auf Server 1 gegen 3.5.2 auf Server 2 (die Quellen lassen sich mit `CFLAGS="-std=gnu99 -O1 -U_FORTIFY_SOURCE -D_FORTIFY_SOURCE=0"` bauen; mit Standard-Härtung stürzt der selbst gebaute 3.1.3 unter aktueller glibc ab – Build-Artefakt, kein Befund).

Dateien: `research/rsync-agent-forwarding.md` (diese Datei). Versuchsdaten (Wegwerf, nicht im Repo): Scratchpad `/tmp/claude-1000/s/584102565797/scratchpad/` (Programm `labgo/`, Skripte `perm/`, `scale/`, `rt/`, gebaute rsync-Versionen in `rsrc/`).
