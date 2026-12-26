package recipes

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// genericNames are recipe names that are too common in steps to stand for
// one recipe: kinds of dish or part of one, meals, and words that are also
// verbs.
var genericNames = []string{
	"sauce", "soup", "salad", "dough", "batter", "dressing", "marinade", "filling", "topping", "glaze", "stock", "broth",
	"bread", "cake", "pasta", "rice", "side dish", "dessert", "roast", "toast", "bake", "grill", "breakfast", "lunch", "dinner", "snack",
	"soße", "suppe", "salat", "teig", "füllung", "glasur", "brühe", "fond", "brot", "kuchen", "nudeln", "reis",
	"beilage", "nachtisch", "braten", "backen", "kochen", "grillen", "frühstück", "mittagessen", "abendessen",
}

// dishKinds are the general words a name in dishNames can go with, folded.
var dishKinds = map[string][]string{
	"sauce":    {"sauce", "sosse"},
	"dressing": {"dressing"},
	"bread":    {"bread", "brot"},
	"broth":    {"broth", "stock", "bruhe", "fond"},
	"soup":     {"soup", "suppe"},
	"salad":    {"salad", "salat"},
}

// dishNames are words that name one kind of dish and nothing else, by that
// kind and folded. Only these stand for a recipe without the general word
// next to them: "Béchamel" for "Béchamel Sauce". Any other word could be
// meant as it is ("Special Sauce", "Crusty Bread"). One missing here only
// means that its short form is not linked.
var dishNames = func() map[string]string {
	out := map[string]string{}
	for kind, names := range map[string]string{
		"sauce": "bechamel hollandaise bearnaise veloute espagnole mornay soubise marinara bolognese arrabbiata amatriciana puttanesca " +
			"ragu ragout pesto aioli mayonnaise majonase remoulade tzatziki zaziki raita chimichurri romesco salsa gremolata harissa teriyaki hoisin " +
			"ponzu sriracha guacamole gravy",
		"dressing": "vinaigrette",
		"bread":    "naan focaccia ciabatta brioche challah pita chapati roti paratha baguette lavash pide injera fougasse",
		"broth":    "dashi fumet",
		"soup":     "minestrone gazpacho borscht borschtsch bouillabaisse vichyssoise laksa",
		"salad":    "tabbouleh tabouleh taboule fattoush coleslaw",
	} {
		for _, n := range strings.Fields(names) {
			out[n] = kind
		}
	}
	return out
}()

// qualifiers say how or by whom a recipe is made. Steps leave them out:
// "Klassische Béchamel Sauce" is "Béchamel Sauce" there.
var qualifiers = []string{
	"classic", "easy", "quick", "simple", "basic", "best", "perfect", "ultimate", "homemade", "traditional", "authentic", "original", "vegan",
	"my", "our", "mom's", "mum's", "grandma's", "recipe",
	"klassisch", "einfach", "schnell", "perfekt", "hausgemacht", "selbstgemacht", "traditionell", "mein", "unser", "omas", "oma's", "mamas",
	"rezept", "grundrezept",
}

// foodWords are plain foods and kinds of food. A name that ends in one is
// not shortened to it by leaving out a qualifier: "cheese" in a step is
// hardly the linked "Vegan Cheese".
var foodWords = strings.Fields(`cheese butter milk cream yogurt yoghurt quark egg meat beef pork lamb veal chicken turkey duck fish salmon tuna
	shrimp prawn bacon ham sausage mince tofu vegetable veggie veg green fruit berry berries apple lemon herb spice nut almond seed bean lentil chickpea
	pea potato potatoes tomato tomatoes onion garlic carrot cabbage mushroom pepper noodle grain oat flour sugar honey salt oil vinegar yeast chocolate cocoa
	käse frischkäse butter margarine milch sahne rahm schmand joghurt quark ei eier fleisch hackfleisch hack rind rindfleisch schwein schweinefleisch lamm
	hähnchen huhn hühnchen pute ente fisch lachs garnele speck schinken wurst würstchen gemüse obst früchte beere apfel zitrone kräuter gewürz nuss nüsse
	mandel samen kerne bohne linse kichererbse erbse kartoffel tomate zwiebel knoblauch karotte möhre kohl pilz paprika getreide hafer
	mehl zucker honig salz pfeffer öl essig hefe schokolade kakao`)

