// Package receiptdb stores receipts in SQLite.
package receiptdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jroedel/reconcile/business/domain/event/eventbus"
	"github.com/jroedel/reconcile/business/domain/event/stores/eventdb"
	"github.com/jroedel/reconcile/business/domain/file/filebus"
	"github.com/jroedel/reconcile/business/domain/receipt/receiptbus"
	"github.com/jroedel/reconcile/business/types"
	"github.com/jroedel/reconcile/business/types/money"
	"github.com/jroedel/reconcile/foundation/sqldb"
)

// Store is the SQLite implementation of receiptbus.Storer.
type Store struct {
	db *sql.DB
}

// NewStore constructs one.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

var _ receiptbus.Storer = (*Store)(nil)

// Expected is what CheckSchema verifies at startup and on every /healthz.
var Expected = sqldb.Expected{
	"receipts":        {"id", "account_id", "project_id", "uploaded_by", "spent_on", "amount", "merchant", "note", "created_at", "removed_at", "check_number", "check_image", "check_memo", "check_written_on", "check_voided_at"},
	"receipt_files":   {"receipt_id", "position", "file_id"},
	"receipt_links":   {"receipt_id", "transaction_id", "linked_by", "linked_at"},
	"check_documents": {"check_id", "receipt_id", "added_at", "released_at"},
	"check_inbox":     {"id", "user_id", "file_id", "added_at", "removed_at", "filed_at", "receipt_id"},
}

// Init creates the tables. After userdb, ledgerdb and filedb, which they
// reference.
//
// The inbox is two columns, as a category's owner is, so that each is a
// foreign key; exactly one is set. A link goes with its transaction (ON
// DELETE CASCADE): removing a statement puts its receipts back in their
// inboxes, waiting, rather than losing them.
func Init(ctx context.Context, db *sql.DB) error {
	const schema = `
CREATE TABLE IF NOT EXISTS receipts (
    id          TEXT    PRIMARY KEY,
    account_id  TEXT    REFERENCES accounts (id),
    project_id  TEXT    REFERENCES projects (id),
    uploaded_by TEXT    NOT NULL,
    spent_on    TEXT    NOT NULL DEFAULT '',
    amount      INTEGER,
    merchant    TEXT    NOT NULL DEFAULT '',
    note        TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    removed_at  INTEGER,
    CHECK ((account_id IS NULL) <> (project_id IS NULL))
) STRICT;

CREATE INDEX IF NOT EXISTS receipts_account ON receipts (account_id, created_at) WHERE account_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS receipts_project ON receipts (project_id, created_at) WHERE project_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS receipt_files (
    receipt_id TEXT    NOT NULL REFERENCES receipts (id),
    position   INTEGER NOT NULL,
    file_id    TEXT    NOT NULL REFERENCES files (id),
    PRIMARY KEY (receipt_id, position)
) STRICT;

CREATE TABLE IF NOT EXISTS receipt_links (
    receipt_id     TEXT    NOT NULL REFERENCES receipts (id),
    transaction_id TEXT    NOT NULL REFERENCES transactions (id) ON DELETE CASCADE,
    linked_by      TEXT    NOT NULL,
    linked_at      INTEGER NOT NULL,
    PRIMARY KEY (receipt_id, transaction_id)
) STRICT;

CREATE INDEX IF NOT EXISTS receipt_links_transaction ON receipt_links (transaction_id);

CREATE TABLE IF NOT EXISTS check_documents (
    check_id    TEXT    NOT NULL REFERENCES receipts (id),
    receipt_id  TEXT    NOT NULL REFERENCES receipts (id),
    added_at    INTEGER NOT NULL,
    released_at INTEGER,
    PRIMARY KEY (check_id, receipt_id)
) STRICT;

CREATE INDEX IF NOT EXISTS check_documents_receipt ON check_documents (receipt_id);
`

	if _, err := db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("creating the receipts tables: %w", err)
	}

	// The number of the check a receipt is the image of (receiptbus,
	// AddChecks), a later column beside the CREATE; empty for every other
	// receipt.
	if err := sqldb.AddColumn(ctx, db, "receipts", "check_number", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}

	// Whether a receipt is the image of a check, whose number may not be
	// read yet (docs/phone.md, 1): a later column again. Until it came,
	// a check image was added only once matched, with its number, so
	// every receipt with a number is one. Setting that each time is
	// idempotent and touches nothing once done.
	if err := sqldb.AddColumn(ctx, db, "receipts", "check_image", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}

	if _, err := db.ExecContext(ctx, `UPDATE receipts SET check_image = 1 WHERE check_number <> '' AND check_image = 0`); err != nil {
		return fmt.Errorf("marking the check images: %w", err)
	}

	// A check image's memo line and the day written on it (issue #71),
	// later columns once more: empty for every receipt until a check is
	// read, and for every receipt that is not a check's.
	if err := sqldb.AddColumn(ctx, db, "receipts", "check_memo", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}

	if err := sqldb.AddColumn(ctx, db, "receipts", "check_written_on", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}

	// When a check was voided (issue #166): a later column, NULL for
	// every receipt that is not a voided check's.
	if err := sqldb.AddColumn(ctx, db, "receipts", "check_voided_at", "INTEGER"); err != nil {
		return err
	}

	// A person's own check inbox (inbox.go): a new table, not a later
	// column, so it needs nothing but its own CREATE.
	return initInbox(ctx, db)
}

