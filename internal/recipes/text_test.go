package recipes

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/language"

	"github.com/raphi011/mise/internal/groceries"
)

func TestScale(t *testing.T) {
	en, de := language.English, language.German
	for _, tc := range []struct {
		amount   string
		lang     language.Tag
		base     int
		servings float64
		want     string
	}{
		{"400 g", en, 2, 4, "800 g"},
		{"3 tbsp", en, 2, 3, "4.5 tbsp"},
		{"1 thumb", en, 2, 6, "1 thumb"},
		{"a pinch or two", en, 2, 6, "a pinch or two"},
		{"1,5 EL", de, 2, 3, "2,5 EL"}, // 2.25 rounds to a half
		{"250 g", en, 4, 3, "190 g"},   // 187.5 rounds to tens
		{"12", en, 4, 3, "9"},
		{"½ tsp", en, 4, 1, "0.13 tsp"},
		{"2", en, 2, 2, "2"},
		{"500 g", en, 1, 1.5, "750 g"},
		{"3", en, 4, 0.5, "0.38"},
	} {
		a := groceries.ParseAmount(tc.amount, tc.lang)
		got := Scale(a, tc.base, tc.servings, tc.lang)
		if txt := DisplayAmount(got, tc.lang); txt != tc.want {
			t.Errorf("Scale(%q, %d→%v) = %q, want %q", tc.amount, tc.base, tc.servings, txt, tc.want)
		}
	}
}

func render(parts []Part, ings []Ingredient) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Ingredient < 0 {
			b.WriteString(p.Text)
			continue
		}
		b.WriteString("[" + p.Text + "=" + ings[p.Ingredient].ItemName + "]")
	}
	return b.String()
}

func TestHighlight(t *testing.T) {
	ings := []Ingredient{
		{ItemName: "Firm tofu"}, {ItemName: "Soy sauce"}, {ItemName: "Ginger"}, {ItemName: "Spring onions"},
		{ItemName: "Garlic"}, {ItemName: "Bratensoße"}, {ItemName: "Tomate"}, {ItemName: "Chili sauce"},
	}
	seen := NewSeen()
	steps := []struct{ in, want string }{
		{"Press the tofu for 10 minutes.", "Press the [tofu=Firm tofu] for 10 minutes."},
		// First mention only; "sauce" alone is ambiguous between two items.
		{"Toss tofu in soy sauce and grated Ginger, then the sauce.", "Toss tofu in [soy sauce=Soy sauce] and grated [Ginger=Ginger], then the sauce."},
		{"Scatter with sliced spring onion.", "Scatter with sliced [spring onion=Spring onions]."},
		{"Garlicky oil, then the garlic.", "Garlicky oil, then the [garlic=Garlic]."},
		{"Die BRATENSOSSE und die Tomaten erhitzen.", "Die [BRATENSOSSE=Bratensoße] und die [Tomaten=Tomate] erhitzen."},
		{"More ginger.", "More ginger."},
	}
	for _, st := range steps {
		if got := render(Highlight(st.in, ings, nil, seen), ings); got != st.want {
			t.Errorf("Highlight(%q)\n got  %s\n want %s", st.in, got, st.want)
		}
	}
}

