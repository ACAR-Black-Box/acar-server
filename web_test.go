package main

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A password long enough for every rule, used wherever its value does not matter.
const alicePassword = "correct horse battery"

// browser plays a web browser against a running server: it keeps cookies
// and does not follow redirects, so tests can check them.
type browser struct {
	t      *testing.T
	s      *runningServer
	client *http.Client
}

func newBrowser(t *testing.T, s *runningServer) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, s: s, client: &http.Client{
		Transport: client.Transport,
		Jar:       jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// page is what the browser received for one request.
type page struct {
	status   int
	header   http.Header
	body     string
	location string // Location header of a redirect
}

func (p page) cookie(name string) *http.Cookie {
	for _, c := range (&http.Response{Header: p.header}).Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (b *browser) do(req *http.Request) page {
	b.t.Helper()
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return page{status: resp.StatusCode, header: resp.Header, body: string(body), location: resp.Header.Get("Location")}
}

func (b *browser) get(path string) page {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodGet, b.s.url+path, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.do(req)
}

// post submits a form from one of the server's own pages, as a browser
// would: it says the request comes from the same site.
func (b *browser) post(path string, form url.Values) page {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodPost, b.s.url+path, strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return b.do(req)
}

var setupCodeLog = regexp.MustCompile(`saisissez le code ([0-9A-Z]{4}-[0-9A-Z]{4}-[0-9A-Z]{4})`)

// setupCodeFromLogs reads the Setup code from the server's logs, as the Operator would.
func setupCodeFromLogs(t *testing.T, s *runningServer) string {
	t.Helper()
	m := setupCodeLog.FindAllStringSubmatch(s.stdout.String(), -1)
	if m == nil {
		t.Fatalf("no setup code in the logs:\n%s", s.stdout)
	}
	return m[len(m)-1][1]
}

func setupForm(code, username, password string) url.Values {
	return url.Values{"code": {code}, "username": {username}, "password": {password}, "password_confirm": {password}}
}

func wantRedirect(t *testing.T, p page, location string) {
	t.Helper()
	if p.status != http.StatusSeeOther || p.location != location {
		t.Fatalf("got %d to %q, want 303 to %q\nbody:\n%s", p.status, p.location, location, p.body)
	}
}

func wantPage(t *testing.T, p page, status int, texts ...string) {
	t.Helper()
	if p.status != status {
		t.Fatalf("got %d (location %q), want %d\nbody:\n%s", p.status, p.location, status, p.body)
	}
	for _, text := range texts {
		if !strings.Contains(p.body, text) {
			t.Errorf("page does not contain %q\nbody:\n%s", text, p.body)
		}
	}
}

func wantLog(t *testing.T, s *runningServer, line string) {
	t.Helper()
	if !strings.Contains(s.stdout.String(), line) {
		t.Errorf("logs do not contain %q:\n%s", line, s.stdout)
	}
}

func TestSetupCreatesFirstAdminAndLogsThemIn(t *testing.T) {
	s := startServer(t, t.TempDir())
	code := setupCodeFromLogs(t, s)
	b := newBrowser(t, s)

	wantPage(t, b.get("/setup"), http.StatusOK, `name="code"`)
	// Typed in lower case, with spaces for dashes: still the right code.
	typed := strings.ToLower(strings.ReplaceAll(code, "-", " "))
	wantRedirect(t, b.post("/setup", setupForm(typed, "alice", alicePassword)), "/")

	wantPage(t, b.get("/"), http.StatusOK,
		"alice", "Aucun enregistrement pour l'instant.", "Changer mon mot de passe", "Se déconnecter")
	wantLog(t, s, `level=INFO msg="first admin created" username=alice`)
}

// setupAlice creates the first Admin, alice, and returns her logged-in browser.
func setupAlice(t *testing.T, s *runningServer) *browser {
	t.Helper()
	b := newBrowser(t, s)
	wantRedirect(t, b.post("/setup", setupForm(setupCodeFromLogs(t, s), "alice", alicePassword)), "/")
	return b
}

func TestWithoutAccountEveryPageLeadsToSetup(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := newBrowser(t, s)

	for _, path := range []string{"/", "/login", "/login?next=%2Fcompte%2Fmot-de-passe", "/compte/mot-de-passe"} {
		wantRedirect(t, b.get(path), "/setup")
	}
}

func TestSetupRefusesWrongCodeAndKeepsUsername(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := newBrowser(t, s)

	p := b.post("/setup", setupForm("ABCD-EFGH-JKMN", "alice", alicePassword))

	wantPage(t, p, http.StatusBadRequest, "code d'installation n'est pas le bon", `value="alice"`)
	if strings.Contains(p.body, alicePassword) {
		t.Error("the refused form shows the password again")
	}
	if p.cookie("acar_session") != nil {
		t.Error("a refused setup set a session cookie")
	}
	wantLog(t, s, `level=WARN msg="wrong setup code"`)
	wantRedirect(t, b.get("/"), "/setup") // still no account
}

func TestSetupClosesForGoodOnceAnAccountExists(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	code := setupCodeFromLogs(t, s)
	setupAlice(t, s)
	other := newBrowser(t, s)

	wantPage(t, other.get("/setup"), http.StatusNotFound, "Introuvable")
	wantPage(t, other.post("/setup", setupForm(code, "mallory", alicePassword)), http.StatusNotFound)
	wantRedirect(t, other.get("/"), "/login")

	if err := s.stop(t); err != nil {
		t.Fatal(err)
	}
	restarted := startServerWithClock(t, dataDir, s.clock)
	if setupCodeLog.MatchString(restarted.stdout.String()) {
		t.Errorf("the restarted server logged a setup code although an account exists:\n%s", restarted.stdout)
	}
	wantPage(t, newBrowser(t, restarted).get("/setup"), http.StatusNotFound)
}

func TestRestartBeforeSetupMakesANewCode(t *testing.T) {
	dataDir := t.TempDir()
	first := startServer(t, dataDir)
	oldCode := setupCodeFromLogs(t, first)
	if err := first.stop(t); err != nil {
		t.Fatal(err)
	}

	s := startServerWithClock(t, dataDir, first.clock)
	newCode := setupCodeFromLogs(t, s)

	if newCode == oldCode {
		t.Fatalf("the restarted server logged the same code %s", oldCode)
	}
	b := newBrowser(t, s)
	wantPage(t, b.post("/setup", setupForm(oldCode, "alice", alicePassword)), http.StatusBadRequest)
	wantRedirect(t, b.post("/setup", setupForm(newCode, "alice", alicePassword)), "/")
}

func TestSetupCodeLogLineIsAWarning(t *testing.T) {
	s := startServer(t, t.TempDir())

	wantLog(t, s, `level=WARN msg="Aucun compte. Ouvrez /setup sur ce serveur et saisissez le code `+setupCodeFromLogs(t, s)+`."`)
}

func TestConcurrentSetupsCreateOneAdmin(t *testing.T) {
	s := startServer(t, t.TempDir())
	code := setupCodeFromLogs(t, s)

	names := []string{"alice", "bob", "carol", "dave"}
	results := make([]page, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = newBrowser(t, s).post("/setup", setupForm(code, name, alicePassword))
		}()
	}
	wg.Wait()

	created := 0
	for i, p := range results {
		switch p.status {
		case http.StatusSeeOther:
			created++
		case http.StatusNotFound:
		default:
			t.Errorf("setup by %s answered %d, want 303 or 404", names[i], p.status)
		}
	}
	if created != 1 {
		t.Fatalf("%d setups succeeded, want exactly 1", created)
	}
	if n := strings.Count(s.stdout.String(), `msg="first admin created"`); n != 1 {
		t.Errorf("logged %d first admin creations, want 1", n)
	}
}

func TestSetupRefusesInvalidUsernameOrPassword(t *testing.T) {
	s := startServer(t, t.TempDir())
	code := setupCodeFromLogs(t, s)
	b := newBrowser(t, s)
	cases := []struct {
		name               string
		username, password string
		confirm            string
		want               string
	}{
		{"empty username", "", alicePassword, alicePassword, "Le nom d'utilisateur doit"},
		{"username with a space", "alice smith", alicePassword, alicePassword, "Le nom d'utilisateur doit"},
		{"username with an accent", "élise", alicePassword, alicePassword, "Le nom d'utilisateur doit"},
		{"username too long", strings.Repeat("a", 65), alicePassword, alicePassword, "Le nom d'utilisateur doit"},
		{"password of 11 characters", "alice", "ééééééééééé", "ééééééééééé", "au moins 12 caractères"},
		{"password of 257 characters", "alice", strings.Repeat("x", 257), strings.Repeat("x", 257), "au plus 256 caractères"},
		{"confirmation differs", "alice", alicePassword, alicePassword + "!", "ne sont pas identiques"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			form := url.Values{"code": {code}, "username": {tc.username}, "password": {tc.password}, "password_confirm": {tc.confirm}}
			wantPage(t, b.post("/setup", form), http.StatusBadRequest, tc.want)
		})
	}

	// The limits themselves are accepted: 64 characters of every allowed
	// kind, and 12 characters counted as such, not as bytes.
	name := "Al.i_c-e9" + strings.Repeat("x", 55)
	wantRedirect(t, b.post("/setup", setupForm(code, name, "éééééééééééé")), "/")
}

