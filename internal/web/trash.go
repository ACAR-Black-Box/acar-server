package web

import (
	"errors"
	"net/http"
	"time"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/recordings"
	"github.com/acar-black-box/acar-server/internal/segments"
)

const trashPath = "/corbeille"

// trashRow is a Recording as the Trash and the confirmation of its Deletion
// show it.
type trashRow struct {
	recordingView
	PurgeAt time.Time
}

func actor(acc auth.Account) audit.Actor { return audit.Account(acc.ID, acc.Username) }

// recordingIn reads the Recording in the address, or answers that there is none.
func (s *server) recordingIn(w http.ResponseWriter, r *http.Request, acc auth.Account) (recordings.Recording, bool) {
	id, err := segments.ParseRecordingID(r.PathValue("uuid"))
	if err != nil {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return recordings.Recording{}, false
	}
	rec, err := s.recordings.Get(r.Context(), id)
	if errors.Is(err, recordings.ErrNoRecording) {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return recordings.Recording{}, false
	} else if err != nil {
		s.internalError(w, r, err)
		return recordings.Recording{}, false
	}
	return rec, true
}

// deleteRecording asks the Admin to confirm the Deletion of a Recording, then
// puts it in the Trash.
func (s *server) deleteRecording(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	rec, ok := s.recordingIn(w, r, acc)
	if !ok {
		return
	}
	base := recordingsPath + "/" + rec.ID.String()
	if r.Method == http.MethodGet {
		if rec.Deleted() {
			redirect(w, base)
			return
		}
		row := &trashRow{recordingView: s.recordingView(rec), PurgeAt: recordings.PurgeAt(s.now())}
		s.render(w, r, http.StatusOK, "delete", pageData{Account: &acc, Deletion: row})
		return
	}
	if err := s.recordings.Delete(r.Context(), rec.ID, actor(acc)); err != nil {
		s.internalError(w, r, err)
		return
	}
	redirect(w, "/")
}

// restoreRecording takes a Recording out of the Trash.
func (s *server) restoreRecording(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	rec, ok := s.recordingIn(w, r, acc)
	if !ok {
		return
	}
	if err := s.recordings.Restore(r.Context(), rec.ID, actor(acc)); err != nil {
		s.internalError(w, r, err)
		return
	}
	redirect(w, recordingsPath+"/"+rec.ID.String())
}

func (s *server) trash(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	list, err := s.recordings.Trash(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var rows []trashRow
	for _, rec := range list {
		rows = append(rows, trashRow{recordingView: s.recordingView(rec), PurgeAt: recordings.PurgeAt(rec.DeletedAt)})
	}
	s.render(w, r, http.StatusOK, "trash", pageData{Account: &acc, Trash: rows})
}
