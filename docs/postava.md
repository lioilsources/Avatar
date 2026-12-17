# Celá postava a atributy vzhledu

Z jedné selfie vznikne celá postava: tvář drží identitu z fotky, a postava,
původ, vlasy, oči, líčení, oblečení, šperky a póza se volí atributy.

**Stav k 2026-12-16: kód a testy hotové, na GPU zatím nic nevyrenderováno.**
Váhy identity, denoise a síly pózy jsou výchozí odhady. Ověřuje se přes
[`bin/verify-fullbody`](#ověření-na-gpu).

---

## Slovník

Zdroj pravdy je [`data/attributes.yaml`](../data/attributes.yaml) (verze 2).
Každá volba má český název, fragment pro oba dialekty a podle potřeby
negativ.

| skupina | atributy |
|---|---|
| Základ | `gender`, `age` (jen dospělí: 20–60+), `ethnicity` |
| Postava | `build`, `height`, `shoulders`, `bust`, `hips`, `glutes`, `tattoos` |
| Oči | `eye_size`, `eye_color`, `eyebrows` |
| Rty, nos, tvar | `lips_fullness`, `nose_width`, `jaw_width`, `mood` |
| Vlasy | `hair_style` (24 účesů), `bangs`, `hair_color` (16 barev), `hair_accent` (víc voleb, max 2), `hair_dye` |
| Pleť | `skin_tone`, `freckles`, `beard` |
| Líčení | `makeup`, `lipstick`, `nails` |
| Oblečení | `outfit` (13 stylů), `outfit_color`, `outfit_material`, `outfit_vibe`, `footwear`, `headwear` |
| Šperky | `jewelry_metal`, `earrings`, `piercings` (víc voleb, max 3), `necklace`, `bracelets`, `rings`, `glasses` |
| Póza | `pose` (6 koster, viz níže) |

Výchozí hodnota `original` (oči, účes, barva vlasů, vousy, líčení) znamená
„nech to podle fotky“: do promptu nejde nic.

Preset v `supports_attrs` říká, které atributy umí. Portrét nemá postavu,
oblečení ani pózu; API recept s nepodporovaným atributem odmítne.

---

## Jak vzniká prompt

### Dialekty

Fotorealistické modely (SDXL base, RealVisXL) dostávají přirozený jazyk,
tagové modely (Illustrious) booru tagy. Preset volí dialekt polem
`prompt_dialect`. Fragment se hledá v dialektu presetu, pak v `any`.

| | `natural` | `booru` |
|---|---|---|
| ježek | `buzz cut, very short cropped hair` | `(buzz cut:1.3), very short hair` |
| původ | `African` | `african, (dark skin:1.25), dark-skinned {sex}` |
| silný posuvník | `very dark skin` | `(dark skin:1.3)` |

### Subjekt

Pohlaví je u celé postavy povinné (`required_attrs` presetu, bez něj API vrací 400). Bez něj si model tělo volil sám a na GPU dal mužskou tvář ze selfie na ženskou postavu. Appka u celé postavy ukáže volbu pohlaví přímo nad tlačítkem Vytvořit.

`{subject}` se skládá z pohlaví, věku a původu:

- natural: `a 35 year old African woman`
- booru: `1girl, solo, (mature female:1.35), …` (počet a pohlaví vždy první)

Zástupky `{person}` a `{sex}` ve fragmentech se doplní podle pohlaví. Tag,
jehož zástupka nejde doplnit, se vynechá.

### Šablony presetu

| zástupka | obsah |
|---|---|
| `{subject}` | subjekt výše |
| `{attrs}` | fragmenty změněných atributů v pořadí `prompt_order` (postava → pleť → vlasy → oči → … → oblečení → šperky) |
| `{pose}` | popis zvolené pózy z `data/poses.yaml` |
| `{quality}` | quality tagy podle dialektu |
| `{trigger}` | trigger token user LoRA (jen když je natrénovaná) |
| `{nsfw_lock}` | zámek obsahu a věku (negativ) |
| `{attrs_neg}` | negativy zvolených voleb; chybí-li v šabloně, připojí se na konec |

### Negativy

Každá volba může mít vlastní negativ, jak to dělá ruční postup: ježek
zakazuje `long hair, medium hair, ponytail, braid, curly hair`, africký
původ zakazuje `pale skin`. Duplicitní tagy se slučují.

### Identita vs. změna vzhledu

- `identity_scale`: změna původu snižuje váhu IP-Adapteru na 0,75×, jinak
  by identita z fotky změnu přebila. Podlaha je `min_identity_scale: 0.4`.
- `guard`: varování „podobnost se může ztrácet“ počítá jen změny, které
  tvář opravdu mění. Oblečení, šperky a postava se nepočítají, pohlaví také
  ne (většinou jen potvrzuje fotku), původ váží 1,5.
- `face_pass`: do průchodu obličeje jdou jen fragmenty, které se týkají
  hlavy (vlasy, oči, pleť, líčení, náušnice, pokrývka hlavy), ne oblečení
  ani póza.

### Rysy ze selfie

Test na GPU ukázal, že `fullbody-anime` (Illustrious) podobu z IP-Adapteru
neudrží vůbec a vyšší váha IP-Adapteru výsledek ještě zhorší. Podobu dá
popis viditelných rysů atributy: `gender man, age forties, beard
full_beard, glasses glasses, hair_color auburn, hair_style short` udělal
z obecné bělovlasé postavy poznatelnou karikaturu. Hodnoty „podle fotky“
(`original`, `unspecified`) stylizovaný model nevidí.

Proto se rysy čtou ze selfie automaticky:

1. `POST /v1/faces` zařadí job `analyze`. Worker si ho bere v lease
   `comfyui,vl` a pošle referenční fotku (zmenšenou na 1024 px) vision
   modelu `vl` na Sparku.
2. Zadání (`api/internal/traits`) se skládá z tabulky: klíče `gender`,
   `age`, `beard`, `glasses`, `hair_color`, `hair_style` a jejich volby bez
   „podle fotky“. Nová volba v `attributes.yaml` se do zadání dostane sama.
3. API odpověď parsuje shovívavě (code fence, text okolo) a přísně
   filtruje: klíč nebo volba mimo tabulku vypadne, věk pod `twenties`
   v tabulce není, takže projít nemůže.
4. Render stylizovaného presetu (`category` ≠ `realistic`) doplní rysy
   do atributů, které požadavek nechal prázdné nebo „podle fotky“.
   Výslovná volba uživatele (i „bez brýlí“) platí. Doplněné hodnoty jdou
   do receptu, rerender je zopakuje.
5. Appka po uploadu na rysy chvíli čeká a předvyplní jimi vzhled, jen
   kde uživatel nic nezměnil. U realistického presetu předvybere jen
   povinné pohlaví, zbytek bere model z fotky.

Fotka se analyzuje jen na vlastním GPU stroji a neukládá se tam. Rysy
patří k identitě a mažou se s ní.

---

## Mapování ručního postupu psaní promptů

Atributy vycházejí z Olinova postupu pro Pony/Illustrious/SDXL:

| ruční postup | v appce |
|---|---|
| váhy `(tag:1.3)` | booru fragmenty a silné posuvníky |
| negativ ke každé vlastnosti | `negative` u volby, šablona `{attrs_neg}` |
| `1girl, solo`, `mature female` | subjekt z `gender` a `age` |
| původ a tagy pleti | `ethnicity`, `skin_tone` |
| účesy, barvy, prameny | `hair_style`, `hair_color`, `hair_accent`, `hair_dye`, `bangs` |
| tvar postavy | `build`, `bust`, `hips`, `glutes`, `shoulders`, `height` |
| šperky a piercing | skupina Šperky |
| luxusní oblečení | `outfit`, `outfit_material`, `outfit_vibe` |
| barva očí | `eye_color` |

### Co je vynechané a proč

- **Nahota, sexuální akty, detaily genitálií a ochlupení, spodní prádlo,
  plavky.** Výstup nese tvář skutečného člověka z nahrané fotky a nic
  nezaručí, že fotka patří tomu, kdo ji nahrál. Každý preset má
  `nsfw_negative_lock: true` (hlídá test) a zámek v negativu obsahuje
  i `lingerie, underwear`.
- **Věk pod 20 let.** Atribut `age` nabízí jen dospělé a zámek v negativu
  obsahuje `child, minor, teen, underage`.
- **Pony, WAI, NoobAI, Hassaku.** Nejsou v licenčním registru (Pony je
  `blocked`). Tagový preset proto běží na Illustrious XL v2.0.

---

## Póza a identita na celé postavě

Licenčně čistý detektor obličeje nemáme (InsightFace a YOLO detektory
nejsou povolené). Proto je póza z knihovny ručně psaných koster a poloha
hlavy je známá předem.

```
kostra (data/poses.yaml) ──► PNG kostry ──► openpose ControlNet ──┐
        │                                                        ▼
        └─► výřez hlavy (FaceBox) ─► maska IP-Adapteru ──► base render (celá postava)
                     │                                           │
                     └──────────────► výřez ─► zvětšení ─► img2img se silnější identitou
                                                                 │
                                         zmenšení ─► vlepení s prolnutím ─► výstup
```

- **Knihovna póz** [`data/poses.yaml`](../data/poses.yaml): `standing`,
  `hand_on_hip`, `arms_crossed`, `walking`, `sitting`, `three_quarter`.
  18 bodů OpenPose v pixelech plátna 832×1216, kreslí je
  `api/internal/pose` v čistém Go (barvy OpenPose).
- **Výřez hlavy:** čtverec o straně 2,6× vzdálenosti nos–krk, střed mírně
  nad nosem, zarovnaný na násobky 8.
- **Maska identity:** IP-Adapter plus-face působí jen v oblasti hlavy, ať
  netáhne celý obrázek k detailu obličeje.
- **Průchod obličeje** (`face_detail` v presetu): výřez se zvětší na
  `size`, přegeneruje s `denoise` a vahou identity `identity_weight`
  a vlepí zpět s prolnutím okrajů. Jen základní uzly ComfyUI.

### Presety

| preset | model | k čemu |
|---|---|---|
| `fullbody-studio` | RealVisXL V5 | fotorealistická postava, 832×1216 |
| `fullbody-studio-preview` | RealVisXL V5 + Lightning 8 kroků | rychlý náhled, 704×1024 |
| `fullbody-anime` | Illustrious XL v2.0, booru | kreslená postava |
| `fullbody-beach` | RealVisXL V5, natural | postava na pláži v letním oblečení (plavky v negativu) |
| `fullbody-anime-beach` | Illustrious XL v2.0, booru | kreslená postava na pláži |

---

## Jak přidat

- **Volbu:** do `options`, `option_labels.cs` a fragment do `prompt` pro
  oba dialekty (nebo `any`). Test `TestEveryOptionHasFragmentsInBothDialects`
  a `TestEveryOptionHasCzechLabel` chybu chytí.
- **Pózu:** kostru do `data/poses.yaml` a volbu do atributu `pose`.
  `ValidatePoses` při startu API i v testu hlídá, že se obojí shoduje.
  Náhled kostry: `cd api && make workflows`.
- **Preset:** JSON podle `_schema.json`; `face_detail` vyžaduje `pose`.
  Model jen z `data/licenses.yaml`.

---

## Ověření na GPU

Přes broker, jeden příkaz:

```bash
sparkctl exec avatar comfyui,vl 45 20 "avatar: ověření celé postavy" -- bin/verify-fullbody --selfie <fotka>
```

Nástroj zkontroluje grafy proti `/object_info` (`bin/check-workflows`),
spustí API, nahraje selfie a vyrenderuje 10 kombinací do
`run/verify-fullbody/index.html`. Bez `--selfie` použije syntetický
portrét. Rysy přečtené ze selfie vypíše do logu i do `index.html`; když
vision model neodpovídá ani přes tunel, jede dál bez nich. Výstupy nesou
tvář skutečného člověka: necommitovat, nesdílet.

### Co je neodladěné

| příznak | kde ladit |
|---|---|
| postava neposlouchá kostru | `pose.weight`, `pose.end` v presetu; kreslení v `api/internal/pose` |
| hlava mimo výřez, vidět čtverec | konstanty `FaceBox` v `pose.go`, prolnutí `FeatherMask` |
| tvář není podobná | `identity.ipadapter.weight`, `face_detail.identity_weight`, `face_detail.denoise` |
| tvář vypadá nalepeně | `face_detail.denoise` nahoru, `identity_weight` dolů |
| změna původu se neprojeví | `identity_scale` u `ethnicity`, `min_identity_scale` |
| anime: postava není podobná | rysy ze selfie v `index.html` (sedí?), zadání v `api/internal/traits` |
| anime: fotorealistická tvář | `face_detail.identity_weight` a `denoise` ve `fullbody-anime` dolů |
| anime: prázdný obličej bez rysů | `face_detail.identity_weight` vysoko; 0,7 dávalo prázdnou tvář, 0,3 čitelné oči i brýle (GPU 17. 12.) |

Otevřené otázky:

- User LoRA se trénuje na `sd_xl_base_1.0`, `fullbody-studio` jede na
  RealVisXL. Jestli LoRA na jiném checkpointu pomáhá, ukáže až render.
- Kostry kreslí vlastní kód, ne OpenPose preprocesor; ControlNet je může
  číst hůř.
- Náhled na Lightningu má v průchodu obličeje jen 4 kroky.

## Ukázky 17. 12. (GPU, 69 renderů)

- Zámek obsahu (`nsfwNegative`) vylučuje i plavky, podprsenku, výstřih a odhalené břicho; anime presety navíc přehnaná prsa.
- Gotika a boho mají neutrální popis, u mužů dřív dávaly šaty. Boho u muže pořád tíhne ke kimonu.
- Booru `plus_size` je `chubby {sex}`; u mužů v anime to pořád vychází měkce.
- Otevřené: Illustrious bez zvolené velikosti poprsí kreslí velká prsa, protože výchozí volba se do promptu nepíše. Řešení: u booru dialektu psát i výchozí `medium breasts` pro ženy.
- Gangsta u ženy občas odhalí břicho i přes zámek.
- Vousy u celé postavy (realistic) se z promptu neprojeví, když je selfie oholené; portrét je bere.

## Zesílení postavy 17. 12. (GPU, 11 renderů)

- RealVis držel postavu z fotek a atributy těla skoro nebyly vidět. Natural fragmenty stavby, výšky, poprsí, boků a zadku mají teď váhy 1.2–1.3.
- Ověřeno: velké a ploché poprsí jsou zřetelně odlišné, široké boky a plnoštíhlá postava u ženy viditelné, svalnatý a hubený muž taky.
- Plnoštíhlý muž potřeboval i `heavyset overweight body, round belly`, samotné `plus-size full figure` je žensky laděné.
- Vousy: změna oslabí identitu (`identity_scale: 0.6`), jinak ji dorenderování obličeje vrátí podle oholené selfie. Portrét dá plný plnovous, celá postava z oholené selfie zatím jen krátký vous.

