package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/raphi011/mise/internal/ai"
)

const (
	jsChips = `[...document.querySelectorAll(".ref-chip__name")].map((e) => e.textContent).join("|")`
	jsText  = `document.getElementById("assistant-text").value`
	jsFocus = `document.activeElement.id`
)

// say types into the assistant's field like the keyboard does.
func (tb *tab) say(text string) {
	tb.t.Helper()
	for _, r := range text {
		tb.key(string(r), string(r))
	}
}

// assistantSite is a site with the assistant on and a scripted model, and
// a wide tab of anna's.
func assistantSite(t *testing.T, c *chrome) (st *site, model *scriptModel, anna *browser, tb *tab) {
	t.Helper()
	st = newSite(t)
	model = &scriptModel{}
	cfg := st.mise.aiConfig
	cfg.Provider = func(ai.Connection) (ai.Model, error) { return model, nil }
	st.mise.ai = ai.New(cfg)
	anna, _ = household(t, st.Server)
	d := c.device(t, st)
	d.signIn("anna", adminPassword)
	anna.post("/settings/ai", map[string][]string{"enabled": {"on"}, "allow_assistant": {"on"}, "provider": {"openai"},
		"endpoint": {"http://127.0.0.1:1/v1"}, "model": {"m"}}).expect(t, "settings", 303)
	tb = d.tab()
	tb.width(1200, 800)
	return st, model, anna, tb
}

func (m *scriptModel) asked() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.reqs)
}

func TestBrowserAssistant(t *testing.T) {
	c := startChrome(t)
	st, model, anna, tb := assistantSite(t, c)
	leek := createRecipe(t, anna, soup("Leek soup"))
	createRecipe(t, anna, soup("Dal"))

	tb.open("/recipes/leek-soup")
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("the field focused", jsFocus+` === "assistant-text"`)
	tb.want("the recipe as reference", jsChips+` === "@Leek soup"`)

	// Remove it, then pick another one with the keyboard.
	tb.do(`document.querySelector(".ref-chip__remove").click()`)
	tb.want("no reference", jsChips+` === ""`)
	tb.say("About @da")
	tb.want("a suggestion", `document.querySelector("#assistant-options [aria-selected=true]")?.innerText.includes("Dal")`)
	tb.key("Enter", "\r")
	tb.want("the picked reference", jsChips+` === "@Dal" && `+jsText+` === "About @Dal "`)

	// The answer goes on while the member moves to another page.
	hold, release := blocks()
	defer release()
	model.play(hold)
	tb.key("Enter", "\r")
	tb.want("the message in the log", `document.querySelector("#assistant-log[data-running]")?.innerText.includes("About @Dal")`)
	tb.want("an empty field", jsText+` === ""`)
	tb.open("/recipes")
	tb.want("the panel still open", `!document.getElementById("assistant-panel").hidden`)
	tb.want("the run on the next page", `document.querySelector("#assistant-log[data-running]") !== null`)
	release()
	tb.want("the answer", `!document.querySelector("#assistant-log[data-running]") && document.getElementById("assistant-log").innerText.includes("At last.")`)

	// The removed reference stays away in this tab; Escape gives the focus
	// back.
	tb.open("/recipes/leek-soup")
	tb.want("the panel with the log", `document.getElementById("assistant-log").innerText.includes("At last.")`)
	tb.want("still no reference", jsChips+` === ""`)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.key("Escape", "")
	tb.want("the panel closed", `document.getElementById("assistant-panel").hidden && `+jsFocus+` === "assistant-open"`)

	// Without a connection the draft stays and nothing can be sent.
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.say("later")
	st.down()
	tb.want("offline", jsBar+` !== ""`)
	asked := model.asked()
	tb.key("Enter", "\r")
	tb.want("the draft kept", jsText+` === "later" && `+jsBar+` !== ""`)
	st.up()
	tb.retry()
	tb.want("online", jsBar+` === ""`)
	tb.want("the draft still there", jsText+` === "later"`)
	time.Sleep(500 * time.Millisecond) // time for a message that must not come
	if n := st.count("POST /assistant/messages"); n != 1 || model.asked() != asked {
		t.Errorf("%d messages sent, model asked %d times more", n, model.asked()-asked)
	}

	// The recipe's page behind the panel follows a change of its servings,
	// but not once the viewer chose others.
	edit := func(servings string) {
		form := soup("Leek soup")
		form.Set("servings", servings)
		anna.post("/recipes/"+leek+"/edit", form).expect(t, "edit", 303)
	}
	const shown = `document.querySelector(".stepper__input").value`
	edit("6")
	tb.want("the new servings", shown+` === "6" && document.querySelector(".recipe").innerText.includes("400 g")`)
	tb.do(`document.querySelector(".stepper > :last-child").click()`)
	tb.want("the viewer's servings", shown+` === "7"`)
	edit("3")
	tb.want("still theirs", shown+` === "7" && document.querySelector(".recipe").innerText.includes("930 g")`)
}

