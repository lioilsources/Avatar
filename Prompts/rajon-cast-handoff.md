# Předání: vestavěné obsazení pro Rajón (část B)

Předání ze session v repu Rajón, 29. 12. 2026. Úplné zadání je `rajon-balicek.md`;
tady jsou rozhodnutí a stav, které k němu přibyly.

## Rozhodnutí (Olin 29. 12. 2026, „1 b 2 b“)

1. Obsazení dělá session v tomhle repu, ne session Rajónu.
2. Styl portrétu: **realističtější malba**, ne kreslený styl s obrysy. Platí místo
   věty o stylu v `rajon-balicek.md` §2.3. Pozadí, rozměry a invarianty zůstávají.

## Co je na řadě

Jen **část B** (§3 zadání): 24 portrétů bez skutečné tváře. Část A (export vlastní
tváře z appky) počká.

1. Preset `rajon-portrait`: hlava a ramena zepředu, mírně z nadhledu, malba, model
   z `data/licenses.yaml` (ne `blocked`), `nsfw_negative_lock: true`, pozadí `#1E1F24`.
2. Render bez identity: recept bez `face_id`, jen prompt a seed (`identity: optional`,
   větev grafu bez IP-Adapteru a LoRA).
3. `data/rajon.yaml`: seznam atributů níže, test proti `attributes.yaml`.
4. `data/rajon-cast.yaml`: 24 receptů (jméno, seed, atributy) napříč pohlavím, původem,
   věkem 20–60+, postavou a oblečením. Jen dospělí.
5. `bin/rajon-cast`: GPU jen přes `sparkctl lease` (ComfyUI). Nejdřív pilot s pěti
   recepty a galerie Olinovi, pak celá dávka. Výstup `run/rajon-cast/*.rajon`,
   `CREDITS.md` (model, licence, seed) a `index.html`.
6. Testy podle §4 zadání.

## Atributy, které Rajón čte

Rajón má stejný seznam v `tool/avatar/rajon_attrs.yaml` (verze 2) a skript
`tool/avatar/sync_attrs.py` ho ověřuje proti `data/attributes.yaml` tohoto repa
a proti volitelnému `data/rajon.yaml`. První volba je výchozí.

```yaml
version: 2
attributes:
  gender: [man, woman, androgynous]
  ethnicity: [mediterranean, nordic, latin_american, middle_eastern, south_asian, east_asian, southeast_asian, african]
  build: [average, slim, athletic, muscular, plus_size]
  height: [average, petite, tall]
  hair_style: [short, buzz, bald, undercut, mohawk, bob, long_straight, curly, afro, dreadlocks, ponytail, bun]
  hair_color: [dark_brown, black, brown, blonde, platinum, red, grey, white, blue, pink, green]
  beard: [none, stubble, short_beard, full_beard, goatee, moustache]
  outfit: [streetwear, casual, shirt_jeans, tank_top, leather, business, knitwear, sportswear, punk, gangsta]
  outfit_color: [grey, black, white, red, blue, green, pink, purple, gold, beige]
  headwear: [none, cap, beanie, hat, beret, headscarf]
  glasses: [none, glasses, round, sunglasses]
```

Když se tu klíče změní, ozve se to v Rajónu při `sync_attrs.py --check`.

## Co s tím udělá Rajón (krok Z4b)

- Balíčky z `run/rajon-cast/` přibalí do `assets/avatar/cast/` (smí, protože nenesou
  skutečnou tvář) i s `CREDITS.md`.
- `rajon.json` čte formátem z §2.1 (`format: 1`, `attrs_version: 2`).
- Portréty použije v titulcích, na kartách party a pro soupeřův gang.

Až bude dávka hotová a Olin vybere, stačí do Rajónu dát vědět cestou k `run/rajon-cast/`
(nebo PR s vybranými balíčky), zbytek udělá session Rajónu.
