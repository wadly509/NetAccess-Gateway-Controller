# NetAccess Controller

Kontwolè santral NetAccess la: dashboard, API ak baz done Postgres. Konsepsyon an nan [docs/controller-konsepsyon.md](../docs/controller-konsepsyon.md).

**Kote nou ye:** Etap 0 (fondasyon).
- Migrasyon Postgres yo.
- `/healthz`.
- Login API ak `audit_log`.
- Sètifika TLS pa l ak anprent li.

Gateway yo poko konekte: sa se Etap 1.

## Devlopman (sou Mac la)

```sh
make test            # tès inite
make build           # bin/netaccess-controller-linux (ARCH=arm64 pa defo sou Apple Silicon)
make e2e-controller  # Postgres + kontwolè nan Docker (bezwen Docker/Colima)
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
- `tls`: sèlman `"self"` pou kounye a. `"acme"` (Let's Encrypt) ap vini nan Etap 1.
- `data_dir` kenbe kle TLS la (`tls.key`, mòd 600). Fè backup li ansanm ak Postgres: si l pèdi, anprent lan chanje, e tout gateway yo dwe adopte ankò.

## Kòmand

```sh
netaccess-controller run                          # sèvè a (li aplike migrasyon yo lè l demare)
netaccess-controller admin create -org "WiFi Delmas" -email admin@example.com
netaccess-controller pin                          # anprent sètifika a, pou gateway yo
```

`admin create` mande modpas la (minimòm 8 karaktè) de fwa. Nan yon script, li li premye liy stdin. MVP a gen yon sèl òganizasyon, kidonk yon dezyèm `admin create` refize.
