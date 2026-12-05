# NetAccess Controller: dokiman konsepsyon

> **Estati:** bouyon pou revizyon (2026-12-05). Pa gen kòd ankò.
> **Baz:** Gateway MVP a (`gateway/`, commit `59c0e7f`).

## Rezime

| Sijè | Rekòmandasyon | Kesyon |
|---|---|---|
| Koneksyon | Gateway la ouvri yon WebSocket TLS (`wss://`, pò 443) ak kontwolè a. Kontwolè a pa janm konekte sou gateway la. | — |
| Idantite | Yon token 256 bit kontwolè a bay nan adopsyon. Kontwolè a sere sèlman hash li. | K1 |
| Login kliyan | Toujou lokal sou gateway la, menm lè l konekte ak kontwolè a | — |
| Tikè | Kontwolè a kreye yo epi l voye yo davans bay tout gateway sit la | K3 |
| Rapò | Outbox SQLite ak nimewo `seq`: pa gen rapò ki pèdi, pa gen doub | — |
| Konfli | Kontwolè a fizyone eta tikè a: premye aktivasyon, sòm done, dènye login genyen | K4 |
| Backend | Go, nan menm repo a, ak yon pake `protocol` gateway la ak kontwolè a pataje | — |
| Baz done | Postgres | K7 |
| Dashboard | Go `html/template` + htmx, nan menm binè a | K6 |

## 0. Kontèks ak prensip

Gateway MVP a mache poukont li: tikè ak sesyon nan SQLite, login lokal, limit vitès, kontaj done. Kontwolè a ajoute jesyon santral pou anpil gateway nan anpil sit.

Prensip yo:

1. **Gateway la otonòm.** Login yon kliyan pa janm tann kontwolè a. Gateway la itilize menm chemen kòd la, kit li konekte kit li pa konekte. Sèl diferans lan se kilè rapò yo rive.
2. **Se gateway la ki toujou ouvri koneksyon an.** Gateway yo dèyè CGNAT (Digicel, Natcom), san IP piblik.
3. **Tout mesaj ka repete san danje.** Rezo a ka koupe nenpòt ki lè, menm nan mitan yon mesaj.
4. **Kontwolè a pa ka kraze rezo gateway la.** Paramèt rezo yo (kat WAN/LAN, adrès LAN, DHCP, `wan_ssh`) rete lokal nan `gateway.json`. Kontwolè a jere sèlman sa ki pa ka koupe aksè a gateway la.

**Andeyò MVP a:** peman MonCash/NatCash, editè portal, AP Agent, plizyè enstans kontwolè, mizajou gateway a distans, revandè.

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
                            │ wss:// pò 443 (se gateway la ki ouvri l)
          ┌─────────────────┼──────────────────┐
     [Gateway A]       [Gateway B]        [Gateway C]
     dèyè CGNAT        dèyè CGNAT         IP piblik
```

### 1.1 Koneksyon ki soti nan gateway la

- Gateway la ouvri `wss://<kontwolè>/v1/gateway/ws` ak header `Authorization: Bearer <token>`.
- Pò 443 ak TLS pase dèyè CGNAT, dèyè pifò firewall, e dèyè proxy ki kite WebSocket pase.
- Gateway la verifye sètifika kontwolè a ak CA sistèm nan (pake `ca-certificates` Debian). Kontwolè a gen yon sètifika Let's Encrypt (seksyon 6).
- **Yon sèl koneksyon pa gateway.** Si yon dezyèm koneksyon rive ak menm token an (pa egzanp, gateway la rekonekte anvan kontwolè a wè ansyen koneksyon an mouri), kontwolè a fèmen ansyen an ak kòd `4003`.

### 1.2 Rekoneksyon otomatik

- Apre n echèk youn dèyè lòt, gateway la tann yon tan o aza ant 0 ak min(60 s, 2ⁿ s) ("full jitter").
- n retounen a 0 lè yon koneksyon rete ouvè plis pase 60 s.
- Tan o aza a anpeche tout gateway yo rekonekte an menm tan lè kontwolè a rekòmanse.
- Si kontwolè a reponn `401` (token anile oswa enkonu), gateway la pase an eta "anile" (2.3), epi l eseye ankò sèlman yon fwa pa è.

### 1.3 Detekte yon koneksyon mouri

- Gateway la voye `heartbeat` chak 30 s, e kontwolè a reponn `heartbeat.ack`. Kontwolè a ka chanje entèval la nan `welcome`.
- **Bò gateway:** si `heartbeat.ack` pa rive nan 10 s, gateway la fèmen koneksyon an epi l rekonekte.
- **Bò kontwolè:** si pa gen okenn mesaj pandan 90 s, gateway la "offline" nan dashboard la.
- Mesaj chak 30 s yo kenbe koneksyon an vivan nan CGNAT la: kèk operatè mobil efase yon koneksyon TCP ki pa itilize apre kèk minit.

