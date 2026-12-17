package comfy

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/face"
	"github.com/ol1n/avatar/api/internal/pose"
	"github.com/ol1n/avatar/api/internal/preset"
	"github.com/ol1n/avatar/api/internal/recipe"
)

const fullBodyPreset = "fullbody-studio"

func poseLibrary(t *testing.T) *pose.Library {
	t.Helper()
	lib, err := pose.Load(filepath.Join("..", "..", "..", "data", "poses.yaml"))
	if err != nil {
		t.Fatalf("poses.yaml: %v", err)
	}
	return lib
}

// buildPreset sestaví graf pro libovolný preset z repa včetně pózy,
// stejně jako to dělá render worker.
func buildPreset(t *testing.T, id string, mutate func(*BuildInput)) (Graph, *BuildInput) {
	t.Helper()
	ps, tb := fixtures(t)
	p, ok := ps.Get(id)
	if !ok {
		t.Fatalf("preset %s chybí", id)
	}

	in := &BuildInput{
		Preset:       p,
		Table:        tb,
		Registry:     ps.Registry(),
		Recipe:       &recipe.Recipe{ID: "test-recipe", Seed: 42, Attrs: attrs.Vector{}},
		Face:         &face.Face{ID: "test-face", RefCrop: "/tmp/x.jpg"},
		RefImageName: "ref.jpg",
	}
	if mutate != nil {
		mutate(in)
	}

	// Póza až po mutate — atribut `pose` v receptu ji mění.
	pp, err := ResolvePose(in.Preset, in.Recipe, poseLibrary(t))
	if err != nil {
		t.Fatalf("ResolvePose: %v", err)
	}
	if pp != nil && in.PoseImageName == "" {
		in.Pose, in.PoseImageName = pp, "pose.png"
	}

	g, _, err := Build(*in)
	if err != nil {
		t.Fatalf("Build(%s) selhal: %v", id, err)
	}
	return g, in
}

func assertLinksValid(t *testing.T, g Graph) {
	t.Helper()
	for id, n := range g {
		for input, val := range n.Inputs {
			arr, ok := val.([]any)
			if !ok || len(arr) != 2 {
				continue
			}
			target, ok := arr[0].(string)
			if !ok {
				continue
			}
			if _, exists := g[target]; !exists {
				t.Errorf("uzel %s (%s) má vstup %q odkazující na neexistující uzel %q",
					id, n.ClassType, input, target)
			}
		}
	}
}

func linkTarget(t *testing.T, n Node, input string) string {
	t.Helper()
	arr, ok := n.Inputs[input].([]any)
	if !ok || len(arr) != 2 {
		t.Fatalf("vstup %q uzlu %s není odkaz: %v", input, n.ClassType, n.Inputs[input])
	}
	return arr[0].(string)
}

// richAttrs je vektor, který sáhne do každé skupiny atributů.
func richAttrs() attrs.Vector {
	return attrs.Vector{
		"gender": "woman", "age": "thirties", "ethnicity": "african",
		"build": "curvy", "bust": "small", "hips": "wide",
		"hair_style": "short_curly", "hair_color": "platinum", "hair_accent": []any{"pink", "blue"},
		"eye_color": "blue", "makeup": "glam", "lipstick": "red",
		"outfit": "evening_gown", "outfit_material": "silk", "footwear": "heels",
		"earrings": "hoops", "necklace": "layered", "piercings": []any{"nose"},
		"jewelry_metal": "gold", "skin_tone": 0.9, "mood": "confident",
	}
}

func allPresetIDs(t *testing.T) []string {
	t.Helper()
	ps, _ := fixtures(t)
	var ids []string
	for _, p := range ps.List(false) {
		ids = append(ids, p.ID)
	}
	return ids
}

// ---------------------------------------------------------------- graf

func TestEveryPresetBuildsWithValidLinks(t *testing.T) {
	for _, id := range allPresetIDs(t) {
		g, _ := buildPreset(t, id, func(in *BuildInput) { in.Recipe.Attrs = richAttrs() })
		assertLinksValid(t, g)
	}
}

