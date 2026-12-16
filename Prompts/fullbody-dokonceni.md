# Dokončení: celá postava a atributy vzhledu

Plán pro navazující session (Opus). Stav k 2026-12-16, větev `feat/fullbody-attrs`.

Kód je z větší části napsaný a otestovaný, ale **nic není commitnuté a nic se
nerenderovalo na GPU**. Tvoje práce je dotáhnout to do PR a pak ověřit a odladit
na skutečných renderech. Nezačínej znovu: hotové části neměň, pokud k tomu
nemáš důvod z testu nebo z renderu.

## 1. Zadání od Olina

> tady mas muj workflow promptu, timto zpusobem bych chtel variovat
> postavu/etniku/vlasy/sperky/oci/ ... pridej i obleceni a dalsi veci tykajici
> se postavy, pocitej s tim, ze vstupem bude selfie, ktere bude drzet faceid
> na vygenerovane postave

K tomu Olin vložil svůj postup psaní promptů (není v repu). Jeho podstata:

- booru tagy pro Pony/Illustrious/SDXL s vahami `(tag:1.3)`,
- ke každé vlastnosti vlastní negativní prompt (dlouhé vlasy → negativ
  `short hair` apod.),
- tagy pro původ a pleť, účesy a barvy vlasů, věk (`mature female`), tvar
  postavy, šperky a piercing, luxusní oblečení, barvu očí,
- a také explicitní obsah (nahota, sexuální akty, spodní prádlo).

Před tímhle zadáním uměla appka jen portrét; celá postava byla v
`AVATAR_PLAN.md` §13 mezi non-goals.

## 2. Rozhodnutí, která platí

Olin je zatím neviděl ani nepotvrdil. Neměň je sám; v závěrečné zprávě je
řekni naplno.

1. **Explicitní obsah je vynechaný**: nahota, sexuální akty, detaily genitálií
   a ochlupení, spodní prádlo, plavky. Výstup nese tvář skutečného člověka
   z nahrané fotky a nic nezaručí, že fotka patří tomu, kdo ji nahrál. Repo to
   mělo natvrdo už dřív (`nsfw_negative_lock`, test `TestRealPresetsLoad`).
   Nové presety mají zámek zapnutý, `nsfwNegative` ve `workflow.go` je
   rozšířený a atribut `age` nabízí jen dospělé (`TestAgeOffersOnlyAdults`).
   Nepřidávej volby, které to obcházejí, ani na žádost „jen pro test“.
2. **Licenční čistota** zůstává tvrdý constraint: žádný InsightFace, InstantID,
   FaceID ani YOLO detektor obličeje. Olinovy booru modely (Pony, WAI, NoobAI,
   Hassaku) nejsou v `data/licenses.yaml`, takže tagový preset běží na
   Illustrious XL v2.0. Nový model jen přes registr a licenční audit.
3. **Identita na celé postavě bez detektoru obličeje**: póza je z knihovny
   ručně psaných koster, takže poloha hlavy je známá předem. Z ní se počítá
   maska pro IP-Adapter i výřez pro druhý průchod obličeje.
4. **Jeden požadavek = jeden PR.** Merge jen na Olinův pokyn.

## 3. Co je na větvi hotové

Všechno necommitnuté v pracovní kopii. `git status` ukáže zhruba 40 souborů.

| oblast | kde | co umí |
|---|---|---|
| slovník atributů | `data/attributes.yaml` (v2), `api/internal/attrs/` | 42 atributů ve 12 skupinách; dialekty `natural` / `booru` / `any`; váhy; negativ ke každé volbě; typ `multi`; skládání `{subject}` z pohlaví, věku a původu; `identity_scale`; váhy `guard`; `face_pass` |
| knihovna póz | `data/poses.yaml`, `api/internal/pose/` | 6 koster (18 bodů OpenPose), vykreslení do PNG v čistém Go, `FaceBox` = výřez hlavy |
| graf | `api/internal/comfy/workflow.go` | póza přes openpose ControlNet, IP-Adapter s maskou na hlavu, průchod obličeje (výřez → zvětšení → img2img se silnější identitou → vlepení s prolnutím), zámky v negativu |
| klient ComfyUI | `api/internal/comfy/client.go` | průběh přes dva samplery; odpověď s `node_errors` je chyba |
| presety | `data/presets/fullbody-*.json`, `_schema.json` | `fullbody-studio` (RealVisXL), `fullbody-studio-preview` (+ Lightning 8 kroků), `fullbody-anime` (Illustrious, booru) |
| API | `api/internal/handler/` | `/v1/attributes` vrací jen tvar pro editor (bez prompt fragmentů), `/v1/presets` má `pose`, render nahraje kostru |
| appka | `app/lib/models/attribute.dart`, `app/lib/screens/look_screen.dart`, `upload_screen.dart` | editor vzhledu po skupinách (čipy, posuvníky, vícenásobný výběr), posílá jen změny |
| referenční grafy | `data/workflows/` | přegenerované `make workflows`, včetně PNG koster |

