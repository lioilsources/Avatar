# Face Avatar Studio

Flutter (Android + iOS) + Go API + ComfyUI na DGX Sparku.
Plán a rozhodnutí: [`AVATAR_PLAN.md`](AVATAR_PLAN.md).

```
appka ─HTTPS─► Cloudflare Tunnel ─► Caddy ─► avatar-api (JODA, AVATAR_MODE=api)
                                              │ SQLite + soubory, fronta jobů
                                              ▼
                     avatar-worker (Mac M2, AVATAR_MODE=worker)
                        │ práce ve frontě → sparkctl lease avatar comfyui,vl …
                        ▼
                     ComfyUI, vision model a trénink LoRA na Sparku (jen během lease)
```

**Stav: Fáze 0 + Fáze 1 (LoRA track) hotové a ověřené na reálné GPU.
Celá postava s atributy vzhledu: kód a testy hotové, na GPU zatím neověřené**
([`docs/postava.md`](docs/postava.md)).

```
foto → quality gate on-device → upload ─┬─ instant track: SDXL + IP-Adapter + depth ControlNet → portrét (sekundy)
                                        │
                                        └─ na pozadí: trénink user LoRA → face_v2 → rerender receptů (minuty)
```

---

## Struktura

```
data/                     datové soubory — na těch stojí všechno ostatní
  licenses.yaml           licenční registr: co se smí použít (vynucené v kódu)
  attributes.yaml         slovník atributů (vrstvy geometry/mask/prompt/control, dialekty natural/booru)
  poses.yaml              knihovna póz pro celou postavu (kostry OpenPose)
  presets/_schema.json    JSON schema presetu
  presets/*.json          presety
  workflows/*.api.json    vygenerované referenční ComfyUI grafy (make workflows) + PNG koster

api/                      Go backend (chi)
  cmd/avatar-api          vstupní bod
  internal/preset         preset store, hot-reload, licenční vynucení
  internal/attrs          atributová tabulka, překlad na prompt fragmenty a negativy
  internal/pose           knihovna póz, kreslení koster, výřez hlavy
  internal/comfy          ComfyUI klient + builder workflow grafu
  internal/face           identita (face_v1 / face_v2)
  internal/train          fronta q:train, trénink LoRA, mazání (GDPR)
  internal/recipe         recept jako objekt první třídy
  internal/store          SQLite: zařízení, souhlasy, identity, recepty, fronta jobů, audit
  internal/handler        HTTP: /v1 (appka), /worker/v1 (worker), /admin/v1, retence
  internal/worker         worker: lease přes sparkctl, ssh tunel, render, trénink, úklid
  internal/queue          drátové typy mezi API a workerem
  tools/dumpworkflow      export grafů do data/workflows

deploy/                   nasazení: compose (api + caddy + cloudflared), Caddyfile,
                          deploy.sh, launchd agent workeru (worker/)

bin/
  check-workflows         grafy z data/workflows proti /object_info běžícího ComfyUI
  verify-fullbody         sada renderů celé postavy → run/verify-fullbody/index.html

scripts/
  train_lora_sdxl.py      trenér per-user LoRA (běží na Sparku)
  face_crop.py            ořez na obličej přes MediaPipe (Apache 2.0)
  eval_similarity.py      měření podobnosti (DINOv2 + CLIP, licenčně čisté)

app/                      Flutter
  lib/services/quality_gate.dart   kontrola fotky před uploadem
  lib/services/api_client.dart     REST + SSE, token zařízení
  lib/services/device_store.dart   token a souhlas v Keychainu / Keystore
  lib/screens/                     souhlas, upload, editor vzhledu, výsledek
```

---

## Rozjetí

ComfyUI běží host-native na DGX Sparku (`spark:8188`, mimo Docker). GPU se
bere přes broker: `make tunnel` jen tehdy, když ComfyUI běží v rámci lease
(`sparkctl lease avatar comfyui,vl …`). Stejný tunel vede i na vision model
`vl` (`spark:8041`), který čte rysy ze selfie.

