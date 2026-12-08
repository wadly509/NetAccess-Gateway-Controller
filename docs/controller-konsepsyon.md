# NetAccess Controller: dokiman konsepsyon

> **Estati:** vèsyon 2, valide (2026-12-05). Etap 0 a 5 fèt (seksyon 7). Etap 1 revize: yon `401` pa anile gateway la ankò (2.3). Etap 2 revize: gateway la efase yon tikè fini sèlman si `valid_until` li pase tou (4.8). Etap 3 revize: kontwolè a korije `activated_at` ak lè gateway la (4.5). Etap 4 revize: portal la refize yon `POST` ki soti nan yon lòt sit (4.6).
> **Baz:** Gateway MVP a (`gateway/`, commit `59c0e7f`).

**Sa ki chanje nan vèsyon 2:**
- Tout kesyon K1 a K11 yo gen yon desizyon (seksyon 8).
- Nouvo seksyon sou mòd enstalasyon yo (1.5): kontwolè a mache an lokal ak sètifika pa l (pin), nan cloud, oswa sou menm machin ak gateway la.
- Nouvo mòd konte tan "itilizasyon" (4.6), ak bouton **Kanpe** ak kanpe otomatik.
- Dat limit tikè (4.7) ak netwayaj tikè (4.8).
- `price_htg` sou chak tikè, tab `ticket_batches` ak tab `audit_log` (5).
- Pwotokòl la, modèl Postgres la ak plan MVP a mete ajou pou tout bagay sa yo.

## Rezime

