package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// jsPhotos picks n photos made on the spot, with the file input or by
// pasting them.
const (
	jsPhotos = `const make = async (n) => {
		const data = new DataTransfer();
		for (let i = 0; i < n; i++) {
			const c = document.createElement("canvas");
			c.width = 2400; c.height = 1200;
			const g = c.getContext("2d");
			g.fillStyle = "hsl(" + 90 * i + " 60% 50%)"; g.fillRect(0, 0, 2400, 1200);
			data.items.add(new File([await new Promise((d) => c.toBlob(d, "image/png"))], "p.png", { type: "image/png" }));
		}
		return data;
	};
	const files = document.getElementById("assistant-files");
	const pick = async (n) => { files.files = (await make(n)).files; files.dispatchEvent(new Event("change")); };
	const paste = async (n, text) => {
		const data = await make(n);
		if (text) data.setData("text/plain", text);
		document.getElementById("assistant-text").dispatchEvent(new ClipboardEvent("paste", { clipboardData: data, bubbles: true, cancelable: true }));
	};
	`
	jsThumbs  = `[...document.querySelectorAll(".photo-chip__img")].filter((i) => i.naturalWidth > 0).length`
	jsNote    = `document.getElementById("assistant-note").textContent.trim()`
	jsCanSend = `!document.querySelector("[data-assistant-send]").disabled`
)

func TestBrowserAttachments(t *testing.T) {
	c := startChrome(t)
	st, model, anna, tb := assistantSite(t, c)
	createRecipe(t, anna, soup("Leek soup"))
	tb.width(375, 812)
	tb.open("/recipes/leek-soup")
	tb.tap(jsNavChat)
	tb.want("the button, not the file field", `document.querySelector("[data-assistant-attach]").offsetParent !== null && document.getElementById("assistant-files").offsetParent === null`)
	tb.want("no hint yet", `document.querySelector(".assistant__attached").offsetParent === null`)
	tb.want("nothing to send", `!(`+jsCanSend+`)`)

	// Nothing is sent before the photo is there.
	hold := make(chan struct{})
	st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
		if r.Method == http.MethodPost && r.URL.Path == "/assistant/photos" {
			<-hold
		}
		mise.ServeHTTP(w, r)
	})
	tb.do(`(async () => { ` + jsPhotos + ` await pick(2); })()`)
	tb.want("on their way", `document.querySelectorAll(".photo-chip--busy").length === 2 && !(`+jsCanSend+`)`)
	tb.tap(`document.querySelectorAll(".photo-chip__remove")[1]`)
	tb.want("one taken off", `document.querySelectorAll(".photo-chip").length === 1`)
	close(hold)
	tb.want("a thumbnail", jsThumbs+` === 1 && `+jsCanSend)
	tb.want("where it goes", `document.querySelector(".assistant__attached").innerText.includes("AI provider")`)
	st.up()

	// It waits with the draft on the next page, where more can be pasted.
	tb.say("From this")
	tb.open("/recipes")
	tb.tap(jsNavChat)
	tb.want("still there", jsThumbs+` === 1 && `+jsText+` === "From this"`)
	tb.do(`(async () => { ` + jsPhotos + ` await paste(1, "words"); await paste(4); })()`)
	tb.want("four of five", jsThumbs+` === 4 && `+jsNote+`.includes("up to 4")`)
	tb.want("nothing sideways", `document.documentElement.scrollWidth <= 375 && document.querySelector(".assistant__composer").scrollWidth <= 375`)
	tb.tap(`document.querySelectorAll(".photo-chip__remove")[0]`)
	tb.want("three", `document.querySelectorAll(".photo-chip").length === 3`)

	model.play(says("Three greens."))
	tb.tap(`document.querySelector("[data-assistant-send]")`)
	tb.want("the answer", jsLog+`.includes("Three greens.")`)
	tb.want("an empty form", jsText+` === "" && document.querySelectorAll(".photo-chip").length === 0 && !(`+jsCanSend+`)`)
	tb.want("the photos in the chat", `[...document.querySelectorAll(".turn__photos img")].filter((i) => i.naturalWidth > 0).length === 3`)
	reqs := model.reqs
	if got := reqs[len(reqs)-1].Messages; len(got) != 1 || len(got[0].Images) != 3 {
		t.Errorf("the model got %d messages", len(got))
	}

	// Only a photo, and what is no photo.
	tb.do(`(async () => { ` + jsPhotos + ` await pick(1); })()`)
	tb.want("enough to send", jsThumbs+` === 1 && `+jsCanSend)
	tb.do(`const data = new DataTransfer(); data.items.add(new File(["hello"], "a.jpg", { type: "image/jpeg" })); const f = document.getElementById("assistant-files"); f.files = data.files; f.dispatchEvent(new Event("change"))`)
	tb.want("why not", jsNote+`.includes("JPEG, PNG or WebP") && document.querySelectorAll(".photo-chip").length === 1`)
	model.play(says("Red."))
	tb.tap(`document.querySelector("[data-assistant-send]")`)
	tb.want("the answer to it", jsLog+`.includes("Red.") && document.querySelectorAll(".turn__photos").length === 2`)
}

