# NetAccess Controller

Kontwolè santral NetAccess la: dashboard, API ak baz done Postgres. Konsepsyon an nan [docs/controller-konsepsyon.md](../docs/controller-konsepsyon.md).

**Kote nou ye:** Etap 5.
- Migrasyon Postgres yo, `/healthz`, login API ak `audit_log` (Etap 0).
- TLS: sètifika pa l ak anprent li (mòd lokal), oswa Let's Encrypt (mòd cloud).
- Sit ak gateway, adopsyon, WebSocket gateway yo (online/offline, heartbeat), anile (Etap 1).
- Plan, pakèt tikè, anile tikè, ak `tickets.sync` bay gateway yo (Etap 2).
- Rapò sesyon (`session.report` atravè outbox gateway la, `usage.report` chak minit), done pa è nan `usage`, fizyon tikè ki itilize sou plizyè gateway, retansyon 90 jou (Etap 3). `activated_at` yon tikè soti nan lè login nan dapre kontwolè a: lè gateway la korije ak `clock_skew_ms` li.
- Mòd itilizasyon: `seconds_used` tikè yo se sòm tan konekte sou tout gateway sit la (Etap 4). Kanpe, Kontinye ak kanpe otomatik fèt sou gateway la.
- Config sit la (`config.push`): walled garden, `block_tethering` ak plan yo. Gateway yo aplike l san koupe sesyon yo, epi yo reponn `config.ack`; API a montre yon refi (Etap 5).

## Devlopman (sou Mac la)

```sh
make test            # tès inite
make build           # bin/netaccess-controller-linux (ARCH=arm64 pa defo sou Apple Silicon)
make e2e-controller  # Postgres + kontwolè + yon gateway nan Docker (bezwen Docker/Colima ak jq)
make e2e-dashboard   # Postgres + kontwolè nan Docker, dashboard la teste ak curl (san gateway)
```

Pake mesaj yo (`../protocol`) pataje ak gateway la. `go.work` nan rasin repo a mete twa modil yo ansanm.

## Konfig

Pou enstale kontwolè a sou Debian 13 (Postgres, systemd, backup), gade [docs/enstalasyon.md](../docs/enstalasyon.md). Script `install-controller.sh` la ekri fichye konfig la pou ou.

`/etc/netaccess/controller.json`:

```json
{
  "listen": ":443",
  "tls": "self",
  "hosts": ["192.168.1.10"],
  "database_url": "postgres:///netaccess?host=/run/postgresql",
  "data_dir": "/var/lib/netaccess-controller"
}
```

- `hosts`: non ak adrès IP gateway yo itilize pou rive sou kontwolè a. Sètifika a fèt pou yo.
- `tls`:
  - `"self"` (mòd lokal): kontwolè a fè pwòp sètifika l. Gateway yo verifye anprent kle li (`pin`).
  - `"acme"` (mòd cloud): sètifika Let's Encrypt, ak `hosts` ki se non domèn (pa IP) ak `"acme_email"` si w vle. Let's Encrypt dwe ka rive sou pò 443 la (defi `tls-alpn-01`). Sètifika yo nan `data_dir/acme`.
- Premye non nan `hosts` la se adrès kòmand `adopt` la.
- `data_dir` kenbe kle TLS la (`tls.key`, mòd 600). Fè backup li ansanm ak Postgres: si l pèdi, anprent lan chanje, e tout gateway yo dwe adopte ankò.

## Kòmand

```sh
netaccess-controller run                          # sèvè a (li aplike migrasyon yo lè l demare)
netaccess-controller admin create -org "WiFi Delmas" -email admin@example.com
netaccess-controller pin                          # anprent sètifika a, pou gateway yo
```

`admin create` mande modpas la (minimòm 8 karaktè) de fwa. Nan yon script, li li premye liy stdin. MVP a gen yon sèl òganizasyon, kidonk yon dezyèm `admin create` refize.

## Dashboard

Dashboard la nan menm binè a, sou menm adrès ak API a: `https://<host>/`. Login an se menm kont ak API a (`admin create`).

| Paj | Wòl | Sa l fè |
|---|---|---|
| `/login` | tout | Konekte. Bouton **Dekonekte** a efase sesyon an. |
| `/sites` | tout | Lis sit yo, ak konbyen gateway an liy. Owner ak admin ka kreye yon sit. |
| `/sites/{id}` | tout | Gateway sit la: an liy oswa pa an liy, dènye heartbeat, diferans lè (alèt si l depase 1 minit), vèsyon. Lis la rechaje chak 30 s. Owner ak admin ka ajoute yon gateway: paj la bay kòmand `adopt` la ak `-pin`. Tout moun ka kreye yon pakèt tikè. |
| `/batches/{id}/print` | tout | Tikè pakèt la, 2 kolòn sou A4: kòd, plan, pri, `valid_until`. |
| `/plans` | tout (owner, admin pou modifye) | Plan yo; kreye ak modifye yon plan |
| `/tickets` | tout (owner, admin pou anile) | Chèche yon tikè ak kòd li, wè eta l, anile l |