// TestHighlightLinks renders ingredients as [text=item] and linked recipes
// as <text=recipe>, with "+item" when the recipe is an ingredient too.
func TestHighlightLinks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		dish  string
		ings  []string
		links []string
		steps []string
		want  []string
	}{
		{"case, plural, diacritics, hyphen and white space", "", nil, []string{"Béchamel Sauce"},
			[]string{"Spread the BÉCHAMEL SAUCE.", "Zwei Bechamel-Saucen.", "Bechamel  \n sauce", "Be\u0301chamel sauce, warm"},
			[]string{"Spread the <BÉCHAMEL SAUCE=Béchamel Sauce>.", "Zwei <Bechamel-Saucen=Béchamel Sauce>.",
				"<Bechamel  \n sauce=Béchamel Sauce>", "<Be\u0301chamel sauce=Béchamel Sauce>, warm"}},
		{"German names", "", nil, []string{"Tomatensoße", "Bratapfel"},
			[]string{"Die TOMATENSOSSE und die Bratäpfel anrichten.", "Tomatensoßen, keine Tomatensoßenreste."},
			[]string{"Die <TOMATENSOSSE=Tomatensoße> und die <Bratäpfel=Bratapfel> anrichten.", "<Tomatensoßen=Tomatensoße>, keine Tomatensoßenreste."}},
		{"same name as an ingredient", "", []string{"Béchamel sauce", "Butter"}, []string{"Béchamel Sauce"},
			[]string{"Butter the dish, add béchamel sauce."},
			[]string{"[Butter=Butter] the dish, add <béchamel sauce=Béchamel Sauce+Béchamel sauce>."}},
		{"ingredient inside the recipe's name", "", []string{"Tomatoes", "Basil"}, []string{"Tomato sauce", "Basil pesto"},
			[]string{"Mix tomato sauce and basil pesto, then tomatoes and basil."},
			[]string{"Mix <tomato sauce=Tomato sauce> and <basil pesto=Basil pesto>, then [tomatoes=Tomatoes] and [basil=Basil]."}},
		{"recipe inside the ingredient's name", "", []string{"Basil pesto"}, []string{"Pesto"},
			[]string{"Stir in the basil pesto. Serve with pesto."},
			[]string{"Stir in the [basil pesto=Basil pesto]. Serve with <pesto=Pesto>."}},
		{"longest recipe first", "", nil, []string{"Pizza", "Pizza dough"},
			[]string{"Roll the pizza dough, bake the pizza."},
			[]string{"Roll the <pizza dough=Pizza dough>, bake the <pizza=Pizza>."}},
		{"longest wins over an earlier ingredient", "", []string{"Fresh basil"}, []string{"Basil pesto sauce"},
			[]string{"Add fresh basil pesto sauce."},
			[]string{"Add fresh <basil pesto sauce=Basil pesto sauce>."}},
		{"compounds", "", nil, []string{"Béchamel Sauce", "Pizza Teig"},
			[]string{"Béchamelsauce", "die Béchamelsoße, der Pizzateig", "Béchamel-Sosse", "Bechamelsoßen", "Pizza-Teig", "Pizzateigreste, Bechamelsaucenrest"},
			[]string{"<Béchamelsauce=Béchamel Sauce>", "die <Béchamelsoße=Béchamel Sauce>, der <Pizzateig=Pizza Teig>", "<Béchamel-Sosse=Béchamel Sauce>",
				"<Bechamelsoßen=Béchamel Sauce>", "<Pizza-Teig=Pizza Teig>", "Pizzateigreste, Bechamelsaucenrest"}},
		{"compounds the other way round", "", nil, []string{"Pizzateig", "Béchamelsoße", "Zwiebelbraten"},
			[]string{"Pizza Teig, Béchamel-Sauce", "Béchamel sauce", "Béchamel verteilen, Zwiebel braten."},
			[]string{"<Pizza Teig=Pizzateig>, <Béchamel-Sauce=Béchamelsoße>", "<Béchamel sauce=Béchamelsoße>",
				"<Béchamel=Béchamelsoße> verteilen, Zwiebel braten."}},
		{"short name", "Lasagne mit Béchamel", []string{"Milk"}, []string{"Béchamel Sauce", "Sauce Hollandaise", "Naan bread"},
			[]string{"Spread the béchamel.", "Bechamel, add hollandaise.", "Warm the naans.", "Béchamel, then béchamel sauce", "Whisk the sauce, die Soße."},
			[]string{"Spread the <béchamel=Béchamel Sauce>.", "<Bechamel=Béchamel Sauce>, add <hollandaise=Sauce Hollandaise>.",
				"Warm the <naans=Naan bread>.", "<Béchamel=Béchamel Sauce>, then béchamel sauce", "Whisk the sauce, die Soße."}},
		{"short name of a recipe that is an ingredient", "", []string{"Béchamel sauce"}, []string{"Béchamel Sauce"},
			[]string{"Spread the béchamel."}, []string{"Spread the <béchamel=Béchamel Sauce>."}},
		{"short name before another kind", "", nil, []string{"Pesto sauce"},
			[]string{"Toss the pesto pasta, add pesto.", "Pesto-Nudeln"}, []string{"Toss the pesto pasta, add <pesto=Pesto sauce>.", "Pesto-Nudeln"}},
		{"no short name for food and common words, English", "", []string{"Chipotle peppers"},
			[]string{"Tomato sauce", "Chicken stock", "Pizza dough", "White sauce", "Sheet cake", "Chipotle sauce", "Pasta sauce", "Hot sauce", "Green salad"},
			[]string{"Dice the tomatoes, chicken and chipotle; beat the egg white on a sheet of green paper, hot. Bake the pizza, boil the pasta."},
			[]string{"Dice the tomatoes, chicken and chipotle; beat the egg white on a sheet of green paper, hot. Bake the pizza, boil the pasta."}},
		{"no short name for food and common words, German", "", nil,
			[]string{"Tomatensoße", "Pizza Teig", "Blechkuchen", "Rührteig", "Kürbissuppe", "Grüner Salat", "Rahmsauce", "Bratensoße", "Abendbrot", "Pilz Sauce"},
			[]string{"Tomaten, Kürbis und Pilze braten, die Pizza am Abend aufs Blech, Rahm rühren, grüne Kräuter, Teig und Kuchen."},
			[]string{"Tomaten, Kürbis und Pilze braten, die Pizza am Abend aufs Blech, Rahm rühren, grüne Kräuter, Teig und Kuchen."}},
		{"no short name that two recipes share", "", nil, []string{"Béchamel Sauce", "Béchamel Suppe", "Pesto sauce", "Pesto"},
			[]string{"Béchamel, Béchamelsuppe, pesto."}, []string{"Béchamel, <Béchamelsuppe=Béchamel Suppe>, <pesto=Pesto>."}},
		{"no short name that is the dish", "Laksa", nil, []string{"Laksa soup"},
			[]string{"Serve the laksa.", "Heat the laksa soup."}, []string{"Serve the laksa.", "Heat the <laksa soup=Laksa soup>."}},
		{"no short name of several words", "", nil, []string{"Salsa verde sauce"},
			[]string{"Add salsa verde."}, []string{"Add salsa verde."}},
		{"no short name that is an ordinary word, English", "", nil,
			[]string{"Special Sauce", "Secret Sauce", "Perfect Rice", "Sticky Rice", "Crusty Bread", "Overnight Dough", "Short Pasta", "Good Salad", "Rich Broth", "Easy Dinner"},
			[]string{"Take special care, the secret is to stir. Make it perfect, sticky, crusty.", "Rest overnight for a short, good and rich dinner.",
				"Add the secret sauce to the sticky rice."},
			[]string{"Take special care, the secret is to stir. Make it perfect, sticky, crusty.", "Rest overnight for a short, good and rich dinner.",
				"Add the <secret sauce=Secret Sauce> to the <sticky rice=Sticky Rice>."}},
		{"no short name that is an ordinary word, German", "", nil,
			[]string{"Würzige Sauce", "Kräftige Brühe", "Heiße Suppe", "Schnelles Abendessen", "Grüner Salat"},
			[]string{"Würzig und kräftig abschmecken.", "Heiß servieren, mit einer würzigen Soße und dem Abendessen.", "Den grünen Salat dazu, grüne Kräuter darauf."},
			[]string{"Würzig und kräftig abschmecken.", "Heiß servieren, mit einer <würzigen Soße=Würzige Sauce> und dem Abendessen.",
				"Den <grünen Salat=Grüner Salat> dazu, grüne Kräuter darauf."}},
		{"single words in English", "", nil, []string{"Curry", "Mash", "Chutney"},
			[]string{"Fry the curry leaves and curry powder.", "Mash the potatoes, then mash until smooth.", "Serve the curry with the mash and chutney.", "Green-curry paste"},
			[]string{"Fry the curry leaves and curry powder.", "Mash the potatoes, then mash until smooth.",
				"Serve the <curry=Curry> with the <mash=Mash> and <chutney=Chutney>.", "Green-curry paste"}},
		{"single words in German", "", nil, []string{"Curry", "Backen", "Schmoren", "Rotkraut", "Brötchen"},
			[]string{"Die Curryblätter, Curry-Blätter und Curry Blätter rösten.", "Backen, bis der Teig goldbraun ist. Schmoren und zum Schmoren zudecken.",
				"Mit curry würzen und backen.", "Das Curry mit dem Rotkraut anrichten.", "Brötchen aus dem Ofen nehmen."},
			[]string{"Die Curryblätter, Curry-Blätter und Curry Blätter rösten.", "Backen, bis der Teig goldbraun ist. Schmoren und zum Schmoren zudecken.",
				"Mit curry würzen und backen.", "Das <Curry=Curry> mit dem <Rotkraut=Rotkraut> anrichten.", "<Brötchen=Brötchen> aus dem Ofen nehmen."}},
		{"béchamel in English", "Lasagne", nil, []string{"Béchamel Sauce"},
			[]string{"Spread the béchamel evenly over the sheets.", "Let the béchamel simmer.", "Bechamel: melt the butter.", "Bake the béchamel lasagne."},
			[]string{"Spread the <béchamel=Béchamel Sauce> evenly over the sheets.", "Let the <béchamel=Béchamel Sauce> simmer.",
				"<Bechamel=Béchamel Sauce>: melt the butter.", "Bake the béchamel lasagne."}},
		{"béchamel in German", "Lasagne", nil, []string{"Béchamel Sauce"},
			[]string{"Die Béchamel auf den Platten verteilen.", "Béchamel mit der Béchamelsauce", "Eine Béchamelsoße kochen.", "Die béchamel dazu."},
			[]string{"Die <Béchamel=Béchamel Sauce> auf den Platten verteilen.", "<Béchamel=Béchamel Sauce> mit der Béchamelsauce",
				"Eine <Béchamelsoße=Béchamel Sauce> kochen.", "Die béchamel dazu."}},
		{"a dish's name with the word for its kind", "", nil, []string{"Béchamel", "Naan"},
			[]string{"Die Béchamelsauce und das Naanbrot.", "Mit der Béchamel-Soße."},
			[]string{"Die <Béchamelsauce=Béchamel> und das <Naanbrot=Naan>.", "Mit der <Béchamel-Soße=Béchamel>."}},
		{"qualifiers and brackets, German", "", nil, []string{"Klassische Béchamel Sauce", "Omas Rotkohl", "Dashi (Brühe)", "Hefeteig", "Schnelle Suppe"},
			[]string{"Die Béchamel und den Rotkohl warm stellen.", "Mit der Béchamelsoße und dem Dashi", "Den Hefe-Teig in die Suppe.", "Omas Rotkohl"},
			[]string{"Die <Béchamel=Klassische Béchamel Sauce> und den <Rotkohl=Omas Rotkohl> warm stellen.",
				"Mit der <Béchamelsoße=Klassische Béchamel Sauce> und dem <Dashi=Dashi (Brühe)>", "Den <Hefe-Teig=Hefeteig> in die Suppe.", "<Omas Rotkohl=Omas Rotkohl>"}},
		{"qualifiers, English", "", nil, []string{"Homemade Tortillas", "Grandma’s Meatballs"},
			[]string{"Warm the tortillas and the meatballs.", "Fill the tortilla chips"},
			[]string{"Warm the <tortillas=Homemade Tortillas> and the <meatballs=Grandma’s Meatballs>.", "Fill the tortilla chips"}},
		{"no name without its qualifier that means an ingredient", "", []string{"Rotkohl"}, []string{"Omas Rotkohl"},
			[]string{"Den Rotkohl schneiden."}, []string{"Den [Rotkohl=Rotkohl] schneiden."}},
		{"no name without its qualifier that is a plain food", "", nil,
			[]string{"Vegan Cheese", "Homemade Butter", "Easy Roast Chicken", "Veganer Käse", "Einfaches Gemüse", "Omas Kartoffeln"},
			[]string{"Sprinkle over the cheese, melt with the butter and add the chicken.", "Den Käse und das Gemüse, mit Kartoffeln.", "Serve with the vegan cheese."},
			[]string{"Sprinkle over the cheese, melt with the butter and add the chicken.", "Den Käse und das Gemüse, mit Kartoffeln.", "Serve with the <vegan cheese=Vegan Cheese>."}},
		{"names that start with a cooking verb", "", nil, []string{"Roast Vegetables", "Roast Chicken", "Mashed Potatoes", "Brown roux"},
			[]string{"Roast vegetables for 20 minutes, then roast chicken.", "Turn up the oven to roast chicken. Mashed potatoes go with it.",
				"Serve with roast vegetables and the roast chicken.", "Stir in the brown roux."},
			[]string{"Roast vegetables for 20 minutes, then roast chicken.", "Turn up the oven to roast chicken. <Mashed potatoes=Mashed Potatoes> go with it.",
				"Serve with <roast vegetables=Roast Vegetables> and the <roast chicken=Roast Chicken>.", "Stir in the <brown roux=Brown roux>."}},
		{"no name without its qualifier that is another recipe's", "", nil, []string{"Klassische Pizza Sauce", "Pizza Sauce"},
			[]string{"Die Pizzasauce verteilen."}, []string{"Die <Pizzasauce=Pizza Sauce> verteilen."}},
		{"short and general names", "", nil, []string{"Dal", "Sauce", "Soße", "Teig", "Salat"},
			[]string{"Dal with sauce and Saucen, Soßen, Teige, Salate."}, []string{"Dal with sauce and Saucen, Soßen, Teige, Salate."}},
		{"two recipes of one name", "", nil, []string{"Naan bread", "Naan Bread"},
			[]string{"Serve with naan bread."}, []string{"Serve with <naan bread=Naan bread>."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ings := make([]Ingredient, len(tc.ings))
			for i, name := range tc.ings {
				ings[i].ItemName = name
			}
			rec := Recipe{Name: tc.dish, Ingredients: ings}
			for _, in := range tc.steps {
				rec.Steps = append(rec.Steps, Step{Text: in})
			}
			for i, in := range tc.steps {
				var got, plain strings.Builder
				for _, p := range Highlight(in, ings, LinkTerms(rec, tc.links), NewSeen()) {
					plain.WriteString(p.Text)
					switch {
					case p.Link >= 0 && p.Ingredient >= 0:
						got.WriteString("<" + p.Text + "=" + tc.links[p.Link] + "+" + ings[p.Ingredient].ItemName + ">")
					case p.Link >= 0:
						got.WriteString("<" + p.Text + "=" + tc.links[p.Link] + ">")
					default:
						got.WriteString(render([]Part{p}, ings))
					}
				}
				if got.String() != tc.want[i] {
					t.Errorf("Highlight(%q)\n got  %q\n want %q", in, got.String(), tc.want[i])
				}
				if plain.String() != in {
					t.Errorf("Highlight(%q) changed the text to %q", in, plain.String())
				}
			}
		})
	}

	// Only the first mention in the steps links. Later ones are plain, and
	// an ingredient inside them stays for its own first mention.
	ings := []Ingredient{{ItemName: "Milk"}}
	seen, links := NewSeen(), LinkTerms(Recipe{Ingredients: ings}, []string{"Milk rice"})
	Highlight("Cook the milk rice.", ings, links, seen)
	if got := Highlight("Cool the milk rice, add milk.", ings, links, seen); render(got, ings) != "Cool the milk rice, add [milk=Milk]." ||
		slices.ContainsFunc(got, func(p Part) bool { return p.Link >= 0 }) {
		t.Errorf("second mention: %+v", got)
	} else if got[0].Text != "Cool the milk rice, add " {
		t.Errorf("a second mention splits the text: %+v", got)
	}
}