Binárka má tři režimy (`AVATAR_MODE`):

| režim | co dělá |
|---|---|
| `local` (výchozí) | vývoj: API i worker v jednom procesu, ComfyUI přímo na `AVATAR_COMFY_URL` |
| `api` | produkce na JODĚ: fronta a data, na ComfyUI nikdy nesahá |
| `worker` | bere joby z API, GPU si půjčuje přes `sparkctl`, tunel si otevírá sám |

```bash
# terminál 1 — tunel na ComfyUI a vision model
cd api && make tunnel

# terminál 2 — API s vestavěným workerem
cd api && make run          # :8092, AVATAR_MODE=local

# terminál 3 — appka
cd app && flutter run --dart-define=AVATAR_API_URL=http://IP_MACU:8092
```

Produkční tvar lokálně (API bez GPU + samostatný worker, ten si sám vezme lease
a otevře tunel):

```bash
cd api && make run-api      # terminál 1: AVATAR_MODE=api, WORKER_TOKEN=dev-worker-token
cd api && make run-worker   # terminál 2: AVATAR_MODE=worker proti 127.0.0.1:8092
```

Kontrola, že to žije:

```bash
curl -s localhost:8092/health | jq
```

`status: degraded` v režimu local znamená, že API běží, ale ComfyUI není vidět —
zkontroluj tunel. V režimu api ukazuje `/health` stav fronty a `worker_seen_at`.

Ruční volání API potřebuje token zařízení a souhlas:

```bash
T=$(curl -s -XPOST localhost:8092/v1/devices | jq -r .device_token)
curl -s -XPOST -H "Authorization: Bearer $T" localhost:8092/v1/consents \
  -d '{"version":"dev","adult":true,"own_face":true}'
```

### Konfigurace

| proměnná | výchozí | popis |
|---|---|---|
API (režimy `api` a `local`):

| proměnná | výchozí | popis |
|---|---|---|
| `AVATAR_MODE` | `local` | `api`, `worker` nebo `local` |
| `AVATAR_LISTEN_ADDR` | `:8092` | |
| `AVATAR_DATA_DIR` | `../data` | presety, atributy, licence |
| `AVATAR_STORAGE_DIR` | `./storage` | fotky a výsledky |
| `AVATAR_DB_PATH` | `<storage>/avatar.db` | SQLite |
| `AVATAR_PUBLIC_BASE_URL` | `http://127.0.0.1:8092` | základ URL v odpovědích (`events`, `result_url`) |
| `AVATAR_COMFY_URL` | `http://127.0.0.1:8188` | jen režim local |
| `AVATAR_MAX_UPLOAD_MB` | `12` | strop na jednu fotku |
| `AVATAR_MAX_PHOTOS` | `5` | |
| `AVATAR_STRICT_LICENSE` | (zapnuto) | `0` odemkne presety s tierem `verify` — **jen dev** |
| `WORKER_TOKEN` | (v režimu api povinný) | Bearer pro `/worker/v1`; v režimu local se vygeneruje |
| `ADMIN_TOKEN` | (prázdné = vypnuto) | Bearer pro `/admin/v1/stats` |
| `AVATAR_MAX_FACES_PER_DEVICE` | `3` | identit na zařízení |
| `AVATAR_RENDERS_PER_DAY` | `60` | renderů na zařízení za 24 h |
| `AVATAR_TRAININGS_PER_DAY` | `2` | tréninků na zařízení za 24 h |
| `AVATAR_DEVICE_REGS_PER_HOUR` | `10` | registrací zařízení z jedné IP za hodinu |
| `AVATAR_RENDER_RETENTION_DAYS` | `30` | po kolika dnech se mažou výsledky |
| `AVATAR_PHOTO_RETENTION_DAYS` | `7` | pojistka: fotky identity, která se nikdy netrénovala |
| `AVATAR_JOB_LEASE_SECONDS` | `300` | job bez heartbeatu se po té době vrátí do fronty |
| `AVATAR_JOB_MAX_ATTEMPTS` | `3` | pokusů na job |
| `AVATAR_MAX_RESULT_MB` | `32` | strop na PNG od workeru |