// On a phone the open panel is a step in the history.
func TestBrowserAssistantBack(t *testing.T) {
	c := startChrome(t)
	_, model, anna, tb := assistantSite(t, c)
	createRecipe(t, anna, soup("Leek soup"))
	const back = `history.back()`
	const at = `location.pathname === `
	const closed = `!(` + jsPanel + `)`

	tb.width(375, 812)
	tb.open("/plan")
	tb.open("/recipes/leek-soup")
	tb.tap(jsNavChat)
	tb.want("the panel", jsPanel)
	tb.do(back)
	tb.want("the page without it", closed+` && `+at+`"/recipes/leek-soup" && !document.querySelector(".shell").inert`)

	// The button leaves no step behind, not even tapped twice.
	tb.tap(jsNavChat)
	tb.want("the panel again", jsPanel)
	tb.do(`const b = document.querySelector("[data-assistant-close]"); b.click(); b.click()`)
	tb.want("closed", closed+` && `+at+`"/recipes/leek-soup"`)
	tb.do(back)
	tb.want("one step back is the page before, uncovered", at+`"/plan" && document.readyState === "complete" && `+closed)

	// A link in the panel leads on; back is the page, not the panel.
	model.play(says("See [Leek soup](mise:recipe/" + tb.str(`(await (await fetch("/assistant/refs?q=leek")).json())[0].value.split(":")[1]`) + ")."))
	tb.tap(jsNavChat)
	tb.say("Which?")
	tb.tap(`document.querySelector("[data-assistant-send]")`)
	tb.want("a link", `document.querySelector(".turn__reply a") !== null`)
	tb.tap(`document.querySelector(".turn__reply a")`)
	tb.want("the recipe, uncovered", at+`"/recipes/leek-soup" && document.readyState === "complete" && `+closed)
	tb.do(back)
	tb.want("the plan, uncovered", at+`"/plan" && document.readyState === "complete" && `+closed)

	// A page that is loaded again, as after the camera, still has it; any
	// other does not.
	tb.tap(jsNavChat)
	tb.say("half")
	tb.do(`location.reload()`)
	tb.want("the panel after a reload", `document.readyState === "complete" && `+jsPanel+` && `+jsText+` === "half"`)
	tb.do(back)
	tb.want("closed after a reload", closed+` && `+at+`"/plan"`)
	tb.tap(jsNavChat)
	tb.want("open", jsPanel)
	tb.open("/recipes")
	tb.want("another page uncovered", closed)

	// Cook mode goes on.
	tb.open("/recipes/leek-soup/cook")
	tb.tap(`document.querySelector(".cook__head #assistant-open")`)
	tb.want("the panel in cook mode", jsPanel)
	tb.do(back)
	tb.want("still cooking", closed+` && `+at+`"/recipes/leek-soup/cook"`)
}

