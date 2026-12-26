package recipes

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/raphi011/mise/internal/groceries"
)

// Part is a piece of a step's text. Ingredient and Link are the indexes of
// the ingredient and the linked recipe the piece mentions, or -1. A piece
// has both when an ingredient and a linked recipe go by the same words.
type Part struct {
	Text       string
	Ingredient int
	Link       int
}

// Seen carries which ingredients and linked recipes earlier steps
// mentioned, by index.
type Seen struct {
	Ingredients map[int]bool
	Links       map[int]bool
}

// NewSeen returns a Seen with nothing mentioned yet.
func NewSeen() Seen { return Seen{Ingredients: map[int]bool{}, Links: map[int]bool{}} }

// Clear forgets every mention.
func (s Seen) Clear() {
	clear(s.Ingredients)
	clear(s.Links)
}

// pluralSuffixes are endings a mention may add to or drop from an item name
// ("onion" in "Spring onions", "Tomaten" for "Tomate").
var pluralSuffixes = []string{"es", "en", "s", "n", "e"}

// minLinkName is how many letters and digits a linked recipe's name needs
// to be looked for in steps.
const minLinkName = 4

// Highlight splits a step into plain text and mentions of ingredients and
// of linked recipes, whose names are links. Each is highlighted on its first
// mention in the steps only: seen carries what earlier steps mentioned and
// is updated.
//
// An ingredient's mention is the item's full name, or its last word when
// that is at least four letters and no other ingredient ends in it ("tofu"
// for "Firm tofu"), at word boundaries, ignoring case and a plural ending.
// A linked recipe's mention is one of its links, which LinkTerms returns,
// also ignoring diacritics and hyphens.
//
// Where mentions overlap the longest wins, and a linked recipe wins over an
// ingredient of the same length, whose first mention it then is too. No
// ingredient is found inside the name of a linked recipe.
func Highlight(step string, ings []Ingredient, links []LinkTerm, seen Seen) []Part {
	cands := ingredientCands(ings)
	var parts []Part
	pos := 0
	for _, m := range linkMentions(step, cands, links) {
		parts = append(parts, highlightIngredients(step[pos:m.start], cands, seen.Ingredients)...)
		// Named again, the recipe is plain text, but still no ingredient.
		part := Part{Text: step[m.start:m.end], Ingredient: -1, Link: -1}
		if !seen.Links[m.link] {
			part.Link = m.link
			seen.Links[m.link] = true
			if m.ing >= 0 && !seen.Ingredients[m.ing] {
				part.Ingredient = m.ing
				seen.Ingredients[m.ing] = true
			}
		}
		parts = append(parts, part)
		pos = m.end
	}
	return joinPlain(append(parts, highlightIngredients(step[pos:], cands, seen.Ingredients)...))
}

// joinPlain merges neighbouring pieces of plain text, which pages would
// otherwise set apart.
func joinPlain(parts []Part) []Part {
	out := parts[:0]
	for _, p := range parts {
		if n := len(out); n > 0 && p.Ingredient < 0 && p.Link < 0 && out[n-1].Ingredient < 0 && out[n-1].Link < 0 {
			out[n-1].Text += p.Text
			continue
		}
		out = append(out, p)
	}
	return out
}

// ingredientCand is a name an ingredient is mentioned by, case-folded.
type ingredientCand struct {
	ing  int
	name string
}

// ingredientCands returns the names to look for, longer ones first, so "soy
// sauce" wins over "sauce".
func ingredientCands(ings []Ingredient) []ingredientCand {
	lastWords := map[string]int{}
	for _, ing := range ings {
		if w := lastWord(ing.ItemName); w != "" {
			lastWords[w]++
		}
	}
	var cands []ingredientCand
	for i, ing := range ings {
		full := groceries.NameKey(ing.ItemName)
		if full == "" {
			continue
		}
		cands = append(cands, ingredientCand{i, full})
		if w := lastWord(ing.ItemName); w != full && utf8.RuneCountInString(w) >= 4 && lastWords[w] == 1 {
			cands = append(cands, ingredientCand{i, w})
		}
	}
	slices.SortStableFunc(cands, func(a, b ingredientCand) int { return len(b.name) - len(a.name) })
	return cands
}

// highlightIngredients splits text into plain text and the first mentions of
// ingredients that are not in seen yet.
func highlightIngredients(text string, cands []ingredientCand, seen map[int]bool) []Part {
	if text == "" {
		return nil
	}
	ft := foldText(text)
	var parts []Part
	pos := 0
	for pos < len(text) {
		best, bestEnd, bestIng := -1, 0, -1
		for _, c := range cands {
			if seen[c.ing] {
				continue
			}
			start, end := ft.find(c.name, pos)
			if start >= 0 && (best < 0 || start < best || (start == best && end > bestEnd)) {
				best, bestEnd, bestIng = start, end, c.ing
			}
		}
		if best < 0 {
			break
		}
		if best > pos {
			parts = append(parts, Part{Text: text[pos:best], Ingredient: -1, Link: -1})
		}
		parts = append(parts, Part{Text: text[best:bestEnd], Ingredient: bestIng, Link: -1})
		seen[bestIng] = true
		pos = bestEnd
	}
	if pos < len(text) {
		parts = append(parts, Part{Text: text[pos:], Ingredient: -1, Link: -1})
	}
	return parts
}

