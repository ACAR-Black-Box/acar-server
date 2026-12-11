package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

var keyFingerprintLog = regexp.MustCompile(`msg="server key" fingerprint="((?:[0-9a-f]{4} ){7}[0-9a-f]{4})"`)

// fingerprintFromLogs reads the server key's fingerprint from the startup logs.
func fingerprintFromLogs(t *testing.T, s *runningServer) string {
	t.Helper()
	m := keyFingerprintLog.FindStringSubmatch(s.stdout.String())
	if m == nil {
		t.Fatalf("no server key fingerprint in the logs:\n%s", s.stdout)
	}
	return m[1]
}

func TestServerKeyIsMadeOnceAndKeptAcrossRestarts(t *testing.T) {
	dataDir := t.TempDir()
	first := startServer(t, dataDir)
	fingerprint := fingerprintFromLogs(t, first)
	wantLog(t, first, `msg="server key generated"`)
	if err := first.stop(t); err != nil {
		t.Fatal(err)
	}

	restarted := startServerWithClock(t, dataDir, first.clock)

	if got := fingerprintFromLogs(t, restarted); got != fingerprint {
		t.Errorf("fingerprint after restart = %s, want %s", got, fingerprint)
	}
	if regexp.MustCompile(`server key generated`).MatchString(restarted.stdout.String()) {
		t.Error("the restarted server generated a new key")
	}
	if other := fingerprintFromLogs(t, startServer(t, t.TempDir())); other == fingerprint {
		t.Error("two data directories got the same key")
	}
}

func TestDevicesPageOffersPairingAndShowsTheKeyFingerprint(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)

	wantPage(t, b.get("/"), http.StatusOK, `<a href="/appareils">Appareils</a>`)
	wantPage(t, b.get("/appareils"), http.StatusOK,
		"<h1>Appareils</h1>", "Aucun appareil appairé.",
		`<a class="button" href="/appareils/appairer">Appairer un téléphone</a>`,
		fingerprintFromLogs(t, s))

	wantRedirect(t, newBrowser(t, s).get("/appareils"), "/login?next=%2Fappareils")
}

func pairForm(name, address string) url.Values {
	return url.Values{"name": {name}, "address": {address}}
}

func TestPairingFormProposesTheAddressOfTheRequest(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)

	wantPage(t, b.get("/appareils/appairer"), http.StatusOK,
		`name="name"`, `name="address" type="url" value="`+s.url+`"`)

	req, _ := http.NewRequest(http.MethodGet, s.url+"/appareils/appairer", nil)
	req.Host = "acar.example.com" // as a reverse proxy would pass it on
	req.Header.Set("X-Forwarded-Proto", "https")
	for _, c := range b.client.Jar.Cookies(&url.URL{Scheme: "http", Host: s.addr}) {
		req.AddCookie(c) // the jar sends none once Host differs from the URL
	}
	wantPage(t, b.do(req), http.StatusOK, `value="https://acar.example.com"`)
}

func TestPairingFormProposesTheLastAddressUsed(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)

	wantPage(t, b.post("/appareils/appairer", pairForm("Téléphone de Léa", "HTTP://100.64.0.7:8080/")), http.StatusOK)

	wantPage(t, b.get("/appareils/appairer"), http.StatusOK, `value="http://100.64.0.7:8080"`)
}

var pairingURIOnPage = regexp.MustCompile(`<code>(acar://pair\?[^<]+)</code>`)

// qrContent is what a pairing QR code tells the phone.
type qrContent struct {
	version, address, token, key string
}