- Tèks yo an kreyòl. Paj yo pa itilize ni framework JS ni CDN: htmx (2.0.11, lisans 0BSD) ak CSS la nan binè a (`internal/api/web`). Yo voye yo konprese ak gzip, e navigatè a kenbe yo nan cache pou yon ane.
- Chak fòm gen yon jeton CSRF. Pou fòm login nan, jeton an nan yon cookie `__Host-` (pa gen sesyon ankò); apre login, jeton an soti nan cookie sesyon an. Yon fòm san bon jeton an jwenn 403.
- Dat yo parèt nan fizo orè sit la (`America/Port-au-Prince` pa defo).
- Chak fwa yon moun louvri paj enprime yon pakèt, `audit_log` resevwa `ticket_batch.print`. Premye fwa a mete `printed_at`.
- Travay chak jou retansyon an efase tou sesyon dashboard ki ekspire yo.

## API

Tout wout yo eksepte `/healthz`, `/v1/login` ak `/v1/adopt` bezwen cookie login lan.

| Wout | Wòl | Sa l fè |
|---|---|---|
| `POST /v1/login`, `GET /v1/me` | tout | Login (5 echèk pa minit pa IP) |
| `POST /v1/logout` | tout | Efase sesyon an ak cookie a (204) |
| `POST /v1/sites` | owner, admin | Kreye yon sit: `{"name": "..."}` |
| `PATCH /v1/sites/{id}` | owner, admin | Chanje `{"name", "walled_garden", "block_tethering"}`. Gateway sit la ki konekte resevwa nouvo config la touswit (`config.push`). |
| `POST /v1/sites/{id}/gateways` | owner, admin | Ajoute yon gateway. Repons lan gen `adoption_code` (valid 24 è, yon sèl fwa), `pin` ak `adopt_command`. |
| `GET /v1/gateways/{id}` | tout | Eta gateway la: `status`, `online`, `last_seen_at`, `clock_skew_ms`, `last_heartbeat`, `config_rev`, `site_config_rev`, `config_error`… |
| `POST /v1/gateways/{id}/revoke` | owner, admin | Anile gateway la. Si l konekte, koneksyon an fèmen ak kòd 4001; sinon, li resevwa 4001 lè l rekonekte. |
| `POST /v1/plans` | owner, admin | Kreye yon plan: `{"name", "minutes", "time_mode", "idle_pause_minutes", "idle_threshold_kb_per_min", "data_mb", "down_kbps", "up_kbps", "price_htg"}`. Pa defo: `continuous`, 5, 20, e 0 pou rès yo (san limit, gratis). |
| `GET /v1/plans` | tout | Plan ki pa achive yo |
| `PATCH /v1/plans/{id}` | owner, admin | Chanje chan yo bay yo. Tikè ki deja kreye yo kenbe limit ak pri yo. |
| `POST /v1/sites/{id}/ticket-batches` | owner, admin, seller | Kreye `{"plan_id", "count"}` tikè (1 a 10 000), ak `"valid_until"` si w vle (90 jou pa defo). Repons lan gen kòd yo. Gateway sit la ki konekte resevwa yo touswit. |
| `GET /v1/tickets/{code}` | tout | Yon tikè (kòd la ka gen tirè, an miniskil) |
| `POST /v1/tickets/{code}/revoke` | owner, admin | Anile yon tikè. Gateway yo fini sesyon l epi yo refize l. |
| `GET /v1/tickets/{code}/sessions` | tout | Sesyon tikè a sou tout gateway sit la: MAC, IP, `started_at`, `ended_at`, `end_reason`, `seconds`, okte |
| `POST /v1/adopt` | gateway | Gateway la bay kòd la epi l resevwa token li (5 kòd enkonu pa minit pa IP) |
| `GET /v1/gateway/ws` | gateway | WebSocket gateway yo (token bearer) |

Chak aksyon (`site.create`, `gateway.add`, `gateway.revoke`, `plan.create`, `plan.update`, `ticket_batch.create`, `ticket.revoke`) ekri nan `audit_log`.

Yon gateway ki prezante yon token kontwolè a pa konnen jwenn `401`. Sa pa anile l: li kenbe token li epi l eseye ankò chak èdtan. Si w retabli yon backup Postgres ki pi vye pase yon adopsyon, retabli tou liy gateway la, oswa adopte gateway la ankò.
