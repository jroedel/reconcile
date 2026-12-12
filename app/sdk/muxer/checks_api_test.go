package muxer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jroedel/reconcile/business/domain/user/userbus"
	"github.com/jroedel/reconcile/foundation/oauth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A key for printing checks is made on the keys screen and listed as one;
// it reads nothing of the books, and Claude's tools are none of its.
func TestAChecksKeyReadsNoBooks(t *testing.T) {
	t.Parallel()

	s := newTranslatingSite(t)
	e := newEstate(t, s.h, s.sent)
	key := keyFor(t, e.owner, "Office printer", "checks")

	wantBody(t, e.owner.get("/account/keys"), "Office printer", "prints checks")

	for _, path := range []string{"/api/v1/me", "/api/v1/overview", "/api/v1/receipts/waiting"} {
		if rec := s.api(http.MethodGet, path, key, ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s with a checks key: %d", path, rec.Code)
		}
	}

	srv := httptest.NewServer(s.h)
	t.Cleanup(srv.Close)

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{key}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })

	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(tools.Tools) != 0 {
		t.Errorf("a checks key's tools: %d", len(tools.Tools))
	}
}

// sendDocument posts a document that goes with a check.
func (s translatingSite) sendDocument(key, account, number, name, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/"+account+"/checks/"+number+"/documents?"+url.Values{"name": {name}}.Encode(), strings.NewReader(body))
	r.Header.Set("Content-Type", "application/octet-stream")

	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}

	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, r)

	return rec
}

// sendCheck posts a printed check's image as the check-printing program
// does: the image as the body, what was printed in the query.
func (s translatingSite) sendCheck(key, account string, q url.Values, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/"+account+"/checks?"+q.Encode(), strings.NewReader(body))
	r.Header.Set("Content-Type", "application/pdf")

	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}

	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, r)

	return rec
}

func decoded(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()

	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v\n%s", err, rec.Body)
	}

	return out
}

