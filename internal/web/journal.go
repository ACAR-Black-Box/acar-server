package web

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/segments"
)

const journalPath = "/journal"

// actionLabels names each action of the audit log; the filter offers them
// in the order of audit.Actions.
var actionLabels = map[audit.Action]string{
	audit.View:                "Consultation",
	audit.DownloadStarted:     "Téléchargement commencé",
	audit.DownloadInterrupted: "Téléchargement interrompu",
	audit.Deletion:            "Suppression",
	audit.Restoration:         "Restauration",
	audit.Purge:               "Effacement",
	audit.FirstAdmin:          "Premier Admin créé",
	audit.InvitationCreated:   "Invitation créée",
	audit.InvitationRenewed:   "Invitation renouvelée",
	audit.InvitationCancelled: "Invitation annulée",
	audit.InvitationAccepted:  "Invitation acceptée",
	audit.RoleChanged:         "Rôle changé",
	audit.ResetCreated:        "Réinitialisation créée",
	audit.ResetCancelled:      "Réinitialisation annulée",
	audit.ResetUsed:           "Réinitialisation utilisée",
	audit.OperatorReset:       "Mot de passe réinitialisé par l'Hébergeur",
	audit.AccountClosed:       "Compte fermé",
	audit.DevicePaired:        "Appairage",
	audit.DeviceRevoked:       "Révocation",
}

// journalView is a page of the Journal.
type journalView struct {
	Entries  []entryView
	Accounts []option
	Actions  []option
	Filter   journalFilter
	Filtered bool
	OlderURL string
}

type option struct {
	Value, Label string
}

// journalFilter is the filters as the address and the form have them.
type journalFilter struct {
	Account   string // compte: the author's id
	Action    string // action
	Recording string // enregistrement: a UUID
}

func (f journalFilter) query() url.Values {
	q := url.Values{}
	for name, value := range map[string]string{"compte": f.Account, "action": f.Action, "enregistrement": f.Recording} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

// entryView is an entry as the Journal shows it.
type entryView struct {
	audit.Entry
	Author    string
	Label     string
	Link      string // to the Recording it is about, while the server has it
	Details   string
	StartedAt string // the entry a Download's interruption goes back to
}

// TargetText names what the entry is about, but a Recording's start, which
// the page writes as a time.
func (e entryView) TargetText() string {
	t := e.Target
	switch t.Kind {
	case audit.OfAccount:
		return "Compte " + t.Name
	case audit.OfInvitation:
		return "Invitation « " + t.Mention + " » (" + roleLabel(auth.Role(t.Role)) + ")"
	case audit.OfDevice:
		return "Appareil « " + t.Name + " »"
	}
	return ""
}

func authorOf(a audit.Actor) string {
	switch a.Kind {
	case audit.ByServer:
		return "Serveur"
	case audit.ByOperator:
		return "Hébergeur"
	case audit.BySetup:
		return "Code d'installation"
	}
	return a.Name
}

func detailsOf(e audit.Entry) string {
	switch e.Action {
	case audit.RoleChanged:
		return "de " + roleLabel(auth.Role(e.Details["from"])) + " à " + roleLabel(auth.Role(e.Details["to"]))
	case audit.InvitationAccepted:
		return "Compte créé : " + e.Details["username"]
	}
	return ""
}

// parseJournalFilter reads the filters of the Journal from its address,
// leaving out those it cannot read.
func parseJournalFilter(q url.Values) (audit.Filter, journalFilter) {
	var f audit.Filter
	var v journalFilter
	if id, err := strconv.ParseInt(q.Get("compte"), 10, 64); err == nil && id > 0 {
		f.AccountID, v.Account = id, q.Get("compte")
	}
	if a := audit.Action(q.Get("action")); actionLabels[a] != "" {
		f.Action, v.Action = a, q.Get("action")
	}
	if id, err := segments.ParseRecordingID(q.Get("enregistrement")); err == nil {
		f.Recording, v.Recording = id.String(), id.String()
	}
	if id, err := strconv.ParseInt(q.Get("avant"), 10, 64); err == nil && id > 0 {
		f.Before = id
	}
	return f, v
}

// journal is the audit log, the newest entry first, 50 a page.
func (s *server) journal(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	filter, fv := parseJournalFilter(r.URL.Query())
	list, more, err := s.audit.List(r.Context(), filter, pageSize)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var uuids []string
	for _, e := range list {
		if e.Target.Kind == audit.OfRecording {
			uuids = append(uuids, e.Target.ID)
		}
	}
	present, err := s.recordings.Present(r.Context(), uuids)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view := &journalView{Filter: fv, Filtered: len(fv.query()) > 0 || filter.Before != 0}
	for _, e := range list {
		ev := entryView{Entry: e, Author: authorOf(e.Actor), Label: actionLabels[e.Action], Details: detailsOf(e),
			StartedAt: e.Details["started"]}
		if present[e.Target.ID] && e.Target.Kind == audit.OfRecording {
			ev.Link = recordingsPath + "/" + e.Target.ID
		}
		view.Entries = append(view.Entries, ev)
	}
	if more {
		q := fv.query()
		q.Set("avant", strconv.FormatInt(list[len(list)-1].ID, 10))
		view.OlderURL = journalPath + "?" + q.Encode()
	}
	accounts, err := s.accounts.Accounts(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	for _, a := range accounts {
		label := a.Username
		if a.Closed() {
			label += " (fermé)"
		}
		view.Accounts = append(view.Accounts, option{strconv.FormatInt(a.ID, 10), label})
	}
	for _, a := range audit.Actions {
		view.Actions = append(view.Actions, option{string(a), actionLabels[a]})
	}
	s.render(w, r, http.StatusOK, "journal", pageData{Account: &acc, Journal: view})
}
