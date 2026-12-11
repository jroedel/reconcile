package muxer

import (
	"net/url"
	"strings"
	"testing"

	"github.com/jroedel/reconcile/foundation/sqldb"
)

// What somebody invited to look at the books meets first: the front page,
// not their account settings, which says what the site is for and gives the
// three things an accountant came to do, and none of the bookkeeper's
// buttons. Everything invented.
func TestTheAccountantsFirstPage(t *testing.T) {
	t.Parallel()

	h, sent := newSite(t, sqldb.Infrastructure, nil)
	e := newEstate(t, h, sent)

	wantRedirect(t, e.owner.post(e.org+"/people", url.Values{"email": {"accountant@example.org"}, "role": {"accountant"}}), e.org+"?done=granted")
	wantRedirect(t, e.owner.post(e.org+"/people", url.Values{"email": {"viewer@example.org"}, "role": {"viewer"}}), e.org+"?done=granted")

	// signUp checks the first sign-in lands on the front page.
	them := signUp(t, h, sent, "accountant@example.org")

	welcome := them.get("/?welcome=1").Body.String()
	for _, want := range []string{
		"Welcome", "What this site is for", "Talk in one place.", "Plan between the accountant",
		"four kinds of money", "pass-through is money held for somebody else", "does not replace accounting software",
		"St. Joseph Parish", "You can read everything here and ask questions.",
		`href="` + e.org + `/accountant?context=needed"`, `href="` + e.org + `/accountant?context=questions"`, `href="` + e.org + `/accountant?context=added"`,
		"Go to your account",
	} {
		if !strings.Contains(welcome, want) {
			t.Errorf("her welcome lacks %q:\n%s", want, welcome)
		}
	}

	// None of the bookkeeper's buttons, here or on any later visit; the
	// full text is for the first visit and /about, one line and a link after.
	later := them.get("/").Body.String()
	for _, page := range []string{welcome, later} {
		for _, not := range []string{`href="/imports"`, `href="/checks"`, "Add receipts", `href="/accounts/new"`, `href="/projects/new"`} {
			if strings.Contains(page, not) {
				t.Errorf("an accountant is offered %q:\n%s", not, page)
			}
		}
	}

	if strings.Contains(later, "Talk in one place.") || !strings.Contains(later, `href="/about"`) {
		t.Errorf("a later visit:\n%s", later)
	}

	// The owner keeps everything.
	own := e.owner.get("/").Body.String()
	for _, want := range []string{`href="/imports"`, `href="/checks"`, `href="/accounts/new"`} {
		if !strings.Contains(own, want) {
			t.Errorf("the owner lacks %q:\n%s", want, own)
		}
	}

	// Somebody who may only read is not told they may ask.
	wantBody(t, signUp(t, h, sent, "viewer@example.org").get("/"), "You can read everything here. Only the people who keep the books can change it.")

	// The same words for a stranger, on the front page and /about.
	stranger := newBrowser(t, h)
	wantBody(t, stranger.get("/about"), "What this site is for", "Talk in one place.", "does not replace accounting software", `href="/sign-in"`)
	wantBody(t, stranger.get("/"), "Talk in one place.", "four kinds of money")
}