const (
	jsOptions = `[...document.querySelectorAll("#assistant-options .suggest__name")].map((e) => e.textContent).join("|")`
	jsClear   = `(() => { const f = document.getElementById("assistant-text"); f.focus(); f.select(); document.execCommand("delete"); })()`
)

func TestBrowserAssistantMentions(t *testing.T) {
	c := startChrome(t)
	st, model, anna, tb := assistantSite(t, c)
	for _, name := range []string{"Dal", "Dal soup", "Danish buns", "Pie", "Pie"} {
		createRecipe(t, anna, soup(name))
	}
	tb.open("/recipes")
	tb.do(`document.getElementById("assistant-open").click()`)

	// Enter before the suggestions for what is typed now: it waits for them
	// rather than taking one for what was typed before.
	tb.say("@da")
	tb.want("suggestions", jsOptions+`.startsWith("Dal|Dal soup|")`)
	open := make(chan struct{})
	st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
		if r.URL.Path == "/assistant/refs" {
			<-open
		}
		mise.ServeHTTP(w, r)
	})
	tb.say("n")
	tb.key("Enter", "\r")
	tb.want("nothing taken yet", jsText+` === "@dan" && `+jsChips+` === ""`)
	close(open)
	tb.want("the one that fits", jsChips+` === "@Danish buns" && `+jsText+` === "@Danish buns "`)
	st.up()
	// Enter in plain text after an @ sends, once it is clear that nothing
	// fits.
	tb.do(jsClear)
	tb.want("no chip without its name", jsChips+` === ""`)
	model.play(says("Sure."))
	tb.say("me @nobody")
	tb.key("Enter", "\r")
	tb.want("sent", jsText+` === "" && document.getElementById("assistant-log").innerText.includes("Sure.")`)

	pick := func(text, name string) {
		t.Helper()
		tb.say(text)
		tb.want("suggestions for "+text, jsOptions+`.split("|")[0] === "`+name+`"`)
		tb.key("Enter", "\r")
	}
	// Names that start alike are each their own.
	pick("@dal", "Dal")
	pick("and @dal s", "Dal soup")
	tb.want("both", jsChips+` === "@Dal|@Dal soup" && `+jsText+` === "@Dal and @Dal soup "`)
	tb.do(`document.querySelectorAll(".ref-chip__remove")[0].click()`)
	tb.want("only Dal gone", jsChips+` === "@Dal soup" && `+jsText+` === "Dal and @Dal soup "`)
	tb.do(jsClear)
	pick("@dal", "Dal")
	pick("and @dal s", "Dal soup")
	tb.do(`document.querySelectorAll(".ref-chip__remove")[1].click()`)
	tb.want("only Dal soup gone", jsChips+` === "@Dal" && `+jsText+` === "@Dal and Dal soup "`)
	// Text before a name moves it along; breaking it takes the reference.
	tb.do(`const f = document.getElementById("assistant-text"); f.setSelectionRange(0, 0)`)
	tb.say("Is ")
	tb.want("still there", jsChips+` === "@Dal"`)
	tb.do(`const f = document.getElementById("assistant-text"); f.setSelectionRange(7, 7)`)
	tb.say("x")
	tb.want("broken", jsText+`.startsWith("Is @Dalx and") && `+jsChips+` === ""`)
	tb.do(jsClear)

	// Two recipes with the same name.
	pick("@pie", "Pie")
	tb.say("@pie")
	tb.want("both pies", jsOptions+` === "Pie|Pie"`)
	tb.key("ArrowDown", "")
	tb.key("Enter", "\r")
	tb.want("two references", jsChips+` === "@Pie|@Pie" && `+jsText+` === "@Pie @Pie "`)
	tb.do(`document.querySelectorAll(".ref-chip__remove")[1].click()`)
	tb.want("the second gone", jsChips+` === "@Pie" && `+jsText+` === "@Pie Pie "`)
	tb.do(jsClear)

	// Before a space the caret goes past it.
	tb.say(" please")
	tb.do(`const f = document.getElementById("assistant-text"); f.setSelectionRange(0, 0)`)
	pick("@dan", "Danish buns")
	tb.say("x")
	tb.want("the caret past the space", jsText+` === "@Danish buns xplease"`)

	// A suggestion never replaces what is typed.
	tb.do(`document.querySelector("[data-assistant-idea]").click()`)
	tb.want("appended", jsText+`.startsWith("@Danish buns xplease ") && `+jsText+`.length > 25 && `+jsChips+` === "@Danish buns"`)
}