// linkMention is where a step names a linked recipe. ing is the ingredient
// that goes by the same words, or -1.
type linkMention struct {
	start, end int
	link, ing  int
}

// linkMentions returns every mention of a linked recipe in step, in order,
// without those that overlap a longer mention. Of recipes with the same
// name the first is meant.
func linkMentions(step string, cands []ingredientCand, links []LinkTerm) []linkMention {
	var found []linkMention
	lt := foldLinkText(step)
	for _, t := range links {
		for start, end := lt.find(t.text, 0); start >= 0; start, end = lt.find(t.text, end) {
			if t.means(step, start, end) {
				found = append(found, linkMention{start, end, t.link, -1})
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	it := foldText(step)
	for _, c := range cands {
		for start, end := it.find(c.name, 0); start >= 0; start, end = it.find(c.name, end) {
			found = append(found, linkMention{start, end, -1, c.ing})
		}
	}
	// Linked recipes were found first, so they win over ingredients of the
	// same length.
	slices.SortStableFunc(found, func(a, b linkMention) int { return (b.end - b.start) - (a.end - a.start) })
	var kept []linkMention
	for _, m := range found {
		i := slices.IndexFunc(kept, func(k linkMention) bool { return m.start < k.end && k.start < m.end })
		if i < 0 {
			kept = append(kept, m)
		} else if k := &kept[i]; k.start == m.start && k.end == m.end && k.link >= 0 && k.ing < 0 {
			k.ing = m.ing
		}
	}
	kept = slices.DeleteFunc(kept, func(m linkMention) bool { return m.link < 0 })
	slices.SortFunc(kept, func(a, b linkMention) int { return a.start - b.start })
	return kept
}

func lastWord(name string) string {
	f := strings.Fields(groceries.NameKey(name))
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

// foldedText is a step case-folded rune by rune, with the byte offset in
// the original of every folded byte, so matches map back.
type foldedText struct {
	orig   string
	folded string
	at     []int // at[i] is the original offset of folded byte i; at[len] = len(orig)
}

func foldText(s string) foldedText {
	fold := cases.Fold()
	return foldRunes(s, func(r rune) string { return fold.String(string(r)) })
}

// foldLinkText is foldText that also drops diacritics ("Bechamel" for
// "Béchamel") and reads hyphens and runs of white space as one space.
func foldLinkText(s string) foldedText {
	fold := cases.Fold()
	space := false
	return foldRunes(s, func(r rune) string {
		if unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) {
			if space {
				return ""
			}
			space = true
			return " "
		}
		f := strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Mn, r) {
				return -1
			}
			return r
		}, norm.NFD.String(fold.String(string(r))))
		if f != "" {
			space = false
		}
		return f
	})
}

func foldRunes(s string, fold func(rune) string) foldedText {
	var b strings.Builder
	at := make([]int, 0, len(s)+1)
	for i, r := range s {
		f := fold(r)
		b.WriteString(f)
		for range len(f) {
			at = append(at, i)
		}
	}
	at = append(at, len(s))
	return foldedText{orig: s, folded: b.String(), at: at}
}

// find finds name (case-folded) at or after original byte offset from, at
// word boundaries and allowing a plural ending on either side. It returns
// byte offsets into the original text, or -1.
func (t foldedText) find(name string, from int) (int, int) {
	variants := []string{name}
	for _, suf := range pluralSuffixes {
		if strings.HasSuffix(name, suf) && len(name) > len(suf)+2 {
			variants = append(variants, strings.TrimSuffix(name, suf))
		}
	}
	f := t.folded
	for i := 0; i < len(f); {
		_, size := utf8.DecodeRuneInString(f[i:])
		if t.at[i] < from || (i > 0 && isWordRune(lastRune(f[:i]))) {
			i += size
			continue
		}
		for _, v := range variants {
			if !strings.HasPrefix(f[i:], v) {
				continue
			}
			end := i + len(v)
			if end == len(f) || !isWordRune(firstRune(f[end:])) {
				return t.at[i], t.at[end]
			}
			for _, suf := range pluralSuffixes {
				e := end + len(suf)
				if strings.HasPrefix(f[end:], suf) && (e == len(f) || !isWordRune(firstRune(f[e:]))) {
					return t.at[i], t.at[e]
				}
			}
		}
		i += size
	}
	return -1, -1
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

func lastRune(s string) rune {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}
