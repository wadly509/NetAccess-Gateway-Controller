# Rapò DNS: rezolvè captive kont tinèl DNS

**Rezilta:** tès e2e yo pase **15 sou 15**, ladan yo 5 nouvo tès DNS yo. Travay la nan commit `c586564`, e chif ki anba yo soti nan e2e ki te kouri sou commit sa a.

## Pwoblèm nan

Anvan, tout kliyan te itilize menm dnsmasq la, ki voye demann yo nan upstream. Yon aparèy ki poko konekte te ka kache done nan demann DNS (tankou iodine) pou l rive jwenn yon sèvè deyò, san l pa peye tikè.

## Solisyon an

| Pati | Sa l fè |
|---|---|
| **Rezolvè nòmal** (dnsmasq, pò 53, ak DHCP) | Pou kliyan ki konekte. Li voye demann yo nan 1.1.1.1 / 8.8.8.8. |
| **Rezolvè captive** (dnsmasq, pò 5300) | Pou kliyan ki poko konekte. Li reponn tout non ak `10.10.0.1` (TTL 1 s). Li pa voye okenn demann nan upstream, eksepte domèn ki nan `walled_garden`. |
| **nftables, prerouting** | Pò 53 ale sou rezolvè nòmal la si kliyan an nan set `authorized` la (IP + MAC), sinon sou rezolvè captive la. Sa mache menm si kliyan an mete pwòp sèvè DNS li (8.8.8.8). |
| **nftables, meter** | Chak IP ki poko konekte gen dwa 10 demann/s, apre yon rafal 50. Rès yo jete. Règ la vin anvan règ conntrack la, konsa yon flo sou menm koneksyon UDP a limite tou. |
| **Tès captive** | Android, iOS ak Windows rive dirèkteman sou portal la grasa DNS la, epi yo toujou resevwa 302. |

## Rezilta tès yo

| Tès | Rezilta |
|---|---|
| (a) example.com anvan login, atravè 8.8.8.8 | `10.10.0.1`, TTL 1 |
| (b) walled garden `www.wikipedia.org` | vrè IP li, `208.80.154.224` |
| (c) TXT sou `tunnel34354825.example.com` | reponn lokalman. tcpdump sou WAN an pa wè l, men li wè demann wikipedia a, ki pwouve kaptire a mache. |
| (d) 200 demann voye an menm tan sou yon sèl socket UDP | **50 reponn, 150 jete**. DNS la reponn ankò apre rafal la. |
| (e) example.com apre login | vrè IP li, `104.20.23.154` |
| Tès captive Android/iOS/Windows | 302 → `http://10.10.0.1/` |
| HTTPS anvan login | refize nan **18 ms** |

10 ansyen tès yo pase tou: DHCP, login, entènèt, TTL, limit vitès, kontaj done, ekspirasyon.

## De pwoblèm tès yo te jwenn (e korije)

1. **REFUSED pou AAAA ak TXT.** `address=/#/` poukont li bay REFUSED pou lòt tip demann yo, e kèk kliyan ka kwè sèvè DNS la an pàn. Mwen ajoute `local=/#/`, konsa yo resevwa yon repons vid (NOERROR).
2. **HTTPS t ap tann jiska timeout.** Kounye a tout non bay `10.10.0.1`, kidonk HTTPS rive sou gateway la li menm. Chèn input la t ap jete pake sa yo, epi telefòn nan t ap tann. Kounye a li refize yo touswit (TCP reset). Ansyen tès la t ap kache pwoblèm sa a, kidonk kounye a li mezire tan an tou.

## Limit ki rete

- ~~**Walled garden la mache sèlman pou DNS.**~~ **Korije** nan commit sekirite a: rezolvè captive la mete IP domèn yo nan set nftables `walled_garden` la (`nftset=`), epi kliyan ki poko konekte yo ka rive sou yo sou tcp 80/443.
- **Kach DNS apre login.** Yon aparèy ki pa respekte TTL 1 s la ka tonbe sou portal la pandan kèk segonn apre login.
- **Menm pò sous UDP.** conntrack kenbe chwa rezolvè a ~30 s. Si yon kliyan reitilize menm pò a jis apre login, li ka rete sou rezolvè captive la pandan kèk segonn. Pifò sistèm chanje pò pou chak demann.
- **Limit vitès la fiks** (10/s, rafal 50). Pa gen paramèt nan konfig la pou chanje l.
