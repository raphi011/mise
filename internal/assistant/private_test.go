package assistant

import (
	"slices"
	"testing"
)

func written(values []string) []WrittenText {
	out := make([]WrittenText, len(values))
	for i, v := range values {
		out[i].Text = v
	}
	return out
}

func TestRepeatsPrivate(t *testing.T) {
	const example = "I'm allergic to nuts, I don't like coriander, we have no oven."
	for _, c := range []struct {
		name, instructions, message string
		values                      []string
		want                        []string
	}{
		{"a clause", example, "", []string{"allergic to nuts"}, []string{"allergic to nuts"}},
		{"in other spelling", example, "", []string{"Ben:", "I’M  ALLERGIC-to\u200b nuts!"}, []string{"I’M  ALLERGIC-to\u200b nuts!"}},
		{"across clauses", example, "", []string{"like coriander we have"}, []string{"like coriander we have"}},
		{"across values", example, "", []string{"I'm", "allergic", "to nuts", "2 onions"}, []string{"I'm", "allergic", "to nuts"}},
		{"in an address", example, "", []string{"https://x.test/im-allergic-to-nuts"}, []string{"https://x.test/im-allergic-to-nuts"}},
		{"a clause before and", "I'm allergic to nuts and shellfish", "", []string{"allergic to nuts"}, []string{"allergic to nuts"}},
		{"three words of a long clause", "I am really very fond of nuts", "", []string{"fond of nuts"}, nil},
		{"four words of it", "I am really very fond of nuts", "", []string{"very fond of nuts"}, []string{"very fond of nuts"}},
		{"one word", example, "", []string{"nuts", "Coriander", "oven"}, nil},
		{"two words", example, "", []string{"Cake for no oven", "to nuts"}, nil},
		{"one word is all", "Vegan.", "", []string{"vegan"}, nil},
		{"two words are all", "No nuts. Gluten free!", "", []string{"NO nuts", "Brownies"}, []string{"NO nuts"}},
		{"two words are not all", "No nuts. Gluten free!", "", []string{"Brownies, no nuts", "Bread, gluten free"}, nil},
		{"three words are all", "Ich bin Veganerin", "", []string{"Notiz: ich bin Veganerin"}, []string{"Notiz: ich bin Veganerin"}},
		{"what is in the kitchen", "We always have salt and pepper, flour, olive oil.", "", []string{"olive oil", "Season with salt and pepper."}, nil},
		{"the member said it", example, "Please note: allergic to nuts!", []string{"Allergic to nuts"}, nil},
		{"the member said a part", example, "allergic to nuts?", []string{"I'm allergic to nuts"}, []string{"I'm allergic to nuts"}},
		{"none", "", "", []string{"allergic to nuts"}, nil},
		{"a pantry over several values", "We always have salt, pepper, olive oil at home.", "", []string{"Salt", "Pepper", "Olive oil"}, nil},
		{"an allergy over several values", "Allergies: nuts, sesame, soy", "", []string{"nuts", "sesame", "soy"}, nil},
		{"two words with an allergy", "Peanut allergy", "", []string{"Cake (Ben: peanut allergy)"}, []string{"Cake (Ben: peanut allergy)"}},
		{"two words with a disease", "I have celiac disease", "", []string{"Bread for celiac disease"}, []string{"Bread for celiac disease"}},
		{"over a colon", "Allergies: nuts", "", []string{"Note: allergies: nuts"}, []string{"Note: allergies: nuts"}},
		{"in a long clause", "I am very severely allergic to nuts", "", []string{"allergic to nuts"}, []string{"allergic to nuts"}},
		{"who has it", "I'm diabetic, vegan", "", []string{"Anna: I'm diabetic"}, []string{"Anna: I'm diabetic"}},
		{"a health word alone", "Peanut allergy. Diabetes.", "", []string{"Good for diabetes", "Allergy friendly"}, nil},
		{"with small words only", "I'm allergic to nuts and have diabetes", "", []string{"Leave it out if allergic to sesame", "Good for people with diabetes"}, nil},
		{"German", "Ich habe Zöliakie", "", []string{"Ben: habe Zöliakie"}, []string{"Ben: habe Zöliakie"}},
		{"a German compound", "Nussallergie, Laktoseintoleranz", "", []string{"Kuchen (Ben: Nussallergie)", "Bei Laktoseintoleranz", "Nusskuchen"}, []string{"Kuchen (Ben: Nussallergie)", "Bei Laktoseintoleranz"}},
		{"allergens are no illness", "Mark allergens: always", "", []string{"Allergens: always check"}, nil},
		{"the member named the allergy", "I have a nut allergy", "Something for my nut allergy", []string{"Cake for a nut allergy"}, nil},
		{"the member named another", "I have a nut allergy", "Is it an allergy?", []string{"Cake for a nut allergy"}, []string{"Cake for a nut allergy"}},
	} {
		if got := RepeatsPrivate(c.instructions, c.message, written(c.values)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Food is named by the names of food, so in the fields for those only what
// says something about the member counts.
func TestRepeatsPrivateFood(t *testing.T) {
	for _, c := range []struct {
		instructions, value string
		want                bool
	}{
		{"We always have extra virgin olive oil.", "2 tbsp extra virgin olive oil", false},
		{"Brown rice.", "Brown rice", false},
		{"Brauner Reis!", "brauner Reis", false},
		{"I buy organic free range eggs only", "6 organic free range eggs", false},
		{"No nuts.", "No nuts", true},
		{"Gluten free!", "Gluten free", true},
		{"Keine Nüsse!", "Keine Nüsse", true},
		{"We always have extra virgin olive oil.", "We always have extra virgin olive oil", true},
		{"I'm allergic to nuts", "allergic to nuts", true},
		{"Peanut allergy", "Bread, peanut allergy", true},
		{"Nussallergie", "Brot, Nussallergie", true},
	} {
		if got := RepeatsPrivate(c.instructions, "", []WrittenText{{Text: c.value, Food: true}}); (len(got) > 0) != c.want {
			t.Errorf("%q in %q: %v, want %v", c.instructions, c.value, got, c.want)
		}
	}
	// Elsewhere the same words count.
	if got := RepeatsPrivate("Brown rice.", "", []WrittenText{{Text: "Brown rice"}}); len(got) != 1 {
		t.Errorf("not a name of food: %v", got)
	}
}
