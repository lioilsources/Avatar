package comfy

import (
	"fmt"
	"math"
	"strings"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/face"
	"github.com/ol1n/avatar/api/internal/pose"
	"github.com/ol1n/avatar/api/internal/preset"
	"github.com/ol1n/avatar/api/internal/recipe"
)

// Node je jeden uzel ComfyUI grafu v API formátu.
type Node struct {
	ClassType string         `json:"class_type"`
	Inputs    map[string]any `json:"inputs"`
	Meta      *NodeMeta      `json:"_meta,omitempty"`
}

type NodeMeta struct {
	Title string `json:"title"`
}

// Graph je celý workflow — mapa id uzlu na uzel.
type Graph map[string]Node

// SamplerNodeID je id uzlu KSampler base renderu v grafu, který staví Build.
//
// Watch ho potřebuje, aby uměl odlišit postup samplingu (který zabere
// většinu času) od postupu pomocných uzlů. Bez toho by ukazatel průběhu
// couval — každý uzel hlásí vlastních 0–100 %.
const SamplerNodeID = "81"

// FaceSamplerNodeID je KSampler detailního průchodu obličeje. V grafu je
// jen u presetů s face_detail.
const FaceSamplerNodeID = "95"

// SamplerNodes vrátí samplery grafu v pořadí, v jakém poběží.
func (g Graph) SamplerNodes() []string {
	out := []string{SamplerNodeID}
	if _, ok := g[FaceSamplerNodeID]; ok {
		out = append(out, FaceSamplerNodeID)
	}
	return out
}

// link odkazuje na výstup jiného uzlu: [id_uzlu, index_výstupu].
func link(nodeID string, slot int) []any { return []any{nodeID, slot} }

// nsfwNegative je sdílený blok, který se dosadí za {nsfw_lock}.
// Drží se v kódu, ne v presetu, aby ho nešlo omylem oslabit editací dat.
// Od atributů postavy nese i věkový zámek: tvar těla se dá ladit, takže
// model nesmí dostat prostor sklouznout k nedospělé postavě.
const nsfwNegative = "nsfw, nude, naked, nudity, explicit, sexual, lingerie, underwear, swimsuit, bikini, bra, cleavage, bare midriff, revealing clothes, child, minor, loli, teen, teenager, underage"

// qualityFragments je společný ocásek pro {quality}, podle dialektu.
// Tagové modely fotografické fráze neznají a naopak.
var qualityFragments = map[string]string{
	"natural": "highly detailed, sharp focus, natural skin texture, 85mm lens",
	"booru":   "masterpiece, best quality, very aesthetic, absurdres",
}

// BuildInput je všechno, co builder potřebuje.
type BuildInput struct {
	Preset   *preset.Preset
	Recipe   *recipe.Recipe
	Face     *face.Face
	Table    *attrs.Table
	Registry *preset.LicenseRegistry

	// RefImageName je jméno souboru, který už byl nahraný do ComfyUI
	// přes /upload/image — ne cesta na náš disk.
	RefImageName string

	// Pose je póza vybraná pro tenhle render (viz ResolvePose).
	// U presetů bez pose je nil.
	Pose *pose.Pose

	// PoseImageName je kostra pózy nahraná do ComfyUI stejně jako
	// referenční fotka. Musí být v rozlišení presetu.
	PoseImageName string
}

// ResolvePose vybere pózu pro render: atribut `pose` z receptu, jinak
// výchozí póza presetu. U presetu bez pose vrací nil.
func ResolvePose(p *preset.Preset, r *recipe.Recipe, lib *pose.Library) (*pose.Pose, error) {
	if p.Pose == nil {
		return nil, nil
	}
	if lib == nil {
		return nil, fmt.Errorf("preset %s používá pózu, ale knihovna póz není načtená", p.ID)
	}
	id := p.Pose.Default
	if r != nil {
		if v, ok := r.Attrs["pose"].(string); ok && v != "" {
			id = v
		}
	}
	ps, ok := lib.Get(id)
	if !ok {
		return nil, fmt.Errorf("póza %q není v knihovně póz (data/poses.yaml)", id)
	}
	return ps, nil
}