// The program's whole round: the accounts it may print for, with the
// numbers used; a number asked about before printing; payees completed;
// a check sent, sent again, and refused when its number says something
// else or the bank paid it for another amount; a check that has cleared
// attached at once; the checks it sent listed, and one voided.
func TestPrintingChecksThroughTheAPI(t *testing.T) {
	t.Parallel()

	s := newTranslatingSite(t)
	e := newEstate(t, s.h, s.sent)
	key := keyFor(t, e.owner, "Office printer", "checks")
	acct := strings.TrimPrefix(e.account, "/accounts/")

	preview := uploaded(t, e.owner, e.account, "july.csv", "Date,Description,Amount,Balance,Check Number\n"+
		"2026-07-01,OPENING DEPOSIT,1000.00,1000.00,\n"+
		"2026-07-02,CHECK,-120.00,880.00,0001176\n"+
		"2026-07-09,HILLTOP PLUMBING,-30.00,850.00,1177\n")
	form := columns("import")
	form.Set("check", "Check Number")

	if rec := e.owner.post(preview, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("import: %d", rec.Code)
	}

	// The index lists the routes, as no tool.
	idx := s.api(http.MethodGet, "/api/v1", "", "")
	wantBody(t, idx, `"path": "/api/v1/accounts/{account}/checks"`, `"scope": "checks"`)

	// The accounts: the checking account, not the card.
	accounts := list(t, s.get(t, "/api/v1/checks/accounts", key), "accounts")
	if len(accounts) != 1 || field(accounts[0], "id") != acct || field(accounts[0], "last4") != "1234" ||
		field(accounts[0], "organization") != "St. Joseph Parish" || field(accounts[0], "highest") != "1177" {
		t.Fatalf("the accounts: %v", accounts)
	}

	// Before printing: 1178 is free, 1177 the bank paid.
	if got := s.get(t, "/api/v1/accounts/"+acct+"/checks/1178", key); field(got, "state") != "free" {
		t.Errorf("1178: %v", got)
	}

	cleared := s.get(t, "/api/v1/accounts/"+acct+"/checks/1177", key)
	if field(cleared, "state") != "cleared" || field(list(t, cleared, "cleared")[0], "amount") != "30.00" {
		t.Errorf("1177: %v", cleared)
	}

	printed := url.Values{"number": {"1178"}, "amount": {"12.34"}, "payee": {"Hilltop Plumbing"}, "written_on": {"2026-08-05"}, "memo": {"Supplies"}, "name": {"check-1178.pdf"}}
	pdf := "%PDF-1.4\n% an invented check\n"

	rec := s.sendCheck(key, acct, printed, pdf)
	if rec.Code != http.StatusCreated {
		t.Fatalf("sending: %d\n%s", rec.Code, rec.Body)
	}

	sent := decoded(t, rec)
	check := field(sent, "check")

	if field(sent, "outcome") != "outstanding" || field(check, "number") != "1178" || field(check, "amount") != "12.34" ||
		field(check, "payee") != "Hilltop Plumbing" || field(check, "written_on") != "2026-08-05" || field(check, "state") != "outstanding" {
		t.Errorf("sent: %v", sent)
	}

	// Again, as a program that lost the answer: the same check.
	rec = s.sendCheck(key, acct, printed, pdf+"% drawn again\n")
	if again := decoded(t, rec); rec.Code != http.StatusOK || field(again, "outcome") != "already_there" || field(field(again, "check"), "id") != field(check, "id") {
		t.Errorf("sent again: %d %v", rec.Code, again)
	}

	// The number, saying something else: refused, with the check.
	other := url.Values{}
	for k, v := range printed {
		other[k] = v
	}

	other.Set("amount", "99.00")

	rec = s.sendCheck(key, acct, other, pdf)
	if refused := decoded(t, rec); rec.Code != http.StatusConflict || field(refused, "code") != "number_used" || field(field(refused, "check"), "id") != field(check, "id") {
		t.Errorf("number used: %d %v", rec.Code, refused)
	}

	// The bank paid 1177 for 30.00.
	other.Set("number", "1177")
	other.Set("amount", "31.00")

	rec = s.sendCheck(key, acct, other, pdf)
	if refused := decoded(t, rec); rec.Code != http.StatusConflict || field(refused, "code") != "amount_differs" || field(refused, "bank") != "30.00" {
		t.Errorf("amount differs: %d %v", rec.Code, refused)
	}

	// For the bank's amount: attached at once.
	other.Set("amount", "30.00")

	rec = s.sendCheck(key, acct, other, pdf+"% 1177\n")
	if attached := decoded(t, rec); rec.Code != http.StatusCreated || field(attached, "outcome") != "attached" || len(field(field(attached, "check"), "attached_to").([]any)) != 1 {
		t.Errorf("attached: %d %v", rec.Code, attached)
	}

	if got := s.get(t, "/api/v1/accounts/"+acct+"/checks/1177", key); field(got, "state") != "attached" {
		t.Errorf("1177 now: %v", got)
	}

	// Its payee is on the organization's list now, to complete from.
	if got := list(t, s.get(t, "/api/v1/accounts/"+acct+"/payees?q=hill", key), "payees"); len(got) != 1 || field(got[0], "name") != "Hilltop Plumbing" {
		t.Errorf("payees: %v", got)
	}

	if got := list(t, s.get(t, "/api/v1/accounts/"+acct+"/payees?q=zzz", key), "payees"); len(got) != 0 {
		t.Errorf("payees for zzz: %v", got)
	}

	// The checks sent: one outstanding, two in all.
	if got := list(t, s.get(t, "/api/v1/accounts/"+acct+"/checks", key), "checks"); len(got) != 1 {
		t.Errorf("outstanding: %v", got)
	}

	if got := list(t, s.get(t, "/api/v1/accounts/"+acct+"/checks?state=all", key), "checks"); len(got) != 2 {
		t.Errorf("all: %v", got)
	}

	// Documents sent with a check: kept tied, again is safe, and a void
	// check, a number nobody has and a file of another kind keep nothing.
	rec = s.sendDocument(key, acct, "1178", "invoice-4471.pdf", pdf+"% an invoice\n")
	if doc := decoded(t, rec); rec.Code != http.StatusCreated || field(doc, "outcome") != "added" || len(list(t, doc, "documents")) != 1 || field(field(doc, "document"), "name") != "invoice-4471.pdf" {
		t.Errorf("a document: %d %v", rec.Code, doc)
	}

	rec = s.sendDocument(key, acct, "1178", "invoice-again.pdf", pdf+"% an invoice\n")
	if again := decoded(t, rec); rec.Code != http.StatusOK || field(again, "outcome") != "already_there" || len(list(t, again, "documents")) != 1 {
		t.Errorf("a document again: %d %v", rec.Code, again)
	}

	if got := s.get(t, "/api/v1/accounts/"+acct+"/checks/1178", key); len(field(field(got, "check"), "documents").([]any)) != 1 {
		t.Errorf("1178's documents: %v", got)
	}

	wantBody(t, e.owner.get(e.account+"/receipts"), "Documents sent with it: 1")

	if rec := s.sendDocument(key, acct, "4444", "x.pdf", pdf+"% x\n"); rec.Code != http.StatusNotFound || field(decoded(t, rec), "code") != "no_check" {
		t.Errorf("a document for no check: %d %s", rec.Code, rec.Body)
	}

	if rec := s.sendDocument(key, acct, "1178", "x.txt", "plain words, not a picture"); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a document of another kind: %d %s", rec.Code, rec.Body)
	}

	if rec := s.sendDocument(key, acct, "1178", "", pdf); rec.Code != http.StatusBadRequest {
		t.Errorf("a document with no name: %d %s", rec.Code, rec.Body)
	}

	if got := s.get(t, "/api/v1/checks/accounts", key); field(field(got, "documents"), "max") != float64(10) {
		t.Errorf("the limits: %v", got)
	}

	// Voided: kept, not outstanding, and its number free to print again.
	rec = s.api(http.MethodPost, "/api/v1/accounts/"+acct+"/checks/1178/void", key, "")
	if voided := decoded(t, rec); rec.Code != http.StatusOK || field(field(voided, "check"), "state") != "void" {
		t.Errorf("voided: %d %v", rec.Code, voided)
	}

	if got := s.get(t, "/api/v1/accounts/"+acct+"/checks/1178", key); field(got, "state") != "void" {
		t.Errorf("1178 voided: %v", got)
	}

	if rec := s.api(http.MethodPost, "/api/v1/accounts/"+acct+"/checks/1177/void", key, ""); rec.Code != http.StatusConflict || field(decoded(t, rec), "code") != "cleared" {
		t.Errorf("voiding a cleared check: %d %s", rec.Code, rec.Body)
	}

	if rec := s.api(http.MethodPost, "/api/v1/accounts/"+acct+"/checks/4444/void", key, ""); rec.Code != http.StatusNotFound || field(decoded(t, rec), "code") != "no_check" {
		t.Errorf("voiding no check: %d %s", rec.Code, rec.Body)
	}

	// The history says it came through the key.
	wantBody(t, e.owner.get(e.account), "sent check 1178 for 12.34 to Hilltop Plumbing, as printed", "voided check 1178", "Office printer")

	// What will not do, before the image is kept.
	for name, q := range map[string]url.Values{
		"no name":   {"number": {"1179"}, "amount": {"1.00"}, "payee": {"A"}, "written_on": {"2026-08-05"}},
		"no amount": {"number": {"1179"}, "payee": {"A"}, "written_on": {"2026-08-05"}, "name": {"x.pdf"}},
		"no day":    {"number": {"1179"}, "amount": {"1.00"}, "payee": {"A"}, "name": {"x.pdf"}},
		"no payee":  {"number": {"1179"}, "amount": {"1.00"}, "written_on": {"2026-08-05"}, "name": {"x.pdf"}},
	} {
		if rec := s.sendCheck(key, acct, q, pdf); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	card := strings.TrimPrefix(e.ownAccount, "/accounts/")
	if rec := s.sendCheck(key, card, printed, pdf); rec.Code != http.StatusUnprocessableEntity || field(decoded(t, rec), "code") != "not_checking" {
		t.Errorf("a check on a card: %d %s", rec.Code, rec.Body)
	}
}

