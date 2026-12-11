package main

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

var linkOnPage = regexp.MustCompile(`<code id="link">([^<]+)</code>`)

// linkFromPage reads the link a page shows once, to copy.
func linkFromPage(t *testing.T, p page) string {
	t.Helper()
	m := linkOnPage.FindStringSubmatch(p.body)
	if m == nil {
		t.Fatalf("no link to copy on the page (%d):\n%s", p.status, p.body)
	}
	return html.UnescapeString(m[1])
}

func inviteForm(role, mention string) url.Values {
	return url.Values{"role": {role}, "mention": {mention}}
}

// invite has admin create an Invitation and returns its link's path.
func invite(t *testing.T, admin *browser, role, mention string) string {
	t.Helper()
	p := admin.post("/comptes/inviter", inviteForm(role, mention))
	wantPage(t, p, http.StatusOK)
	link := linkFromPage(t, p)
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return u.Path
}

func acceptForm(username, password string) url.Values {
	return url.Values{"username": {username}, "password": {password}, "password_confirm": {password}}
}

// newReader has admin invite a Reader, who accepts as username, and returns
// the Reader's logged-in browser.
func newReader(t *testing.T, s *runningServer, admin *browser, username string) *browser {
	t.Helper()
	b := newBrowser(t, s)
	wantRedirect(t, b.post(invite(t, admin, "reader", "Pour "+username), acceptForm(username, alicePassword)), "/")
	return b
}

func TestAnInvitationLetsSomeoneChooseTheirAccountAndLogsThemIn(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)

	wantPage(t, alice.get("/comptes"), http.StatusOK, "<h1>Comptes</h1>", `href="/comptes/inviter"`)
	wantPage(t, alice.get("/comptes/inviter"), http.StatusOK, `name="role"`, `name="mention"`)
	p := alice.post("/comptes/inviter", inviteForm("reader", "Pour l'assurance"))
	wantPage(t, p, http.StatusOK, "Copier", "Pour l&#39;assurance", "Lecteur")
	link := linkFromPage(t, p)
	if !strings.HasPrefix(link, s.url+"/invitation/") {
		t.Fatalf("link %q is not on the address of the request", link)
	}
	token := strings.TrimPrefix(link, s.url+"/invitation/")
	if len(token) < 22 {
		t.Errorf("token %q carries less than 128 bits", token)
	}
	if strings.Contains(s.stdout.String(), token) {
		t.Error("the Invitation's token appears in the logs")
	}
	if strings.Contains(alice.get("/comptes").body, token) {
		t.Error("the Accounts page shows the link again")
	}

	bob := newBrowser(t, s)
	accept := bob.get("/invitation/" + token)
	wantPage(t, accept, http.StatusOK, "Lecteur", `name="username"`, `name="password"`, `name="password_confirm"`)
	if strings.Contains(accept.body, "assurance") {
		t.Error("the acceptance page shows the mention, which is the Admin's note")
	}
	wantRedirect(t, bob.post("/invitation/"+token, acceptForm("bob", alicePassword)), "/")
	home := bob.get("/")
	wantPage(t, home, http.StatusOK, "bob", "Enregistrements")
	for _, hidden := range []string{`href="/appareils"`, `href="/comptes"`, `href="/corbeille"`, `href="/journal"`} {
		if strings.Contains(home.body, hidden) {
			t.Errorf("a Reader's navigation shows %s", hidden)
		}
	}
	login(t, s, "bob", alicePassword)

	// The link served once.
	wantPage(t, newBrowser(t, s).get("/invitation/"+token), http.StatusNotFound, "Ce lien n'est pas ou plus valable")
	wantPage(t, newBrowser(t, s).post("/invitation/"+token, acceptForm("carol", alicePassword)), http.StatusNotFound,
		"Ce lien n'est pas ou plus valable")

	accounts := alice.get("/comptes").body
	wantPage(t, page{status: 200, body: visibleText(accounts)}, 200, "bob", "Lecteur", "Pour l'assurance", "alice")
}

func TestAnInvitationLinkFollowsTheAddressOfTheRequestBehindAProxy(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)

	req, _ := http.NewRequest(http.MethodPost, s.url+"/comptes/inviter", strings.NewReader(inviteForm("admin", "Max").Encode()))
	req.Host = "acar.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, c := range alice.client.Jar.Cookies(&url.URL{Scheme: "http", Host: s.addr}) {
		req.AddCookie(c)
	}
	p := alice.do(req)
	wantPage(t, p, http.StatusOK, "Admin")
	if link := linkFromPage(t, p); !strings.HasPrefix(link, "https://acar.example.com/invitation/") {
		t.Errorf("link %q, want it on https://acar.example.com", link)
	}
}