// ValidatePoses zkontroluje, že presety, atribut `pose` a knihovna póz
// mluví o stejných pózách. Tři soubory, které se musí shodnout — bez
// kontroly by rozchod vyšel najevo až jako spadlý render.
func ValidatePoses(presets []*preset.Preset, t *attrs.Table, lib *pose.Library) error {
	for _, p := range presets {
		if p.Pose == nil {
			continue
		}
		if _, ok := lib.Get(p.Pose.Default); !ok {
			return fmt.Errorf("preset %s: výchozí póza %q není v knihovně póz", p.ID, p.Pose.Default)
		}
	}
	a, ok := t.Get("pose")
	if !ok {
		return nil
	}
	offered := map[string]bool{}
	for _, opt := range a.Options {
		offered[opt] = true
		if _, ok := lib.Get(opt); !ok {
			return fmt.Errorf("atribut pose nabízí %q, ale knihovna póz ji nemá", opt)
		}
	}
	for _, id := range lib.IDs() {
		if !offered[id] {
			return fmt.Errorf("póza %q je v knihovně, ale atribut pose ji nenabízí", id)
		}
	}
	return nil
}

// Build sestaví ComfyUI graf pro base render (§3 krok [4]).
//
// Portrét (preset bez pose):
//
//	checkpoint ─┬─ LoRA řetěz ─┬─ IPAdapter (identita) ─ KSampler ─ VAEDecode ─ SaveImage
//	            │              │                            │
//	            └─ CLIP ─ pozitivní/negativní prompt ────────┤
//	                                                        │
//	     ref foto ─ DepthAnythingV2 ─ ControlNet ────────────┘
//
// Celá postava (preset s pose): kompozici drží kostra z knihovny póz místo
// depth z fotky, identita se maskou omezí na hlavu a po base renderu běží
// druhý průchod nad výřezem hlavy:
//
//	kostra ─ openpose ControlNet ─┐
//	IPAdapter + maska hlavy ──────┴─ KSampler ─ VAEDecode ─┬───────────────── ImageCompositeMasked ─ SaveImage
//	                                                      │                          │
//	                     ImageCrop ─ ImageScale ─ VAEEncode ─ KSampler (obličej) ─ VAEDecode ─ ImageScale
//
// Vrací graf a mapu hashů modelů pro záznam do receptu.
func Build(in BuildInput) (Graph, map[string]string, error) {
	p := in.Preset
	g := Graph{}
	hashes := map[string]string{}

	ck, err := in.Registry.ResolveCheckpoint(p.Checkpoint)
	if err != nil {
		return nil, nil, err
	}
	hashes["checkpoint"] = ck.Key

	res := p.Res()

	if p.Pose != nil && (in.Pose == nil || in.PoseImageName == "") {
		// Bez kostry by se celotělový preset tiše vyrenderoval jako
		// náhodná kompozice a průchod obličeje by mířil vedle.
		return nil, nil, fmt.Errorf("preset %s vyžaduje pózu, ale kostra nebyla připravená", p.ID)
	}
	// Výřez hlavy plyne z kostry; bez pózy není znám.
	var faceBox *pose.Box
	if p.Pose != nil {
		b := in.Pose.FaceBox(res.Width, res.Height)
		faceBox = &b
	}

	// --- checkpoint -------------------------------------------------------
	g["1"] = Node{
		ClassType: "CheckpointLoaderSimple",
		Inputs:    map[string]any{"ckpt_name": ck.File},
		Meta:      &NodeMeta{Title: "checkpoint"},
	}
	modelOut, clipOut, vaeOut := link("1", 0), link("1", 1), link("1", 2)

	// --- LoRA řetěz -------------------------------------------------------
	// Každá LoRA přebírá model i CLIP od předchozí. Položky, které nejde
	// vyřešit a jsou optional, tiše vypadnou — to je mechanismus, díky
	// kterému appka jede na instant tracku, dokud se user LoRA nedotrénuje.
	nextID := 10
	for _, l := range p.LoRAs {
		var file string

		if l.Name == preset.UserLoRAPlaceholder {
			if in.Face == nil || in.Face.LoRAPath == "" {
				continue // ještě není natrénovaná — instant track
			}
			file = in.Face.LoRAPath
			hashes["user_lora"] = in.Face.ID
		} else {
			ref, err := in.Registry.ResolveLoRA(l.Name)
			if err != nil {
				if l.Optional {
					continue
				}
				return nil, nil, err
			}
			file = ref.File
			hashes["lora:"+ref.Key] = ref.Key
		}

		id := fmt.Sprintf("%d", nextID)
		nextID++
		g[id] = Node{
			ClassType: "LoraLoader",
			Inputs: map[string]any{
				"lora_name":      file,
				"strength_model": l.Weight,
				"strength_clip":  l.Weight,
				"model":          modelOut,
				"clip":           clipOut,
			},
			Meta: &NodeMeta{Title: "lora " + l.Name},
		}
		modelOut, clipOut = link(id, 0), link(id, 1)
	}
	// Model po LoRA, před identitou. Průchod obličeje si na něj navěsí
	// vlastní IP-Adapter s jinou vahou a bez masky.
	loraModel := modelOut

	// --- prompty ----------------------------------------------------------
	pr := renderPrompts(p, in.Recipe, in.Face, in.Table, in.Pose)

	g["20"] = Node{
		ClassType: "CLIPTextEncode",
		Inputs:    map[string]any{"text": pr.Positive, "clip": clipOut},
		Meta:      &NodeMeta{Title: "positive"},
	}
	g["21"] = Node{
		ClassType: "CLIPTextEncode",
		Inputs:    map[string]any{"text": pr.Negative, "clip": clipOut},
		Meta:      &NodeMeta{Title: "negative"},
	}
	posOut, negOut := link("20", 0), link("21", 0)

	// --- referenční fotka -------------------------------------------------
	hasRef := in.RefImageName != ""
	if hasRef {
		g["30"] = Node{
			ClassType: "LoadImage",
			Inputs:    map[string]any{"image": in.RefImageName},
			Meta:      &NodeMeta{Title: "ref foto"},
		}
	}

	// --- identita přes IP-Adapter ----------------------------------------
	// Vždy plus-face varianta z Apache repa h94/IP-Adapter. FaceID varianty
	// jsou CC-BY-NC (závisí na InsightFace) a resolver je nezná.
	useIPA := p.Identity.Method == "ipadapter" && hasRef
	if useIPA {
		ipa, err := in.Registry.ResolveIPAdapter()
		if err != nil {
			return nil, nil, err
		}
		cv, err := in.Registry.ResolveCLIPVision()
		if err != nil {
			return nil, nil, err
		}
		hashes["ipadapter"] = ipa.Key

		g["40"] = Node{
			ClassType: "IPAdapterModelLoader",
			Inputs:    map[string]any{"ipadapter_file": ipa.File},
		}
		g["41"] = Node{
			ClassType: "CLIPVisionLoader",
			Inputs:    map[string]any{"clip_name": cv.File},
		}
		node := ipAdapterNode(loraModel, scaleWeight(p.Identity.Weight, pr.IdentityScale), p.Identity.Start, p.Identity.End)
		node.Meta = &NodeMeta{Title: "identita"}

		// U celé postavy se identita omezí na oblast hlavy. Bez masky
		// táhne plus-face celý obrázek k detailu obličeje a pere se
		// s promptem o postavu a oblečení.
		maskBox := faceBox
		if maskBox == nil && p.Identity.HeadMask > 0 {
			maskBox = headMaskBox(res, p.Identity.HeadMask)
		}
		if maskBox != nil {
			g["43"] = Node{
				ClassType: "SolidMask",
				Inputs:    map[string]any{"value": 0.0, "width": res.Width, "height": res.Height},
			}
			g["44"] = Node{
				ClassType: "SolidMask",
				Inputs:    map[string]any{"value": 1.0, "width": maskBox.Size, "height": maskBox.Size},
			}
			g["45"] = Node{
				ClassType: "MaskComposite",
				Inputs: map[string]any{
					"destination": link("43", 0),
					"source":      link("44", 0),
					"x":           maskBox.X,
					"y":           maskBox.Y,
					"operation":   "add",
				},
				Meta: &NodeMeta{Title: "maska hlavy"},
			}
			node.Inputs["attn_mask"] = link("45", 0)
		}
		g["42"] = node
		modelOut = link("42", 0)
	}

	// --- ControlNet z referenční fotky ------------------------------------
	// Depth drží pozici a proporce hlavy. Preprocesor běží na referenční
	// fotce; ve Fázi 2 sem místo ní půjde warpnutá varianta (§3 krok [3]).
	cnID := 50
	for _, cn := range p.ControlNet {
		if !hasRef {
			break
		}
		ref, err := in.Registry.ResolveControlNet(cn.Type)
		if err != nil {
			return nil, nil, err
		}
		hashes["controlnet:"+cn.Type] = ref.Key

		hintID := fmt.Sprintf("%d", cnID)
		applyID := fmt.Sprintf("%d", cnID+1)
		loaderID := fmt.Sprintf("%d", cnID+2)
		cnID += 3

		hint, err := preprocessorNode(cn.Type, link("30", 0), res)
		if err != nil {
			return nil, nil, err
		}
		g[hintID] = hint

		g[loaderID] = Node{
			ClassType: "ControlNetLoader",
			Inputs:    map[string]any{"control_net_name": ref.File},
		}
		g[applyID] = Node{
			ClassType: "ControlNetApplyAdvanced",
			Inputs: map[string]any{
				"positive":      posOut,
				"negative":      negOut,
				"control_net":   link(loaderID, 0),
				"image":         link(hintID, 0),
				"strength":      cn.Weight,
				"start_percent": cn.Start,
				"end_percent":   clampEnd(cn.End),
				"vae":           vaeOut,
			},
			Meta: &NodeMeta{Title: "controlnet " + cn.Type},
		}
		posOut, negOut = link(applyID, 0), link(applyID, 1)
	}

	// --- póza z knihovny --------------------------------------------------
	// Kostra je už nakreslená (pose.Render) a nahraná — žádný preprocesor.
	// Nezávisí na referenční fotce, takže běží i bez identity.
	if p.Pose != nil {
		ref, err := in.Registry.ResolveControlNet("openpose")
		if err != nil {
			return nil, nil, err
		}
		hashes["controlnet:pose"] = ref.Key

		g["31"] = Node{
			ClassType: "LoadImage",
			Inputs:    map[string]any{"image": in.PoseImageName},
			Meta:      &NodeMeta{Title: "kostra " + in.Pose.ID},
		}
		g["70"] = Node{
			ClassType: "ControlNetLoader",
			Inputs:    map[string]any{"control_net_name": ref.File},
		}
		g["71"] = Node{
			ClassType: "ControlNetApplyAdvanced",
			Inputs: map[string]any{
				"positive":      posOut,
				"negative":      negOut,
				"control_net":   link("70", 0),
				"image":         link("31", 0),
				"strength":      p.Pose.Weight,
				"start_percent": p.Pose.Start,
				"end_percent":   clampEnd(p.Pose.End),
				"vae":           vaeOut,
			},
			Meta: &NodeMeta{Title: "controlnet pose"},
		}
		posOut, negOut = link("71", 0), link("71", 1)
	}

	// --- latent + sampler -------------------------------------------------
	g["80"] = Node{
		ClassType: "EmptyLatentImage",
		Inputs:    map[string]any{"width": res.Width, "height": res.Height, "batch_size": 1},
	}
	g[SamplerNodeID] = Node{
		ClassType: "KSampler",
		Inputs: map[string]any{
			"model":        modelOut,
			"positive":     posOut,
			"negative":     negOut,
			"latent_image": link("80", 0),
			"seed":         in.Recipe.Seed,
			"steps":        p.Sampler.Steps,
			"cfg":          p.Sampler.CFG,
			"sampler_name": p.Sampler.Name,
			"scheduler":    p.Sampler.Scheduler,
			"denoise":      1.0,
		},
		Meta: &NodeMeta{Title: "sampler"},
	}
	g["82"] = Node{
		ClassType: "VAEDecode",
		Inputs:    map[string]any{"samples": link(SamplerNodeID, 0), "vae": vaeOut},
	}
	imageOut := link("82", 0)

	// --- detailní průchod obličeje ---------------------------------------
	if p.FaceDetail != nil && faceBox != nil {
		fd := p.FaceDetail
		size := fd.DetailSize()

		// ImageCrop je v novějším ComfyUI označený jako deprecated (nahrazuje
		// ho ImageCropV2 s bounding boxem), ale pořád je registrovaný a má
		// stejné vstupy i ve starších verzích. Až zmizí, přejít na V2.
		g["90"] = Node{
			ClassType: "ImageCrop",
			Inputs: map[string]any{
				"image": imageOut, "width": faceBox.Size, "height": faceBox.Size,
				"x": faceBox.X, "y": faceBox.Y,
			},
			Meta: &NodeMeta{Title: "výřez hlavy"},
		}
		g["91"] = Node{
			ClassType: "ImageScale",
			Inputs: map[string]any{
				"image": link("90", 0), "upscale_method": "lanczos",
				"width": size, "height": size, "crop": "disabled",
			},
		}
		g["92"] = Node{
			ClassType: "VAEEncode",
			Inputs:    map[string]any{"pixels": link("91", 0), "vae": vaeOut},
		}
		g["93"] = Node{
			ClassType: "CLIPTextEncode",
			Inputs:    map[string]any{"text": pr.FacePositive, "clip": clipOut},
			Meta:      &NodeMeta{Title: "face positive"},
		}

		faceModel := loraModel
		if useIPA {
			w := fd.IdentityWeight
			if w == 0 {
				w = p.Identity.Weight
			}
			// Ve výřezu je obličej přes celý obraz, takže identita smí
			// jet naplno a bez masky — kompozici už nerozbije.
			node := ipAdapterNode(loraModel, scaleWeight(w, pr.IdentityScale), 0.0, 1.0)
			node.Meta = &NodeMeta{Title: "identita obličej"}
			g["94"] = node
			faceModel = link("94", 0)
		}

		steps := fd.Steps
		if steps == 0 {
			steps = p.Sampler.Steps
		}
		g[FaceSamplerNodeID] = Node{
			ClassType: "KSampler",
			Inputs: map[string]any{
				"model":    faceModel,
				"positive": link("93", 0),
				// Negativ bez ControlNetu: kostra celé postavy do výřezu
				// hlavy nepatří.
				"negative":     link("21", 0),
				"latent_image": link("92", 0),
				"seed":         in.Recipe.Seed,
				"steps":        steps,
				"cfg":          p.Sampler.CFG,
				"sampler_name": p.Sampler.Name,
				"scheduler":    p.Sampler.Scheduler,
				"denoise":      fd.Denoise,
			},
			Meta: &NodeMeta{Title: "sampler obličej"},
		}
		g["96"] = Node{
			ClassType: "VAEDecode",
			Inputs:    map[string]any{"samples": link(FaceSamplerNodeID, 0), "vae": vaeOut},
		}
		g["97"] = Node{
			ClassType: "ImageScale",
			Inputs: map[string]any{
				"image": link("96", 0), "upscale_method": "lanczos",
				"width": faceBox.Size, "height": faceBox.Size, "crop": "disabled",
			},
		}
		// Prolnutí do ztracena: okraj výřezu zůstane z base renderu,
		// jinak by kolem hlavy byl vidět čtverec.
		// Široké prolnutí: průchod obličeje přegeneruje i kus pozadí kolem
		// hlavy a při úzkém přechodu (1/8) byl na GPU vidět světlejší čtverec.
		// Střed výřezu (polovina strany) zůstává plně z průchodu obličeje.
		feather := max(faceBox.Size/4, 16)
		g["98"] = Node{
			ClassType: "SolidMask",
			Inputs:    map[string]any{"value": 1.0, "width": faceBox.Size, "height": faceBox.Size},
		}
		g["99"] = Node{
			ClassType: "FeatherMask",
			Inputs: map[string]any{
				"mask": link("98", 0),
				"left": feather, "top": feather, "right": feather, "bottom": feather,
			},
		}
		g["100"] = Node{
			ClassType: "ImageCompositeMasked",
			Inputs: map[string]any{
				"destination":   imageOut,
				"source":        link("97", 0),
				"x":             faceBox.X,
				"y":             faceBox.Y,
				"resize_source": false,
				"mask":          link("99", 0),
			},
			Meta: &NodeMeta{Title: "vlepení obličeje"},
		}
		imageOut = link("100", 0)
	}

	// --- výstup -----------------------------------------------------------
	g["83"] = Node{
		ClassType: "SaveImage",
		Inputs:    map[string]any{"images": imageOut, "filename_prefix": "avatar/" + in.Recipe.ID},
		Meta:      &NodeMeta{Title: "výstup"},
	}

	return g, hashes, nil
}