// Nobody prints a check where they were not given: no key, a key that
// only reads the books, and a stranger's key are refused, and the
// stranger is told the account is not there.
func TestNobodyPrintsChecksWhereTheyWereNotGiven(t *testing.T) {
	t.Parallel()

	s := newTranslatingSite(t)
	e := newEstate(t, s.h, s.sent)
	acct := strings.TrimPrefix(e.account, "/accounts/")

	stranger := signUp(t, s.h, s.sent, "stranger@example.org")
	strangers := keyFor(t, stranger, "Their printer", "checks")
	reader := keyFor(t, e.owner, "Claude", "books-read")
	keeper := keyFor(t, e.owner, "Claude Code", "books-keep")

	printed := url.Values{"number": {"1178"}, "amount": {"12.34"}, "payee": {"Hilltop Plumbing"}, "written_on": {"2026-08-05"}, "name": {"check-1178.pdf"}}
	pdf := "%PDF-1.4\n% an invented check\n"

	if rec := s.sendCheck("", acct, printed, pdf); rec.Code != http.StatusUnauthorized {
		t.Errorf("no key: %d", rec.Code)
	}

	if rec := s.sendCheck(reader, acct, printed, pdf); rec.Code != http.StatusForbidden {
		t.Errorf("a reading key: %d", rec.Code)
	}

	for _, path := range []string{"/checks/1178", "/checks", "/payees"} {
		if rec := s.api(http.MethodGet, "/api/v1/accounts/"+acct+path, strangers, ""); rec.Code != http.StatusNotFound {
			t.Errorf("a stranger's %s: %d", path, rec.Code)
		}
	}

	if rec := s.sendCheck(strangers, acct, printed, pdf); rec.Code != http.StatusNotFound {
		t.Errorf("a stranger's check: %d", rec.Code)
	}

	if rec := s.api(http.MethodPost, "/api/v1/accounts/"+acct+"/checks/1178/void", strangers, ""); rec.Code != http.StatusNotFound {
		t.Errorf("a stranger's void: %d", rec.Code)
	}

	if rec := s.sendDocument(strangers, acct, "1178", "x.pdf", pdf); rec.Code != http.StatusNotFound {
		t.Errorf("a stranger's document: %d", rec.Code)
	}

	if got := list(t, s.get(t, "/api/v1/checks/accounts", strangers), "accounts"); len(got) != 0 {
		t.Errorf("a stranger's accounts: %v", got)
	}

	// Keeping the books includes printing checks.
	if rec := s.sendCheck(keeper, acct, printed, pdf); rec.Code != http.StatusCreated {
		t.Errorf("a keeping key: %d %s", rec.Code, rec.Body)
	}
}