| Sijè | Desizyon |
|---|---|
| Koneksyon | Gateway la ouvri yon WebSocket TLS (`wss://`) ak kontwolè a. Kontwolè a pa janm konekte sou gateway la. |
| Enstalasyon | Menm binè a mache nan cloud (Let's Encrypt), an lokal (sètifika pa l, gateway la pin anprent li), oswa sou menm machin ak gateway la ("tout-an-yon") |
| Idantite gateway | Token bearer 256 bit. Kontwolè a sere sèlman hash li. |
| Login kliyan | Toujou lokal sou gateway la, menm lè l konekte ak kontwolè a |
| Tikè | Kontwolè a kreye yo an pakèt epi l voye yo davans bay tout gateway sit la. Valid 90 jou pa defo. |
| Mòd tan | Chak plan chwazi: **kontini** (tan an kouri depi premye login) oswa **itilizasyon** (tan an konte sèlman pandan kliyan an konekte) |
| Rapò | Outbox SQLite ak nimewo `seq`: pa gen rapò ki pèdi, pa gen doub |
| Konfli | Kontwolè a fizyone eta tikè a: premye aktivasyon, sòm done ak tan, dènye login genyen |
| Backend | Go, nan menm repo a, ak yon pake `protocol` gateway la ak kontwolè a pataje |
| Baz done | Postgres. MVP a gen yon sèl òganizasyon. |
| Dashboard | Go `html/template` + htmx, nan menm binè a |
| Trasabilite | Chak aksyon admin oswa seller ekri nan `audit_log` |

## 0. Kontèks ak prensip

Gateway MVP a mache poukont li: tikè ak sesyon nan SQLite, login lokal, limit vitès, kontaj done. Kontwolè a ajoute jesyon santral pou anpil gateway nan anpil sit.

Prensip yo:

1. **Gateway la otonòm.** Login yon kliyan pa janm tann kontwolè a. Gateway la itilize menm chemen kòd la, kit li konekte kit li pa konekte. Sèl diferans lan se kilè rapò yo rive.
2. **Se gateway la ki toujou ouvri koneksyon an.** Gateway yo dèyè CGNAT (Digicel, Natcom), san IP piblik.
3. **Tout mesaj ka repete san danje.** Rezo a ka koupe nenpòt ki lè, menm nan mitan yon mesaj.
4. **Kontwolè a pa ka kraze rezo gateway la.** Paramèt rezo yo (kat WAN/LAN, adrès LAN, DHCP, `wan_ssh`) rete lokal nan `gateway.json`. Kontwolè a jere sèlman sa ki pa ka koupe aksè a gateway la.

**Andeyò MVP a:** peman MonCash/NatCash, editè portal, AP Agent, plizyè enstans kontwolè, mizajou gateway a distans, revandè, enskripsyon piblik.

## 1. Achitekti

```
  Admin (navigatè) ──HTTPS──┐
                            ▼
                ┌───────────────────────┐        ┌──────────┐
                │ netaccess-controller  │◄──────►│ Postgres │
                │  - dashboard          │        └──────────┘
                │  - API /v1            │
                │  - hub WebSocket      │
                └───────────▲───────────┘
                            │ wss:// (se gateway la ki ouvri l)
          ┌─────────────────┼──────────────────┐
     [Gateway A]       [Gateway B]        [Gateway C]
     dèyè CGNAT        dèyè CGNAT         IP piblik
```

### 1.1 Koneksyon ki soti nan gateway la

- Gateway la ouvri `wss://<kontwolè>/v1/gateway/ws` ak header `Authorization: Bearer <token>`.
- Pò 443 ak TLS pase dèyè CGNAT, dèyè pifò firewall, e dèyè proxy ki kite WebSocket pase.
- Gateway la verifye kontwolè a de fason, selon mòd enstalasyon an (1.5):
  - **cloud:** ak CA sistèm nan (pake `ca-certificates` Debian);
  - **lokal:** ak anprent kle kontwolè a, sere nan moman adopsyon an.
- **Yon sèl koneksyon pa gateway.** Si yon dezyèm koneksyon rive ak menm token an (pa egzanp, gateway la rekonekte anvan kontwolè a wè ansyen koneksyon an mouri), kontwolè a fèmen ansyen an ak kòd `4003`.

### 1.2 Rekoneksyon otomatik

- Apre n echèk youn dèyè lòt, gateway la tann yon tan o aza ant 0 ak min(60 s, 2ⁿ s) ("full jitter").
- n retounen a 0 lè yon koneksyon rete ouvè plis pase 60 s.
- Tan o aza a anpeche tout gateway yo rekonekte an menm tan lè kontwolè a rekòmanse.
- Si kontwolè a reponn `401` (li pa konnen token an), gateway la pase an eta `token_rejected` (2.3): li kenbe token an ak tikè li yo, li kontinye aksepte login, li ekri yon avètisman nan log la, epi l eseye konekte ankò **chak èdtan**. Yon `401` pa anile gateway la.
- Se sèlman kòd fèmen `4001`, oswa `error {code: "revoked"}` sou yon koneksyon otantifye, ki fè gateway la pase an eta "anile" (2.3).

### 1.3 Detekte yon koneksyon mouri

- Gateway la voye `heartbeat` chak 30 s, e kontwolè a reponn `heartbeat.ack`. Kontwolè a ka chanje entèval la nan `welcome`.
- **Bò gateway:** si `heartbeat.ack` pa rive nan 10 s, gateway la fèmen koneksyon an epi l rekonekte.
- **Bò kontwolè:** si pa gen okenn mesaj pandan 90 s, gateway la "offline" nan dashboard la.
- Mesaj chak 30 s yo kenbe koneksyon an vivan nan CGNAT la: kèk operatè mobil efase yon koneksyon TCP ki pa itilize apre kèk minit.

### 1.4 Livrezon mesaj yo

- **Evènman gateway la** (`session.report`) antre nan yon **outbox** SQLite anvan yo soti. Gateway la efase yo sèlman lè kontwolè a konfime yo (`events.ack`), kidonk anyen pa pèdi.
- Kontwolè a sonje dènye `seq` li anrejistre pou chak gateway, e li sote sa li deja wè, kidonk pa gen doub.
- **Kontwolè → gateway:** kontwolè a voye config ak tikè yo kòm **eta ak yon nimewo revizyon** (`rev`), pa kòm kòmand. Gateway la di ki revizyon li genyen nan `hello`, epi kontwolè a voye sa ki manke. Konsa, yon gateway ki te offline 3 jou jwenn tout chanjman yo lè l retounen.

### 1.5 Mòd enstalasyon

Menm binè `netaccess-controller` la mache nan twa mòd. Sèl diferans lan se fichye konfig la.

| Mòd | Kote kontwolè a ye | TLS | Gateway yo |
|---|---|---|---|
| **Cloud** | Yon VPS, ak yon non domèn | Let's Encrypt, nan binè a (`autocert`) | Nenpòt kote ki gen entènèt. Yo verifye kontwolè a ak CA sistèm nan. |
| **Lokal** | Yon machin nan sit la, ak yon IP fiks sou rezo sit la. Li ka san entènèt. | Sètifika kontwolè a jenere pou kont li | Sou rezo sit la. Yo verifye anprent kle kontwolè a. |
| **Tout-an-yon** | Menm machin ak gateway la (pa egzanp yon Raspberry Pi 4/5) | Menm jan ak mòd lokal | Gateway lokal la konekte sou `127.0.0.1`. Lòt gateway sit la ka konekte sou WAN an. |

Egzanp konfig (`/etc/netaccess/controller.json`):

```json
{"listen": ":443", "tls": "self", "hosts": ["192.168.1.10"],
 "database_url": "postgres:///netaccess?host=/run/postgresql",
 "data_dir": "/var/lib/netaccess-controller"}
```

Nan cloud: `"tls": "acme"`, `"hosts": ["ctrl.example.com"]`, ak `"acme_email"`.

#### Sètifika pa l ak anprent (mòd lokal ak tout-an-yon)

- **Sètifika a.** Premye fwa kontwolè a demare, li kreye yon kle ECDSA P-256 nan `data_dir` (mòd 0600), ak yon sètifika li siyen pou kont li pou `hosts` yo, valid 10 an.
- **Anprent lan (pin).** Se SHA-256 kle piblik la (SubjectPublicKeyInfo), pa SHA-256 sètifika a. Konsa, kontwolè a ka renouvle sètifika a ak menm kle a san chanje anprent lan.
- **Fòma.** Dashboard la montre anprent lan an 52 karaktè base32, an 13 gwoup 4 (`M3QX-7KA2-…`).
- **Kòmand adopsyon an.** Paj **Ajoute gateway** la montre kòmand konplè a, ak anprent lan ladan l, pou kopye l:
  ```sh
  sudo netaccess-gateway adopt -controller https://192.168.1.10 -code 7KQM-2XPA -pin M3QX-7KA2-…
  ```
- **Ak `-pin`:** gateway la verifye anprent lan *anvan* l voye kòd la. Si anprent lan pa koresponn, li kanpe san l pa voye anyen, e kòd la rete valid.
- **San `-pin` (TOFU, "konfyans premye fwa").**
  1. `adopt` eseye CA sistèm nan.
  2. Si sètifika a pa soti nan yon CA piblik, li montre anprent li resevwa a epi l mande konfimasyon.
  3. Admin nan konpare l ak anprent ki sou dashboard la.
  4. Gateway la voye kòd la sèlman apre "wi".
- **Apre adopsyon an.** Gateway la sere anprent lan nan idantite l (2.1). Nan chak koneksyon, li konpare **sèlman** SHA-256 kle piblik sètifika a ak anprent ki sere a:
  - li pa verifye CA a;
  - li pa verifye non an: yon IP pa gen non pou verifye;
  - li pa verifye dat sètifika a (`NotBefore`, `NotAfter`): yon Pi san RTC ka gen yon lè ki fo pa plizyè mwa oswa plizyè ane.
- **Poukisa anprent lan pa nan kòd 8 karaktè a?** Yon anprent ki an sekirite bezwen omwen 128 bit (26 karaktè). Sa twò long pou tape, e kòmand lan kopye kanmenm.
- **Backup.** Fòk ou sove `data_dir` kontwolè a ansanm ak Postgres. Si kle a pèdi, tout gateway yo dwe adopte ankò.
- **Mòd cloud.** Pa gen anprent: Let's Encrypt chanje kle a lè l renouvle sètifika a, e sa ta kraze anprent lan.

#### Tout-an-yon

- **Pwosesis yo:** `netaccess-gateway`, `netaccess-controller`, Postgres (pake Debian 13, vèsyon 17) ak de dnsmasq gateway la.
- **Adopsyon:** gateway lokal la adopte ak `-controller https://127.0.0.1`, ak menm anprent lan.
- **Firewall:**
  - Kliyan WiFi yo pa ka rive sou kontwolè a: chèn `input_lan` gateway la aksepte sèlman 53, 5300, 67, 80 ak ping.
  - Pou admin nan rive sou dashboard la sou WAN an, gateway la bezwen yon nouvo opsyon `"wan_controller": true`. Li louvri tcp 443 sou WAN an, menm jan ak `wan_ssh`.
- **Memwa:**

  | Pwosesis | RAM (estimasyon) |
  |---|---|
  | Postgres (`shared_buffers = 32MB`, `max_connections = 20`) | 60 a 100 MB |
  | `netaccess-controller` | 20 a 40 MB |
  | `netaccess-gateway` | 15 a 30 MB |
  | dnsmasq × 2 | mwens pase 10 MB |
  | **Total pwogram NetAccess yo** | **~100 a 180 MB** |

  Sou papye, yon Pi 4 ak 1 GB ase, men nou rekòmande 2 GB oswa plis. Chif sa yo se estimasyon: etap 8 nan plan an mezire yo (7).
- **Disk:** pito yon SSD (USB 3 sou Pi 4, NVMe sou Pi 5) olye yon kat SD. Postgres ekri souvan, e yon kat SD ka domaje lè kouran an koupe.
  - Pa janm mete `synchronous_commit = off`. Kontwolè a voye `events.ack` apre commit la, kidonk commit lan dwe deja sou disk.
- **Rezo:** gateway la bezwen 2 kat Ethernet. Pi a gen yon sèl, kidonk dezyèm lan se yon adaptè USB-Ethernet.
- **Lè:**
  - Pi 5 gen yon RTC (li bezwen yon pil).
  - Pi 4 pa genyen. Pou yon Pi 4 san entènèt, itilize mòd tan "itilizasyon" (4.6).

## 2. Adopsyon ak idantite

### 2.1 Etap adopsyon yo

1. **Nan dashboard la**, admin nan ale nan Sit → **Ajoute gateway**. Kontwolè a kreye yon liy `gateways` ak `status = 'pending'`, ansanm ak yon **kòd adopsyon**:
   - 8 karaktè, nan menm alfabè ak tikè yo (`7KQM-2XPA`);
   - valid pandan 24 è, pou yon sèl itilizasyon;
   - kontwolè a sere sèlman SHA-256 kòd la.

   Paj la montre kòmand adopsyon an. An mòd lokal, kòmand lan gen `-pin` ladan l (1.5).
2. **Sou gateway la**:
   ```sh
   sudo netaccess-gateway adopt -controller https://ctrl.example.com -code 7KQM-2XPA
   sudo systemctl restart netaccess-gateway
   ```
3. **Gateway la verifye kontwolè a** (CA oswa anprent, 1.5). Apre sa, li voye `POST /v1/adopt` ak:
   - kòd la;
   - vèsyon lojisyèl li;
   - MAC WAN li;
   - hostname li.
4. **Kontwolè a verifye kòd la**: li dwe egziste, gateway la dwe toujou `pending`, e kòd la pa dwe ekspire. Apre sa, nan yon sèl tranzaksyon:
   - li jenere yon token (32 okte o aza) epi l sere SHA-256 li;
   - li mete `status = 'active'` epi l efase hash kòd la.

   Repons lan gen `gateway_id`, `token`, non sit la ak `ws_url`.
5. Gateway la sere idantite a (ak anprent lan, an mòd lokal) **nan baz done SQLite li** (`gateway.db`, tab `controller`). Konsa, si yon moun efase baz done a, gateway la pèdi idantite l tou, e fòk li adopte ankò. Pa gen risk pou nimewo `seq` ak `rev` gateway la pa koresponn ak sa kontwolè a genyen.
6. `/v1/adopt` aksepte maksimòm 5 tantativ pa minit pa IP (menm prensip ak portal la). Yon kòd 8 karaktè gen 40 bit, kidonk ak limit sa a ak 24 è, pa gen chans pou yon moun devine l.

### 2.2 Idantite: token bearer (desizyon K1)

| | **Token bearer** (chwazi) | Sètifika kliyan (mTLS) | Kle Ed25519 + defi siyen |
|---|---|---|---|
| Konpleksite | Yon header | CA prive, CSR, renouvèlman | 2 mesaj anplis nan koneksyon an |
| Dèyè yon proxy TLS | Mache | Proxy a dwe pase sètifika a | Mache |
| Anile | `status = 'revoked'` nan Postgres | Fòk nou tcheke baz done a kanmenm (CRL twò lou) | Make kle piblik la anile |
| Yon moun vòlè disk gateway la | Li gen token an | Li gen kle a | Li gen kle a |
| Yon moun vòlè baz done kontwolè a | Hash sèlman, pa itil | Sètifika piblik, pa itil | Kle piblik, pa itil |
| Ekspirasyon | Non (nou ka ajoute rotasyon pita) | Wi, fòk nou renouvle l | Non |

Ak yon TLS kòrèk, twa opsyon yo bay menm pwoteksyon kont menas nou konnen yo, e token an pi senp. Si yon jou nou bezwen plis (pa egzanp, yon kle nan yon TPM), nou ka ajoute defi siyen an san chanje rès pwotokòl la.

### 2.3 Anile yon gateway (desizyon K2)

Nan dashboard la, admin nan ale nan Gateway → **Anile**. Kontwolè a:

1. mete `status = 'revoked'` ak `revoked_at`. Li **kenbe** `token_hash`, pou l ka rekonèt gateway la lè l rekonekte;
2. si gateway la konekte, voye `error {code: "revoked"}` epi fèmen koneksyon an ak kòd `4001`;
3. si gateway la offline, kontwolè a aksepte token li nan pwochen tantativ koneksyon an, voye l menm `error` la epi fèmen koneksyon an ak kòd `4001`;
4. ekri aksyon an nan `audit_log`.

Lè gateway la aprann li anile (kòd `4001`, oswa `error {code: "revoked"}` sou yon koneksyon otantifye):

- li efase idantite l (token an);
- li efase tikè kontwolè a te voye yo e ki **poko aktive**;
- li kite sesyon aktif yo fini, paske kliyan yo te peye;
- li refize tout nouvo login, menm yon tikè "itilizasyon" ki an pòz, e portal la montre "Gateway sa a pa aktive.";
- li refize tou `tickets create` lokal: se yon nouvo adopsyon sèlman ki ka retabli l.

**Yon `401` pa anile.** Kontwolè a reponn `401` lè l pa konnen token an, pa egzanp apre yo retabli baz done l ak yon backup ki pi vye pase adopsyon an. Si `401` te anile gateway la, yon move backup ta fèmen tout rezo yo. Kidonk gateway la pase an eta `token_rejected`:

- li kenbe token an ak tikè li genyen, e li kontinye aksepte login ak tikè sa yo;
- li ekri yon avètisman nan log la, epi l eseye konekte ankò chak èdtan;
- si li rekonekte (pa egzanp, apre yo retabli liy gateway la), li retounen nòmal.

Se poutèt sa kontwolè a kenbe `token_hash` apre anile: pou l voye `4001` olye de `401`, fòk li rekonèt token an.

**Limit:** yon gateway yo vòlè e ki pa janm konekte ankò p ap janm konnen li anile. Li ka kontinye aksepte tikè li te deja genyen jiska `valid_until` yo (4.7).

### 2.4 Ranplase yon gateway

Anile ansyen an, epi ajoute yon nouvo nan menm sit la. Tikè yo se pou sit la, pa pou gateway la (4.2), kidonk nouvo gateway la resevwa tout tikè ki toujou valid yo nan premye `tickets.sync` li (4.8).

### 2.5 Mòd poukont li ak tikè lokal (desizyon K11)

Yon gateway ki pa adopte (pa gen idantite) mache egzakteman jan MVP a mache jodi a, ak `tickets create` lokal.

Lè l adopte:

- `adopt` montre konbyen tikè lokal ki genyen, epi l **efase** yo ansanm ak sesyon yo. Pa gen gateway an pwodiksyon jodi a, kidonk pa gen anyen pou enpòte.
- `tickets create` lokal refize, paske kontwolè a vin sèl sous tikè yo. Si gen de sous, yo ta ka kreye menm kòd la.

## 3. Pwotokòl

### 3.1 Anvlòp

Chak mesaj WebSocket se yon tèks JSON:

```json
{"type": "heartbeat", "data": {}}
```

- `type`: non mesaj la. `data`: chan mesaj la.
- Dat yo an RFC 3339 UTC (`"2026-12-05T14:03:00Z"`). Kantite okte ak segonn yo se nonm antye.
- Yon chan ki pa konnen: resevwa a ignore l. Konsa nou ka ajoute chan san kraze ansyen vèsyon yo.
- Yon `type` ki pa konnen: resevwa a reponn `error {code: "unknown_type"}`, men li pa fèmen koneksyon an.
- Vèsyon pwotokòl la nan `hello`. Yon mesaj pa ka depase 1 MiB.

### 3.2 Lis mesaj yo

G = gateway, K = kontwolè.

| Mesaj | Direksyon | Lè | Repons / ack |
|---|---|---|---|
| `hello` | G → K | Premye mesaj apre koneksyon an | `welcome` |
| `welcome` | K → G | Repons pou `hello` | — |
| `heartbeat` | G → K | Chak 30 s | `heartbeat.ack` |
| `heartbeat.ack` | K → G | Repons pou `heartbeat` | — |
| `config.push` | K → G | Apre `welcome` si `config_rev` gateway la pa pa sit la, epi chak fwa config sit la oswa plan yo chanje | `config.ack` |
| `config.ack` | G → K | Apre gateway la aplike config la (oswa refize l) | — |
| `tickets.sync` | K → G | Apre `welcome` si tikè gateway la an reta, epi chak fwa tikè sit la chanje | `tickets.ack` |
| `tickets.ack` | G → K | Apre gateway la sere tikè yo | — |
| `session.report` | G → K | Chak fwa yon sesyon kòmanse oswa fini (atravè outbox la) | `events.ack` |
| `usage.report` | G → K | Chak 60 s, epi touswit apre outbox la vid lè gateway la rekonekte | — |
| `events.ack` | K → G | Apre kontwolè a sere evènman yo | — |
| `error` | toude | Mesaj ki pa valid, gateway anile | — |

`usage.report` pa gen ack paske li se yon foto total yo: pwochen rapò a ranplase l. Total final chak sesyon nan `session.report` `end` la, ki pase nan outbox la.

### 3.3 Chan chak mesaj

#### `hello` (G → K)

```json
{"type": "hello", "data": {
  "protocol": 1,
  "version": "0.2.0",
  "time": "2026-12-05T14:03:00Z",
  "uptime_s": 86400,
  "config_rev": 12,
  "tickets_rev": 4031
}}
```

| Chan | Sans |
|---|---|
| `protocol` | Vèsyon pwotokòl la. Si kontwolè a pa sipòte l, li fèmen ak `4002`. |
| `version` | Vèsyon lojisyèl gateway la |
| `time` | Lè gateway la. Kontwolè a kalkile diferans lè a (`clock_skew_ms`). |
| `config_rev` | Dènye revizyon config gateway la aplike (0 = okenn) |
| `tickets_rev` | Dènye revizyon tikè gateway la sere (0 = okenn, kidonk premye senkronizasyon, 4.8) |

Pa gen `gateway_id`: token an idantifye gateway la deja.

#### `welcome` (K → G)

```json
{"type": "welcome", "data": {
  "gateway_id": "0193a5c2-7d1e-7b3a-9f00-1c2d3e4f5a6b",
  "server_time": "2026-12-05T14:03:00.120Z",
  "heartbeat_s": 30,
  "last_event_seq": 5120
}}
```

`last_event_seq` se dènye `seq` kontwolè a anrejistre. Gateway la efase outbox la jiska nimewo sa a, epi l voye rès la an lòd.

#### `heartbeat` (G → K) ak `heartbeat.ack` (K → G)

```json
{"type": "heartbeat", "data": {
  "time": "2026-12-05T14:03:30Z",
  "uptime_s": 86430,
  "active_sessions": 14,
  "load1": 0.21,
  "mem_free_mb": 612,
  "disk_free_mb": 5120,
  "wan_rx_bytes": 123456789,
  "wan_tx_bytes": 23456789
}}
```

```json
{"type": "heartbeat.ack", "data": {"server_time": "2026-12-05T14:03:30.080Z"}}
```

Kontwolè a sere dènye `heartbeat` la pou dashboard la. Li pa kenbe istwa heartbeat yo.

#### `config.push` (K → G)

```json
{"type": "config.push", "data": {
  "rev": 13,
  "site_name": "WiFi Delmas 33",
  "walled_garden": ["pay.example.com", "wikipedia.org"],
  "block_tethering": true,
  "plans": [
    {"id": "0193a5c2-0000-7000-8000-000000000001", "name": "1 è", "time_mode": "continuous",
     "minutes": 60, "idle_pause_minutes": 0, "idle_threshold_kb_per_min": 20,
     "data_mb": 0, "down_kbps": 2048, "up_kbps": 512, "price_htg": 25},
    {"id": "0193a5c2-0000-7000-8000-000000000002", "name": "3 è itilizasyon", "time_mode": "usage",
     "minutes": 180, "idle_pause_minutes": 5, "idle_threshold_kb_per_min": 20,
     "data_mb": 0, "down_kbps": 2048, "up_kbps": 512, "price_htg": 60}
  ]
}}
```

- Se yon **eta konplè**, pa yon diferans: gateway la ranplase tout config kontwolè a te voye anvan.
- `plans` la pou portal la ka montre plan ak pri yo (pita). Sou gateway la, limit yon tikè pa soti nan plan an: chak tikè pote pwòp limit li ak pwòp mòd tan li (`tickets.sync`).
- `time_mode`: `continuous` (kontini) oswa `usage` (itilizasyon), gade 4.6.
- Kontwolè a voye l apre `welcome` si `config_rev` nan `hello` a pa menm ak pa sit la, menm si gateway la an avans (apre yo retabli yon backup): se yon eta konplè.
- Gateway la:
  1. valide config la (menm règ domèn ak API a, nan pake `protocol` la);
  2. aplike sèlman sa ki chanje, **san koupe sesyon aktif yo**:
     - `walled_garden`: li ekri konfig dnsmasq captive la, `dnsmasq --test` verifye l, epi gateway la rekòmanse sèlman rezolvè captive la. Kliyan ki konekte yo itilize lòt dnsmasq la. Si yon domèn soti nan lis la, gateway la vide set nftables `walled_garden` la, pou domèn nan sispann mache touswit;
     - `block_tethering`: li ranplase règ chèn `from_client` la sèlman, nan yon tranzaksyon nftables. Set kliyan otorize yo ak kontè yo pa chanje;
  3. sere l nan SQLite (tab `config` ak `controller.config_rev`);
  4. reponn `config.ack`.

  Si yon etap echwe, gateway la remete ansyen config la (sèlman etap ki te reyisi yo), li pa sere nouvo a, epi l reponn `ok: false` ak rezon an. Koneksyon an kontinye.
- `walled_garden` ak `block_tethering` kontwolè a ranplase sa ki nan fichye config gateway la (`gateway.json`). Gateway la kenbe dènye config li resevwa a, e li aplike l lè l rekòmanse, menm san kontwolè. Yon nouvo adopsyon efase l.

#### `config.ack` (G → K)

```json
{"type": "config.ack", "data": {"rev": 13, "ok": true}}
```

```json
{"type": "config.ack", "data": {"rev": 13, "ok": false, "error": "walled_garden: invalid domain \"exa mple.org\""}}
```

#### `tickets.sync` (K → G)

```json
{"type": "tickets.sync", "data": {
  "from_rev": 4031,
  "to_rev": 5031,
  "more": true,
  "tickets": [
    {"code": "KLTCSWDC", "time_mode": "usage", "minutes": 180, "idle_pause_minutes": 5,
     "idle_threshold_kb_per_min": 20, "data_mb": 0, "down_kbps": 2048, "up_kbps": 512,
     "valid_until": "2027-03-05T14:00:00Z",
     "revoked": false, "activated_at": null,
     "bytes_elsewhere": 0, "seconds_elsewhere": 0, "replaced_at": null}
  ]
}}
```

| Chan | Sans |
|---|---|
| `from_rev`, `to_rev` | Tikè ki gen `from_rev` < `rev` ≤ `to_rev` |
| `more` | Gen yon lòt paj apre sa a (maksimòm 1000 tikè pa mesaj) |
| `code`, `time_mode`, `minutes`, `idle_pause_minutes`, `idle_threshold_kb_per_min`, `data_mb`, `down_kbps`, `up_kbps`, `valid_until` | Yo pa janm chanje apre kreyasyon tikè a |
| `revoked` | Tikè a anile (ranbousman, erè). Gateway la fini sesyon an epi l refize kòd la. |
| `activated_at` | Premye login sou **nenpòt** gateway nan sit la |
| `bytes_elsewhere` | Done tikè a itilize sou **lòt** gateway yo |
| `seconds_elsewhere` | Tan tikè a konte sou **lòt** gateway yo |
| `replaced_at` | Lè dènye login sou yon lòt gateway te fèt. Si sesyon gateway sa a te kòmanse anvan, li fini l. |

Kat dènye chan yo diferan pou chak gateway (4.4). Kontwolè a kalkile yo nan moman l ap voye mesaj la.

`price_htg` pa nan mesaj la: gateway la pa bezwen pri tikè a.

#### `tickets.ack` (G → K)

```json
{"type": "tickets.ack", "data": {"rev": 5031}}
```

Kontwolè a voye paj swivan an sèlman apre ack paj anvan an.

#### `session.report` (G → K, atravè outbox la)

```json
{"type": "session.report", "data": {
  "seq": 5121,
  "event": "end",
  "session": {
    "id": "6f1c2e9a-4b7d-4e2f-9a31-0c5d8e7f6a1b",
    "ticket_code": "KLTCSWDC",
    "mac": "52:54:00:00:0a:02",
    "ip": "10.10.0.144",
    "started_at": "2026-12-05T13:00:02Z",
    "ended_at": "2026-12-05T13:41:10Z",
    "end_reason": "paused",
    "seconds": 2468,
    "bytes_up": 1048576,
    "bytes_down": 52428800
  }
}}
```

| Chan | Sans |
|---|---|
| `seq` | Nimewo evènman an nan outbox gateway la (3.5) |
| `event` | `start` oswa `end` |
| `session.id` | UUID gateway la jenere (128 bit o aza), kidonk de gateway pa ka bay menm ID a |
| `end_reason` | `expired`, `quota`, `replaced`, `revoked`, `paused` (bouton Kanpe), `idle` (kanpe otomatik) |
| `seconds` | Tan sesyon an te konekte, mezire ak revèy monotonik gateway la (4.6) |
| `bytes_up`, `bytes_down` | Total depi sesyon an kòmanse, pa yon diferans |

#### `usage.report` (G → K)

```json
{"type": "usage.report", "data": {
  "time": "2026-12-05T14:04:00Z",
  "sessions": [
    {"id": "6f1c2e9a-4b7d-4e2f-9a31-0c5d8e7f6a1b", "seconds": 2400, "bytes_up": 1048576, "bytes_down": 52428800}
  ]
}}
```

- Chak chif se total yon sesyon aktif depi li kòmanse.
- Kontwolè a kalkile diferans lan ak dènye total li te genyen:
  - li ajoute diferans okte yo nan `usage` pou è kounye a;
  - li mete ajou `bytes_used` ak `seconds_used` tikè a.
- Si nouvo total la pa pi gwo, kontwolè a pa fè anyen. Kidonk yon rapò ki repete pa gen danje.
- Kontwolè a ignore yon sesyon li poko konnen (si `start` li poko rive). Pwochen rapò a ap pote l ankò.

#### `events.ack` (K → G)

```json
{"type": "events.ack", "data": {"upto": 5121}}
```

Ack sa a konfime tout evènman ki gen `seq` ≤ `upto`. Kontwolè a voye l chak 100 evènman, oswa chak segonn si gen evènman ki poko konfime.

#### `error` (toude direksyon)

```json
{"type": "error", "data": {"code": "revoked", "message": "gateway revoked", "about": "hello"}}
```

Kòd yo se `revoked`, `unknown_type`, `bad_message` ak `unsupported_protocol`.

#### Kòd fèmen WebSocket

| Kòd | Sans | Sa gateway la fè |
|---|---|---|
| 1000, 1001 | Fèmen nòmal (kontwolè a ap rekòmanse) | Rekonekte ak backoff |
| 4001 | Gateway la anile | Pase an eta "anile" (2.3). Yon `401` HTTP anvan WebSocket la ouvri pa anile: se eta `token_rejected` la (2.3). |
| 4002 | Vèsyon pwotokòl la pa sipòte | Ekri l nan log, eseye chak è |
| 4003 | Yon lòt koneksyon ak menm token an pran plas li | Rekonekte ak backoff. Si sa rive souvan, sa vle di de machin gen menm token (disk klone), e dashboard la montre yon alèt. |

### 3.4 Sekans yon koneksyon

```
Gateway                                          Kontwolè
   │── GET /v1/gateway/ws (Bearer token) ───────────►│  verifye hash token an
   │◄─────────────────── 101 Switching Protocols ────│
   │── hello {config_rev:12, tickets_rev:4031} ─────►│
   │◄─ welcome {last_event_seq:5120} ────────────────│
   │── session.report {seq:5121} ───────────────────►│  outbox la, an lòd
   │── session.report {seq:5122} ───────────────────►│
   │◄─ events.ack {upto:5122} ───────────────────────│
   │── usage.report ────────────────────────────────►│
   │◄─ config.push {rev:13} ─────────────────────────│
   │── config.ack {rev:13, ok:true} ────────────────►│
   │◄─ tickets.sync {4031→5031, more:true} ──────────│
   │── tickets.ack {rev:5031} ──────────────────────►│
   │◄─ tickets.sync {5031→5400, more:false} ─────────│
   │── tickets.ack {rev:5400} ──────────────────────►│
   │── heartbeat ───────────────────────────────────►│  chak 30 s
   │◄─ heartbeat.ack ────────────────────────────────│
```

### 3.5 Outbox gateway la

Nouvo tab SQLite:

```sql
CREATE TABLE outbox (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	type       TEXT NOT NULL,
	data       TEXT NOT NULL, -- JSON
	created_at INTEGER NOT NULL
);
```

- `StartSession` ak `EndSession` ekri nan outbox la **nan menm tranzaksyon an** ak sesyon an. Si kouran an koupe, swa toude chanjman yo fèt, swa okenn pa fèt.
- **`AUTOINCREMENT` obligatwa.** San li, SQLite ka reitilize yon nimewo lè outbox la vid, e kontwolè a ta kwè se yon doub.
- Gateway la ekri nan outbox la sèlman lè l adopte e li pa anile: yon gateway poukont li (2.5) pa gen kontwolè pou resevwa evènman yo. `adopt` vide outbox la.
- Apre `welcome`, gateway la voye evènman yo an lòd, jiska 1000 san ack. Li tcheke outbox la chak segonn pou nouvo evènman.
- **Bò kontwolè**, chak evènman trete nan yon tranzaksyon Postgres ki bloke liy gateway la (`FOR UPDATE`):
  - si `seq` ≤ `gateways.last_event_seq`, li sote evènman an;
  - sinon, li aplike evènman an epi l mete `last_event_seq = seq`.
  - Yon evènman kontwolè a pa ka aplike (tikè yon lòt sit, chan ki pa valid, sesyon yon lòt gateway) ekri nan log la epi l sote, men `last_event_seq` avanse kanmenm. Si kontwolè a te refize l, outbox gateway la ta bloke pou toujou.
- **Baz done gateway la retounen nan yon ansyen backup.** Si `welcome.last_event_seq` pi gran pase dènye `seq` gateway la te janm bay, gateway la avanse kontè li a. Konsa nouvo evènman yo pa sote.
- **Kapasite:** gen 2 evènman pa sesyon, kidonk 1000 sesyon pa jou bay 2000 liy pa jou. Yon gateway ka rete offline plizyè mwa.

## 4. Mòd offline, tikè ak konfli

### 4.1 Prensip

- Kontwolè a voye tout tikè ki toujou valid nan yon sit bay chak gateway sit la, davans, depi li kreye yo.
- Login toujou fèt lokalman, jan sa ye jodi a. Gateway la pa mande kontwolè a pèmisyon, menm lè l konekte.
- Gateway la kenbe tikè yo, sesyon yo, dènye config la ak outbox la. Si l rekòmanse san entènèt, li kontinye ak sa l genyen.
- Lè gateway la rekonekte, li vide outbox la bay kontwolè a, e kontwolè a voye config ak tikè ki chanje yo. Pa gen yon "mòd offline" apa nan kòd la.

### 4.2 Yon tikè se pou yon sit (desizyon K3)

Yon tikè valid sou tout gateway yon sit, men pa sou lòt sit òganizasyon an. Pifò sit ap gen yon sèl gateway, kidonk pou yo, konfli ant gateway pa posib. Konfli kapab rive sèlman nan yon sit ki gen plizyè gateway.

### 4.3 Konfli posib ak solisyon

| Ka | Sa ki rive | Solisyon |
|---|---|---|
| Menm tikè a sou 2 gateway nan menm sit la pandan youn oswa toude offline | Toude bay aksè, e chak konte pwòp tan ak done li | Lè rapò yo rive, kontwolè a fizyone eta tikè a (4.4) epi l voye l bay toude. Gateway ki gen sesyon ki pi ansyen an fini l (`replaced`), menm jan ak règ "yon aparèy pa tikè" ki la deja. |
| Kontwolè a anile yon tikè pandan gateway la offline | Gateway la kontinye aksepte l | Lè gateway la rekonekte, `tickets.sync` pote `revoked: true`, e sesyon an fini (`revoked`). |
| Config la chanje pandan gateway la offline | Gateway la kenbe ansyen config la | Lè l rekonekte, li resevwa `config.push` ak dènye `rev` la. |
| Kontwolè a kreye tikè pandan gateway la offline | Gateway la pa konnen yo, e kliyan an wè "Kòd sa a pa bon." | Pa gen solisyon offline. Se pou sa kontwolè a voye tikè yo **davans**. Dashboard la montre si chak gateway gen dènye tikè yo (`tickets_rev`): pa vann tikè yon gateway poko resevwa. |
| Kouran an koupe nan mitan yon sesyon | Sesyon an rete "aktif" nan SQLite | Sa deja jere: `Restore()` reaktive sesyon an oswa fini l. Outbox la pa pèdi anyen. |
| Lè gateway la pa bon | Tikè "kontini" yo ekspire twò bonè oswa twò ta | Gade 4.5. |

### 4.4 Règ fizyon tikè yo (desizyon K4: dènye login genyen)

Apre chak `session.report` ak `usage.report`, kontwolè a kalkile eta global tikè a:

- **Aktivasyon:** `activated_at` se premye `started_at` sou nenpòt gateway. Tan an kòmanse ak premye login, kèlkeswa gateway la.
- **Done:** `bytes_used` se sòm `bytes_up + bytes_down` tout sesyon tikè a, sou tout gateway yo.
- **Tan:** `seconds_used` se sòm `seconds` tout sesyon tikè a, sou tout gateway yo. Sa sèvi pou mòd itilizasyon an (4.6).
- **Dènye login genyen:** sesyon ki gen `started_at` ki pi resan an kenbe tikè a, e lòt yo fini ak `replaced`.

Si tikè a gen sesyon sou plis pase yon gateway, kontwolè a ogmante `rev` li. Konsa chak gateway resevwa l nan `tickets.sync`, epi l aplike kat chan sa yo:

- `activated_at` global: gateway la pran min(lokal, global).
- `bytes_elsewhere`: gateway la tcheke `bytes_used + bytes_elsewhere` kont limit done a.
- `seconds_elsewhere`: an mòd itilizasyon, gateway la tcheke `seconds_used + seconds_elsewhere` kont `minutes × 60`.
- `replaced_at`: si pwòp sesyon gateway la te kòmanse anvan, li fini l.

Yon tikè ki itilize sou yon sèl gateway pa voye okenn `tickets.sync` anplis, kidonk pa gen trafik pou granmesi.

**Kijan kontwolè a kalkile chan sa yo:**

- `bytes_used` ak `seconds_used` se total k ap monte. Chak rapò ajoute diferans ant nouvo total sesyon an ak dènye total kontwolè a te genyen pou li. Kontwolè a pa rekalkile sòm nan, kidonk retansyon an (5) pa chanje yo.
- `bytes_elsewhere`, `seconds_elsewhere` ak `replaced_at` kalkile pou chak gateway lè `tickets.sync` la ap prepare: sòm sesyon tikè a sou **lòt** gateway yo, ak dènye `started_at` yo. Konsa yon gateway pa janm konte pwòp done l de fwa.
- Pandan yon tikè gen sesyon sou plis pase yon gateway, chak rapò sou li (kòmanse, fini, `usage.report` chak minit) ba l yon nouvo `rev`. Tikè sa yo ra, kidonk sa pa fè anpil trafik.
- **Limit jiska Etap 6:** gateway la sere `replaced_at`, men li poko fini pwòp sesyon l avè l.

**Pi gwo pèt posib:** pandan 2 gateway offline, yon tikè ka bay jiska 2 fwa tan l ak done l (3 fwa ak 3 gateway). Sa sispann lè toude rekonekte. Sa mande yon sit ki gen plizyè gateway, toude offline, ak yon kòd yo pataje, kidonk li ra.

Nou chwazi "dènye login genyen" paske se menm règ ak sa gateway la fè lokalman: yon telefòn ki chanje MAC aleyatwa li dwe ka rekonekte.

### 4.5 Lè gateway la

Mòd **kontini** an depann de lè gateway la (`activated_at + minutes`).

- **Machin san RTC.** Kèk machin, tankou Raspberry Pi 4, pa gen RTC ak pil. Apre yon koupi kouran, lè a retounen sou dènye lè `systemd-timesyncd` te sere, epi l rete la jiskaske NTP mache. San entènèt (pa egzanp, yon sit an mòd lokal), NTP pa janm mache.
- **Rezilta a.** Si yon kliyan konekte pandan lè a an reta, epi apre sa lè a sote pou pi devan, tikè a ka parèt ekspire twò bonè.
- **Sa kontwolè a fè.** Li kalkile `clock_skew_ms` (lè gateway la mwens lè kontwolè a) ak `time` ki nan `hello` ak chak `heartbeat`. Dashboard la montre yon alèt si diferans lan depase 1 minit. Kontwolè a kenbe lè gateway la (`started_at`) jan li ye, ansanm ak `received_at` pa l.
- **Sit ak plizyè gateway.** San koreksyon, yon gateway an reta ta voye yon `activated_at` nan pase bay kontwolè a, e tout gateway sit la ta kwè yon tikè kontini ekspire. Kidonk, lè kontwolè a resevwa premye rapò yon sesyon, li kalkile kòmansman sesyon an dapre pwòp lè pa l:
  - `started_at` gateway la mwens dènye `clock_skew_ms` li (`hello` oswa `heartbeat`);
  - li mete rezilta a nan limit [`tickets.created_at`, `received_at`]: yon tikè pa ka aktive anvan li egziste, ni apre rapò a rive;
  - `activated_at` tikè a se pi piti valè sa a sou tout sesyon li yo. `sessions.started_at` kenbe lè gateway la.
- **Limit koreksyon an.** Li sèvi ak dènye `clock_skew_ms` la, pa sa ki te la lè sesyon an te kòmanse. Si lè gateway la chanje pandan l offline (NTP retounen), yon rapò ki rive pita ka gen yon koreksyon ki pa bon. Limit [`created_at`, `received_at`] la anpeche pi gwo erè yo. `replaced_at` (4.4) toujou soti nan lè gateway yo: Etap 6 ap regle sa.

**Solisyon (desizyon K5):** mòd **itilizasyon** an (4.6) pa depann de lè a. Pou yon sit san entènèt sou yon machin san RTC, sèvi ak plan an mòd itilizasyon, oswa ak materyèl ki gen RTC (Pi 5 ak pil).

### 4.6 Mòd konte tan: kontini ak itilizasyon (desizyon K5)

Chak plan chwazi yon mòd (`plans.time_mode`). Kontwolè a kopye l sou chak tikè lè l kreye l.

| | **Kontini** (`continuous`) | **Itilizasyon** (`usage`) |
|---|---|---|
| Tan an kòmanse | Lè kliyan an klike **Konekte** (premye login) | Lè kliyan an klike **Konekte** (premye login) |
| Tan an kouri | Tout tan, menm si kliyan an dekonekte | Sèlman pandan yon sesyon aktif |
| Tikè a fini | `activated_at + minutes` | `seconds_used + seconds_elsewhere ≥ minutes × 60` |
| Bouton **Kanpe** sou portal la | Non | Wi |
| Kanpe otomatik | Non | Apre `idle_pause_minutes` san trafik (5 pa defo, 0 = janm) |
| Depann de lè gateway la (RTC) | Wi | Non |

Mòd kontini an se sa gateway la fè jodi a.

#### Kijan gateway la konte tan an

- Nan chak `Tick` (chak 10 s), pou chak sesyon aktif, gateway la ajoute tan ki pase depi dènye `Tick` la nan `sessions.seconds` ak `tickets.seconds_used`, epi l sere yo nan SQLite.
- Li mezire tan sa a ak revèy monotonik Go a (`time.Since`), pa ak lè sistèm nan. Si lè a sote (NTP, koupi kouran), sa pa chanje anyen.
- Lè yon sesyon fini (Kanpe, kanpe otomatik, oswa nenpòt lòt rezon), gateway la konte tou segonn ki pase depi dènye `Tick` la.
- Lè gateway la kanpe nòmalman (`systemctl stop`, rekòmansman), li fè yon dènye `Tick` pou l sere tan ak done ki konte depi `Tick` anvan an. Apre yon koupi kouran, li ka pèdi jiska 10 s.
- **Tan pandan gateway la etenn pa konte:** apre yon rekòmansman, gateway la rekòmanse konte depi `Restore()`. Se sa ki rezoud pwoblèm RTC a natirèlman.
- Gateway la konte `seconds` pou sesyon nan toude mòd yo (pou estatistik), men se sèlman mòd itilizasyon an ki itilize l pou fini tikè a.

#### Bouton Kanpe

- An mòd itilizasyon, paj "Ou konekte" a montre tan ki rete a ak yon bouton **Kanpe**.
- Bouton an voye `POST /pause`. Gateway la fini sesyon an ak `end_reason = "paused"` (li retire aparèy la nan firewall la), epi l sere tan an.
- Paj la montre "Tan ki rete: 37 minit. Antre kòd ou ankò pou w kontinye." ak fòm login nan. Se repons `POST /pause` la menm ki montre paj sa a, kidonk tan ki rete a parèt menm si navigatè a pa kenbe cookie.
- Si tikè a pa ka louvri yon lòt sesyon (pa egzanp, `valid_until` li pase pandan sesyon an, 4.7), paj la di poukisa ("Tikè sa a pa valid ankò."), san bouton **Kontinye** e san cookie.
- Kliyan an rekonekte ak menm kòd la, sou menm gateway la oswa sou yon lòt gateway nan sit la.

**Amelyorasyon pou Etap 4 (a): bouton Kontinye.**
- Lè kliyan an klike **Kanpe**, portal la sere kòd la nan yon cookie (`HttpOnly`, `SameSite=Lax`, jiska `valid_until` tikè a).
- Paj la montre yon bouton **Kontinye** ki rekonekte ak kòd sa a, san kliyan an pa bezwen tape l ankò. Fòm kòd la rete anba l.
  - Bouton an voye `POST /continue`, e gateway la li kòd la nan cookie a (non an: `code`). Sa konte kòm yon tantativ login, menm jan ak fòm nan.
  - `GET /` montre menm paj la (tan ki rete ak **Kontinye**) toutotan cookie a la e tikè a ka louvri yon sesyon.
- **Pwoteksyon kont lòt sit (Etap 4 revize).** Portal la refize (`403`) yon `POST` sou `/login`, `/continue` oswa `/pause` si header `Origin` li (oswa `Referer` li, si pa gen `Origin`) pa `http://<lan_ip>`. Konsa yon paj yon lòt sit pa ka konekte, kanpe oswa rekonekte yon kliyan. Navigatè yo voye `Origin` sou yon fòm `POST`; yon demann san okenn nan de header yo refize tou.
- **Limit 1:** portal la an HTTP, kidonk cookie a pase an klè sou WiFi a. Sa pa chanje anyen parapò ak jodi a, paske kòd la deja pase an klè nan fòm login nan.
- **Limit 2:** sou kèk telefòn, mini-navigatè portal la efase cookie yo lè l fèmen. Lè sa a, fòm kòd la sèvi kòm rezèv.

#### Kanpe otomatik

- Si yon sesyon pa gen okenn trafik (0 okte nan toude direksyon, dapre kontè nftables yo) pandan `idle_pause_minutes`, gateway la fini l ak `end_reason = "idle"`.
- Minit san trafik sa yo **konte**: kliyan an pèdi maksimòm `idle_pause_minutes`. Règ sa a senp e fasil pou eksplike, e plan an ka mete yon valè pi piti.
- Yon telefòn ki toujou sou WiFi a voye ti trafik an awyè, kidonk li ka pa janm kanpe otomatikman. Sa nòmal, paske li konekte. Kanpe otomatik la la sitou pou yon kliyan ki kite zòn nan san l pa klike **Kanpe**.
- `idle_pause_minutes = 0` dezaktive kanpe otomatik.

**Amelyorasyon pou Etap 4 (b): limit trafik.**
- Kanpe otomatik la pa tann 0 okte ankò. Yon minit konte kòm "san trafik" lè sesyon an fè mwens pase `plans.idle_threshold_kb_per_min` KB nan minit sa a (toude direksyon ansanm). Valè pa defo a se 20. Ak 0, se sèlman yon minit san okenn okte ki konte.
- Sesyon an kanpe apre `idle_pause_minutes` minit konsa youn dèyè lòt. Konsa, yon telefòn nan pòch, ki voye sèlman ti trafik an awyè, kanpe tou.
- **Kijan gateway la mezire yon minit.** Premye minit lan kòmanse ak login nan (oswa `Restore()`). Yon minit fini nan premye `Tick` ki vini 60 s oswa plis apre l kòmanse, kidonk li dire 60 a 70 s. Pwochen minit lan kòmanse la. Ak `idle_pause_minutes = 1`, sesyon an kanpe ant 60 ak 70 s.
- Se sèlman mòd itilizasyon an ki kanpe otomatikman.
- **Done yo deja la depi Etap 2:**
  - migrasyon `0003` ajoute `plans.idle_threshold_kb_per_min` (`integer NOT NULL DEFAULT 20`) epi l kopye l sou `tickets`;
  - chan `idle_threshold_kb_per_min` la nan tikè `tickets.sync` yo, e gateway la sere l. Li nan plan `config.push` yo tou depi Etap 5;
  - se Etap 4 ki itilize l pou kanpe otomatik la.

#### Plizyè gateway

Kontwolè a fè sòm `seconds` tout sesyon yo sou tout gateway yo, menm jan ak okte yo (4.4). Kidonk yon kliyan ki itilize 1 è sou gateway A, epi ki kontinye sou gateway B, gen 1 è mwens sou B.

### 4.7 Dat limit tikè (desizyon K10)

- Chak tikè gen yon `valid_until`. Pa defo, se 90 jou apre kreyasyon an. Admin nan ka chwazi yon lòt dat lè l kreye yon pakèt.
- Règ yo:

  | Eta tikè a | Apre `valid_until` |
  |---|---|
  | Poko aktive | Login refize |
  | Kontini, deja aktive | Li kontinye jiska `activated_at + minutes`, menm si sa depase `valid_until`: kliyan an te kòmanse anvan dat limit lan |
  | Itilizasyon | Pa gen nouvo sesyon (ni premye login, ni rekoneksyon apre Kanpe). Yon sesyon ki deja aktif kontinye jiska limit li. San règ sa a, yon tikè an pòz ta rete valid pou tout tan. |

- Portal la montre "Tikè sa a pa valid ankò."
- Tikè lokal yon gateway ki pa adopte (2.5) pa gen `valid_until`.
- Règ sa a depann de lè gateway la, men sou yon peryòd 90 jou, yon diferans kèk minit oswa kèk èdtan pa gen enpòtans.
- Sa limite valè tikè ki sou yon gateway yo vòlè, ak tikè papye ki pèdi.

### 4.8 Netwayaj tikè

Yon tikè **fini** lè li pa ka louvri okenn sesyon ankò:

- li anile;
- li fin itilize tout done li;
- li fin itilize tout tan li, selon mòd li (4.6);
- oswa `valid_until` pase, selon règ 4.7.

Menm fonksyon an nan pake `protocol` la, kidonk gateway la ak kontwolè a dakò sou sa "fini" vle di. Yon tikè fini pa janm vin valid ankò: pa gen "dezanile", e pa gen pwolonjman pou yon tikè fini.

**Sou gateway la:**

- Lè l demare, epi yon fwa pa jou, gateway la note `finished_at` sou chak tikè fini ki poko genyen l.
- Menm lè a, li efase tikè ki fini depi plis pase **30 jou** **epi** ki gen `valid_until` ki pase, ansanm ak sesyon fini yo. Li pa janm efase yon tikè ki gen yon sesyon aktif. Rapò sesyon sa yo deja nan outbox la (outbox la gen pwòp kopi done yo) oswa nan kontwolè a.
- Poukisa 30 jou? Pandan yon mwa, yon kliyan ki tounen ak yon ansyen kòd jwenn "Tikè sa a ekspire." olye "Kòd sa a pa bon." Sa ede sèvis kliyan.
- Poukisa `valid_until` tou? Kontwolè a ka voye yon tikè fini ankò, pa egzanp apre yon fizyon (4.4). Si gateway la te efase l, tikè a ta tounen ak `seconds_used` ak `bytes_used` = 0, paske `bytes_elsewhere` pa gen done pwòp gateway sa a. Yon tikè an mòd itilizasyon oswa ak limit done ta vin valid ankò. Apre `valid_until`, sa pa ka rive: tikè a refize kanmenm ("Tikè sa a pa valid ankò.").
- Yon tikè lokal (2.5) pa gen `valid_until`, kidonk li efase apre 30 jou.

**Sou kontwolè a:**

- Nan **premye senkronizasyon** yon gateway (`tickets_rev = 0` nan `hello`), kontwolè a voye sèlman tikè ki poko fini. Gateway la pa rate anyen, paske yon tikè fini pa ka chanje ankò.
  - Filtè a aplike sou tikè ki gen yon `rev` ≤ `rev` sit la nan moman `hello` a. Yon tikè ki chanje apre `hello` a (pa egzanp, anile pandan premye senkronizasyon an) toujou rive.
- Nan senkronizasyon ki vin apre yo, chanjman ki fè yon tikè fini (pa egzanp, yon anilasyon) toujou rive, pou gateway la ka aplike yo.
- Kontwolè a kenbe tikè yo pou istwa lavant yo. Pou sesyon yo, gade 5 (retansyon).

### 4.9 Chanjman nan baz done gateway la

| Tab | Nouvo kolòn | Pou kisa |
|---|---|---|
| `tickets` | `time_mode`, `idle_pause_minutes`, `idle_threshold_kb_per_min`, `valid_until` | Soti nan `tickets.sync` |
| `tickets` | `seconds_used` | Tan konte sou gateway sa a (4.6) |
| `tickets` | `revoked`, `bytes_elsewhere`, `seconds_elsewhere`, `replaced_at` | Soti nan `tickets.sync` (4.4) |
| `tickets` | `finished_at` | Netwayaj (4.8) |
| `sessions` | `uid`, `seconds` | UUID pou kontwolè a, tan konekte |
| `controller` (nouvo) | `gateway_id`, `controller_url`, `token`, `pin`, `config_rev`, `tickets_rev`, `revoked_at` | Idantite (2.1). `revoked_at` kenbe eta "anile" a (2.3) apre yon rekòmansman. |
| `config` (nouvo) | `rev`, `data` (JSON) | Dènye `config.push` |
| `outbox` (nouvo) | | 3.5 |

Gateway la aplike chanjman sa yo li menm lè l louvri baz done a (`PRAGMA user_version`), kidonk yon baz done MVP a kontinye mache.

Mesaj portal nouvo yo: "Tikè sa a anile.", "Tikè sa a pa valid ankò.", "Gateway sa a pa aktive.", ak paj Kanpe a. Yo konte kòm echèk pou limit login nan, menm jan ak "Tikè sa a ekspire.".

## 5. Modèl done Postgres

```sql
-- A customer account: one WiFi zone operator. The MVP has a single one.
CREATE TABLE organizations (
	id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	name       text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now()
);

-- Dashboard accounts.
CREATE TABLE users (
	id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	organization_id uuid NOT NULL REFERENCES organizations,
	email           text NOT NULL UNIQUE,
	password_hash   text NOT NULL, -- argon2id
	role            text NOT NULL CHECK (role IN ('owner', 'admin', 'seller')),
	created_at      timestamptz NOT NULL DEFAULT now()
);

-- A place with one or more gateways that share tickets and settings.
CREATE TABLE sites (
	id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	organization_id uuid NOT NULL REFERENCES organizations,
	name            text NOT NULL,
	timezone        text NOT NULL DEFAULT 'America/Port-au-Prince',
	walled_garden   text[] NOT NULL DEFAULT '{}',
	block_tethering boolean NOT NULL DEFAULT true,
	config_rev      bigint NOT NULL DEFAULT 1, -- bumped on every change sent in config.push
	tickets_rev     bigint NOT NULL DEFAULT 0, -- last rev given to a ticket of this site
	created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE gateways (
	id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	site_id             uuid NOT NULL REFERENCES sites,
	name                text NOT NULL,
	status              text NOT NULL CHECK (status IN ('pending', 'active', 'revoked')),
	adoption_code_hash  bytea UNIQUE, -- SHA-256, while pending
	adoption_expires_at timestamptz,
	token_hash          bytea UNIQUE, -- SHA-256; kept after revoke, so the gateway gets 4001 and not 401 (2.3)
	last_event_seq      bigint NOT NULL DEFAULT 0, -- last outbox event stored
	config_rev          bigint NOT NULL DEFAULT 0, -- last config.ack with ok
	tickets_rev         bigint NOT NULL DEFAULT 0, -- last tickets.ack
	version             text,
	hostname            text,    -- sent at adoption, to recognize the machine
	wan_mac             macaddr, -- idem
	last_seen_at        timestamptz,
	clock_skew_ms       bigint, -- a clock years off overflows an integer
	last_heartbeat      jsonb, -- data of the latest heartbeat, for the dashboard
	adopted_at          timestamptz,
	revoked_at          timestamptz,
	created_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE plans (
	id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	organization_id    uuid NOT NULL REFERENCES organizations,
	name               text NOT NULL,
	time_mode          text NOT NULL DEFAULT 'continuous' CHECK (time_mode IN ('continuous', 'usage')),
	minutes            integer NOT NULL CHECK (minutes > 0),
	idle_pause_minutes integer NOT NULL DEFAULT 5 CHECK (idle_pause_minutes >= 0), -- usage mode only; 0 means never
	idle_threshold_kb_per_min integer NOT NULL DEFAULT 20 CHECK (idle_threshold_kb_per_min >= 0), -- 4.6; migration 0003
	data_mb            integer NOT NULL DEFAULT 0, -- 0 means unlimited
	down_kbps          integer NOT NULL DEFAULT 0, -- 0 means unlimited
	up_kbps            integer NOT NULL DEFAULT 0, -- 0 means unlimited
	price_htg          integer NOT NULL DEFAULT 0, -- whole gourdes
	archived_at        timestamptz,
	created_at         timestamptz NOT NULL DEFAULT now()
);

-- Tickets created, and printed, together.
CREATE TABLE ticket_batches (
	id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	site_id    uuid NOT NULL REFERENCES sites,
	plan_id    uuid NOT NULL REFERENCES plans,
	count      integer NOT NULL CHECK (count > 0),
	created_by uuid NOT NULL REFERENCES users,
	created_at timestamptz NOT NULL DEFAULT now(),
	printed_at timestamptz -- first time the print page was opened
);

CREATE TABLE tickets (
	id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	code               text NOT NULL UNIQUE,
	batch_id           uuid NOT NULL REFERENCES ticket_batches,
	site_id            uuid NOT NULL REFERENCES sites, -- same as the batch; here for the sync index
	-- Copied from the plan: editing a plan does not change tickets already printed.
	time_mode          text NOT NULL CHECK (time_mode IN ('continuous', 'usage')),
	minutes            integer NOT NULL,
	idle_pause_minutes integer NOT NULL,
	idle_threshold_kb_per_min integer NOT NULL DEFAULT 20, -- migration 0003
	data_mb            integer NOT NULL,
	down_kbps          integer NOT NULL,
	up_kbps            integer NOT NULL,
	price_htg          integer NOT NULL,
	valid_until        timestamptz NOT NULL, -- 90 days after creation unless set on the batch
	-- Merged from the reports of every gateway of the site.
	activated_at       timestamptz,
	bytes_used         bigint NOT NULL DEFAULT 0,
	seconds_used       bigint NOT NULL DEFAULT 0,
	revoked_at         timestamptz,
	rev                bigint NOT NULL, -- taken from sites.tickets_rev; gateways sync by it
	created_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tickets_site_rev ON tickets (site_id, rev);
CREATE INDEX tickets_batch ON tickets (batch_id);

CREATE TABLE sessions (
	id          uuid PRIMARY KEY, -- generated by the gateway
	gateway_id  uuid NOT NULL REFERENCES gateways,
	ticket_id   uuid NOT NULL REFERENCES tickets,
	mac         macaddr NOT NULL,
	ip          inet NOT NULL,
	started_at  timestamptz NOT NULL, -- gateway clock
	ended_at    timestamptz,
	end_reason  text,
	seconds     bigint NOT NULL DEFAULT 0, -- connected time, counted by the gateway
	bytes_up    bigint NOT NULL DEFAULT 0, -- totals, as last reported
	bytes_down  bigint NOT NULL DEFAULT 0,
	received_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sessions_ticket ON sessions (ticket_id);
CREATE INDEX sessions_gateway_started ON sessions (gateway_id, started_at);

-- Traffic per gateway and hour, for charts. Per-session totals are in sessions.
CREATE TABLE usage (
	gateway_id uuid NOT NULL REFERENCES gateways,
	hour       timestamptz NOT NULL, -- start of the hour, UTC
	bytes_up   bigint NOT NULL DEFAULT 0,
	bytes_down bigint NOT NULL DEFAULT 0,
	PRIMARY KEY (gateway_id, hour)
);

-- Every action of a dashboard user, written in the same transaction as the action.
CREATE TABLE audit_log (
	id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	user_id    uuid NOT NULL REFERENCES users,
	action     text NOT NULL, -- e.g. ticket_batch.create, ticket.revoke, gateway.revoke
	target     text NOT NULL, -- e.g. ticket:KLTCSWDC, gateway:<uuid>
	details    jsonb NOT NULL DEFAULT '{}',
	created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_log_created ON audit_log (created_at);

-- Dashboard logins. The cookie holds a random token; only its hash is stored.
CREATE TABLE user_sessions (
	token_hash bytea PRIMARY KEY, -- SHA-256 of the cookie value
	user_id    uuid NOT NULL REFERENCES users,
	created_at timestamptz NOT NULL DEFAULT now(),
	expires_at timestamptz NOT NULL
);
```

Nòt:

- **Migrasyon yo.** Modèl sa a se rezilta tout migrasyon yo (`controller/internal/store/migrations`). `0002` (Etap 1) mete `clock_skew_ms` an `bigint` epi l ajoute `hostname` ak `wan_mac`.
- **Yon sèl òganizasyon (desizyon K8).** MVP a mache ak yon sèl òganizasyon, san enskripsyon piblik. `netaccess-controller admin create` kreye òganizasyon an ak premye `owner` la. Tab `organizations` la rete, e chak requêt toujou filtre pa `organization_id`, pou nou ka vann NetAccess bay lòt operatè pita san refè modèl la.
- **Wòl yo.**
  - `seller` ka kreye ak enprime pakèt tikè, epi wè sesyon yo.
  - `admin` ka fè tout bagay, eksepte jere itilizatè yo.
  - `owner` ka fè tout bagay.
- **Lòd `rev` yo.** Kontwolè a pa itilize yon `SEQUENCE` Postgres pou `rev`. Yon sequence bay nimewo nan lòd tranzaksyon yo *kòmanse*, pa nan lòd yo *fini*.

  Egzanp: tranzaksyon A pran 104, B pran 105, men B fini anvan. Yon gateway ka senkronize jiska 105 epi l pa janm wè 104.

  Solisyon an: `UPDATE sites SET tickets_rev = tickets_rev + n ... RETURNING tickets_rev` mete yon lock sou ranje sit la. Lock sa a fè tranzaksyon ki modifye tikè menm sit la pase youn apre lòt, kidonk `rev` yo parèt nan lòd.
- **Chan tikè yo se kach.** `activated_at`, `bytes_used` ak `seconds_used` sou `tickets` soti nan tab `sessions`. Kontwolè a mete yo ajou nan menm tranzaksyon ak rapò a.
- **Pri.** `price_htg` kopye sou chak tikè. Si pri plan an chanje, tikè ki deja enprime yo kenbe pri yo te vann yo a.
- **Pakèt yo.** `ticket_batches` di ki moun ki kreye chak pakèt, konbyen tikè li genyen, ak si li deja enprime. `printed_at` se premye fwa yon moun louvri paj enprime a. Chak enpresyon ekri tou nan `audit_log`.
- **`rev` tikè yo.** Pou bay tikè yo `rev`, kontwolè a fè `UPDATE sites SET tickets_rev = tickets_rev + n ... RETURNING` nan menm tranzaksyon an. Sa bloke liy sit la jiska `COMMIT`, kidonk `rev` yo vizib nan lòd yo bay yo: yon gateway pa ka resevwa `rev` 12 anvan `rev` 11 commit.
- **`hello` ak `tickets_rev`.** Si `tickets_rev` yon gateway pi gwo pase pa sit la (pa egzanp, apre yo retabli yon backup), kontwolè a monte `sites.tickets_rev` jiska valè sa a (`greatest`). Konsa, nouvo tikè yo jwenn yon `rev` gateway la poko wè.
- **Plan yo chanje.** Lè yon plan chanje, `config_rev` tout sit òganizasyon an ogmante, paske plan yo nan `config.push`.
- **Audit.** Chak aksyon yon `owner`, `admin` oswa `seller` ekri yon liy `audit_log` nan menm tranzaksyon ak aksyon an: yon aksyon pa ka fèt san trase.
  - Aksyon yo: `user.login`, `ticket_batch.create`, `ticket_batch.print`, `ticket.revoke`, `plan.create`, `plan.update`, `site.create`, `site.update`, `gateway.add`, `gateway.revoke`, `user.create`, `user.update`.
  - Login ki echwe yo pa nan `audit_log` (pa toujou gen yon `user_id`), men yo gen pwòp limit tantativ yo.
- **Retansyon (desizyon K9).** Yon travay efase sesyon ki fini depi plis pase **90 jou**, si tikè yo a fini tou. MAC yo se done pèsonèl. Travay la kouri lè kontwolè a demare, epi chak 24 è.
  - `usage` (pa gen MAC), `tickets` ak `audit_log` rete.
  - Sesyon yon tikè ki toujou valid pa efase, paske kontwolè a bezwen yo pou kalkile `bytes_elsewhere` ak `seconds_elsewhere`.
- **Done `usage` pandan offline.** Done yon gateway offline yo tonbe nan è li rekonekte a, pa nan è yo te itilize a, paske `usage.report` bay total, pa istwa. Sa ase pou grafik, e total chak sesyon yo rete egzak.
- **Volim.** 100 gateway ak 500 sesyon pa jou chak fè 50 000 liy pa jou nan `sessions`. Ak retansyon 90 jou, sa fè ~4.5 milyon liy, e Postgres jere sa san pwoblèm.
- **Lè.** Tout dat yo sere an UTC. Dashboard la montre yo nan `timezone` sit la.

## 6. Stack teknik

| Pati | Chwa | Rezon | Sa nou pa pran |
|---|---|---|---|
| Backend | Go, menm vèsyon ak gateway la | Gateway la ak kontwolè a pataje tip mesaj yo ak règ "tikè fini" an (pake `protocol`). Yon sèl binè estatik, menm zouti (`go test`, `make`). | Node/TypeScript: nou t ap gen pou ekri chak mesaj de fwa |
| HTTP | `net/http` stdlib (ServeMux ak metòd ak paramèt, depi Go 1.22). Sèvè a gen `ReadHeaderTimeout` 10 s, `ReadTimeout` 30 s ak `IdleTimeout` 2 min, men pa gen `WriteTimeout`. | Pa bezwen framework. Limit lekti yo pwoteje API a kont kliyan ki twò dousman. WebSocket gateway yo rete louvri: `net/http` retire limit yo sou yon koneksyon WebSocket pran. | Gin, Echo, Chi |
| WebSocket | `github.com/coder/websocket` | Ti bibliyotèk ki mache ak `context`, e yo kenbe l ajou (se ansyen `nhooyr.io/websocket` la) | gorilla/websocket: API pi ansyen, san `context` |
| Baz done | Postgres 17 (vèsyon Debian 13 la), driver `jackc/pgx/v5` | Done relasyonèl, tranzaksyon pou fizyon tikè yo, lock ranje pou `rev`, anpil gateway k ap ekri an menm tan. Menm baz done a nan tout mòd enstalasyon yo. | SQLite: yon sèl ekriven alafwa, e nou t ap gen de kòd baz done pou kenbe |
| Migrasyon | Fichye SQL nimewote, nan binè a (`embed`), ak yon ti runner. Li aplike yo nan yon sèl tranzaksyon, anba yon advisory lock, epi l note yo nan `schema_migrations`. | Pa gen depandans. Lock la anpeche sèvè a ak `admin create` migre an menm tan. | goose, golang-migrate |
| Requêt | SQL ekri alamen ak pgx | Senp e klè | ORM; sqlc ka vini pita |
| Dashboard (desizyon K6) | Go `html/template` + htmx, nan binè a (`embed`) | Yon sèl binè, pa gen Node. Paj yo lejè sou 3G/4G. Tèks Kreyòl yo dirèkteman nan template yo. API JSON la rete pwòp pou yon app mobil pita. | Next.js/React |
| Modpas | argon2id (`golang.org/x/crypto/argon2`), maksimòm 4 verifikasyon an paralèl | Estanda jodi a. Chak verifikasyon pran 19 MiB, kidonk yon semafò anpeche yon pakèt login fè yon Pi manke memwa. | bcrypt |
| Sesyon dashboard | Cookie `HttpOnly; Secure; SameSite=Lax`, ak yon tab `user_sessions` | Nou ka dekonekte yon moun nenpòt ki lè | JWT: pi difisil pou anile |
| TLS | Nan binè a: `autocert` (Let's Encrypt) nan cloud, sètifika pa l ak anprent an lokal (1.5) | Menm binè a nan tout mòd yo. Pa gen Caddy pou enstale sou yon Raspberry Pi. | Caddy devan kontwolè a: yon pwogram anplis, e li pa rezoud mòd lokal la |
| Deplwaman | Binè estatik + systemd. Nan cloud, yon imaj Docker tou. | Menm binè a sou yon VPS, sou yon PC nan sit la, oswa sou yon Pi (arm64) | — |

Estrikti repo a:

```
gateway/      netaccess/gateway (egziste deja)
controller/   netaccess/controller (nouvo)
protocol/     netaccess/protocol: tip mesaj yo, règ "tikè fini", tès JSON yo
go.work       pou devlopman lokal
```

`gateway/go.mod` ak `controller/go.mod` gen `replace netaccess/protocol => ../protocol`. Gateway la toujou bati sou Mac la (`make build`), kidonk imaj Docker e2e li a pa chanje.

## 7. Plan MVP Controller la

### 7.1 Anviwònman e2e

```
rezo Docker "netaccess-e2e"
 ├─ postgres    (imaj ofisyèl Postgres 17)
 ├─ controller  (imaj kontwolè a)
 └─ gateway     (konteynè privilegye ki egziste deja: netns upstream / gateway / client)
```

- **Wout la.** Gateway la rive sou kontwolè a atravè netns `upstream` la (NAT), menm jan ak yon vrè gateway dèyè CGNAT. Pa gen okenn wout soti nan kontwolè a pou rive sou gateway la.
  - Konteynè gateway la itilize menm rezo ak tès gateway la (`gateway/test/netns.sh`).
  - Rezo Docker la gen adrès fiks (`10.231.77.0/24`), e kontwolè a sou `.10`. Konsa kontwolè a kenbe menm adrès la apre yon rekòmansman.
- **TLS.**
  - Pa defo, kontwolè e2e a an mòd lokal (`"tls": "self"`), e gateway la pin anprent li.
  - Yon tès separe kouri mòd cloud ak yon CA tès: gateway la fè CA sa a konfyans atravè `SSL_CERT_FILE` (Go li l sou Linux). Kontwolè a rete an mòd `self`, men li sèvi yon sètifika CA tès la siyen: mòd `self` sèvi sètifika ki akote kle a si l fèt pou menm `hosts` yo.
  - `autocert` li menm (Let's Encrypt) teste alamen sou VPS la.
- **Lè gateway la.** `NETACCESS_CLOCK_OFFSET` (yon dire Go, pa egzanp `-8760h`) deplase lè gateway la bay kontwolè a (`hello`, heartbeat, verifikasyon TLS). Nou pa ka itilize lòt fason yo:
  - `libfaketime` pa chanje lè yon pwogram Go estatik, paske Go li lè a san pase pa libc;
  - `date` ta chanje lè tout VM Colima a, ansanm ak kontwolè a ak lòt konteynè yo.
- **Koupe kontwolè a.** Yon règ `nft` nan netns `upstream` la bloke sèlman IP kontwolè a. Entènèt la rete.
- **API a.** Script tès la itilize API kontwolè a ak `curl`. Premye admin nan kreye ak `netaccess-controller admin create`.
- **Zouti.** Imaj tès gateway la jwenn `sqlite3`, pou tès yo ka li baz done gateway la (token an nan Etap 1) epi chanje dat ladan l (netwayaj, Etap 2).
- **Kòmand lan.** `make e2e-controller` nan `controller/` kouri tès yo. Li itilize yon script `docker run`, kidonk li pa bezwen Docker Compose.
- **Kondisyon pou fini yon etap.** `make test`, ansyen `make e2e` gateway la ak `make e2e-controller` dwe pase. Chak etap gen pwòp commit li.

### Etap 0: Fondasyon (fèt)

- **Kontwolè:**
  - modil Go ak migrasyon;
  - `/healthz`;
  - CLI `admin create` (òganizasyon + `owner`; li refize yon dezyèm òganizasyon);
  - login API (`POST /v1/login`, `GET /v1/me`, limit 5 echèk pa minit pa IP) ak `audit_log`;
  - TLS `self` (1.5) ak CLI `pin`.
- **Pake `protocol`:**
  - tout mesaj seksyon 3 ak règ "tikè fini" an (4.8);
  - tès JSON: egzanp seksyon 3.3 yo li dirèkteman nan dokiman sa a, ale-retou, chan ki pa konnen ignore, `type` ki pa konnen.

**Tès e2e:**
1. Kontwolè a demare sou yon Postgres vid, migrasyon yo pase, e `/healthz` reponn 200.
2. Apre kontwolè a rekòmanse, migrasyon yo pa refè anyen.
3. Login admin ak bon modpas:
   - 200;
   - cookie `HttpOnly`, `Secure`, `SameSite=Lax`, e `/v1/me` mache;
   - yon liy `user.login` nan `audit_log`.

   Ak move modpas: 401.
4. Anprent `pin` lan se anprent sètifika kontwolè a sèvi a, e `tls.key` gen mòd 600. Anprent lan pa chanje apre yon rekòmansman.

### Etap 1: Adopsyon, TLS, koneksyon, heartbeat, anile (fèt)

- **Gateway:**
  - CLI `adopt` (ak `-pin` ak TOFU) ak idantite nan SQLite (tab `controller`);
  - kliyan WebSocket ak backoff, `hello` ak heartbeat;
  - verifikasyon anprent: sèlman SHA-256 kle piblik la, san dat ni non (1.5);
  - eta "anile" ki rete apre yon rekòmansman, ak mesaj portal "Gateway sa a pa aktive.".
- **Kontwolè:**
  - mòd TLS `acme` (`self` la fèt nan Etap 0);
  - API: `POST /v1/sites`, `POST /v1/sites/{id}/gateways` (kòd, anprent ak kòmand `adopt`), `GET /v1/gateways/{id}`, `POST /v1/gateways/{id}/revoke`, `POST /v1/adopt` (limit 5 kòd enkonu pa minit pa IP, apa limit login nan);
  - hub WebSocket: `last_seen_at`, dènye heartbeat, `clock_skew_ms`, eta online/offline, kòd 4001, 4002 ak 4003;
  - limit tan sèvè HTTP a, ak maksimòm 4 verifikasyon argon2 an paralèl (6).
- **Pake `protocol`:** `Pin` ak `ParsePin` (gateway la ak kontwolè a kalkile anprent lan menm jan), alfabè kòd yo, repons `error` pou yon mesaj ki pa valid.
- Nan etap sa a, gateway la toujou kreye tikè lokal (pou tès login yo). Efase ak bloke tikè lokal yo vini nan etap 2.
- **Revizyon (ak Etap 2):** yon `401` pa anile gateway la ankò. Gateway la pase an eta `token_rejected` (2.3), e kontwolè a kenbe `token_hash` apre anile pou l voye `4001` bay yon gateway ki te offline. Tès e2e yo kounye a itilize tikè kontwolè a olye tikè lokal.

**Tès e2e, mòd lokal (anprent):**
1. API a kreye yon sit ak yon gateway, epi l bay kòd la, anprent lan ak kòmand konplè a. Apre `adopt -pin`, gateway la "online" nan mwens pase 5 s, san okenn CA tès.
2. Ak yon move anprent, `adopt` kanpe *anvan* l voye kòd la. Kòd la toujou valid: yon `adopt` ak bon anprent lan reyisi apre.
3. **TOFU:** `adopt` san `-pin` montre menm anprent ak API a. Si repons lan se "non", kontwolè a pa resevwa anyen. Si repons lan se "wi", gateway la adopte.
4. Kontwolè a rekòmanse ak yon **lòt kle** (yon fo kontwolè sou menm adrès la). Gateway la refize konekte, li ekri erè anprent lan nan log, epi li rete offline, men login lokal yo kontinye. Lè kontwolè a retounen ak bon kle a, gateway la rekonekte.

**Tès e2e, mòd cloud:**
5. Kontwolè a gen yon sètifika ki soti nan CA tès la. `adopt` san `-pin` mache san kesyon, e gateway la pa sere okenn anprent.

**Tès e2e, toude mòd:**
6. Kontwolè a refize:
   - menm kòd la yon dezyèm fwa;
   - yon kòd ki ekspire;
   - 6yèm move kòd la nan yon minit (429).
7. Apre kontwolè a rekòmanse, gateway la retounen online nan mwens pase 70 s.
8. Lè `upstream` bloke kontwolè a:
   - gateway la vin "offline" nan mwens pase 100 s;
   - kliyan an toujou ka konekte ak yon tikè li genyen deja;
   - lè `upstream` debloke kontwolè a, gateway la retounen online.
9. Apre "Anile":
   - gateway la resevwa `error {code: "revoked"}` ak kòd 4001, epi l efase token li ak tikè ki poko aktive;
   - sesyon aktif la kontinye;
   - yon nouvo login jwenn "Gateway sa a pa aktive.", menm apre gateway la rekòmanse;
   - `audit_log` gen `gateway.revoke`.
10. **Lè 1 ane an reta:**
    - gateway la rekòmanse ak `NETACCESS_CLOCK_OFFSET=-8760h` (7.1), epi l konekte ak anprent lan;
    - kontwolè a montre `clock_skew_ms` ≈ −1 ane;
    - WebSocket la rete louvri apre `ReadTimeout` 30 s sèvè a, ak yon heartbeat chak 30 s.
11. **`401` pa anile** (ajoute nan revizyon an): liy gateway la efase nan Postgres (tankou yon backup ki pi vye pase adopsyon an), epi kontwolè a rekòmanse.
    - gateway la jwenn `401`, li ekri avètisman an, li kenbe token li, epi l ap eseye ankò nan 1 è;
    - yon kliyan toujou ka konekte ak yon tikè gateway la genyen;
    - lè liy lan retounen, gateway la retounen online.
12. **Anile pandan offline:** gateway la etenn, API a anile l, epi gateway la demare. Li resevwa `error {code: "revoked"}` ak kòd 4001 (pa yon `401`), epi l refize nouvo login.

### Etap 2: Tikè (`tickets.sync`, plan, pakèt, netwayaj) (fèt)

- **Gateway:**
  - tikè ak `rev` ak tout chan 4.9 yo;
  - règ `valid_until` (4.7) ak netwayaj (4.8);
  - `adopt` efase tikè lokal yo, e `tickets create` lokal refize lè gateway la adopte (2.5).
- **Kontwolè:** plan, pakèt tikè (`ticket_batches`, `price_htg`, `valid_until`), anile tikè, `tickets.sync` ak paj, filtè premye senkronizasyon an.
  - API: `POST /v1/plans`, `GET /v1/plans`, `PATCH /v1/plans/{id}`, `POST /v1/sites/{id}/ticket-batches`, `GET /v1/tickets/{code}`, `POST /v1/tickets/{code}/revoke`;
  - `audit_log`: `plan.create`, `plan.update`, `ticket_batch.create`, `ticket.revoke`.
- **Limit jiska Etap 4:** gateway la poko konte `seconds_used`, kidonk yon tikè an mòd itilizasyon pa janm fini pa tan sou gateway la. Plan an mòd itilizasyon yo deja ka kreye, men se Etap 4 ki fè yo mache nèt.

**Tès e2e:**
1. Apre API a kreye yon plan ak yon pakèt 10 tikè, kliyan an konekte ak youn ladan yo (tape an miniskil), e li jwenn limit vitès plan an. `audit_log` gen `ticket_batch.create`.
2. Apre pri plan an chanje, tikè pakèt la kenbe ansyen pri a.
3. 5000 tikè rive (5 paj), e `tickets_rev` gateway la egal ak pa kontwolè a.
4. Kontwolè a bloke, API a kreye tikè, epi kontwolè a debloke. Tikè yo mache nan mwens pase 10 s apre rekoneksyon an.
5. Lè API a anile yon tikè ki aktif:
   - sesyon an fini (`revoked`) nan mwens pase 15 s;
   - kliyan an tounen sou portal la, epi yon nouvo login jwenn "Tikè sa a anile.";
   - `audit_log` gen `ticket.revoke`.
6. Pou yon pakèt ak `valid_until` = kounye a + 30 s, apre 40 s, login refize ak "Tikè sa a pa valid ankò.". Yon nouvo gateway nan sit la pa resevwa tikè sa a, ni tikè anile a.
7. `adopt` efase tikè lokal yo, e `tickets create` lokal refize.
8. **Premye senkronizasyon:** yon sit gen 100 tikè, ladan yo 40 fini (anile, fin itilize). Yon nouvo gateway resevwa egzakteman 60.
9. **Netwayaj:**
   - nan SQLite gateway la, `finished_at` yon tikè mete 31 jou pi bonè (ak `valid_until` li pase), e `finished_at` yon lòt mete 29 jou pi bonè;
   - apre gateway la rekòmanse, premye tikè a disparèt ("Kòd sa a pa bon."), e dezyèm lan toujou la ("Tikè sa a ekspire.").

### Etap 3: Rapò (`session.report`, `usage.report`, outbox, retansyon) (fèt)

- **Gateway:** outbox, UUID sesyon, `seconds`, rapò.
- **Kontwolè:** aplike evènman yo, `usage` pa è, fizyon tikè, travay retansyon an.
  - API: `GET /v1/tickets/{code}/sessions` (sesyon yon tikè sou tout gateway sit la).
- **Limit:**
  - jiska Etap 4, `tickets.seconds_used` gateway la poko konte (men `sessions.seconds` konte, e kontwolè a resevwa l);
  - jiska Etap 6, gateway la poko aplike `replaced_at` (4.4).

**Tès e2e:**
1. Apre yon login, sesyon an parèt nan API a nan mwens pase 5 s. Apre kliyan an telechaje 1 MB, done yo ak `seconds` parèt nan mwens pase 70 s.
2. Pandan kontwolè a bloke, kliyan an fè 3 sesyon konplè (login jiska ekspirasyon). Apre debloke, API a montre egzakteman 3 sesyon, ak bon done yo, san doub.
3. Si kontwolè a mouri (`kill -9`) pandan l ap resevwa outbox la, epi l rekòmanse, pa gen pèt ni doub.
4. Si gateway la rekòmanse pandan l offline, outbox la toujou la apre.
5. **Retansyon:** de sesyon yon tikè fini chanje dat nan Postgres, youn a 91 jou, lòt la a 89 jou. Yon sesyon 91 jou yon tikè ki toujou valid chanje tou. Apre kontwolè a rekòmanse, se sèlman premye a ki disparèt.
6. **Fizyon (4.4):** yon tikè ki te itilize sou yon gateway itilize sou yon lòt. Li jwenn yon nouvo `rev`, e dezyèm gateway la resevwa `seconds_elsewhere`, `bytes_elsewhere` ak `replaced_at` premye a.
7. **Lè gateway la (4.5, Etap 3 revize):** yon gateway ki an reta 1 ane fè yon login. `activated_at` tikè a se lè login nan dapre kontwolè a, pa anvan `created_at`, epi sesyon an kenbe `started_at` gateway la. Yon dezyèm gateway ki gen bon lè aksepte tikè a.

### Etap 4: Mòd itilizasyon (Kanpe, kanpe otomatik) (fèt)

- **Gateway:** konte tan monotonik, `POST /pause`, bouton **Kontinye** ak cookie (4.6, amelyorasyon a), kanpe otomatik ak limit trafik (4.6, amelyorasyon b), paj portal pou mòd itilizasyon.
- **Kontwolè:** `seconds_used` sou tikè yo.
- **E2E:** tès yo nan e2e kontwolè a, paske se kontwolè a ki kreye tikè an mòd itilizasyon. Yon dezyèm aparèy (macvlan, ak pwòp MAC li) fè tès ki tann yo an paralèl. Trafik yo se ping: ~5 KB pa minit (84 okte chak 2 s, toude direksyon) ak ~100 KB pa minit (828 okte chak segonn).

**Tès e2e** (plan an mòd itilizasyon, 10 minit):
1. **Kanpe:**
   - kliyan an konekte, li fè trafik 30 s, epi l klike **Kanpe**;
   - tès captive a resevwa 302 ankò, e sesyon an fini ak `paused`;
   - `seconds_used` = 30 s (±2 s).
2. **Pòz la pa konte:**
   - apre 60 s pòz, kliyan an konekte ankò ak menm kòd la;
   - tan ki rete a se ~9.5 minit, pa ~8.5;
   - paj la gen bouton **Kanpe**.
3. **Kanpe otomatik:**
   - yon plan gen `idle_pause_minutes = 1`;
   - kliyan an konekte epi l pa fè trafik;
   - sesyon an fini ak `idle` ant 60 ak 75 s, e tan sa a konte.
4. **Kanpe otomatik dezaktive:** ak `idle_pause_minutes = 0`, sesyon an toujou aktif apre 90 s san trafik.
5. **Gateway etenn:**
   - kliyan an konekte 20 s;
   - pwosesis gateway la kanpe pandan 60 s, epi l rekòmanse;
   - `seconds_used` se ~20 s (+10 s maksimòm), pa 80.
6. **Tan fini:**
   - yon plan itilizasyon gen 1 minit;
   - kliyan an fè 30 s, Kanpe, epi 30 s ankò;
   - sesyon an fini ak `expired`.
7. **Mòd kontini pa chanje:**
   - ansyen tès ekspirasyon an toujou pase;
   - paj la pa gen bouton **Kanpe**.
8. **Kontinye:**
   - apre **Kanpe**, paj la gen bouton **Kontinye**;
   - `POST` bouton an ak cookie a rekonekte kliyan an san kòd;
   - san cookie a, fòm kòd la toujou mache.
9. **Limit trafik** (`idle_pause_minutes = 1`, `idle_threshold_kb_per_min = 20`):
   - ak ~5 KB pa minit, sesyon an kanpe (`idle`) ant 60 ak 75 s;
   - ak ~100 KB pa minit, li toujou aktif apre 90 s.
10. **`valid_until` (4.7):** yon sesyon ki te kòmanse anvan `valid_until` kontinye apre dat la. Apre **Kanpe**, paj la di "Tikè sa a pa valid ankò." san bouton **Kontinye**, e yon nouvo login jwenn menm mesaj la.

### Etap 5: Config (`config.push`) (fèt)

- **Gateway:** config kontwolè a nan SQLite. Li aplike walled garden ak `block_tethering` san koupe sesyon yo (3.3).
- **Kontwolè:** modifye sit la ak plan yo.
  - `PATCH /v1/sites/{id}` chanje `name`, `walled_garden` ak `block_tethering` (owner, admin), ekri `site.update` nan `audit_log`, epi l ogmante `config_rev` sit la. Domèn yo ka tape an majiskil oswa ak yon pwen alafen; API a refize yon domèn ki pa valid oswa yon sèl etikèt (`com`).
  - Kreye oswa chanje yon plan ogmante `config_rev` tout sit òganizasyon an (5).
  - `GET /v1/gateways/{id}` montre `config_rev` (dènye config gateway la aplike), `site_config_rev` ak `config_error` (rezon dènye refi a, jiskaske gateway la aplike yon config). Migrasyon `0004` ajoute `gateways.config_error`.
- **E2E:** pou tès 3, domèn ki pa valid la antre dirèkteman nan Postgres, paske API a refize l. Tès 2 telechaje 1 MB pandan walled garden la ak `block_tethering` chanje. Yon ping ak TTL 63 (tankou yon aparèy dèyè yon hotspot) verifye `block_tethering`.
  - "Yon kliyan ki poko konekte" se yon adrès anplis sou kliyan e2e a. Demann DNS li dwe soti nan adrès sa a tou (`dig -b`): `curl --interface` pa chanje adrès rezolvè sistèm nan, e adrès prensipal kliyan an konekte, kidonk se dnsmasq nòmal la ki ta reponn, pa rezolvè captive la.

**Tès e2e:**
1. Apre API a ajoute yon domèn nan walled garden nan, yon kliyan ki poko konekte rive sou domèn nan nan mwens pase 15 s, e kontwolè a resevwa `config.ack ok`.
2. Yon kliyan ki konekte kenbe entènèt pandan chanjman an: yon `curl` k ap kouri pa koupe.
3. Ak yon config ki pa valid, gateway la voye `config.ack ok:false` epi l kenbe ansyen config la, e API a montre erè a.
4. Yon config ki chanje pandan gateway la offline rive lè l rekonekte.
5. Si gateway la rekòmanse san kontwolè, li kenbe dènye config la.
6. Plan yo rive ak `time_mode` ak `idle_pause_minutes`.

### Etap 6: Konfli ant 2 gateway

E2E a gen 2 konteynè gateway nan menm sit la, chak ak pwòp kliyan li.

**Tès e2e:**
1. **Done, offline:** toude gateway yo offline, e yon tikè 60 min / 10 MB itilize sou toude: 4 MB sou A, epi 4 MB sou B.
   - Apre rekoneksyon an, kontwolè a montre `activated_at` = login ki pi bonè a, ak `bytes_used` = 8 MB.
   - Sesyon ki pi ansyen an fini ak `replaced`.
   - Apre 2 MB anplis sou gateway ki rete a, sesyon an fini ak `quota`.
2. **Kontini, online:** pandan toude gateway yo online, yon kliyan itilize yon tikè sou A, epi l konekte sou B. Sou B, tan ki rete a kontinye depi premye login sou A.
3. **Itilizasyon, online:** yon tikè itilizasyon 10 min sèvi 3 min sou A, epi kliyan an klike Kanpe.
   - Li konekte sou B, e B montre ~7 min ki rete.
   - Apre 3 min sou B, kontwolè a montre `seconds_used` ≈ 360.
4. **Itilizasyon, offline:** toude gateway yo offline, e yon tikè itilizasyon 10 min sèvi 3 min sou chak.
   - Apre rekoneksyon an, kontwolè a montre `seconds_used` ≈ 360.
   - Chak gateway resevwa `seconds_elsewhere` ≈ 180.
   - Sesyon ki pi ansyen an fini ak `replaced`.

### Etap 7: Dashboard

> **Premye pati a fèt** (branch `dashboard`): login/logout (ak `POST /v1/logout`), sit, gateway (online/offline, dènye heartbeat, diferans lè, kòmand adopsyon ak anprent), plan, kreye ak enprime pakèt tikè, anile tikè, jeton CSRF, wòl yo, netwayaj `user_sessions`. Tès e2e 1 a 7 yo nan `make e2e-dashboard`. **Rete:** sesyon, grafik done pa è, `audit_log`, `tickets_rev` an reta, bouton anile gateway, `pin -browser` (tès 8).

- **Paj yo:**
  - login;
  - sit;
  - gateway: online/offline, dènye heartbeat, `tickets_rev` an reta, kòmand adopsyon ak anprent;
  - plan, ak mòd tan;
  - pakèt tikè: kreye, enprime, anile;
  - sesyon;
  - grafik done pa è;
  - `audit_log`.
- **Logout:** `POST /v1/logout` efase liy `user_sessions` la epi l efase cookie a.
- **Netwayaj `user_sessions`:** travay chak jou retansyon an (5) efase sesyon dashboard ki ekspire yo.
- **Avètisman sètifika navigatè a an mòd lokal.** Navigatè a pa konnen sètifika kontwolè a fè pou tèt li, kidonk li montre yon avètisman. De solisyon posib:

  | | **A. Paj ki eksplike verifikasyon an** (rekòmande pou MVP a) | **B. CA lokal pou enstale yon sèl fwa** |
  |---|---|---|
  | Kijan | Admin nan aksepte avètisman an yon fwa pa navigatè, apre l fin konpare anprent lan. `netaccess-controller pin -browser` bay anprent sètifika a an egzadesimal (`AB:CD:…`), fòma navigatè yo montre a. Yon paj nan dokimantasyon an montre kote pou jwenn li nan Chrome, Firefox ak Safari. | Kontwolè a kreye yon ti CA nan `data_dir`, li siyen sètifika l ak li, epi dashboard la ofri `ca.crt` pou telechaje. Admin nan enstale l yon fwa sou chak aparèy. |
  | Avantaj | Anyen pou enstale. Mache sou tout aparèy. Anprent gateway yo pa chanje. | Pa gen avètisman ankò sou aparèy kote CA a enstale. Anprent gateway yo pa chanje: se kle sèvè a yo pin. |
  | Pwoblèm | Avètisman an tounen sou chak nouvo navigatè. Kèk moun ap aksepte l san konpare. | Enstale yon CA difisil sou telefòn: Android montre "rezo a ka siveye", e iOS mande yon dezyèm etap nan Paramèt. Si yon moun vòlè kle CA a, li ka siyen sètifika pou nenpòt sit sou aparèy sa yo. Pou limite risk sa a, CA a ta gen "Name Constraints" sèlman pou `hosts` kontwolè a. |

  Nou rekòmande A pou MVP a: li senp, e kontwolè a gen sèlman kèk admin. B ka vini pita si yon operatè gen anpil aparèy admin. Yon sit ki gen entènèt ka itilize mòd cloud la tou, san avètisman.
- Etap 1 a 6 bati API a. Dashboard la vini sou yon API ki deja estab e ki deja teste.

**Tès e2e** (HTTP, ak `curl`):
1. Login an mache.
2. Yon fòm san jeton CSRF refize.
3. Yon `seller` ka kreye ak enprime yon pakèt, men li jwenn 403 sou "Anile gateway".
4. Premye fwa paj enprime a louvri, li mete `printed_at`, e `audit_log` gen `ticket_batch.print`. Paj la gen kòd tikè yo.
5. Paj gateway la montre menm anprent ak `adopt`.
6. Apre logout, cookie a pa mache ankò (401), e liy `user_sessions` la pa la ankò.
7. Yon sesyon dashboard ekspire chanje dat nan Postgres. Apre travay netwayaj la, li pa la ankò, men yon sesyon ki toujou valid rete.
8. `netaccess-controller pin -browser` bay menm anprent ak sètifika `openssl s_client` resevwa a.

Tès nan navigatè (Playwright) ka vini pita si nou bezwen yo.

### Etap 8: Tout-an-yon (Raspberry Pi 4/5)

- **Gateway:** opsyon `wan_controller`.
- **Pake:** enstalasyon Postgres Debian ak konfig pou ti machin (1.5).

**Anviwònman tès:** yon sèl konteynè privilegye **arm64**, menm achitekti ak Pi a. Li gen:
- Postgres 17 (pake Debian);
- kontwolè a (`"tls": "self"` sou `127.0.0.1`);
- gateway la ak netns yo.

Konteynè a limite a `--memory=1g`, kòm yon Pi 4 1 GB.

**Tès e2e:**
1. Tout ansyen tès gateway la pase nan konteynè sa a: DHCP, DNS, login, limit, ekspirasyon.
2. Gateway la adopte sou `https://127.0.0.1` ak anprent, resevwa 5000 tikè, epi voye rapò.
3. **Memwa:**
   - apre 5000 tikè ak 50 sesyon an menm tan (adrès alyas sou kliyan an), sòm PSS (`/proc/<pid>/smaps_rollup`) Postgres, kontwolè a, gateway la ak dnsmasq rete anba **250 MB**;
   - pa gen okenn OOM.
4. **Firewall:**
   - depi LAN an, `10.10.0.1:443` refize;
   - depi WAN an, san `wan_controller`, pa gen repons;
   - ak `"wan_controller": true`, dashboard la reponn.
5. Si Postgres mouri (`kill -9`) pandan rapò yo, epi l rekòmanse, pa gen pèt ni doub.

**Alamen, lè nou gen materyèl la:**
- menm script la sou yon vrè Pi 4 (2 GB) ak yon Pi 5;
- 24 è san rete, ak koupi kouran, sou SSD ak sou kat SD.

## 8. Desizyon

| # | Sijè | Desizyon | Kote |
|---|---|---|---|
| K1 | Idantite gateway | Token bearer 256 bit. Kontwolè a sere SHA-256 li. | 2.2 |
| K2 | Gateway anile | Sèlman ak kòd `4001` oswa `error {code: "revoked"}` sou yon koneksyon otantifye: li efase token an ak tikè ki poko aktive, li kite sesyon aktif yo fini, li refize tout nouvo login. Yon `401` pa anile (eta `token_rejected`). | 2.3 |
| K3 | Kote yon tikè valid | Sou tout gateway yon sit | 4.2 |
| K4 | Konfli ant gateway | Dènye login genyen. Tan ak done adisyone sou tout gateway yo. | 4.4 |
| K5 | Lè ak mòd tan | Chak plan chwazi **kontini** (tan an kouri depi premye login) oswa **itilizasyon** (tan an konte sèlman pandan kliyan an konekte, ak bouton Kanpe ak kanpe otomatik apre `idle_pause_minutes`, 5 pa defo). Mòd itilizasyon an pa depann de lè gateway la. | 4.5, 4.6 |
| K6 | Dashboard | Go `html/template` + htmx, nan binè a | 6 |
| K7 | Mòd enstalasyon | Menm binè a: **cloud** (VPS, Let's Encrypt), **lokal** (machin nan sit la, sètifika pa l, gateway yo pin anprent li nan adopsyon), ak **tout-an-yon** (gateway + kontwolè sou menm machin, tès Pi 4/5) | 1.5, etap 8 |
| K8 | Òganizasyon | Yon sèl òganizasyon nan MVP a, san enskripsyon piblik. Tab `organizations` la rete pou nou ka vann NetAccess pita. | 5 |
| K9 | Retansyon sesyon | 90 jou: yon sesyon ki fini depi plis pase 90 jou efase si tikè li a fini tou. `usage` pa è rete. | 5 |
| K10 | Dat limit tikè | `valid_until`, 90 jou pa defo, admin nan ka chwazi yon lòt dat pou chak pakèt | 4.7 |
| K11 | Tikè lokal nan adopsyon | Efase yo | 2.5 |

Lòt desizyon dokiman sa a pran, ki soti nan revizyon an:

- `price_htg` kopye sou chak tikè, ak yon tab `ticket_batches` (5).
- Gateway la efase tikè ki fini depi plis pase 30 jou. Kontwolè a pa voye tikè fini nan premye senkronizasyon yon gateway (4.8).
- Tab `audit_log` pou chak aksyon admin oswa seller (5).
