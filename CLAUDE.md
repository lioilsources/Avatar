# Avatar (Face Avatar Studio)

<!-- Max 80 řádků. Co se nevejde, jde do docs/ a sem jeden odkaz. Veřejné repo: žádné LAN IP, domovské cesty, ID. -->

## Účel
Appka na portréty a celé postavy z vlastních fotek: Flutter (Android + iOS) + Go API, render přes ComfyUI na SPARKu (SDXL, IP-Adapter, depth/openpose ControlNet, per-user LoRA). API na JODĚ (`AVATAR_MODE=api`), worker na Macu M2 bere GPU jen přes `sparkctl lease`.

## Build a test
```
cd api && make test      # go test ./...
cd api && make lint      # go vet + gofmt
cd api && make build
cd app && flutter analyze
```
Lokální běh: `cd api && make tunnel` + `make run` (:8092, režim local = API + vestavěný worker; `make run-api` + `make run-worker` je produkční tvar), appka `flutter run --dart-define=AVATAR_API_URL=…`. Konfigurace přes `AVATAR_*` proměnné, tabulka v README.

## Mapa
- `data/` licenční registr, atributy, knihovna póz (`poses.yaml`), presety, vygenerované ComfyUI grafy
- `api/` Go backend (chi): SQLite store a fronta jobů, worker, preset store, comfy klient, trénink LoRA, recepty, `internal/pose` kostry
- `deploy/` compose pro JODU (api + Caddy + cloudflared), `deploy.sh`, launchd agent workeru
- `bin/` ověření na GPU (`check-workflows`, `verify-fullbody`); výstupy do gitignorovaného `run/`
- `scripts/` Python skripty pro GPU stroj (trénink LoRA, ořez obličeje, měření podobnosti)
- `app/` Flutter klient (quality gate, upload, editor vzhledu, výsledek)
- `docs/` výsledky fází a licenční audit

## Invarianty
- Licenční čistota je tvrdý constraint: modely mimo `data/licenses.yaml` nebo s tierem `blocked` se nesmí použít; hlídá to `go test ./internal/preset/`.
- Mazání identity maže i odvozená data včetně LoRA (GDPR): na API hned, na GPU stroji jobem `delete`.
- API v režimu api nikdy nevolá ComfyUI; GPU práce jde jen přes frontu a worker s lease brokeru.
- Žádný explicitní obsah, spodní prádlo ani plavky; věk jen dospělí. Každý preset má `nsfw_negative_lock: true` (hlídá test). Výstup nese tvář skutečného člověka.
- Rendery s tváří z fotky (`run/`) se necommitují ani neposílají ven.

## Odchylky
- Odchylka od lang.md: komentáře v kódu jsou česky.

## Kam dál
- `README.md` stav, rozjetí, API, naměřené časy
- `AVATAR_PLAN.md` plán a rozhodnutí
- `docs/postava.md` celá postava, slovník atributů, ladění
- `docs/licence-audit.md`, `docs/faze1-*.md`
