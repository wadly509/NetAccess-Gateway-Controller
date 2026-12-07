# NetAccess Gateway

Pwogram Go ki kouri sou machin Linux ki ant entènèt la (WAN) ak rezo WiFi kliyan yo (LAN).
Li mache poukont li, ak tikè lokal nan SQLite. Depi vèsyon 0.2.0, li ka adopte yon NetAccess Controller (gade [Kontwolè](#kontwolè) pi ba).

## Sa l fè

- **DHCP/DNS**: de dnsmasq. Tout demann DNS (menm sa ki ale sou 8.8.8.8) voye sou youn nan de rezolvè sa yo, selon kliyan an konekte oswa non:
  - **Rezolvè nòmal** (pò 53, ak DHCP): pou kliyan ki konekte.
  - **Rezolvè captive** (pò 5300): pou kliyan ki poko konekte. Li reponn tout non ak `10.10.0.1` (TTL 1 s), epi l pa voye okenn demann nan upstream, eksepte domèn ki nan `walled_garden`. Kidonk yon tinèl DNS (iodine, elatriye) pa ka rive jwenn sèvè l.
  - **Limit vitès DNS**: chak IP ki poko konekte gen dwa 10 demann/s, apre yon rafal 50. Rès yo jete.
- **Walled garden**: rezolvè captive la mete IP domèn `walled_garden` yo nan set nftables `walled_garden` la (`nftset=`). Kliyan ki poko konekte yo ka rive sou IP sa yo sou TCP 80 ak 443, san redireksyon sou portal la. Chak IP soti nan set la apre 1 è (`timeout 1h`). Konsa, si yon domèn chanje IP, ansyen IP a (ki ka vin pou yon lòt sit) pa rete louvri.
- **Captive portal**: tout trafik HTTP (pò 80) yon aparèy ki poko konekte rive sou portal la, swa paske DNS la bay adrès gateway la, swa atravè yon redireksyon nftables.
  Tès koneksyon Android (`generate_204`), iOS (`hotspot-detect.html`) ak Windows (`connecttest.txt`) resevwa yon redireksyon 302, kidonk telefòn nan louvri portal la poukont li.
  HTTPS (443) refize touswit (TCP reset) pou telefòn nan pa rete ap tann.
- **Limit login**: chak IP gen dwa 5 kòd ki pa bon pa minit sou `/login`. Apre sa, portal la refize tout tantativ, menm yon bon kòd, jiskaske minit lan pase. Li montre yon mesaj an Kreyòl.
- **Rezo prive bò WAN an**: kliyan yo pa ka rive sou `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` ak `100.64.0.0/10` atravè WAN an (routè ISP a, lòt kliyan nan yon CGNAT), menm apre login.
- **WAN an pa gen okenn sèvis**: sou WAN an, gateway la aksepte sèlman repons pou pwòp koneksyon pa l (`ct state established,related`). SSH (tcp 22) louvri sèlman si `"wan_ssh": true`.
- **Tikè**: kòd 8 karaktè. Tan an kòmanse depi premye koneksyon an. Gen limit done (MB) ak limit vitès desann/monte si w vle.
- **Yon aparèy pa tikè**: si yon moun antre menm kòd la sou yon lòt aparèy (oswa telefòn nan chanje MAC aleyatwa li), tikè a deplase sou nouvo aparèy la, epi ansyen an dekonekte.
- **Limit vitès**: HTB (`tc`). Download la limite sou kat LAN, upload la sou kat WAN. nftables mete klas tc a nan `skb->priority`, kidonk pa gen filtè tc pou jere.
- **Kontaj done**: kontè nftables pou chak kliyan, li chak 10 segonn epi sove nan baz done a.
- **Blokaj pataj koneksyon** (`block_tethering`): pake ki gen TTL ki pa 64 oswa 128 (sa vle di yo pase nan yon lòt routè, tankou hotspot yon telefòn) bloke.
- **Rekòmanse**: si gateway la rekòmanse, sesyon ki te aktif yo retounen otomatikman.
- **Kontwolè**: apre adopsyon, gateway la ouvri yon WebSocket TLS ak kontwolè a epi l kenbe l louvri (heartbeat chak 30 s, rekoneksyon ak backoff). Login kliyan yo pa janm tann kontwolè a.

## Devlopman (sou Mac la)

```sh
make test   # tès inite
make build  # bin/netaccess-gateway-linux (ARCH=arm64 pa defo sou Apple Silicon, ARCH=amd64 pou yon PC)
make e2e    # tès konplè nan yon konteynè Debian 13 (bezwen Docker/Colima ak entènèt)
```

`make e2e` teste tout bagay ansanm:
- DHCP;
- rezolvè captive: tout non bay `10.10.0.1`, yon demann TXT pa janm soti sou WAN an, yon rafal demann jete;
- walled garden: `https://www.wikipedia.org` louvri anvan login, `https://example.com` refize;
- redireksyon tès captive yo, ak limit login (6yèm kòd fo a bloke);
- login, DNS ak entènèt apre login;
- rezo prive bò WAN an bloke apre login, e WAN an pa ka rive sou `10.10.0.1:80` ak `:53`;
- blokaj TTL, limit vitès, kontaj done ak ekspirasyon tikè.

Konteynè a gen 3 network namespace: `upstream` (routè ISP a, `192.168.100.1`, ak entènèt), gateway la, ak `client`. Tès la pran apeprè 3 minit.

## Enstalasyon sou VM Debian 13 (UTM)

Pou konekte VM Gateway la ak VM Kliyan an sou yon rezo LAN prive, gade [docs/utm-lan.md](../docs/utm-lan.md).

Pou yon enstalasyon pwodiksyon (script, systemd, backup), gade [docs/enstalasyon.md](../docs/enstalasyon.md).

1. Pake yo (`dnsmasq-base` sèlman, pa `dnsmasq`, paske pake sa a lanse pwòp sèvis li ki pran pò 53):
   ```sh
   sudo apt install nftables iproute2 dnsmasq-base
   ```
2. Kopye binè a ak konfig la:
   ```sh
   sudo install -m 755 netaccess-gateway-linux /usr/local/bin/netaccess-gateway
   sudo mkdir -p /etc/netaccess
   sudo cp deploy/gateway.example.json /etc/netaccess/gateway.json
   ```
   Chanje `wan_interface` ak `lan_interface` nan `/etc/netaccess/gateway.json` (gade non kat yo ak `ip link`).
   Pa bay kat LAN nan okenn adrès nan `/etc/network/interfaces`: se gateway la ki mete `lan_address` sou li.
   Si w administre gateway la pa SSH atravè WAN an (pa egzanp depi Mac la nan UTM), mete `"wan_ssh": true`. Sinon SSH ap bloke depi gateway la demare.
3. Sèvis systemd:
   ```sh
   sudo cp deploy/netaccess-gateway.service /etc/systemd/system/
   sudo systemctl enable --now netaccess-gateway
   journalctl -u netaccess-gateway -f
   ```

## Kontwolè

Paj **Ajoute gateway** kontwolè a (oswa API a) bay kòmand adopsyon an. Kouri l sou gateway la, epi rekòmanse gateway la:

```sh
sudo netaccess-gateway adopt -controller https://192.168.1.10 -code 7KQM-2XPA -pin M3QX-7KA2-…
sudo systemctl restart netaccess-gateway
```

- **Ak `-pin`** (kontwolè lokal ak sètifika pa l): gateway la verifye anprent kle kontwolè a anvan l voye kòd la. Apre sa, nan chak koneksyon, li konpare sèlman anprent kle a: li pa gade ni dat sètifika a ni non an, paske lè yon Pi san RTC ka fo.
- **San `-pin`**: si sètifika a soti nan yon CA piblik (kontwolè nan cloud), adopsyon an fèt san kesyon. Sinon, `adopt` montre anprent lan epi l mande `yes/no`: konpare l ak anprent ki sou dashboard la anvan w reponn.
- Idantite a (token, anprent) nan `gateway.db`. Si w efase baz done a, fòk ou adopte ankò.
- **Tikè**: `adopt` efase tikè lokal yo ak sesyon yo, epi kontwolè a voye tikè sit la (`tickets.sync`, paj 1000 tikè). Nouvo tikè ak tikè anile rive touswit si gateway la konekte, oswa lè l rekonekte. Yon gateway adopte refize `tickets create`.
- **Anile**: se sèlman lè kontwolè a voye kòd fèmen `4001` (oswa `error revoked`) sou yon koneksyon otantifye. Gateway la efase token li ak tikè ki poko aktive, sesyon aktif yo kontinye, men tout nouvo login jwenn "Gateway sa a pa aktive.", menm apre yon rekòmansman. Yon nouvo `adopt` retire eta sa a.
- **Rapò**: chak sesyon ki kòmanse oswa fini ekri yon evènman nan tab `outbox` la, nan menm tranzaksyon ak sesyon an. Gateway la voye yo bay kontwolè a an lòd, epi l efase yo sèlman apre `events.ack`. Si l offline (menm si l rekòmanse), evènman yo tann nan `gateway.db`. Chak minit, li voye total sesyon aktif yo tou (`usage.report`).
- **Config**: kontwolè a voye config sit la (`config.push`): walled garden, `block_tethering` ak plan yo. Li ranplase `walled_garden` ak `block_tethering` fichye `gateway.json` la. Gateway la aplike sèlman sa ki chanje, san koupe sesyon yo: li rekòmanse sèlman rezolvè captive la, epi l ranplase sèlman chèn nftables `from_client` la. Si yon etap echwe, li kenbe ansyen config la epi l reponn `ok: false`. Li kenbe dènye config la nan `gateway.db`, menm apre yon rekòmansman san kontwolè.
- **HTTP 401** (kontwolè a pa konnen token an, pa egzanp apre yo retabli baz done l): gateway la **pa** anile. Li kenbe token an ak tikè li yo, login yo kontinye, li ekri yon avètisman nan log la epi l eseye ankò chak èdtan. Lè kontwolè a rekonèt li ankò, li retounen nòmal.

## Tikè

```sh
sudo netaccess-gateway tickets create -n 10 -minutes 60 -mb 500 -down 2048 -up 512
sudo netaccess-gateway tickets list
```

`-down` ak `-up` an kbit/s, `0` = san limit. `tickets create` mache sèlman sou yon gateway ki pa adopte.

- Tikè kontwolè a gen yon `valid_until` (90 jou pa defo): apre dat sa a, yon tikè ki poko aktive jwenn "Tikè sa a pa valid ankò.".
- Lè l demare epi chak jou, gateway la efase tikè ki fini depi plis pase 30 jou e ki gen `valid_until` ki pase (anvan sa, yo jwenn "Tikè sa a ekspire."). Yon tikè lokal pa gen `valid_until`, kidonk li efase apre 30 jou.
- **Mòd itilizasyon** (tikè kontwolè a sèlman): tan an konte sèlman pandan yon sesyon aktif, ak revèy monotonik la. Tan pandan gateway la etenn pa konte. Tan yo itilize sou lòt gateway sit la (`seconds_elsewhere`) konte tou.
  - Paj "Ou konekte" a gen yon bouton **Kanpe** (`POST /pause`): sesyon an fini ak `paused`, e paj la montre tan ki rete a.
  - Portal la refize (`403`) yon `POST` (`/login`, `/continue`, `/pause`) ki pa soti nan pwòp paj li: `Origin` (oswa `Referer`, si pa gen `Origin`) dwe `http://<lan_ip>`.
  - Portal la sonje kòd la nan yon cookie (`code`, `HttpOnly`, `SameSite=Lax`, jiska `valid_until`). Bouton **Kontinye** a (`POST /continue`) rekonekte san kòd la. Fòm kòd la toujou la si navigatè a efase cookie a.
  - **Kanpe otomatik:** sesyon an fini ak `idle` apre `idle_pause_minutes` minit youn dèyè lòt ak mwens pase `idle_threshold_kb_per_min` KB (toude direksyon). `0` minit = janm.
  - Apre `valid_until`, yon tikè an pòz pa ka rekonekte, men yon sesyon ki aktif kontinye jiska limit li.

## Limit nou konnen

- **Walled garden la travay pa IP**: si yon domèn nan `walled_garden` pataje IP li ak lòt sit (CDN), sit sa yo ap louvri tou anvan login. Lè gateway la rekòmanse, set la vid jiskaske yon kliyan rezoud domèn nan ankò.
- **Walled garden: 1 è apre premye ajout la**: lè dnsmasq ajoute yon IP ki deja nan set la, tan an pa rekòmanse (teste sou kernel 6.8 nan e2e a). IP a soti 1 è apre premye fwa li antre, menm si kliyan yo toujou ap itilize l, epi li retounen lè dnsmasq rezoud domèn nan ankò. Pandan ti tan sa a, yon kliyan ki gen ansyen repons DNS la nan kach li ka pa rive sou sit la.
- **IPv6 sou WAN an**: règ "repons sèlman" an bloke tou mesaj IPv6 Neighbor Discovery yo, kidonk gateway la pa gen IPv6 sou WAN an. Li itilize IPv4 pou tout bagay.
- **DHCP sou WAN an** poko teste: nan e2e a, WAN an gen yon adrès fiks. Kliyan DHCP yo resevwa premye repons yo atravè yon socket raw (anvan nftables), e renouvèlman yo se repons pou pwòp demann gateway la, kidonk yo ta dwe pase. Fòk nou verifye sa nan UTM, kote WAN an pran adrès li pa DHCP.
- **Kach DNS apre login**: anvan login, tout non bay `10.10.0.1` ak yon TTL 1 s. Yon aparèy ki pa respekte TTL la ka toujou tonbe sou portal la pandan kèk segonn apre login.
- **Menm koneksyon UDP**: nftables kenbe chwa rezolvè a pou chak koneksyon (conntrack, ~30 s). Si yon kliyan reitilize menm pò sous la jis apre login, li ka rete sou rezolvè captive la pou kèk segonn. Pifò sistèm chanje pò sous pou chak demann.
- **MAC kopye**: yon aparèy ki kopye ni IP ni MAC yon kliyan ki konekte ka pase. Pa gen solisyon konplè sou rezo L2.
- **TTL**: yon telefòn ki rooted ka chanje TTL li pou kache pataj koneksyon an.
- **IPv6** bloke sou LAN an (dnsmasq bay IPv4 sèlman).
- **Opsyon DHCP 114 (RFC 8910)** pa aktive: API a dwe an HTTPS ak yon sètifika valid, kidonk fòk nou gen yon domèn.
- Gateway la bezwen yon kernel ≥ 6.3 ak nftables ≥ 1.0.8 (`destroy element`). Debian 13 bon.
