# Enstalasyon pou pwodiksyon (Debian 13)

Gid sa a montre kijan pou w enstale NetAccess sou yon machin Debian 13 (trixie), arm64 oswa amd64, ak script ki nan `deploy/`:

| Script | Sa l enstale |
|---|---|
| `install-controller.sh` | Kontwolè a, Postgres 17 ak baz done a, an mòd **lokal** (`--tls self`) oswa **cloud** (`--tls acme`) |
| `install-gateway.sh` | Gateway la |
| `install-all-in-one.sh` | Toude sou menm machin nan (mòd **tout-an-yon**, [konsepsyon 1.5](controller-konsepsyon.md#15-mòd-enstalasyon)) |

Chak script enstale tou yon backup chak jou (seksyon [Backup](#9-backup)).

## 1. Sa w bezwen

- Debian 13, ak `sudo` (oswa yon kont root) ak entènèt pou `apt`. Script yo refize lòt sistèm.
- **Gateway:** 2 kat rezo. Youn ale sou entènèt (WAN), lòt la sou rezo WiFi a (LAN). Pa bay kat LAN nan okenn adrès nan `/etc/network/interfaces`: se gateway la ki mete adrès li.
- **Kontwolè lokal:** yon IP fiks sou rezo sit la.
- **Kontwolè cloud:** yon non domèn ki pwente sou machin nan (VPS), ak pò TCP 443 louvri sou entènèt.

## 2. Prepare pake a (sou Mac la)

```sh
make -C deploy dist ARCH=arm64   # Raspberry Pi, VM UTM sou Mac
make -C deploy dist ARCH=amd64   # PC, pifò VPS
```

Sa fè `deploy/dist/netaccess-arm64.tar.gz` (oswa `-amd64`). Li gen de binè yo, script yo, inite systemd yo ak konfig egzanp gateway la. Kopye l sou machin nan, epi louvri l:

```sh
scp deploy/dist/netaccess-arm64.tar.gz admin@192.168.1.10:
ssh admin@192.168.1.10
tar -xzf netaccess-arm64.tar.gz
cd netaccess-arm64
```

Tout kòmand ki vin apre yo kouri nan dosye sa a, sou machin nan.

## 3. Kontwolè lokal

```sh
sudo ./install-controller.sh --tls self --host 192.168.1.10
```

- `--host`: adrès gateway yo itilize pou rive sou kontwolè a. Ou ka bay plizyè `--host`. Premye a antre nan kòmand adopsyon an.
- Script la:
  1. enstale `postgresql-17`, `curl` ak `ca-certificates`;
  2. kreye itilizatè sistèm `netaccess-controller`, ak rol Postgres ki gen menm non an, ak baz done `netaccess`;
  3. ekri `/etc/netaccess/controller.json`;
  4. enstale binè a nan `/usr/local/bin`, sèvis systemd la ak backup la;
  5. demare kontwolè a, verifye `/healthz`, epi montre **anprent** (pin) sètifika a.
- Kontwolè a konekte sou Postgres atravè socket `/run/postgresql`. Postgres rekonèt itilizatè sistèm `netaccess-controller` la (otantifikasyon `peer`), kidonk pa gen modpas nan konfig la.

Kreye premye pwopriyetè a (modpas la, omwen 8 karaktè, mande de fwa):

```sh
sudo -u netaccess-controller netaccess-controller admin create -org "WiFi Delmas" -email admin@example.com
```

Toujou kouri kòmand `netaccess-controller` yo ak `sudo -u netaccess-controller`. Sinon, Postgres refize koneksyon an (`role "root" does not exist`). Pou wè anprent lan ankò:

```sh
sudo -u netaccess-controller netaccess-controller pin
```

## 4. Kontwolè nan cloud

```sh
sudo ./install-controller.sh --tls acme --host ctrl.example.com --email admin@example.com
```

- `--host` dwe yon non domèn, pa yon IP. Script la refize yon IP.
- `--email` pa obligatwa. Let's Encrypt itilize l pou l kontakte w.
- Let's Encrypt dwe ka rive sou pò 443 machin nan (defi `tls-alpn-01`). Pò 80 pa nesesè. Louvri 443 nan firewall VPS la.
- Kontwolè a mande sètifika a nan premye koneksyon an. Teste l: `curl https://ctrl.example.com/healthz`.
- Pa gen anprent: gateway yo verifye sètifika a ak otorite (CA) sistèm nan.

Apre sa, kreye premye pwopriyetè a menm jan ak mòd lokal la.

## 5. Gateway

Gade non kat rezo yo, epi enstale:

```sh
ip -br link
sudo ./install-gateway.sh --wan enp0s1 --lan enp0s2 --wan-ssh
```

- Script la:
  1. enstale `nftables`, `iproute2`, `dnsmasq-base`, `sqlite3` ak `ca-certificates`;
  2. ekri `/etc/netaccess/gateway.json` ak egzanp lan, ak kat yo ba li;
  3. enstale binè a, sèvis la ak backup la;
  4. demare gateway la.
- **SSH:** depi gateway la demare, li bloke SSH sou WAN an, eksepte si `"wan_ssh": true`. Li toujou bloke SSH sou LAN an.
  - `--wan-ssh` mete `"wan_ssh": true`.
  - Si w konekte pa SSH san `--wan-ssh`, script la kanpe anvan l chanje anyen. Konsa, ou pa pèdi koneksyon an.
  - Si w pa bezwen SSH sou WAN an, kouri script la depi konsòl machin nan.
- Gateway la kouri kòm **root**: li chaje règ nftables, li limite vitès ak `tc`, epi li lanse dnsmasq, ki sèvi DHCP sou socket raw.
- Si pake `dnsmasq` la (pa `dnsmasq-base`) enstale, script la refize: sèvis li a pran pò 53. Retire l ak `sudo apt remove dnsmasq`.
- Pou lòt paramèt yo (DHCP, `walled_garden`…), chanje `/etc/netaccess/gateway.json`, epi `sudo systemctl restart netaccess-gateway`.

Pou adopte yon kontwolè, kouri kòmand kontwolè a bay la (gade [gateway/README.md](../gateway/README.md#kontwolè)), epi `sudo systemctl restart netaccess-gateway`.

## 6. Tout-an-yon

```sh
sudo ./install-all-in-one.sh --wan enp0s1 --lan enp0s2 --wan-ssh
```

- Opsyon yo se menm ak `install-gateway.sh`.
- Script la enstale gateway la an premye, apre sa kontwolè a an mòd lokal, ak `"hosts": ["127.0.0.1"]`.
- **Pò 443 fèmen** sou WAN an ak sou LAN an, akoz firewall gateway la. Opsyon `wan_controller` la ap vini nan Etap 8. Pou kounye a, rive sou kontwolè a:
  - depi machin nan menm (`https://127.0.0.1`);
  - oswa atravè SSH: `ssh -L 8443:127.0.0.1:443 admin@<IP WAN>`, epi `https://localhost:8443` sou òdinatè w.

### Adopte gateway lokal la

Dashboard la poko la, kidonk etap sa yo itilize API a ak `curl`, sou machin nan:

1. Kreye premye pwopriyetè a:
   ```sh
   sudo -u netaccess-controller netaccess-controller admin create -org "WiFi Delmas" -email admin@example.com
   ```
2. Login. Cookie a ale nan `~/netaccess.jar`:
   ```sh
   curl -sk -c ~/netaccess.jar -H 'Content-Type: application/json' \
     -d '{"email": "admin@example.com", "password": "modpas ou"}' https://127.0.0.1/v1/login
   ```
   Modpas la rete nan istorik shell la. Efase liy lan apre (`history -d`).
3. Kreye sit la. Repons lan gen `"id"` sit la:
   ```sh
   curl -sk -b ~/netaccess.jar -H 'Content-Type: application/json' \
     -d '{"name": "Delmas 33"}' https://127.0.0.1/v1/sites
   ```
4. Ajoute gateway la, ak `id` sit la. Repons lan gen `"adopt_command"`:
   ```sh
   curl -sk -b ~/netaccess.jar -H 'Content-Type: application/json' \
     -d '{"name": "Gateway prensipal"}' https://127.0.0.1/v1/sites/<id sit la>/gateways
   ```
5. Kouri `adopt_command` la. Li sanble ak sa a:
   ```sh
   sudo netaccess-gateway adopt -controller https://127.0.0.1 -code 7KQM-2XPA -pin M3QX-7KA2-…
   sudo systemctl restart netaccess-gateway
   ```
6. Efase cookie a: `rm ~/netaccess.jar`.

## 7. Sa script yo mete sou machin nan

| Kote | Mèt, mòd | Sa l ye |
|---|---|---|
| `/usr/local/bin/netaccess-gateway`, `/usr/local/bin/netaccess-controller` | root, 755 | Binè yo |
| `/etc/netaccess/gateway.json` | root, 644 | Konfig gateway la |
| `/etc/netaccess/controller.json` | root:netaccess-controller, 640 | Konfig kontwolè a |
| `/var/lib/netaccess` | root, 750 | `gateway.db` (token kontwolè a, tikè, sesyon) ak fichye dnsmasq yo |
| `/var/lib/netaccess-controller` | netaccess-controller, 700 | Kle TLS la (`tls.key`, 600), sètifika a, kach Let's Encrypt (`acme/`) |
| Postgres | rol `netaccess-controller` | Baz done `netaccess`, sou socket `/run/postgresql` |
| `netaccess-gateway.service` | root | Gateway la |
| `netaccess-controller.service` | netaccess-controller | Kontwolè a. Li ka louvri pò 443 san root (`CAP_NET_BIND_SERVICE`). |
| `/usr/local/sbin/netaccess-backup`, `netaccess-backup.timer` | root | Backup chak jou |
| `/var/backups/netaccess` | root, 700 | Backup yo |

## 8. Mete ajou

1. Fè yon backup: `sudo systemctl start netaccess-backup`.
2. Kopye nouvo pake a sou machin nan, epi kouri menm script la **san opsyon**:
   ```sh
   sudo ./install-all-in-one.sh   # oswa install-gateway.sh, install-controller.sh
   ```

Script la ranplase binè yo ak inite systemd yo, epi l rekòmanse sèvis yo. Konfig yo, baz done yo ak kle TLS la rete. Kontwolè a aplike nouvo migrasyon yo lè l demare.

Opsyon yo sèvi sèlman pou premye enstalasyon an. Lè yon konfig deja la, script la kenbe l, epi l di sa. Pou chanje yon paramèt, chanje fichye konfig la, epi kouri script la ankò.

## 9. Backup

`netaccess-backup.timer` kouri `netaccess-backup` chak jou a 3è (ak jiska 30 minit reta o aza). Si machin nan te etenn a 3è, backup la fèt lè l limen.

Chak backup se yon dosye `/var/backups/netaccess/<dat>`, pa egzanp `2026-12-07T030512`:

| Fichye | Sa l gen ladan l | Lè |
|---|---|---|
| `netaccess.pgdump` | Baz done kontwolè a (`pg_dump --format=custom`) | Si machin nan gen kontwolè a |
| `controller-data.tar.gz` | `data_dir` kontwolè a: **kle TLS la** | Si machin nan gen kontwolè a |
| `gateway.db` | Baz done gateway la, kopye pandan l ap travay (`.backup` SQLite) | Si machin nan gen gateway la |
| `etc-netaccess.tar.gz` | `/etc/netaccess` (konfig yo) | Toujou |

- Backup ki gen plis pase 14 jou efase.
- **Kle TLS la enpòtan anpil.** Si w pèdi l, anprent kontwolè a chanje, e tout gateway yo dwe adopte ankò.
- Backup yo gen kle TLS la ak token gateway la. Kenbe yo prive.
- Fè yon backup touswit: `sudo systemctl start netaccess-backup`.
- Wè sa k pase: `systemctl list-timers netaccess-backup.timer` ak `journalctl -u netaccess-backup`.

**Kopye backup yo yon lòt kote.** Si disk la (oswa kat SD Raspberry Pi a) mouri, backup ki sou li yo mouri avè l. Pou mete yo sou yon kle USB, oswa pou kenbe yo plis jou:

```sh
sudo systemctl edit netaccess-backup.service
```

```ini
[Service]
Environment=NETACCESS_BACKUP_DIR=/mnt/usb/netaccess
Environment=NETACCESS_BACKUP_KEEP_DAYS=30
```

## 10. Retabli

Kouri kòmand yo kòm root, epi chwazi backup la:

```sh
sudo -i
cd /
b=/var/backups/netaccess/2026-12-07T030512
```

### Sou yon nouvo machin

1. Kopye dosye backup la sou machin nan, epi retabli konfig yo:
   ```sh
   tar -C / -xzf $b/etc-netaccess.tar.gz
   ```
   Si machin nan pa menm, verifye non kat rezo yo nan `/etc/netaccess/gateway.json` (`ip -br link`).
2. Kouri script enstalasyon an (seksyon 3 a 6), san opsyon. Li kenbe konfig yo, li kreye itilizatè yo ak baz done a, epi l demare sèvis yo.
3. Retabli kontwolè a ak gateway la, jan sa ekri anba a.

### Kontwolè

```sh
systemctl stop netaccess-controller
rm -rf /var/lib/netaccess-controller
tar -C / -xzf $b/controller-data.tar.gz
runuser -u postgres -- dropdb netaccess
runuser -u postgres -- createdb -O netaccess-controller netaccess
runuser -u postgres -- pg_restore --exit-on-error -d netaccess < $b/netaccess.pgdump
systemctl start netaccess-controller
runuser -u netaccess-controller -- netaccess-controller pin
```

- Anprent lan dwe menm ak anvan. Si se pa sa, kle TLS la pa t retabli, e gateway yo pa p konekte.
- Si backup la pi vye pase adopsyon yon gateway, kontwolè a pa konnen token gateway sa a, epi li reponn `401`. Gateway la pa anile: li kontinye travay epi l eseye ankò chak èdtan. Adopte l ankò (gade [gateway/README.md](../gateway/README.md#kontwolè)).

### Gateway

```sh
systemctl stop netaccess-gateway
rm -f /var/lib/netaccess/gateway.db /var/lib/netaccess/gateway.db-wal /var/lib/netaccess/gateway.db-shm
install -m 600 $b/gateway.db /var/lib/netaccess/gateway.db
systemctl start netaccess-gateway
```

- Efase `gateway.db-wal` ak `gateway.db-shm` anvan. Sinon, SQLite ta aplike yon ansyen WAL sou baz done ou retabli a, e sa ta kraze l.
- Gateway la rekonekte ak kontwolè a ak menm token an. Kontwolè a voye tikè ki manke yo (`tickets.sync`).
- Sesyon ak evènman ki te fèt apre backup la pèdi.

## 11. Pwoblèm

- **Log yo:** `journalctl -u netaccess-controller -f`, `journalctl -u netaccess-gateway -f`.
- **Yon script di yon sèvis "does not stay running":**
  - gateway: yon non kat rezo ki pa bon nan `gateway.json`, oswa yon lòt pwogram ki pran pò 53;
  - kontwolè: Postgres ki pa demare, oswa yon lòt pwogram ki pran pò 443.

  Log la di poukisa.
- **SSH koupe apre gateway la demare:** ale sou konsòl la, mete `"wan_ssh": true` nan `/etc/netaccess/gateway.json`, epi `systemctl restart netaccess-gateway`.
- **`role "root" does not exist`:** kouri kòmand lan ak `sudo -u netaccess-controller`.

## Tès script yo

```sh
make -C deploy test
```

Tès la kouri sou Mac la. Li bezwen Docker (Colima) ak entènèt, epi l pran apeprè 3 minit. Li demare yon konteynè Debian 13 ak systemd, epi l verifye:

1. `shellcheck` pa jwenn anyen nan script yo.
2. Mòd cloud:
   - script la refize yon IP ak `--tls acme`, anvan l chanje anyen;
   - Postgres, baz done a, itilizatè a, konfig la ak pèmisyon yo bon;
   - kontwolè a kouri sou 443 kòm `netaccess-controller`.
3. Tout-an-yon:
   - script la refize yon kat rezo ki pa egziste, anvan l enstale okenn pake;
   - depi yon sesyon SSH san `--wan-ssh`, script la kanpe anvan l chanje anyen;
   - san SSH, toude sèvis yo kouri, epi `/healthz` reponn atravè firewall gateway la.
4. Gateway la adopte `https://127.0.0.1` ak anprent lan, epi l parèt online.
5. Yon dezyèm enstalasyon pa chanje ni konfig yo ni anprent lan.
6. Backup, epi retablisman jan seksyon 10 di a:
   - menm konfig yo ak menm anprent lan;
   - pwopriyetè a ka login;
   - gateway la toujou adopte e online.

Se pa `make e2e`: tès sa a pa teste DHCP, DNS ak portal la. Se `make e2e` nan `gateway/` ki teste yo.
