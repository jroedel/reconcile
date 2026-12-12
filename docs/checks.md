# Printed checks

Issue #166. A program on the treasurer's own computer, `reconcile-checks`
(its own repository), prints checks on pre-printed check stock. Two
computers print from one stack. Each check it prints is sent here: the
image of it as printed, and what it printed — the number, amount, payee,
the day written and the memo. The check then waits among the account's
checks outstanding until the statement that pays it is imported, and is
attached to its charge the way a check image read by Claude is
(`docs/phone.md`, 6 and 7). The bookkeeper and the accountant see payee,
memo and date written beside the money leaving, and nobody photographs the
check.

The site never sees a full account number. The stock is pre-printed, the
site keeps only an account's last four digits, and the image the program
sends shows the account as `XXXXXX1234`. Accounts are named by their id.

## The rules (`receiptbus/sent.go`)

- **Sending** (`SendCheck`) needs every part but the memo. A check is drawn
  on a checking account that is in use: not a card, not one kept for
  reference, not archived (`Printable`, `ErrNotChecking`). Sending needs the
  role that attaches receipts in the account.
- **Attached at once** when the account has a transaction that paid the
  number for the amount, and its payee, memo and day written are written on
  that transaction too. **Refused** (`AmountDiffers`, nothing kept) when the
  bank paid the number for another amount: the wrong stock was loaded, or
  the amount was mistyped. **Outstanding** otherwise.
- **Sent twice** — the program was not sure the first arrived — is
  recognised by what the check says: the same number, amount, payee (ignoring
  case and spaces) and day. The answer is the check made the first time,
  and nothing is kept. Not by the file: the same check drawn again is new
  bytes. **The same number saying anything else** is another check, refused
  with the one that has the number (`NumberUsed`).
- **A photo of the same check**, numbered before anybody said its amount,
  is completed by the sending rather than refused: the printed image
  becomes its next page (`docs/phone.md`, 9).
