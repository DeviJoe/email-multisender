package web

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
)

const maxFontSize = 2 << 20

func (a *App) fonts(w http.ResponseWriter, r *http.Request, user session) {
	fonts, err := a.Store.Fonts(r.Context(), user.ID)
	if err != nil {
		a.internalError(w, err)
		return
	}
	if fonts == nil {
		fonts = []store.EditorFont{}
	}
	apiJSON(w, http.StatusOK, fonts)
}

func (a *App) uploadFont(w http.ResponseWriter, r *http.Request, user session) {
	reader, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Выберите файл шрифта.", http.StatusBadRequest)
		return
	}
	part, err := reader.NextPart()
	if err != nil || part.FormName() != "font" || part.FileName() == "" {
		http.Error(w, "Выберите файл шрифта.", http.StatusBadRequest)
		return
	}
	defer part.Close()
	data, err := io.ReadAll(io.LimitReader(part, maxFontSize+1))
	if err != nil || len(data) > maxFontSize {
		http.Error(w, "Размер файла шрифта должен быть до 2 МиБ.", http.StatusRequestEntityTooLarge)
		return
	}
	mediaType := fontMediaType(data)
	if mediaType == "" {
		http.Error(w, "Поддерживаются шрифты WOFF2, WOFF, TTF и OTF.", http.StatusUnprocessableEntity)
		return
	}
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(strings.TrimSuffix(part.FileName(), filepath.Ext(part.FileName())), "")))
	nameRunes := []rune(name)
	name = strings.TrimSpace(string(nameRunes[:min(80, len(nameRunes))]))
	if name == "" {
		name = "Загруженный шрифт"
	}
	font, err := a.Store.SaveFont(r.Context(), user.ID, name, mediaType, data)
	switch {
	case errors.Is(err, store.ErrFontLimit):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case err != nil:
		a.internalError(w, err)
	default:
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(font)
	}
}

func fontMediaType(data []byte) string {
	if len(data) < 12 {
		return ""
	}
	u16, u32 := binary.BigEndian.Uint16, binary.BigEndian.Uint32
	switch signature := string(data[:4]); signature {
	case "wOF2", "wOFF":
		minimum := 48
		if signature == "wOFF" {
			minimum = 44
		}
		if len(data) < minimum || uint64(u32(data[8:])) != uint64(len(data)) ||
			u16(data[12:]) == 0 || u16(data[12:]) > 4096 || u16(data[14:]) != 0 ||
			u32(data[16:]) == 0 || u32(data[16:]) > 16<<20 {
			return ""
		}
		if signature == "wOF2" {
			return "font/woff2"
		}
		if len(data) >= minimum+int(u16(data[12:]))*20 {
			return "font/woff"
		}
	case "\x00\x01\x00\x00", "OTTO":
		tables := int(u16(data[4:]))
		end := 12 + tables*16
		if tables == 0 || tables > 4096 || end > len(data) {
			return ""
		}
		required := map[string]bool{"head": false, "cmap": false, "name": false}
		for i := 12; i < end; i += 16 {
			start, size := uint64(u32(data[i+8:])), uint64(u32(data[i+12:]))
			if size != 0 && (start < uint64(end) || start+size > uint64(len(data))) {
				return ""
			}
			tag := string(data[i : i+4])
			if _, ok := required[tag]; ok && size != 0 {
				required[tag] = true
			}
		}
		if required["head"] && required["cmap"] && required["name"] {
			if signature == "OTTO" {
				return "font/otf"
			}
			return "font/ttf"
		}
	}
	return ""
}

func (a *App) serveFont(w http.ResponseWriter, r *http.Request, owner int64) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	mediaType, data, err := a.Store.Font(r.Context(), owner, id)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	if owner == 0 {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("ETag", "\""+id.String()+"\"")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

func (a *App) setCampaignFonts(ctx context.Context, input *store.CampaignInput, owner int64) error {
	fonts, err := content.FontReferences(input.HTML)
	if err != nil {
		return err
	}
	if err := a.Store.CheckFonts(ctx, owner, fonts); err != nil {
		return err
	}
	if len(fonts) != 0 && a.Mode == "postbox" && a.PublicBaseURL != "" {
		input.PublicFonts = fonts
		input.HTML = content.FontStyle(fonts, a.PublicBaseURL) + input.HTML
	}
	return nil
}