### 1.4 Livrezon mesaj yo

- **Evènman gateway la** (`session.report`) antre nan yon **outbox** SQLite anvan yo soti. Gateway la efase yo sèlman lè kontwolè a konfime yo (`events.ack`), kidonk anyen pa pèdi.
- Kontwolè a sonje dènye `seq` li anrejistre pou chak gateway, e li sote sa li deja wè, kidonk pa gen doub.
- **Kontwolè → gateway:** kontwolè a voye config ak tikè yo kòm **eta ak yon nimewo revizyon** (`rev`), pa kòm kòmand. Gateway la di ki revizyon li genyen nan `hello`, epi kontwolè a voye sa ki manke. Konsa, yon gateway ki te offline 3 jou jwenn tout chanjman yo lè l retounen.

## 2. Adopsyon ak idantite

### 2.1 Etap adopsyon yo

1. **Nan dashboard la**, admin nan ale nan Sit → **Ajoute gateway**. Kontwolè a kreye yon liy `gateways` ak `status = 'pending'`, ansanm ak yon **kòd adopsyon**:
   - 8 karaktè, nan menm alfabè ak tikè yo (`7KQM-2XPA`);
   - valid pandan 24 è, pou yon sèl itilizasyon;
   - kontwolè a sere sèlman SHA-256 kòd la.
2. **Sou gateway la**:
   ```sh
   sudo netaccess-gateway adopt -controller https://ctrl.example.com -code 7KQM-2XPA
   sudo systemctl restart netaccess-gateway
   ```
3. Gateway la voye `POST /v1/adopt` an HTTPS, ak:
   - kòd la;
   - vèsyon lojisyèl li;
   - MAC WAN li;
   - hostname li.
4. **Kontwolè a verifye kòd la**: li dwe egziste, gateway la dwe toujou `pending`, e kòd la pa dwe ekspire. Apre sa, nan yon sèl tranzaksyon:
   - li jenere yon token (32 okte o aza) epi l sere SHA-256 li;
   - li mete `status = 'active'` epi l efase hash kòd la.

   Repons lan gen `gateway_id`, `token`, non sit la ak `ws_url`.
5. Gateway la sere idantite a **nan baz done SQLite li** (`gateway.db`, tab `controller`). Konsa, si yon moun efase baz done a, gateway la pèdi idantite l tou, e fòk li adopte ankò. Pa gen risk pou nimewo `seq` ak `rev` gateway la pa koresponn ak sa kontwolè a genyen.
6. `/v1/adopt` aksepte maksimòm 5 tantativ pa minit pa IP (menm prensip ak portal la). Yon kòd 8 karaktè gen 40 bit, kidonk ak limit sa a ak 24 è, pa gen chans pou yon moun devine l.

### 2.2 Token oswa sètifika?

| | **Token bearer** (rekòmande) | Sètifika kliyan (mTLS) | Kle Ed25519 + defi siyen |
|---|---|---|---|
| Konpleksite | Yon header | CA prive, CSR, renouvèlman | 2 mesaj anplis nan koneksyon an |
| Dèyè yon proxy TLS (Caddy, Cloudflare) | Mache | Proxy a dwe pase sètifika a (Cloudflare pa fè sa fasil) | Mache |
| Anile | Efase hash la nan Postgres | Fòk nou tcheke baz done a kanmenm (CRL twò lou) | Efase kle piblik la |
| Yon moun vòlè disk gateway la | Li gen token an | Li gen kle a | Li gen kle a |
| Yon moun vòlè baz done kontwolè a | Hash sèlman, pa itil | Sètifika piblik, pa itil | Kle piblik, pa itil |
| Ekspirasyon | Non (nou ka ajoute rotasyon pita) | Wi, fòk nou renouvle l | Non |

Ak yon TLS kòrèk, twa opsyon yo bay menm pwoteksyon kont menas nou konnen yo. Token an pi senp, e li mache dèyè nenpòt proxy. Si yon jou nou bezwen plis (pa egzanp, yon kle nan yon TPM), nou ka ajoute defi siyen an san chanje rès pwotokòl la.

### 2.3 Anile yon gateway

Nan dashboard la, admin nan ale nan Gateway → **Anile**. Kontwolè a:

1. mete `status = 'revoked'` ak `revoked_at`, epi l efase `token_hash`;
2. si gateway la konekte, voye `error {code: "revoked"}` epi fèmen koneksyon an ak kòd `4001`;
3. si gateway la offline, l ap jwenn `401` nan pwochen tantativ koneksyon an.

Rekòmandasyon pou sa gateway la fè lè l aprann li anile (K2):