func TestSetupCodeGuessesAreThrottled(t *testing.T) {
	s := startServer(t, t.TempDir())
	code := setupCodeFromLogs(t, s)
	b := newBrowser(t, s)
	wrong := setupForm("ABCD-EFGH-JKMN", "alice", alicePassword)

	for range 5 {
		wantPage(t, b.post("/setup", wrong), http.StatusBadRequest, "n'est pas le bon")
	}
	// Even the right code is refused, unchecked, until the delay has passed.
	p := b.post("/setup", setupForm(code, "alice", alicePassword))
	wantPage(t, p, http.StatusTooManyRequests, "Réessayez dans 1 seconde.")
	if got := p.header.Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
	wantLog(t, s, `level=WARN msg="setup attempt throttled"`)

	s.clock.Advance(time.Second)
	wantRedirect(t, b.post("/setup", setupForm(code, "alice", alicePassword)), "/")
}

func loginForm(username, password string) url.Values {
	return url.Values{"username": {username}, "password": {password}}
}

func TestLoginIgnoresUsernameCase(t *testing.T) {
	s := startServer(t, t.TempDir())
	setupAlice(t, s)
	b := newBrowser(t, s)

	wantPage(t, b.get("/login"), http.StatusOK, `name="username"`, `name="password"`)
	wantRedirect(t, b.post("/login", loginForm("ALICE", alicePassword)), "/")

	wantPage(t, b.get("/"), http.StatusOK, "alice")
	wantLog(t, s, `level=INFO msg="login succeeded" username=alice`)
	wantRedirect(t, b.get("/login"), "/") // already logged in
}