// cookingVerbs are the English words for what steps do that also start names
// of recipes: "Roast vegetables for 20 minutes" is not "Roast Vegetables".
var cookingVerbs = strings.Fields(`roast bake grill toast mash fry stir braise boil poach steam stew smoke pickle marinate glaze stuff cook mix
	blend whip whisk chop slice crush grate shred scramble sear saute simmer toss dip fold melt cream brown butter bread flour oil salt spice
	season dress top fill dust rub cure soak chill freeze warm heat cool crumble caramelize caramelise barbecue pan air slow`)

// sauceWords are spellings of one word, each with the one to try for it.
var sauceWords = map[string]string{"sauce": "sosse", "saucen": "sossen", "sosse": "sauce", "sossen": "saucen"}

// LinkTerm is a spelling steps are searched for to find a linked recipe.
type LinkTerm struct {
	link int
	text string // as foldLinkText folds it
	// word is set on a single word, which is only a mention where the words
	// around it say so (see means); dish is its kind when it is one of
	// dishNames.
	word bool
	dish string
	// verb is set on a name of several words that starts with one of
	// cookingVerbs.
	verb bool
	lang stepLang
}

// LinkTerms returns what to look for in rec's steps to find mentions of the
// recipes linked to it, named links:
//
//   - A full name, also with neighbouring words written as one or, for a
//     compound that ends in a general word, as two ("Pizza Teig", "Pizza-Teig",
//     "Pizzateig"), with Sauce and Soße read as the same word and with another
//     ending of a German adjective. Names that are too short or only a general
//     word are left out.
//   - The name without qualifiers and what is in brackets, unless that could
//     mean something else (see distinctive).
//   - One of dishNames for a name that otherwise only has a word for its kind,
//     and the other way round.
func LinkTerms(rec Recipe, links []string) []LinkTerm {
	lang := langOf(rec.Steps)
	var terms []LinkTerm
	for i, name := range links {
		add := func(words []string) {
			for _, t := range nameTerms(words, lang) {
				t.link = i
				terms = append(terms, t)
			}
		}
		words, core := linkWords(name), coreWords(name)
		if usable(words) {
			add(words)
		}
		if !slices.Equal(core, words) && usable(core) && !isFood(core[len(core)-1]) && !shared(core, links, i) && (len(core) > 1 || distinctive(core[0], rec, links, i)) {
			add(core)
		}
		if word := shortName(core); word != "" && distinctive(word, rec, links, i) {
			terms = append(terms, LinkTerm{link: i, text: word, word: true, dish: dishNames[word], lang: lang})
		}
	}
	return terms
}

// linkWords are the folded words of a name; hyphens separate words.
func linkWords(name string) []string { return strings.Fields(foldLinkText(name).folded) }

var brackets = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)

// coreWords are the words of a name without brackets and qualifiers.
func coreWords(name string) []string {
	name = strings.ReplaceAll(brackets.ReplaceAllString(name, " "), "’", "'")
	return slices.DeleteFunc(linkWords(name), func(w string) bool {
		return slices.ContainsFunc(qualifiers, func(q string) bool { return w == q || sameWord(w, q) })
	})
}

// isFood reports whether a folded word is one of foodWords or a plural of
// one.
func isFood(word string) bool {
	return slices.ContainsFunc(foodWords, func(f string) bool {
		f = foldLinkText(f).folded
		return word == f || sameWord(word, f)
	})
}