- li efase idantite l (token an);
- li efase tikè kontwolè a te voye yo e ki **poko itilize**;
- li kite sesyon aktif yo fini, paske kliyan yo te peye;
- li refize nouvo login, e portal la montre "Gateway sa a pa aktive."

**Limit:** yon gateway yo vòlè e ki pa janm konekte ankò p ap janm konnen li anile. Li ka kontinye aksepte tikè li te deja genyen. Gade K10 (dat limit tikè).

### 2.4 Ranplase yon gateway

Anile ansyen an, epi ajoute yon nouvo nan menm sit la. Tikè yo se pou sit la, pa pou gateway la (4.2), kidonk nouvo gateway la resevwa yo tout nan premye `tickets.sync` li.

### 2.5 Mòd poukont li

Yon gateway ki pa adopte (pa gen idantite) mache egzakteman jan MVP a mache jodi a, ak `tickets create` lokal.

Lè l adopte, `tickets create` lokal refize, paske kontwolè a vin sèl sous tikè yo. Si gen de sous, yo ta ka kreye menm kòd la. Pou tikè lokal ki deja egziste nan moman adopsyon an, gade K11.

## 3. Pwotokòl

### 3.1 Anvlòp

Chak mesaj WebSocket se yon tèks JSON:

```json
{"type": "heartbeat", "data": {}}
```

- `type`: non mesaj la. `data`: chan mesaj la.
- Dat yo an RFC 3339 UTC (`"2026-12-05T14:03:00Z"`). Kantite okte yo se nonm antye.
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
| `config.push` | K → G | Apre `welcome` si config gateway la an reta, epi chak fwa config sit la chanje | `config.ack` |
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
| `tickets_rev` | Dènye revizyon tikè gateway la sere (0 = okenn) |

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
    {"id": "0193a5c2-0000-7000-8000-000000000001", "name": "1 è", "minutes": 60,
     "data_mb": 0, "down_kbps": 2048, "up_kbps": 512, "price_htg": 25}
  ]
}}
```

- Se yon **eta konplè**, pa yon diferans: gateway la ranplase tout config kontwolè a te voye anvan.
- `plans` la pou portal la ka montre pri yo (pita). Sou gateway la, limit yon tikè pa soti nan plan an: chak tikè pote pwòp limit li (`tickets.sync`).
- Gateway la:
  1. valide config la;
  2. sere l nan SQLite;
  3. aplike l: li rejenere konfig dnsmasq captive la epi l rechaje nftables **san koupe sesyon aktif yo**;
  4. reponn `config.ack`.

  Si yon etap echwe, gateway la kenbe ansyen config la epi l reponn `ok: false`.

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
    {"code": "KLTCSWDC", "minutes": 60, "data_mb": 0, "down_kbps": 2048, "up_kbps": 512,
     "revoked": false, "activated_at": null, "bytes_elsewhere": 0, "replaced_at": null}
  ]
}}
```

| Chan | Sans |
|---|---|
| `from_rev`, `to_rev` | Tikè ki gen `from_rev` < `rev` ≤ `to_rev` |
| `more` | Gen yon lòt paj apre sa a (maksimòm 1000 tikè pa mesaj) |
| `code`, `minutes`, `data_mb`, `down_kbps`, `up_kbps` | Yo pa janm chanje apre kreyasyon tikè a |
| `revoked` | Tikè a anile (ranbousman, erè). Gateway la fini sesyon an epi l refize kòd la. |
| `activated_at` | Premye login sou **nenpòt** gateway nan sit la |
| `bytes_elsewhere` | Done tikè a itilize sou **lòt** gateway yo |
| `replaced_at` | Lè dènye login sou yon lòt gateway te fèt. Si sesyon gateway sa a te kòmanse anvan, li fini l. |

Twa dènye chan yo diferan pou chak gateway (seksyon 4.4). Kontwolè a kalkile yo nan moman l ap voye mesaj la.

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
    "ended_at": "2026-12-05T14:00:02Z",
    "end_reason": "expired",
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
| `end_reason` | `expired`, `quota`, `replaced`, `revoked` |
| `bytes_up`, `bytes_down` | Total depi sesyon an kòmanse, pa yon diferans |

#### `usage.report` (G → K)

```json
{"type": "usage.report", "data": {
  "time": "2026-12-05T14:04:00Z",
  "sessions": [
    {"id": "6f1c2e9a-4b7d-4e2f-9a31-0c5d8e7f6a1b", "bytes_up": 1048576, "bytes_down": 52428800}
  ]
}}
```

- Chak chif se total yon sesyon aktif depi li kòmanse. Kontwolè a kalkile diferans lan ak dènye total li te genyen, epi l ajoute diferans sa a nan `usage` pou è kounye a. Si nouvo total la pa pi gwo, li pa fè anyen. Kidonk yon rapò ki repete pa gen danje.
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
| 4001 | Gateway la anile | Pase an eta "anile" (2.3) |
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
- **Bò kontwolè**, chak evènman trete nan yon tranzaksyon Postgres:
  - si `seq` ≤ `gateways.last_event_seq`, li sote evènman an;
  - sinon, li aplike evènman an epi l mete `last_event_seq = seq`.
