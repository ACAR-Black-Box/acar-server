// Package web serves the web interface: pages rendered by the server, in
// French, at the root of an address (never under a sub-path).
package web

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/devices"
	"github.com/acar-black-box/acar-server/internal/recordings"
)

//go:embed templates static
var files embed.FS

const (
	cookieName   = "acar_session"
	passwordPath = "/compte/mot-de-passe"
	maxFormBytes = 16 << 10
)

type server struct {
	audit      *audit.Log
	accounts   *auth.Service
	devices    *devices.Service
	recordings *recordings.Service
	now        func() time.Time
	logger     *slog.Logger
	pages      map[string]*template.Template
}

// pageData is what every page template receives.
type pageData struct {
	Account    *auth.Account // the logged-in account, if any
	Username   string        // a username to type again in a refused form
	Next       string        // the page to go to after login
	Error      string        // why a form was refused: a code the "error" template turns into a message
	RetryAfter int           // seconds to wait, for the "throttled" error

	Devices     []devices.Device // the Devices page's list
	Device      *devices.Device  // the Device a page is about
	Fingerprint string           // of the server's public key
	Name        string           // a Device name to type again in a refused form
	Address     string           // the address the phone will use, in the pairing form
	Pairing     *pairingView     // the Pairing just made, with its QR code

	List     *listView     // the home page's list of Recordings
	Playback *playbackView // the Recording a playback page plays

	AccountList *accountsView     // the Accounts page
	Link        *linkView         // a link to hand over, shown once
	Role        auth.Role         // of an Invitation
	Mention     string            // of an Invitation, to type again in a refused form
	Token       string            // of the link a public page was opened with
	Target      *auth.AccountInfo // the Account a confirmation page is about
	Deletion    *trashRow         // the Recording a confirmation of Deletion is about
	Trash       []trashRow        // the Trash's list
	Journal     *journalView      // a page of the audit log
}