// TestNoPlaceholderSurvivesInAnyPrompt: nerozvinutá zástupka v promptu je
// pro model šum a pozná se až na obrázku.
func TestNoPlaceholderSurvivesInAnyPrompt(t *testing.T) {
	for _, id := range allPresetIDs(t) {
		g, _ := buildPreset(t, id, func(in *BuildInput) {
			in.Recipe.Attrs = richAttrs()
			in.Face.LoRAPath = "avatar/test.safetensors"
			in.Face.LoRATrigger = "ohwxabc person"
		})
		for nodeID, n := range g {
			if n.ClassType != "CLIPTextEncode" {
				continue
			}
			text, _ := n.Inputs["text"].(string)
			if strings.ContainsAny(text, "{}") {
				t.Errorf("preset %s, uzel %s: v promptu zůstala zástupka: %q", id, nodeID, text)
			}
			if strings.Contains(text, ", ,") || strings.HasPrefix(text, ",") || text == "" {
				t.Errorf("preset %s, uzel %s: prompt má prázdnou položku: %q", id, nodeID, text)
			}
		}
	}
}

// TestEveryPresetKeepsLocksInNegative: zámek obsahu i věku musí být
// v negativu každého presetu z repa, ať si uživatel navolí cokoliv.
func TestEveryPresetKeepsLocksInNegative(t *testing.T) {
	for _, id := range allPresetIDs(t) {
		g, _ := buildPreset(t, id, func(in *BuildInput) { in.Recipe.Attrs = richAttrs() })
		neg := negativePrompt(t, g)
		for _, term := range []string{"nsfw", "nude", "explicit", "lingerie", "swimsuit", "bikini", "cleavage", "child", "minor", "teen", "underage"} {
			if !strings.Contains(neg, term) {
				t.Errorf("preset %s: negativ neobsahuje %q", id, term)
			}
		}
	}
}

func TestFullBodyUsesSkeletonNotDepthFromSelfie(t *testing.T) {
	g, in := buildPreset(t, fullBodyPreset, nil)

	// Depth z fotky by celé postavě vnutil kompozici selfie.
	if _, _, ok := findNode(g, "DepthAnythingV2Preprocessor"); ok {
		t.Error("celotělový graf obsahuje depth preprocesor z referenční fotky")
	}

	apply, ok := g["71"]
	if !ok || apply.ClassType != "ControlNetApplyAdvanced" {
		t.Fatalf("chybí ControlNet pózy, uzel 71 = %+v", apply)
	}
	loader := g[linkTarget(t, apply, "control_net")]
	if name, _ := loader.Inputs["control_net_name"].(string); !strings.Contains(name, "openpose") {
		t.Errorf("póza nejede přes openpose ControlNet: %q", name)
	}
	hint := g[linkTarget(t, apply, "image")]
	if hint.ClassType != "LoadImage" || hint.Inputs["image"] != in.PoseImageName {
		t.Errorf("hint pózy není nahraná kostra: %+v", hint)
	}
	if apply.Inputs["strength"] != in.Preset.Pose.Weight {
		t.Errorf("síla pózy = %v, v presetu %v", apply.Inputs["strength"], in.Preset.Pose.Weight)
	}

	// Sampler musí brát conditioning už s pózou.
	if got := linkTarget(t, g[SamplerNodeID], "positive"); got != "71" {
		t.Errorf("sampler bere positive z uzlu %s, čekán ControlNet pózy", got)
	}
}

// TestIdentityIsMaskedToHead: bez masky táhne plus-face celý obrázek
// k detailu obličeje a pere se s promptem o postavu.
func TestIdentityIsMaskedToHead(t *testing.T) {
	g, in := buildPreset(t, fullBodyPreset, nil)
	res := in.Preset.Res()
	box := in.Pose.FaceBox(res.Width, res.Height)

	ipa := g["42"]
	mask := g[linkTarget(t, ipa, "attn_mask")]
	if mask.ClassType != "MaskComposite" {
		t.Fatalf("attn_mask vede na %s", mask.ClassType)
	}
	if mask.Inputs["x"] != box.X || mask.Inputs["y"] != box.Y {
		t.Errorf("maska hlavy je na (%v, %v), výřez hlavy na (%d, %d)", mask.Inputs["x"], mask.Inputs["y"], box.X, box.Y)
	}
	canvas := g[linkTarget(t, mask, "destination")]
	if canvas.Inputs["width"] != res.Width || canvas.Inputs["height"] != res.Height || canvas.Inputs["value"] != 0.0 {
		t.Errorf("podklad masky nesedí na obrázek: %+v", canvas.Inputs)
	}
	head := g[linkTarget(t, mask, "source")]
	if head.Inputs["width"] != box.Size || head.Inputs["value"] != 1.0 {
		t.Errorf("maska hlavy má špatnou velikost: %+v", head.Inputs)
	}

}