- **Baz done gateway la retounen nan yon ansyen backup.** Si `welcome.last_event_seq` pi gran pase dènye `seq` gateway la te janm bay, gateway la avanse kontè li a. Konsa nouvo evènman yo pa sote.
- **Kapasite:** gen 2 evènman pa sesyon, kidonk 1000 sesyon pa jou bay 2000 liy pa jou. Yon gateway ka rete offline plizyè mwa.

## 4. Mòd offline ak konfli

### 4.1 Prensip

- Kontwolè a voye **tout** tikè valid yon sit bay chak gateway sit la, davans, depi li kreye yo.
- Login toujou fèt lokalman, jan sa ye jodi a. Gateway la pa mande kontwolè a pèmisyon, menm lè l konekte.
- Gateway la kenbe tikè yo, sesyon yo, dènye config la ak outbox la. Si l rekòmanse san entènèt, li kontinye ak sa l genyen.
- Lè gateway la rekonekte, li vide outbox la bay kontwolè a, e kontwolè a voye config ak tikè ki chanje yo. Pa gen yon "mòd offline" apa nan kòd la.

### 4.2 Yon tikè se pou yon sit

Yon tikè valid sou tout gateway yon sit, men pa sou lòt sit òganizasyon an (K3). Pifò sit ap gen yon sèl gateway, kidonk pou yo, konfli ant gateway pa posib. Konfli kapab rive sèlman nan yon sit ki gen plizyè gateway.

### 4.3 Konfli posib ak solisyon

| Ka | Sa ki rive | Solisyon |
|---|---|---|
| Menm tikè a sou 2 gateway nan menm sit la pandan youn oswa toude offline | Toude bay aksè, e chak konte pwòp tan ak done li | Lè rapò yo rive, kontwolè a fizyone eta tikè a (4.4) epi l voye l bay toude. Gateway ki gen sesyon ki pi ansyen an fini l (`replaced`), menm jan ak règ "yon aparèy pa tikè" ki la deja. |
| Kontwolè a anile yon tikè pandan gateway la offline | Gateway la kontinye aksepte l | Lè gateway la rekonekte, `tickets.sync` pote `revoked: true`, e sesyon an fini (`revoked`). |
| Config la chanje pandan gateway la offline | Gateway la kenbe ansyen config la | Lè l rekonekte, li resevwa `config.push` ak dènye `rev` la. |
| Kontwolè a kreye tikè pandan gateway la offline | Gateway la pa konnen yo, e kliyan an wè "Kòd sa a pa bon." | Pa gen solisyon offline. Se pou sa kontwolè a voye tikè yo **davans**. Dashboard la montre si chak gateway gen dènye tikè yo (`tickets_rev`): pa vann tikè yon gateway poko resevwa. |
| Kouran an koupe nan mitan yon sesyon | Sesyon an rete "aktif" nan SQLite | Sa deja jere: `Restore()` reaktive sesyon an oswa fini l. Outbox la pa pèdi anyen. |
| Lè gateway la pa bon | Tikè yo ekspire twò bonè oswa twò ta | Gade 4.5. |

### 4.4 Règ fizyon tikè yo

Apre chak `session.report` ak `usage.report`, kontwolè a kalkile eta global tikè a:

- **Aktivasyon:** `activated_at` se premye `started_at` sou nenpòt gateway. Tan an kòmanse ak premye login, kèlkeswa gateway la.
- **Done:** done itilize yo se sòm `bytes_up + bytes_down` tout sesyon tikè a, sou tout gateway yo.
- **Dènye login genyen:** sesyon ki gen `started_at` ki pi resan an kenbe tikè a, e lòt yo fini ak `replaced`.

Si tikè a gen sesyon sou plis pase yon gateway, kontwolè a ogmante `rev` li. Konsa chak gateway resevwa l nan `tickets.sync`, epi l aplike twa chan sa yo:

- `activated_at` global: gateway la pran min(lokal, global).
- `bytes_elsewhere`: gateway la tcheke `bytes_used + bytes_elsewhere` kont limit tikè a.
- `replaced_at`: si pwòp sesyon gateway la te kòmanse anvan, li fini l.

Yon tikè ki itilize sou yon sèl gateway pa voye okenn `tickets.sync` anplis, kidonk pa gen trafik pou granmesi.

**Pi gwo pèt posib:** pandan 2 gateway offline, yon tikè ka bay jiska 2 fwa tan l ak done l (3 fwa ak 3 gateway). Sa sispann lè toude rekonekte. Sa mande yon sit ki gen plizyè gateway, toude offline, ak yon kòd yo pataje, kidonk li ra.

