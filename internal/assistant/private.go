package assistant

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// A member's instructions are private, but the model reads them and writes
// things others see. RepeatsPrivate finds text that copies them. It can't
// find a paraphrase, a translation or a copy spread over several calls.
//
// Dishes and ingredients share words with instructions all the time
// ("without nuts", "olive oil", "salt and pepper"), so what counts is:
//
//   - a health word with a word next to it that says more: "peanut
//     allergy", "allergic to nuts", or a German compound, which is both:
//     "Nussallergie", or
//   - privateRun words in a row, or
//   - a row of three that is a clause of three or four words, or all but one
//     word of it: "hates raw onions" of "Ben hates raw onions, ...", or
//   - a sentence of two words that is all a value says: the list entry
//     "No nuts", but not the recipe "Brownies, no nuts".
//
// Any other single word never counts. Rows go across the values of an
// input, so splitting a text over the lines of one recipe does not hide it,
// and across the clauses of the instructions, but not both: a recipe with
// salt, pepper and olive oil does not copy a list of them. Where a value
// names food, only the first rule and words about the member count.
const privateRun = 4

// WrittenText is a text in a call.
type WrittenText struct {
	Text string
	// Food is set for the name of an ingredient or list item.
	Food bool
}

// The words below are those of the languages of the interface, as
// plainWords returns them.
var (
	// conjunctions end a clause: "I'm allergic to nuts and I hate okra".
	conjunctions = wordSet("and or but because und oder aber weil")

	// glue says nothing about the health word next to it.
	glue = wordSet(`a an the to of for with and or in on from if
		der die das den dem ein eine einen einer gegen auf bei an von für mit zu und oder wenn falls`)

	// personal are words that names of food don't have, but texts about
	// someone do.
	personal = wordSet(`i im ive me my mine we were weve us our you your he hes she shes they their his her is are am was be been have has had
		do dont does doesnt cant cannot can never always no not without hate hates like likes love loves dislike dislikes prefer prefers
		avoid avoids eat eats want wants need needs makes gets sick ill home kid kids child children son daughter husband wife baby partner
		vegan vegetarian pescatarian diet halal kosher
		ich bin mein meine meinen meiner meinem mir mich wir uns unser unsere unseren du dein deine er sie ihr sein seine ist sind hat habe haben
		kein keine keinen keiner keinem nie niemals nicht ohne immer mag mögen möchte liebe liebt hasse hasst esse isst essen vertrage verträgt
		vermeide meide darf dürfen kann will zuhause hause kinder kind sohn tochter mann frau baby veganer veganerin vegetarisch vegetarier
		vegetarierin diät koscher`)

	health = regexp.MustCompile(`allerg|intoleran|unverträglich|co?eliac|zöliak|diabet|disease|disorder|krank|sensitiv|anaphyla|asthma|epilep|malabsor|migraine|migräne|hypertension|bluthochdruck|pregnan|schwanger|^(crohns?|ibs|gout|gicht|reizdarm|histamin)$`)
	// compound is a German word that says what the illness is of too.
	compound = regexp.MustCompile(`^\pL{3,}(allergi|intoleran|unverträglich|krank)`)
)

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// isHealth reports whether w is about someone's health. Allergens are a
// matter of the food.
func isHealth(w string) bool { return health.MatchString(w) && !strings.Contains(w, "allergen") }

// plainFood reports whether words, from the name of food, say nothing about
// the member.
func plainFood(words []string) bool {
	return !slices.ContainsFunc(words, func(w string) bool {
		free := (w == "free" || strings.HasSuffix(w, "frei") || strings.HasSuffix(w, "freie")) && !slices.Contains(words, "range")
		return personal[w] || free || isHealth(w)
	})
}

type privateWord struct {
	text string
	// part is the value, or the clause, that the word is in.
	part int
}

