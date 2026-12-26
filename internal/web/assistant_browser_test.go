package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/photos/photostest"
	"github.com/raphi011/mise/internal/store"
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
	const pending = `(() => { const s = JSON.parse(sessionStorage.getItem("mise.assistant")); return s.chats[s.chat].pending.id; })()`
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
	tb.do(`const s = JSON.parse(sessionStorage.getItem("mise.assistant")); s.chats[s.chat].draft = "newer"; sessionStorage.setItem("mise.assistant", JSON.stringify(s)); window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }))`)
	tb.want("the newer draft", jsText+` === "newer" && sessionStorage.getItem("mise.assistant").includes("newer")`)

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

const (
	jsLog     = `document.getElementById("assistant-log").innerText`
	jsReady   = `!document.getElementById("assistant-log").hasAttribute("data-loading")`
	jsNavChat = `document.querySelector(".nav a[href='/assistant']")`
)

// The Chat page: start, go on with, switch between and delete chats, with
// each chat's draft its own and the panel following along.
func TestBrowserChats(t *testing.T) {
	c := startChrome(t)
	_, model, anna, tb := assistantSite(t, c)
	createRecipe(t, anna, soup("Leek soup"))
	model.play(says("Rye."))

	// A chat started on the page gets its address without a reload.
	tb.open("/assistant")
	tb.want("no button here", `document.getElementById("assistant-open") === null`)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("Bread?")
	tb.key("Enter", "\r")
	tb.want("the answer", jsLog+`.includes("Rye.") && `+jsText+` === ""`)
	tb.want("its address", `location.pathname.startsWith("/assistant/chats/")`)
	tb.want("its title", `document.getElementById("page-title").textContent === "Bread?" && document.title === "Bread? · mise"`)
	tb.want("it in the list", `document.querySelector(".chats__link[aria-current]").innerText.includes("Bread?")`)
	tb.want("no introduction any more", `document.querySelector(".assistant__empty").offsetParent === null`)
	bread := tb.str(`location.pathname`)
	tb.open(bread)
	tb.want("the same after a reload", jsLog+`.includes("Rye.")`)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("half a thought")

	// The panel goes on with the chat that was open; New chat leaves it.
	tb.open("/recipes/leek-soup")
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("the same chat in the panel", jsReady+` && `+jsLog+`.includes("Rye.") && `+jsText+` === "half a thought"`)
	tb.want("the New chat button", `document.querySelector("[data-assistant-new]").offsetParent !== null`)
	tb.do(`document.querySelector("[data-assistant-new]").click()`)
	tb.want("an empty chat", jsLog+`.trim() === "" && `+jsText+` === ""`)
	model.play(says("Potatoes."))
	tb.say("Soup?")
	tb.key("Enter", "\r")
	tb.want("the answer in the panel", jsLog+`.includes("Potatoes.") && !`+jsLog+`.includes("Rye.")`)
	tb.open("/recipes")
	tb.want("still that chat", jsLog+`.includes("Potatoes.")`)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("salt")

	// Both on the page, each with its draft.
	tb.want("a link to the chat's page", `document.querySelector("[data-assistant-full]").getAttribute("href").startsWith("/assistant/chats/")`)
	soupChat := tb.str(`document.querySelector("[data-assistant-full]").getAttribute("href")`)
	tb.open(soupChat)
	tb.want("the soup chat", jsLog+`.includes("Potatoes.") && `+jsText+` === "salt"`)
	tb.want("two chats", `document.querySelectorAll(".chats__link").length === 2`)
	tb.open(bread)
	tb.want("the bread chat", jsLog+`.includes("Rye.") && `+jsText+` === "half a thought"`)

	// An answer here is announced there.
	hold, release := blocks()
	defer release()
	model.play(hold)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.key("Enter", "\r")
	tb.want("answering", `document.querySelector("#assistant-log[data-running]") !== null`)
	tb.open(soupChat)
	tb.want("where it is", `document.querySelector("#assistant-elsewhere a")?.getAttribute("href") === "`+bread+`"`)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.key("Enter", "\r")
	tb.want("refused, the draft kept", `document.getElementById("assistant-note").textContent.includes("another chat") && `+jsText+` === "salt" && !document.getElementById("assistant-text").readOnly`)
	release()
	tb.want("free again", `document.querySelector("#assistant-elsewhere a") === null`)

	// Deleting asks first.
	tb.do(`document.querySelector("#chat-actions a").click()`)
	tb.want("the question", `document.getElementById("chat-delete")?.open && document.getElementById("chat-delete").innerText.includes("Soup?")`)
	tb.do(`document.querySelector("#chat-delete button[type=button]").click()`)
	tb.want("kept", `document.getElementById("chat-delete") === null && `+jsLog+`.includes("Potatoes.")`)
	tb.do(`document.querySelector("#chat-actions a").click()`)
	tb.want("asked again", `document.getElementById("chat-delete")?.open`)
	tb.do(`document.querySelector("#chat-delete form").requestSubmit()`)
	tb.want("the list without it", `location.pathname === "/assistant" && document.querySelectorAll(".chats__link").length === 1`)
	tb.want("no trace of its draft", `!sessionStorage.getItem("mise.assistant").includes("salt")`)

	// A chat deleted elsewhere.
	tb.open(bread)
	tb.want("the bread chat", jsReady+` && `+jsLog+`.includes("Rye.")`)
	anna.post(bread+"/delete", nil).expect(t, "delete", 303)
	tb.want("told", `document.getElementById("assistant-log").hasAttribute("data-gone") && document.querySelector(".assistant__composer").offsetParent === null`)
	tb.open("/recipes")
	tb.want("an empty panel", jsReady+` && `+jsLog+`.trim() === ""`)

	// On a phone the list and a chat are pages of their own.
	model.play(says("Hi."))
	tb.width(375, 812)
	tb.open("/assistant")
	tb.want("only the list", `document.getElementById("assistant").offsetParent === null && document.querySelector(".chats").offsetParent !== null`)
	tb.want("the entry in the bar", jsNavChat+`.getAttribute("aria-current") === "page" && `+jsNavChat+`.scrollWidth <= `+jsNavChat+`.clientWidth`)
	tb.do(`document.querySelector(".chats__new").click()`)
	tb.want("a new chat", `location.pathname === "/assistant/new" && document.getElementById("assistant")?.offsetParent !== null && document.querySelector(".chats").offsetParent === null`)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("Hello")
	tb.key("Enter", "\r")
	tb.want("the answer on the phone", jsLog+`.includes("Hi.")`)
	tb.want("no sideways scrolling", `document.documentElement.scrollWidth <= 375`)
	tb.do(`document.querySelector(".back-link").click()`)
	tb.want("back at the list", `location.pathname === "/assistant" && document.querySelector(".chats__link").innerText.includes("Hello")`)
}

