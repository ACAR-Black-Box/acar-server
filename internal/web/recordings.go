package web

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/recordings"
	"github.com/acar-black-box/acar-server/internal/segments"
)

const (
	recordingsPath = "/enregistrements"
	pageSize       = 50
	// partialHeader asks for the table of Recordings alone, which the list's
	// script puts in place of the one it shows.
	partialHeader = "Acar-Partial"
)

// listView is the list of Recordings on the home page.
type listView struct {
	Rows     []recordingView
	Filter   filterView
	Devices  []deviceOption
	Filtered bool   // some filter is set: an empty list says none matches
	OlderURL string // the next page, if any
}

type deviceOption struct {
	ID    int64
	Label string
}

// filterView is the filters as the form shows them.
type filterView struct {
	DeviceID int64
	Status   string // as in the address: en-cours, complet or incomplet
	From, To string // days, YYYY-MM-DD
	Offset   string // minutes east of UTC the days are in, as the script gives it
}

var statusParams = map[string]recordings.ReceptionStatus{
	"en-cours":  recordings.Receiving,
	"complet":   recordings.Complete,
	"incomplet": recordings.Incomplete,
}

// parseFilter reads the filters of the list from the address of the page,
// leaving out those it cannot read. The days are those of the browser's time
// zone when the script gave its offset, of UTC otherwise.
func parseFilter(q url.Values) (recordings.Filter, filterView) {
	var f recordings.Filter
	var v filterView
	if id, err := strconv.ParseInt(q.Get("appareil"), 10, 64); err == nil && id > 0 {
		f.DeviceID, v.DeviceID = id, id
	}
	if status, ok := statusParams[q.Get("etat")]; ok {
		f.Status, v.Status = status, q.Get("etat")
	}
	zone := time.UTC
	if minutes, err := strconv.Atoi(q.Get("decalage")); err == nil && minutes >= -16*60 && minutes <= 16*60 {
		zone, v.Offset = time.FixedZone("", minutes*60), q.Get("decalage")
	}
	if day, err := time.ParseInLocation(time.DateOnly, q.Get("du"), zone); err == nil {
		f.From, v.From = day, q.Get("du")
	}
	if day, err := time.ParseInLocation(time.DateOnly, q.Get("au"), zone); err == nil {
		f.To, v.To = day.AddDate(0, 0, 1), q.Get("au")
	}
	if id, err := segments.ParseRecordingID(q.Get("avant")); err == nil {
		f.Before = &id
	}
	return f, v
}

// query is the address of the list with these filters.
func (v filterView) query() url.Values {
	q := url.Values{}
	if v.DeviceID != 0 {
		q.Set("appareil", strconv.FormatInt(v.DeviceID, 10))
	}
	for name, value := range map[string]string{"etat": v.Status, "du": v.From, "au": v.To, "decalage": v.Offset} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

func (s *server) home(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	filter, fv := parseFilter(r.URL.Query())
	list, more, err := s.recordings.List(r.Context(), filter, pageSize)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view := &listView{Filter: fv, Filtered: len(fv.query()) > 0 || filter.Before != nil}
	for _, rec := range list {
		view.Rows = append(view.Rows, s.recordingView(rec))
	}
	if more {
		q := fv.query()
		q.Set("avant", list[len(list)-1].ID.String())
		view.OlderURL = "/?" + q.Encode()
	}
	if r.Header.Get(partialHeader) != "" {
		s.renderPartial(w, r, "home", "recordings-table", pageData{Account: &acc, List: view})
		return
	}
	devs, err := s.devices.List(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	for _, d := range devs {
		view.Devices = append(view.Devices, deviceOption{ID: d.ID, Label: deviceLabel(d.Name, d.RevokedAt)})
	}
	s.render(w, r, http.StatusOK, "home", pageData{Account: &acc, List: view})
}

// renderPartial renders the template name of page alone.
func (s *server) renderPartial(w http.ResponseWriter, r *http.Request, page, name string, data pageData) {
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, name, data); err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	buf.WriteTo(w)
}

// recordingView is a Recording as the list and the playback page show it.
type recordingView struct {
	recordings.Recording
	Device      string // its Device, told apart from a new one of the same name
	Reception   string // its Reception status, in words
	EndLabel    string // how it ended, if the end came
	MissingText string
	AlteredText string
	LastSegment string // how long ago its latest Segment came
	Audio       bool
}

func (s *server) recordingView(r recordings.Recording) recordingView {
	v := recordingView{Recording: r, Device: deviceLabel(r.DeviceName, r.DeviceRevokedAt), Audio: r.Mode == segments.Audio}
	switch r.Status {
	case recordings.Receiving:
		v.Reception = "en cours"
	case recordings.Complete:
		v.Reception = "complet"
	default:
		v.Reception = "incomplet"
	}
	if r.Received == 0 && r.End != "" {
		v.Reception += ", aucun Segment reçu"
	}
	switch r.End {
	case recordings.Finished:
		v.EndLabel = "terminé"
	case recordings.Interrupted:
		v.EndLabel = "interrompu"
	}
	v.MissingText = countText(r.Missing, "Segment manquant", "Segments manquants")
	v.AlteredText = countText(r.Altered, "Segment altéré", "Segments altérés")
	if !r.LastSegmentAt.IsZero() {
		v.LastSegment = ago(s.now().Sub(r.LastSegmentAt))
	}
	return v
}

// ReceptionAndEnd says what the server holds and how the Recording ended:
// "incomplet, interrompu".
func (v recordingView) ReceptionAndEnd() string {
	if v.EndLabel == "" {
		return v.Reception
	}
	return v.Reception + ", " + v.EndLabel
}

func countText(n int64, one, many string) string {
	switch {
	case n <= 0:
		return ""
	case n == 1:
		return "1 " + one
	default:
		return fmt.Sprintf("%d %s", n, many)
	}
}

// ago says how long ago something happened, roughly: "il y a 3 h".
func ago(d time.Duration) string {
	d = max(d, 0)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("il y a %d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("il y a %d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("il y a %d h", int(d.Hours()))
	case d < 48*time.Hour:
		return "il y a 1 jour"
	default:
		return fmt.Sprintf("il y a %d jours", int(d.Hours()/24))
	}
}

var shortMonths = [...]string{"janv.", "févr.", "mars", "avr.", "mai", "juin",
	"juil.", "août", "sept.", "oct.", "nov.", "déc."}

// deviceLabel names a Device, and the day of its Revocation if it was
// revoked: "Téléphone de Léa (révoqué le 3 déc.)".
func deviceLabel(name string, revokedAt time.Time) string {
	if revokedAt.IsZero() {
		return name
	}
	t := revokedAt.Local()
	return fmt.Sprintf("%s (révoqué le %d %s)", name, t.Day(), shortMonths[t.Month()-1])
}

// formatUTC writes an instant in French, in UTC, which it says: "1 mars 2026
// à 07:00 UTC". The pages' script writes it again in the browser's time zone.
func formatUTC(t time.Time) string {
	t = t.UTC()
	return fmt.Sprintf("%d %s %d à %02d:%02d UTC", t.Day(), months[t.Month()-1], t.Year(), t.Hour(), t.Minute())
}

// isoUTC is the exact instant, for a <time> element.
func isoUTC(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// clock writes a duration as a player does: "00:12", "1:02:03".
func clock(d time.Duration) string {
	sec := int64(max(d, 0) / time.Second)
	if sec >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", sec/3600, sec/60%60, sec%60)
	}
	return fmt.Sprintf("%02d:%02d", sec/60, sec%60)
}
