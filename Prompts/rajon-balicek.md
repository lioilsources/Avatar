# Herní balíček pro Rajón

Zadání pro session v tomhle repu (Opus). Vzniklo 18. 12. 2026 z plánu hry Rajón
(`lioilsources/Rajon`, `Prompts/09-PLAN-zabava.md` §5, krok Z4). Olin na otázku
„Mám do repa Avatar připravit zadání exportu herního balíčku?“ odpověděl „ano“.

## 1. Proč

Rajón je mobilní akční hra shora na mapě Prahy 6. V kroku Z4 dostane šatnu: hráč si
nastaví postavu, gang a členy party. Ve světě je postava malá kloubová figurka viděná
shora, v titulcích, na kartách party a na plakátu „Hledá se“ je portrét.

Obojí má vzniknout z **jednoho receptu** se stejnými klíči atributů, jaké má
`data/attributes.yaml`. Rajón z receptu nakreslí figurku sám. Portrét umí jen Avatar.

Rajón začne s vestavěnými portréty (část B). Vlastní tvář z fotky (část A) přijde, až
bude celá postava ověřená na GPU (`docs/postava.md`). Pořadí v tomhle repu je tedy B, pak A.

## 2. Část A: export balíčku z appky

### 2.1 Formát

Soubor `<jméno>.rajon`. Je to zip se dvěma soubory:

```
rajon.json      recept pro hru
portrait.png    portrét 512 × 512, sRGB, průhledné nebo jednobarevné pozadí
```

`rajon.json`:

```json
{
  "format": 1,
  "attrs_version": 2,
  "name": "Jirka",
  "attrs": { "gender": "man", "ethnicity": "mediterranean", "build": "athletic", "hair_style": "buzz",
             "hair_color": "black", "beard": "stubble", "outfit": "streetwear", "outfit_color": "green",
             "headwear": "cap", "glasses": "none" },
  "portrait": "portrait.png"
}
```

- `attrs` nese jen atributy ze seznamu §2.2. Ostatní se nevyvážejí.
- Hodnoty jsou klíče voleb z `data/attributes.yaml`. `original` (nech podle fotky) se
  před exportem nahradí volbou, kterou vision model z fotky odhadl. Když odhad není,
  atribut se vynechá a Rajón použije výchozí.
- Žádné `face_id`, LoRA, seed, hashe modelů ani ID zařízení. Balíček nesmí jít spárovat
  s identitou na serveru.

### 2.2 Atributy, které hra použije

Jen ty, které jsou poznat na figurce shora nebo v malém portrétu:

`gender`, `ethnicity` (barva pleti figurky), `build`, `height`, `hair_style`, `hair_color`,
`beard`, `outfit`, `outfit_color`, `headwear`, `glasses`.

Seznam je v `data/rajon.yaml`, aby ho Rajón mohl převzít skriptem (`tool/avatar/sync_attrs.py`
v repu Rajón čte `attributes.yaml` a `rajon.yaml`). Při změně klíčů v `attributes.yaml`
musí test v tomhle repu ověřit, že každý klíč a každá volba v `rajon.yaml` existuje.

### 2.3 Portrét

- Nový preset `rajon-portrait`: hlava a ramena zepředu, mírně z nadhledu, výraz sebevědomý
  (atribut `mood`), realističtější malba (rozhodnutí 29. 12. 2026, viz `rajon-cast-handoff.md`).
  Konkrétní model vybrat z `data/licenses.yaml`; tier `blocked` nepoužít.
- Pozadí jednobarevné (`#1E1F24`) nebo průhledné; Rajón ho ořízne do kruhu nebo čtverce.
- Výstup 1024 px, do balíčku zmenšený na 512 px.
- Platí všechny invarianty repa: jen dospělí, `nsfw_negative_lock: true`, žádný explicitní obsah.

### 2.4 Appka

- Ve výsledku renderu tlačítko **„Do Rajónu“**: vyrenderuje portrét presetem
  `rajon-portrait`, pokud ještě není, složí balíček a otevře systémové sdílení
  (uložit do Souborů, AirDrop, poslat).
- Balíček vzniká v zařízení. Server ho neukládá a nikam ho neposílá.
- Text u tlačítka (cs, en): balíček obsahuje portrét s tvou tváří; sdílej ho jen tam, kam chceš.

### 2.5 Mazání

Balíček je kopie mimo appku. Smazání identity ho smazat nemůže, proto to musí stát
v textu mazání identity: „Herní balíčky, které jsi vyvezl, smaž v cílové appce.“

## 3. Část B: vestavěné obsazení pro hru (bez skutečné tváře)

Rajón přibalí 24 portrétů pro hráče, partu a soupeřící gang. Žádný nesmí nést tvář
skutečného člověka.

- Režim renderu **bez identity**: recept bez `face_id`, preset `rajon-portrait`, jen
  textový prompt a seed. Pokud pipeline dnes tvář vyžaduje, přidat do presetu
  `identity: optional` a větev grafu bez IP-Adapteru a LoRA.
- `bin/rajon-cast`: přečte `data/rajon-cast.yaml` (24 receptů s jménem a seedem, různé
  pohlaví, původ, věk 20–60+, postava a styl oblečení), pustí rendery přes frontu
  a lease jako ostatní dávky, výsledky uloží do `run/rajon-cast/` jako balíčky `.rajon`
  a k nim `CREDITS.md` (model, licence, seed). Tyhle rendery tvář z fotky neobsahují,
  takže je smí Rajón commitnout.
- Galerie `run/rajon-cast/index.html` pro výběr. Olin může vadné kusy přegenerovat s jiným seedem.

## 4. Testy

- `go test`: balíček neobsahuje `face_id` ani jiné identifikátory; `attrs` jen z `rajon.yaml`;
  `original` se nevyveze; formát se přečte zpět.
- Test, že `rajon.yaml` sedí na `attributes.yaml`.
- Preset `rajon-portrait` prochází licenčním testem a má `nsfw_negative_lock`.
- Ověření na GPU: `bin/rajon-cast` s pěti recepty, galerie ukázat Olinovi.

## 5. Co dodá Rajón (mimo tohle repo)

Import `.rajon` v šatně, mapování atributů na figurku shora, přibalení obsazení
do `assets/avatar/cast/`. Popsané v `Prompts/09-PLAN-zabava.md` §5 v repu Rajón.
