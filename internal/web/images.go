package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

func (a *App) uploadImage(w http.ResponseWriter, r *http.Request, user session) {
	reader, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Выберите файл изображения.", http.StatusBadRequest)
		return
	}
	part, err := reader.NextPart()
	if err != nil || part.FormName() != "image" || part.FileName() == "" {
		http.Error(w, "Выберите файл изображения.", http.StatusBadRequest)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(part, content.MaxImageBytes+1))
	if err != nil {
		http.Error(w, "Не удалось прочитать изображение.", http.StatusBadRequest)
		return
	}
	if len(raw) > content.MaxImageBytes {
		http.Error(w, "Размер изображения превышает 3 МиБ.", http.StatusRequestEntityTooLarge)
		return
	}
	mediaType := content.ImageMediaType(raw)
	if mediaType == "" {
		http.Error(w, "Поддерживаются PNG, JPEG и GIF размером до 25 мегапикселей.", http.StatusUnprocessableEntity)
		return
	}
	uploaded := store.Image{ID: uuid.New(), Name: content.ImageName(part.FileName()), MediaType: mediaType, Bytes: raw}
	if err := a.Store.SaveImage(r.Context(), user.ID, uploaded); err != nil {
		a.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"url": "/images/" + uploaded.ID.String(), "name": uploaded.Name})
}

func (a *App) image(w http.ResponseWriter, r *http.Request, user session) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	uploaded, err := a.Store.Image(r.Context(), user.ID, id)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", uploaded.MediaType)
	w.Header().Set("ETag", `"`+id.String()+`"`)
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, "", uploaded.CreatedAt, bytes.NewReader(uploaded.Bytes))
}

func (a *App) imageAuthorization(w http.ResponseWriter, r *http.Request, user session) {
	original, err := url.ParseRequestURI(r.Header.Get("X-Image-URI"))
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	id, err := uuid.Parse(strings.TrimPrefix(original.Path, "/images/"))
	if err != nil || original.Path != "/images/"+id.String() {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	allowed, err := a.Store.OwnsImage(r.Context(), user.ID, id)
	if err != nil {
		a.internalError(w, err)
		return
	}
	if !allowed {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) images(w http.ResponseWriter, r *http.Request, user session) {
	a.showImages(w, r, http.StatusOK, page{Page: "images", Title: "Изображения", User: user})
}

func (a *App) showImages(w http.ResponseWriter, r *http.Request, code int, data page) {
	cursor := pageCursor(r)
	items, err := a.Store.Images(r.Context(), data.User.ID, cursor)
	if err != nil {
		a.internalError(w, err)
		return
	}
	data.Images = listPage(items, cursor, &data.pagination, "/images", url.Values{}, func(item store.Image) int64 { return item.LibraryID })
	a.render(w, code, data)
}

func (a *App) deleteImage(w http.ResponseWriter, r *http.Request, user session) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	confirmation := r.PostForm.Get("confirmation")
	if confirmation != "unused" && confirmation != "used" {
		http.Error(w, "Подтвердите удаление изображения.", http.StatusBadRequest)
		return
	}
	err = a.Store.DeleteImage(r.Context(), user.ID, id, confirmation == "used")
	switch {
	case errors.Is(err, store.ErrImageInUse):
		a.showImages(w, r, http.StatusConflict, page{Page: "images", Title: "Изображения", User: user,
			Error: "Изображение используется в письме, черновике или шаблоне. Подтвердите удаление после предупреждения."})
	case err != nil:
		a.lookupError(w, r, err)
	default:
		http.Redirect(w, r, "/images", http.StatusSeeOther)
	}
}