Worker (režim `worker`; vestavěný worker režimu local čte trénink a cesty taky):

| proměnná | výchozí | popis |
|---|---|---|
| `AVATAR_API_URL` | (povinné) | např. `https://avatar-api.ol1n.com` |
| `WORKER_TOKEN` | (povinné) | stejný jako na API |
| `AVATAR_WORKER_NAME` | `worker-<hostname>` | |
| `AVATAR_SPARK_HOST` | `spark` | ssh alias GPU stroje (tunel, trénink, mazání) |
| `AVATAR_SPARKCTL` | `sparkctl` | |
| `AVATAR_LEASE_SERVICES` | `comfyui,vl` | služby lease oddělené čárkou (`vl` je add-on profilu comfy) |
| `AVATAR_LEASE_MINUTES` | `60` | délka lease; 5 min před koncem se vrací a bere nový |
| `AVATAR_LEASE_PRIORITY` | `20` | |
| `AVATAR_WORKER_IDLE_SECONDS` | `120` | nečinnost, po které se lease vrátí (`sparkctl done`) |
| `AVATAR_WORKER_POLL_SECONDS` | `10` | |
| `AVATAR_TUNNEL_LOCAL_PORT` | `18188` | lokální konec ssh tunelu na ComfyUI |
| `AVATAR_TUNNEL_REMOTE_PORT` | `8188` | |
| `AVATAR_VL_TUNNEL_LOCAL_PORT` | `18041` | lokální konec ssh tunelu na vision model |
| `AVATAR_VL_TUNNEL_REMOTE_PORT` | `8041` | |
| `AVATAR_VL_MODEL` | `vl` | jméno modelu na OpenAI-kompatibilním serveru |
| `AVATAR_VL_URL` | `http://127.0.0.1:18041` | jen režim local; `off` vypne čtení rysů |
| `AVATAR_COMFY_TIMEOUT_SECONDS` | `300` | strop na jeden render |
| `AVATAR_SPARK_COMFY_DIR` | podle cesty LoRA | kořen ComfyUI na GPU stroji (mazání `input/`, `output/`) |
| `AVATAR_WORKER_DIR` | `$TMPDIR/avatar-worker` | pracovní kopie fotek pro trénink |
| `AVATAR_TRAIN_SSH_HOST` | `AVATAR_SPARK_HOST` (local: prázdné) | host s GPU pro trénink; prázdné = lokálně |
| `AVATAR_TRAIN_RANK` | `8` | rank LoRA (8 ≈ 22 MB, 16 ≈ 44 MB) |
| `AVATAR_TRAIN_STEPS` | `1000` | kroků tréninku |
| `AVATAR_TRAIN_RESOLUTION` | `768` | rozlišení tréninku |

---

## API

Přístup: **veřejné** jsou jen `/health`, `/v1/presets`, `/v1/attributes`
a `/v1/devices`. Všechno ostatní pod `/v1` chce `Authorization: Bearer
<device_token>`; identity, recepty a joby patří zařízení a cizí id vrací 404.
Překročený limit vrací 429, upload bez souhlasu 403.