Poukisa "dènye login genyen" olye "premye gateway la kenbe tikè a"? Se menm règ ak sa gateway la fè lokalman: yon telefòn ki chanje MAC aleyatwa li dwe ka rekonekte. Lòt opsyon an se K4.

### 4.5 Lè gateway la

Tikè yo depann de lè gateway la (`activated_at + minutes`).

- **Machin san RTC.** Kèk machin, tankou Raspberry Pi 4, pa gen RTC ak pil. Apre yon koupi kouran, lè a retounen sou dènye lè `systemd-timesyncd` te sere, epi l rete la jiskaske NTP mache. San entènèt, NTP pa janm mache.
- **Rezilta a.** Si yon kliyan konekte pandan lè a an reta, epi apre sa lè a sote pou pi devan, tikè a ka parèt ekspire twò bonè.
- **Sa kontwolè a fè.** Li kalkile `clock_skew_ms` ak `time` ki nan `hello` ak `heartbeat`. Dashboard la montre yon alèt si diferans lan depase 1 minit. Kontwolè a kenbe lè gateway la (`started_at`) jan li ye, ansanm ak `received_at` pa l.

Solisyon yo nan K5.

## 5. Modèl done Postgres

```sql
-- A customer account: one WiFi zone operator.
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
	token_hash          bytea UNIQUE, -- SHA-256, while active
	last_event_seq      bigint NOT NULL DEFAULT 0, -- last outbox event stored
	config_rev          bigint NOT NULL DEFAULT 0, -- last config.ack with ok
	tickets_rev         bigint NOT NULL DEFAULT 0, -- last tickets.ack
	version             text,
	last_seen_at        timestamptz,
	clock_skew_ms       integer,
	last_heartbeat      jsonb, -- data of the latest heartbeat, for the dashboard
	adopted_at          timestamptz,
	revoked_at          timestamptz,
	created_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE plans (
	id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	organization_id uuid NOT NULL REFERENCES organizations,
	name            text NOT NULL,
	minutes         integer NOT NULL CHECK (minutes > 0),
	data_mb         integer NOT NULL DEFAULT 0, -- 0 means unlimited
	down_kbps       integer NOT NULL DEFAULT 0, -- 0 means unlimited
	up_kbps         integer NOT NULL DEFAULT 0, -- 0 means unlimited
	price_htg       integer NOT NULL DEFAULT 0, -- whole gourdes
	archived_at     timestamptz,
	created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tickets (
	id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	code         text NOT NULL UNIQUE,
	site_id      uuid NOT NULL REFERENCES sites,
	plan_id      uuid NOT NULL REFERENCES plans,
	-- Copied from the plan: editing a plan does not change tickets already printed.
	minutes      integer NOT NULL,
	data_mb      integer NOT NULL,
	down_kbps    integer NOT NULL,
	up_kbps      integer NOT NULL,
	-- Merged from the reports of every gateway of the site.
	activated_at timestamptz,
	bytes_used   bigint NOT NULL DEFAULT 0,
	revoked_at   timestamptz,
	rev          bigint NOT NULL, -- taken from sites.tickets_rev; gateways sync by it
	created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tickets_site_rev ON tickets (site_id, rev);

CREATE TABLE sessions (
	id          uuid PRIMARY KEY, -- generated by the gateway
	gateway_id  uuid NOT NULL REFERENCES gateways,
	ticket_id   uuid NOT NULL REFERENCES tickets,
	mac         macaddr NOT NULL,
	ip          inet NOT NULL,
	started_at  timestamptz NOT NULL, -- gateway clock
	ended_at    timestamptz,
	end_reason  text,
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
```

Nòt:

- **Lòd `rev` yo.** Kontwolè a pa itilize yon `SEQUENCE` Postgres pou `rev`. Yon sequence bay nimewo nan lòd tranzaksyon yo *kòmanse*, pa nan lòd yo *fini*.

  Egzanp: tranzaksyon A pran 104, B pran 105, men B fini anvan. Yon gateway ka senkronize jiska 105 epi l pa janm wè 104.

  Solisyon an: `UPDATE sites SET tickets_rev = tickets_rev + n ... RETURNING tickets_rev` mete yon lock sou ranje sit la. Lock sa a fè tranzaksyon ki modifye tikè menm sit la pase youn apre lòt, kidonk `rev` yo parèt nan lòd.
