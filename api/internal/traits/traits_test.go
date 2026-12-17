package traits

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ol1n/avatar/api/internal/attrs"
)

func table(t *testing.T) *attrs.Table {
	t.Helper()
	tb, err := attrs.Load(filepath.Join("..", "..", "..", "data", "attributes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestOptionsComeFromTableWithoutFromPhotoValues(t *testing.T) {
	tb := table(t)
	opts := Options(tb)
	for _, k := range Keys {
		got, ok := opts[k]
		if !ok {
			t.Fatalf("chybí volby pro %s", k)
		}
		a, _ := tb.Get(k)
		var want []string
		for _, o := range a.Options {
			if o != "original" && o != "unspecified" {
				want = append(want, o)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, čekáno %v", k, got, want)
		}
	}
	if !reflect.DeepEqual(opts["gender"], []string{"woman", "man", "androgynous"}) {
		t.Errorf("gender = %v", opts["gender"])
	}
	if opts["age"][0] != "twenties" {
		t.Errorf("nejnižší věk = %s", opts["age"][0])
	}
}

func TestPromptListsEveryAllowedValue(t *testing.T) {
	opts := Options(table(t))
	p := Prompt(opts)
	for k, list := range opts {
		if !strings.Contains(p, `"`+k+`"`) {
			t.Errorf("prompt nezmiňuje klíč %s", k)
		}
		for _, o := range list {
			if !strings.Contains(p, `"`+o+`"`) {
				t.Errorf("prompt nezmiňuje volbu %s.%s", k, o)
			}
		}
	}
	if strings.Contains(p, `"original"`) || strings.Contains(p, `"unspecified"`) {
		t.Error("prompt nabízí hodnotu „podle fotky“")
	}
}

func TestParseIsLenientAboutWrappingStrictAboutValues(t *testing.T) {
	opts := Options(table(t))
	raw := "Here you go:\n```json\n{\"gender\": \"Man\", \"age\": \"teens\", \"beard\": \"full beard\", " +
		"\"glasses\": \"glasses\", \"hair_color\": \"original\", \"hair_style\": \"short\", " +
		"\"ethnicity\": \"nordic\", \"mood\": 3}\n```"
	got := Parse(raw, opts)
	want := map[string]string{"gender": "man", "beard": "full_beard", "glasses": "glasses", "hair_style": "short"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Parse = %v, čekáno %v", got, want)
	}

	// Nezletilý věk vypadne v každé podobě.
	for _, age := range []string{"teens", "teenager", "child", "under_twenty", "10s"} {
		if got := Parse(`{"age": "`+age+`"}`, opts); len(got) != 0 {
			t.Errorf("věk %q prošel: %v", age, got)
		}
	}
	for _, bad := range []string{"", "nic", "{nevalidní", "[]"} {
		if got := Parse(bad, opts); len(got) != 0 {
			t.Errorf("Parse(%q) = %v", bad, got)
		}
	}
}

func TestFillKeepsUserChoicesAndOnlySupported(t *testing.T) {
	tb := table(t)
	traits := map[string]string{"gender": "man", "age": "forties", "beard": "full_beard", "glasses": "glasses", "hair_color": "auburn"}
	req := attrs.Vector{"gender": "woman", "beard": "original", "age": "unspecified", "glasses": "none"}
	supported := map[string]bool{"gender": true, "age": true, "beard": true, "hair_color": true, "glasses": true}

	got, filled := Fill(req, traits, tb, supported)
	// Výslovné „bez brýlí“ je volba uživatele, i když je výchozí.
	want := attrs.Vector{"gender": "woman", "age": "forties", "beard": "full_beard", "hair_color": "auburn", "glasses": "none"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Fill = %v, čekáno %v", got, want)
	}
	if !reflect.DeepEqual(filled, []string{"age", "beard", "hair_color"}) {
		t.Errorf("doplněno = %v", filled)
	}
	if req["beard"] != "original" {
		t.Error("Fill změnil vstupní vektor")
	}
	if err := tb.Validate(got, supported); err != nil {
		t.Errorf("doplněný vektor neprošel validací: %v", err)
	}

	// Volba, která v tabulce není, se nedosadí.
	if _, filled := Fill(attrs.Vector{}, map[string]string{"age": "teens"}, tb, nil); len(filled) != 0 {
		t.Errorf("dosazena neznámá volba: %v", filled)
	}
}