const (
	// jsOpener is what a screen reader hears of Chat in the bar.
	jsOpener = jsNavChat + `.textContent.trim().replace(/\s+/g, " ")`
	jsPanel  = `!document.getElementById("assistant-panel").hidden`
	// jsMeets are pairs of controls that float at the bottom of the window
	// and overlap, or reach out of it.
	jsMeets = `(() => {
		const floats = [...document.querySelectorAll("body *")].filter((el) => {
			const s = getComputedStyle(el);
			const r = el.getBoundingClientRect();
			return (s.position === "fixed" || (s.position === "sticky" && s.bottom !== "auto")) && s.display !== "none" && r.width > 1 && r.height > 1;
		}).map((el) => el.matches(".recipe-cta") ? el.firstElementChild : el);
		const out = floats.length === 0 ? ["nothing floats"] : [];
		floats.forEach((a, i) => {
			const p = a.getBoundingClientRect();
			if (p.right > innerWidth + 1 || p.bottom > innerHeight + 1) out.push(a.className + " leaves the window");
			for (const b of floats.slice(i + 1)) {
				const q = b.getBoundingClientRect();
				if (p.left < q.right - 1 && q.left < p.right - 1 && p.top < q.bottom - 1 && q.top < p.bottom - 1) out.push(a.className + " meets " + b.className);
			}
		});
		return out.join(", ");
	})()`
)