func TestAnInvitationNeedsAMentionAndAnAcceptanceTheRules(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)

	for _, mention := range []string{"", "   ", strings.Repeat("é", 65)} {
		wantPage(t, alice.post("/comptes/inviter", inviteForm("reader", mention)), http.StatusBadRequest, "Dites pour qui est l")
	}
	wantPage(t, alice.post("/comptes/inviter", inviteForm("owner", "Max")), http.StatusBadRequest, "Choisissez le rôle")
	newReader(t, s, alice, "bob")

	link := invite(t, alice, "reader", "Max")
	b := newBrowser(t, s)
	cases := []struct {
		username, password, confirm, want string
	}{
		{"BOB", alicePassword, alicePassword, "Ce nom d'utilisateur est déjà pris."},
		{"Alice", alicePassword, alicePassword, "Ce nom d'utilisateur est déjà pris."},
		{"max", "too short", "too short", "au moins 12 caractères"},
		{"max", alicePassword, alicePassword + "!", "ne sont pas identiques"},
		{"max lambert", alicePassword, alicePassword, "Le nom d'utilisateur doit"},
	}
	for _, tc := range cases {
		form := url.Values{"username": {tc.username}, "password": {tc.password}, "password_confirm": {tc.confirm}}
		p := b.post(link, form)
		wantPage(t, p, http.StatusBadRequest, tc.want, `value="`+tc.username+`"`)
		if strings.Contains(p.body, alicePassword) {
			t.Error("the refused form shows the password again")
		}
	}
	// None of the refusals used the link up.
	wantRedirect(t, b.post(link, acceptForm("max", alicePassword)), "/")
}

