# Rezo LAN prive ant VM Gateway la ak VM Kliyan an (UTM)

Gid sa a konekte de VM UTM sou yon rezo L2 prive: VM Gateway la bay DHCP ak DNS (dnsmasq), san okenn DHCP macOS.

**Poukisa pa mòd "Host Only" UTM nan?** macOS (vmnet) bay pwòp DHCP li sou rezo sa a. Kliyan an t ap resevwa yon IP nan men macOS olye dnsmasq gateway la.

```
Entènèt ── Mac (UTM "Shared Network", NAT)
              │
           [WAN] VM Gateway [LAN 10.10.0.1] ══ rezo prive ══ [LAN] VM Kliyan (10.10.0.x)
```

Gid sa a ekri pou Mac sa a: UTM 5.0.8 (vèsyon GitHub), QEMU 10.0.12, Apple Silicon.

## 0. Verifye backend VM yo anvan tout bagay

Agiman QEMU pèsonalize yo (opsyon 1) mache **sèlman ak backend QEMU**. Backend Apple Virtualization pa gen seksyon QEMU, kidonk agiman yo pa janm rive nan VM nan.

- **Lè w ap kreye VM nan**: Create a New Virtual Machine → **Virtualize** → **Linux** → **pa** koche "Use Apple Virtualization".
- **Pou yon VM ki egziste deja**:
  - Nan **Edit**, si ou wè yon seksyon **QEMU** nan lis agoch la, se backend QEMU.
  - Oswa nan Terminal:
    ```sh
    plutil -p ~/Library/Containers/com.utmapp.UTM/Data/Documents/<Non VM>.utm/config.plist | grep -i backend
    ```
    Ou dwe wè `"Backend" => "QEMU"`. Si ou wè `"Apple"`, fòk ou kreye VM nan ankò ak backend QEMU, paske UTM pa ka chanje backend yon VM.

Toude VM yo dwe sou QEMU pou opsyon 1. Opsyon 2 (bridge) mache ak toude backend yo.

## Opsyon 1 (rekòmande): tinèl UDP QEMU

Chak VM jwenn yon dezyèm kat rezo `virtio-net`. QEMU voye chak trame Ethernet nan yon pake UDP sou `127.0.0.1`, ant de pò:

| VM | Li koute sou | Li voye bay |
|---|---|---|
| Gateway | `127.0.0.1:10001` | `127.0.0.1:10002` |
| Kliyan | `127.0.0.1:10002` | `127.0.0.1:10001` |

Trafik la pa janm kite Mac la, e macOS pa wè l kòm yon rezo, kidonk pa gen DHCP macOS. Ou ka demare VM yo nan nenpòt lòd (UDP pa bezwen koneksyon).

> **Poukisa pa multicast (`-netdev socket,mcast=...`)?** Li pa mache sou macOS. QEMU bind socket multicast la sou adrès gwoup la (`230.0.0.1`). Kòd QEMU 10.0 ak fork UTM a fè sa menm jan, sou tout platfòm. Men macOS refize voye nenpòt pake ki soti nan yon socket konsa (`EADDRNOTAVAIL`), avèk oswa san `localaddr`. Nou teste sa sou Mac sa a ak menm opsyon socket QEMU yo: pa gen okenn trame ki soti. Mòd `udp=` + `localaddr=` bind sou `127.0.0.1`, e li mache nan de direksyon yo (teste tou).
>
> Limit: yon tinèl UDP konekte **de VM sèlman**. Pou plis kliyan, sèvi ak opsyon 2.

### 1.1 VM Gateway