func home(s types.Scope) (account, project any) {
	if s.Kind == types.ScopeAccount {
		return s.ID.String(), nil
	}

	return nil, s.ID.String()
}

func amountOf(d receiptbus.Details) any {
	if !d.HasAmount {
		return nil
	}

	return int64(d.Amount)
}

func (s *Store) inTx(ctx context.Context, ev *eventbus.Event, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting a change: %w", err)
	}
	defer tx.Rollback()

	if err := fn(tx); err != nil {
		return err
	}

	if ev != nil {
		if err := eventdb.Insert(ctx, tx, *ev); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("saving a change: %w", err)
	}

	return nil
}

// Create stores receipts, their files and links, and the history.
func (s *Store) Create(ctx context.Context, receipts []receiptbus.Receipt, ev eventbus.Event) error {
	return s.inTx(ctx, &ev, func(tx *sql.Tx) error {
		for _, r := range receipts {
			if err := insert(ctx, tx, r); err != nil {
				return err
			}
		}

		return nil
	})
}

// insert stores one new receipt with its files and links.
func insert(ctx context.Context, tx *sql.Tx, r receiptbus.Receipt) error {
	account, project := home(r.Home)

	if _, err := tx.ExecContext(ctx, `
INSERT INTO receipts (id, account_id, project_id, uploaded_by, spent_on, amount, merchant, note, created_at, check_number, check_image, check_memo, check_written_on)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID.String(), account, project, r.UploadedBy.String(), r.SpentOn.String(), amountOf(r.Details),
		r.Merchant, r.Note, r.CreatedAt.UnixMilli(), r.Check, r.CheckImage, r.Memo, r.WrittenOn.String()); err != nil {
		return fmt.Errorf("storing a receipt: %w", err)
	}

	for i, f := range r.Files {
		if _, err := tx.ExecContext(ctx, `INSERT INTO receipt_files (receipt_id, position, file_id) VALUES (?, ?, ?)`,
			r.ID.String(), i, f.ID.String()); err != nil {
			return fmt.Errorf("storing a receipt's file: %w", err)
		}
	}

	for _, l := range r.Links {
		if err := link(ctx, tx, r.ID, l); err != nil {
			return err
		}
	}

	return nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// link is one statement that is its own claim: a second attach of the same
// pair changes nothing.
func link(ctx context.Context, db execer, receiptID types.ID, l receiptbus.Link) error {
	if err := linkOne(ctx, db, receiptID, l); err != nil {
		return err
	}

	return release(ctx, db, receiptID, l)
}

// linkOne is the attachment itself.
func linkOne(ctx context.Context, db execer, receiptID types.ID, l receiptbus.Link) error {
	if _, err := db.ExecContext(ctx, `
INSERT INTO receipt_links (receipt_id, transaction_id, linked_by, linked_at) VALUES (?, ?, ?, ?)
ON CONFLICT (receipt_id, transaction_id) DO NOTHING`,
		receiptID.String(), l.TransactionID.String(), l.LinkedBy.String(), l.LinkedAt.UnixMilli()); err != nil {
		if sqldb.IsForeignKeyViolation(err) {
			return receiptbus.ErrNotFound
		}

		return fmt.Errorf("attaching a receipt: %w", err)
	}

	return nil
}

// Link attaches a receipt to a transaction. In one transaction, because
// attaching a check image also attaches the documents tied to it (release).
func (s *Store) Link(ctx context.Context, receiptID types.ID, l receiptbus.Link) error {
	return s.inTx(ctx, nil, func(tx *sql.Tx) error {
		return link(ctx, tx, receiptID, l)
	})
}

// Unlink takes it off.
func (s *Store) Unlink(ctx context.Context, receiptID, transactionID types.ID) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM receipt_links WHERE receipt_id = ? AND transaction_id = ?`,
		receiptID.String(), transactionID.String()); err != nil {
		return fmt.Errorf("detaching a receipt: %w", err)
	}

	return nil
}