// pairingFromPage reads the pairing link the page shows under its QR code.
func pairingFromPage(t *testing.T, p page) qrContent {
	t.Helper()
	m := pairingURIOnPage.FindStringSubmatch(p.body)
	if m == nil {
		t.Fatalf("no pairing link on the page:\n%s", p.body)
	}
	u, err := url.Parse(html.UnescapeString(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	return qrContent{version: q.Get("v"), address: q.Get("u"), token: q.Get("t"), key: q.Get("k")}
}

func TestPairingShowsAQRCodeWithAddressTokenAndServerKey(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)

	p := b.post("/appareils/appairer", pairForm("  Téléphone de Léa ", "http://100.64.0.7:8080"))

	wantPage(t, p, http.StatusOK, "Appairer « Téléphone de Léa »", `<svg class="qr"`, `<path fill="#000" d="M`,
		`<script src="/static/pairing.js"></script>`, `<a href="/appareils">`)
	qr := pairingFromPage(t, p)
	if qr.version != "1" || qr.address != "http://100.64.0.7:8080" {
		t.Errorf("QR code = %+v, want version 1 and the address typed", qr)
	}
	if token, err := base64.RawURLEncoding.DecodeString(qr.token); err != nil || len(token) != 32 {
		t.Errorf("pairing token %q is not 32 bytes in base64url", qr.token)
	}
	key, err := base64.RawURLEncoding.DecodeString(qr.key)
	if err != nil || len(key) != 32 {
		t.Fatalf("server key %q is not an X25519 public key in base64url", qr.key)
	}
	sum := sha256.Sum256(key)
	if got := hex.EncodeToString(sum[:16]); strings.ReplaceAll(fingerprintFromLogs(t, s), " ", "") != got {
		t.Errorf("the QR code's key has fingerprint %s, the logs say %s", got, fingerprintFromLogs(t, s))
	}
	wantLog(t, s, `level=INFO msg="pairing created" device="Téléphone de Léa" by=alice address=http://100.64.0.7:8080`)
	if strings.Contains(s.stdout.String(), qr.token) {
		t.Error("the pairing token appears in the logs")
	}

	other := pairingFromPage(t, b.post("/appareils/appairer", pairForm("Téléphone de Max", "http://100.64.0.7:8080")))
	if other.token == qr.token || other.key != qr.key {
		t.Errorf("a second Pairing must have its own token and the same server key")
	}
}

func TestPairingRefusesAMissingNameOrAnAddressThatIsNotHTTP(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	cases := []struct {
		name, address, want string
	}{
		{"   ", "http://100.64.0.7:8080", "nom de 1 à 64 caractères"},
		{strings.Repeat("é", 65), "http://100.64.0.7:8080", "nom de 1 à 64 caractères"},
		{"Léa", "ftp://100.64.0.7", "doit commencer par http:// ou https://"},
		{"Léa", "100.64.0.7:8080", "doit commencer par http:// ou https://"},
		{"Léa", "http://", "doit commencer par http:// ou https://"},
		{"Léa", "https://example.com/acar", "doit commencer par http:// ou https://"},
		{"Léa", "https://user@example.com", "doit commencer par http:// ou https://"},
	}
	for _, tc := range cases {
		p := b.post("/appareils/appairer", pairForm(tc.name, tc.address))
		wantPage(t, p, http.StatusBadRequest, tc.want, `value="`+html.EscapeString(tc.address)+`"`)
		if strings.Contains(p.body, "<svg") {
			t.Errorf("name %q and address %q gave a QR code", tc.name, tc.address)
		}
	}
	// The limits themselves are accepted.
	wantPage(t, b.post("/appareils/appairer", pairForm(strings.Repeat("é", 64), "HTTPS://ACAR.example.com:8443/")), http.StatusOK, "<svg")
}

func TestPairingRefusesTheNameOfAPairingStillWaiting(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	otherTab := login(t, s, "alice", alicePassword)

	wantPage(t, alice.post("/appareils/appairer", pairForm("Téléphone de Léa", s.url)), http.StatusOK, "<svg")
	wantPage(t, otherTab.post("/appareils/appairer", pairForm("Téléphone de Max", s.url)), http.StatusOK, "<svg")

	p := otherTab.post("/appareils/appairer", pairForm("TÉLÉPHONE DE LÉA", s.url))
	wantPage(t, p, http.StatusBadRequest, "porte déjà ce nom. Révoquez l'ancien appareil, ou choisissez un autre nom.",
		`value="TÉLÉPHONE DE LÉA"`)

	// Once the first QR code has expired, its name is free again.
	s.clock.Advance(10 * time.Minute)
	wantPage(t, otherTab.post("/appareils/appairer", pairForm("TÉLÉPHONE DE LÉA", s.url)), http.StatusOK, "<svg")
}

// apiAnswer is what the phone received for one API request.
type apiAnswer struct {
	status int
	header http.Header
	body   map[string]any
}

// callAPI sends a JSON request as the app would, with an optional
// Authorization header, and decodes the JSON answer.
func callAPI(t *testing.T, s *runningServer, method, path string, body any, authorization string) apiAnswer {
	t.Helper()
	var reader io.Reader
	if body != nil {
		j, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(j)
	}
	req, err := http.NewRequest(method, s.url+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	return sendAPI(t, req)
}

// sendAPI sends a request to the API and decodes its JSON answer.
func sendAPI(t *testing.T, req *http.Request) apiAnswer {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	a := apiAnswer{status: resp.StatusCode, header: resp.Header}
	if err := json.Unmarshal(raw, &a.body); err != nil {
		t.Fatalf("%s %s answered %d with a body that is not JSON: %v\n%s", req.Method, req.URL.Path, resp.StatusCode, err, raw)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("%s %s: Content-Type = %q, want application/json", req.Method, req.URL.Path, ct)
	}
	return a
}

// newUploadToken draws an Upload token as the app does: 32 random bytes in base64url.
func newUploadToken(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

type pairingRequest struct {
	PairingToken string `json:"pairing_token"`
	UploadToken  string `json:"upload_token"`
	Model        string `json:"model"`
	AppVersion   string `json:"app_version"`
}

func wantAPIError(t *testing.T, a apiAnswer, status int, code string) {
	t.Helper()
	if a.status != status || a.body["error"] != code {
		t.Errorf("got %d %v, want %d with error %q", a.status, a.body, status, code)
	}
}

func TestPhonePairsWithTheQRCodeAndBecomesADevice(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	qr := pairingFromPage(t, b.post("/appareils/appairer", pairForm("Téléphone de Léa", s.url)))
	uploadToken := newUploadToken(t)

	a := callAPI(t, s, http.MethodPost, "/api/v1/pairing",
		pairingRequest{PairingToken: qr.token, UploadToken: uploadToken, Model: "Pixel 8", AppVersion: "1.0.0"}, "")

	if a.status != http.StatusCreated || a.body["name"] != "Téléphone de Léa" {
		t.Fatalf("pairing answered %d %v, want 201 with the Device's name", a.status, a.body)
	}
	wantPage(t, b.get("/appareils"), http.StatusOK,
		"<td>Téléphone de Léa</td>", "Pixel 8", "ACAR 1.0.0", "le 1 mars 2026 à", "par alice", "Actif")
	wantLog(t, s, `level=INFO msg="device paired" device="Téléphone de Léa" model="Pixel 8" app_version=1.0.0 by=alice`)
	for _, secret := range []string{qr.token, uploadToken} {
		if strings.Contains(s.stdout.String(), secret) {
			t.Error("a token appears in the logs")
		}
	}
}

// newPairing has alice make a Pairing for name and returns its QR code.
func newPairing(t *testing.T, s *runningServer, b *browser, name string) qrContent {
	t.Helper()
	p := b.post("/appareils/appairer", pairForm(name, s.url))
	wantPage(t, p, http.StatusOK, "<svg")
	return pairingFromPage(t, p)
}

func TestRepeatedPairingRequestSucceedsWithoutASecondDevice(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	qr := newPairing(t, s, b, "Téléphone de Léa")
	req := pairingRequest{PairingToken: qr.token, UploadToken: newUploadToken(t), Model: "Pixel 8", AppVersion: "1.0.0"}

	if a := callAPI(t, s, http.MethodPost, "/api/v1/pairing", req, ""); a.status != http.StatusCreated {
		t.Fatalf("first request answered %d %v", a.status, a.body)
	}
	s.clock.Advance(10*time.Minute - time.Second)
	a := callAPI(t, s, http.MethodPost, "/api/v1/pairing", req, "")

	if a.status != http.StatusOK || a.body["name"] != "Téléphone de Léa" {
		t.Errorf("repeated request answered %d %v, want 200 with the same name", a.status, a.body)
	}
	if n := strings.Count(b.get("/appareils").body, "<td>Téléphone de Léa</td>"); n != 1 {
		t.Errorf("the list shows %d Devices named Téléphone de Léa, want 1", n)
	}

	// Once the QR code has expired, even the same request is refused.
	s.clock.Advance(time.Second)
	wantAPIError(t, callAPI(t, s, http.MethodPost, "/api/v1/pairing", req, ""), http.StatusBadRequest, "pairing_invalid")
}

func TestPairingTokenAlreadyUsedRefusesAnotherUploadToken(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	qr := newPairing(t, s, b, "Téléphone de Léa")
	callAPI(t, s, http.MethodPost, "/api/v1/pairing", pairingRequest{PairingToken: qr.token, UploadToken: newUploadToken(t)}, "")

	// Someone who photographed the QR code cannot take the Device over.
	a := callAPI(t, s, http.MethodPost, "/api/v1/pairing", pairingRequest{PairingToken: qr.token, UploadToken: newUploadToken(t)}, "")

	wantAPIError(t, a, http.StatusBadRequest, "pairing_invalid")
	wantLog(t, s, `level=WARN msg="pairing refused: token already used by another phone" device="Téléphone de Léa"`)
}

func TestPairingRefusesExpiredUnknownOrMalformedRequests(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	expired := newPairing(t, s, b, "Téléphone de Léa")
	s.clock.Advance(10 * time.Minute)
	valid := newPairing(t, s, b, "Téléphone de Max")

	pairingInvalid := map[string]pairingRequest{
		"expired QR code": {PairingToken: expired.token, UploadToken: newUploadToken(t)},
		"unknown token":   {PairingToken: newUploadToken(t), UploadToken: newUploadToken(t)},
		"no token":        {UploadToken: newUploadToken(t)},
	}
	for name, req := range pairingInvalid {
		t.Run(name, func(t *testing.T) {
			wantAPIError(t, callAPI(t, s, http.MethodPost, "/api/v1/pairing", req, ""), http.StatusBadRequest, "pairing_invalid")
		})
	}
	invalidRequest := map[string]any{
		"upload token too short": pairingRequest{PairingToken: valid.token, UploadToken: newUploadToken(t)[:42]},
		"upload token too long":  pairingRequest{PairingToken: valid.token, UploadToken: newUploadToken(t) + "AA"},
		"upload token in base64 with padding": pairingRequest{PairingToken: valid.token,
			UploadToken: base64.URLEncoding.EncodeToString(make([]byte, 32))},
		"model too long": pairingRequest{PairingToken: valid.token, UploadToken: newUploadToken(t), Model: strings.Repeat("x", 101)},
		"not an object":  []string{valid.token},
	}
	for name, req := range invalidRequest {
		t.Run(name, func(t *testing.T) {
			wantAPIError(t, callAPI(t, s, http.MethodPost, "/api/v1/pairing", req, ""), http.StatusBadRequest, "invalid_request")
		})
	}
	wantLog(t, s, `level=WARN msg="pairing refused: unknown or expired token"`)

	// None of these used the valid QR code up.
	a := callAPI(t, s, http.MethodPost, "/api/v1/pairing", pairingRequest{PairingToken: valid.token, UploadToken: newUploadToken(t)}, "")
	if a.status != http.StatusCreated {
		t.Errorf("valid request after the refused ones answered %d %v, want 201", a.status, a.body)
	}
	wantAPIError(t, callAPI(t, s, http.MethodGet, "/api/v1/pairing", nil, ""), http.StatusNotFound, "not_found")
	wantAPIError(t, callAPI(t, s, http.MethodGet, "/api/v1/nothing", nil, ""), http.StatusNotFound, "not_found")
}

var stateURLOnPage = regexp.MustCompile(`data-state-url="([^"]+)"`)

// pairingState asks the route the page's script polls how the Pairing is going.
func pairingState(t *testing.T, b *browser, stateURL string) map[string]any {
	t.Helper()
	p := b.get(stateURL)
	if p.status != http.StatusOK || p.header.Get("Content-Type") != "application/json" {
		t.Fatalf("GET %s = %d %s, want 200 JSON\n%s", stateURL, p.status, p.header.Get("Content-Type"), p.body)
	}
	var state map[string]any
	if err := json.Unmarshal([]byte(p.body), &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestPairingPageFollowsThePairingUntilPairedOrExpired(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	page := b.post("/appareils/appairer", pairForm("Téléphone de Léa", s.url))
	wantPage(t, page, http.StatusOK, `data-remaining="600"`)
	qr := pairingFromPage(t, page)
	leaState := stateURLOnPage.FindStringSubmatch(page.body)[1]
	maxPage := b.post("/appareils/appairer", pairForm("Téléphone de Max", s.url))
	maxState := stateURLOnPage.FindStringSubmatch(maxPage.body)[1]

	s.clock.Advance(time.Minute)
	if got := pairingState(t, b, leaState); got["state"] != "pending" || got["remaining_seconds"] != 540.0 {
		t.Errorf("before the phone scans: %v, want pending with 540 seconds left", got)
	}

	callAPI(t, s, http.MethodPost, "/api/v1/pairing", pairingRequest{PairingToken: qr.token, UploadToken: newUploadToken(t)}, "")
	if got := pairingState(t, b, leaState); got["state"] != "paired" {
		t.Errorf("after the phone paired: %v, want paired", got)
	}

	s.clock.Advance(9 * time.Minute)
	if got := pairingState(t, b, maxState); got["state"] != "expired" {
		t.Errorf("after 10 minutes: %v, want expired", got)
	}
	// An expired Pairing leaves no trace in the list.
	wantPage(t, b.get("/appareils"), http.StatusOK, "Téléphone de Léa")
	if strings.Contains(b.get("/appareils").body, "Téléphone de Max") {
		t.Error("the expired Pairing shows in the list")
	}

	wantRedirect(t, newBrowser(t, s).get(leaState), "/login?next="+url.QueryEscape(leaState))
}

// pairPhone pairs a phone under name and returns its Upload token.
func pairPhone(t *testing.T, s *runningServer, b *browser, name string) string {
	t.Helper()
	uploadToken, _ := pairPhoneWithKey(t, s, b, name)
	return uploadToken
}

// pairPhoneWithKey pairs a phone under name and returns its Upload token and
// the server's public key, both as the phone keeps them.
func pairPhoneWithKey(t *testing.T, s *runningServer, b *browser, name string) (uploadToken string, serverKey []byte) {
	t.Helper()
	qr := newPairing(t, s, b, name)
	uploadToken = newUploadToken(t)
	a := callAPI(t, s, http.MethodPost, "/api/v1/pairing",
		pairingRequest{PairingToken: qr.token, UploadToken: uploadToken, Model: "Pixel 8", AppVersion: "1.0.0"}, "")
	if a.status != http.StatusCreated {
		t.Fatalf("pairing %s answered %d %v", name, a.status, a.body)
	}
	serverKey, err := base64.RawURLEncoding.DecodeString(qr.key)
	if err != nil {
		t.Fatal(err)
	}
	return uploadToken, serverKey
}

var revokeLink = regexp.MustCompile(`<td>([^<]+)</td>(?s:.*?)<a class="danger" href="(/appareils/\d+/revoquer)">Révoquer</a>`)

// revokePath finds the Revocation link of the Device named name in the list.
func revokePath(t *testing.T, b *browser, name string) string {
	t.Helper()
	for _, m := range revokeLink.FindAllStringSubmatch(b.get("/appareils").body, -1) {
		if m[1] == name {
			return m[2]
		}
	}
	t.Fatalf("no Revocation link for %s in the list", name)
	return ""
}

func TestRevocationAsksForConfirmationThenKeepsTheDeviceGreyedOut(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	pairPhone(t, s, b, "Téléphone de Léa")
	pairPhone(t, s, b, "Téléphone de Max")
	path := revokePath(t, b, "Téléphone de Léa")

	wantPage(t, b.get(path), http.StatusOK, "Révoquer « Téléphone de Léa » ?",
		"Les segments déjà reçus de cet appareil sont gardés", `<form method="post" action="`+path+`">`)
	wantRedirect(t, b.post(path, nil), "/appareils")

	list := b.get("/appareils").body
	revoked := regexp.MustCompile(`<tr class="revoked">\s*<td>Téléphone de Léa</td>(?s:.*?)Révoqué le 1 mars 2026 à .*?par alice`)
	if !revoked.MatchString(list) {
		t.Errorf("the list does not show Léa's phone greyed out, revoked by alice:\n%s", list)
	}
	if strings.Index(list, "Téléphone de Léa") < strings.Index(list, "Téléphone de Max") {
		t.Error("the revoked Device is not at the end of the list")
	}
	wantLog(t, s, `level=INFO msg="device revoked" device="Téléphone de Léa" by=alice`)

	// A second Revocation changes nothing; an unknown Device is not found.
	wantRedirect(t, b.post(path, nil), "/appareils")
	wantPage(t, b.get("/appareils/999/revoquer"), http.StatusNotFound)
	wantPage(t, b.post("/appareils/999/revoquer", nil), http.StatusNotFound)
}

func TestRevocationFromAnotherSiteIsRefused(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	pairPhone(t, s, b, "Téléphone de Léa")
	path := revokePath(t, b, "Téléphone de Léa")

	req, _ := http.NewRequest(http.MethodPost, s.url+path, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if p := b.do(req); p.status != http.StatusForbidden {
		t.Errorf("cross-site POST %s = %d, want 403", path, p.status)
	}
	revokePath(t, b, "Téléphone de Léa") // still active
}

func TestNameOfAnActiveDeviceIsTakenUntilItsRevocation(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	pairPhone(t, s, b, "Téléphone de Léa")

	wantPage(t, b.post("/appareils/appairer", pairForm("téléphone de léa", s.url)), http.StatusBadRequest, "porte déjà ce nom")

	wantRedirect(t, b.post(revokePath(t, b, "Téléphone de Léa"), nil), "/appareils")
	pairPhone(t, s, b, "Téléphone de Léa") // the same phone, reinstalled
	if n := strings.Count(b.get("/appareils").body, "<td>Téléphone de Léa</td>"); n != 2 {
		t.Errorf("the list shows %d Devices named Téléphone de Léa, want the revoked one and the new one", n)
	}
}

func TestUploadTokenOpensNoWebPageAndSessionOpensNoAPI(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	page := alice.post("/appareils/appairer", pairForm("Téléphone de Max", s.url))
	stateURL := stateURLOnPage.FindStringSubmatch(page.body)[1]
	uploadToken := pairPhone(t, s, alice, "Téléphone de Léa")

	phone := newBrowser(t, s) // a seized phone: its Upload token, no Session
	for _, path := range []string{"/", "/appareils", "/appareils/appairer", stateURL, revokePath(t, alice, "Téléphone de Léa")} {
		req, _ := http.NewRequest(http.MethodGet, s.url+path, nil)
		req.Header.Set("Authorization", "Bearer "+uploadToken)
		if p := phone.do(req); p.status != http.StatusSeeOther || !strings.HasPrefix(p.location, "/login") {
			t.Errorf("GET %s with the Upload token = %d to %q, want a redirect to the login page", path, p.status, p.location)
		}
	}

	// alice's Session cookie does not stand for a pairing token.
	req, _ := http.NewRequest(http.MethodPost, s.url+"/api/v1/pairing",
		strings.NewReader(`{"upload_token":"`+newUploadToken(t)+`"}`))
	for _, c := range alice.client.Jar.Cookies(&url.URL{Scheme: "http", Host: s.addr}) {
		req.AddCookie(c)
	}
	if p := alice.do(req); p.status != http.StatusBadRequest || !strings.Contains(p.body, `"error":"pairing_invalid"`) {
		t.Errorf("pairing with a Session cookie only = %d %s, want pairing_invalid", p.status, p.body)
	}
}

func TestRepeatedPairingRequestIsRefusedOnceTheDeviceIsRevoked(t *testing.T) {
	s := startServer(t, t.TempDir())
	b := setupAlice(t, s)
	qr := newPairing(t, s, b, "Téléphone de Léa")
	req := pairingRequest{PairingToken: qr.token, UploadToken: newUploadToken(t)}
	callAPI(t, s, http.MethodPost, "/api/v1/pairing", req, "")
	wantRedirect(t, b.post(revokePath(t, b, "Téléphone de Léa"), nil), "/appareils")

	wantAPIError(t, callAPI(t, s, http.MethodPost, "/api/v1/pairing", req, ""), http.StatusBadRequest, "pairing_invalid")
}
