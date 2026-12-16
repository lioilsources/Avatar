# Nasazení backendu: API na JODĚ, render na SPARKu

Plán pro navazující session. Stav k 2026-12-16. Cíl: veřejná adresa API, aby
testovací build (TestFlight Alfa, Firebase alfa) uměl renderovat. Adresa jde do
repo variable `DART_DEFINES` (`AVATAR_API_URL=https://…`).

Vzor platí podle `shared/infra-architektura.md` v DevConventions: **JODA = API +
fronta + data, SPARK = jen výpočet přes lease brokeru.** Žádný projekt ho zatím
nemá celý (`docs/joda-spark-pattern-audit.md`), Avatar bude první. Jako
předlohu nasazení použij Hajánka (`Hajanek/deploy/`: compose, Caddy,
cloudflared, `deploy.sh`).

## 1. Proč to nejde nasadit tak, jak to je

| dnes | problém |
|---|---|
| joby, identity a recepty v paměti procesu | restart = ztráta všeho; LoRA na SPARKu zůstane bez vlastníka (GDPR) |
| API samo volá ComfyUI a trénuje přes `ssh`/`scp` | JODA nemá klíč na SPARK a GPU se nesmí brát mimo broker |
| žádné ověření klienta | kdokoli s adresou nahraje cizí obličej a pálí GPU |
| žádný souhlas | biometrický údaj (fotky obličeje, LoRA) bez souhlasu |
| ComfyUI musí běžet stále | SPARK sdílí víc projektů; stálá služba tam nepatří |

## 2. Cílový tvar

```
appka ──HTTPS──► Cloudflare Tunnel ─► Caddy ─► avatar-api (JODA, MODE=api)
                                               │ SQLite + soubory (pool-avatar)
                                               │ fronta jobů (render, train, delete)
                                               ▼
              avatar-worker (Mac nebo SPARK, MODE=worker, WORKER_TOKEN)
                 │ fronta neprázdná → sparkctl lease avatar comfyui …
                 │ vezme job, stáhne vstupy z API, renderuje / trénuje
                 │ nahraje výsledek zpět do API, hb, po vyprázdnění done
                 ▼
              ComfyUI na SPARKu (jen během lease)
```

- Jeden binár, dva režimy (`AVATAR_MODE=api|worker`), jako Webtoon.
- API na GPU nikdy nečeká; klient vidí stav `queued (čeká na GPU)` přes
  existující SSE.

## 3. Kroky

### B1. Trvalé úložiště (API)
- SQLite přes `modernc.org/sqlite` (CGO_ENABLED=0): `faces`, `recipes`, `jobs`
  (stav, claim, heartbeat, pokusy), `consents`, `audit`.
- Soubory (fotky, výsledky) pod `AVATAR_STORAGE_DIR`, cílově ZFS dataset
  `pool/avatar` (zakládá Olin, chce sudo). Do té doby `~/deploy/Avatar/data`.
- Migrace jen přidáváním. Testy bez sítě a bez `time.Now` (hodiny injektovat).

### B2. Fronta a worker
- `POST /worker/v1/claim` (WORKER_TOKEN) vrátí job i s grafem nebo s receptem,
  `POST …/{id}/progress`, `POST …/{id}/result` (PNG), `POST …/{id}/fail`.
  Claim s heartbeatem, job bez heartbeatu se po timeoutu vrátí do fronty.
- Worker: když je fronta prázdná, nedrží nic. S prací udělá `sparkctl lease
  avatar comfyui <min> 20`, `hb` každé 2–4 min, po vyprázdnění + 2 min nečinnosti
  `done` s metrikami `{"images":{"ok":N,"failed":M}}`. Při odsunutí lease
  dokončí rozdělaný job, nebo ho vrátí do fronty.
- Trénink LoRA jako job typu `train` (lease `comfyui` nebo vlastní služba podle
  `sparkctl catalog`); výsledná LoRA zůstává na SPARKu, API si drží jen cestu.
- Mazání identity = job `delete` pro worker (smaže LoRA a pracovní soubory na
  SPARKu). API identitu označí jako smazanou hned a soubory na JODĚ smaže hned.
- Kde worker běží: výchozí **Mac (M2)**, protože tam je `sparkctl` a ssh na
  SPARK. Alternativa je user unit na SPARKu.

### B3. Přístup a ochrana
- Zařízení: `POST /v1/devices` vrátí `device_token` (náhodný, v Keychainu/
  Keystore). Každá identita, recept a job patří zařízení; cizí `face_id`
  vrací 404.
- Limity: velikost uploadu v Caddy i v API, počet identit, renderů za den
  a tréninků na zařízení. Hodnoty z konfigurace.
- Souhlas: obrazovka před prvním uploadem („jen vlastní obličej“, 18+, co se
  s fotkou děje, odkaz na privacy). API bez záznamu souhlasu upload odmítne.
- Smazání z appky: tlačítko „Smazat moje data“ → `DELETE /v1/faces/{id}`
  (kaskáda B2). Privacy pak může slíbit mazání v appce, ne jen e-mailem.

### B4. Nasazení
- `deploy/` podle Hajánka: compose (api + caddy + cloudflared), Caddyfile
  s limitem těla 12 MB × 5, `.env.example`, `cloudflared/config.yml.example`.
- Hostname např. `avatar-api.ol1n.com`. Tunel a DNS zakládá deploy skript
  jednou. Žádné porty na hostu, kontejner `restart: unless-stopped`.
- Paměť JODY je 3,8 GB: API je malé, render ani modely tam nejdou.
- Deploy: `deploy/deploy.sh api` (rsync, compose up) a `deploy.sh worker`.
  Řádek do `~/deploy/events.jsonl`. Ostrý deploy jen s Olinovým „nasaď“.
- Po nasazení `gh variable set DART_DEFINES --repo lioilsources/Avatar` s
  `AVATAR_API_URL=https://avatar-api.ol1n.com`, pak `distctl doctor avatar`.

### B5. Appka
- `device_token` v hlavičce, obrazovka souhlasu, „Smazat moje data“, stav
  „čeká na GPU“ v průběhu renderu.

## 4. Rozhodnutí pro Olina

1. Kde poběží worker: **a** Mac M2 (doporučuji: sparkctl i ssh tam jsou),
   **b** user unit na SPARKu.
2. Hostname: **a** `avatar-api.ol1n.com`, **b** jiný.
3. Dataset `pool/avatar` na JODĚ (sudo): **a** založí Olin teď, **b** zatím
   `~/deploy/Avatar/data`.
4. Retence: **a** fotky smazat hned po natrénování LoRA a výsledky po 30 dnech
   (doporučuji), **b** držet do smazání uživatelem.

## 5. Mimo rozsah

Účty a přihlášení, platby, výstupní NSFW klasifikátor (Fáze 4), Postgres.

## 6. Hotovo znamená

Testovací build z TestFlight/Firebase nahraje selfie a dostane portrét i celou
postavu přes veřejnou adresu. API přežije restart JODY. Smazání identity smaže
data na JODĚ i LoRA na SPARKu. GPU se bere jen přes lease. `distctl doctor
avatar` nehlásí chybějící `DART_DEFINES`.
