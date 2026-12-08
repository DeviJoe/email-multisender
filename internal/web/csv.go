package web

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/DeviJoe/email-multisender/internal/content"
)

func (a *App) importCSV(w http.ResponseWriter, r *http.Request, _ session) {
	reader, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Выберите CSV-файл.", http.StatusBadRequest)
		return
	}
	part, err := reader.NextPart()
	if err != nil || part.FormName() != "contacts" {
		http.Error(w, "Выберите CSV-файл.", http.StatusBadRequest)
		return
	}
	const sizeLimit = 3 << 20
	data, err := io.ReadAll(io.LimitReader(part, sizeLimit+1))
	if err != nil || len(data) > sizeLimit {
		http.Error(w, "Размер CSV должен быть до 3 МиБ.", http.StatusRequestEntityTooLarge)
		return
	}
	result, err := content.ImportCSV(string(data))
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (a *App) campaignReport(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, err := a.Store.Campaign(r.Context(), user.ID, id); err != nil {
		a.lookupError(w, r, err)
		return
	}
	errorsOnly := r.URL.Query().Get("errors") == "1"
	rows, err := a.Store.DeliveryReport(r.Context(), user.ID, id, errorsOnly)
	if err != nil {
		a.internalError(w, err)
		return
	}
	filename := fmt.Sprintf("campaign-%d.csv", id)
	if errorsOnly {
		filename = fmt.Sprintf("campaign-%d-errors.csv", id)
	}
	writer := downloadCSV(w, filename)
	_ = writer.Write([]string{"Адрес", "Статус", "Причина", "Скрытая копия", "Попытки", "Обновлено"})
	for _, row := range rows {
		reason := row.Detail
		if label := exclusionLabels[row.Exclusion]; label != "" {
			reason = label
		}
		if err := writer.Write([]string{csvText(row.Address), deliveryLabel(row.Status, row.QueueState),
			csvText(reason), strconv.FormatBool(row.BlindCopy), strconv.Itoa(row.Attempts),
			row.UpdatedAt.In(a.Location).Format("2006-01-02 15:04:05 -07:00")}); err != nil {
			return
		}
	}
	writer.Flush()
}

func (a *App) exportSenders(w http.ResponseWriter, r *http.Request, user session) {
	senders, err := a.Store.AllSenderProfiles(r.Context(), user.ID)
	if err != nil {
		a.internalError(w, err)
		return
	}
	writer := downloadCSV(w, "senders.csv")
	_ = writer.Write([]string{"Name", "Email"})
	for _, sender := range senders {
		if err := writer.Write([]string{csvText(sender.Name), csvText(sender.Address)}); err != nil {
			return
		}
	}
	writer.Flush()
}

func (a *App) exportGroup(w http.ResponseWriter, r *http.Request, user session) {
	id, ok := positiveID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	group, err := a.Store.Group(r.Context(), user.ID, id)
	if err != nil {
		a.lookupError(w, r, err)
		return
	}
	writer := downloadCSV(w, fmt.Sprintf("group-%d.csv", id))
	_ = writer.Write([]string{"Email"})
	for _, address := range group.Addresses {
		if err := writer.Write([]string{csvText(address)}); err != nil {
			return
		}
	}
	writer.Flush()
}

func downloadCSV(w http.ResponseWriter, filename string) *csv.Writer {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	_, _ = io.WriteString(w, "\ufeff")
	writer := csv.NewWriter(w)
	writer.UseCRLF = true
	return writer
}

func csvText(value string) string {
	normalized := strings.TrimLeftFunc(value, unicode.IsSpace)
	if len(normalized) > 0 && strings.ContainsRune("=+-@", rune(normalized[0])) {
		return "'" + value
	}
	return value
}
