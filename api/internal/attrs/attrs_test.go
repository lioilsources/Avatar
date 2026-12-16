package attrs

import (
	"path/filepath"
	"strings"
	"testing"
)

func table(t *testing.T) *Table {
	t.Helper()
	// Skutečný datový soubor, ne fixtura — testy tím hlídají i data.
	tb, err := Load(filepath.Join("..", "..", "..", "data", "attributes.yaml"))
	if err != nil {
		t.Fatalf("attributes.yaml se nenačetl: %v", err)
	}
	return tb
}

func TestRealTableLoadsAndValidates(t *testing.T) {
	tb := table(t)
	if len(tb.Attributes) == 0 {
		t.Fatal("prázdná tabulka atributů")
	}
	// Každý atribut musí mít vrstvu, která má i vykonavatele nebo aspoň
	// prompt fallback — jinak by slider nic nedělal.
	for name, a := range tb.Attributes {
		if a.Layer == LayerPrompt && a.Prompt == nil {
			t.Errorf("atribut %q je vrstvy prompt, ale nemá prompt fragmenty", name)
		}
		if a.Group == "" {
			t.Errorf("atribut %q nemá group — nezobrazí se v žádném tabu UI", name)
		}
	}
}

func TestValidateRejectsOutOfRange(t *testing.T) {
	tb := table(t)
	err := tb.Validate(Vector{"lips_fullness": 2.5}, nil)
	if err == nil || !strings.Contains(err.Error(), "mimo rozsah") {
		t.Fatalf("hodnota mimo rozsah prošla, err = %v", err)
	}
}

func TestValidateRejectsUnknownAttr(t *testing.T) {
	tb := table(t)
	if err := tb.Validate(Vector{"neexistuje": 0.5}, nil); err == nil {
		t.Fatal("neznámý atribut prošel validací")
	}
}

func TestValidateRejectsUnsupportedByPreset(t *testing.T) {
	tb := table(t)
	supported := map[string]bool{"eye_color": true}
	err := tb.Validate(Vector{"lips_fullness": 0.5}, supported)
	if err == nil || !strings.Contains(err.Error(), "nepodporuje") {
		t.Fatalf("atribut mimo supports_attrs prošel, err = %v", err)
	}
}

func TestValidateRejectsBadDiscreteOption(t *testing.T) {
	tb := table(t)
	if err := tb.Validate(Vector{"eye_color": "duhova"}, nil); err == nil {
		t.Fatal("neplatná volba diskrétního atributu prošla")
	}
	// A správná projít musí.
	if err := tb.Validate(Vector{"eye_color": "blue"}, nil); err != nil {
		t.Fatalf("platná volba neprošla: %v", err)
	}
}

func TestValidateRejectsWrongType(t *testing.T) {
	tb := table(t)
	if err := tb.Validate(Vector{"eye_color": 0.5}, nil); err == nil {
		t.Fatal("číslo místo řetězce u diskrétního atributu prošlo")
	}
	if err := tb.Validate(Vector{"lips_fullness": "hodne"}, nil); err == nil {
		t.Fatal("nečíselný řetězec u spojitého atributu prošel")
	}
}

// TestDefaultValuesProduceNoPromptNoise je jádro toho, proč se fragmenty
// filtrují: obrázek, kde uživatel nic nezměnil, nesmí mít prompt zaplevelený
// frázemi typu "neutral expression, brown eyes".
func TestDefaultValuesProduceNoPromptNoise(t *testing.T) {
	tb := table(t)
	v := Vector{"eye_color": "original", "mood": "neutral", "lips_fullness": 0.0, "outfit": "any"}
	frags := tb.PromptFragments(v, "natural")
	if len(frags) != 0 {
		t.Fatalf("výchozí hodnoty vyprodukovaly fragmenty %v, čekáno žádné", frags)
	}
}