// tap clicks the middle of an element with the mouse.
func (tb *tab) tap(el string) {
	tb.t.Helper()
	var at struct{ X, Y float64 }
	tb.must(tb.eval(`const r = `+el+`.getBoundingClientRect(); return { X: r.x + r.width / 2, Y: r.y + r.height / 2 }`, &at))
	for _, typ := range []string{"mousePressed", "mouseReleased"} {
		tb.must(tb.c.send("Input.dispatchMouseEvent", map[string]any{"type": typ, "x": at.X, "y": at.Y, "button": "left", "clickCount": 1}, tb.session, nil))
	}
}

// On phones Chat in the bottom bar opens the panel; nothing floats for it.
func TestBrowserAssistantBar(t *testing.T) {
	c := startChrome(t)
	_, model, anna, tb := assistantSite(t, c)
	form := soup("Leek soup")
	for i := range 12 {
		form.Add("step", fmt.Sprintf("Stir %d times.", i+2))
		form.Add("step_timer", "")
	}
	createRecipe(t, anna, form)

	tb.width(375, 812)
	tb.open("/recipes/leek-soup")
	tb.want("no floating button", `document.getElementById("assistant-open").getClientRects().length === 0`)
	tb.do(`scrollTo(0, 300)`)
	tb.tap(jsNavChat)
	tb.want("the panel over the page", jsPanel+` && location.pathname === "/recipes/leek-soup" && `+jsFocus+` === "assistant-text"`)
	tb.want("the recipe as reference", jsChips+` === "@Leek soup"`)
	tb.want("all of the window", `(() => { const r = document.getElementById("assistant-panel").getBoundingClientRect(); return r.width === 375 && r.height === 812; })()`)
	tb.want("a way to all chats", `(() => { const a = document.querySelector(".assistant__all"); return a.getClientRects().length > 0 && a.getAttribute("href") === "/assistant"; })()`)

	// Closed while an answer comes in: back where it was, and Chat tells.
	hold, release := blocks()
	defer release()
	model.play(hold)
	tb.say("Hi")
	tb.tap(`document.querySelector("[data-assistant-send]")`)
	tb.want("answering", `document.querySelector("#assistant-log[data-running]") !== null`)
	tb.tap(`document.querySelector("[data-assistant-close]")`)
	tb.want("the page as it was", `!(`+jsPanel+`) && scrollY === 300 && !document.querySelector(".shell").inert && document.activeElement === `+jsNavChat)
	tb.want("still working", jsOpener+` === "Chat Working on it"`)
	release()
	tb.want("a new answer", jsOpener+` === "Chat The assistant has answered"`)
	tb.key("Escape", "") // nothing to close
	tb.tap(jsNavChat)
	tb.want("the answer", jsPanel+` && `+jsLog+`.includes("At last.") && `+jsOpener+` === "Chat"`)
	tb.tap(`document.querySelector(".assistant__all")`)
	tb.want("the list of chats", `location.pathname === "/assistant" && document.querySelectorAll(".chats__link").length === 1`)
	tb.want("a plain link there", jsNavChat+`.getAttribute("role") === null`)

	// With a modifier it stays a link, as it is beside the rail.
	tb.open("/recipes/leek-soup")
	const left = `(() => {
		let left;
		addEventListener("click", (e) => { left = !e.defaultPrevented; e.preventDefault(); }, { once: true });
		` + jsNavChat + `.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, KEY: true }));
		return left;
	})()`
	for _, key := range []string{"ctrlKey", "metaKey", "shiftKey"} {
		tb.want("a link with "+key, strings.Replace(left, "KEY", key, 1)+` && !(`+jsPanel+`)`)
	}
	tb.width(850, 812)
	tb.want("a plain link in the rail", jsNavChat+`.getAttribute("role") === null && `+strings.Replace(left, "KEY", "bubbles", 1))

	// Cook mode has no bar: the button is in its header.
	for _, w := range []int{375, 850} {
		tb.width(w, 812)
		tb.open("/recipes/leek-soup/cook")
		tb.tap(`document.querySelector(".cook__head #assistant-open")`)
		tb.want("the panel in cook mode", jsPanel+` && `+jsChips+` === "@Leek soup"`)
		tb.want("timers announced", `document.querySelector("[data-cook-announce]").closest("[inert]") === null`)
		tb.want("the step out of reach on phones only", fmt.Sprintf(`document.querySelector(".cook__step").inert === %v`, w < 768))
		tb.open("/recipes/leek-soup") // not a reload, which keeps it on phones
		tb.open("/recipes/leek-soup/cook")
		tb.want("closed at the start", `!(`+jsPanel+`)`)
	}

	// Without JavaScript.
	tb.width(375, 812)
	tb.must(c.send("Emulation.setScriptExecutionDisabled", map[string]any{"value": true}, tb.session, nil))
	tb.must(c.send("Page.navigate", map[string]any{"url": tb.st.URL + "/recipes/leek-soup"}, tb.session, nil))
	tb.want("the page without scripts", `document.readyState === "complete" && location.pathname === "/recipes/leek-soup" && window.mise === undefined`)
	tb.tap(jsNavChat)
	tb.want("the Chat page", `location.pathname === "/assistant" && document.querySelector(".chats") !== null`)
}