// Follow moves the receipts on each transaction to the one it maps to: a
// pending charge's to its posted charge. A receipt on both stays once.
// Only links there are cost anything: the insert and the delete find none
// for a pending charge with no receipt, by the transaction's index.
func (s *Store) Follow(ctx context.Context, moves map[types.ID]types.ID) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting to move receipts: %w", err)
	}
	defer tx.Rollback()

	for from, to := range moves {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO receipt_links (receipt_id, transaction_id, linked_by, linked_at)
SELECT receipt_id, ?, linked_by, linked_at FROM receipt_links WHERE transaction_id = ?
ON CONFLICT (receipt_id, transaction_id) DO NOTHING`, to.String(), from.String()); err != nil {
			return fmt.Errorf("moving receipts: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM receipt_links WHERE transaction_id = ?`, from.String()); err != nil {
			return fmt.Errorf("moving receipts: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("moving receipts: %w", err)
	}

	return nil
}

// Update writes the details and the removed time.
func (s *Store) Update(ctx context.Context, r receiptbus.Receipt, ev *eventbus.Event) error {
	var removed any
	if r.Removed() {
		removed = r.RemovedAt.UnixMilli()
	}

	return s.inTx(ctx, ev, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
UPDATE receipts SET spent_on = ?, amount = ?, merchant = ?, note = ?, check_memo = ?, check_written_on = ?, removed_at = ? WHERE id = ?`,
			r.SpentOn.String(), amountOf(r.Details), r.Merchant, r.Note, r.Memo, r.WrittenOn.String(), removed, r.ID.String()); err != nil {
			return fmt.Errorf("changing a receipt: %w", err)
		}

		return nil
	})
}

// SaveCheck writes a check image's number and details, and its links.
func (s *Store) SaveCheck(ctx context.Context, r receiptbus.Receipt, ev *eventbus.Event) error {
	return s.inTx(ctx, ev, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
UPDATE receipts SET check_number = ?, spent_on = ?, amount = ?, merchant = ?, note = ?, check_memo = ?, check_written_on = ? WHERE id = ? AND check_image = 1`,
			r.Check, r.SpentOn.String(), amountOf(r.Details), r.Merchant, r.Note, r.Memo, r.WrittenOn.String(), r.ID.String()); err != nil {
			return fmt.Errorf("numbering a check's image: %w", err)
		}

		for _, l := range r.Links {
			if err := link(ctx, tx, r.ID, l); err != nil {
				return err
			}
		}

		return nil
	})
}