// On a wide screen the panel stays open between pages, also after cook
// mode, which starts without it.
func TestBrowserAssistantAfterCooking(t *testing.T) {
	c := startChrome(t)
	_, _, anna, tb := assistantSite(t, c)
	createRecipe(t, anna, soup("Leek soup"))
	const closed = `!(` + jsPanel + `)`
	tb.open("/recipes/leek-soup")
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("the panel", jsPanel)
	tb.open("/recipes/leek-soup/cook")
	tb.want("cooking without it", closed)
	tb.open("/recipes/leek-soup")
	tb.want("back as it was", jsPanel)

	// Closed while cooking is closed.
	tb.open("/recipes/leek-soup/cook")
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("opened while cooking", jsPanel)
	tb.do(`document.querySelector("[data-assistant-close]").click()`)
	tb.open("/recipes/leek-soup")
	tb.want("closed for good", closed)
	if strings.Contains(tb.str(`JSON.stringify(history.state)`), "assistantPanel") {
		t.Error("the panel took a step in the history of a wide screen")
	}
}

// A photo on its way to one chat does not hold up another.
func TestBrowserUploadElsewhere(t *testing.T) {
	c := startChrome(t)
	st, model, _, tb := assistantSite(t, c)
	tb.open("/recipes")
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("the stream", jsReady)
	model.play(says("Hi."))
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("hello")
	tb.key("Enter", "\r")
	tb.want("the answer", jsLog+`.includes("Hi.")`)

	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
		if r.Method == http.MethodPost && r.URL.Path == "/assistant/photos" {
			<-hold
		}
		mise.ServeHTTP(w, r)
	})
	tb.do(`(async () => { ` + jsPhotos + ` await pick(1); })()`)
	tb.want("on its way", `document.querySelectorAll(".photo-chip--busy").length === 1`)
	tb.do(`document.querySelector("[data-assistant-new]").click()`)
	tb.want("a new chat without it", `document.querySelectorAll(".photo-chip").length === 0 && !(`+jsCanSend+`)`)
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("meanwhile")
	tb.want("free to send", jsCanSend)
	release()
	tb.want("kept for its chat", `Object.values(JSON.parse(sessionStorage.getItem("mise.assistant")).chats).some((c) => c.photos.length === 1)`)
	tb.want("still free to send, without it", jsCanSend+` && document.querySelectorAll(".photo-chip").length === 0`)
}

// A photo added after the connection was lost is not part of the message
// that turns out to have arrived.
func TestBrowserPhotoAfterLoss(t *testing.T) {
	c := startChrome(t)
	st, model, _, tb := assistantSite(t, c)
	tb.open("/recipes")
	tb.do(`document.getElementById("assistant-open").click()`)
	tb.want("the stream", jsReady)
	tb.do(`(async () => { ` + jsPhotos + ` await pick(1); })()`)
	tb.want("a photo", jsThumbs+` === 1 && `+jsCanSend)

	// The message arrives, but neither its answer nor the chat does.
	arrived := false
	st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/assistant/messages":
			if !arrived {
				arrived = true
				mise.ServeHTTP(httptest.NewRecorder(), r)
			}
			panic(http.ErrAbortHandler)
		case !strings.HasPrefix(r.URL.Path, "/assistant/photos"):
			panic(http.ErrAbortHandler)
		}
		mise.ServeHTTP(w, r)
	})
	st.CloseClientConnections()
	model.play(says("Green."))
	tb.do(`document.getElementById("assistant-text").focus()`)
	tb.say("Which colour?")
	tb.key("Enter", "\r")
	tb.want("told that it is lost", `!document.getElementById("assistant-text").readOnly && `+jsNote+` !== "" && `+jsText+` === "Which colour?"`)
	first := tb.str(`document.querySelector(".photo-chip input").value`)
	tb.do(`(async () => { ` + jsPhotos + ` await pick(1); })()`)
	tb.want("another photo", jsThumbs+` === 2`)
	st.up()
	tb.open("/plan")
	tb.want("the answer after all", jsLog+`.includes("Green.")`)
	tb.want("the new photo is still there, the sent one is not", jsThumbs+` === 1 && document.querySelector(".photo-chip input").value !== "`+first+`"`)
	model.play(says("Green again."))
	tb.tap(`document.querySelector("[data-assistant-send]")`)
	tb.want("sent with the next message", jsLog+`.includes("Green again.") && document.querySelectorAll(".turn__photos").length === 2`)
}