func TestChangedDiscreteProducesFragment(t *testing.T) {
	tb := table(t)
	frags := tb.PromptFragments(Vector{"eye_color": "blue"}, "natural")
	if len(frags) != 1 || !strings.Contains(frags[0], "blue") {
		t.Fatalf("fragmenty = %v, čekán jeden o modrých očích", frags)
	}
}

func TestSmallContinuousDeltaIsIgnored(t *testing.T) {
	tb := table(t)
	// Malá odchylka se nemá verbalizovat — prompt je hrubý nástroj,
	// jemné doladění patří geometry vrstvě.
	if frags := tb.PromptFragments(Vector{"lips_fullness": 0.1}, "natural"); len(frags) != 0 {
		t.Fatalf("malá odchylka dala fragmenty %v", frags)
	}
	if frags := tb.PromptFragments(Vector{"lips_fullness": 0.5}, "natural"); len(frags) != 1 {
		t.Fatalf("střední odchylka dala %v, čekán jeden fragment", frags)
	}
}

func TestStrongContinuousDeltaGetsIntensifier(t *testing.T) {
	tb := table(t)
	frags := tb.PromptFragments(Vector{"lips_fullness": 0.9}, "natural")
	if len(frags) != 1 || !strings.HasPrefix(frags[0], "very ") {
		t.Fatalf("silná odchylka dala %v, čekáno zesílení předponou 'very'", frags)
	}
}

func TestNegativeDeltaPicksNegativeFragment(t *testing.T) {
	tb := table(t)
	frags := tb.PromptFragments(Vector{"lips_fullness": -0.8}, "natural")
	if len(frags) != 1 || !strings.Contains(frags[0], "thin") {
		t.Fatalf("záporná odchylka dala %v, čekán fragment o tenkých rtech", frags)
	}
}

// TestFragmentOrderIsStable je podmínka reprodukovatelnosti: stejný recept
// musí dát stejný prompt, jinak stejný seed nedá stejný obrázek.
func TestFragmentOrderIsStable(t *testing.T) {
	tb := table(t)
	v := Vector{"eye_color": "blue", "hair_style": "dreadlocks", "mood": "smiling", "lips_fullness": 0.8}

	first := Join(tb.PromptFragments(v, "natural"))
	for i := 0; i < 50; i++ {
		if got := Join(tb.PromptFragments(v, "natural")); got != first {
			t.Fatalf("pořadí fragmentů není stabilní:\n  %q\n  %q", first, got)
		}
	}
}

func TestUnknownDialectYieldsNoFragments(t *testing.T) {
	tb := table(t)
	if frags := tb.PromptFragments(Vector{"eye_color": "blue"}, "klingon"); len(frags) != 0 {
		t.Fatalf("neznámý dialekt dal fragmenty %v", frags)
	}
}

func TestBooruDialectDiffersFromNatural(t *testing.T) {
	tb := table(t)
	v := Vector{"mood": "smiling"}
	nat := Join(tb.PromptFragments(v, "natural"))
	boo := Join(tb.PromptFragments(v, "booru"))
	if nat == "" || boo == "" {
		t.Fatalf("chybí fragment: natural=%q booru=%q", nat, boo)
	}
	if nat == boo {
		t.Errorf("dialekty daly stejný text %q — pak nemá smysl je rozlišovat", nat)
	}
}

func TestGuardScoreCountsDeviations(t *testing.T) {
	tb := table(t)

	if s := tb.GuardScore(Vector{"eye_color": "original", "lips_fullness": 0.0}); s != 0 {
		t.Fatalf("výchozí hodnoty daly skóre %v, čekáno 0", s)
	}

	// 1.0 za změněnou diskrétní + 0.8 za spojitou odchylku.
	s := tb.GuardScore(Vector{"eye_color": "blue", "lips_fullness": 0.8})
	if s < 1.7 || s > 1.9 {
		t.Fatalf("skóre = %v, čekáno kolem 1.8", s)
	}
}

