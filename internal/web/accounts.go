package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/acar-black-box/acar-server/internal/auth"
)

const accountsPath = "/comptes"

// linkView is a link of an Invitation or a Réinitialisation, shown once.
type linkView struct {
	Reset   bool   // a Réinitialisation, not an Invitation
	URL     string // the whole link, to copy
	Role    auth.Role
	Mention string
	Account string
	Expires time.Time
}

// accountsView is what the Accounts page shows.
type accountsView struct {
	Open        []auth.AccountInfo
	Closed      []auth.AccountInfo
	Invitations []auth.Invitation
	Now         time.Time
}

func roleLabel(r auth.Role) string {
	if r == auth.RoleAdmin {
		return "Admin"
	}
	return "Lecteur"
}

func (s *server) accountList(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	s.renderAccounts(w, r, acc, http.StatusOK, "")
}

// renderAccounts shows the Accounts page, with why an action was refused if so.
func (s *server) renderAccounts(w http.ResponseWriter, r *http.Request, acc auth.Account, status int, refusal string) {
	all, err := s.accounts.Accounts(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	invitations, err := s.accounts.Invitations(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view := &accountsView{Invitations: invitations, Now: s.now()}
	for _, a := range all {
		if a.Closed() {
			view.Closed = append(view.Closed, a)
		} else {
			view.Open = append(view.Open, a)
		}
	}
	s.render(w, r, status, "accounts", pageData{Account: &acc, AccountList: view, Error: refusal})
}

// invite shows the form of a new Invitation, then its link, once.
func (s *server) invite(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	if r.Method == http.MethodGet {
		s.render(w, r, http.StatusOK, "invite", pageData{Account: &acc, Role: auth.RoleReader})
		return
	}
	role, mention := auth.Role(r.PostFormValue("role")), r.PostFormValue("mention")
	l, err := s.accounts.Invite(r.Context(), acc, role, mention)
	var invalid auth.InvalidError
	switch {
	case errors.As(err, &invalid):
		s.render(w, r, http.StatusBadRequest, "invite", pageData{Account: &acc, Role: role, Mention: mention, Error: string(invalid)})
	case errors.Is(err, auth.ErrNotAdmin):
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
	case err != nil:
		s.internalError(w, r, err)
	default:
		s.showLink(w, r, acc, &linkView{URL: requestAddress(r) + "/invitation/" + l.Token, Role: l.Role, Mention: l.Mention, Expires: l.Expires})
	}
}

func (s *server) showLink(w http.ResponseWriter, r *http.Request, acc auth.Account, l *linkView) {
	s.render(w, r, http.StatusOK, "link", pageData{Account: &acc, Link: l})
}

// pathID reads the id in the address, or answers that there is nothing there.
func (s *server) pathID(w http.ResponseWriter, r *http.Request, acc auth.Account) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return 0, false
	}
	return id, true
}

func (s *server) renewInvitation(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	id, ok := s.pathID(w, r, acc)
	if !ok {
		return
	}
	l, err := s.accounts.RenewInvitation(r.Context(), acc, id)
	switch {
	case errors.Is(err, auth.ErrNoInvitation):
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
	case err != nil:
		s.internalError(w, r, err)
	default:
		s.showLink(w, r, acc, &linkView{URL: requestAddress(r) + "/invitation/" + l.Token, Role: l.Role, Mention: l.Mention, Expires: l.Expires})
	}
}

func (s *server) cancelInvitation(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	id, ok := s.pathID(w, r, acc)
	if !ok {
		return
	}
	err := s.accounts.CancelInvitation(r.Context(), acc, id)
	switch {
	case errors.Is(err, auth.ErrNoInvitation):
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
	case err != nil:
		s.internalError(w, r, err)
	default:
		redirect(w, accountsPath)
	}
}