Změny chování, které musí být v PR a ve zprávě:

- Výchozí hodnota `eye_color`, `hair_style`, `hair_color` a `beard` je nově
  `original` (dřív např. `brown`). Jinak by nešla zvolit barva, která byla
  zrovna výchozí.
- Odpověď `/v1/attributes` má jiný tvar (snake_case, bez `prompt`).
- `studio-headshot` a `studio-headshot-preview` mají `version` 2.
- V `data/licenses.yaml` je u `realvis_xl_v5` opravený název souboru podle
  toho, co je skutečně na GPU stroji. Tier se neměnil.

## 4. Co je ověřené a co ne

Ověřené 2026-12-16:

- `cd api && make test && make lint && make build`: prošlo.
- `cd app && flutter test`: 16 z 16.
- `flutter analyze`: 5× info „`package:flutter/material.dart` is deprecated“.
  Tři z nich jsou i na `main` (Flutter 3.50). Migraci na `material_ui` v tomhle
  PR nedělej; zmiň ji v PR.
- API nastartuje bez ComfyUI, vrací katalog a odmítá nevalidní recepty
  (neznámá volba, atribut mimo preset, moc voleb u `multi`).
- Vstupy uzlů `IPAdapterAdvanced`, `ImageCrop`, `ImageScale`, `SolidMask`,
  `MaskComposite`, `FeatherMask`, `ImageCompositeMasked` souhlasí se zdrojáky
  ComfyUI na GPU stroji (jen čtení přes ssh).

**Neověřené: jakýkoliv render.** Broker SPARKu byl pozastavený a ve frontě
čekaly cizí úlohy. Všechny váhy identity, denoise a síly pózy jsou výchozí
odhady.

Past: `flutter analyze` na Flutteru 3.50 sám přepíše
`app/analysis_options.yaml` a `app/pubspec.lock`. Necommituj je, vrať je
`git checkout -- <soubor>`.

## 5. Zbývající kroky

### K1. Kontrola stavu

`git status` a gate z oddílu 4. `cd api && make workflows` nesmí změnit nic
v `data/workflows/`. Když ano, grafy v repu jsou zastaralé: zjisti proč, než
je commitneš.

### K2. Ověřovací nástroj

Cíl: jeden příkaz, který po zpřístupnění GPU vyrenderuje sadu kombinací a dá
je vedle sebe k posouzení. Nástroje patří do `bin/`, výstupy do `run/`
(přidej `run/` do `.gitignore`). Bash a python3 jen se standardní knihovnou.

`bin/check-workflows`: porovná `data/workflows/*.api.json` s `/object_info`
běžícího ComfyUI. Hlásí neznámý `class_type`, chybějící povinný vstup a
hodnotu mimo nabídku u výběrových vstupů (tím se chytí chybějící soubor
modelu). `LoadImage.image` přeskoč, obrázky se nahrávají až při renderu.
Výběr umí ComfyUI popsat dvěma tvary (seznam jako první prvek, nebo
`["COMBO", {"options": [...]}]`), ošetři oba. Důvod: ComfyUI umí uzel
s chybějícím vstupem tiše vyřadit a ohlásit úspěch.

`bin/verify-fullbody [--selfie <soubor>]… [--out <adresář>] [--seed N]`:

