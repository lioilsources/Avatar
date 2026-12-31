# ROADMAP — Avatar

Face Avatar Studio: portréty a celé postavy z vlastních fotek; Flutter + Go API, ComfyUI na SPARKu (SDXL, IP-Adapter, LoRA)

Rozdíl mezi plánem a skutečným stavem k **31. 12. 2026**, ověřeno proti hlavní větvi repa. Co z repa ověřit nejde, je označené „neověřeno“.

## Stav

- Stav: aktivní
- Poslední commit 2026-12-31
- Sdílené balíčky: žádné; chybí Ol1n Pass, telemetrie, žádost o hodnocení

## Zbývá

- [ ] Fáze 1: podobnost – DoD nesplněné, měření metodologicky vadné (referenční sada z IP-Adapteru); přeměřit a laděním LoRA (`README.md`, `docs/faze1-mereni.md`)
- [ ] Celá postava: ověřit a vyladit váhy na GPU přes `bin/verify-fullbody` (`AVATAR_PLAN.md` §11, `Prompts/fullbody-dokonceni.md`)
- [ ] Rajón: herní balíček `.rajon` a vestavěné obsazení (kód z PR #18/#19 je; zbytek zadání neověřen) (`Prompts/rajon-balicek.md`, `rajon-cast-handoff.md`)
- [ ] Fáze 2 Tweak engine: MediaPipe/SAM masky, TPS warp, slidery rty a vlasy (`AVATAR_PLAN.md` §11)
- [ ] Fáze 3 presety a recipes: 15+ presetů, undo/redo, tuning na 30 obličejích, rozhodnout o anime/SD 3.5 (`AVATAR_PLAN.md` §11; část kódu už existuje – neověřeno)
- [ ] Fáze 4 compliance a release: consent gate, NSFW klasifikátor, C2PA, IAP, licenční audit (`AVATAR_PLAN.md` §11)
- [ ] Optimalizace: depth hint cachovat při zakládání identity, final 21,4 s vs cíl < 20 s (`README.md`)

## Údržba

Po milníku odškrtni hotové, doplň nové a oprav datum. Podrobnosti patří do plánů, tady je jen výtah.
