package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Attachments on intake pages (contract 0129 §2): a visitor uploads each file first (POST {base}/upload), the kernel
// keeps it as a pending upload for an hour, and the submit names the uploads it carries; once the record exists they
// become its attachments.

var portalUploadRate = ratelimit.Rate{RPS: 1.0 / 6, Burst: 10} // "pou:"+addr

const (
	portalUploadTTL      = time.Hour
	portalUploadSlack    = 64 << 10 // multipart framing and the small parts around the file
	portalUploadSweepMax = 500      // pending uploads one sweep removes

	msgUploadBad   = "Pilih file untuk diunggah."
	msgUploadGone  = "Lampiran sudah kedaluwarsa. Unggah lagi."
	msgUploadFull  = "Lampiran belum bisa diterima. Kirim tanpa lampiran atau hubungi kami."
	msgConsent     = "Centang persetujuan dulu ya."
	msgUploadReqd  = "Tambahkan lampiran dulu ya."
	msgUploadImage = "Hanya foto (JPG, PNG, WebP)."
	msgUploadPDF   = "Hanya PDF."
	msgUploadBoth  = "Hanya foto (JPG, PNG, WebP) atau PDF."
)

// portalAcceptTypes are the sniffed content types an accept list takes: image is JPEG, PNG and WebP; pdf is PDF.
func portalAcceptTypes(accept []string) []string {
	var out []string
	for _, a := range accept {
		switch a {
		case "image":
			out = append(out, "image/jpeg", "image/png", "image/webp")
		case "pdf":
			out = append(out, "application/pdf")
		}
	}
	return out
}

func portalAcceptMsg(accept []string) string {
	img, pdf := contains(accept, "image"), contains(accept, "pdf")
	switch {
	case img && !pdf:
		return msgUploadImage
	case pdf && !img:
		return msgUploadPDF
	}
	return msgUploadBoth
}

// portalAttachOn reports whether an intake page takes attachments here: it declares the slot and files are on.
func (s *Server) portalAttachOn(p *meta.Portal) bool { return p.Attach.Declared && s.Files != nil }

// portalAttachMB is the per-file cap of a page: its max_mb, never above the kernel's upload cap.
func (s *Server) portalAttachMB(p *meta.Portal) int { return min(p.Attach.MaxMB, s.maxUploadMB()) }

// portalAttachSpec is the attachments key of an intake page's /data.
func (s *Server) portalAttachSpec(p *meta.Portal) map[string]any {
	lbl := p.Attach.Label.Text()
	if lbl == "" {
		lbl = "Lampiran"
	}
	return map[string]any{"label": lbl, "max_files": p.Attach.MaxFiles, "max_mb": s.portalAttachMB(p),
		"accept": portalAcceptTypes(p.Attach.Accept), "required": p.Attach.Required}
}

// readSmallPart reads a text part of at most n bytes; a longer one is cut.
func readSmallPart(p *multipart.Part, n int64) string {
	b, _ := io.ReadAll(io.LimitReader(p, n))
	return string(b)
}

