package web

import (
	"encoding/json"
	"net/http"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/strikethrough"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
)

func (a *App) convertEditor(w http.ResponseWriter, r *http.Request, _ session) {
	target := r.PostForm.Get("target")
	if target != "html" && target != "markdown" {
		http.Error(w, "Выберите Markdown или HTML.", http.StatusBadRequest)
		return
	}
	rendered, err := content.Render(r.PostForm.Get("format"), r.PostForm.Get("body"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	body := rendered.HTML
	if target == "markdown" {
		markdown := converter.NewConverter(converter.WithPlugins(
			base.NewBasePlugin(), commonmark.NewCommonmarkPlugin(),
			strikethrough.NewStrikethroughPlugin(), table.NewTablePlugin(),
		))
		body, err = markdown.ConvertString(body)
		if err != nil {
			a.internalError(w, err)
			return
		}
	}
	if len(body) > content.MaxBody {
		http.Error(w, "Результат преобразования превышает 256 КиБ.", http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"body": body})
}
