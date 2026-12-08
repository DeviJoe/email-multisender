package content

import (
	"strings"
	"testing"
)

func TestRenderInlinesEmailStyles(t *testing.T) {
	body, err := Render("html", `<!doctype html><html><head><style>
p { color: red; }
.notice, td { padding: 8px; }
.notice { color: #233554; background-image: url("https://example.org/blocked"); }
@media (max-width: 500px) { p { display: none; } }
</style></head><body style="font-family: Arial">
  <p class="notice" style="color: green">Оформленный текст</p>
  <table><tr><td>Ячейка</td></tr></table>
  <script>throw new Error("blocked");</script>
</body></html>`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"font-family: Arial", "padding: 8px", "color: green", "<td", "Оформленный текст"} {
		if !strings.Contains(body.HTML, want) {
			t.Errorf("missing %q in %s", want, body.HTML)
		}
	}
	for _, blocked := range []string{"<style", "background-image", "https://example.org", "display: none", "<script"} {
		if strings.Contains(body.HTML, blocked) {
			t.Errorf("unexpected %q in %s", blocked, body.HTML)
		}
	}
}