// Handler serves the web interface. Every response carries the security
// headers, and every request but GET and HEAD must come from the server's
// own pages.
func Handler(log *audit.Log, svc *auth.Service, devs *devices.Service, recs *recordings.Service, now func() time.Time, logger *slog.Logger) http.Handler {
	s := &server{audit: log, accounts: svc, devices: devs, recordings: recs, now: now, logger: logger, pages: make(map[string]*template.Template)}
	for _, name := range []string{"setup", "login", "home", "password", "notfound", "failure",
		"devices", "pair", "pairing", "revoke", "recording",
		"accounts", "invite", "link", "invitation", "linkinvalid", "close", "reset", "delete", "trash", "journal"} {
		s.pages[name] = template.Must(template.New("").Funcs(funcs).
			ParseFS(files, "templates/base.html", "templates/"+name+".html"))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /setup", s.setup)
	mux.HandleFunc("POST /setup", s.setup)
	mux.HandleFunc("GET /login", s.login)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.withAccount(s.logout))
	mux.HandleFunc("GET "+passwordPath, s.withAccount(s.password))
	mux.HandleFunc("POST "+passwordPath, s.withAccount(s.password))
	mux.HandleFunc("GET /{$}", s.withAccount(s.home))
	mux.HandleFunc("GET "+devicesPath, s.withAdmin(s.deviceList))
	mux.HandleFunc("GET "+devicesPath+"/appairer", s.withAdmin(s.pair))
	mux.HandleFunc("POST "+devicesPath+"/appairer", s.withAdmin(s.pair))
	mux.HandleFunc("GET "+devicesPath+"/appairages/{id}/etat", s.withAdmin(s.pairingState))
	mux.HandleFunc("GET "+devicesPath+"/{id}/revoquer", s.withAdmin(s.revoke))
	mux.HandleFunc("POST "+devicesPath+"/{id}/revoquer", s.withAdmin(s.revoke))
	mux.HandleFunc("GET "+accountsPath, s.withAdmin(s.accountList))
	mux.HandleFunc("GET "+accountsPath+"/inviter", s.withAdmin(s.invite))
	mux.HandleFunc("POST "+accountsPath+"/inviter", s.withAdmin(s.invite))
	mux.HandleFunc("POST "+accountsPath+"/invitations/{id}/renouveler", s.withAdmin(s.renewInvitation))
	mux.HandleFunc("POST "+accountsPath+"/invitations/{id}/annuler", s.withAdmin(s.cancelInvitation))
	mux.HandleFunc("POST "+accountsPath+"/{id}/role", s.withAdmin(s.changeRole))
	mux.HandleFunc("POST "+accountsPath+"/{id}/reinitialiser", s.withAdmin(s.createReset))
	mux.HandleFunc("GET "+accountsPath+"/{id}/fermer", s.withAdmin(s.closeAccount))
	mux.HandleFunc("POST "+accountsPath+"/{id}/fermer", s.withAdmin(s.closeAccount))
	mux.HandleFunc("GET /reinitialisation/{token}", s.useReset)
	mux.HandleFunc("POST /reinitialisation/{token}", s.useReset)
	mux.HandleFunc("GET /invitation/{token}", s.acceptInvitation)
	mux.HandleFunc("POST /invitation/{token}", s.acceptInvitation)
	mux.HandleFunc("GET "+recordingsPath+"/{uuid}", s.withAccount(s.playback))
	mux.HandleFunc("GET "+recordingsPath+"/{uuid}/lecture.m3u8", s.withAccount(s.playlist))
	mux.HandleFunc("GET "+recordingsPath+"/{uuid}/init/{file}", s.withAccount(s.initSegment))
	mux.HandleFunc("GET "+recordingsPath+"/{uuid}/segments/{file}", s.withAccount(s.fragment))
	mux.HandleFunc("GET "+recordingsPath+"/{uuid}/etat", s.withAccount(s.recordingState))
	mux.HandleFunc("GET "+recordingsPath+"/{uuid}/telecharger", s.withAccount(s.download))
	mux.HandleFunc("GET "+recordingsPath+"/{uuid}/supprimer", s.withAdmin(s.deleteRecording))
	mux.HandleFunc("POST "+recordingsPath+"/{uuid}/supprimer", s.withAdmin(s.deleteRecording))
	mux.HandleFunc("POST "+recordingsPath+"/{uuid}/restaurer", s.withAdmin(s.restoreRecording))
	mux.HandleFunc("GET "+trashPath, s.withAdmin(s.trash))
	mux.HandleFunc("GET "+journalPath, s.withAdmin(s.journal))
	for _, name := range []string{"style.css", "pairing.js", "copy.js", "recordings.js", "playback.js", "hls.light.min.js", "hls.js-LICENSE"} {
		mux.HandleFunc("GET /static/"+name, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, files, "static/"+name)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{})
	})
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// Media from blob: is what Media Source Extensions play; hls.js runs
		// without its worker, so that no worker comes from blob:.
		h.Set("Content-Security-Policy", "default-src 'self'; media-src 'self' blob:; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) setup(w http.ResponseWriter, r *http.Request) {
	needed, err := s.accounts.NeedsSetup(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !needed {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{})
		return
	}
	if r.Method == http.MethodGet {
		s.render(w, r, http.StatusOK, "setup", pageData{})
		return
	}
	username := r.PostFormValue("username")
	_, sess, err := s.accounts.Setup(r.Context(), r.PostFormValue("code"), username,
		r.PostFormValue("password"), r.PostFormValue("password_confirm"))
	switch {
	case errors.Is(err, auth.ErrSetupClosed):
		s.render(w, r, http.StatusNotFound, "notfound", pageData{})
	case err != nil:
		s.formError(w, r, "setup", pageData{Username: username}, err)
	default:
		s.setSessionCookie(w, r, sess)
		redirect(w, "/")
	}
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	needed, err := s.accounts.NeedsSetup(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if needed {
		redirect(w, "/setup")
		return
	}
	next := r.FormValue("next")
	if !isLocalPath(next) {
		next = ""
	}
	if r.Method == http.MethodGet {
		if c, err := r.Cookie(cookieName); err == nil {
			if _, err := s.accounts.Authenticate(r.Context(), c.Value); err == nil {
				redirect(w, "/")
				return
			}
		}
		s.render(w, r, http.StatusOK, "login", pageData{Next: next})
		return
	}
	username := r.PostFormValue("username")
	_, sess, err := s.accounts.Login(r.Context(), username, r.PostFormValue("password"))
	if err != nil {
		s.formError(w, r, "login", pageData{Username: username, Next: next}, err)
		return
	}
	s.setSessionCookie(w, r, sess)
	if next == "" {
		next = "/"
	}
	redirect(w, next)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request, acc auth.Account, token string) {
	if err := s.accounts.Logout(r.Context(), acc, token); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.clearSessionCookie(w, r)
	redirect(w, "/login")
}

func (s *server) password(w http.ResponseWriter, r *http.Request, acc auth.Account, token string) {
	if r.Method == http.MethodGet {
		s.render(w, r, http.StatusOK, "password", pageData{Account: &acc})
		return
	}
	err := s.accounts.ChangePassword(r.Context(), acc, token, r.PostFormValue("current_password"),
		r.PostFormValue("new_password"), r.PostFormValue("new_password_confirm"))
	if err != nil {
		s.formError(w, r, "password", pageData{Account: &acc}, err)
		return
	}
	redirect(w, "/")
}

// withAccount lets h run only for a logged-in account. Without a valid
// Session, the browser goes to the login page, which brings it back here;
// an account that must change its password goes to the page for that.
func (s *server) withAccount(h func(http.ResponseWriter, *http.Request, auth.Account, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil {
			s.toLogin(w, r)
			return
		}
		acc, err := s.accounts.Authenticate(r.Context(), c.Value)
		if errors.Is(err, auth.ErrNoSession) {
			s.clearSessionCookie(w, r)
			s.toLogin(w, r)
			return
		} else if err != nil {
			s.internalError(w, r, err)
			return
		}
		if acc.MustChangePassword && r.URL.Path != passwordPath && r.URL.Path != "/logout" {
			redirect(w, passwordPath)
			return
		}
		h(w, r, acc, c.Value)
	}
}

// withAdmin lets h run only for a logged-in Admin; other accounts are told
// the page does not exist.
func (s *server) withAdmin(h func(http.ResponseWriter, *http.Request, auth.Account, string)) http.HandlerFunc {
	return s.withAccount(func(w http.ResponseWriter, r *http.Request, acc auth.Account, token string) {
		if !acc.IsAdmin() {
			s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
			return
		}
		h(w, r, acc, token)
	})
}

// toLogin sends the browser to the login page, or to setup if there is no
// account to log in with.
func (s *server) toLogin(w http.ResponseWriter, r *http.Request) {
	needed, err := s.accounts.NeedsSetup(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if needed {
		redirect(w, "/setup")
		return
	}
	target := "/login"
	if r.Method == http.MethodGet && r.URL.RequestURI() != "/" {
		target += "?next=" + url.QueryEscape(r.URL.RequestURI())
	}
	redirect(w, target)
}

// isLocalPath accepts only a path on this server: one that starts with a
// single slash, so neither "//host" nor "/\host" (which browsers read as
// "//host"), and that holds no control character (which browsers drop).
func isLocalPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, `/\`) {
		return false
	}
	for _, c := range p {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// setSessionCookie gives the browser the Session's token, until the
// Session's absolute limit. The cookie is Secure when the request came over
// HTTPS, directly or through a reverse proxy that says so (ADR 0002).
func (s *server) setSessionCookie(w http.ResponseWriter, r *http.Request, sess auth.Session) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    sess.Token,
		Path:     "/",
		Expires:  sess.Expires,
		MaxAge:   int(sess.Expires.Sub(s.now()).Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

// formError shows the form of page again, saying why it was refused.
func (s *server) formError(w http.ResponseWriter, r *http.Request, page string, data pageData, err error) {
	var throttled *auth.ThrottledError
	var invalid auth.InvalidError
	status := http.StatusBadRequest
	switch {
	case errors.As(err, &throttled):
		status, data.Error = http.StatusTooManyRequests, "throttled"
		data.RetryAfter = int(math.Ceil(throttled.RetryAfter.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(data.RetryAfter))
	case errors.As(err, &invalid):
		data.Error = string(invalid)
	case errors.Is(err, auth.ErrWrongSetupCode):
		data.Error = "wrong_setup_code"
	case errors.Is(err, auth.ErrBadCredentials):
		status, data.Error = http.StatusUnauthorized, "bad_credentials"
	case errors.Is(err, auth.ErrWrongPassword):
		data.Error = "wrong_password"
	case errors.Is(err, auth.ErrBusy):
		status, data.Error = http.StatusServiceUnavailable, "busy"
	default:
		s.internalError(w, r, err)
		return
	}
	s.render(w, r, status, page, data)
}

func (s *server) render(w http.ResponseWriter, r *http.Request, status int, page string, data pageData) {
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, "base", data); err != nil {
		s.logger.Error("web request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

func (s *server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Error("web request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	s.render(w, r, http.StatusInternalServerError, "failure", pageData{})
}

func redirect(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusSeeOther)
}