func letters(s string) int {
	n := 0
	for _, r := range s {
		if isWordRune(r) {
			n++
		}
	}
	return n
}

// usable reports whether a name of words is long and special enough to be
// looked for.
func usable(words []string) bool {
	return letters(strings.Join(words, "")) >= minLinkName && !isGeneric(strings.Join(words, " "))
}

// isGeneric reports whether a folded name is one of genericNames or a
// plural of one.
func isGeneric(name string) bool {
	ft := foldLinkText(name)
	return slices.ContainsFunc(genericNames, func(g string) bool {
		start, end := ft.find(foldLinkText(g).folded, 0)
		return start == 0 && end == len(name)
	})
}

// splitCompound splits a last word that ends in a general word: "pizzateig"
// becomes "pizza", "teig". It leaves words alone that end in one that is
// also a verb ("Zwiebelbraten" is not "Zwiebel braten").
func splitCompound(words []string) []string {
	last := words[len(words)-1]
	for _, g := range genericNames {
		switch g {
		case "braten", "backen", "kochen", "grillen", "roast", "toast", "bake", "grill":
			continue
		}
		g = foldLinkText(g).folded
		if head, ok := strings.CutSuffix(last, g); ok && letters(head) >= 3 {
			return append(slices.Clone(words[:len(words)-1]), head, g)
		}
	}
	return words
}

// nameTerms are the ways a name of words may be written.
func nameTerms(words []string, lang stepLang) []LinkTerm {
	texts := map[string]bool{}
	for _, t := range spellings(words, lang) {
		texts[t] = true
	}
	var out []LinkTerm
	if len(words) == 1 {
		dish := dishNames[words[0]]
		for _, kind := range dishKinds[dish] {
			for _, t := range spellings([]string{words[0], kind}, lang) {
				texts[t] = true
			}
		}
		delete(texts, words[0])
		out = append(out, LinkTerm{text: words[0], word: true, dish: dish, lang: lang})
	}
	for _, t := range slices.Sorted(maps.Keys(texts)) {
		out = append(out, LinkTerm{text: t, verb: len(words) > 1 && slices.Contains(cookingVerbs, words[0]), lang: lang})
	}
	return out
}

func spellings(words []string, lang stepLang) []string {
	var out []string
	join := func(words []string) {
		out = append(out, strings.Join(words, " "), strings.Join(words, ""))
		for i := 1; i < len(words); i++ {
			out = append(out, strings.Join(words[:i], " ")+strings.Join(words[i:], " "))
		}
	}
	add := func(words []string) {
		join(words)
		if len(words) < 2 || lang == english {
			return
		}
		// "Grüner Salat" is "den grünen Salat" in a sentence.
		for _, end := range adjectiveEndings {
			if stem, ok := strings.CutSuffix(words[0], end); ok && letters(stem) >= 3 {
				for _, e := range adjectiveEndings {
					out = append(out, stem+e+" "+strings.Join(words[1:], " "))
				}
				return
			}
		}
	}
	for _, ws := range [][]string{words, splitCompound(words)} {
		add(ws)
		other := slices.Clone(ws)
		for i, w := range other {
			if s, ok := sauceWords[w]; ok {
				other[i] = s
			}
		}
		add(other)
	}
	return out
}

var adjectiveEndings = []string{"er", "es", "en", "em", "e"}

// shortName returns the one of dishNames in a name whose other words only
// say its kind, or "".
func shortName(words []string) string {
	if len(words) == 0 {
		return ""
	}
	words = splitCompound(words)
	i := slices.IndexFunc(words, func(w string) bool { return dishNames[w] != "" })
	if i < 0 || len(words) < 2 {
		return ""
	}
	for j, w := range words {
		if j != i && !isKind(dishNames[words[i]], w) {
			return ""
		}
	}
	return words[i]
}

func isKind(dish, word string) bool {
	return slices.ContainsFunc(dishKinds[dish], func(k string) bool { return sameWord(k, word) })
}

