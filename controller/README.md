# NetAccess Controller

Kontwolè santral NetAccess la: dashboard, API ak baz done Postgres. Konsepsyon an nan [docs/controller-konsepsyon.md](../docs/controller-konsepsyon.md).

**Kote nou ye:** Etap 1.
- Migrasyon Postgres yo, `/healthz`, login API ak `audit_log` (Etap 0).
- TLS: sètifika pa l ak anprent li (mòd lokal), oswa Let's Encrypt (mòd cloud).
- Sit ak gateway, adopsyon, WebSocket gateway yo (online/offline, heartbeat), anile (Etap 1).

Tikè kontwolè a ak rapò yo vini nan Etap 2 ak 3.

## Devlopman (sou Mac la)

```sh
make test            # tès inite
make build           # bin/netaccess-controller-linux (ARCH=arm64 pa defo sou Apple Silicon)
make e2e-controller  # Postgres + kontwolè + yon gateway nan Docker (bezwen Docker/Colima ak jq)
```

Pake mesaj yo (`../protocol`) pataje ak gateway la. `go.work` nan rasin repo a mete twa modil yo ansanm.

## Konfig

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

## API

Tout wout yo eksepte `/healthz`, `/v1/login` ak `/v1/adopt` bezwen cookie login lan.

| Wout | Wòl | Sa l fè |
|---|---|---|
| `POST /v1/login`, `GET /v1/me` | tout | Login (5 echèk pa minit pa IP) |
| `POST /v1/sites` | owner, admin | Kreye yon sit: `{"name": "..."}` |
| `POST /v1/sites/{id}/gateways` | owner, admin | Ajoute yon gateway. Repons lan gen `adoption_code` (valid 24 è, yon sèl fwa), `pin` ak `adopt_command`. |
| `GET /v1/gateways/{id}` | tout | Eta gateway la: `status`, `online`, `last_seen_at`, `clock_skew_ms`, `last_heartbeat`… |
| `POST /v1/gateways/{id}/revoke` | owner, admin | Anile gateway la. Si l konekte, koneksyon an fèmen ak kòd 4001. |
| `POST /v1/adopt` | gateway | Gateway la bay kòd la epi l resevwa token li (5 kòd enkonu pa minit pa IP) |
| `GET /v1/gateway/ws` | gateway | WebSocket gateway yo (token bearer) |

Chak aksyon (`site.create`, `gateway.add`, `gateway.revoke`) ekri nan `audit_log`.