1. Kreye VM nan ak backend QEMU (etap 0): Debian 13 arm64 (`debian-13.x.x-arm64-netinst.iso`), 1 a 2 GB RAM. Pou **Network**, kite **Shared Network**: sa se WAN an.
2. Enstale Debian (san anviwònman grafik, ak "SSH server"), epi enstale gateway la jan `gateway/README.md` di a.
3. Etenn VM nan. Nan **Edit → QEMU → Arguments**, ajoute 4 liy sa yo, **yon liy pou chak agiman**:
   ```
   -netdev
   socket,id=lan,udp=127.0.0.1:10002,localaddr=127.0.0.1:10001
   -device
   virtio-net-pci,netdev=lan,mac=52:54:00:00:0a:01
   ```
4. Demare VM nan, epi chèche non nouvo kat la grasa adrès MAC li:
   ```sh
   ip -br link | grep -i 52:54:00:00:0a:01
   ```
5. Mete non sa a nan `lan_interface` nan `/etc/netaccess/gateway.json`, epi mete non kat Shared Network la nan `wan_interface`.
   **Pa** konfigire kat LAN nan nan `/etc/network/interfaces`: se gateway la ki mete `10.10.0.1/24` sou li.
   Si w vle konekte pa SSH depi Mac la, mete `"wan_ssh": true`: gateway la bloke tout lòt koneksyon ki soti sou WAN an.
   Apre sa: `sudo systemctl restart netaccess-gateway`.

### 1.2 VM Kliyan

1. Kreye VM nan ak backend QEMU: Debian 13 arm64 **ak yon anviwònman grafik** (GNOME oswa Xfce, pou Firefox). Kite **Shared Network** pandan enstalasyon an, paske netinst la bezwen entènèt pou telechaje pake yo.
2. Apre enstalasyon an, etenn VM nan epi **retire kat Shared Network la** (nan **Edit**, klik dwat sou aparèy rezo a nan lis la → Remove). Si w pa retire l, kliyan an ap jwenn entènèt dirèkteman atravè macOS, e l ap pase bò kote gateway la.
3. Nan **Edit → QEMU → Arguments**, ajoute (pò yo envèse parapò ak gateway la, ak yon lòt MAC):
   ```
   -netdev
   socket,id=lan,udp=127.0.0.1:10001,localaddr=127.0.0.1:10002
   -device
   virtio-net-pci,netdev=lan,mac=52:54:00:00:0a:02
   ```
4. Demare VM nan. NetworkManager ap mande yon IP pa DHCP sou nouvo kat la poukont li.

## Opsyon 2 (rezèv): bridge sou yon adaptè USB-Ethernet

UTM konekte kat VM yo dirèkteman ak adaptè USB-Ethernet Mac la. Sou Mac sa a, li parèt kòm **"USB 10/100/1000 LAN" (en4)**. Nan mòd bridge, macOS pa bay DHCP: li jis pase trame yo.

Avantaj: ou ka branche yon vrè AP WiFi sou adaptè a, epi teste ak yon vrè telefòn. Mòd bridge mache ak toude backend yo, e vèsyon GitHub UTM ou genyen an gen dwa `com.apple.vm.networking` ki nesesè pou li.

1. **VM Gateway**: kite premye kat la sou **Shared Network** (WAN). Ajoute yon dezyèm aparèy rezo (**Edit → New… → Network**), an **Bridged (Advanced)**, sou **USB 10/100/1000 LAN (en4)** (LAN).
2. **VM Kliyan**: yon sèl kat rezo, an **Bridged (Advanced)**, sou menm adaptè a.
3. Konfigire `wan_interface` ak `lan_interface` sou gateway la menm jan ak etap 1.1.4–5. Chèche non kat yo grasa MAC UTM montre nan paramèt rezo chak kat.

