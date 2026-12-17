// Package traits čte viditelné rysy člověka ze selfie (pohlaví, věk, vousy,
// brýle, vlasy) přes vision model a dosazuje je do stylizovaných presetů.
//
// Proč: stylizovaný model (anime, Illustrious) podobu z IP-Adapteru
// neudrží. Co z cizí postavy udělá karikaturu uživatele, je popis jeho
// rysů atributy. Hodnoty „podle fotky“ (original, unspecified) takový
// model nevidí, potřebuje konkrétní volbu.
//
// Povolené hodnoty se berou z atributové tabulky, nic se tu nevyjmenovává
// ručně — nová volba v attributes.yaml se do promptu dostane sama.
package traits

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/ol1n/avatar/api/internal/attrs"
)

// Keys jsou atributy, které se ze selfie čtou, v pořadí do promptu.
var Keys = []string{"gender", "age", "beard", "glasses", "hair_color", "hair_style"}

// fromPhoto jsou hodnoty „podle fotky“: pro stylizovaný model nic neznamenají,
// takže je vision model vracet nesmí a dosazování je přepisuje.
var fromPhoto = map[string]bool{"original": true, "unspecified": true}

// Options vrátí povolené hodnoty pro každý čtený atribut: volby z tabulky
// bez hodnot „podle fotky“. Atribut, který v tabulce chybí nebo není
// diskrétní, se vynechá.
func Options(t *attrs.Table) map[string][]string {
	out := map[string][]string{}
	for _, k := range Keys {
		a, ok := t.Get(k)
		if !ok || a.Type != attrs.KindDiscrete {
			continue
		}
		var opts []string
		for _, o := range a.Options {
			if !fromPhoto[o] {
				opts = append(opts, o)
			}
		}
		if len(opts) > 0 {
			out[k] = opts
		}
	}
	return out
}

// Prompt sestaví zadání pro vision model. Model má vrátit jen JSON objekt
// s klíči z opts a hodnotami z jejich seznamů.
func Prompt(opts map[string][]string) string {
	var b strings.Builder
	b.WriteString("Look at the person in the photo and describe only what is clearly visible. ")
	b.WriteString("Answer with a single JSON object and nothing else, no prose, no code fences. ")
	b.WriteString("Use only these keys and for each key exactly one of the listed values:\n")
	for _, k := range Keys {
		o, ok := opts[k]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "- %q: one of %s\n", k, strings.Join(quoted(o), ", "))
	}
	// Na GPU (17. 12.) model četl zrzavé vlasy jako blond a plnovous jako
	// strniště; tyhle dvě hranice mu proto řekneme výslovně.
	b.WriteString("Ginger, copper or strawberry-blond hair counts as \"red\" (dark reddish brown as \"auburn\"); \"blonde\" is only yellow or golden hair without a red tint. ")
	b.WriteString("\"stubble\" is only a few days of growth with skin showing through; hair covering the jaw and chin is \"short_beard\" or \"full_beard\". ")
	b.WriteString("Age is the apparent age band of an adult; never guess a teenage or child age. ")
	b.WriteString("If a key cannot be judged from the photo, leave it out.")
	return b.String()
}

func quoted(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = fmt.Sprintf("%q", s)
	}
	return out
}

// Parse vytáhne rysy z odpovědi modelu. Je shovívavý k obalu (code fence,
// text okolo), ale přísný k obsahu: klíč nebo hodnota mimo opts se zahodí.
// Tím vypadne i jakýkoli věk pod dvacet — v tabulce žádný takový není.
func Parse(raw string, opts map[string][]string) map[string]string {
	out := map[string]string{}
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return out
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw[start:end+1]), &m); err != nil {
		return out
	}
	for k, v := range m {
		s, ok := v.(string)
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), " ", "_")
		for _, o := range opts[key] {
			if o == val {
				out[key] = val
				break
			}
		}
	}
	return out
}

// Fill doplní do vektoru rysy z fotky u atributů, které preset umí a které
// požadavek nechal prázdné nebo „podle fotky“ (original, unspecified).
// Vrací nový vektor a seřazená jména doplněných atributů. Vstup nemění.
func Fill(v attrs.Vector, traits map[string]string, t *attrs.Table, supported map[string]bool) (attrs.Vector, []string) {
	out := attrs.Vector{}
	for k, val := range v {
		out[k] = val
	}
	var filled []string
	for k, trait := range traits {
		a, ok := t.Get(k)
		// Tabulka se mohla od analýzy změnit: volba, která v ní už není,
		// by recept shodila při validaci.
		if !ok || (supported != nil && !supported[k]) || fromPhoto[trait] || !hasOption(a, trait) {
			continue
		}
		// Výslovná volba uživatele platí, i když je shodná s výchozí
		// („bez brýlí“). Přepisuje se jen chybějící hodnota a „podle fotky“.
		if cur, set := out[k]; set {
			if s, isStr := cur.(string); !isStr || !fromPhoto[s] {
				continue
			}
		}
		out[k] = trait
		filled = append(filled, k)
	}
	sort.Strings(filled)
	return out, filled
}

func hasOption(a *attrs.Attribute, v string) bool {
	for _, o := range a.Options {
		if o == v {
			return true
		}
	}
	return false
}