// ipAdapterNode vrátí uzel IP-Adapteru nad referenční fotkou (uzel 30)
// a sdílenými loadery (40, 41).
func ipAdapterNode(model []any, weight, start, end float64) Node {
	return Node{
		ClassType: "IPAdapterAdvanced",
		Inputs: map[string]any{
			"model":          model,
			"ipadapter":      link("40", 0),
			"image":          link("30", 0),
			"clip_vision":    link("41", 0),
			"weight":         weight,
			"weight_type":    "linear",
			"combine_embeds": "concat",
			"start_at":       start,
			"end_at":         clampEnd(end),
			"embeds_scaling": "V only",
		},
	}
}

// scaleWeight vynásobí váhu identity a zaokrouhlí ji, aby v grafu
// (a tím v referenčních workflow) nebyly desetinné ocásky.
func scaleWeight(weight, scale float64) float64 {
	return math.Round(weight*scale*1000) / 1000
}

// preprocessorNode vrátí uzel, který z fotky spočítá hint pro ControlNet.
func preprocessorNode(kind string, image []any, res preset.Resolution) (Node, error) {
	// Preprocesor jede na kratší straně výstupu — vyšší rozlišení hintu
	// nic nepřidá a jen zdržuje.
	side := res.Width
	if res.Height < side {
		side = res.Height
	}

	switch kind {
	case "depth":
		return Node{
			ClassType: "DepthAnythingV2Preprocessor",
			Inputs: map[string]any{
				"image": image,
				// JEDINÁ licenčně čistá varianta — Base/Large/Giant jsou
				// CC-BY-NC-4.0, jen Small je Apache 2.0.
				"ckpt_name":  "depth_anything_v2_vits.pth",
				"resolution": side,
			},
			Meta: &NodeMeta{Title: "depth hint"},
		}, nil
	case "softedge":
		return Node{
			ClassType: "PiDiNetPreprocessor",
			Inputs:    map[string]any{"image": image, "safe": "enable", "resolution": side},
			Meta:      &NodeMeta{Title: "softedge hint"},
		}, nil
	case "openpose":
		return Node{
			ClassType: "OpenposePreprocessor",
			Inputs: map[string]any{
				"image": image, "detect_hand": "disable",
				"detect_body": "enable", "detect_face": "enable", "resolution": side,
			},
			Meta: &NodeMeta{Title: "pose hint"},
		}, nil
	default:
		return Node{}, fmt.Errorf("pro typ controlnetu %q není preprocesor", kind)
	}
}