// Join writes a check image's details, adds pages after its own, and
// removes the receipt they came from or files the check inbox's item they
// came from, with the history, together (receiptbus, join). An item that
// is not waiting any more is ErrFiled, and nothing is changed.
func (s *Store) Join(ctx context.Context, j receiptbus.Join, ev eventbus.Event) error {
	r := j.Into

	return s.inTx(ctx, &ev, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
UPDATE receipts SET check_number = ?, spent_on = ?, amount = ?, merchant = ?, note = ?, check_memo = ?, check_written_on = ? WHERE id = ? AND check_image = 1`,
			r.Check, r.SpentOn.String(), amountOf(r.Details), r.Merchant, r.Note, r.Memo, r.WrittenOn.String(), r.ID.String()); err != nil {
			return fmt.Errorf("joining a check's images: %w", err)
		}

		for _, f := range j.Files {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO receipt_files (receipt_id, position, file_id)
SELECT ?, coalesce(max(position) + 1, 0), ? FROM receipt_files WHERE receipt_id = ?`,
				r.ID.String(), f.ID.String(), r.ID.String()); err != nil {
				return fmt.Errorf("adding a page to a check's image: %w", err)
			}
		}

		if !j.Removed.Zero() {
			if _, err := tx.ExecContext(ctx, `UPDATE receipts SET removed_at = ? WHERE id = ? AND removed_at IS NULL`,
				j.At.UnixMilli(), j.Removed.String()); err != nil {
				return fmt.Errorf("removing a check's image joined to another: %w", err)
			}
		}

		if j.Filed.Zero() {
			return nil
		}

		res, err := tx.ExecContext(ctx, `
UPDATE check_inbox SET filed_at = ?, receipt_id = ? WHERE id = ? AND filed_at IS NULL AND removed_at IS NULL`,
			j.At.UnixMilli(), r.ID.String(), j.Filed.String())
		if err != nil {
			return fmt.Errorf("filing a check from the check inbox: %w", err)
		}

		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("filing a check from the check inbox: %w", err)
		} else if n == 0 {
			return receiptbus.ErrFiled
		}

		return nil
	})
}

// SetVoided marks a check's image void, at a time, or takes the mark off
// with the zero time, with the history (receiptbus, VoidCheck).
func (s *Store) SetVoided(ctx context.Context, id types.ID, at time.Time, ev eventbus.Event) error {
	var voided any
	if !at.IsZero() {
		voided = at.UnixMilli()
	}

	return s.inTx(ctx, &ev, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE receipts SET check_voided_at = ? WHERE id = ? AND check_image = 1`, voided, id.String()); err != nil {
			return fmt.Errorf("voiding a check: %w", err)
		}

		return nil
	})
}

// --- reading ------------------------------------------------------------------

// ByID finds one.
func (s *Store) ByID(ctx context.Context, id types.ID) (receiptbus.Receipt, error) {
	rs, err := s.load(ctx, `r.id = ?`, id.String())
	if err != nil {
		return receiptbus.Receipt{}, err
	}

	if len(rs) == 0 {
		return receiptbus.Receipt{}, receiptbus.ErrNotFound
	}

	return rs[0], nil
}

// InHomes is the receipts in any of the inboxes, newest first.
func (s *Store) InHomes(ctx context.Context, homes []types.Scope, waitingOnly bool) ([]receiptbus.Receipt, error) {
	var accounts, projects []string

	for _, h := range homes {
		switch h.Kind {
		case types.ScopeAccount:
			accounts = append(accounts, h.ID.String())
		case types.ScopeProject:
			projects = append(projects, h.ID.String())
		}
	}

	if len(accounts)+len(projects) == 0 {
		return nil, nil
	}

	where := `(r.account_id IN (` + marks(len(accounts)) + `) OR r.project_id IN (` + marks(len(projects)) + `))`
	if waitingOnly {
		where += ` AND r.removed_at IS NULL AND r.check_voided_at IS NULL AND NOT EXISTS (SELECT 1 FROM receipt_links l WHERE l.receipt_id = r.id) AND NOT ` + tiedSQL
	}

	args := make([]any, 0, len(accounts)+len(projects))
	for _, id := range append(accounts, projects...) {
		args = append(args, id)
	}

	return s.load(ctx, where, args...)
}

// OnTransactions is the receipts attached to any of the transactions.
func (s *Store) OnTransactions(ctx context.Context, ids []types.ID) ([]receiptbus.Receipt, error) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id.String()
	}

	return s.load(ctx, `r.id IN (SELECT receipt_id FROM receipt_links WHERE transaction_id IN (`+marks(len(ids))+`))`, args...)
}

// Counts is how many receipts each of the transactions has, leaving out
// those with none.
func (s *Store) Counts(ctx context.Context, ids []types.ID) (map[types.ID]int, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id.String()
	}

	rows, err := s.db.QueryContext(ctx, `SELECT transaction_id, count(*) FROM receipt_links WHERE transaction_id IN (`+marks(len(ids))+`) GROUP BY transaction_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("counting receipts: %w", err)
	}
	defer rows.Close()

	out := map[types.ID]int{}

	for rows.Next() {
		var (
			id string
			n  int
		)

		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("counting receipts: %w", err)
		}

		tx, err := types.ParseID(id)
		if err != nil {
			return nil, fmt.Errorf("a receipt's transaction is unreadable: %w", err)
		}

		out[tx] = n
	}

	return out, rows.Err()
}