| metoda | cesta | |
|---|---|---|
| `GET` | `/health` | stav DB, fronty, posledního workeru (v local i ComfyUI) |
| `GET` | `/v1/presets` | katalog — filtrovaný podle licenčního tieru; celotělové presety mají `pose` |
| `GET` | `/v1/attributes` | atributy pro editor: typ, skupina, volby, české názvy (bez prompt fragmentů) |
| `POST` | `/v1/devices` | → `{device_id, device_token}`; token se ukládá jen jako hash, vrací se jednou |
| `POST` | `/v1/consents` | `{version, adult: true, own_face: true}`; bez souhlasu nejde upload |
| `POST` | `/v1/faces` | multipart `photos` → `face_id`; zařadí job `analyze` (rysy ze selfie). Plný limit: 429 s `code: face_limit` |
| `GET` | `/v1/faces` | identity zařízení (nejnovější první) a `limit`; appka z nich staví „Moje identity“ |
| `GET` | `/v1/faces/{id}/thumb` | referenční fotka identity pro náhled, jen pro vlastní zařízení |
| `GET` | `/v1/faces/{id}` | včetně `photos_pruned` (retence) a `traits` (rysy ze selfie, viz níže) |
| `DELETE` | `/v1/faces/{id}` | smaže hned fotky, recepty a výsledky na API a zařadí job `delete` (LoRA a pracovní soubory na GPU stroji) |
| `POST` | `/v1/faces/{id}/train` | zařadí trénink LoRA (job `train`) |
| `GET` | `/v1/faces/{id}/train` | stav tréninku + verze identity |
| `POST` | `/v1/renders` | `{face_id, preset_id, attrs, seed?}` → `job_id`, `stage: "čeká na GPU"`; u stylizovaného presetu `from_photo` (doplněné rysy) |
| `GET` | `/v1/renders/{id}` | stav |
| `GET` | `/v1/renders/{id}/events` | SSE průběh |
| `GET` | `/v1/renders/{id}/result` | PNG; po retenci 410 |
| `POST` | `/v1/renders/rerender` | zrenderuje uložený recept znovu (po dotrénování LoRA) |
| `GET` | `/v1/recipes/{id}` | recept + fingerprint |
| `GET` | `/admin/v1/stats` | `ADMIN_TOKEN`: počty zařízení, identit, fronta |

Worker (`Authorization: Bearer $WORKER_TOKEN`, hlavička `X-Avatar-Worker: <jméno>`):

| metoda | cesta | |
|---|---|---|
| `GET` | `/worker/v1/queue` | počty čekajících a běžících jobů podle typu |
| `POST` | `/worker/v1/claim` | `{types: [...]}` → job se zadáním (render: hotový ComfyUI graf + vstupy), 204 = nic |
| `GET` | `/worker/v1/jobs/{id}/inputs/{name}` | `ref` (render, analyze), `pose`, `photo-N` |
| `POST` | `/worker/v1/jobs/{id}/heartbeat` | prodlouží claim |
| `POST` | `/worker/v1/jobs/{id}/progress` | `{percent, stage, step, steps}` |
| `POST` | `/worker/v1/jobs/{id}/result` | render: PNG; train: `{lora_name, trigger, size_mb}`; delete: `{}`; analyze: `{content}` (surová odpověď modelu) |
| `POST` | `/worker/v1/jobs/{id}/fail` | `{error, retry}` |
| `POST` | `/worker/v1/jobs/{id}/release` | vrátí job do fronty bez započtení pokusu (ztracený lease) |

Job, který drží worker a 5 minut neposlal heartbeat, se vrátí do fronty; po
třetím pokusu končí chybou. 409 znamená, že job workeru už nepatří (vypršel nebo
byla identita smazána).

### Rysy ze selfie (`traits`)

Po uploadu jde do fronty job `analyze`. Worker pošle referenční fotku vision
modelu `vl` (Qwen2.5-VL přes vLLM na Sparku, `/v1/chat/completions`,
teplota 0) se zadáním poskládaným z `data/attributes.yaml` a API odpověď
vyfiltruje: zůstanou jen klíče `gender`, `age`, `beard`, `glasses`,
`hair_color`, `hair_style` s volbami z tabulky (bez „podle fotky“; věk jen
dospělý, nic pod `twenties`). Neúspěch analýzy identitu nijak neovlivní.

`GET /v1/faces/{id}` vrací `traits`: `null` = analýza ještě nedoběhla,
`{}` = nic jistého nenašla, jinak třeba `{"gender": "man", "age": "forties",
"beard": "full_beard"}`. Appka podle nich předvyplní vzhled (jen co uživatel
nezměnil; povinné pohlaví předvybere).