func TestFaceDetailPassCropsRendersAndPastesBack(t *testing.T) {
	g, in := buildPreset(t, fullBodyPreset, nil)
	res := in.Preset.Res()
	box := in.Pose.FaceBox(res.Width, res.Height)
	fd := in.Preset.FaceDetail

	crop := g["90"]
	if crop.ClassType != "ImageCrop" || crop.Inputs["x"] != box.X || crop.Inputs["y"] != box.Y ||
		crop.Inputs["width"] != box.Size || crop.Inputs["height"] != box.Size {
		t.Fatalf("výřez hlavy nesedí na kostru: %+v, čekáno %+v", crop.Inputs, box)
	}
	if got := linkTarget(t, crop, "image"); got != "82" {
		t.Errorf("výřez se bere z uzlu %s, čekán dekódovaný base render (82)", got)
	}

	up := g["91"]
	if up.Inputs["width"] != fd.DetailSize() || up.Inputs["height"] != fd.DetailSize() {
		t.Errorf("zvětšení výřezu = %v×%v, čekáno %d", up.Inputs["width"], up.Inputs["height"], fd.DetailSize())
	}

	ks := g[FaceSamplerNodeID]
	if ks.ClassType != "KSampler" {
		t.Fatalf("uzel %s není KSampler", FaceSamplerNodeID)
	}
	if ks.Inputs["denoise"] != fd.Denoise || ks.Inputs["steps"] != fd.Steps {
		t.Errorf("sampler obličeje: denoise=%v steps=%v, v presetu %v/%v",
			ks.Inputs["denoise"], ks.Inputs["steps"], fd.Denoise, fd.Steps)
	}
	if ks.Inputs["seed"] != int64(42) {
		t.Errorf("sampler obličeje má seed %v — stejný recept by nedal stejný obličej", ks.Inputs["seed"])
	}
	// Kostra celé postavy do výřezu hlavy nepatří.
	if got := linkTarget(t, ks, "negative"); got != "21" {
		t.Errorf("negativ průchodu obličeje jde přes uzel %s, čekán čistý text (21)", got)
	}
	if got := linkTarget(t, ks, "positive"); got != "93" {
		t.Errorf("positive průchodu obličeje jde přes uzel %s, čekán vlastní prompt (93)", got)
	}

	paste := g["100"]
	if paste.ClassType != "ImageCompositeMasked" || paste.Inputs["x"] != box.X || paste.Inputs["y"] != box.Y {
		t.Fatalf("vlepení obličeje nesedí na výřez: %+v", paste.Inputs)
	}
	if got := linkTarget(t, paste, "destination"); got != "82" {
		t.Errorf("obličej se vlepuje do uzlu %s, čekán base render (82)", got)
	}
	down := g[linkTarget(t, paste, "source")]
	if down.Inputs["width"] != box.Size {
		t.Errorf("obličej se před vlepením nezmenšil zpět na výřez: %+v", down.Inputs)
	}
	// Prolnutí do ztracena, jinak je kolem hlavy vidět čtverec.
	feather := g[linkTarget(t, paste, "mask")]
	if feather.ClassType != "FeatherMask" || feather.Inputs["left"].(int) < box.Size/4 {
		t.Errorf("maska vlepení nemá prolnutí: %+v", feather)
	}

	if got := linkTarget(t, g["83"], "images"); got != "100" {
		t.Errorf("ukládá se uzel %s, čekán obrázek s vlepeným obličejem (100)", got)
	}
}