func TestGuardThresholdsAreOrdered(t *testing.T) {
	tb := table(t)
	g := tb.IdentityGuard
	if g.WarnThreshold <= 0 || g.MaxThreshold <= g.WarnThreshold {
		t.Fatalf("prahy nedávají smysl: warn=%v max=%v", g.WarnThreshold, g.MaxThreshold)
	}
}

func TestLayersAreAssignedAsPlanned(t *testing.T) {
	tb := table(t)
	// Kontrola klíčového rozhodnutí z §2: barva očí NESMÍ být prompt vrstva,
	// protože silná identita ji promptem vrátí zpátky. A tvar rtů musí být
	// geometrie, ne prompt.
	if a, ok := tb.Get("eye_color"); !ok || a.Layer != LayerMask {
		t.Errorf("eye_color musí být vrstvy mask, je %q", a.Layer)
	}
	if a, ok := tb.Get("lips_fullness"); !ok || a.Layer != LayerGeometry {
		t.Errorf("lips_fullness musí být vrstvy geometry, je %q", a.Layer)
	}
	if a, ok := tb.Get("hair_style"); !ok || a.Layer != LayerMask {
		t.Errorf("hair_style musí být vrstvy mask, je %q", a.Layer)
	}
}

func TestMaskAttributesHaveInpaintParams(t *testing.T) {
	tb := table(t)
	for name, a := range tb.Attributes {
		if a.Layer != LayerMask {
			continue
		}
		if a.Inpaint == nil {
			t.Errorf("atribut %q je vrstvy mask, ale nemá inpaint parametry", name)
			continue
		}
		if a.Inpaint.Denoise <= 0 || a.Inpaint.Denoise > 1 {
			t.Errorf("atribut %q má denoise %v mimo (0,1]", name, a.Inpaint.Denoise)
		}
		// Snížená váha identity v masce je celý mechanismus, kterým se
		// atribut prosadí proti identitě (§2).
		if a.Inpaint.IdentityWeightOverride <= 0 || a.Inpaint.IdentityWeightOverride > 0.5 {
			t.Errorf("atribut %q má identity_weight_override %v — čekáno nízké kladné číslo",
				name, a.Inpaint.IdentityWeightOverride)
		}
	}
}

func TestVolumetricHairStylesGetMaskExpand(t *testing.T) {
	tb := table(t)
	// Dready a afro jsou objemnější než původní účes. Bez expandu masky
	// se ořežou na siluetu toho starého.
	a, ok := tb.Get("hair_style")
	if !ok {
		t.Fatal("hair_style chybí")
	}
	if a.Inpaint.Expand < 16 {
		t.Fatalf("hair_style má expand %d — pro dready/afro je to málo", a.Inpaint.Expand)
	}
}

// ---------------------------------------------------------------- postava

func TestSubjectNaturalComposesAgeEthnicityGender(t *testing.T) {
	tb := table(t)

	cases := []struct {
		v    Vector
		want string
	}{
		{Vector{}, "a person"},
		{Vector{"gender": "woman"}, "a woman"},
		{Vector{"gender": "woman", "age": "thirties"}, "a 35 year old woman"},
		// Člen se řídí prvním slovem fráze, ne podstatným jménem.
		{Vector{"gender": "woman", "ethnicity": "african"}, "an African woman"},
		{Vector{"gender": "man", "age": "forties", "ethnicity": "nordic"}, "a 45 year old Scandinavian man"},
		// Bez pohlaví zůstává obecné "person".
		{Vector{"age": "fifties"}, "a 55 year old person"},
	}
	for _, c := range cases {
		if got := tb.Render(c.v, "natural").Subject; got != c.want {
			t.Errorf("subject pro %v = %q, čekáno %q", c.v, got, c.want)
		}
	}
}