Render stylizovaného presetu (`category` jiná než `realistic`) doplní
z rysů atributy, které požadavek nechal prázdné nebo „podle fotky“
(`original`, `unspecified`). Doplněné hodnoty jdou do receptu (`attrs`,
seznam v `from_photo`), takže rerender vyjde stejně. Povinné `gender`
musí dál poslat klient. Proč: [`docs/postava.md`](docs/postava.md#rysy-ze-selfie).

### Data a retence

- Zdrojové fotky se po skončení tréninku LoRA (hotového i selhaného) smažou;
  zůstane jen referenční fotka pro IP-Adapter, bez které by nešly další rendery.
  Pojistka: identita bez tréninku přijde o fotky po 7 dnech.
- Výsledky renderů se mažou po 30 dnech, recepty zůstávají (jdou zrenderovat znovu).
- Smazání identity maže na API všechno hned; LoRA, pracovní fotky a referenční
  fotku v `input/` ComfyUI smaže worker jobem `delete` (jede i bez lease).
  Výstup renderu na GPU stroji maže worker hned po předání do API.
- Rysy ze selfie se ukládají u identity a mažou se s ní. Fotka jde na vision
  model jen v těle requestu na vlastní GPU stroj, nikam se tam neukládá.
- Audit (`audit` v SQLite): registrace, souhlas, založení a smazání identity, retence.

## Nasazení

API běží na JODĚ (`deploy/`, compose: api + Caddy + cloudflared, bez portů na
hostu), worker jako launchd agent na Macu M2.

```bash
deploy/deploy.sh api      # rsync na JODU, .env a tunel poprvé, compose up
deploy/deploy.sh worker   # spouštět na M2: build, worker.env s tokenem z JODY, launchd
```

Před prvním nasazením: datasety `~/pool-avatar` a `~/pool-avatar/db` na JODĚ
(ZFS, vlastník je zakládá sám) a `cloudflared` přihlášený na JODĚ
(`~/.cloudflared/cert.pem`). Skript tunel `avatar` a DNS
`avatar-api.ol1n.com` založí jednou. Potom
`gh variable set DART_DEFINES --repo lioilsources/Avatar` s
`AVATAR_API_URL=https://avatar-api.ol1n.com`.

---

## Naměřeno na GB10 (2026-08-06)

Časy jsou vlastní měřítko ComfyUI (`execution_start` → `execution_success`),
tedy bez čekání ve frontě.

| konfigurace | čas |
|---|---|
| holý SDXL, 8 kroků, 768 | 4,6 s |
| holý SDXL, 28 kroků, 1024 | 13,6 s |
| **preview profil** (8 kroků, 768, IP-Adapter + depth + Lightning) | **12,6 s** |
| **final profil** (28 kroků, 1024, IP-Adapter + depth) | **21,4 s** |

Identita drží — výsledek je poznatelně tentýž člověk.

**Dvě věci k dořešení, obě mimo rozsah Fáze 0:**

1. **Final je 21,4 s proti cíli < 20 s.** Měřeno při souběžném běhu jiné úlohy
   na téže GPU (projekt Cards), takže na volné GPU to nejspíš projde — ale
   nebylo to změřeno v klidu, takže to netvrdím.

2. **Identita + ControlNet stojí fixních ~8 s** bez ohledu na rozlišení
   (21,4 − 13,6 na 1024; 12,6 − 4,6 na 768). To je hlavní kandidát na
   optimalizaci: **depth hint závisí jen na referenční fotce**, ne na presetu
   ani atributech, takže se dá spočítat jednou při zakládání identity
   a cachovat. Preview profil je kvůli tomu 12,6 s místo cílových 1–2 s (§8.4).

---

## Co je hotové a co ne

### Celá postava (2026-12)

Hotové: slovník 42 atributů, 6 póz, 3 presety (`fullbody-studio`,
`fullbody-studio-preview`, `fullbody-anime`), graf s pózou, maskou identity
a průchodem obličeje, editor vzhledu v appce, testy.

**Neověřené: žádný render na GPU.** Váhy jsou výchozí odhady. Ověření:
`bin/verify-fullbody` přes broker, viz [`docs/postava.md`](docs/postava.md).
Explicitní obsah, spodní prádlo a plavky jsou vynechané záměrně (tvář
skutečného člověka); věk nabízí jen dospělé.

### Fáze 1 — trénink LoRA

Konfigurace: 4 fotky, rank 16, 1000 kroků, 768 px, bf16.

| | hodnota | cíl plánu |
|---|---|---|
| trénink | **523 s = 8,7 min** | 2–5 min ❌ |
| velikost | **44,5 MB** | 10–30 MB ❌ |

Výchozí rank snížen na 8 (≈ 22 MB), aby se vešel do storage rozpočtu
30 MB/uživatel. Čas je opět měřen při souběžné zátěži GPU.

**Podobnost: DoD nesplněné.** Měření je postavené a licenčně čisté, ale první
výsledek je metodologicky vadný — referenční sadu jsem vyrobil IP-Adapterem,
tedy jednou ze dvou porovnávaných metod, takže srovnání je předem nakloněné.
Podrobně i s tím, co je potřeba k platnému měření: [`docs/faze1-mereni.md`](docs/faze1-mereni.md).

Konkrétní nález z vizuální kontroly: **LoRA samotná uletí s barvou vlasů**;
kombinace IP-Adapter + LoRA vypadá nejlíp. To podporuje předpoklad plánu,
že se obě metody doplňují (§4).

**Hotové (Fáze 1):**
- vlastní SDXL LoRA trenér (diffusers + peft), výstup v kohya formátu pro ComfyUI
- oddělená fronta `q:train` se stropem souběžnosti 1
- `face_v1` → `face_v2` upgrade, rerender receptů s lepší identitou
- fallback: selhaný trénink identitu nepovýší, appka jede dál na instant tracku
- mazání LoRA jako součást mazání identity (GDPR)
- licenčně čisté měření podobnosti (DINOv2 Apache + CLIP MIT — ne InsightFace)

**Hotové (Fáze 0):**
- licenční registr vynucený v resolveru + testy, že blocked modely neprojdou
- preset store se schema validací a hot-reloadem
- atributová tabulka se všemi třemi vrstvami popsanými
- ComfyUI graf: SDXL base + IP-Adapter plus-face + depth ControlNet
- recepty s otiskem, SSE průběh, mazání identity včetně LoRA
- Flutter: on-device quality gate (rozlišení, Laplacian ostrost), upload, výsledek

**Není (podle plánu později):**
- MediaPipe analýza, TPS warp, masky, inpaint → Fáze 2
- účty a přihlášení (dnes anonymní token zařízení), kredity, IAP, Postgres (dnes SQLite)
- editor s posuvníky na výsledkové obrazovce (dnes jen před renderem) → Fáze 3

Atributy vrstev `geometry` a `mask` dnes jedou jen přes prompt.
API to přiznává v odpovědi polem `degraded_attrs` — příjemce má vědět,
že to zatím není přesné vynucení.

---

## Licence

**Licenční čistota je tvrdý constraint, ne preference.** Zjištění z ověření
2026-08-06 jsou v [`docs/licence-audit.md`](docs/licence-audit.md) a strojově
v [`data/licenses.yaml`](data/licenses.yaml).

Tři věci, které změnily zadání oproti původnímu plánu:

- **Depth Anything V2 Base není Apache** — jen Small. Base/Large/Giant jsou CC-BY-NC-4.0.
- **GFPGAN není čistý** — jeho vlastní LICENSE vyjímá StyleGAN2 (NVIDIA, non-komerční).
  Face restore je proto v v0 vypnutý úplně.
- **Illustrious XL v2.0 je čistý** (Open RAIL-M) — anime kategorie je odblokovaná dřív,
  než plán čekal. Platí to pro v2.0, ne pro v0.1.

Na Sparku fyzicky leží checkpointy, které Avatar použít nesmí (Juggernaut, Pony).
Proto je v registru vede explicitně jako `blocked` a testy hlídají, že se
nedají vyřešit ani omylem.

```bash
cd api && go test ./internal/preset/    # licenční testy
```