func TestBrowserAssistantLost(t *testing.T) {
	c := startChrome(t)
	st, model, _, tb := assistantSite(t, c)
	tb.open("/recipes")
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("the stream", `!document.getElementById("assistant-log").hasAttribute("data-loading")`)

	// The answer to the message is lost, but the conversation shows it.
	lose := func(arrives bool) {
		st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			if r.Method == http.MethodPost && r.URL.Path == "/assistant/messages" {
				if arrives {
					mise.ServeHTTP(httptest.NewRecorder(), r)
				}
				panic(http.ErrAbortHandler)
			}
			mise.ServeHTTP(w, r)
		})
	}
	lose(true)
	model.play(says("Got it."))
	tb.say("first")
	tb.key("Enter", "\r")
	tb.want("taken", jsText+` === "" && !document.getElementById("assistant-text").readOnly && document.getElementById("assistant-log").innerText.includes("Got it.")`)

	// It never arrives: the member is told, and can go on soon.
	lose(false)
	tb.say("second")
	tb.key("Enter", "\r")
	tb.want("a note while trying", `document.getElementById("assistant-note").textContent.includes("Trying again")`)
	tb.want("unlocked", `!document.getElementById("assistant-text").readOnly`)
	tb.want("told", `document.getElementById("assistant-note").textContent.trim() !== "" && `+jsText+` === "second"`)
	const pending = `JSON.parse(sessionStorage.getItem("mise.assistant")).pending.id`
	id := tb.str(pending)

	// The same text is the same message, also after a reload.
	tb.open("/plan")
	tb.want("the draft", jsText+` === "second"`)
	tb.do(`document.getElementById("assistant-form").requestSubmit()`)
	tb.want("sent again", `document.getElementById("assistant-text").readOnly`)
	if got := tb.str(pending); got != id {
		t.Errorf("same text sent as %s, before as %s", got, id)
	}
	tb.want("unlocked again", `!document.getElementById("assistant-text").readOnly`)
	// An edited one is another.
	st.up()
	model.play(says("Got that too."))
	tb.do(`const f = document.getElementById("assistant-text"); f.focus(); f.setSelectionRange(6, 6)`)
	tb.say(" thought")
	tb.key("Enter", "\r")
	tb.want("the edited message", `document.getElementById("assistant-log").innerText.includes("second thought") && `+jsText+` === ""`)

	// The session ends: a way back, and the draft waits.
	st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
		if strings.HasPrefix(r.URL.Path, "/assistant") {
			r.Header.Del("Cookie")
		}
		mise.ServeHTTP(w, r)
	})
	tb.say("third")
	tb.key("Enter", "\r")
	tb.want("sign in", `document.querySelector("#assistant-note a")?.getAttribute("href") === "/signin?next=%2Fplan" && `+jsText+` === "third"`)
	st.up()
	tb.open("/recipes")
	tb.want("the draft after signing in", jsText+` === "third"`)

	// Back to a page the browser kept: what was written since stays.
	tb.do(`const f = document.getElementById("assistant-text"); sessionStorage.setItem("mise.assistant", JSON.stringify({ ...JSON.parse(sessionStorage.getItem("mise.assistant")), draft: "newer" })); window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }))`)
	tb.want("the newer draft", jsText+` === "newer" && JSON.parse(sessionStorage.getItem("mise.assistant")).draft === "newer"`)

	// Someone else in the same tab finds neither the draft nor the chat.
	tb.want("anna's chat", `document.getElementById("assistant-log").innerText.includes("Got it.")`)
	tb.signIn("ben", memberPassword)
	tb.open("/recipes")
	tb.want("closed and empty", `document.getElementById("assistant-panel").hidden && `+jsText+` === "" && !(sessionStorage.getItem("mise.assistant") ?? "").includes("newer")`)
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("their own conversation", `!document.getElementById("assistant-log").hasAttribute("data-loading") && document.getElementById("assistant-log").innerText === ""`)
	tb.signIn("anna", adminPassword)
	tb.open("/recipes")
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("anna's chat again, without the draft", `document.getElementById("assistant-log").innerText.includes("Got it.") && `+jsText+` === ""`)
}