func TestSubjectBooruPutsCountTagsFirst(t *testing.T) {
	tb := table(t)
	got := tb.Render(Vector{"gender": "woman", "age": "thirties", "ethnicity": "african"}, "booru").Subject

	if !strings.HasPrefix(got, "1girl, solo") {
		t.Errorf("booru subjekt nezačíná počtem a pohlavím: %q", got)
	}
	// Zástupka {sex} se musí rozvinout podle pohlaví.
	for _, want := range []string{"dark-skinned female", "(mature female:1.2)", "(dark skin:1.25)"} {
		if !strings.Contains(got, want) {
			t.Errorf("booru subjekt neobsahuje %q: %q", want, got)
		}
	}
	if strings.Contains(got, "{") {
		t.Errorf("v subjektu zůstala nerozvinutá zástupka: %q", got)
	}
}

// TestTagWithUnresolvedTermIsDropped: "mature {sex}" bez pohlaví nesmí
// skončit jako "mature " ani jako doslovná zástupka.
func TestTagWithUnresolvedTermIsDropped(t *testing.T) {
	tb := table(t)
	got := tb.Render(Vector{"age": "thirties"}, "booru").Subject

	if strings.Contains(got, "mature") || strings.Contains(got, "{") {
		t.Errorf("tag se zástupkou bez hodnoty nevypadl: %q", got)
	}
	if !strings.Contains(got, "35 years old") {
		t.Errorf("zbytek fragmentu se ztratil: %q", got)
	}
}

func TestNegativeFragmentsFollowSelection(t *testing.T) {
	tb := table(t)

	if neg := tb.Render(Vector{}, "booru").Negative; len(neg) != 0 {
		t.Fatalf("prázdný vektor dal negativ %v", neg)
	}

	neg := Join(tb.Render(Vector{"hair_style": "buzz", "ethnicity": "african"}, "booru").Negative)
	for _, want := range []string{"long hair", "pale skin"} {
		if !strings.Contains(neg, want) {
			t.Errorf("negativ neobsahuje %q: %q", want, neg)
		}
	}
	// Společné (any) negativy platí i pro přirozený jazyk.
	if nat := Join(tb.Render(Vector{"hair_style": "buzz"}, "natural").Negative); !strings.Contains(nat, "long hair") {
		t.Errorf("negativ v dialektu natural chybí: %q", nat)
	}
}

func TestNegativeTagsAreDeduplicated(t *testing.T) {
	tb := table(t)
	// Blond i ježek zakazují tmavé resp. dlouhé vlasy, malé poprsí i štíhlá
	// postava mají vlastní negativy — nic z toho se nesmí zdvojit.
	neg := tb.Render(Vector{"hair_color": "blonde", "hair_style": "buzz", "bust": "small", "build": "slim"}, "natural").Negative

	seen := map[string]bool{}
	for _, tag := range neg {
		if seen[tag] {
			t.Errorf("tag %q je v negativu dvakrát: %v", tag, neg)
		}
		seen[tag] = true
	}
}

func TestMultiValidation(t *testing.T) {
	tb := table(t)

	if err := tb.Validate(Vector{"piercings": []any{"nose", "lip"}}, nil); err != nil {
		t.Fatalf("platný výběr neprošel: %v", err)
	}
	if err := tb.Validate(Vector{"piercings": []any{}}, nil); err != nil {
		t.Fatalf("prázdný výběr neprošel: %v", err)
	}
	for name, bad := range map[string]any{
		"neznámá volba": []any{"nose", "pupik"},
		"duplicita":     []any{"nose", "nose"},
		"přes strop":    []any{"nose", "septum", "lip", "eyebrow"},
		"řetězec":       "nose",
		"čísla":         []any{1, 2},
	} {
		if err := tb.Validate(Vector{"piercings": bad}, nil); err == nil {
			t.Errorf("%s: %v prošlo validací", name, bad)
		}
	}
}