- **Chan tikè yo se kach.** `tickets.activated_at` ak `tickets.bytes_used` soti nan tab `sessions`. Kontwolè a mete yo ajou nan menm tranzaksyon ak rapò a.
- **Plan yo chanje.** Lè yon plan chanje, `config_rev` tout sit òganizasyon an ogmante, paske plan yo nan `config.push`.
- **Pakèt tikè.** Tikè yo kreye ansanm gen menm `created_at` (lè tranzaksyon an kòmanse), kidonk paj enprime a ka jwenn yo san yon tab "pakèt".
- **Done `usage` pandan offline.** Done yon gateway offline yo tonbe nan è li rekonekte a, pa nan è yo te itilize a, paske `usage.report` bay total, pa istwa. Sa ase pou grafik, e total chak sesyon yo rete egzak.
- **Izolasyon ant òganizasyon.** Chak requêt pase pa `organization_id`. Tès yo verifye yon itilizatè òganizasyon A jwenn 404 pou tout resous òganizasyon B.
- **Volim.** 100 gateway ak 500 sesyon pa jou chak fè 50 000 liy pa jou nan `sessions`, oswa ~18 milyon pa ane. Postgres jere sa san pwoblèm. Nou ka divize tab la (partition) pita si sa nesesè.
- **Lè.** Tout dat yo sere an UTC. Dashboard la montre yo nan `timezone` sit la.

## 6. Stack teknik