func TestFaceDetailIdentityIsStrongerAndUnmasked(t *testing.T) {
	g, in := buildPreset(t, fullBodyPreset, nil)

	base, detail := g["42"], g["94"]
	if detail.ClassType != "IPAdapterAdvanced" {
		t.Fatalf("průchod obličeje nemá vlastní IP-Adapter: %+v", detail)
	}
	if detail.Inputs["weight"] != in.Preset.FaceDetail.IdentityWeight {
		t.Errorf("váha identity ve výřezu = %v, v presetu %v", detail.Inputs["weight"], in.Preset.FaceDetail.IdentityWeight)
	}
	if detail.Inputs["weight"].(float64) <= base.Inputs["weight"].(float64) {
		t.Errorf("identita ve výřezu (%v) není silnější než v base (%v)", detail.Inputs["weight"], base.Inputs["weight"])
	}
	if _, has := detail.Inputs["attn_mask"]; has {
		t.Error("IP-Adapter ve výřezu má masku — tam je obličej přes celý obraz")
	}
	// Oba průchody stojí na modelu po LoRA, ne jeden na druhém: jinak by
	// se IP-Adapter aplikoval dvakrát.
	if a, b := linkTarget(t, base, "model"), linkTarget(t, detail, "model"); a != b {
		t.Errorf("IP-Adaptery stojí na různých modelech (%s vs %s)", a, b)
	}
	if got := linkTarget(t, g[FaceSamplerNodeID], "model"); got != "94" {
		t.Errorf("sampler obličeje bere model z uzlu %s", got)
	}
}

func TestFacePromptCarriesHeadAttrsOnly(t *testing.T) {
	g, _ := buildPreset(t, fullBodyPreset, func(in *BuildInput) { in.Recipe.Attrs = richAttrs() })

	full := positivePrompt(t, g)
	faceP := promptByTitle(t, g, "face positive")

	for _, want := range []string{"35 year old African woman", "blue eyes", "hoop earrings", "platinum blonde hair", "red lipstick"} {
		if !strings.Contains(faceP, want) {
			t.Errorf("prompt obličeje neobsahuje %q: %q", want, faceP)
		}
	}
	for _, bad := range []string{"full body", "standing", "gown", "heels", "hips", "curvy", "necklace"} {
		if strings.Contains(faceP, bad) {
			t.Errorf("prompt obličeje obsahuje %q: %q", bad, faceP)
		}
	}
	// Hlavní prompt naopak nese všechno, včetně pózy.
	for _, want := range []string{"35 year old African woman", "full body shot, standing", "curvy hourglass figure", "evening gown", "high heel pumps", "wide hips"} {
		if !strings.Contains(full, want) {
			t.Errorf("hlavní prompt neobsahuje %q: %q", want, full)
		}
	}
}

func TestAttributeNegativesReachNegativePrompt(t *testing.T) {
	v := attrs.Vector{"hair_style": "buzz", "ethnicity": "african"}

	// Šablona se zástupkou {attrs_neg}.
	g, _ := buildPreset(t, fullBodyPreset, func(in *BuildInput) { in.Recipe.Attrs = v })
	neg := negativePrompt(t, g)
	for _, want := range []string{"long hair", "pale skin"} {
		if !strings.Contains(neg, want) {
			t.Errorf("negativ neobsahuje %q: %q", want, neg)
		}
	}

	// Šablona bez zástupky — negativy se připojí na konec.
	ps, _ := fixtures(t)
	p, _ := ps.Get("studio-headshot")
	old := *p
	old.NegativeTemplate = "{nsfw_lock}, blurry"
	g2, _ := buildDefault(t, func(in *BuildInput) {
		in.Preset = &old
		in.Recipe.Attrs = attrs.Vector{"hair_style": "buzz"}
	})
	if neg := negativePrompt(t, g2); !strings.HasSuffix(neg, "curly hair") || !strings.Contains(neg, "blurry, long hair") {
		t.Errorf("negativy se nepřipojily za šablonu bez zástupky: %q", neg)
	}
}