func TestConvertTemperatures(t *testing.T) {
	for _, tc := range []struct {
		in   string
		sys  groceries.System
		want string
	}{
		{"Bake at 180°C for 20 minutes.", groceries.US, "Bake at 355°F for 20 minutes."},
		{"Bake at 180 °C.", groceries.US, "Bake at 355 °F."},
		{"Heat to 200-220 °C", groceries.US, "Heat to 390-430 °F"},
		{"Preheat to 350°F.", groceries.Metric, "Preheat to 175°C."},
		{"Proof at 37,5 ºC", groceries.US, "Proof at 100 ºF"},
		{"Cool to 100°F", groceries.Metric, "Cool to 38°C"},
		{"Bake at 180°C.", groceries.Metric, "Bake at 180°C."},
		{"Bake at 350°F.", groceries.US, "Bake at 350°F."},
		{"Cook 20-25 min at 180°C", groceries.US, "Cook 20-25 min at 355°F"},
		{"Rotate 90° and fold.", groceries.US, "Rotate 90° and fold."},
		{"Use a 20°Celsius room", groceries.US, "Use a 20°Celsius room"},
	} {
		if got := ConvertTemperatures(tc.in, tc.sys); got != tc.want {
			t.Errorf("ConvertTemperatures(%q, %s) = %q, want %q", tc.in, tc.sys, got, tc.want)
		}
	}
}