func TestWrongUsernameAndWrongPasswordLookAlike(t *testing.T) {
	s := startServer(t, t.TempDir())
	setupAlice(t, s)
	b := newBrowser(t, s)

	wrongPassword := b.post("/login", loginForm("alice", "not her password"))
	unknownUser := b.post("/login", loginForm("bob", alicePassword))

	for _, p := range []page{wrongPassword, unknownUser} {
		wantPage(t, p, http.StatusUnauthorized, "Nom d'utilisateur ou mot de passe incorrect.")
		if p.cookie("acar_session") != nil {
			t.Error("a failed login set a session cookie")
		}
	}
	if strings.ReplaceAll(unknownUser.body, "bob", "alice") != wrongPassword.body {
		t.Errorf("the two refusals differ beyond the username:\n%s\n---\n%s", wrongPassword.body, unknownUser.body)
	}
	wantPage(t, wrongPassword, http.StatusUnauthorized, `value="alice"`)
	wantLog(t, s, `level=WARN msg="login failed" username=alice`)
	wantLog(t, s, `level=WARN msg="login failed" username=bob`)
	if strings.Contains(s.stdout.String(), "not her password") {
		t.Error("a password appears in the logs")
	}
}

func TestLoginFailuresAreThrottledWithoutLockingOut(t *testing.T) {
	s := startServer(t, t.TempDir())
	setupAlice(t, s)
	attacker := newBrowser(t, s)

	for range 5 {
		wantPage(t, attacker.post("/login", loginForm("alice", "guess guess guess")), http.StatusUnauthorized)
	}
	// From the 5th failure on, each attempt waits a delay that doubles, up to a minute.
	for _, delay := range []int{1, 2, 4, 8, 16, 32, 60, 60} {
		wantPage(t, attacker.post("/login", loginForm("ALICE", alicePassword)), http.StatusTooManyRequests,
			"Réessayez dans "+strconv.Itoa(delay)+" seconde")
		s.clock.Advance(time.Duration(delay)*time.Second - time.Millisecond)
		wantPage(t, attacker.post("/login", loginForm("alice", alicePassword)), http.StatusTooManyRequests)
		s.clock.Advance(time.Millisecond)
		wantPage(t, attacker.post("/login", loginForm("alice", "guess guess guess")), http.StatusUnauthorized)
	}
	wantLog(t, s, `level=WARN msg="login attempt throttled" username=ALICE`)

	// Other usernames are not slowed down.
	wantPage(t, newBrowser(t, s).post("/login", loginForm("bob", "guess guess guess")), http.StatusUnauthorized)

	// Alice still gets in once the delay has passed, which starts her afresh.
	s.clock.Advance(time.Minute)
	alice := newBrowser(t, s)
	wantRedirect(t, alice.post("/login", loginForm("alice", alicePassword)), "/")
	wantPage(t, alice.post("/login", loginForm("alice", "one typo")), http.StatusUnauthorized)
	wantRedirect(t, alice.post("/login", loginForm("alice", alicePassword)), "/")
}