func TestEthnicityChangeLowersIdentityWeight(t *testing.T) {
	plain, in := buildPreset(t, fullBodyPreset, nil)
	changed, _ := buildPreset(t, fullBodyPreset, func(in *BuildInput) {
		in.Recipe.Attrs = attrs.Vector{"ethnicity": "east_asian"}
	})

	for _, id := range []string{"42", "94"} {
		before, after := plain[id].Inputs["weight"].(float64), changed[id].Inputs["weight"].(float64)
		if after >= before {
			t.Errorf("uzel %s: váha identity při změně původu neklesla (%v → %v)", id, before, after)
		}
		if after < before*in.Table.MinIdentityScale-0.001 {
			t.Errorf("uzel %s: váha identity %v spadla pod podlahu", id, after)
		}
	}
}

func TestPoseAttributeOverridesPresetDefault(t *testing.T) {
	ps, _ := fixtures(t)
	p, _ := ps.Get(fullBodyPreset)
	lib := poseLibrary(t)

	def, err := ResolvePose(p, &recipe.Recipe{Attrs: attrs.Vector{}}, lib)
	if err != nil || def.ID != p.Pose.Default {
		t.Fatalf("bez atributu čekána výchozí póza %q, je %v (err %v)", p.Pose.Default, def, err)
	}
	over, err := ResolvePose(p, &recipe.Recipe{Attrs: attrs.Vector{"pose": "sitting"}}, lib)
	if err != nil || over.ID != "sitting" {
		t.Fatalf("atribut pose nepřebil výchozí pózu: %v (err %v)", over, err)
	}
	if _, err := ResolvePose(p, &recipe.Recipe{Attrs: attrs.Vector{"pose": "levitace"}}, lib); err == nil {
		t.Error("neznámá póza prošla")
	}
	if _, err := ResolvePose(p, &recipe.Recipe{}, nil); err == nil {
		t.Error("celotělový preset bez knihovny póz prošel")
	}

	// Portrét pózu nemá a knihovnu nepotřebuje.
	head, _ := ps.Get("studio-headshot")
	if pp, err := ResolvePose(head, &recipe.Recipe{Attrs: attrs.Vector{}}, nil); err != nil || pp != nil {
		t.Errorf("portrét dostal pózu %v (err %v)", pp, err)
	}
}

func TestPoseChangesPromptAndHeadCrop(t *testing.T) {
	standing, _ := buildPreset(t, fullBodyPreset, nil)
	sitting, _ := buildPreset(t, fullBodyPreset, func(in *BuildInput) {
		in.Recipe.Attrs = attrs.Vector{"pose": "sitting"}
	})

	if !strings.Contains(positivePrompt(t, sitting), "sitting") {
		t.Errorf("popis pózy se nedostal do promptu: %q", positivePrompt(t, sitting))
	}
	// Vsedě je hlava níž — výřez se musí posunout s kostrou.
	if standing["90"].Inputs["y"] == sitting["90"].Inputs["y"] {
		t.Error("výřez hlavy se s pózou neposunul")
	}
}

// TestFullBodyWithoutSkeletonFails: bez kostry by se preset tiše
// vyrenderoval jako náhodná kompozice a průchod obličeje by mířil vedle.
func TestFullBodyWithoutSkeletonFails(t *testing.T) {
	ps, tb := fixtures(t)
	p, _ := ps.Get(fullBodyPreset)
	_, _, err := Build(BuildInput{
		Preset:       p,
		Table:        tb,
		Registry:     ps.Registry(),
		Recipe:       &recipe.Recipe{ID: "x", Seed: 1, Attrs: attrs.Vector{}},
		RefImageName: "ref.jpg",
	})
	if err == nil {
		t.Fatal("celotělový preset bez kostry se sestavil")
	}
}

func TestFullBodyWithoutFaceStillRendersBothPasses(t *testing.T) {
	g, _ := buildPreset(t, fullBodyPreset, func(in *BuildInput) {
		in.Face = nil
		in.RefImageName = ""
	})
	assertLinksValid(t, g)

	if _, _, ok := findNode(g, "IPAdapterAdvanced"); ok {
		t.Error("bez referenční fotky je v grafu IP-Adapter")
	}
	// Póza na fotce nezávisí a obličej se dorenderuje i bez identity.
	if _, ok := g["71"]; !ok {
		t.Error("bez referenční fotky vypadl ControlNet pózy")
	}
	if _, ok := g[FaceSamplerNodeID]; !ok {
		t.Error("bez referenční fotky vypadl průchod obličeje")
	}
}