1. Ověří ComfyUI na `AVATAR_COMFY_URL` (výchozí jako v `api/Makefile`). Když
   neodpovídá, otevře si vlastní ssh tunel a na konci ho zavře podle PID.
2. Pustí `bin/check-workflows`; při chybě končí.
3. Sestaví binárku (`make build`) a spustí ji přímo, ne přes `go run` (u něj
   PID nepatří serveru a ten pak přežije). Volný port, úložiště v `--out`,
   `AVATAR_RENDER_WORKERS=1`. Čeká na `/health`. Ukončuje jen vlastní procesy.
4. Selfie: `POST /v1/faces` (multipart `photos`). Bez `--selfie` si nejdřív
   vyrenderuje syntetický portrét presetem `studio-headshot` bez `face_id`
   a použije ho jako selfie; do souhrnu zapíše, že běh byl syntetický.
5. Rendery jeden po druhém (dva současně půlí propustnost a hrozí OOM):
   `POST /v1/renders`, dotazování `GET /v1/renders/{id}`, stažení
   `/result`. Hotový obrázek přeskoč, ať jde běh po přerušení navázat.
6. Zapíše `index.html` (obrázek, preset, atributy, čas, `identity_warning`,
   `degraded_attrs`) a `summary.json`. Nenulový exit kód, když něco selže.

Sada renderů, stejný seed, názvy voleb jsou z `data/attributes.yaml`:

| # | preset | atributy |
|---|---|---|
| 1 | `fullbody-studio-preview` | žádné |
| 2 | `fullbody-studio` | žádné |
| 3 | `fullbody-studio` | `gender: woman`, `age: thirties`, `build: curvy`, `outfit: evening_gown`, `outfit_material: silk`, `footwear: heels`, `earrings: hoops`, `jewelry_metal: gold`, `pose: hand_on_hip` |
| 4 | `fullbody-studio` | `ethnicity: east_asian`, `hair_style: bob`, `hair_color: black` |
| 5 | `fullbody-studio` | `pose: sitting`, `outfit: business` |
| 6 | `fullbody-studio` | `pose: three_quarter`, `outfit: leather`, `glasses: sunglasses` |
| 7 | `fullbody-studio` | `pose: walking`, `outfit: streetwear`, `footwear: sneakers`, `hair_style: buzz`, `piercings: [nose, septum]`, `tattoos: sleeve` |
| 8 | `fullbody-anime` | žádné |
| 9 | `fullbody-anime` | `gender: woman`, `age: forties`, `hair_style: long_wavy`, `hair_color: platinum`, `skin_tone: 0.9`, `outfit: gothic` |
| 10 | `studio-headshot` | `hair_color: red`, `eye_color: green`, `makeup: glam`, `earrings: drop` (regrese portrétu) |

Co jde zkontrolovat bez GPU (syntaxe, nápověda, chování bez ComfyUI), zkontroluj.

### K3. Dokumentace

Česky, bez domovských cest, LAN adres a názvů strojů (repo je veřejné).

- `docs/postava.md` (nový): slovník po skupinách; jak vzniká prompt (dialekty,
  váhy, negativy, zástupky `{subject} {attrs} {pose} {quality} {trigger}`
  a `{nsfw_lock} {attrs_neg}`); jak se Olinův postup z oddílu 1 mapuje na
  atributy; co je vynecháno a proč; póza, maska identity a průchod obličeje;
  jak přidat volbu, pózu a preset; co je neodladěné.
- `AVATAR_PLAN.md`: celá postava ven z non-goals (§13), čtvrtá vrstva
  `control` (§2), celotělová větev pipeline (§3), datové modely (§7), katalog
  (§10), fáze (§11), rizika (§12).
- `README.md`: struktura, tabulka API, stav, co není ověřeno.
- `CLAUDE.md`: mapa (`data/poses.yaml`, `api/internal/pose/`, `bin/`)
  a invariant o zámku obsahu a dospělých. Nejvýš 80 řádků.

### K4. Commit, push, PR

- Gate z oddílu 4. Soubory přidávej jmenovitě, nikdy `git add -A`.
- Patří tam i PNG koster v `data/workflows/` (malé, deterministické, bez nich
  nejde referenční graf otevřít) a tenhle plán.
