package muxer

import "testing"

// A list of transactions is built to stack on a phone: its cells name their
// place for the stylesheet, and the two that lose a column say what they are,
// so the amount is never what a sideways scroll hides.
func TestTransactionRowsStackOnAPhone(t *testing.T) {
	t.Parallel()

	e, _, _, _ := sorted(t)

	for _, path := range []string{e.account + "/transactions", e.org + "/transactions"} {
		wantBody(t, e.owner.get(path), `class="ledger stack"`, `class="c-date"`, `class="c-desc"`, `data-label="For"`, `class="money c-amount out"`)
	}

	// With more than one account in the list, the account says its name too.
	wantBody(t, e.owner.get(e.org+"/transactions"), `data-label="Account"`)
}
