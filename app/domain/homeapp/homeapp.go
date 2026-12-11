// Package homeapp is the front page: what this app is, for somebody who has
// just been sent its address, and for somebody signed in, everything they can
// reach.
package homeapp

import (
	"context"
	"embed"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/jroedel/reconcile/app/sdk/mid"
	"github.com/jroedel/reconcile/business/domain/ledger/ledgerbus"
	"github.com/jroedel/reconcile/business/domain/receipt/receiptbus"
	"github.com/jroedel/reconcile/business/domain/tenancy/tenancybus"
	"github.com/jroedel/reconcile/business/types"
	"github.com/jroedel/reconcile/foundation/web"
)

//go:embed templates
var templates embed.FS

// Templates is this app's pages, for page.NewRenderer.
var Templates fs.FS = templates

// Renderer is the part of page.Renderer this app uses.
type Renderer interface {
	Render(w http.ResponseWriter, r *http.Request, status int, name string, data any)
}

// Overviewer is what a signed-in front page lists.
type Overviewer interface {
	Overview(ctx context.Context, actor types.ID) (tenancybus.Overview, error)
}

// view is the front page's data. Overview is empty for somebody signed out.
// Waiter is the receipts waiting for a match (receiptbus): the overview says
// how many, so that a treasurer sees there is matching to do; and the
// person's own checks waiting to be filed under their accounts.
type Waiter interface {
	Waiting(ctx context.Context, actor types.ID) ([]receiptbus.Receipt, error)
	CheckInbox(ctx context.Context, actor types.ID) (receiptbus.CheckInbox, error)
}

// Figurer is the part of ledgerbus the front page uses: beside each
// account and project on its own, how much it has held (issue #106). Those
// in an organization are listed bare here, for the volunteer at the
// counter who wants the receipts button and nothing else; their figures
// are on the organization's page. Those on their own have no other list.
type Figurer interface {
	AccountFigures(ctx context.Context, actor types.ID, ids []types.ID) (map[types.ID]ledgerbus.Figures, error)
	ProjectFigures(ctx context.Context, actor types.ID, ids []types.ID) (map[types.ID]ledgerbus.Figures, error)
}

type view struct {
	Overview tenancybus.Overview
	Waiting  int

	// Welcome is the first visit after signing up: the page says what the
	// site is for before anything else.
	Welcome bool

	// Checks is how many of the person's own checks wait to be filed.
	Checks int

	// AccountFigures and ProjectFigures are for those on their own, by id.
	AccountFigures map[types.ID]ledgerbus.Figures
	ProjectFigures map[types.ID]ledgerbus.Figures
}

// Routes mounts the front page, and /about, what the site is for, which is
// the same words for anybody, signed in or not, and reads nothing.
//
// {$} so that the front page is "/" and nothing else; every other path that
// nothing claims is a 404, not the front page again.
func Routes(mux *http.ServeMux, log *slog.Logger, render Renderer, overview Overviewer, receipts Waiter, figures Figurer) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		var v view

		v.Welcome = r.URL.Query().Get("welcome") != ""

		if u, ok := mid.UserFrom(r.Context()); ok {
			ov, err := overview.Overview(r.Context(), u.ID)
			if err != nil {
				log.Error("the overview could not be read", "request_id", web.RequestIDFrom(r.Context()), "error", err)
				http.Error(w, "Something went wrong at our end. Please try again in a few minutes.", http.StatusInternalServerError)

				return
			}

			v.Overview = ov

			// A count that cannot be read is a line missing from the page,
			// not a page that fails.
			if waiting, err := receipts.Waiting(r.Context(), u.ID); err == nil {
				v.Waiting = len(waiting)
			} else {
				log.Error("the waiting receipts could not be read", "request_id", web.RequestIDFrom(r.Context()), "error", err)
			}

			if checks, err := receipts.CheckInbox(r.Context(), u.ID); err == nil {
				v.Checks = len(checks.Waiting)
			} else {
				log.Error("the person's own checks could not be read", "request_id", web.RequestIDFrom(r.Context()), "error", err)
			}

			var accounts, projects []types.ID
			for _, a := range ov.Accounts {
				accounts = append(accounts, a.ID)
			}

			for _, p := range ov.Projects {
				projects = append(projects, p.ID)
			}

			if v.AccountFigures, err = figures.AccountFigures(r.Context(), u.ID, accounts); err != nil {
				log.Error("the accounts' figures could not be read", "request_id", web.RequestIDFrom(r.Context()), "error", err)
			}

			if v.ProjectFigures, err = figures.ProjectFigures(r.Context(), u.ID, projects); err != nil {
				log.Error("the projects' figures could not be read", "request_id", web.RequestIDFrom(r.Context()), "error", err)
			}
		}

		render.Render(w, r, http.StatusOK, "index", v)
	})

	mux.HandleFunc("GET /about", func(w http.ResponseWriter, r *http.Request) {
		render.Render(w, r, http.StatusOK, "about", nil)
	})
}