- Pre-commit hook hlídá úniky. Nepřeskakuj ho.
- Commit anglicky, PR česky: co přibylo, co je vynecháno a proč, změny chování
  z oddílu 3, co není ověřeno na GPU, jak to vyzkoušet.
- Nemerguj.

### K5. Ověření na GPU a ladění

Všechno přes broker (skill `spark-job`). Nejdřív `sparkctl status`. Když je
broker pozastavený, **neobnovuj ho** a zeptej se Olina. Projekt `avatar` nemá
vlastní strop priority, platí výchozí 20; nezvedej ho.

    sparkctl exec avatar comfyui 45 20 "avatar: ověření celé postavy" -- bin/verify-fullbody --selfie <fotka>

Obrázky nesou tvář skutečného člověka: zůstávají v `run/`, necommitují se
a neposílají se do žádné vnější služby.

Na co se dívat a čím hýbat:

| příznak | kde ladit |
|---|---|
| postava neposlouchá kostru | `pose.weight`, `pose.end` v presetu; tloušťka a jas končetin v `internal/pose` |
| hlava mimo výřez, vidět čtverec kolem hlavy | konstanty `FaceBox` v `pose.go` (2,6× vzdálenost nos–krk, posun 0,15), prolnutí `FeatherMask` |
| tvář není podobná | `identity.ipadapter.weight`, `face_detail.identity_weight`, `face_detail.denoise` nahoru |
| tvář vypadá nalepeně, nesedí světlo | `face_detail.denoise` nahoru, `identity_weight` dolů |
| změna původu se neprojeví / tvář zmizí | `identity_scale` u `ethnicity` (teď 0,75), podlaha `min_identity_scale` (0,4) |
| oblečení nebo postava se ignoruje | váhy ve fragmentech `attributes.yaml`; ověř, že maska identity opravdu omezuje IP-Adapter na hlavu |
| anime: fotorealistická tvář na kresleném těle | `face_detail.identity_weight` a `denoise` v `fullbody-anime` dolů |

Zvlášť ověř:

- User LoRA se trénuje na `sd_xl_base_1.0`, ale `fullbody-studio` jede na
  RealVisXL. Porovnej render s LoRA a bez ní.
- Kostry kreslí vlastní kód, ne OpenPose preprocesor. Jestli je ControlNet
  čte hůř, uprav kreslení podle skutečného výstupu preprocesoru.
- Uzel `ImageCrop` je v novějším ComfyUI označený jako deprecated. Funguje;
  na `ImageCropV2` přejdi, až když zmizí.
- Náhled na Lightningu má 4 kroky v průchodu obličeje; může být nepoužitelný.

Po ladění: `make workflows`, testy, naměřené časy a zjištění do
`docs/postava.md` a README, commit do stejného PR.

### K6. Zpráva Olinovi

Krátce, česky, čitelně na telefonu. Musí v ní být:

- co přibylo a odkaz na PR,
- že explicitní obsah, spodní prádlo a plavky jsou vynechané a proč,
- co je a není ověřené na GPU, s obrázky nebo bez,
- změny chování z oddílu 3,
- že booru preset běží na Illustrious, protože Olinovy modely nejsou
  v licenčním registru,
- otázky jako jeden číslovaný seznam s odpovědí ano/ne nebo a/b/c.

## 6. Mimo rozsah

- Vykonavatelé vrstev `geometry` a `mask` (Fáze 2). Tyhle atributy dál jedou
  jen přes prompt a API je hlásí v `degraded_attrs`.
- Úprava vzhledu z obrazovky výsledku (dnes jen z úvodní obrazovky).
- Migrace appky na `material_ui`.
- Dva starší nálezy ve veřejném repu: LAN adresa v komentáři
  `app/lib/main.dart` a domovská cesta ve výchozí konfiguraci
  `api/internal/train/train.go`. Patří do samostatného PR (skill
  `repo-hygiene`); Olinovi je ale nahlas.

## 7. Hotovo znamená

- PR s kódem, testy, dokumentací a ověřovacím nástrojem, gate zelený.
- Sada z K2 vyrenderovaná aspoň jednou na GPU a posouzená, nebo jasně
  řečeno, že to nešlo a proč.
- Olin má zprávu podle K6.
