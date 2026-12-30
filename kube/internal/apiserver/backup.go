package apiserver

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// BackupPath serves a consistent copy of the store, to the admin only.
const BackupPath = "/sax/v1/backup"

// adminGroup is the admin certificate's group (pki.AdminGroup).
const adminGroup = "system:masters"

// backup streams the store to an admin client: the file sax k restore
// takes. The X-Sax-Revision header is its revision.
func (s *Server) backup(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		writeStatus(w, apierrors.NewForbidden(schema.GroupResource{}, "backup", fmt.Errorf("only the admin (%s) can back the store up", adminGroup)))
		return
	}
	rev, err := s.st.Revision()
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="sax-k-store.db"`)
	w.Header().Set("X-Sax-Revision", strconv.FormatInt(rev, 10))
	// the status is sent by then: on an error the client gets a cut-off
	// file, which its check refuses
	_, _ = s.st.Backup(w)
}

// isAdmin is whether r's verified client certificate is in the admin
// group.
func isAdmin(r *http.Request) bool {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return false
	}
	return slices.Contains(r.TLS.VerifiedChains[0][0].Subject.Organization, adminGroup)
}