// Nothing that floats at the bottom covers another such thing, or the end
// of the page.
func TestBrowserFloating(t *testing.T) {
	c := startChrome(t)
	_, _, anna, tb := assistantSite(t, c)
	form := soup("Leek soup")
	for i := range 12 {
		form.Add("step", fmt.Sprintf("Stir %d times.", i+2))
		form.Add("step_timer", "")
	}
	createRecipe(t, anna, form)
	list := "/groceries/lists/" + firstList(t, anna)
	for _, name := range strings.Fields("milk eggs bread butter rice pasta salt pepper apples pears leeks onions garlic cream cheese beans") {
		anna.post(list+"/entries", map[string][]string{"text": {name}}).expect(t, "add", 303)
	}
	for _, w := range []int{375, 768, 850, 1280} {
		tb.width(w, 812)
		for path, last := range map[string]string{
			"/recipes/leek-soup": `document.querySelector(".recipe-cta").previousElementSibling`,
			list:                 `[...document.querySelectorAll("[data-entry]")].at(-1)`,
			"/plan":              `document.querySelector(".plan")`,
		} {
			tb.open(path)
			for _, at := range []string{"top", "end"} {
				if at == "end" {
					tb.do(`scrollTo(0, document.documentElement.scrollHeight)`)
				}
				if got := tb.str(jsMeets); got != "" {
					t.Errorf("%s at %d px, %s: %s", path, w, at, got)
				}
			}
			covered := tb.str(`(() => {
				const end = ` + last + `.getBoundingClientRect();
				return [...document.querySelectorAll(".nav, .add-bar, .recipe-cta .btn, .assistant__open")]
					.filter((el) => { const r = el.getBoundingClientRect(); return r.height > 0 && r.left < end.right - 1 && r.right > end.left + 1 && r.top < end.bottom - 1 && r.bottom > end.top + 1; })
					.map((el) => el.className).join(", ");
			})()`)
			if covered != "" {
				t.Errorf("%s at %d px: the end is under %s", path, w, covered)
			}
		}
	}
}