func TestMultiComposesItems(t *testing.T) {
	tb := table(t)

	nat := Join(tb.PromptFragments(Vector{"hair_accent": []any{"purple", "pink"}}, "natural"))
	// Pořadí podle options, ne podle klienta — jinak by stejná sada voleb
	// dala jiný prompt.
	if nat != "multicolored hair with pink and purple strands" {
		t.Errorf("natural = %q", nat)
	}

	boo := Join(tb.PromptFragments(Vector{"hair_accent": []string{"pink", "blue"}}, "booru"))
	if boo != "(pink hair:1.15), (blue hair:1.15), multicolored hair" {
		t.Errorf("booru = %q", boo)
	}

	if frags := tb.PromptFragments(Vector{"hair_accent": []any{}}, "natural"); len(frags) != 0 {
		t.Errorf("prázdný výběr dal fragmenty %v", frags)
	}
}

func TestStrongContinuousDeltaUsesWeightInBooru(t *testing.T) {
	tb := table(t)
	frags := tb.PromptFragments(Vector{"skin_tone": 0.9}, "booru")
	if len(frags) != 1 || frags[0] != "(dark skin:1.3)" {
		t.Fatalf("silná odchylka v booru dala %v, čekána váha v závorce", frags)
	}
	// Negativ se nezesiluje.
	neg := tb.Render(Vector{"skin_tone": 0.9}, "booru").Negative
	if Join(neg) != "pale skin, light skin" {
		t.Errorf("negativ = %v", neg)
	}
}

// TestPromptOrderPutsBodyBeforeDetails: co je v promptu dřív, má větší
// váhu, takže postava jde před šperky bez ohledu na abecedu.
func TestPromptOrderPutsBodyBeforeDetails(t *testing.T) {
	tb := table(t)
	got := Join(tb.PromptFragments(Vector{
		"earrings": "hoops", "build": "curvy", "hair_style": "bob", "outfit": "leather",
	}, "natural"))

	order := []string{"curvy", "bob", "leather jacket", "hoop earrings"}
	last := -1
	for _, part := range order {
		i := strings.Index(got, part)
		if i < 0 {
			t.Fatalf("%q v promptu chybí: %q", part, got)
		}
		if i < last {
			t.Fatalf("%q je v promptu dřív, než má být: %q", part, got)
		}
		last = i
	}
}

func TestFacePassExcludesBodyAndOutfit(t *testing.T) {
	tb := table(t)
	r := tb.Render(Vector{
		"build": "curvy", "outfit": "evening_gown", "footwear": "heels", "nails": "red",
		"eye_color": "blue", "earrings": "hoops", "glasses": "round", "headwear": "beret",
		"necklace": "pearls",
	}, "natural")

	face := Join(r.FacePositive)
	for _, want := range []string{"blue eyes", "hoop earrings", "round glasses", "beret"} {
		if !strings.Contains(face, want) {
			t.Errorf("průchod obličeje neobsahuje %q: %q", want, face)
		}
	}
	// Ve výřezu hlavy by si model šaty a boty domýšlel.
	for _, bad := range []string{"curvy", "gown", "heels", "nail", "pearl"} {
		if strings.Contains(face, bad) {
			t.Errorf("průchod obličeje obsahuje %q: %q", bad, face)
		}
	}
	// A všechno, co je v průchodu obličeje, je i v hlavním promptu.
	all := Join(r.Positive)
	for _, f := range r.FacePositive {
		if !strings.Contains(all, f) {
			t.Errorf("fragment %q je jen v průchodu obličeje", f)
		}
	}
}

func TestGuardIgnoresOutfitAndJewelry(t *testing.T) {
	tb := table(t)
	s := tb.GuardScore(Vector{
		"outfit": "punk", "footwear": "boots", "earrings": "hoops", "necklace": "choker",
		"build": "athletic", "pose": "walking", "piercings": []any{"nose", "lip"},
	})
	if s != 0 {
		t.Fatalf("oblečení, šperky a postava daly skóre %v — tvář nemění, čekáno 0", s)
	}
	// Původ tvář mění nejvíc ze všeho, ten se počítat musí.
	if s := tb.GuardScore(Vector{"ethnicity": "african"}); s < 1 {
		t.Fatalf("změna původu dala skóre %v, čekáno aspoň 1", s)
	}
	// Pohlaví většinou jen potvrzuje fotku.
	if s := tb.GuardScore(Vector{"gender": "woman"}); s != 0 {
		t.Fatalf("zvolené pohlaví dalo skóre %v, čekáno 0", s)
	}
}

