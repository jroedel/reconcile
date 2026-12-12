package muxer

import (
	"net/url"
	"strings"
	"testing"

	"github.com/jroedel/reconcile/foundation/sqldb"
)

// A check's image is the check: on its transaction's page it is the large
// picture above everything else, not a thumbnail among the receipts; a check
// with no image says so, and a person who may only read can still see it.
func TestACheckImageHeadsItsTransaction(t *testing.T) {
	t.Parallel()

	h, sent := newSite(t, sqldb.Infrastructure, nil)
	e := newEstate(t, h, sent)

	const file = "Date,Description,Amount,Balance,Check Number\n" +
		"2026-07-01,OPENING DEPOSIT,1000.00,1000.00,\n" +
		"2026-07-02,CHECK,-120.00,880.00,0001176\n" +
		"2026-07-09,Check 1177,-30.00,850.00,1177\n"

	preview := uploaded(t, e.owner, e.account, "july.csv", file)
	form := columns("import")
	form.Set("check", "Check Number")

	if rec := e.owner.post(preview, form); rec.Code != 303 {
		t.Fatalf("import: %d", rec.Code)
	}

	e.owner.receipts(e.account+"/checks", url.Values{"payee": {"Hilltop Plumbing"}}, [2]string{"1176.jpg", photoOf("front")})

	txs := transactionsOf(t, e.owner, e.account)

	with := e.owner.get(txs["CHECK"]).Body.String()
	for _, want := range []string{`class="check-figure"`, "/files/0/large", "Check 1176", "paid to Hilltop Plumbing", "Open the full image", "Take it off"} {
		if !strings.Contains(with, want) {
			t.Errorf("a check with its image lacks %q:\n%s", want, with)
		}
	}

	if strings.Index(with, `class="check-figure"`) > strings.Index(with, `id="paid-to"`) {
		t.Error("the image is below whom it was paid to")
	}

	if !strings.Contains(with, "No receipt besides the check") || strings.Contains(with, "No receipt yet.") {
		t.Error("a check whose only receipt is its image contradicts the list's count")
	}

	if strings.Contains(with, "has not been added yet") {
		t.Error("a check with its image says it has none")
	}

	// Without one, it says so, and shows no empty frame.
	without := e.owner.get(txs["Check 1177"]).Body.String()
	if !strings.Contains(without, "The image of this check has not been added yet.") || strings.Contains(without, "check-figure") {
		t.Errorf("a check with no image:\n%s", without)
	}

	// An accountant sees the image and cannot take it off.
	wantRedirect(t, e.owner.post(e.org+"/people", url.Values{"email": {"accountant@example.org"}, "role": {"accountant"}}), e.org+"?done=granted")

	reader := signUp(t, h, sent, "accountant@example.org")
	bare := reader.get(txs["Check 1177"]).Body.String()
	if !strings.Contains(bare, "The people who keep the books can add it.") {
		t.Errorf("a reader who cannot add the image is not told who can:\n%s", bare)
	}

	seen := reader.get(txs["CHECK"]).Body.String()
	if !strings.Contains(seen, `class="check-figure"`) || strings.Contains(seen, "Take it off") {
		t.Errorf("an accountant's view of a check:\n%s", seen)
	}
}