| Pati | Chwa | Rezon | Sa nou pa pran |
|---|---|---|---|
| Backend | Go, menm vèsyon ak gateway la | Gateway la ak kontwolè a pataje tip mesaj yo (pake `protocol`): yon sèl definisyon, e tès JSON yo kouvri toude bò. Yon sèl binè estatik, menm zouti (`go test`, `make`). | Node/TypeScript: nou t ap gen pou ekri chak mesaj de fwa |
| HTTP | `net/http` stdlib (ServeMux ak metòd ak paramèt, depi Go 1.22) | Pa bezwen framework | Gin, Echo, Chi |
| WebSocket | `github.com/coder/websocket` | Ti bibliyotèk ki mache ak `context`, e yo kenbe l ajou (se ansyen `nhooyr.io/websocket` la) | gorilla/websocket: API pi ansyen, san `context` |
| Baz done | Postgres ≥ 17, driver `jackc/pgx/v5` | Done relasyonèl (òganizasyon → sit → gateway → tikè → sesyon), tranzaksyon pou fizyon tikè yo, lock ranje pou `rev`, anpil gateway k ap ekri an menm tan | SQLite: yon sèl ekriven alafwa, pa gen opsyon hosting jere |
| Migrasyon | Fichye SQL nimewote, nan binè a (`embed`), ak yon ti runner | Pa gen depandans | goose, golang-migrate |
| Requêt | SQL ekri alamen ak pgx | Senp e klè | ORM; sqlc ka vini pita |
| Dashboard | Go `html/template` + htmx, nan binè a (`embed`) | Yon sèl binè, pa gen Node. Paj yo lejè sou 3G/4G. Tèks Kreyòl yo dirèkteman nan template yo. | Next.js/React (K6) |
| Modpas | argon2id (`golang.org/x/crypto/argon2`) | Estanda jodi a | bcrypt |
| Sesyon dashboard | Cookie `HttpOnly; Secure; SameSite=Lax`, ak yon tab `user_sessions` | Nou ka dekonekte yon moun nenpòt ki lè | JWT: pi difisil pou anile |
| TLS | Caddy devan kontwolè a (Let's Encrypt otomatik) | WebSocket pase san pwoblèm, e token an pa bezwen TLS kliyan | `autocert` nan Go |
| Deplwaman | Imaj Docker (binè estatik) + Postgres | Menm bagay nan e2e ak nan pwodiksyon | — |

Estrikti repo a:

```
gateway/      netaccess/gateway (egziste deja)
controller/   netaccess/controller (nouvo)
protocol/     netaccess/protocol: tip mesaj yo ak tès JSON yo
go.work       pou devlopman lokal
```

`gateway/go.mod` ak `controller/go.mod` gen `replace netaccess/protocol => ../protocol`. Gateway la toujou bati sou Mac la (`make build`), kidonk imaj Docker e2e li a pa chanje.

## 7. Plan MVP Controller la

### 7.1 Anviwònman e2e

```
rezo Docker "netaccess-e2e"
 ├─ postgres    (imaj ofisyèl Postgres)
 ├─ controller  (imaj kontwolè a, TLS ak yon CA tès)
 └─ gateway     (konteynè privilegye ki egziste deja: netns upstream / gateway / client)
```

- **Wout la.** Gateway la rive sou kontwolè a atravè netns `upstream` la (NAT), menm jan ak yon vrè gateway dèyè CGNAT. Pa gen okenn wout soti nan kontwolè a pou rive sou gateway la.
- **TLS.** Script tès la kreye yon CA ak `openssl`. Gateway la fè l konfyans atravè varyab `SSL_CERT_FILE` (Go li l sou Linux), kidonk pa gen kòd espesyal pou tès la.
- **Koupe kontwolè a.** Yon règ `nft` nan netns `upstream` la bloke sèlman IP kontwolè a. Entènèt la rete.
- **API a.** Script tès la itilize API kontwolè a ak `curl`. Premye admin nan kreye ak `netaccess-controller admin create`.
- **Kòmand lan.** `make e2e-controller` nan `controller/` kouri tès yo. Li itilize yon script `docker run`, kidonk li pa bezwen Docker Compose.
- **Kondisyon pou fini yon etap.** `make test`, ansyen `make e2e` gateway la ak `make e2e-controller` dwe pase. Chak etap gen pwòp commit li.

### Etap 0: Fondasyon

- **Kontwolè:** modil Go, migrasyon, `/healthz`, CLI `admin create`, login API.
- **Pake `protocol`:** tout mesaj seksyon 3, ak tès JSON (ale-retou, chan ki pa konnen ignore).

**Tès e2e:**
1. Kontwolè a demare sou yon Postgres vid, migrasyon yo pase, e `/healthz` reponn 200.
2. Apre kontwolè a rekòmanse, migrasyon yo pa refè anyen.
3. Login admin ak bon modpas: 200. Ak move modpas: 401.

### Etap 1: Adopsyon, koneksyon, heartbeat, anile

- **Gateway:** CLI `adopt`, idantite nan SQLite, kliyan WebSocket, backoff, heartbeat.
- **Kontwolè:** `POST /v1/adopt`, hub WebSocket, `last_seen_at`, eta online/offline, anile.

**Tès e2e:**
1. API a kreye yon sit ak yon gateway, epi l bay yon kòd. Apre `netaccess-gateway adopt`, gateway la "online" nan API a nan mwens pase 5 s.
2. Kontwolè a refize:
   - menm kòd la yon dezyèm fwa;
   - yon kòd ki ekspire;
   - 6yèm move kòd la nan yon minit (429).
3. Apre kontwolè a rekòmanse, gateway la retounen online nan mwens pase 70 s.
4. Lè `upstream` bloke kontwolè a:
   - gateway la vin "offline" nan mwens pase 100 s;
   - kliyan an toujou ka konekte ak yon tikè lokal;
   - lè `upstream` debloke kontwolè a, gateway la retounen online.
5. Apre "Anile":
   - koneksyon an fèmen ak kòd 4001, e rekoneksyon an jwenn 401;
   - sa portal la fè apre sa depann de desizyon K2.

### Etap 2: Tikè (`tickets.sync`, plan)

- **Gateway:**
  - tikè ak `rev` nan SQLite;
  - chan `revoked`, `bytes_elsewhere` ak `replaced_at`;
  - `tickets create` lokal refize lè gateway la adopte;
  - tikè lokal yo trete selon K11.
- **Kontwolè:** plan, kreyasyon tikè an pakèt, anile tikè, `tickets.sync` ak paj.

**Tès e2e:**
1. Apre API a kreye yon plan ak 10 tikè, kliyan an konekte ak youn ladan yo (tape an miniskil), e li jwenn limit vitès plan an.
2. 5000 tikè rive (5 paj), e `tickets_rev` gateway la egal ak pa kontwolè a.
3. Kontwolè a bloke, API a kreye tikè, epi kontwolè a debloke. Tikè yo mache nan mwens pase 10 s apre rekoneksyon an.
4. Lè API a anile yon tikè ki aktif, sesyon an fini (`revoked`) nan mwens pase 15 s, e kliyan an tounen sou portal la.

### Etap 3: Rapò (`session.report`, `usage.report`, outbox)

- **Gateway:** outbox, UUID sesyon, rapò.
- **Kontwolè:** aplike evènman yo, `usage` pa è, fizyon tikè.

**Tès e2e:**
1. Apre yon login, sesyon an parèt nan API a nan mwens pase 5 s. Apre kliyan an telechaje 1 MB, done yo parèt nan mwens pase 70 s.
2. Pandan kontwolè a bloke, kliyan an fè 3 sesyon konplè (login jiska ekspirasyon). Apre debloke, API a montre egzakteman 3 sesyon, ak bon done yo, san doub.
3. Si kontwolè a mouri (`kill -9`) pandan l ap resevwa outbox la, epi l rekòmanse, pa gen pèt ni doub.
4. Si gateway la rekòmanse pandan l offline, outbox la toujou la apre.

### Etap 4: Config (`config.push`)

- **Gateway:** config kontwolè a nan SQLite. Li aplike walled garden ak `block_tethering` san koupe sesyon yo.
- **Kontwolè:** modifye sit la.

**Tès e2e:**
1. Apre API a ajoute yon domèn nan walled garden nan, yon kliyan ki poko konekte rive sou domèn nan nan mwens pase 15 s, e kontwolè a resevwa `config.ack ok`.
2. Yon kliyan ki konekte kenbe entènèt pandan chanjman an: yon `curl` k ap kouri pa koupe.
3. Ak yon config ki pa valid, gateway la voye `config.ack ok:false` epi l kenbe ansyen config la, e API a montre erè a.
4. Yon config ki chanje pandan gateway la offline rive lè l rekonekte.
5. Si gateway la rekòmanse san kontwolè, li kenbe dènye config la.

### Etap 5: Konfli ant 2 gateway

E2E a gen 2 konteynè gateway nan menm sit la, chak ak pwòp kliyan li.

**Tès e2e:**
1. Toude gateway yo offline, e yon tikè 60 min / 10 MB itilize sou toude: 4 MB sou A, epi 4 MB sou B.
   - Apre rekoneksyon an, kontwolè a montre `activated_at` = login ki pi bonè a, ak `bytes_used` = 8 MB.
   - Sesyon ki pi ansyen an fini ak `replaced`.
   - Apre 2 MB anplis sou gateway ki rete a, sesyon an fini ak `quota`.
2. Pandan toude gateway yo online, yon kliyan itilize yon tikè sou A, epi l konekte sou B. Sou B, tan ki rete a kontinye depi premye login sou A.

### Etap 6: Dashboard

- **Paj yo:**
  - login;
  - sit;
  - gateway: online/offline, dènye heartbeat, `tickets_rev` an reta;
  - plan;
  - tikè: kreye, enprime, anile;
  - sesyon;
  - grafik done pa è.
- Etap 1 a 5 bati API a. Dashboard la vini sou yon API ki deja estab e ki deja teste.

**Tès e2e** (HTTP, ak `curl`):
1. Login an mache.
2. Yon fòm san jeton CSRF refize.
3. Yon itilizatè òganizasyon A jwenn 404 pou resous òganizasyon B.
4. Paj enprime a gen kòd tikè yo.

Tès nan navigatè (Playwright) ka vini pita si nou bezwen yo.

## 8. Kesyon ki louvri

| # | Kesyon | Opsyon | Rekòmandasyon |
|---|---|---|---|
| K1 | Idantite gateway | Token / sètifika mTLS / kle Ed25519 | Token (2.2) |
| K2 | Sa yon gateway anile fè | (a) Efase token an ak tikè ki poko itilize, kite sesyon aktif yo fini, refize nouvo login. (b) Retounen an mòd poukont li, ak tikè lokal. | (a): yon gateway anile pa dwe ka vann aksè |
| K3 | Kote yon tikè valid | Yon sit / tout òganizasyon an (kliyan an ka itilize l nan plizyè zòn) / yon sèl gateway (pa gen konfli ditou) | Yon sit |
| K4 | Konfli ant gateway | Dènye login genyen / tikè a rete mare sou premye gateway la | Dènye login genyen (menm règ ak gateway la jodi a) |
| K5 | Lè gateway la san RTC | (a) Materyèl ak RTC ak pil. (b) Konte tan tikè yo ak yon kontè monotonik: tan pandan gateway la etenn pa konte. (c) Refize aktive tikè tank lè a pa senkronize, men sa bloke mòd offline apre yon koupi kouran. | (a) + (b). Men (b) chanje sans yon tikè: "60 minit itilizasyon" olye "60 minit depi premye login". Sa se yon desizyon biznis. |
| K6 | Dashboard | Go templates + htmx / Next.js-React | Go + htmx pou MVP a. API JSON la rete pwòp, kidonk yon frontend React oswa yon app mobil ka vini pita. Si w prefere Next.js paske w deja konnen l, di m. |
| K7 | Hosting | VPS (ki kote?), Postgres jere (Supabase, Neon) oswa Postgres sou menm VPS la, ak ki non domèn? | Yon VPS nan Miami oswa New York pou latans ak Ayiti, Postgres sou menm VPS la, backup chak jou |
| K8 | Plizyè òganizasyon | NetAccess se pou zòn pa w sèlman, oswa w ap vann li bay lòt operatè (SaaS)? | Modèl la gen `organizations` deja. MVP a ka kòmanse ak yon sèl òganizasyon san enskripsyon piblik. |
| K9 | Konbyen tan pou kenbe sesyon yo | MAC yo se done pèsonèl | 90 jou pou detay sesyon yo, `usage` pa è pou tout tan |
| K10 | Dat limit tikè | Pa gen limit / "itilize l anvan N jou" (`valid_until`) | Ajoute l: sa limite valè tikè ki sou yon gateway yo vòlè, e tikè papye ki pèdi |
| K11 | Tikè lokal ki egziste lè yon gateway adopte | Efase yo / enpòte yo nan kontwolè a | Efase yo: pa gen gateway an pwodiksyon jodi a |
