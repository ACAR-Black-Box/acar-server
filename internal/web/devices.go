package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/devices"
)

const devicesPath = "/appareils"

var funcs = template.FuncMap{"date": formatDate, "utc": formatUTC, "iso": isoUTC, "clock": clock, "role": roleLabel}

var months = [...]string{"janvier", "février", "mars", "avril", "mai", "juin",
	"juillet", "août", "septembre", "octobre", "novembre", "décembre"}

// formatDate writes a time in French, in the server's time zone (TZ), which
// it names: "1 mars 2026 à 10:00 (CET)".
func formatDate(t time.Time) string {
	t = t.Local()
	zone, _ := t.Zone()
	return fmt.Sprintf("%d %s %d à %02d:%02d (%s)", t.Day(), months[t.Month()-1], t.Year(), t.Hour(), t.Minute(), zone)
}

func (s *server) deviceList(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	list, err := s.devices.List(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "devices", pageData{Account: &acc, Devices: list, Fingerprint: s.devices.Fingerprint()})
}

// pairingView is the page shown once a Pairing is made: its QR code, and
// what the script needs to follow it.
type pairingView struct {
	devices.Pairing
	QR        template.HTML
	StateURL  string // polled by the script
	Remaining int    // seconds left to scan the QR code
}

// pair shows the pairing form, and once it is filled in the QR code of a new
// Pairing. That code is shown once only: the server keeps no more than a hash
// of its token.
func (s *server) pair(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	if r.Method == http.MethodGet {
		address, err := s.devices.LastAddress(r.Context())
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if address == "" {
			address = requestAddress(r)
		}
		s.render(w, r, http.StatusOK, "pair", pageData{Account: &acc, Address: address})
		return
	}
	name, address := r.PostFormValue("name"), r.PostFormValue("address")
	p, err := s.devices.CreatePairing(r.Context(), acc, name, address)
	var invalid devices.InvalidError
	if errors.As(err, &invalid) {
		s.render(w, r, http.StatusBadRequest, "pair",
			pageData{Account: &acc, Name: name, Address: address, Error: string(invalid)})
		return
	} else if err != nil {
		s.internalError(w, r, err)
		return
	}
	svg, err := qrSVG(p.URI)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view := &pairingView{
		Pairing:   p,
		QR:        svg,
		StateURL:  devicesPath + "/appairages/" + strconv.FormatInt(p.ID, 10) + "/etat",
		Remaining: int(p.Expires.Sub(s.now()).Seconds()),
	}
	s.render(w, r, http.StatusOK, "pairing", pageData{Account: &acc, Pairing: view})
}

// requestAddress is the address the browser used to reach the server, which
// the phone may well be able to use too.
func requestAddress(r *http.Request) string {
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// pairingState tells the pairing page's script how its Pairing is going.
func (s *server) pairingState(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64) // no Pairing has id 0: it reads as expired
	state, left, err := s.devices.StateOf(r.Context(), id)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		State            devices.PairingState `json:"state"`
		RemainingSeconds int                  `json:"remaining_seconds"`
	}{state, int(math.Ceil(left.Seconds()))})
}

// revoke asks the Admin to confirm the Revocation of a Device, then carries it out.
func (s *server) revoke(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return
	}
	if r.Method == http.MethodGet {
		d, err := s.devices.Get(r.Context(), id)
		if errors.Is(err, devices.ErrNoDevice) {
			s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
			return
		} else if err != nil {
			s.internalError(w, r, err)
			return
		}
		s.render(w, r, http.StatusOK, "revoke", pageData{Account: &acc, Device: &d})
		return
	}
	err = s.devices.Revoke(r.Context(), acc, id)
	if errors.Is(err, devices.ErrNoDevice) {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return
	} else if err != nil {
		s.internalError(w, r, err)
		return
	}
	redirect(w, devicesPath)
}