func TestAnInvitationExpiresAfterSevenDaysUnlessRenewedAndCanBeCancelled(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	expiring := invite(t, alice, "reader", "Pour l'assurance")

	s.clock.Advance(7*day - time.Second)
	wantPage(t, newBrowser(t, s).get(expiring), http.StatusOK)
	cancelled := invite(t, alice, "admin", "Pour Max")
	s.clock.Advance(time.Second)
	wantPage(t, newBrowser(t, s).get(expiring), http.StatusNotFound, "Ce lien n'est pas ou plus valable")
	wantPage(t, newBrowser(t, s).post(expiring, acceptForm("bob", alicePassword)), http.StatusNotFound)

	alice = login(t, s, "alice", alicePassword) // a week without a visit ended her Session
	accounts := alice.get("/comptes").body
	wantPage(t, page{status: 200, body: visibleText(accounts)}, 200, "Pour l'assurance", "Expirée le", "Pour Max", "Expire le")

	// Renewing makes a new link for 7 more days; the old one stays dead.
	renew := regexp.MustCompile(`/comptes/invitations/(\d+)/renouveler`).FindAllStringSubmatch(accounts, -1)
	if len(renew) != 2 {
		t.Fatalf("want a Renouveler button per Invitation:\n%s", accounts)
	}
	ids := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<tr data-invitation="(\d+)">\s*<td>([^<]+)</td>`).FindAllStringSubmatch(accounts, -1) {
		ids[html.UnescapeString(m[2])] = m[1]
	}
	p := alice.post("/comptes/invitations/"+ids["Pour l'assurance"]+"/renouveler", nil)
	wantPage(t, p, http.StatusOK, "Copier")
	renewed, _ := url.Parse(linkFromPage(t, p))
	if renewed.Path == expiring {
		t.Fatal("renewing kept the same link")
	}
	s.clock.Advance(7*day - time.Second)
	wantPage(t, newBrowser(t, s).get(expiring), http.StatusNotFound)
	wantRedirect(t, newBrowser(t, s).post(renewed.Path, acceptForm("bob", alicePassword)), "/")
	alice = login(t, s, "alice", alicePassword)

	// Cancelling kills the link for good.
	wantRedirect(t, alice.post("/comptes/invitations/"+ids["Pour Max"]+"/annuler", nil), "/comptes")
	wantPage(t, newBrowser(t, s).post(cancelled, acceptForm("max", alicePassword)), http.StatusNotFound)
	wantPage(t, alice.post("/comptes/invitations/"+ids["Pour Max"]+"/renouveler", nil), http.StatusNotFound)
	if strings.Contains(alice.get("/comptes").body, "Pour Max") {
		t.Error("a cancelled Invitation still shows")
	}
	wantPage(t, newBrowser(t, s).get("/invitation/"+newUploadToken(t)), http.StatusNotFound, "Ce lien n'est pas ou plus valable")
	wantPage(t, newBrowser(t, s).get("/invitation/court"), http.StatusNotFound, "Ce lien n'est pas ou plus valable")
}

func TestSimultaneousAcceptancesOfOneInvitationMakeOneAccount(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	link := invite(t, alice, "reader", "Pour Bob")

	names := []string{"bob", "carol", "dave", "erin"}
	results := make([]page, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = newBrowser(t, s).post(link, acceptForm(name, alicePassword))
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
			t.Errorf("acceptance as %s answered %d, want 303 or 404", names[i], p.status)
		}
	}
	if created != 1 {
		t.Fatalf("%d acceptances succeeded, want 1", created)
	}
}

func TestEachAccountShowsTheInvitationThatMadeIt(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	s.clock.Advance(time.Hour)
	newReader(t, s, alice, "bob")

	rows := regexp.MustCompile(`(?s)<tr data-account="\d+">(.*?)</tr>`).FindAllStringSubmatch(alice.get("/comptes").body, -1)
	if len(rows) != 2 {
		t.Fatalf("want two Accounts listed, got %d", len(rows))
	}
	aliceRow, bobRow := visibleText(rows[0][1]), visibleText(rows[1][1])
	if !strings.Contains(aliceRow, "alice Admin") || !strings.Contains(aliceRow, "Code d'installation") {
		t.Errorf("alice's row: %q", aliceRow)
	}
	if !strings.Contains(bobRow, "bob Lecteur") || !strings.Contains(bobRow, "Invité par alice le 1 mars 2026 à 10:00 UTC « Pour bob », Lecteur") {
		t.Errorf("bob's row: %q", bobRow)
	}
}

// accountID finds the id of the open Account named username on the Accounts page.
func accountID(t *testing.T, admin *browser, username string) string {
	t.Helper()
	body := admin.get("/comptes").body
	for _, m := range regexp.MustCompile(`(?s)<tr data-account="(\d+)">\s*<td>([^<]+)</td>`).FindAllStringSubmatch(body, -1) {
		if m[2] == username {
			return m[1]
		}
	}
	t.Fatalf("no open Account %s on the Accounts page:\n%s", username, body)
	return ""
}

func roleForm(role string) url.Values { return url.Values{"role": {role}} }

func TestAReaderGetsNoPageToManageAnything(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	bob := newReader(t, s, alice, "bob")
	pairPhone(t, s, alice, "Téléphone de Léa")
	aliceID := accountID(t, alice, "alice")

	for _, path := range []string{"/appareils", "/appareils/appairer", "/comptes", "/comptes/inviter", "/corbeille", "/journal",
		"/comptes/" + aliceID + "/fermer", revokePath(t, alice, "Téléphone de Léa")} {
		wantPage(t, bob.get(path), http.StatusNotFound, "Introuvable")
	}
	for path, form := range map[string]url.Values{
		"/comptes/inviter":                       inviteForm("admin", "Moi"),
		"/comptes/" + aliceID + "/role":          roleForm("reader"),
		"/comptes/" + aliceID + "/reinitialiser": nil,
		"/comptes/" + aliceID + "/fermer":        nil,
		"/appareils/appairer":                    pairForm("Téléphone de Bob", s.url),
		revokePath(t, alice, "Téléphone de Léa"): nil,
	} {
		wantPage(t, bob.post(path, form), http.StatusNotFound, "Introuvable")
	}
	login(t, s, "alice", alicePassword)
	revokePath(t, alice, "Téléphone de Léa") // still active

	// A Reader changes their own password.
	wantRedirect(t, bob.post("/compte/mot-de-passe", passwordForm(alicePassword, "bob's own passphrase")), "/")
}

func TestARoleChangeTakesEffectAtTheNextRequest(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	bob := newReader(t, s, alice, "bob")
	bobID := accountID(t, alice, "bob")

	wantRedirect(t, alice.post("/comptes/"+bobID+"/role", roleForm("admin")), "/comptes")
	wantPage(t, bob.get("/comptes"), http.StatusOK, "<h1>Comptes</h1>")
	wantPage(t, bob.get("/"), http.StatusOK, `href="/appareils"`, `href="/journal"`)
	wantPage(t, page{status: 200, body: visibleText(alice.get("/comptes").body)}, 200, "bob Admin")

	wantRedirect(t, alice.post("/comptes/"+bobID+"/role", roleForm("reader")), "/comptes")
	wantPage(t, bob.get("/comptes"), http.StatusNotFound)
	wantPage(t, alice.post("/comptes/"+bobID+"/role", roleForm("owner")), http.StatusBadRequest)
	wantPage(t, alice.post("/comptes/999/role", roleForm("admin")), http.StatusNotFound)
	wantLog(t, s, `level=INFO msg="role changed" username=bob from=admin to=reader by=alice`)
}

func TestAnAdminCannotChangeTheirOwnRoleNorCloseOrResetTheirOwnAccount(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	aliceID := accountID(t, alice, "alice")

	if p := alice.get("/comptes"); strings.Contains(p.body, "/comptes/"+aliceID+"/") {
		t.Error("the Accounts page offers alice actions on her own Account")
	}
	for path, form := range map[string]url.Values{
		"/comptes/" + aliceID + "/role":          roleForm("reader"),
		"/comptes/" + aliceID + "/fermer":        nil,
		"/comptes/" + aliceID + "/reinitialiser": nil,
	} {
		wantPage(t, alice.post(path, form), http.StatusConflict, "Vous ne pouvez ni changer votre propre rôle")
	}
	wantPage(t, alice.get("/comptes"), http.StatusOK, "<h1>Comptes</h1>") // still an Admin
	login(t, s, "alice", alicePassword)
}

func TestTwoAdminsDemotingEachOtherLeaveOneAdmin(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	bob := newBrowser(t, s)
	wantRedirect(t, bob.post(invite(t, alice, "admin", "Bob"), acceptForm("bob", alicePassword)), "/")
	aliceID, bobID := accountID(t, alice, "alice"), accountID(t, alice, "bob")

	for range 5 {
		var wg sync.WaitGroup
		var byAlice, byBob page
		wg.Add(2)
		go func() { defer wg.Done(); byAlice = alice.post("/comptes/"+bobID+"/role", roleForm("reader")) }()
		go func() { defer wg.Done(); byBob = bob.post("/comptes/"+aliceID+"/role", roleForm("reader")) }()
		wg.Wait()
		if byAlice.status == http.StatusSeeOther && byBob.status == http.StatusSeeOther {
			t.Fatal("both Admins were demoted: no Admin left")
		}
		admins := 0
		for _, b := range []*browser{alice, bob} {
			if b.get("/comptes").status == http.StatusOK {
				admins++
			}
		}
		if admins != 1 {
			t.Fatalf("%d Admins left, want 1", admins)
		}
		// Put things back for the next round.
		for _, b := range []*browser{alice, bob} {
			if b.get("/comptes").status == http.StatusOK {
				other := map[*browser]string{alice: bobID, bob: aliceID}[b]
				wantRedirect(t, b.post("/comptes/"+other+"/role", roleForm("admin")), "/comptes")
			}
		}
	}
}

func TestADemotedOrClosedAdminsInvitationsAreCancelled(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	for _, name := range []string{"bob", "carol"} {
		wantRedirect(t, newBrowser(t, s).post(invite(t, alice, "admin", name), acceptForm(name, alicePassword)), "/")
	}
	bob, carol := login(t, s, "bob", alicePassword), login(t, s, "carol", alicePassword)
	byBob, byCarol := invite(t, bob, "reader", "Pour Max"), invite(t, carol, "reader", "Pour Zoé")

	wantRedirect(t, alice.post("/comptes/"+accountID(t, alice, "bob")+"/role", roleForm("reader")), "/comptes")
	closePath := "/comptes/" + accountID(t, alice, "carol") + "/fermer"
	wantRedirect(t, alice.post(closePath, nil), "/comptes")

	wantPage(t, newBrowser(t, s).get(byBob), http.StatusNotFound, "Ce lien n'est pas ou plus valable")
	wantPage(t, newBrowser(t, s).get(byCarol), http.StatusNotFound, "Ce lien n'est pas ou plus valable")
	if body := alice.get("/comptes").body; strings.Contains(body, "Pour Max") || strings.Contains(body, "Pour Zoé") {
		t.Error("the cancelled Invitations still show")
	}
}

func TestAResetCutsTheOldPasswordAtOnceAndItsLinkLogsTheHolderIn(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	newReader(t, s, alice, "bob")
	bob := login(t, s, "bob", alicePassword)
	bobID := accountID(t, alice, "bob")

	p := alice.post("/comptes/"+bobID+"/reinitialiser", nil)
	wantPage(t, p, http.StatusOK, "Réinitialisation de « bob »", "Copier")
	link := linkFromPage(t, p)
	if !strings.HasPrefix(link, s.url+"/reinitialisation/") {
		t.Fatalf("reset link %q", link)
	}
	token := strings.TrimPrefix(link, s.url+"/reinitialisation/")

	wantRedirect(t, bob.get("/"), "/login")
	oldPassword := newBrowser(t, s).post("/login", loginForm("bob", alicePassword))
	wrongPassword := newBrowser(t, s).post("/login", loginForm("bob", "not his password"))
	wantPage(t, oldPassword, http.StatusUnauthorized, "Nom d'utilisateur ou mot de passe incorrect.")
	if strings.ReplaceAll(oldPassword.body, alicePassword, "x") != strings.ReplaceAll(wrongPassword.body, "not his password", "x") {
		t.Error("a login with the old password does not fail as one with a wrong password")
	}

	// A new Réinitialisation replaces the first.
	second := linkFromPage(t, alice.post("/comptes/"+bobID+"/reinitialiser", nil))
	wantPage(t, newBrowser(t, s).get("/reinitialisation/"+token), http.StatusNotFound, "Ce lien n'est pas ou plus valable")
	secondPath, _ := url.Parse(second)

	holder := newBrowser(t, s)
	wantPage(t, holder.get(secondPath.Path), http.StatusOK, "bob", `name="password"`)
	wantPage(t, holder.post(secondPath.Path, acceptForm("", "short")), http.StatusBadRequest, "au moins 12 caractères")
	wantRedirect(t, holder.post(secondPath.Path, acceptForm("", "bob's new passphrase")), "/")
	wantPage(t, holder.get("/"), http.StatusOK, "bob")
	login(t, s, "bob", "bob's new passphrase")
	wantPage(t, newBrowser(t, s).get(secondPath.Path), http.StatusNotFound) // served once
	if strings.Contains(s.stdout.String(), token) {
		t.Error("a reset token appears in the logs")
	}
}

func TestResetPasswordCommandCancelsAWaitingResetAndRefusesAClosedAccount(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	newReader(t, s, alice, "bob")
	newReader(t, s, alice, "carol")
	link, _ := url.Parse(linkFromPage(t, alice.post("/comptes/"+accountID(t, alice, "bob")+"/reinitialiser", nil)))

	out, err := runResetPassword(t, dataDir, "bob")
	if err != nil {
		t.Fatalf("reset-password bob: %v\n%s", err, out)
	}
	wantPage(t, newBrowser(t, s).get(link.Path), http.StatusNotFound)
	login(t, s, "bob", temporaryPassword.FindStringSubmatch(out)[2])

	wantRedirect(t, alice.post("/comptes/"+accountID(t, alice, "carol")+"/fermer", nil), "/comptes")
	if _, err := runResetPassword(t, dataDir, "carol"); err == nil || !strings.Contains(err.Error(), `no account named "carol"`) {
		t.Errorf("reset-password of a closed Account returned %v, want it refused as unknown", err)
	}
}

func TestAClosedAccountCannotLogInAndFreesItsName(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	bob := newReader(t, s, alice, "bob")
	closePath := "/comptes/" + accountID(t, alice, "bob") + "/fermer"

	wantPage(t, alice.get(closePath), http.StatusOK, "Fermer le compte « bob » ?", `<form method="post" action="`+closePath+`">`)
	req, _ := http.NewRequest(http.MethodPost, s.url+closePath, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if p := alice.do(req); p.status != http.StatusForbidden {
		t.Errorf("cross-site Closure = %d, want 403", p.status)
	}
	wantPage(t, bob.get("/"), http.StatusOK) // not closed by the forged request

	wantRedirect(t, alice.post(closePath, nil), "/comptes")
	wantRedirect(t, bob.get("/"), "/login")
	wantPage(t, newBrowser(t, s).post("/login", loginForm("bob", alicePassword)), http.StatusUnauthorized)
	wantLog(t, s, `level=INFO msg="account closed" username=bob by=alice`)
	closed := regexp.MustCompile(`(?s)<tr class="closed" data-account="\d+">(.*?)</tr>`).FindStringSubmatch(alice.get("/comptes").body)
	if closed == nil || !strings.Contains(visibleText(closed[1]), "bob Lecteur") || !strings.Contains(visibleText(closed[1]), "Fermé le 1 mars 2026 à 09:00 UTC par alice") {
		t.Errorf("the Accounts page does not show bob closed, greyed out: %v", closed)
	}
	wantPage(t, alice.get(closePath), http.StatusNotFound)
	wantPage(t, alice.post(closePath, nil), http.StatusNotFound)

	// A new Bob takes the name again.
	newBob := newReader(t, s, alice, "BOB")
	wantPage(t, newBob.get("/"), http.StatusOK, "BOB")
	login(t, s, "bob", alicePassword)
}