// shared reports whether another of links goes by the name core too.
func shared(core []string, links []string, link int) bool {
	name := strings.Join(core, " ")
	for i, l := range links {
		if i != link && (strings.Join(linkWords(l), " ") == name || strings.Join(coreWords(l), " ") == name) {
			return true
		}
	}
	return false
}

// distinctive reports whether word, a shortened name of links[link], can
// only mean that recipe in rec's steps: it is long enough and no word of an
// ingredient, of another linked recipe or of the dish itself ("laksa" in
// Laksa linked to Laksa soup).
func distinctive(word string, rec Recipe, links []string, link int) bool {
	if letters(word) < minLinkName {
		return false
	}
	same := func(w string) bool { return sameWord(w, word) }
	if slices.ContainsFunc(dishWords(rec.Name), same) {
		return false
	}
	var own []string
	if dishNames[word] != "" {
		// "Béchamel sauce" among the ingredients is the linked recipe;
		// "Rotkohl" need not be "Omas Rotkohl".
		own = append(spellings(linkWords(links[link]), rec.lang()), spellings(coreWords(links[link]), rec.lang())...)
	}
	for _, ing := range rec.Ingredients {
		words := linkWords(ing.ItemName)
		if !slices.Contains(own, strings.Join(words, " ")) && slices.ContainsFunc(words, same) {
			return false
		}
	}
	for i, name := range links {
		words := linkWords(name)
		if i != link && len(words) > 0 && (slices.ContainsFunc(words, same) || slices.ContainsFunc(splitCompound(words), same)) {
			return false
		}
	}
	return true
}

// dishWords are the words of a recipe's name up to what it comes with:
// "Lasagne" of "Lasagne mit Béchamel".
func dishWords(recipe string) []string {
	words := linkWords(recipe)
	if i := slices.IndexFunc(words, func(w string) bool {
		return slices.Contains([]string{"with", "and", "in", "alla", "al", "mit", "und", "an", "&", "+"}, w)
	}); i > 0 {
		words = words[:i]
	}
	return words
}

// sameWord reports whether two folded words are the same but for an ending
// of up to two letters ("tomato", "tomatoes"; "klassisch", "klassischer").
func sameWord(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	return len(a) >= 3 && len(b)-len(a) <= 2 && strings.HasPrefix(b, a)
}

// stepLang is the language a recipe's steps are written in, which need not
// be the viewer's.
type stepLang int

const (
	unknown stepLang = iota
	english
	german
)

var (
	englishWords = strings.Fields("the and with of to until for then into over from your it is at")
	germanWords  = strings.Fields("der die das den dem und mit ein eine einen einem im auf zu bis aus für von bei dann nicht darin darauf etwa")
)

func (r Recipe) lang() stepLang { return langOf(r.Steps) }

// langOf tells the language by the small words that only one of them has.
func langOf(steps []Step) stepLang {
	n := 0
	for _, st := range steps {
		for _, w := range strings.FieldsFunc(strings.ToLower(st.Text), func(r rune) bool { return !isWordRune(r) }) {
			if slices.Contains(englishWords, w) {
				n--
			} else if slices.Contains(germanWords, w) {
				n++
			}
		}
	}
	switch {
	case n < 0:
		return english
	case n > 0:
		return german
	}
	return unknown
}

