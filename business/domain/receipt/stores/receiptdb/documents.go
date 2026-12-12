package receiptdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jroedel/reconcile/business/domain/event/eventbus"
	"github.com/jroedel/reconcile/business/domain/receipt/receiptbus"
	"github.com/jroedel/reconcile/business/types"
)

// A check's supporting documents (docs/checks.md): ordinary receipts that
// are tied to a check image until the check is attached to a transaction,
// and then are on that transaction like any other receipt.
//
// The tie is a row of check_documents, and it is released by attaching,
// never by anything else: a table of its own rather than a column on the
// receipt, because one invoice may justify two checks, and a document
// released stays on the books of its check so that it still counts toward
// the most a check takes.

// tiedSQL is whether the receipt r, in the query it is written into, is
// tied to a check that is still outstanding. It is derived rather than
// written: a check removed, voided, or merged away by a join frees its
// documents by being what it is, without every place that does those
// things having to remember them, and un-voiding it ties them again.
const tiedSQL = `EXISTS (SELECT 1 FROM check_documents d JOIN receipts c ON c.id = d.check_id
WHERE d.receipt_id = r.id AND d.released_at IS NULL AND c.removed_at IS NULL AND c.check_voided_at IS NULL
AND NOT EXISTS (SELECT 1 FROM receipt_links cl WHERE cl.receipt_id = c.id))`

// release is what attaching does to the ties, in the attaching's own
// transaction. A check image put on a transaction puts the documents tied
// to it there too, and a document a person puts on a transaction is
// theirs from then on: either way the tie is let go of, once.
func release(ctx context.Context, db execer, receiptID types.ID, l receiptbus.Link) error {
	at := l.LinkedAt.UnixMilli()

	if _, err := db.ExecContext(ctx, `
INSERT INTO receipt_links (receipt_id, transaction_id, linked_by, linked_at)
SELECT d.receipt_id, ?, ?, ? FROM check_documents d JOIN receipts x ON x.id = d.receipt_id
WHERE d.check_id = ? AND d.released_at IS NULL AND x.removed_at IS NULL
ON CONFLICT (receipt_id, transaction_id) DO NOTHING`,
		l.TransactionID.String(), l.LinkedBy.String(), at, receiptID.String()); err != nil {
		return fmt.Errorf("attaching a check's documents: %w", err)
	}

	if _, err := db.ExecContext(ctx, `
UPDATE check_documents SET released_at = ? WHERE released_at IS NULL AND (check_id = ? OR receipt_id = ?)`,
		at, receiptID.String(), receiptID.String()); err != nil {
		return fmt.Errorf("letting go of a check's documents: %w", err)
	}

	return nil
}

// errSame is a document whose bytes the check has already, inside
// AddDocument.
var errSame = errors.New("the check has that document")

// AddDocument stores a receipt as the check's next document, with the
// history, in one transaction, and says whether it did: not when the check
// already has a document with the same bytes (sending again is harmless),
// and ErrTooManyDocuments past the most it takes. Both limits are the one
// statement that ties it, so that two sends at once cannot both get in.
// A check already on transactions puts the document on them, released.
func (s *Store) AddDocument(ctx context.Context, checkID types.ID, doc receiptbus.Receipt, most int, ev eventbus.Event) (bool, error) {
	err := s.inTx(ctx, &ev, func(tx *sql.Tx) error {
		if err := insert(ctx, tx, doc); err != nil {
			return err
		}

		res, err := tx.ExecContext(ctx, `
INSERT INTO check_documents (check_id, receipt_id, added_at)
SELECT ?1, ?2, ?3
WHERE (SELECT count(*) FROM check_documents WHERE check_id = ?1) < ?4
AND NOT EXISTS (SELECT 1 FROM check_documents d
    JOIN receipt_files rf ON rf.receipt_id = d.receipt_id JOIN files f ON f.id = rf.file_id
    JOIN receipt_files mine ON mine.receipt_id = ?2 JOIN files g ON g.id = mine.file_id
    WHERE d.check_id = ?1 AND f.sha256 = g.sha256)`,
			checkID.String(), doc.ID.String(), doc.CreatedAt.UnixMilli(), most)
		if err != nil {
			return fmt.Errorf("tying a document to a check: %w", err)
		}

		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("tying a document to a check: %w", err)
		} else if n == 0 {
			var have int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM check_documents WHERE check_id = ?`, checkID.String()).Scan(&have); err != nil {
				return fmt.Errorf("counting a check's documents: %w", err)
			}

			if have >= most {
				return receiptbus.ErrTooManyDocuments
			}

			return errSame
		}

		// The check is on transactions already: the document goes where
		// the check is, and is let go of.
		if res, err = tx.ExecContext(ctx, `
INSERT INTO receipt_links (receipt_id, transaction_id, linked_by, linked_at)
SELECT ?, transaction_id, ?, ? FROM receipt_links WHERE receipt_id = ?`,
			doc.ID.String(), doc.UploadedBy.String(), doc.CreatedAt.UnixMilli(), checkID.String()); err != nil {
			return fmt.Errorf("putting a document where its check is: %w", err)
		}

		if n, _ := res.RowsAffected(); n > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE check_documents SET released_at = ? WHERE check_id = ? AND receipt_id = ?`,
				doc.CreatedAt.UnixMilli(), checkID.String(), doc.ID.String()); err != nil {
				return fmt.Errorf("letting go of a document: %w", err)
			}
		}

		return nil
	})

	if errors.Is(err, errSame) {
		return false, nil
	}

	return err == nil, err
}

// loadDocuments reads the documents of the check images among out, in the
// order they were sent, leaving out any a person removed.
func (s *Store) loadDocuments(ctx context.Context, out []receiptbus.Receipt) error {
	var (
		args  []any
		index = map[types.ID]int{}
	)

	for i, r := range out {
		if r.CheckImage {
			args = append(args, r.ID.String())
			index[r.ID] = i
		}
	}

	if len(args) == 0 {
		return nil
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT d.check_id, d.receipt_id FROM check_documents d JOIN receipts x ON x.id = d.receipt_id
WHERE d.check_id IN (`+marks(len(args))+`) AND x.removed_at IS NULL ORDER BY d.added_at, d.rowid`, args...)
	if err != nil {
		return fmt.Errorf("reading checks' documents: %w", err)
	}

	type pair struct{ check, doc types.ID }

	var (
		pairs []pair
		ids   []any
	)

	for rows.Next() {
		var c, d string
		if err := rows.Scan(&c, &d); err != nil {
			rows.Close()

			return fmt.Errorf("reading checks' documents: %w", err)
		}

		cid, e1 := types.ParseID(c)
		did, e2 := types.ParseID(d)

		if err := errors.Join(e1, e2); err != nil {
			rows.Close()

			return fmt.Errorf("a check's document is unreadable: %w", err)
		}

		pairs = append(pairs, pair{cid, did})
		ids = append(ids, d)
	}

	rows.Close()

	if err := rows.Err(); err != nil || len(pairs) == 0 {
		return err
	}

	docs, err := s.load(ctx, `r.id IN (`+marks(len(ids))+`)`, ids...)
	if err != nil {
		return err
	}

	byID := make(map[types.ID]receiptbus.Receipt, len(docs))
	for _, d := range docs {
		byID[d.ID] = d
	}

	for _, p := range pairs {
		out[index[p.check]].Documents = append(out[index[p.check]].Documents, byID[p.doc])
	}

	return nil
}