// acceptInvitation is the public page of an Invitation's link: whoever opens
// it chooses a username and a password, and is logged in.
func (s *server) acceptInvitation(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	inv, err := s.accounts.InvitationFor(r.Context(), token)
	if errors.Is(err, auth.ErrLinkInvalid) {
		s.render(w, r, http.StatusNotFound, "linkinvalid", pageData{})
		return
	} else if err != nil {
		s.internalError(w, r, err)
		return
	}
	data := pageData{Role: inv.Role, Token: token}
	if r.Method == http.MethodGet {
		s.render(w, r, http.StatusOK, "invitation", data)
		return
	}
	data.Username = r.PostFormValue("username")
	_, sess, err := s.accounts.Accept(r.Context(), token, data.Username,
		r.PostFormValue("password"), r.PostFormValue("password_confirm"))
	switch {
	case errors.Is(err, auth.ErrLinkInvalid):
		s.render(w, r, http.StatusNotFound, "linkinvalid", pageData{})
	case err != nil:
		s.formError(w, r, "invitation", data, err)
	default:
		s.setSessionCookie(w, r, sess)
		redirect(w, "/")
	}
}

// refuseAction answers an action on an Account that failed: the Accounts
// page says why when the rules forbid it.
func (s *server) refuseAction(w http.ResponseWriter, r *http.Request, acc auth.Account, err error) {
	var invalid auth.InvalidError
	switch {
	case errors.Is(err, auth.ErrNoAccount), errors.Is(err, auth.ErrNotAdmin):
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
	case errors.Is(err, auth.ErrLastAdmin), errors.Is(err, auth.ErrSelf):
		s.renderAccounts(w, r, acc, http.StatusConflict, string(err.(auth.InvalidError)))
	case errors.As(err, &invalid):
		s.renderAccounts(w, r, acc, http.StatusBadRequest, string(invalid))
	default:
		s.internalError(w, r, err)
	}
}

func (s *server) changeRole(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	id, ok := s.pathID(w, r, acc)
	if !ok {
		return
	}
	if err := s.accounts.ChangeRole(r.Context(), acc, id, auth.Role(r.PostFormValue("role"))); err != nil {
		s.refuseAction(w, r, acc, err)
		return
	}
	redirect(w, accountsPath)
}

// createReset makes a Réinitialisation of an Account and shows its link, once.
func (s *server) createReset(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	id, ok := s.pathID(w, r, acc)
	if !ok {
		return
	}
	l, err := s.accounts.CreateReset(r.Context(), acc, id)
	if err != nil {
		s.refuseAction(w, r, acc, err)
		return
	}
	s.showLink(w, r, acc, &linkView{Reset: true, URL: requestAddress(r) + "/reinitialisation/" + l.Token, Account: l.Account, Expires: l.Expires})
}

// closeAccount asks the Admin to confirm the Closure of an Account, then
// carries it out.
func (s *server) closeAccount(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	id, ok := s.pathID(w, r, acc)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		target, err := s.accounts.Get(r.Context(), id)
		if errors.Is(err, auth.ErrNoAccount) {
			s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
			return
		} else if err != nil {
			s.internalError(w, r, err)
			return
		}
		s.render(w, r, http.StatusOK, "close", pageData{Account: &acc, Target: &target})
		return
	}
	if err := s.accounts.Close(r.Context(), acc, id); err != nil {
		s.refuseAction(w, r, acc, err)
		return
	}
	redirect(w, accountsPath)
}

// useReset is the public page of a Réinitialisation's link: its holder
// chooses a new password, and is logged in.
func (s *server) useReset(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	name, err := s.accounts.ResetFor(r.Context(), token)
	if errors.Is(err, auth.ErrLinkInvalid) {
		s.render(w, r, http.StatusNotFound, "linkinvalid", pageData{})
		return
	} else if err != nil {
		s.internalError(w, r, err)
		return
	}
	data := pageData{Username: name, Token: token}
	if r.Method == http.MethodGet {
		s.render(w, r, http.StatusOK, "reset", data)
		return
	}
	_, sess, err := s.accounts.UseReset(r.Context(), token, r.PostFormValue("password"), r.PostFormValue("password_confirm"))
	switch {
	case errors.Is(err, auth.ErrLinkInvalid):
		s.render(w, r, http.StatusNotFound, "linkinvalid", pageData{})
	case err != nil:
		s.formError(w, r, "reset", data, err)
	default:
		s.setSessionCookie(w, r, sess)
		redirect(w, "/")
	}
}
