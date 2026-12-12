package receiptbus_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jroedel/reconcile/business/domain/receipt/receiptbus"
	"github.com/jroedel/reconcile/business/types"
)

// Documents sent with a check are ordinary receipts that wait tied to it,
// out of every list of receipts waiting, until the check is attached to a
// transaction: then they are on it too, and nothing remembers the tie.
func TestDocumentsTravelWithACheck(t *testing.T) {
	w := newWorld(t)
	acct := w.checking()

	file := func(name string) types.ID { return w.upload(w.owner, name, photo+name, receiptbus.Accept) }
	reading := receiptbus.CheckReading{Number: "1190", Amount: 1234, Payee: "Hilltop Plumbing", On: day(t, "2026-08-05")}

	sent, err := w.receipts.SendCheck(w.ctx, now, w.owner, acct, file("check.png"), reading)
	if err != nil {
		t.Fatal(err)
	}

	add := func(name string) receiptbus.Document {
		t.Helper()

		d, err := w.receipts.AddCheckDocument(w.ctx, now, w.owner, acct, "1190", file(name))
		if err != nil {
			t.Fatalf("adding %s: %v", name, err)
		}

		return d
	}

	invoice, quote := add("invoice.png"), add("quote.png")
	if invoice.Again || len(quote.Check.Documents) != 2 || quote.Check.Documents[0].ID != invoice.Document.ID {
		t.Fatalf("documents: %+v", quote.Check.Documents)
	}

	if !invoice.Document.Tied || invoice.Document.Waiting() || invoice.Document.Note != "Sent with check 1190" {
		t.Errorf("a tied document: %+v", invoice.Document)
	}

	// Out of what waits for a match, and out of the inbox's lists.
	waiting, err := w.receipts.Waiting(w.ctx, w.owner)
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range waiting {
		if r.ID == invoice.Document.ID || r.ID == quote.Document.ID {
			t.Errorf("a tied document is waiting: %+v", r)
		}
	}

	in, err := w.receipts.Inbox(w.ctx, w.owner, types.AccountScope(acct))
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range append(in.Waiting, in.Matched...) {
		if r.ID == invoice.Document.ID {
			t.Errorf("a tied document is in the inbox lists: %+v", r)
		}
	}

	// The same bytes again: nothing kept.
	again, err := w.receipts.AddCheckDocument(w.ctx, now, w.owner, acct, "1190", w.upload(w.owner, "invoice-again.png", photo+"invoice.png", receiptbus.Accept))
	if err != nil || !again.Again || again.Document.ID != invoice.Document.ID || len(again.Check.Documents) != 2 {
		t.Errorf("again: %+v, %v", again, err)
	}

	// Attached by a person: the documents are on the transaction too, and
	// tied no more.
	txs, err := w.ledger.WithCheck(w.ctx, acct, "1177")
	if err != nil || len(txs) != 1 {
		t.Fatalf("the transaction: %v, %v", txs, err)
	}

	if _, err := w.receipts.Attach(w.ctx, now, w.owner, sent.Check.ID, txs[0].ID); err != nil {
		t.Fatal(err)
	}

	on, err := w.receipts.OnTransactions(w.ctx, []types.ID{txs[0].ID})
	if err != nil || len(on[txs[0].ID]) != 3 {
		t.Fatalf("on the transaction: %v, %v", on, err)
	}

	for _, r := range on[txs[0].ID] {
		if r.Tied {
			t.Errorf("still tied: %+v", r)
		}
	}

	// A document sent after the check is attached goes where it is.
	late := add("late.png")
	if late.Document.Tied || len(late.Document.Links) != 1 || late.Document.Links[0].TransactionID != txs[0].ID {
		t.Errorf("a late document: %+v", late.Document)
	}

	// A person takes one off: it is an ordinary receipt, waiting, however
	// the check stands.
	if _, err := w.receipts.Detach(w.ctx, w.owner, invoice.Document.ID, txs[0].ID); err != nil {
		t.Fatal(err)
	}

	if r, err := w.receipts.Receipt(w.ctx, w.owner, invoice.Document.ID); err != nil || r.Receipt.Tied || !r.Receipt.Waiting() {
		t.Errorf("a document taken off: %+v, %v", r.Receipt, err)
	}
}

// A check takes ten documents, those on its transaction counted; void
// ones take none, and a number no check has is no check.
func TestDocumentLimitsAndRefusals(t *testing.T) {
	w := newWorld(t)
	acct := w.checking()

	file := func(name string) types.ID { return w.upload(w.owner, name, photo+name, receiptbus.Accept) }
	reading := receiptbus.CheckReading{Number: "1190", Amount: 1234, Payee: "Hilltop Plumbing", On: day(t, "2026-08-05")}

	sent, err := w.receipts.SendCheck(w.ctx, now, w.owner, acct, file("check.png"), reading)
	if err != nil {
		t.Fatal(err)
	}

	for i := range receiptbus.MaxCheckDocuments {
		if _, err := w.receipts.AddCheckDocument(w.ctx, now, w.owner, acct, "1190", file(fmt.Sprintf("d%d.png", i))); err != nil {
			t.Fatalf("document %d: %v", i, err)
		}
	}

	if _, err := w.receipts.AddCheckDocument(w.ctx, now, w.owner, acct, "1190", file("eleventh.png")); !errors.Is(err, receiptbus.ErrTooManyDocuments) {
		t.Errorf("the eleventh: %v", err)
	}

	// The same bytes as one it has are still the same, not too many.
	if d, err := w.receipts.AddCheckDocument(w.ctx, now, w.owner, acct, "1190", w.upload(w.owner, "x.png", photo+"d3.png", receiptbus.Accept)); err != nil || !d.Again {
		t.Errorf("a repeat at the limit: %+v, %v", d, err)
	}

	// Void: its documents are free, waiting, and it takes no more; the
	// mark taken off ties them again.
	if _, err := w.receipts.VoidCheck(w.ctx, now, w.owner, acct, "1190"); err != nil {
		t.Fatal(err)
	}

	waiting, _ := w.receipts.Waiting(w.ctx, w.owner)
	if len(waiting) != receiptbus.MaxCheckDocuments {
		t.Errorf("after voiding, %d waiting", len(waiting))
	}

	if _, err := w.receipts.AddCheckDocument(w.ctx, now, w.owner, acct, "1190", file("v.png")); !errors.Is(err, receiptbus.ErrVoided) {
		t.Errorf("to a void check: %v", err)
	}

	if _, err := w.receipts.SetCheckVoided(w.ctx, now, w.owner, sent.Check.ID, false); err != nil {
		t.Fatal(err)
	}

	if waiting, _ := w.receipts.Waiting(w.ctx, w.owner); len(waiting) != 1 {
		t.Errorf("after the mark came off, %d waiting", len(waiting))
	}

	if _, err := w.receipts.AddCheckDocument(w.ctx, now, w.owner, acct, "4444", file("n.png")); !errors.Is(err, receiptbus.ErrNoCheck) {
		t.Errorf("no such check: %v", err)
	}

	if _, err := w.receipts.AddCheckDocument(w.ctx, now, w.stranger, acct, "1190", w.upload(w.stranger, "s.png", photo+"s", receiptbus.Accept)); !errors.Is(err, receiptbus.ErrNotFound) {
		t.Errorf("a stranger: %v", err)
	}

	if _, err := w.receipts.AddCheckDocument(w.ctx, now, w.owner, acct, "1190", w.upload(w.stranger, "t.png", photo+"t", receiptbus.Accept)); !errors.Is(err, receiptbus.ErrNotFound) {
		t.Errorf("another's file: %v", err)
	}
}