- **Void** (`VoidCheck`, by number; `SetCheckVoided`, on the check's page):
  a spoiled check is kept with its number, so the accountant can see why the
  number was skipped. It is out of the checks outstanding, matched to
  nothing, and not read or numbered again (`ErrVoided`). Its number is free
  to print again. A check that has cleared cannot be voided (`ErrAttached`).
  On its page, a person who voided one by mistake can take the mark off,
  unless its number has been printed again since.
- **Asking about a number** (`CheckNumberState`) before printing on it gives
  one of: free; outstanding, attached or void, with the check; or cleared,
  meaning the bank paid it and no image is here, with the bank's
  transactions for it (usually one). It reads no more than sending would
  refuse with, for one number at a time.
- **The numbers used** (`CheckNumbers`) are the highest, and the five
  highest, from the account's check images (void ones too) and from the
  bank's transactions, compared as numbers. The program proposes the next
  one; the person confirms it against the paper. The site is not a
  sequence generator: a counter check or a second checkbook makes one stray
  number, which the list shows for what it is.

## Documents sent with a check

The paper that justifies a check — an invoice, a quote — can be sent with it,
up to `MaxCheckDocuments` (10) a check, one file each (PNG, JPEG, WebP,
HEIC or PDF, 20 MB). A document is **an ordinary receipt**, not a page of the
check's image, so the accountant meets nothing new: it has its own thumbnail,
note and name in the package, and sits on the transaction beside the check
(`receiptbus.AddCheckDocument`, `receiptdb/documents.go`).

- **Tied until the check is attached.** While the check is outstanding the
  document is tied to it (`check_documents`): out of the waiting list, the
  suggestions and Claude's `list_waiting_receipts`, so nobody attaches an
  invoice to another charge by accident, and shown on the check's page and
  in its line ("Documents sent with it"). Its note reads "Sent with check
  N", the one trace the tie leaves.
- **Released by attaching, whichever way** — a statement's import, numbering
  the check, a person's attaching, or the bank's payment already being there
  when it is sent. `receiptdb`'s `link()` does it in the attaching's own
  transaction: every tied document gets the check's links, and the ties are
  let go of. A check already on a transaction puts a new document there at
  once. A document a person attaches by hand is theirs from then on, too.
- **Void or removed checks free their documents**, into the waiting list:
  derived from the check's state (`tiedSQL`), not written, so a check merged
  away by a join, or un-voided, needs no other code.
- **Sending again is safe**: the same bytes among a check's documents are
  `already_there`, whether or not they are released yet. The ten count
  released ones too, and the limit and the repeat are one statement, so two
  sends at once cannot both get in.
- **In the package**, a cleared check's documents are its transaction's
  receipts. An outstanding or void check's, which have no transaction, go
  under `checks/` as `…_doc_d_n.ext` and are listed after its pages in
  `checks.csv`'s image paths.

## The API (`apiapp/checks.go`)

Routes behind the `checks` scope (`docs/books-api.md`, "Scopes"), which
`books:write` includes. None of them is a tool on `/mcp`: sending is a file,
and a file cannot pass through a conversation. Every request sends
`Authorization: Bearer <key>`. A refusal is the API's usual
`{"error": {"field", "problem"}}`, where `problem` is a sentence. A refusal
a program must tell apart also carries `code`, and what it needs to act on.

| Call | Answer |
|---|---|
| `GET /api/v1/checks/accounts` | `{accounts: [{id, name, last4, currency, organization, highest, last_numbers}]}`: checking accounts in use where the person may add receipts. `highest` is `""` when none has been used, and `last_numbers` holds the five highest, highest first |
| `GET /api/v1/accounts/{account}/payees?q=` | `{payees: [{name}]}`, at most 20, whose name or any spelling contains `q`. Empty when the person cannot see the organization's payees |
| `POST /api/v1/accounts/{account}/checks?number=&amount=&payee=&written_on=YYYY-MM-DD&memo=&name=`, the image as the body (PNG, JPEG, WebP, HEIC or PDF, at most 20 MB) | `201 {outcome: "outstanding" \| "attached", check}` · `200 {outcome: "already_there", check}` · `409 code number_used, check` · `409 code amount_differs, bank, sent` · `422 code not_checking`. `400` for a field missing or malformed, before the image is kept |
| `GET /api/v1/accounts/{account}/checks?state=outstanding\|all` | `{checks: [check]}`: the person's own checks in the account, newest written first. Outstanding by default |
| `GET /api/v1/accounts/{account}/checks/{number}` | Always `200 {number, state: "free" \| "outstanding" \| "attached" \| "void" \| "cleared", check?, cleared?: [{amount, date}]}`. `404` means only that the key does not reach the account |
| `POST /api/v1/accounts/{account}/checks/{number}/documents?name=`, the file as the body | `201 {outcome: "added", document, documents, check}` · `200 {outcome: "already_there", …}` · `404 code no_check` · `409 code voided` · `409 code too_many_documents, max` · `413` · `415` · `422 code not_checking` |
| `POST /api/v1/accounts/{account}/checks/{number}/void` | `200 {check}` · `409 code cleared` · `404 code no_check` |

A `check` is `{id, number, amount, payee, written_on, memo, state:
"outstanding" | "attached" | "void", attached_to: [{id, url}], documents: [{id, name, url}], url}`.
Amounts are unsigned strings, such as `"12.34"`.

**A 404 is never a free number.** On every route here, as everywhere in the
API, `404` answers both "no such account" and "an account this key does not
reach", so that a stranger learns nothing. A program that took a 404 for
"free" would print on every number once its key lost the account.

### For the program

- **Signing in**: through the browser, below. A key made by hand on
  `/account/keys`, for "A program that prints checks", works the same way,
  for a computer with no browser. On any `401`, sign in again.
- **Before printing**, propose `highest + 1` and let the person confirm it
  against the paper. Then ask `GET …/checks/{number}`: print only on `free`,
  and if the person goes ahead anyway, the send's `409` still catches the
  clash.
- **After printing**, send. Offline, queue the send and the voids in order,
  and send them again when the connection comes back: a repeat is
  `already_there`, and voiding a void check answers it as it is.
- **Documents** go after the check, each with `…/documents`, one at a time,
  in the order they should be read. `already_there` is success;
  `too_many_documents` and `voided` are permanent, so do not retry them.
  `GET /api/v1/checks/accounts` says the limits as `documents: {max,
  max_bytes, types}`.
- **A misprint**, such as a jam or a typo seen too late, is sent and then
  voided.
- **Never** send or print a full account number.
- **Taking a void mark off** is the person's, on the check's page. There is
  no route for it, as there is none for restoring a removed receipt.

## Signing in (`oauthapp`)

The program signs in as a native program (RFC 8252): authorization code
with PKCE, in the person's own browser, back to a loopback port. It never
handles the person's email code or a session.

1. `GET {site}/.well-known/oauth-authorization-server` gives the endpoints.
2. Listen on `127.0.0.1` on any port, or `[::1]`, at the path `/callback`.
   Then open the browser at:

   ```
   /oauth/authorize?response_type=code&client_id=reconcile-checks
     &redirect_uri=http://127.0.0.1:{port}/callback
     &code_challenge={S256 of the verifier}&code_challenge_method=S256
     &state={random}&device_name={this computer's name}
   ```

   The person signs in there if they are not signed in already. A page
   then says what the key may and may not do, and offers the computer's
   name, which the person can change.
3. The browser comes back to the callback with `code`, `state` and `iss`.
   Check that `state` is yours and that `iss` is the site.
4. `POST /oauth/token` as a form, with `grant_type=authorization_code`,
   `code`, `client_id=reconcile-checks`, the same `redirect_uri`, and
   `code_verifier`. The answer is `{access_token, token_type: "Bearer",
   expires_in, scope: "checks"}`.
5. Keep the token in the system's keychain.

- **`client_id` is `reconcile-checks`**, a name the site knows rather than a
  metadata document (`builtIns`). Its redirects are only
  `http://127.0.0.1/callback` and `http://[::1]/callback`, on any port. Any
  other redirect, `localhost` among them, is refused on the site's own page,
  and nothing is sent anywhere.
- **The key may only send checks** (`checks`), whatever else the person may
  do, and lasts a year. The keys page lists it as "Reconcile Checks —
  Office · connected from the check printer".
- **One key to a computer.** `device_name` names the key. Connecting another
  computer keeps the first one's key; connecting the same computer again,
  by the same name, replaces its key and no other. The name is at most 40
  characters, and "this computer" when none is given.

## On the site

- A waiting check's page has **Void this check**, and once it is voided, **It
  is not void**. The account's receipts page lists **Void checks** apart,
  after the matched ones.
- **The history**: "sent check 1190 for 12.34 to Hilltop Plumbing, as
  printed", "voided check 1190", "took the void mark off check 1190", each
  with the key it came through.

## For the accountant

- **An account's package** holds `checks.csv`: the checks written in the
  period and those still out at its end, void ones among them, each as it
  was on the period's last day, with its image (`docs/plan.md`, "Export").
- **A statement's checks outstanding** are those out on its last day,
  including those that cleared or were voided since, each saying when.