// RepeatsPrivate returns those of values, the texts of one call, that
// repeat instructions. What message, written by the member, says too is
// theirs to share and does not count.
func RepeatsPrivate(instructions, message string, values []WrittenText) []string {
	var own, in []privateWord
	clause := 0
	size := map[int]int{} // words per clause
	for _, c := range strings.FieldsFunc(instructions, func(r rune) bool { return strings.ContainsRune(".,;:!?()\n", r) }) {
		for _, w := range plainWords(c) {
			if conjunctions[w] {
				clause++
			}
			own = append(own, privateWord{w, clause})
			size[clause]++
			if conjunctions[w] {
				clause++
			}
		}
		clause++
	}
	byValue := make([][]string, len(values))
	for i, v := range values {
		byValue[i] = plainWords(v.Text)
		for _, w := range byValue[i] {
			in = append(in, privateWord{w, i})
		}
	}
	said := " " + strings.Join(plainWords(message), " ") + " "
	allowed := func(words []string) bool { return strings.Contains(said, " "+strings.Join(words, " ")+" ") }

	hit := map[int]bool{}
	for i := range in {
		for j := range own {
			row, food := sharedRow(in[i:], own[j:]), true
			n := len(row)
			if n == 0 {
				continue
			}
			mark := func(n int) {
				for k := range n {
					hit[in[i+k].part] = true
				}
			}
			if about := healthRow(row); about > 0 && !allowed(row[:about]) {
				mark(about)
			}
			for k := range row {
				food = food && values[in[i+k].part].Food
			}
			short := n == 3 && own[j].part == own[j+2].part && size[own[j].part] <= n+1
			if (n >= privateRun || short) && !allowed(row) && (!food || !plainFood(row)) {
				mark(n)
			}
		}
	}
	for _, s := range strings.FieldsFunc(instructions, func(r rune) bool { return strings.ContainsRune(".;!?\n", r) }) {
		words := plainWords(s)
		if len(words) != 2 || allowed(words) {
			continue
		}
		for i, v := range values {
			if slices.Equal(byValue[i], words) && (!v.Food || !plainFood(words)) {
				hit[i] = true
			}
		}
	}
	var out []string
	for i, v := range values {
		if hit[i] {
			out = append(out, v.Text)
		}
	}
	return out
}

// sharedRow returns the words that in and own both start with. It ends
// before it would go across both values and clauses.
func sharedRow(in, own []privateWord) []string {
	var row []string
	for k := range min(len(in), len(own)) {
		if in[k].text != own[k].text || in[k].part != in[0].part && own[k].part != own[0].part {
			break
		}
		row = append(row, in[k].text)
	}
	return row
}

// healthRow returns how many words at the start of row say something about
// someone's health: a compound, or a health word and the nearest one that is
// not glue, in either order. 0 is none; what comes later in a row starts one
// of its own.
func healthRow(row []string) int {
	if len(row) == 0 || glue[row[0]] {
		return 0
	}
	if isHealth(row[0]) && compound.MatchString(row[0]) {
		return 1
	}
	for k := 1; k < len(row); k++ {
		if glue[row[k]] {
			continue
		}
		if isHealth(row[0]) || isHealth(row[k]) {
			return k + 1
		}
		break
	}
	return 0
}

// plainWords returns the words of s without what a copy may change: case,
// spacing, punctuation and characters nobody sees.
func plainWords(s string) []string {
	s = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && Hidden(r) || r == '\'' || r == '’' {
			return -1 // "I'm" and "Im" are one word
		}
		return unicode.ToLower(r)
	}, norm.NFKC.String(s))
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) })
}

// Hidden reports whether r leaves nothing to see on a page: control and
// format characters, variation selectors, fillers and the empty Braille
// cell. Text can carry a message in them that a member does not see when
// they confirm it. Line ends and tabs count too.
func Hidden(r rune) bool {
	return r == '\u2800' || unicode.In(r, unicode.C, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}