// WithContent is a receipt in the inbox, not removed, that has a file with
// these bytes, and whether there is one: the first added, when the same
// bytes went in twice before anybody asked.
func (s *Store) WithContent(ctx context.Context, inbox types.Scope, sha256 string) (receiptbus.Receipt, bool, error) {
	account, project := home(inbox)

	rs, err := s.load(ctx, `r.id = (
SELECT h.id FROM receipts h
JOIN receipt_files rf ON rf.receipt_id = h.id
JOIN files f ON f.id = rf.file_id
WHERE (h.account_id = ? OR h.project_id = ?) AND h.removed_at IS NULL AND f.sha256 = ?
ORDER BY h.created_at, h.rowid LIMIT 1)`, account, project, sha256)
	if err != nil {
		return receiptbus.Receipt{}, false, fmt.Errorf("looking for a receipt's bytes: %w", err)
	}

	if len(rs) == 0 {
		return receiptbus.Receipt{}, false, nil
	}

	return rs[0], true, nil
}

// Numbered is the images of checks in the account with the number, not
// removed: voided or not, waiting or attached, newest first.
func (s *Store) Numbered(ctx context.Context, account types.ID, number string) ([]receiptbus.Receipt, error) {
	return s.load(ctx, `r.account_id = ? AND r.check_number = ? AND r.check_image = 1 AND r.removed_at IS NULL`, account.String(), number)
}

// CheckNumbers is every number the account's images of checks have, not
// removed, voided or not, each once and in no order.
func (s *Store) CheckNumbers(ctx context.Context, account types.ID) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT check_number FROM receipts
WHERE account_id = ? AND check_image = 1 AND check_number <> '' AND removed_at IS NULL`, account.String())
	if err != nil {
		return nil, fmt.Errorf("reading the numbers of checks: %w", err)
	}
	defer rows.Close()

	var out []string

	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("reading the numbers of checks: %w", err)
		}

		out = append(out, n)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the numbers of checks: %w", err)
	}

	return out, nil
}

// marks is n placeholders; none is a list that matches nothing.
func marks(n int) string {
	if n == 0 {
		return "NULL"
	}

	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// load reads the receipts matching a condition, newest first, with their
// files and links: three queries whatever the count.
func (s *Store) load(ctx context.Context, where string, args ...any) ([]receiptbus.Receipt, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT r.id, r.account_id, r.project_id, r.uploaded_by, r.spent_on, r.amount, r.merchant, r.note, r.created_at, r.removed_at, r.check_number, r.check_image,
       r.check_memo, r.check_written_on, r.check_voided_at, `+tiedSQL+`
FROM receipts r WHERE `+where+` ORDER BY r.created_at DESC, r.rowid DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("reading receipts: %w", err)
	}

	var (
		out   []receiptbus.Receipt
		index = map[types.ID]int{}
	)

	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			rows.Close()

			return nil, err
		}

		index[r.ID] = len(out)
		out = append(out, r)
	}

	rows.Close()

	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}

	sub := `SELECT r.id FROM receipts r WHERE ` + where

	if err := s.loadFiles(ctx, out, index, sub, args); err != nil {
		return nil, err
	}

	if err := s.loadLinks(ctx, out, index, sub, args); err != nil {
		return nil, err
	}

	return out, s.loadDocuments(ctx, out)
}

func (s *Store) loadFiles(ctx context.Context, out []receiptbus.Receipt, index map[types.ID]int, sub string, args []any) error {
	rows, err := s.db.QueryContext(ctx, `