func TestUserLoRAFeedsBothPasses(t *testing.T) {
	g, _ := buildPreset(t, fullBodyPreset, func(in *BuildInput) {
		in.Face.LoRAPath = "avatar/test.safetensors"
		in.Face.LoRATrigger = "ohwxabc person"
		in.Face.TrainState = face.TrainDone
	})

	id, lora, ok := findNode(g, "LoraLoader")
	if !ok || lora.Inputs["lora_name"] != "avatar/test.safetensors" {
		t.Fatalf("user LoRA v grafu chybí: %+v", lora)
	}
	for _, ipa := range []string{"42", "94"} {
		if got := linkTarget(t, g[ipa], "model"); got != id {
			t.Errorf("IP-Adapter %s nestojí na modelu s user LoRA (uzel %s, čekán %s)", ipa, got, id)
		}
	}
	for _, title := range []string{"positive", "face positive"} {
		if !strings.Contains(promptByTitle(t, g, title), "ohwxabc person") {
			t.Errorf("trigger token chybí v promptu %q", title)
		}
	}
}

func TestBooruPresetSpeaksInTags(t *testing.T) {
	g, _ := buildPreset(t, "fullbody-anime", func(in *BuildInput) {
		in.Recipe.Attrs = attrs.Vector{"gender": "woman", "age": "forties", "hair_style": "buzz", "skin_tone": 0.9}
	})
	pos := positivePrompt(t, g)

	if !strings.HasPrefix(pos, "masterpiece, best quality") {
		t.Errorf("booru prompt nezačíná quality tagy: %q", pos)
	}
	for _, want := range []string{"1girl, solo", "(mature female:1.35)", "(buzz cut:1.3)", "(dark skin:1.3)", "full body, standing"} {
		if !strings.Contains(pos, want) {
			t.Errorf("booru prompt neobsahuje %q: %q", want, pos)
		}
	}
	// Fotografické fráze ani zesílení slovem "very" tagový model nezná.
	for _, bad := range []string{"85mm", "a woman", "very dark skin"} {
		if strings.Contains(pos, bad) {
			t.Errorf("booru prompt obsahuje přirozený jazyk %q: %q", bad, pos)
		}
	}
}

// ---------------------------------------------------------------- póza × data

func TestRealPosesMatchPresetsAndAttribute(t *testing.T) {
	ps, tb := fixtures(t)
	if err := ValidatePoses(ps.List(false), tb, poseLibrary(t)); err != nil {
		t.Fatalf("presety, atribut pose a knihovna póz se rozešly: %v", err)
	}
}

func TestValidatePosesCatchesDrift(t *testing.T) {
	ps, tb := fixtures(t)
	lib := poseLibrary(t)

	// Preset s pózou, kterou knihovna nemá.
	p, _ := ps.Get(fullBodyPreset)
	bad := *p
	bad.Pose = &preset.PoseSpec{Default: "levitace", Weight: 0.8}
	if err := ValidatePoses([]*preset.Preset{&bad}, tb, lib); err == nil {
		t.Error("preset s neznámou výchozí pózou prošel")
	}

	// Póza v knihovně, kterou atribut nenabízí.
	extra := *lib
	extra.Poses = map[string]*pose.Pose{}
	for id, pp := range lib.Poses {
		extra.Poses[id] = pp
	}
	extra.Poses["levitace"] = lib.Poses["standing"]
	if err := ValidatePoses(nil, tb, &extra); err == nil {
		t.Error("póza mimo atribut pose prošla")
	}

	// Atribut nabízí pózu, kterou knihovna nemá.
	missing := *lib
	missing.Poses = map[string]*pose.Pose{"standing": lib.Poses["standing"]}
	if err := ValidatePoses(nil, tb, &missing); err == nil {
		t.Error("volba atributu pose bez kostry prošla")
	}
}

// ---------------------------------------------------------------- postup