// The check printer signs in as a native program: the browser, the
// person's yes on a page that says what its key may do and asks the
// computer's name, and back to a loopback port, where the program trades
// the code for a key that may only send checks and lasts a year. A second
// computer keeps the first's key; the first connecting again replaces
// only its own. A redirect off the computer is refused on our own page.
func TestTheCheckPrinterSignsIn(t *testing.T) {
	t.Parallel()

	s := newTranslatingSite(t)

	const loopback = "http://127.0.0.1:50123/callback"

	asked := func(device string) url.Values {
		return url.Values{
			"response_type": {"code"}, "client_id": {"reconcile-checks"}, "redirect_uri": {loopback},
			"state": {"the-programs-state"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "device_name": {device},
		}
	}

	connect := func(device string) oauth.Token {
		t.Helper()

		form := asked(device)
		form.Set("answer", "allow")

		rec := s.admin.post("/oauth/authorize", form)

		to, err := url.Parse(rec.Header().Get("Location"))
		if rec.Code != http.StatusSeeOther || err != nil || to.Scheme+"://"+to.Host+to.Path != loopback || to.Query().Get("state") != "the-programs-state" {
			t.Fatalf("not sent back to the program: %d %q", rec.Code, rec.Header().Get("Location"))
		}

		rec = s.program("/oauth/token", url.Values{
			"grant_type": {"authorization_code"}, "code": {to.Query().Get("code")}, "client_id": {"reconcile-checks"},
			"redirect_uri": {loopback}, "code_verifier": {verifier},
		})

		var tok oauth.Token
		if err := json.Unmarshal(rec.Body.Bytes(), &tok); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("the trade: %d %s", rec.Code, rec.Body)
		}

		return tok
	}

	page := s.admin.get(authorize(asked("Office")))
	wantBody(t, page, "Let the check printer on this computer work as you?", "Reconcile Checks — Office", `name="device_name"`, "It cannot read your transactions")

	if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "http://127.0.0.1:50123") {
		t.Errorf("the page's policy: %s", csp)
	}

	if strings.Contains(page.Body.String(), `name="reading"`) {
		t.Error("the check printer's page offers reading only")
	}

	office := connect("Office")
	if office.Scope != "checks" || office.ExpiresIn < int64(userbus.UploadKeyLife.Seconds())-60 {
		t.Errorf("the office's token: scope %q, expires_in %d", office.Scope, office.ExpiresIn)
	}

	if rec := s.api(http.MethodGet, "/api/v1/checks/accounts", office.AccessToken, ""); rec.Code != http.StatusOK {
		t.Errorf("the check routes with its key: %d %s", rec.Code, rec.Body)
	}

	if rec := s.api(http.MethodGet, "/api/v1/me", office.AccessToken, ""); rec.Code != http.StatusForbidden {
		t.Errorf("the books with its key: %d", rec.Code)
	}

	// A second computer, and the first again.
	rectory := connect("Rectory")
	again := connect("Office")

	for name, c := range map[string]struct {
		key  string
		want int
	}{"the office's first": {office.AccessToken, http.StatusUnauthorized}, "the rectory's": {rectory.AccessToken, http.StatusOK}, "the office's again": {again.AccessToken, http.StatusOK}} {
		if rec := s.api(http.MethodGet, "/api/v1/checks/accounts", c.key, ""); rec.Code != c.want {
			t.Errorf("%s key: %d, want %d", name, rec.Code, c.want)
		}
	}

	wantBody(t, s.admin.get("/account/keys"), "Reconcile Checks — Office", "Reconcile Checks — Rectory", "connected from the check printer")

	// Off the computer, or localhost: refused here, and nothing sent.
	for _, to := range []string{"https://somewhere.invalid/callback", "http://localhost:50123/callback"} {
		q := asked("Office")
		q.Set("redirect_uri", to)

		if rec := s.admin.get(authorize(q)); rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
			t.Errorf("redirect %s: %d %q", to, rec.Code, rec.Header().Get("Location"))
		}
	}
}