func TestIdentityScaleDropsWithEthnicityAndHasFloor(t *testing.T) {
	tb := table(t)

	if s := tb.Render(Vector{"outfit": "punk"}, "natural").IdentityScale; s != 1 {
		t.Fatalf("oblečení změnilo váhu identity na %v", s)
	}
	if s := tb.Render(Vector{"ethnicity": "unspecified"}, "natural").IdentityScale; s != 1 {
		t.Fatalf("výchozí původ změnil váhu identity na %v", s)
	}
	s := tb.Render(Vector{"ethnicity": "african"}, "natural").IdentityScale
	if s >= 1 || s < tb.MinIdentityScale {
		t.Fatalf("změna původu dala váhu identity %v, čekáno mezi %v a 1", s, tb.MinIdentityScale)
	}
}

// TestEveryOptionHasFragmentsInBothDialects hlídá díry ve slovníku: volba,
// která v jednom dialektu nic nedělá, vypadá v appce jako rozbitá.
func TestEveryOptionHasFragmentsInBothDialects(t *testing.T) {
	tb := table(t)
	for name, a := range tb.Attributes {
		if a.Layer == LayerControl {
			continue // póza bere text z knihovny póz
		}
		var keys []string
		switch a.Type {
		case KindContinuous:
			keys = []string{"-1", "1"}
		case KindDiscrete:
			for _, o := range a.Options {
				if d, _ := a.Default.(string); o != d {
					keys = append(keys, o)
				}
			}
		case KindMulti:
			keys = a.Options
		}
		for _, dialect := range []string{"natural", "booru"} {
			pos, neg := byDialect(a.Prompt, dialect), byDialect(a.Negative, dialect)
			for _, k := range keys {
				if pos[k] == "" && neg[k] == "" {
					t.Errorf("atribut %q, volba %q: v dialektu %s chybí fragment", name, k, dialect)
				}
			}
		}
	}
}

func TestEveryOptionHasCzechLabel(t *testing.T) {
	tb := table(t)
	for name, a := range tb.Attributes {
		if a.Label["cs"] == "" {
			t.Errorf("atribut %q nemá český název", name)
		}
		if a.Type == KindContinuous {
			continue
		}
		for _, o := range a.Options {
			if a.OptionLabels["cs"][o] == "" {
				t.Errorf("atribut %q, volba %q: chybí český název", name, o)
			}
		}
	}
}

// TestAgeOffersOnlyAdults: věk nesmí nabídnout nic pod dospělost. Výstup
// nese tvář skutečného člověka a postava se dá tvarovat.
func TestAgeOffersOnlyAdults(t *testing.T) {
	tb := table(t)
	a, ok := tb.Get("age")
	if !ok {
		t.Fatal("atribut age chybí")
	}
	for _, o := range a.Options {
		for _, bad := range []string{"teen", "child", "kid", "young", "minor"} {
			if strings.Contains(o, bad) {
				t.Errorf("věk nabízí volbu %q", o)
			}
		}
	}
	for dialect, byVal := range a.Prompt {
		for opt, frag := range byVal {
			for _, bad := range []string{"teen", "child", "girl", "boy", "loli", "18", "19"} {
				if strings.Contains(frag, bad) {
					t.Errorf("věk %s/%s má fragment %q", dialect, opt, frag)
				}
			}
		}
	}
}

func TestSplitTagsRespectsParentheses(t *testing.T) {
	got := SplitTags("(wide hips, thick thighs:1.2), curvy,  , (afro:1.3)")
	want := []string{"(wide hips, thick thighs:1.2)", "curvy", "(afro:1.3)"}
	if len(got) != len(want) {
		t.Fatalf("SplitTags = %v, čekáno %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("tag %d = %q, čekáno %q", i, got[i], want[i])
		}
	}
}
