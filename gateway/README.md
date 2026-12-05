# NetAccess Gateway

Pwogram Go ki kouri sou machin Linux ki ant entènèt la (WAN) ak rezo WiFi kliyan yo (LAN).
Vèsyon sa a (MVP) mache poukont li, san Controller: tikè yo kreye epi kenbe lokalman nan SQLite.

## Sa l fè

- **DHCP/DNS**: li ekri konfig dnsmasq la epi li lanse l. Tout demann DNS (menm sa ki ale sou 8.8.8.8) voye sou dnsmasq gateway la.
- **Captive portal**: tout trafik HTTP (pò 80) yon aparèy ki poko konekte voye sou paj portal la.
  Tès koneksyon Android (`generate_204`), iOS (`hotspot-detect.html`) ak Windows (`connecttest.txt`) resevwa yon redireksyon 302, kidonk telefòn nan louvri portal la poukont li.
  HTTPS (443) refize touswit (TCP reset) pou telefòn nan pa rete ap tann.
- **Tikè**: kòd 8 karaktè. Tan an kòmanse depi premye koneksyon an. Gen limit done (MB) ak limit vitès desann/monte si w vle.
- **Yon aparèy pa tikè**: si yon moun antre menm kòd la sou yon lòt aparèy (oswa telefòn nan chanje MAC aleyatwa li), tikè a deplase sou nouvo aparèy la, epi ansyen an dekonekte.
- **Limit vitès**: HTB (`tc`). Download la limite sou kat LAN, upload la sou kat WAN. nftables mete klas tc a nan `skb->priority`, kidonk pa gen filtè tc pou jere.
- **Kontaj done**: kontè nftables pou chak kliyan, li chak 10 segonn epi sove nan baz done a.
- **Blokaj pataj koneksyon** (`block_tethering`): pake ki gen TTL ki pa 64 oswa 128 (sa vle di yo pase nan yon lòt routè, tankou hotspot yon telefòn) bloke.
- **Rekòmanse**: si gateway la rekòmanse, sesyon ki te aktif yo retounen otomatikman.

## Devlopman (sou Mac la)

```sh
make test   # tès inite
make build  # bin/netaccess-gateway-linux (ARCH=arm64 pa defo sou Apple Silicon, ARCH=amd64 pou yon PC)
make e2e    # tès konplè nan yon konteynè Debian 13 (bezwen Docker/Colima ak entènèt)
```

`make e2e` teste tout bagay ansanm: DHCP, redireksyon DNS, redireksyon tès captive, login, entènèt apre login, blokaj TTL, limit vitès, kontaj done ak ekspirasyon tikè. Li pran apeprè 2 minit.

## Enstalasyon sou VM Debian 13 (UTM)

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
3. Sèvis systemd:
   ```sh
   sudo cp deploy/netaccess-gateway.service /etc/systemd/system/
   sudo systemctl enable --now netaccess-gateway
   journalctl -u netaccess-gateway -f
   ```

## Tikè

```sh
sudo netaccess-gateway tickets create -n 10 -minutes 60 -mb 500 -down 2048 -up 512
sudo netaccess-gateway tickets list
```

`-down` ak `-up` an kbit/s, `0` = san limit.

## Limit nou konnen

- **Tinèl DNS**: yon aparèy ki poko konekte ka toujou voye demann DNS atravè dnsmasq (tankou iodine). Pou ralanti sa, nou ka limite kantite demann DNS pou aparèy ki poko konekte.
- **MAC kopye**: yon aparèy ki kopye ni IP ni MAC yon kliyan ki konekte ka pase. Pa gen solisyon konplè sou rezo L2.
- **TTL**: yon telefòn ki rooted ka chanje TTL li pou kache pataj koneksyon an.
- **IPv6** bloke sou LAN an (dnsmasq bay IPv4 sèlman).
- **Opsyon DHCP 114 (RFC 8910)** pa aktive: API a dwe an HTTPS ak yon sètifika valid, kidonk fòk nou gen yon domèn.
- Gateway la bezwen yon kernel ≥ 6.3 ak nftables ≥ 1.0.8 (`destroy element`). Debian 13 bon.