// clampEnd hlídá, že end nikdy nespadne na 0 — to by celý vliv vypnulo
// a chybu by nikdo nenašel, protože render proběhne "úspěšně".
func clampEnd(v float64) float64 {
	if v <= 0 {
		return 1.0
	}
	return v
}

// prompts jsou hotové texty pro graf.
type prompts struct {
	Positive     string
	Negative     string
	FacePositive string // jen u presetů s face_detail

	// IdentityScale násobí váhu identity (1 = beze změny).
	IdentityScale float64
}

// renderPrompts dosadí do šablon presetu subjekt, atributy, pózu, trigger
// token a NSFW zámek.
func renderPrompts(p *preset.Preset, r *recipe.Recipe, f *face.Face, t *attrs.Table, ps *pose.Pose) prompts {
	rendered := attrs.Rendered{Subject: "a person", IdentityScale: 1}
	if t != nil {
		rendered = t.Render(r.Attrs, p.PromptDialect)
	}

	// Trigger token user LoRA. Bez natrénované LoRA je prázdný —
	// šablona s ním počítá a zbylé mezery se stáhnou níž.
	var trigger string
	if f != nil && f.LoRATrigger != "" && f.LoRAPath != "" {
		trigger = f.LoRATrigger
	}

	var poseText string
	if ps != nil {
		poseText = ps.Prompt[p.PromptDialect]
	}

	fill := func(tpl, attrText, poseText string) string {
		out := tpl
		out = strings.ReplaceAll(out, "{subject}", rendered.Subject)
		out = strings.ReplaceAll(out, "{attrs}", attrText)
		out = strings.ReplaceAll(out, "{pose}", poseText)
		out = strings.ReplaceAll(out, "{quality}", qualityFragments[p.PromptDialect])
		out = strings.ReplaceAll(out, "{trigger}", trigger)
		return tidy(out)
	}

	out := prompts{
		Positive:      fill(p.PromptTemplate, attrs.Join(rendered.Positive), poseText),
		IdentityScale: rendered.IdentityScale,
	}
	if p.FaceDetail != nil {
		// Ve výřezu hlavy póza celé postavy nedává smysl.
		out.FacePositive = fill(p.FaceDetail.PromptTemplate, attrs.Join(rendered.FacePositive), "")
	}

	lock := ""
	if p.NSFWNegativeLock {
		lock = nsfwNegative
	}
	attrNeg := attrs.Join(rendered.Negative)

	neg := strings.ReplaceAll(p.NegativeTemplate, "{nsfw_lock}", lock)
	if strings.Contains(neg, "{attrs_neg}") {
		neg = strings.ReplaceAll(neg, "{attrs_neg}", attrNeg)
	} else if attrNeg != "" {
		// Starší šablona zástupku nemá. Negativy atributů i tak platit
		// musí — bez nich se silná změna (ježek, blond) neprosadí.
		neg += ", " + attrNeg
	}
	out.Negative = tidy(neg)

	return out
}

// tidy odstraní prázdné položky a zdvojené mezery, které vzniknou, když se
// placeholder rozvine na prázdný řetězec.
func tidy(s string) string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.Join(strings.Fields(p), " ")
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ", ")
}

// headMaskBox je čtverec hlavy u portrétu: vodorovně uprostřed, horní
// okraj v osmině výšky (headshot má nad hlavou jen kousek místa).
func headMaskBox(res preset.Resolution, frac float64) *pose.Box {
	size := int(float64(res.Width) * frac)
	return &pose.Box{X: (res.Width - size) / 2, Y: res.Height / 8, Size: size}
}