func TestLoginReturnsToTheRequestedPage(t *testing.T) {
	s := startServer(t, t.TempDir())
	setupAlice(t, s)
	b := newBrowser(t, s)

	wantRedirect(t, b.get("/"), "/login")
	wantRedirect(t, b.get("/compte/mot-de-passe?x=1"), "/login?next=%2Fcompte%2Fmot-de-passe%3Fx%3D1")
	wantPage(t, b.get("/login?next=%2Fcompte%2Fmot-de-passe%3Fx%3D1"), http.StatusOK,
		`name="next" value="/compte/mot-de-passe?x=1"`)

	form := loginForm("alice", alicePassword)
	form.Set("next", "/compte/mot-de-passe?x=1")
	wantRedirect(t, b.post("/login", form), "/compte/mot-de-passe?x=1")
}

func TestLoginNeverReturnsToAnotherSite(t *testing.T) {
	s := startServer(t, t.TempDir())
	setupAlice(t, s)

	for _, next := range []string{"//evil.example/", `/\evil.example/`, "https://evil.example/", "evil.example", "/\t/evil.example/"} {
		b := newBrowser(t, s)
		if p := b.get("/login?next=" + url.QueryEscape(next)); strings.Contains(p.body, "evil.example") {
			t.Errorf("the login page carries next=%q along", next)
		}
		form := loginForm("alice", alicePassword)
		form.Set("next", next)
		wantRedirect(t, b.post("/login", form), "/")
	}
}

const day = 24 * time.Hour

func TestSessionExpiresAfterSevenDaysWithoutVisit(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)

	s.clock.Advance(7*day - time.Second)
	wantPage(t, b.get("/"), http.StatusOK, "alice")

	s.clock.Advance(7*day - time.Second) // a week since the last visit, less a second
	wantPage(t, b.get("/"), http.StatusOK, "alice")

	s.clock.Advance(7 * day)
	p := b.get("/compte/mot-de-passe")
	wantRedirect(t, p, "/login?next=%2Fcompte%2Fmot-de-passe")
	if c := p.cookie("acar_session"); c == nil || c.MaxAge >= 0 {
		t.Errorf("the expired session's cookie was not cleared: %v", c)
	}
}

func TestSessionEndsThirtyDaysAfterLoginEvenWhenUsedDaily(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)

	for range 29 {
		s.clock.Advance(day)
		wantPage(t, b.get("/"), http.StatusOK, "alice")
	}
	s.clock.Advance(day - time.Second)
	wantPage(t, b.get("/"), http.StatusOK, "alice")

	s.clock.Advance(time.Second)
	wantRedirect(t, b.get("/"), "/login")
}

func TestLogoutMakesTheCookieUseless(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	stolen := b.client.Jar.Cookies(&url.URL{Scheme: "http", Host: s.addr})

	p := b.post("/logout", nil)

	wantRedirect(t, p, "/login")
	if c := p.cookie("acar_session"); c == nil || c.MaxAge >= 0 {
		t.Errorf("logout did not clear the cookie: %v", c)
	}
	wantLog(t, s, `level=INFO msg=logout username=alice`)
	wantRedirect(t, b.get("/"), "/login")

	replay := newBrowser(t, s)
	replay.client.Jar.SetCookies(&url.URL{Scheme: "http", Host: s.addr}, stolen)
	wantRedirect(t, replay.get("/"), "/login")
}

func TestLogoutIsNeverAGetLink(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)

	if p := b.get("/logout"); p.status < 400 {
		t.Errorf("GET /logout = %d, want an error", p.status)
	}
	wantPage(t, b.get("/"), http.StatusOK, `<form method="post" action="/logout">`) // still logged in
}

func TestSessionSurvivesRestart(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	b := setupAlice(t, s)
	if err := s.stop(t); err != nil {
		t.Fatal(err)
	}

	restarted := startServerWithClock(t, dataDir, s.clock)
	b.s = restarted
	b.client.Jar.SetCookies(&url.URL{Scheme: "http", Host: restarted.addr},
		b.client.Jar.Cookies(&url.URL{Scheme: "http", Host: s.addr}))

	wantPage(t, b.get("/"), http.StatusOK, "alice")
}