**Atansyon:**
- **Pa branche adaptè a sou rezo lakay ou.** Routè ou a ak gateway la t ap goumen pou bay adrès DHCP, e gateway la ta ka bay aparèy lakay ou yo yon adrès. Branche l sou yon switch izole, oswa sou yon AP WiFi an mòd AP/bridge **ak DHCP etenn**.
- **Etenn IPv4 sou Mac la pou adaptè sa a**: System Settings → Network → USB 10/100/1000 LAN → Details → TCP/IP → Configure IPv4: **Off**. Si w pa fè sa, Mac la ap pran yon adrès nan men gateway la, e li ka voye pwòp trafik li atravè portal captive la.
- Si pa gen kab branche (pa gen "link"), macOS ka pa pase trafik ant VM yo. Nou poko verifye sa. Branche adaptè a sou yon switch oswa yon AP.

## Lis verifikasyon

Fè yo nan lòd. Chak etap depann de etap anvan an.

| # | Kote | Kòmand / aksyon | Sa w dwe wè |
|---|---|---|---|
| 1 | Mac | Etap 0 pou toude VM yo | `Backend` = `QEMU` (opsyon 1) |
| 2 | Toude VM | `ip -br link` | Kat ak MAC `52:54:00:00:0a:01` (gateway) / `…:0a:02` (kliyan) |
| 3 | Gateway | `journalctl -u netaccess-gateway -n 30` | `gateway running`, ak de liy `dnsmasq … started` (rezolvè nòmal + rezolvè captive) |
| 4 | Kliyan | `ip -4 addr` epi `ip route` | Yon adrès **10.10.0.100–10.10.0.250**, ak `default via 10.10.0.1` |
| 5 | Gateway | `journalctl -u netaccess-gateway \| grep DHCPACK` | `DHCPACK(<lan>) 10.10.0.x 52:54:00:00:0a:02` |
| 6 | Kliyan | `getent hosts example.com` | `10.10.0.1` (rezolvè captive la) |
| 7 | Kliyan | `curl -sI http://connectivitycheck.gstatic.com/generate_204` | `HTTP/1.1 302 Found` ak `Location: http://10.10.0.1/` |
| 8 | Kliyan | Louvri Firefox | Ba "You must log in to this network…", oswa ale sou `http://example.com`: paj **"Byenvini sou WiFi a"** ak jaden kòd tikè a |
| 9 | Gateway | `sudo netaccess-gateway tickets create -minutes 30` | Yon kòd 8 karaktè |
| 10 | Kliyan | Antre kòd la nan portal la → **Konekte** | **"Ou konekte ✓"**, ak tan ki rete a |
| 11 | Gateway | `journalctl -u netaccess-gateway \| grep "logged in"` | `session: 10.10.0.x (52:54:00:00:0a:02) logged in with ticket …` |
| 12 | Kliyan | `curl -sI http://connectivitycheck.gstatic.com/generate_204` epi `getent hosts example.com` | `HTTP/1.1 204`, ak vrè IP example.com (pa `10.10.0.1`) |
| 13 | Kliyan | Navige sou yon sit HTTPS | Paj la louvri |

## Depanaj

- **Pa gen dezyèm kat nan VM nan (etap 2)**:
  - VM nan sou backend Apple (etap 0).
  - Oswa gen yon erè nan agiman yo. Chak agiman dwe sou pwòp liy li, san espas anplis.
- **Kat la la, men pa gen DHCP (etap 4)**:
  - Verifye pò yo envèse ant de VM yo (`udp=` youn se `localaddr=` lòt la), e toude VM yo ap kouri.
  - Sou gateway la, gade si demann DHCP yo rive:
    ```sh
    sudo apt install tcpdump
    sudo tcpdump -ni <lan> port 67 or port 68
    ```
- **Kliyan an gen yon adrès 192.168.64.x**: li toujou gen kat Shared Network la. Retire l (etap 1.2.2).
- **Yon VM pa vle demare apre ou ajoute agiman yo**: yon lòt pwosesis ka deja ap itilize pò a sou Mac la. Tcheke ak `lsof -nP -iUDP:10001 -iUDP:10002`.
- **macOS mande pèmisyon "Local Network" pou UTM**: aksepte l (System Settings → Privacy & Security → Local Network).
