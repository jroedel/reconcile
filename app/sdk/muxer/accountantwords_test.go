package muxer

import (
	"net/url"
	"strings"
	"testing"
)

// The accountant's lists say whose job each is and what their words mean,
// and a transaction opened from them leads back to them.
func TestTheAccountantsListsExplainThemselves(t *testing.T) {
	t.Parallel()

	e, txs, _, signUpAs := sorted(t)
	accountant := e.org + "/accountant"

	wantRedirect(t, e.owner.post(e.org+"/categories", url.Values{"name": {"Diocesan collection"}, "kind": {"passthrough"}}), e.org+"/categories?done=added")

	coffee := txs["COFFEE CART"]
	choices := options(e.owner.get(coffee).Body.String())

	wantRedirect(t, e.owner.post(coffee, url.Values{"action": {"save"}, "amount-0": {""}, "category-0": {choices["Diocesan collection"]}, "project-0": {""}, "memo-0": {""}}),
		e.account+"/transactions?month=2026-07&done=sorted")

	wantRedirect(t, e.owner.post(e.org+"/people", url.Values{"email": {"accountant@example.org"}, "role": {"accountant"}}), e.org+"?done=granted")
	them := signUpAs("accountant@example.org")

	list := them.get(accountant + "?context=needed").Body.String()
	for _, want := range []string{
		"The people who keep the books add context.", "What these words mean", "Money held for somebody else", "Nobody has chosen a category for it yet.", `href="/about#kinds"`,
	} {
		if !strings.Contains(list, want) {
			t.Errorf("the list lacks %q:\n%s", want, list)
		}
	}

	// A row opens its transaction with the way back to this list.
	if !strings.Contains(list, `href="`+coffee+`?back=`) {
		t.Fatalf("a row carries no way back:\n%s", list)
	}

	for _, row := range strings.Split(list, `href="`+coffee) {
		if !strings.HasPrefix(row, "?back=") {
			continue
		}

		target, _, _ := strings.Cut(row, `"`)
		target = strings.ReplaceAll(target, "&amp;", "&")
		wantBody(t, them.get(coffee+target), "Back to the lists for the accountant", "How it is sorted")

		return
	}

	t.Error("no row to follow")
}