func TestSessionCookieAttributes(t *testing.T) {
	s := startServer(t, t.TempDir())
	p := newBrowser(t, s).post("/setup", setupForm(setupCodeFromLogs(t, s), "alice", alicePassword))

	c := p.cookie("acar_session")
	if c == nil {
		t.Fatal("no session cookie after setup")
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Secure {
		t.Errorf("cookie = %s, want HttpOnly, SameSite=Lax, Path=/, not Secure over plain HTTP", p.header.Get("Set-Cookie"))
	}
	// It outlives the browser, until the Session's absolute limit.
	if c.MaxAge != int((30 * day).Seconds()) {
		t.Errorf("cookie Max-Age = %d, want 30 days", c.MaxAge)
	}
	if want := s.clock.Now().Add(30 * day); !c.Expires.Equal(want) {
		t.Errorf("cookie Expires = %v, want %v", c.Expires, want)
	}
}

func TestSessionCookieIsSecureBehindAnHTTPSProxy(t *testing.T) {
	s := startServer(t, t.TempDir())
	setupAlice(t, s)
	for _, proto := range []string{"https", "HTTPS", "https, http"} {
		b := newBrowser(t, s)
		req, _ := http.NewRequest(http.MethodPost, s.url+"/login", strings.NewReader(loginForm("alice", alicePassword).Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-Proto", proto)

		c := b.do(req).cookie("acar_session")

		if c == nil || !c.Secure {
			t.Errorf("X-Forwarded-Proto: %s gave cookie %v, want Secure", proto, c)
		}
	}
}

func TestPostFromAnotherSiteIsRefused(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	forged := func(header, value string) page {
		req, _ := http.NewRequest(http.MethodPost, s.url+"/logout", nil)
		req.Header.Set(header, value)
		return b.do(req)
	}

	if p := forged("Sec-Fetch-Site", "cross-site"); p.status != http.StatusForbidden {
		t.Errorf("POST /logout with Sec-Fetch-Site: cross-site = %d, want 403", p.status)
	}
	if p := forged("Origin", "http://evil.example"); p.status != http.StatusForbidden {
		t.Errorf("POST /logout with Origin: http://evil.example = %d, want 403", p.status)
	}
	wantPage(t, b.get("/"), http.StatusOK, "alice") // still logged in
}

func TestPagesCarrySecurityHeaders(t *testing.T) {
	s := startServer(t, t.TempDir())
	anonymous := newBrowser(t, s)
	setupPage := anonymous.get("/setup")
	b := setupAlice(t, s)

	pages := map[string]page{
		"setup":    setupPage,
		"login":    anonymous.get("/login"),
		"home":     b.get("/"),
		"password": b.get("/compte/mot-de-passe"),
	}
	for name, p := range pages {
		for header, want := range map[string]string{
			"Content-Security-Policy": "default-src 'self'; media-src 'self' blob:; frame-ancestors 'none'",
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "same-origin",
			"Cache-Control":           "no-store",
		} {
			if got := p.header.Get(header); got != want {
				t.Errorf("%s page: %s = %q, want %q", name, header, got, want)
			}
		}
		if p.header.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s page sets HSTS, which is the HTTPS proxy's business (ADR 0001)", name)
		}
	}
	wantPage(t, b.get("/static/style.css"), http.StatusOK, "body")
}

func passwordForm(current, password string) url.Values {
	return url.Values{"current_password": {current}, "new_password": {password}, "new_password_confirm": {password}}
}

// login opens a new browser logged in as username.
func login(t *testing.T, s *runningServer, username, password string) *browser {
	t.Helper()
	b := newBrowser(t, s)
	wantRedirect(t, b.post("/login", loginForm(username, password)), "/")
	return b
}

func TestChangingPasswordEndsOtherSessionsOnly(t *testing.T) {
	s := startServer(t, t.TempDir())
	here := setupAlice(t, s)
	elsewhere := login(t, s, "alice", alicePassword)
	const newPassword = "a brand new passphrase"

	wantPage(t, here.get("/compte/mot-de-passe"), http.StatusOK, `name="current_password"`)
	wantRedirect(t, here.post("/compte/mot-de-passe", passwordForm(alicePassword, newPassword)), "/")

	wantPage(t, here.get("/"), http.StatusOK, "alice")
	wantRedirect(t, elsewhere.get("/"), "/login")
	wantLog(t, s, `level=INFO msg="password changed" username=alice`)
	wantPage(t, newBrowser(t, s).post("/login", loginForm("alice", alicePassword)), http.StatusUnauthorized)
	login(t, s, "alice", newPassword)
}

func TestChangingPasswordChecksTheCurrentOneAndTheRules(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	cases := []struct {
		name string
		form url.Values
		want string
	}{
		{"wrong current password", passwordForm("not her password", "a brand new passphrase"), "Le mot de passe actuel est incorrect."},
		{"too short", passwordForm(alicePassword, "short"), "au moins 12 caractères"},
		{"too long", passwordForm(alicePassword, strings.Repeat("x", 257)), "au plus 256 caractères"},
		{"confirmation differs", url.Values{"current_password": {alicePassword},
			"new_password": {"a brand new passphrase"}, "new_password_confirm": {"a brand new passphrasE"}}, "ne sont pas identiques"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := b.post("/compte/mot-de-passe", tc.form)
			wantPage(t, p, http.StatusBadRequest, tc.want)
			if strings.Contains(p.body, alicePassword) {
				t.Error("the refused form shows a password again")
			}
		})
	}
	login(t, s, "alice", alicePassword) // unchanged
}

// runResetPassword runs the reset-password command on dataDir, as the Operator
// would while the server runs, and returns its output and error.
func runResetPassword(t *testing.T, dataDir string, args ...string) (string, error) {
	t.Helper()
	out := &syncBuffer{}
	env := envFrom(map[string]string{"ACAR_DATA_DIR": dataDir, "ACAR_LISTEN": freeAddr(t)})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := run(ctx, append([]string{"reset-password"}, args...), env, out, time.Now)
	return out.String(), err
}

var temporaryPassword = regexp.MustCompile(`Mot de passe temporaire de (\S+) : (\S+)`)

func TestResetPasswordForcesANewPasswordAndEndsSessions(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	old := setupAlice(t, s)

	out, err := runResetPassword(t, dataDir, "ALICE")

	if err != nil {
		t.Fatalf("reset-password returned %v\n%s", err, out)
	}
	m := temporaryPassword.FindStringSubmatch(out)
	if m == nil || m[1] != "alice" {
		t.Fatalf("reset-password printed no temporary password for alice:\n%s", out)
	}
	temp := m[2]
	if len(temp) < 12 {
		t.Errorf("temporary password %q is shorter than 12 characters", temp)
	}
	if strings.Count(out, temp) != 1 || !strings.Contains(out, `level=INFO msg="password reset" username=alice`) {
		t.Errorf("want one INFO line logging the reset, and the password printed once only:\n%s", out)
	}

	wantRedirect(t, old.get("/"), "/login")
	wantPage(t, newBrowser(t, s).post("/login", loginForm("alice", alicePassword)), http.StatusUnauthorized)

	b := newBrowser(t, s)
	wantRedirect(t, b.post("/login", loginForm("alice", temp)), "/")
	wantRedirect(t, b.get("/"), "/compte/mot-de-passe") // and so would any other page
	wantPage(t, b.get("/compte/mot-de-passe"), http.StatusOK, "Votre mot de passe a été réinitialisé.")
	wantRedirect(t, b.post("/compte/mot-de-passe", passwordForm(temp, "my own passphrase again")), "/")
	wantPage(t, b.get("/"), http.StatusOK, "Aucun enregistrement")
}

func TestResetPasswordOfUnknownAccountFails(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	setupAlice(t, s)

	out, err := runResetPassword(t, dataDir, "bob")
	if err == nil || !strings.Contains(err.Error(), `no account named "bob"`) {
		t.Errorf("reset-password bob returned %v, want an error naming bob", err)
	}
	if temporaryPassword.MatchString(out) {
		t.Errorf("reset-password bob printed a password:\n%s", out)
	}

	if _, err := runResetPassword(t, dataDir); err == nil || !strings.Contains(err.Error(), "usage: reset-password <username>") {
		t.Errorf("reset-password without a name returned %v, want its usage", err)
	}
	login(t, s, "alice", alicePassword) // untouched
}

func TestUnknownPageIsNotFoundInFrench(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)

	p := b.get("/no/such/page")

	wantPage(t, p, http.StatusNotFound, `<html lang="fr">`, "Introuvable")
	if got := p.header.Get("Content-Security-Policy"); got == "" {
		t.Error("the not found page has no Content-Security-Policy")
	}
}