// Older messages come in above without moving what is on screen, and stay
// when the conversation goes on.
func TestBrowserChatOlder(t *testing.T) {
	c := startChrome(t)
	st, model, _, tb := assistantSite(t, c)
	tb.open("/assistant")
	model.play(says("ok"))
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("m-0.")
	tb.key("Enter", "\r")
	tb.want("the first message", `location.pathname.startsWith("/assistant/chats/") && `+jsLog+`.includes("ok")`)
	chat := tb.str(`location.pathname`)
	at := time.Now().Add(-time.Hour)
	if err := st.db.System().Tx(t.Context(), func(ctx context.Context, q store.Querier) error {
		_, err := q.Exec(ctx, `UPDATE assistant_turns SET created_at = ?`, store.T(at))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < 30; i++ {
		now := store.T(at.Add(time.Duration(i) * time.Second))
		if err := st.db.System().Tx(t.Context(), func(ctx context.Context, q store.Querier) error {
			_, err := q.Exec(ctx, `INSERT INTO assistant_turns (id, household_id, user_id, conversation_id, text, refs, status, reply, steps, actions, input_tokens, output_tokens, created_at, updated_at, finished_at)
				SELECT ?, household_id, user_id, id, ?, '[]', 'done', 'ok', '[]', '[]', 0, 0, ?, ?, ? FROM assistant_conversations`,
				store.NewID(), fmt.Sprintf("m-%d.", i), now, now, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	const all = `document.getElementById("assistant").innerText`
	tb.open(chat)
	tb.want("the newest", jsLog+`.includes("m-29.") && !`+all+`.includes("m-9.")`)
	tb.want("at the end", `scrollY > 100`)
	tb.do(`document.querySelector("[data-assistant-older]").scrollIntoView(); window.was = document.querySelector("[data-turn]"); window.top_ = was.getBoundingClientRect().top; document.querySelector("[data-assistant-older]").click()`)
	tb.want("the older ones", all+`.includes("m-0.") && document.querySelector("[data-assistant-older]") === null`)
	tb.want("in the same place", `Math.abs(was.getBoundingClientRect().top - top_) < 60 && document.querySelector("[data-turn]") !== was`)

	model.play(says("More."))
	st.CloseClientConnections() // the stream starts over
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("go on")
	tb.key("Enter", "\r")
	tb.want("everything still there", `/m-0\.[^]*m-9\.[^]*m-10\.[^]*m-29\.[^]*go on[^]*More\./.test(`+all+`) && `+all+`.split("m-10.").length === 2`)
}

// Photos can be tapped in the panel and on the page, also after a reload.
func TestBrowserAssistantPhotos(t *testing.T) {
	c := startChrome(t)
	st, model, anna, tb := assistantSite(t, c)
	st.mise.photos = photostest.New(t).Service(nil)
	leek := createRecipe(t, anna, soup("Leek soup"))
	const grid = `document.querySelectorAll(".turn-photos__grid img")`
	const shown = `[...` + grid + `].filter((i) => i.naturalWidth > 0).length`
	pick := func(n int) {
		tb.do(fmt.Sprintf(`document.querySelector('[name=photo][value="0/wikimedia-%d"]').click()`, n))
	}

	tb.open("/recipes/leek-soup")
	tb.do(`document.getElementById("assistant-open").click()`)
	model.play(calls("search_photos", with(obj{"recipe_id": leek, "query": "leek soup"})), says("Tap one."))
	tb.say("A photo, please")
	tb.key("Enter", "\r")
	tb.want("the answer", jsLog+`.includes("Tap one.")`)
	tb.want("photos", grid+`.length === 6`)
	tb.do(`document.querySelector(".turn-photos__grid").scrollIntoView()`)
	tb.want("loaded through mise", shown+` > 0 && [...`+grid+`].every((i) => new URL(i.src).origin === location.origin)`)
	tb.want("nothing sideways", `document.querySelector("[data-assistant-scroll]").scrollWidth <= document.querySelector("[data-assistant-scroll]").clientWidth`)
	pick(1)
	tb.want("the choice", jsLog+`.includes("Photo set")`)
	tb.want("the photo on the page behind", `document.querySelector(".photo-credit")?.innerText.includes("Cook & Co 1")`)

	// The same on the Chat page, on a phone.
	tb.width(375, 812)
	tb.do(`location.href = document.querySelector("[data-assistant-full]").href`)
	tb.want("the page", `location.pathname.startsWith("/assistant/chats/") && `+jsLog+`.includes("Photo set")`)
	tb.do(`document.querySelector(".turn-photos__more > summary").click()`)
	tb.want("the warning", `document.querySelector(".turn-photos__hint--replaces").offsetParent !== null`)
	tb.want("no sideways scrolling", `document.documentElement.scrollWidth <= 375`)
	pick(3)
	tb.want("the other photo", `document.querySelector(".turn-photos__chosen").innerText.includes("Cook & Co 3")`)
	tb.open("/recipes/leek-soup")
	tb.want("its credit", `document.querySelector(".photo-credit").innerText.includes("Cook & Co 3")`)
}

// A chat deleted elsewhere leaves its draft in a new chat and says so. A
// copied tab starts chats of its own.
func TestBrowserChatGone(t *testing.T) {
	c := startChrome(t)
	_, model, anna, tb := assistantSite(t, c)
	createRecipe(t, anna, soup("Leek soup"))
	ask := func(tb *tab, text, answer string) {
		t.Helper()
		model.play(says(answer))
		tb.do(`document.getElementById("assistant-text").focus()`)
		tb.say(text)
		tb.key("Enter", "\r")
		tb.want(answer, jsLog+`.includes("`+answer+`")`)
	}
	const chat = `document.getElementById("assistant-form").elements.chat.value`
	tb.open("/recipes/leek-soup")
	tb.do(`document.getElementById("assistant-open").click()`)
	ask(tb, "One", "First.")
	tb.do(`document.querySelector("[data-assistant-new]").click()`)
	ask(tb, "Two", "Second.")
	second := tb.str(chat)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("half a thought")
	anna.post("/assistant/chats/"+second+"/delete", nil).expect(t, "delete", 303)
	tb.want("the notice", `document.getElementById("assistant-note").innerText.includes("This chat was deleted.")`)
	tb.want("the draft in an empty chat", jsText+` === "half a thought" && `+jsLog+`.trim() === "" && `+chat+` !== "`+second+`"`)
	model.play(says("Third."))
	tb.key("Enter", "\r")
	tb.want("the answer there", jsLog+`.includes("Third.") && !`+jsLog+`.includes("First.")`)

	// "New chat" in this tab, then a copy of the tab.
	tb.do(`document.querySelector("[data-assistant-new]").click()`)
	tb.want("empty", jsLog+`.trim() === ""`)
	unsent := tb.str(chat)
	stored := tb.str(`(dispatchEvent(new Event("pagehide")), sessionStorage.getItem("mise.assistant"))`)
	if !strings.Contains(stored, unsent) {
		t.Fatalf("the tab does not keep %s: %s", unsent, stored)
	}
	ask(tb, "Four", "Fourth.")
	copied := tb.tab()
	copied.width(1200, 800)
	copied.open("/healthz")
	copied.do(`sessionStorage.setItem("mise.assistant", ` + strconv.Quote(stored) + `)`)
	copied.open("/recipes/leek-soup")
	copied.want("the panel", jsReady)
	copied.do(`document.querySelector("[data-assistant-new]").click()`)
	copied.want("a chat of its own", chat+` !== "`+unsent+`" && `+jsLog+`.trim() === ""`)
	ask(copied, "Five", "Fifth.")
	tb.want("the first tab stays", `!`+jsLog+`.includes("Fifth.")`)
}