// POST {base}/upload (multipart: form, website, then file) → 201 {upload, filename, size, content_type}. The refusals
// and their order are contract 0129 §2's table.
func (s *Server) portalIntakeUpload(w http.ResponseWriter, r *http.Request) {
	hit := s.portalTypedHit(w, r, "intake")
	if hit == nil {
		return
	}
	p := hit.page
	if hit.kind != "open" || !s.portalAttachOn(p) {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	if !s.portalOpenBucket(w, r, "pou:"+hit.addr, portalUploadRate) {
		return
	}
	mb := s.portalAttachMB(p)
	limit := int64(mb) << 20
	tooLarge := func() {
		writeError(w, http.StatusRequestEntityTooLarge, "portal_file_too_large", fmt.Sprintf("Ukuran file paling besar %d MB.", mb))
	}
	bad := func() { writeError(w, http.StatusBadRequest, "portal_upload", msgUploadBad) }
	r.Body = http.MaxBytesReader(w, r.Body, limit+portalUploadSlack)
	mr, err := r.MultipartReader()
	if err != nil {
		bad()
		return
	}
	var form, honey string
	var part *multipart.Part
	for part == nil {
		pt, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if isTooLarge(err) {
				tooLarge()
			} else {
				bad()
			}
			return
		}
		switch pt.FormName() {
		case "form":
			form = readSmallPart(pt, 256)
		case "website":
			honey = readSmallPart(pt, 256)
		case "file":
			part = pt
			continue
		}
		pt.Close()
	}
	if part == nil {
		bad()
		return
	}
	defer part.Close()
	filename := files.SafeFilename(part.FileName())
	if strings.TrimSpace(honey) != "" { // a bot learns nothing: the same answer, nothing stored
		id, _ := store.NewPortalUploadID()
		writeJSON(w, http.StatusCreated, map[string]any{"upload": id, "filename": filename, "size": 0, "content_type": ""})
		return
	}
	ctx := pg.WithOrg(r.Context(), hit.org)
	key, err := s.portalFormKey(ctx)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("form key: %w", err), nil)
		return
	}
	now := s.Engine.Now()
	if !portalFormCheck(key, hit, form, now) {
		writeError(w, http.StatusBadRequest, "portal_form_stale", msgFormStale)
		return
	}
	start, _ := s.portalDayStart()
	n, err := store.CountPortalUploadsSince(ctx, s.DB, hit.org, hit.id, hit.actor.ID, start)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("intake %s: uploads today: %w", p.Name, err), nil)
		return
	}
	if n >= int64(p.DailyMax*p.Attach.MaxFiles) {
		writeError(w, http.StatusTooManyRequests, "portal_daily_max", msgDailyMax)
		return
	}
	reg := s.Engine.Reg()
	if snap := s.Engine.Plan.Peek(s.DB, reg, now, s.logf); snap.CheckUpload(reg, true) != nil { // contract 0057 §1
		writeError(w, http.StatusInsufficientStorage, "portal_files_full", msgUploadFull)
		return
	}
	cr := &countingReader{r: part, max: limit}
	sum, size, err := s.Files.Put(hit.org, cr)
	if err != nil {
		if isTooLarge(err) {
			tooLarge() // Put removed its temp file
			return
		}
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("intake %s: store upload: %w", p.Name, err), nil)
		return
	}
	unlock := s.blobLocks.lock(hit.org + "/" + sum)
	defer unlock()
	drop := func() {
		if derr := s.dropBlobIfUnused(ctx, hit.org, sum); derr != nil {
			s.logf("portal: drop refused upload %s: %v", sum, derr)
		}
	}
	ct := http.DetectContentType(cr.head) // the bytes decide, never the name or the declared type
	if size == 0 {
		drop()
		bad()
		return
	}
	if !contains(portalAcceptTypes(p.Attach.Accept), ct) {
		drop()
		writeError(w, http.StatusUnsupportedMediaType, "portal_file_type", portalAcceptMsg(p.Attach.Accept))
		return
	}
	// a delete of another row with the same bytes may have removed the blob between Put and the lock
	if _, err := s.Files.Stat(hit.org, sum); err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("blob vanished during upload, try again: %w", err), nil)
		return
	}
	id, err := store.NewPortalUploadID()
	if err == nil {
		err = store.InsertPortalUpload(ctx, s.DB, &store.PortalUpload{ID: id, Org: hit.org, Link: hit.id, SHA256: sum, Filename: filename,
			CT: ct, Size: size, CreatedAt: now, ExpiresAt: now.Add(portalUploadTTL)})
	}
	if err != nil {
		drop()
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("intake %s: keep upload: %w", p.Name, err), nil)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"upload": id, "filename": filename, "size": size, "content_type": ct})
}

// portalUploadIDs reads body["uploads"] of an intake submit: nil, or a list of distinct strings no longer than max.
func portalUploadIDs(v any, max int) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	list, ok := v.([]any)
	if !ok || len(list) > max {
		return nil, false
	}
	var out []string
	for _, x := range list {
		s, ok := x.(string)
		if !ok || s == "" || len(s) > 64 || contains(out, s) {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// portalConsentHash is the consent text as the audit keeps it: the first 16 hex characters of its sha256.
func portalConsentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:16]
}

// SweepPortalUploads drops the pending uploads that expired (contract 0129 §2) and each blob no other row of its org
// holds. rangka serve runs it with the minute chores; it returns how many uploads it removed.
func (s *Server) SweepPortalUploads(ctx context.Context) (int, error) {
	if s.DB == nil {
		return 0, nil
	}
	gone, err := store.SweepPortalUploads(pg.WithOrg(ctx, ""), s.DB, s.Engine.Now(), portalUploadSweepMax)
	if err != nil || s.Files == nil {
		return len(gone), err
	}
	for _, g := range gone {
		unlock := s.blobLocks.lock(g.Org + "/" + g.SHA256)
		if err := s.dropBlobIfUnused(pg.WithOrg(ctx, g.Org), g.Org, g.SHA256); err != nil {
			s.logf("portal: drop expired upload %s/%s: %v", g.Org, g.SHA256, err)
		}
		unlock()
	}
	return len(gone), nil
}