SELECT rf.receipt_id, f.id, f.sha256, f.size, f.content_type, f.name, f.uploaded_by, f.uploaded_at
FROM receipt_files rf JOIN files f ON f.id = rf.file_id
WHERE rf.receipt_id IN (`+sub+`) ORDER BY rf.receipt_id, rf.position`, args...)
	if err != nil {
		return fmt.Errorf("reading receipts' files: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			f               filebus.File
			receipt, id, by string
			at              int64
		)

		if err := rows.Scan(&receipt, &id, &f.SHA256, &f.Size, &f.ContentType, &f.Name, &by, &at); err != nil {
			return fmt.Errorf("reading receipts' files: %w", err)
		}

		var e [3]error
		var rid types.ID
		rid, e[0] = types.ParseID(receipt)
		f.ID, e[1] = types.ParseID(id)
		f.UploadedBy, e[2] = types.ParseID(by)

		if err := errors.Join(e[:]...); err != nil {
			return fmt.Errorf("a receipt's file is unreadable: %w", err)
		}

		f.UploadedAt = time.UnixMilli(at).UTC()

		if i, ok := index[rid]; ok {
			out[i].Files = append(out[i].Files, f)
		}
	}

	return rows.Err()
}

func (s *Store) loadLinks(ctx context.Context, out []receiptbus.Receipt, index map[types.ID]int, sub string, args []any) error {
	rows, err := s.db.QueryContext(ctx, `
SELECT receipt_id, transaction_id, linked_by, linked_at FROM receipt_links
WHERE receipt_id IN (`+sub+`) ORDER BY linked_at, rowid`, args...)
	if err != nil {
		return fmt.Errorf("reading receipts' links: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			l              receiptbus.Link
			receipt, t, by string
			at             int64
		)

		if err := rows.Scan(&receipt, &t, &by, &at); err != nil {
			return fmt.Errorf("reading receipts' links: %w", err)
		}

		var e [3]error
		var rid types.ID
		rid, e[0] = types.ParseID(receipt)
		l.TransactionID, e[1] = types.ParseID(t)
		l.LinkedBy, e[2] = types.ParseID(by)

		if err := errors.Join(e[:]...); err != nil {
			return fmt.Errorf("a receipt's link is unreadable: %w", err)
		}

		l.LinkedAt = time.UnixMilli(at).UTC()

		if i, ok := index[rid]; ok {
			out[i].Links = append(out[i].Links, l)
		}
	}

	return rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scan(row scanner) (receiptbus.Receipt, error) {
	var (
		r                receiptbus.Receipt
		id, by, spent    string
		written          string
		account, project sql.NullString
		amount, removed  sql.NullInt64
		voided           sql.NullInt64
		at               int64
	)

	if err := row.Scan(&id, &account, &project, &by, &spent, &amount, &r.Merchant, &r.Note, &at, &removed, &r.Check, &r.CheckImage, &r.Memo, &written, &voided, &r.Tied); err != nil {
		return r, fmt.Errorf("reading a receipt: %w", err)
	}

	var e [5]error
	r.ID, e[0] = types.ParseID(id)
	r.UploadedBy, e[1] = types.ParseID(by)
	r.WrittenOn, e[4] = types.ParseDate(written)

	if account.Valid {
		r.Home.Kind = types.ScopeAccount
		r.Home.ID, e[2] = types.ParseID(account.String)
	} else {
		r.Home.Kind = types.ScopeProject
		r.Home.ID, e[2] = types.ParseID(project.String)
	}

	if spent != "" {
		r.SpentOn, e[3] = types.ParseDate(spent)
	}

	if err := errors.Join(e[:]...); err != nil {
		return r, fmt.Errorf("a stored receipt is unreadable: %w", err)
	}

	r.Amount, r.HasAmount = money.Amount(amount.Int64), amount.Valid
	r.CreatedAt = time.UnixMilli(at).UTC()

	if removed.Valid {
		r.RemovedAt = time.UnixMilli(removed.Int64).UTC()
	}

	if voided.Valid {
		r.VoidedAt = time.UnixMilli(voided.Int64).UTC()
	}

	return r, nil
}
