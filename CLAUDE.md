# NetAccess

Sistèm WiFi Zone 100% endepandan (tankou Omada, men pa nou). Pa gen MikroTik, Omada, ni okenn sistèm konpayi.

## 3 pwodwi
1. **NetAccess Gateway** (Go, Linux): DHCP/DNS, firewall nftables, redireksyon captive portal,
   repons tès captive (Android/iOS/Windows), limit vitès (tc), kontaj done, sesyon ak tan,
   mòd offline (tikè kenbe lokalman).
2. **NetAccess Controller**: dashboard, API, baz done, editè portal, tikè, lavant, peman (MonCash/NatCash pita).
   Kominike ak gateway yo atravè WebSocket TLS. Pa gen RADIUS.
3. **NetAccess AP Agent** (pita): ajan sou AP OpenWrt pou adopsyon otomatik.

## Anviwònman devlopman
- Mac Apple Silicon (arm64). Pa gen materyèl kounye a.
- VM yo nan UTM (VirtualBox pa bon sou arm64), Debian 13 arm64.
- VM 1: Gateway (Debian, 2 kat rezo: WAN + rezo entèn)
- VM 2: Kliyan (Linux desktop; Android-x86 pa mache sou arm64)
- Tès otomatik: `make test` ak `make e2e` nan `gateway/` (e2e = konteynè Debian 13 nan Docker/Colima, kliyan an nan yon network namespace)

## Desizyon
- DHCP/DNS: dnsmasq (pake `dnsmasq-base`). Gateway Go a ekri konfig la epi l lanse dnsmasq.
- Etap 1: Gateway MVP san Controller (tikè lokal nan SQLite).

## Defi pou trete
HTTPS (pa entèsepte, sèvi ak tès captive), MAC aleyatwa, bypass DNS, pataj koneksyon.

## Lang
Repons ak dokimantasyon an Kreyòl ayisyen. Kòd ak kòmantè an anglè.
