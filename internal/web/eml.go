package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
)

func (a *App) importEML(w http.ResponseWriter, r *http.Request, user session) {
	reader, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Выберите файл .eml.", http.StatusBadRequest)
		return
	}
	part, err := reader.NextPart()
	if err != nil || part.FormName() != "eml" || part.FileName() == "" {
		http.Error(w, "Выберите файл .eml.", http.StatusBadRequest)
		return
	}
	imported, err := content.ImportEML(part)
	var oversized *http.MaxBytesError
	switch {
	case errors.Is(err, content.ErrEMLSize), errors.As(err, &oversized):
		http.Error(w, content.ErrEMLSize.Error(), http.StatusRequestEntityTooLarge)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}

	images := make([]store.Image, 0, len(imported.Images))
	for _, image := range imported.Images {
		images = append(images, store.Image{ID: image.ID, Name: image.Name, MediaType: image.MediaType, Bytes: image.Bytes})
	}
	if err := a.Store.SaveImages(r.Context(), user.ID, images); err != nil {
		a.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(struct {
		Subject          string `json:"subject"`
		HTML             string `json:"html"`
		Attachments      int    `json:"attachments"`
		SkippedImages    int    `json:"skipped_images"`
		SubjectShortened bool   `json:"subject_shortened"`
	}{
		imported.Subject, imported.HTML, imported.Attachments, imported.SkippedImages, imported.SubjectShortened,
	})
}