// means reports whether the term, found at step[start:end], means its
// recipe. Names of several words do, unless they start with a cooking verb
// where a sentence does. A single word must stand for a
// thing of its own: not part of a longer name ("curry leaves",
// "Hühner-Curry") and not a verb or an adjective. German writes things with
// a capital; in English the words before and after tell.
func (t LinkTerm) means(step string, start, end int) bool {
	before, after := step[:start], step[end:]
	if !t.word {
		return !t.verb || !verbPlace(prevWord(before))
	}
	if r, size := utf8.DecodeLastRuneInString(before); unicode.Is(unicode.Pd, r) && isWordRune(lastRune(before[:len(before)-size])) {
		return false
	}
	next, hyphen := nextWord(after)
	if t.dish != "" && isKind(t.dish, strings.Join(linkWords(next), "")) {
		next, hyphen = "", false
	}
	if hyphen {
		return false
	}
	capital := unicode.IsUpper(firstRune(step[start:end]))
	switch prev, first := prevWord(before); {
	case t.lang == german:
		return capital && t.meansGerman(prev, first, next)
	case t.lang == english || !capital:
		return t.meansEnglish(prev, first, next)
	default:
		// A capital at the start of a sentence tells nothing.
		return t.meansGerman(prev, first, next) && (!first || t.dish != "" || t.meansEnglish(prev, first, next))
	}
}

// meansGerman is means for a word with a capital in a German step. A name
// that may be a verb does not count where that would have a capital too.
func (t LinkTerm) meansGerman(prev string, first bool, next string) bool {
	if unicode.IsUpper(firstRune(next)) {
		return false
	}
	verb := t.dish == "" && !strings.HasSuffix(t.text, "chen") &&
		(strings.HasSuffix(t.text, "en") || strings.HasSuffix(t.text, "ern") || strings.HasSuffix(t.text, "eln"))
	return !verb || !first && !slices.Contains([]string{"zum", "beim", "vom"}, prev)
}

// afterThing are the English words that can follow a thing but not be part
// of its name. There are few of them, unlike of nouns.
var afterThing = strings.Fields(`and or but over on onto to into in inside with without from for at by of off until till while when as if
	is are was has have should will can may then again back away aside through throughout across around between under beneath below above
	before after so that which together once first next now here there just not also too well ahead
	cool cools simmer simmers thicken thickens boil boils bubble bubbles rest sit stand set sets come comes warm hot`)

// meansEnglish is means for a word in an English step. At the start of a
// sentence, and after "to" and "then", a word that is no dish's name may be
// a verb ("Mash, then chill").
func (t LinkTerm) meansEnglish(prev string, first bool, next string) bool {
	next = strings.ToLower(next)
	if next != "" && !unicode.IsDigit(firstRune(next)) && !slices.Contains(afterThing, next) &&
		(!strings.HasSuffix(next, "ly") || next == "jelly" || next == "belly") {
		return false
	}
	return t.dish != "" || !verbPlace(prev, first)
}

// verbPlace reports whether an English word after prev, or first in its
// sentence, can be a verb.
func verbPlace(prev string, first bool) bool { return first || prev == "to" || prev == "then" }

// nextWord returns the word right after a mention, "" when punctuation or
// nothing follows, and whether a hyphen joins the two.
func nextWord(after string) (word string, hyphen bool) {
	r, size := utf8.DecodeRuneInString(after)
	if unicode.Is(unicode.Pd, r) {
		after, hyphen = after[size:], true
	} else {
		after = strings.TrimLeftFunc(after, unicode.IsSpace)
	}
	if i := strings.IndexFunc(after, func(r rune) bool { return !isWordRune(r) && !unicode.Is(unicode.Mn, r) }); i >= 0 {
		after = after[:i]
	}
	return after, hyphen && after != ""
}

// prevWord returns the lower-case word right before a mention, and whether
// the mention starts a sentence instead.
func prevWord(before string) (word string, first bool) {
	trimmed := strings.TrimRightFunc(before, unicode.IsSpace)
	if trimmed == "" || strings.Contains(before[len(trimmed):], "\n") || strings.ContainsRune(".!?:;(•*-–—", lastRune(trimmed)) {
		return "", true
	}
	i := strings.LastIndexFunc(trimmed, func(r rune) bool { return !isWordRune(r) })
	if i >= 0 {
		_, size := utf8.DecodeRuneInString(trimmed[i:])
		trimmed = trimmed[i+size:]
	}
	return strings.ToLower(trimmed), false
}