func TestSamplerNodesFollowGraph(t *testing.T) {
	portrait, _ := buildDefault(t, nil)
	if got := portrait.SamplerNodes(); len(got) != 1 || got[0] != SamplerNodeID {
		t.Errorf("portrét má samplery %v", got)
	}
	body, _ := buildPreset(t, fullBodyPreset, nil)
	if got := body.SamplerNodes(); len(got) != 2 || got[0] != SamplerNodeID || got[1] != FaceSamplerNodeID {
		t.Errorf("celá postava má samplery %v", got)
	}
}

// TestProgressIsMonotonicAcrossTwoSamplers: po base renderu nesmí ukazatel
// skočit na 100 % a při průchodu obličeje couvnout.
func TestProgressIsMonotonicAcrossTwoSamplers(t *testing.T) {
	samplers := []string{SamplerNodeID, FaceSamplerNodeID}

	if end := mapNodeProgress(SamplerNodeID, samplers, 1.0); end > 61 {
		t.Errorf("base render skončil na %v %% — průchod obličeje nemá kam růst", end)
	}
	if end := mapNodeProgress(FaceSamplerNodeID, samplers, 1.0); end < 99.9 {
		t.Errorf("průchod obličeje skončil na %v %%", end)
	}

	var prev float64
	for _, step := range []struct {
		node string
		frac float64
	}{
		{"31", 1.0}, {SamplerNodeID, 0}, {SamplerNodeID, 0.5}, {SamplerNodeID, 1.0},
		{FaceSamplerNodeID, 0}, {FaceSamplerNodeID, 0.5}, {FaceSamplerNodeID, 1.0},
	} {
		got := mapNodeProgress(step.node, samplers, step.frac)
		if got < prev {
			t.Fatalf("postup couvl z %v %% na %v %% (uzel %s, frac %v)", prev, got, step.node, step.frac)
		}
		prev = got
	}
}

// ---------------------------------------------------------------- odpověď comfyui

// TestQueueResponseRejectsDroppedNodes: ComfyUI umí vrátit 200 a přitom
// vyřadit část grafu. Bez téhle kontroly by render "uspěl" bez průchodu
// obličeje.
func TestQueueResponseRejectsDroppedNodes(t *testing.T) {
	id, err := parseQueueResponse([]byte(`{"prompt_id":"abc","number":3,"node_errors":{}}`))
	if err != nil || id != "abc" {
		t.Fatalf("čistá odpověď: id=%q err=%v", id, err)
	}

	_, err = parseQueueResponse([]byte(`{"prompt_id":"abc","node_errors":{"95":{"errors":[{"type":"required_input_missing"}],"class_type":"KSampler"},"42":{}}}`))
	if err == nil {
		t.Fatal("odpověď s node_errors prošla")
	}
	for _, want := range []string{"42", "95", "required_input_missing"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("chyba nejmenuje %q: %v", want, err)
		}
	}

	if _, err := parseQueueResponse([]byte(`{"number":3}`)); err == nil {
		t.Error("odpověď bez prompt_id prošla")
	}
	if _, err := parseQueueResponse([]byte(`<html>502</html>`)); err == nil {
		t.Error("odpověď, která není JSON, prošla")
	}
}

// Portrét bez masky přenesl ze selfie i pozadí a bundu (GPU, 16. 12.).
// Identita se proto omezí na čtverec hlavy uprostřed nahoře.
func TestHeadshotMasksIdentityToHead(t *testing.T) {
	g, _ := buildPreset(t, "studio-headshot", nil)
	_, ipa, ok := findNode(g, "IPAdapterAdvanced")
	if !ok {
		t.Fatal("portrét nemá IP-Adapter")
	}
	box := g[linkTarget(t, ipa, "attn_mask")]
	src := g[linkTarget(t, box, "source")]
	size := src.Inputs["width"].(int)
	if size <= 0 || size >= 1024 {
		t.Errorf("maska hlavy má nesmyslnou velikost %d", size)
	}
	if x := box.Inputs["x"].(int); x != (1024-size)/2 {
		t.Errorf("maska hlavy není uprostřed: x=%d", x)
	}
}
